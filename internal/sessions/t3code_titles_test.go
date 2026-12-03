package sessions

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

const t3CodeV2Schema = `
CREATE TABLE orchestration_v2_projection_threads (
	thread_id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT 'p1',
	title TEXT NOT NULL,
	default_provider TEXT NOT NULL DEFAULT 'codex',
	runtime_mode TEXT NOT NULL DEFAULT 'full-access',
	interaction_mode TEXT NOT NULL DEFAULT 'default',
	active_provider_thread_id TEXT,
	created_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	updated_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	archived_at TEXT,
	deleted_at TEXT,
	payload_json TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE orchestration_v2_projection_provider_threads (
	provider_thread_id TEXT PRIMARY KEY,
	thread_id TEXT,
	owner_node_id TEXT,
	provider TEXT NOT NULL DEFAULT 'codex',
	provider_session_id TEXT,
	status TEXT NOT NULL DEFAULT 'idle',
	first_run_ordinal INTEGER,
	last_run_ordinal INTEGER,
	updated_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	payload_json TEXT NOT NULL
);
CREATE TABLE provider_session_runtime (
	thread_id TEXT PRIMARY KEY,
	provider_name TEXT NOT NULL DEFAULT 'claudeAgent',
	adapter_key TEXT NOT NULL DEFAULT 'claudeAgent',
	runtime_mode TEXT NOT NULL DEFAULT 'full-access',
	status TEXT NOT NULL DEFAULT 'idle',
	last_seen_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	resume_cursor_json TEXT,
	runtime_payload_json TEXT
);`

const t3CodeV1Schema = `
CREATE TABLE projection_threads (
	thread_id TEXT PRIMARY KEY,
	project_id TEXT NOT NULL DEFAULT 'p1',
	title TEXT NOT NULL,
	created_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	updated_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z',
	deleted_at TEXT
);
CREATE TABLE projection_thread_sessions (
	thread_id TEXT PRIMARY KEY,
	status TEXT NOT NULL DEFAULT 'ready',
	provider_name TEXT,
	provider_session_id TEXT,
	provider_thread_id TEXT,
	active_turn_id TEXT,
	last_error TEXT,
	updated_at TEXT NOT NULL DEFAULT '2026-11-28T00:00:00Z'
);`

