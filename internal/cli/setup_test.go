package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// An older Switcher's Codex entry is reported to agents, in JSON and in the
// table, with what repairs it.
func TestSetupReportsAnOlderCodexEntry(t *testing.T) {
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /api/cli-setup" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	row := func(config string) string {
		return `{"codex_guarded_edits":true,"clients":[{"id":"codex","name":"Codex CLI","stage":"available","configuration":` + config + `}]}`
	}

	answer = row(`{"condition":"misconfigured","provider":"switcher","provider_known":true,"base_url":"http://127.0.0.1:8786/codex/v1","scope":"inspected_user_file","expected_url":"http://127.0.0.1:8787/codex/v1","ownership":"tracked","offers":[{"action":"update","label":"Update Codex config","command":"switcher setup codex","outcome":{"condition":"ready"}},{"action":"restore","label":"Undo","command":"switcher setup codex --undo","outcome":{"condition":"missing"}}],"outdated":true}`)
	code, out, errOut := run(t, srv.URL, "", "setup", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	var got struct {
		Clients []struct {
			Configuration map[string]any `json:"configuration"`
		} `json:"clients"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	config := got.Clients[0].Configuration
	for key, want := range map[string]any{"condition": "misconfigured", "scope": "inspected_user_file",
		"ownership": "tracked", "expected_url": "http://127.0.0.1:8787/codex/v1", "outdated": true} {
		if config[key] != want {
			t.Fatalf("%s = %v, want %v in %s", key, config[key], want, out)
		}
	}
	if offers := config["offers"].([]any); len(offers) != 2 || offers[0].(map[string]any)["outcome"].(map[string]any)["condition"] != "ready" {
		t.Fatalf("offers: %v", offers)
	}
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "needs update") || !strings.Contains(out, "Codex asks for its own login") ||
		!strings.Contains(out, "selects Switcher (http://127.0.0.1:8786/codex/v1)") || !strings.Contains(out, "offers: switcher setup codex (Update Codex config), switcher setup codex --undo (Undo)") {
		t.Fatalf("table:\n%s", out)
	}

	answer = row(`{"condition":"misconfigured","provider":"switcher","provider_known":true,"ownership":"legacy_candidate","offers":[{"action":"remove_legacy","command":"switcher setup codex --remove-legacy","label":"Remove legacy entry"}],"outdated":true}`)
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "with no [model_providers.switcher] table") || !strings.Contains(out, "offers: switcher setup codex --remove-legacy") {
		t.Fatalf("legacy table:\n%s", out)
	}

	// A file that did not parse selects nothing the table can know.
	answer = row(`{"condition":"invalid","ownership":"none"}`)
	if _, out, _ = run(t, srv.URL, "", "setup"); strings.Contains(out, "selects") || strings.Contains(out, "model_provider line") {
		t.Fatalf("invalid table:\n%s", out)
	}

	// Handed back: the table says so.
	answer = row(`{"condition":"other_provider","ownership":"none","provider":"openai","provider_known":true,"handed_back":true}`)
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "Switcher is handed back") {
		t.Fatalf("handed back table:\n%s", out)
	}

	// Fixing the file is not a reason to set Codex up: with three quote marks
	// in a row the status offers nothing, and the table names no command.
	answer = row(`{"condition":"triple_quotes","ownership":"conflict","provider":"openai","provider_known":true,"line":4}`)
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "three quote marks in a row on line 4") || !strings.Contains(out, `selects "openai"`) || strings.Contains(out, "switcher setup") {
		t.Fatalf("multiline table:\n%s", out)
	}

	answer = row(`{"condition":"ready","ownership":"tracked","offers":[{"action":"restore"}]}`)
	if _, out, _ = run(t, srv.URL, "", "setup", "--json"); strings.Contains(out, "outdated") {
		t.Fatalf("a current entry reported as outdated: %s", out)
	}
}

func TestSetupRejectsCombinedActionsBeforeDispatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Errorf("dispatched %s", r.URL.Path) }))
	defer srv.Close()
	flags := []string{"--test", "--undo", "--remove-legacy", "--reselect"}
	for i, a := range flags {
		for j, b := range flags {
			if i == j {
				continue
			}
			if code, _, e := run(t, srv.URL, "", "setup", "codex", a, b, "--json"); code != exitUsage {
				t.Errorf("%s %s: %d %s", a, b, code, e)
			}
		}
	}
}

func TestInstallUsesSetupRoutes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("config_path") == "" {
			t.Error("missing CLI profile")
		}
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"route": r.URL.Path})
	}))
	defer srv.Close()
	for _, route := range []string{"install", "reselect"} {
		args := []string{"install", "--json"}
		if route == "reselect" {
			args = append(args, "--reselect")
		}
		code, out, e := run(t, srv.URL, "", args...)
		if code != 0 || !strings.Contains(out, "/api/cli-setup/codex/"+route+"/profile") {
			t.Fatalf("%v: %d %s %s", args, code, out, e)
		}
	}
	if code, _, _ := run(t, srv.URL, "", "install", "--undo"); code != exitUsage {
		t.Fatal("install accepted --undo")
	}
}

// A surviving 1.1.0 server ignores profile assertions on old edit routes.
func TestOldServerAndReplacement(t *testing.T) {
	var old atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/api/cli-setup" {
			if !old.Load() {
				io.WriteString(w, `{"codex_guarded_edits":true}`)
				return
			}
			io.WriteString(w, `{"codex":{"condition":"missing"},"clients":[]}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/profile") && r.URL.Path != "/api/handback/guarded" {
			t.Errorf("unguarded mutation: %s", r.URL.Path)
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if code, _, e := run(t, srv.URL, "", "setup", "--json"); code != 0 {
		t.Fatal(e)
	}
	old.Store(true)
	for _, args := range [][]string{{"setup"}, {"install"}, {"install", "--reselect"}, {"setup", "codex"}, {"setup", "codex", "--reselect"}, {"hand-back", "on", "--yes"}, {"hand-back", "off"}} {
		code, out, e := run(t, srv.URL, "", append(args, "--json")...)
		if code != exitFail || !strings.Contains(e, "hand-back") || !strings.Contains(out, "hand-back") {
			t.Errorf("%v: %d %s %s", args, code, out, e)
		}
	}
}
