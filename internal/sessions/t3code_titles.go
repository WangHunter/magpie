package sessions

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/appdir"
)

// T3 Code (pingdotgg/t3code) keeps its own thread titles in statev2.sqlite
// (orchestration_v2_projection_threads and orchestration_v2_projection_provider_threads,
// plus provider_session_runtime; v1 kept projection_threads and
// projection_thread_sessions in state.sqlite). When T3 Code drives Codex,
// Claude Code or agy, its gateway and local Codex sessions use the driver's
// native thread id (nativeThreadRef.nativeId), which does not hold T3 Code's
// thread title or later renames (#8070).

var t3CodeTitles struct {
	sync.Mutex
	at    time.Time
	stamp string
	names map[string]string
}

// t3CodeTitlesHeld is how long the names read stand before the databases
// are stated again. Tests set it to 0.
var t3CodeTitlesHeld = time.Second

// callT3CodeDirs is T3CodeDataDirs, overridden in tests.
var callT3CodeDirs = t3CodeDataDirs

func t3CodeDataDirs() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	base := appdir.T3Code(home)
	return []string{
		filepath.Join(base, "userdata"),
		filepath.Join(base, "dev"),
	}
}

func t3CodeAllowed() bool {
	if ownOff() {
		return false
	}
	r := currentReads()
	if !r.Asked {
		return false
	}
	if on, ok := r.Agents["t3code"]; ok && !on {
		return false
	}
	return r.Reads("t3code") || r.Reads("codex") || r.Reads("claude") || r.Reads("agy")
}

// T3CodeTitles returns the current T3 Code thread titles for ids (either T3
// Code thread IDs or linked native provider thread/session IDs) when an
// unambiguous non-deleted local match exists.
func T3CodeTitles(ids []string) map[string]string {
	out := map[string]string{}
	if len(ids) == 0 || !t3CodeAllowed() {
		return out
	}
	names := loadT3CodeTitles()
	for _, id := range ids {
		if name := names[id]; name != "" {
			out[id] = name
		}
	}
	return out
}

// t3CodeTitleOf returns a snapshot lookup for one listing or stats pass so
// each assembled session checks the map without locking or stating again.
func t3CodeTitleOf() func(id string) string {
	var asked, allowed bool
	var names map[string]string
	return func(id string) string {
		if id == "" {
			return ""
		}
		if !asked {
			asked = true
			allowed = t3CodeAllowed()
			if allowed {
				names = loadT3CodeTitles()
			}
		}
		if !allowed {
			return ""
		}
		return names[id]
	}
}

func resetT3CodeTitles() {
	t3CodeTitles.Lock()
	t3CodeTitles.at = time.Time{}
	t3CodeTitles.stamp = ""
	t3CodeTitles.names = nil
	t3CodeTitles.Unlock()
}

func loadT3CodeTitles() map[string]string {
	t3CodeTitles.Lock()
	defer t3CodeTitles.Unlock()
	if t3CodeTitles.names == nil || time.Since(t3CodeTitles.at) >= t3CodeTitlesHeld {
		scanT3CodeTitles()
	}
	return t3CodeTitles.names
}

