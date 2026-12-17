package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
		return `{"clients":[{"id":"codex","name":"Codex CLI","stage":"available","configuration":` + config + `}]}`
	}

	answer = row(`{"condition":"misconfigured","provider":"switcher","provider_known":true,"base_url":"http://127.0.0.1:8786/codex/v1","scope":"inspected_user_file","expected_url":"http://127.0.0.1:8787/codex/v1","ownership":"tracked","install_action":"update","restore_action":"restore","outdated":true}`)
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
	for key, want := range map[string]any{"condition": "misconfigured", "scope": "inspected_user_file", "install_action": "update", "restore_action": "restore",
		"ownership": "tracked", "expected_url": "http://127.0.0.1:8787/codex/v1", "outdated": true} {
		if config[key] != want {
			t.Fatalf("%s = %v, want %v in %s", key, config[key], want, out)
		}
	}
	// The table states facts, with the address in the file; the actions are
	// in the --json status, not in the table.
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "needs update") || !strings.Contains(out, "Codex asks for its own login") ||
		!strings.Contains(out, "selects Switcher (http://127.0.0.1:8786/codex/v1)") || strings.Contains(out, "offers") || strings.Contains(out, "switcher setup") {
		t.Fatalf("table:\n%s", out)
	}

	answer = row(`{"condition":"misconfigured","provider":"switcher","provider_known":true,"ownership":"legacy_candidate","restore_action":"remove_legacy","outdated":true}`)
	if _, out, _ = run(t, srv.URL, "", "setup"); !strings.Contains(out, "with no [model_providers.switcher] table") || strings.Contains(out, "offers") {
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

	answer = row(`{"condition":"ready","ownership":"tracked","restore_action":"restore"}`)
	if _, out, _ = run(t, srv.URL, "", "setup", "--json"); strings.Contains(out, "outdated") {
		t.Fatalf("a current entry reported as outdated: %s", out)
	}
}
