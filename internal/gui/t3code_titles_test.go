package gui

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/sessions"
	"github.com/yetone/magpie/internal/usage"
)

const t3CodePageSchema = `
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
);`

// TestT3CodeTitlesOnPages verifies that Sessions, Routing and Context prefer the
// local T3 Code thread title for both t3code gateway rows and matched Codex
// sessions, pick up renames without a gateway call, and preserve fallbacks for
// remote or unmatched records (#8070).
func TestT3CodeTitlesOnPages(t *testing.T) {
	h := sandboxHome(t)
	t3Home := filepath.Join(h, ".t3")
	t.Setenv("T3CODE_HOME", t3Home)
	t.Setenv("CODEX_HOME", filepath.Join(h, ".codex"))
	sessions.Reset()
	t.Cleanup(sessions.Reset)

	userdata := filepath.Join(t3Home, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(userdata, "statev2.sqlite")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	const (
		t3ThreadID  = "55c06bc6-cf3b-4a29-bc91-8f792b78dde3"
		gwSessionID = "01a22116-dc7c-77a1-a14f-877553226c3a"
		codexID     = "01a22511-57e7-75f2-ad5a-bf5a387fcea8"
		remoteID    = "01a22999-1111-7222-8333-444444444444"
	)

	for _, q := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_autocheckpoint=0",
		t3CodePageSchema,
		`INSERT INTO orchestration_v2_projection_threads (thread_id, title, active_provider_thread_id) VALUES ('` + t3ThreadID + `', 'Example project investigation', 'pt-codex')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-gw', '` + t3ThreadID + `', 'codex', '{"nativeThreadRef":{"nativeId":"` + gwSessionID + `"}}')`,
		`INSERT INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, provider, payload_json) VALUES ('pt-codex', '` + t3ThreadID + `', 'codex', '{"nativeThreadRef":{"nativeId":"` + codexID + `"}}')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// Local Codex session linked to the same T3 Code thread, with a stale Codex index title.
	codexDir := filepath.Join(h, ".codex", "sessions", "2026", "11", "28")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := `{"timestamp":"2026-11-28T10:00:00Z","type":"session_meta","payload":{"id":"` + codexID + `","timestamp":"2026-11-28T10:00:00Z","cwd":"/work"}}` + "\n" +
		`{"timestamp":"2026-11-28T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Initial Codex message"}]}}` + "\n" +
		`{"timestamp":"2026-11-28T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "rollout-2026-11-28T10-00-00-"+codexID+".jsonl"), []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h, ".codex", "session_index.jsonl"), []byte(`{"id":"`+codexID+`","thread_name":"Old Codex index title","updated_at":"2026-11-28T10:00:05Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().Add(-time.Hour)
	usage.Append(usage.Record{Time: now, Agent: "t3code", Session: gwSessionID, Provider: "codex", Model: "gpt-6.2-sol", Input: 40, Output: 9, Status: 200})
	usage.Append(usage.Record{Time: now.Add(-time.Minute), Agent: "t3code", Session: remoteID, Provider: "codex", Model: "gpt-6.2-sol", Input: 30, Output: 5, Status: 200})
	if err := sessions.SetGatewayRecording(true, false); err != nil {
		t.Fatal(err)
	}
	if err := sessions.SaveGatewayTurn(sessions.GatewayTurn{
		Agent: "t3code", Session: gwSessionID, Time: now,
		Input: []sessions.Part{{Role: "user", Kind: "text", Text: "Analyze this rollout and produce JSON"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := sessions.SaveGatewayTurn(sessions.GatewayTurn{
		Agent: "t3code", Session: remoteID, Time: now.Add(-time.Minute),
		Input: []sessions.Part{{Role: "user", Kind: "text", Text: "Remote T3 prompt fallback"}},
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	sessionRoutes(mux, folderOnly{})
	sessionManageRoutes(mux, folderOnly{})
	traceRoutes(mux)

	check := func(wantTitle string) {
		t.Helper()
		for _, path := range []string{
			"/api/sessions",
			"/api/sessions/manage?agent=t3code",
			"/api/sessions/one?key=t3code:" + gwSessionID,
			"/api/sessions/one?key=codex:" + codexID,
		} {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
			if w.Code != 200 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			var out struct {
				sessions.Session
				Sessions []sessions.Session `json:"sessions"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.ID != "" {
				out.Sessions = []sessions.Session{out.Session}
			}
			titlesByKey := map[string]string{}
			for _, s := range out.Sessions {
				titlesByKey[s.Agent+"|"+s.ID] = s.Title
			}
			if strings.Contains(path, "codex:") {
				if got := titlesByKey["codex|"+codexID]; got != wantTitle {
					t.Fatalf("%s: codex title = %q, want %q", path, got, wantTitle)
				}
			} else {
				if got := titlesByKey["t3code|"+gwSessionID]; got != wantTitle {
					t.Fatalf("%s: t3code gateway title = %q, want %q", path, got, wantTitle)
				}
				if !strings.Contains(path, "/one?") {
					if got := titlesByKey["t3code|"+remoteID]; got != "Remote T3 prompt fallback" {
						t.Fatalf("%s: remote fallback title = %q", path, got)
					}
				}
				if path == "/api/sessions" {
					if got := titlesByKey["codex|"+codexID]; got != wantTitle {
						t.Fatalf("%s: local codex title = %q, want %q", path, got, wantTitle)
					}
				}
			}
		}

		// Routing session-titles: both sessions (t3code) and ids/groups (codex).
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/gateway/session-titles", strings.NewReader(`{"sessions":["t3code:`+gwSessionID+`","t3code:`+remoteID+`"]}`)))
		var sessResp struct {
			Titles map[string]string `json:"titles"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sessResp) != nil {
			t.Fatalf("session-titles(sessions): %d %s", w.Code, w.Body)
		}
		if sessResp.Titles["t3code:"+gwSessionID] != wantTitle || sessResp.Titles["t3code:"+remoteID] != "Remote T3 prompt fallback" {
			t.Fatalf("session-titles(sessions) = %+v", sessResp.Titles)
		}

		w2 := httptest.NewRecorder()
		mux.ServeHTTP(w2, httptest.NewRequest("POST", "/api/gateway/session-titles", strings.NewReader(`{"ids":["`+codexID+`"],"groups":true}`)))
		var codexResp struct {
			Names map[string]string `json:"names"`
		}
		if w2.Code != 200 || json.Unmarshal(w2.Body.Bytes(), &codexResp) != nil {
			t.Fatalf("session-titles(groups): %d %s", w2.Code, w2.Body)
		}
		if codexResp.Names[codexID] != wantTitle {
			t.Fatalf("session-titles(groups) = %+v, want %q", codexResp.Names, wantTitle)
		}

		// Context page sessions.
		ctxTitles := map[string]string{}
		for _, s := range contextOf([]gateway.Route{
			ctxRoute(1, "t3code", gwSessionID, 20000, 1000, 200000, 0),
			ctxRoute(2, "codex", codexID, 20000, 1000, 200000, 0),
			ctxRoute(3, "t3code", remoteID, 20000, 1000, 200000, 0),
		}, 7).Sessions {
			ctxTitles[s.Agent+"|"+s.Key] = s.Title
		}
		if ctxTitles["t3code|"+gwSessionID] != wantTitle || ctxTitles["codex|"+codexID] != wantTitle || ctxTitles["t3code|"+remoteID] != "" {
			t.Fatalf("context titles = %+v", ctxTitles)
		}
	}

	check("Example project investigation")

	// Rename inside T3 Code (WAL only); Reset simulates the 1s hold elapsing.
	if _, err := db.Exec(`UPDATE orchestration_v2_projection_threads SET title = 'Renamed T3 investigation' WHERE thread_id = ?`, t3ThreadID); err != nil {
		t.Fatal(err)
	}
	sessions.Reset()
	check("Renamed T3 investigation")
}
