package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/cli"
	"switcher/internal/codexcfg"
	"switcher/internal/settings"
)

// runCLI runs the switcher command against a server, as an agent would.
func runCLI(t *testing.T, url string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := cli.Run(args, cli.Options{Port: 8787, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			if k == "CODEX_HOME" {
				return os.Getenv(k)
			}
			if k == "SWITCHER_URL" {
				return url
			}
			return ""
		}})
	return code, out.String(), errOut.String()
}

// Codex's config lost its top-level provider line but keeps Switcher's
// recorded entry. Status offers only the undo; the skill follows what status
// offers, so undo works and the reselect it does not offer is refused.
func TestCLIFollowsWhatCodexStatusOffers(t *testing.T) {
	configPath := filepath.Join(codexTempDir(t), "config.toml")
	t.Setenv("CODEX_HOME", filepath.Dir(configPath))
	if err := os.WriteFile(configPath, []byte(`model = "gpt-5"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: configPath, Port: 9123}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if code, out, errOut := runCLI(t, srv.URL, "setup", "codex", "--json"); code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, errOut)
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, bytes.Replace(raw, []byte(`model_provider = "switcher"`+"\n"), nil, 1), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, srv.URL, "setup", "--json")
	if code != 0 {
		t.Fatalf("status: %d %s", code, errOut)
	}
	var status struct {
		Clients []struct {
			ID            string         `json:"id"`
			Configuration map[string]any `json:"configuration"`
		} `json:"clients"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	for _, c := range status.Clients {
		if c.ID == "codex" {
			config = c.Configuration
		}
	}
	if config["condition"] != "not_selected" || !hasAction(config, "restore") || len(config["offers"].([]any)) != 1 {
		t.Fatalf("status without a provider line: %v", config)
	}
	if code, _, _ := runCLI(t, srv.URL, "setup", "codex", "--reselect", "--json"); code == 0 {
		t.Fatal("a reselect status does not offer went through")
	}
	if code, out, errOut := runCLI(t, srv.URL, "setup", "codex", "--undo", "--json"); code != 0 {
		t.Fatalf("the offered undo: %d %s %s", code, out, errOut)
	}
	if got, _ := os.ReadFile(configPath); strings.Contains(string(got), "switcher") || !strings.Contains(string(got), `model = "gpt-5"`) {
		t.Fatalf("after undo: %q", got)
	}
	// Reconnecting, when the user asks, is ordinary setup.
	if code, out, errOut := runCLI(t, srv.URL, "setup", "codex", "--json"); code != 0 || !strings.Contains(out, `"condition":"ready"`) {
		t.Fatalf("setup after undo: %d %s %s", code, out, errOut)
	}
	if got := codexcfg.Check(configPath, 9123); got.Condition != "ready" {
		t.Fatalf("after reconnecting: %+v", got)
	}
}

// An update of Codex's entry stopped partway, and the user has since picked
// another provider: setup says so and leaves it, then runs only when asked.
func TestCLIDoesNotResumeASetupTheUserTookOut(t *testing.T) {
	configPath := filepath.Join(codexTempDir(t), "config.toml")
	t.Setenv("CODEX_HOME", filepath.Dir(configPath))
	if err := codexcfg.InstallAt(configPath, 8787); err != nil {
		t.Fatal(err)
	}
	recordPath := configPath + ".switcher-state.json"
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"phase": "active",`), []byte(`"phase": "prepared", "target_port": 9123, "source_digest": "a", "target_digest": "b",`), 1)
	raw = bytes.Replace(raw, []byte(`"operation": ""`), []byte(`"operation": "update"`), 1)
	if err := os.WriteFile(recordPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	const mine = "model_provider = \"mine\"\n"
	if err := os.WriteFile(configPath, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: configPath, Port: 9123}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	code, out, errOut := runCLI(t, srv.URL, "setup", "codex", "--json")
	if code == 0 || !strings.Contains(out+errOut, "no longer has Switcher in it") {
		t.Fatalf("resumed setup: %d %s %s", code, out, errOut)
	}
	if got, _ := os.ReadFile(configPath); string(got) != mine {
		t.Fatalf("the user's provider was replaced: %q", got)
	}
	if got := codexcfg.Check(configPath, 9123); got.Condition != "other_provider" {
		t.Fatalf("afterwards: %+v", got)
	}
}

// Three quote marks in a row are their own refusal, named with their
// line; an unfinished multiline string is invalid TOML.
func TestCLIReportsTripleQuotesOnTheirOwn(t *testing.T) {
	configPath := filepath.Join(codexTempDir(t), "config.toml")
	t.Setenv("CODEX_HOME", filepath.Dir(configPath))
	const instructions = "developer_instructions = \"\"\"\nBe brief.\n\"\"\"\n"
	if err := os.WriteFile(configPath, []byte(instructions), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: configPath, Port: 8787}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	code, out, errOut := runCLI(t, srv.URL, "setup", "--json")
	if code != 0 || !strings.Contains(out, `"condition":"triple_quotes"`) || !strings.Contains(out, `"line":1`) {
		t.Fatalf("status: %d %s %s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, srv.URL, "setup", "codex", "--json")
	if code == 0 || !strings.Contains(out+errOut, "three quote marks in a row on line 1") || strings.Contains(out+errOut, "remove both") {
		t.Fatalf("setup: %d %s %s", code, out, errOut)
	}
	if got, _ := os.ReadFile(configPath); string(got) != instructions {
		t.Fatalf("changed: %q", got)
	}
	if err := os.WriteFile(configPath, []byte("developer_instructions = \"\"\"\nBe brief.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI(t, srv.URL, "setup", "codex", "--json")
	if code == 0 || !strings.Contains(out+errOut, "is not valid TOML") {
		t.Fatalf("unfinished string: %d %s %s", code, out, errOut)
	}
}