// scanT3CodeTitles rebuilds the title map when any T3 Code SQLite store or
// its write-ahead log changed; the caller holds t3CodeTitles. A database
// that exists but cannot be opened or queried leaves the previously read
// names standing instead of clearing them to untitled.
func scanT3CodeTitles() {
	t3CodeTitles.at = time.Now()
	var paths []string
	var stamp strings.Builder
	for _, dir := range callT3CodeDirs() {
		for _, name := range []string{"statev2.sqlite", "state.sqlite"} {
			p := filepath.Join(dir, name)
			fi, err := os.Stat(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return
			}
			paths = append(paths, p)
			stamp.WriteString(p)
			stamp.WriteByte('|')
			stamp.WriteString(fi.ModTime().String())
			stamp.WriteByte('|')
			stamp.WriteString(strconv.FormatInt(fi.Size(), 10))
			if wal, err := os.Stat(p + "-wal"); err == nil {
				stamp.WriteByte('|')
				stamp.WriteString(wal.ModTime().String())
				stamp.WriteByte('|')
				stamp.WriteString(strconv.FormatInt(wal.Size(), 10))
			}
			stamp.WriteByte(';')
		}
	}
	st := stamp.String()
	if len(paths) == 0 {
		t3CodeTitles.names, t3CodeTitles.stamp = map[string]string{}, ""
		return
	}
	if t3CodeTitles.names != nil && st == t3CodeTitles.stamp {
		return
	}

	names, ranks, owners := map[string]string{}, map[string]int{}, map[string]string{}
	add := func(id, threadID, name string, rank int) {
		if id == "" || name == "" || rank < ranks[id] {
			return
		}
		if rank > ranks[id] {
			ranks[id], owners[id], names[id] = rank, threadID, name
			return
		}
		// Two rows from the same T3 Code thread (for example, pending vs.
		// bound antigravity provider_threads) agree; distinct threads with
		// different titles leave the mapping ambiguous (unknown).
		if owners[id] != threadID && names[id] != name {
			names[id] = ""
		}
	}

	for _, p := range paths {
		if !readT3CodeDB(p, add) {
			return
		}
	}
	t3CodeTitles.names, t3CodeTitles.stamp = names, st
}

func readT3CodeDB(path string, add func(id, threadID, name string, rank int)) bool {
	db, closeDB, err := OpenUntouched(path)
	if err != nil {
		return false
	}
	defer closeDB()

	hasV2, ok := t3CodeHasTable(db, "orchestration_v2_projection_threads")
	if !ok {
		return false
	}
	if hasV2 {
		if !readT3CodeV2(db, add) {
			return false
		}
	}
	hasV1, ok := t3CodeHasTable(db, "projection_threads")
	if !ok {
		return false
	}
	if hasV1 {
		if !readT3CodeV1(db, add) {
			return false
		}
	}
	return true
}