func TestT3CodeTitlesNameSessions(t *testing.T) {
	setup(t)
	t3Home := t.TempDir()
	t.Setenv("T3CODE_HOME", t3Home)
	held := t3CodeTitlesHeld
	t3CodeTitlesHeld = 0
	t.Cleanup(func() { t3CodeTitlesHeld = held; Reset() })

	userdata := filepath.Join(t3Home, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	v2Path := filepath.Join(userdata, "statev2.sqlite")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(v2Path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	const (
		threadID     = "55c06bc6-cf3b-4a29-bc91-8f792b78dde3"
		codexNative  = "01a22511-57e7-75f2-ad5a-bf5a387fcea8"
		claudeNative = "1cd33173-6791-4624-ae3b-593d9afcf4c2"
		agyNative    = "0e4ee86d-ae62-4371-95fa-5d70d59e117d"
		deletedID    = "aa0ea2fb-64d6-4717-b19a-9f103fd88469"
		ambigNative  = "22222222-3333-4444-8555-666666666666"
		importNative = "33333333-4444-4555-8666-777777777777"
		v1Thread     = "44444444-5555-4666-8777-888888888888"
		v1Native     = "55555555-6666-4777-8888-999999999999"
	)

	stmts := []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_autocheckpoint=0",
		t3CodeV2Schema,
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title, active_provider_thread_id) VALUES ('` + threadID + `', 'Example project investigation', 'pt-codex')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-codex', '` + threadID + `', 'codex', '{"nativeThreadRef":{"nativeId":"` + codexNative + `"}}')`,
		// Same thread owning two antigravity provider_thread rows for the same nativeId must not conflict.
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-agy-1', '` + threadID + `', 'antigravity', '{"nativeThreadRef":{"nativeId":"` + agyNative + `"}}')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-agy-2', '` + threadID + `', 'antigravity', '{"nativeThreadRef":{"nativeId":"` + agyNative + `"}}')`,
		// Runtime cursor linking a Claude Code session to the same thread.
		`INSERT INTO provider_session_runtime (thread_id, provider_name, resume_cursor_json) VALUES ('` + threadID + `', 'claudeAgent', '{"threadId":"import:claudeAgent:` + claudeNative + `","resume":"` + claudeNative + `"}')`,
		// Deleted thread must be ignored.
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title, deleted_at) VALUES ('dead-thread', 'Deleted thread', '2026-12-01T00:00:00Z')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-dead', 'dead-thread', 'codex', '{"nativeThreadRef":{"nativeId":"` + deletedID + `"}}')`,
		// Ambiguous nativeId claimed by two distinct active threads with different titles.
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title) VALUES ('ambig-a', 'Thread A')`,
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title) VALUES ('ambig-b', 'Thread B')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-amb-a', 'ambig-a', 'codex', '{"nativeThreadRef":{"nativeId":"` + ambigNative + `"}}')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-amb-b', 'ambig-b', 'codex', '{"nativeThreadRef":{"nativeId":"` + ambigNative + `"}}')`,
		// Non-import thread outranks an import:* thread sharing the same nativeId.
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title) VALUES ('import:codex:` + importNative + `', 'Imported title')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-imp', 'import:codex:` + importNative + `', 'codex', '{"nativeThreadRef":{"nativeId":"` + importNative + `"}}')`,
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title, active_provider_thread_id) VALUES ('real-thread', 'Current T3 title', 'pt-real')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-real', 'real-thread', 'codex', '{"nativeThreadRef":{"nativeId":"` + importNative + `"}}')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if fi, err := os.Stat(v2Path + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("expected uncheckpointed WAL file, got err=%v", err)
	}

	// Also verify v1 state.sqlite under dev/ works alongside v2.
	devDir := filepath.Join(t3Home, "dev")
	if err := os.MkdirAll(devDir, 0o700); err != nil {
		t.Fatal(err)
	}
	v1DB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(devDir, "state.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer v1DB.Close()
	for _, q := range []string{
		t3CodeV1Schema,
		`INSERT INTO projection_threads (thread_id, title) VALUES ('` + v1Thread + `', 'Legacy v1 title')`,
		`INSERT INTO projection_thread_sessions (thread_id, provider_name, provider_session_id, provider_thread_id) VALUES ('` + v1Thread + `', 'codex', '` + v1Native + `', '` + v1Native + `')`,
	} {
		if _, err := v1DB.Exec(q); err != nil {
			t.Fatalf("v1 %s: %v", q, err)
		}
	}

	before := folderState(t, userdata)

	// Gateway rows (t3code and codex) prefer T3 Code's thread title over gateway prompt or ID.
	ext := []ExternalSession{
		{Agent: "t3code", ID: codexNative, Title: "Analyze this rollout and produce JSON", Last: time.Unix(6, 0)},
		{Agent: "codex", ID: codexNative, Title: "Analyze this rollout and produce JSON", Last: time.Unix(5, 0)},
		{Agent: "t3code", ID: deletedID, Title: "Fallback gateway prompt", Last: time.Unix(4, 0)},
		{Agent: "t3code", ID: ambigNative, Title: "Fallback on ambiguity", Last: time.Unix(3, 0)},
		{Agent: "t3code", ID: importNative, Last: time.Unix(2, 0)},
		{Agent: "t3code", ID: v1Native, Last: time.Unix(1, 0)},
	}
	got := MergeExternal(nil, ext)
	want := map[string]string{
		"t3code|" + codexNative:  "Example project investigation",
		"codex|" + codexNative:   "Example project investigation",
		"t3code|" + deletedID:    "Fallback gateway prompt",
		"t3code|" + ambigNative:  "Fallback on ambiguity",
		"t3code|" + importNative: "Current T3 title",
		"t3code|" + v1Native:     "Legacy v1 title",
	}
	for _, s := range got {
		if w := want[s.Agent+"|"+s.ID]; s.Title != w {
			t.Errorf("%s|%s titled %q, want %q", s.Agent, s.ID, s.Title, w)
		}
	}
	if after := folderState(t, userdata); after != before {
		t.Fatalf("T3 Code folder changed during read:\n%s\n->\n%s", before, after)
	}

	// Local Codex rollout file linked to the T3 Code thread also gets T3 Code's title,
	// overriding Codex's session_index.jsonl title, and invalidates keptList on rename.
	codexHome := CodexDir()
	rolloutDir := filepath.Join(codexHome, "sessions", "2026", "11", "28")
	if err := os.MkdirAll(rolloutDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rolloutPath := filepath.Join(rolloutDir, "rollout-2026-11-28T10-00-00-"+codexNative+".jsonl")
	rollout := `{"timestamp":"2026-11-28T10:00:00Z","type":"session_meta","payload":{"id":"` + codexNative + `","timestamp":"2026-11-28T10:00:00Z","cwd":"/work"}}` + "\n" +
		`{"timestamp":"2026-11-28T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Raw Codex prompt"}]}}` + "\n" +
		`{"timestamp":"2026-11-28T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}}` + "\n"
	if err := os.WriteFile(rolloutPath, []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "session_index.jsonl"), []byte(`{"id":"`+codexNative+`","thread_name":"Stale Codex index title","updated_at":"2026-11-28T10:00:05Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	findListed := func(id string) (Session, bool) {
		for _, s := range List(All) {
			if s.Agent == "codex" && s.ID == id {
				return s, true
			}
		}
		return Session{}, false
	}
	if gotOne, ok := findListed(codexNative); !ok || gotOne.Title != "Example project investigation" {
		t.Fatalf("local Codex row = %+v (ok=%v), want Example project investigation", gotOne, ok)
	}
	if gotOne, ok := Get("codex:" + codexNative); !ok || gotOne.Title != "Example project investigation" {
		t.Fatalf("Get(codex) = %+v (ok=%v)", gotOne, ok)
	}

	// Renaming the thread in T3 Code updates Titles, List, and MergeExternal without
	// changing Codex files or sending gateway requests.
	if _, err := db.Exec(`UPDATE orchestration_v2_projection_threads SET title = 'Renamed in T3 Code' WHERE thread_id = ?`, threadID); err != nil {
		t.Fatal(err)
	}
	if gotOne, ok := findListed(codexNative); !ok || gotOne.Title != "Renamed in T3 Code" {
		t.Fatalf("List after rename = %+v (ok=%v), want Renamed in T3 Code", gotOne, ok)
	}
	keys := []string{"t3code:" + codexNative, "codex:" + codexNative, "claude:" + claudeNative, "agy:" + agyNative, "t3code:" + deletedID, "t3code:" + ambigNative}
	gotTitles := Titles(keys)
	for _, k := range keys[:4] {
		if gotTitles[k] != "Renamed in T3 Code" {
			t.Errorf("Titles[%q] = %q, want Renamed in T3 Code", k, gotTitles[k])
		}
	}
	for _, k := range keys[4:] {
		if v, ok := gotTitles[k]; ok {
			t.Errorf("Titles[%q] = %q, want absent", k, v)
		}
	}

	// Gateway mode (OwnOff) disables reading T3 Code's local database.
	off := func() bool { return true }
	OwnOff.Store(&off)
	t.Cleanup(func() { OwnOff.Store(nil) })
	if gotOff := T3CodeTitles([]string{codexNative}); len(gotOff) != 0 {
		t.Fatalf("OwnOff returned %v, want empty", gotOff)
	}
	OwnOff.Store(nil)

	// An unreadable/corrupt database keeps previously read names standing.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(v2Path + "-wal")
	_ = os.Remove(v2Path + "-shm")
	if err := os.WriteFile(v2Path, []byte("not a sqlite file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if kept := T3CodeTitles([]string{codexNative})[codexNative]; kept != "Renamed in T3 Code" {
		t.Fatalf("corrupt db cleared previous title: got %q", kept)
	}
	if !reflect.DeepEqual(T3CodeTitles([]string{agyNative}), map[string]string{agyNative: "Renamed in T3 Code"}) {
		t.Fatalf("expected cached map to remain intact on unreadable db")
	}
}