func t3CodeHasTable(db *sql.DB, table string) (bool, bool) {
	var exists int
	err := db.QueryRow(`SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true
	}
	if err != nil {
		return false, false
	}
	return true, true
}

func t3CodeRank(threadID string, base int) int {
	if strings.HasPrefix(threadID, "import:") {
		return 1
	}
	return base
}

func readT3CodeV2(db *sql.DB, add func(id, threadID, name string, rank int)) bool {
	rows, err := db.Query(`SELECT thread_id, title, COALESCE(active_provider_thread_id, '') FROM orchestration_v2_projection_threads WHERE deleted_at IS NULL AND title != ''`)
	if err != nil {
		return false
	}
	for rows.Next() {
		var threadID, rawTitle, activePT string
		if rows.Scan(&threadID, &rawTitle, &activePT) != nil {
			rows.Close()
			return false
		}
		name := title(rawTitle)
		if threadID == "" || name == "" {
			continue
		}
		add(threadID, threadID, name, t3CodeRank(threadID, 4))
		if activePT != "" {
			add(activePT, threadID, name, t3CodeRank(threadID, 3))
		}
	}
	if rows.Err() != nil {
		rows.Close()
		return false
	}
	rows.Close()

	hasPT, ok := t3CodeHasTable(db, "orchestration_v2_projection_provider_threads")
	if !ok {
		return false
	}
	if hasPT {
		ptRows, err := db.Query(`SELECT pt.provider_thread_id, pt.thread_id, COALESCE(pt.payload_json, ''), t.title, COALESCE(t.active_provider_thread_id, '')
			FROM orchestration_v2_projection_provider_threads pt
			JOIN orchestration_v2_projection_threads t ON pt.thread_id = t.thread_id
			WHERE t.deleted_at IS NULL AND t.title != ''`)
		if err != nil {
			return false
		}
		for ptRows.Next() {
			var ptID, threadID, payload, rawTitle, activePT string
			if ptRows.Scan(&ptID, &threadID, &payload, &rawTitle, &activePT) != nil {
				ptRows.Close()
				return false
			}
			name := title(rawTitle)
			if threadID == "" || name == "" {
				continue
			}
			rank := 2
			if activePT != "" && ptID == activePT {
				rank = 3
			}
			rank = t3CodeRank(threadID, rank)
			add(ptID, threadID, name, rank)
			if nativeID := gjson.Get(payload, "nativeThreadRef.nativeId").String(); nativeID != "" {
				add(nativeID, threadID, name, rank)
			}
		}
		if ptRows.Err() != nil {
			ptRows.Close()
			return false
		}
		ptRows.Close()
	}

	return readT3CodeRuntime(db, "orchestration_v2_projection_threads", add)
}

func readT3CodeV1(db *sql.DB, add func(id, threadID, name string, rank int)) bool {
	rows, err := db.Query(`SELECT thread_id, title FROM projection_threads WHERE deleted_at IS NULL AND title != ''`)
	if err != nil {
		return false
	}
	for rows.Next() {
		var threadID, rawTitle string
		if rows.Scan(&threadID, &rawTitle) != nil {
			rows.Close()
			return false
		}
		name := title(rawTitle)
		if threadID == "" || name == "" {
			continue
		}
		add(threadID, threadID, name, t3CodeRank(threadID, 4))
	}
	if rows.Err() != nil {
		rows.Close()
		return false
	}
	rows.Close()

	hasPTS, ok := t3CodeHasTable(db, "projection_thread_sessions")
	if !ok {
		return false
	}
	if hasPTS {
		sRows, err := db.Query(`SELECT s.thread_id, COALESCE(s.provider_session_id, ''), COALESCE(s.provider_thread_id, ''), t.title
			FROM projection_thread_sessions s
			JOIN projection_threads t ON s.thread_id = t.thread_id
			WHERE t.deleted_at IS NULL AND t.title != ''`)
		if err != nil {
			return false
		}
		for sRows.Next() {
			var threadID, psID, ptID, rawTitle string
			if sRows.Scan(&threadID, &psID, &ptID, &rawTitle) != nil {
				sRows.Close()
				return false
			}
			name := title(rawTitle)
			if threadID == "" || name == "" {
				continue
			}
			rank := t3CodeRank(threadID, 2)
			add(psID, threadID, name, rank)
			add(ptID, threadID, name, rank)
		}
		if sRows.Err() != nil {
			sRows.Close()
			return false
		}
		sRows.Close()
	}

	return readT3CodeRuntime(db, "projection_threads", add)
}

func readT3CodeRuntime(db *sql.DB, threadsTable string, add func(id, threadID, name string, rank int)) bool {
	hasRT, ok := t3CodeHasTable(db, "provider_session_runtime")
	if !ok {
		return false
	}
	if !hasRT {
		return true
	}
	rows, err := db.Query(`SELECT r.thread_id, COALESCE(r.resume_cursor_json, ''), t.title
		FROM provider_session_runtime r
		JOIN ` + threadsTable + ` t ON r.thread_id = t.thread_id
		WHERE t.deleted_at IS NULL AND t.title != ''`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var threadID, cursor, rawTitle string
		if rows.Scan(&threadID, &cursor, &rawTitle) != nil {
			return false
		}
		name := title(rawTitle)
		if threadID == "" || name == "" || cursor == "" {
			continue
		}
		rank := t3CodeRank(threadID, 2)
		if tid := gjson.Get(cursor, "threadId").String(); tid != "" && tid != threadID && !strings.HasPrefix(tid, "import:") {
			add(tid, threadID, name, rank)
		}
		if resume := gjson.Get(cursor, "resume").String(); resume != "" && resume != threadID {
			add(resume, threadID, name, rank)
		}
	}
	return rows.Err() == nil
}
