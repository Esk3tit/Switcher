package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/handback"
	"switcher/internal/settings"
)

// codexAPI is a test Switcher for one Codex config, with hand-back wired to
// the same file.
func codexAPI(t *testing.T, path string) (*API, string) {
	t.Helper()
	t.Setenv("CODEX_HOME", filepath.Dir(path))
	a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: path, Port: 8787,
		Handback: handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787, nil)})}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return a, srv.URL
}

// codexConfiguration is the codex client's configuration from the status.
func codexConfiguration(t *testing.T, url string) map[string]any {
	t.Helper()
	code, out, errOut := runCLI(t, url, "setup", "--json")
	var answer struct {
		Clients []struct {
			ID            string
			Configuration map[string]any
		}
	}
	if code != 0 || json.Unmarshal([]byte(out), &answer) != nil {
		t.Fatalf("status: %d %s %s", code, out, errOut)
	}
	for _, client := range answer.Clients {
		if client.ID == "codex" {
			return client.Configuration
		}
	}
	t.Fatal("no codex client")
	return nil
}

// A file that does not parse selects nothing Switcher can know: a second
// model_provider line is not the first one's provider.
func TestCodexSelectionComesOnlyFromAParsedFile(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	writeConfig(t, path, "model_provider = \"openai\"\nmodel_provider = \"ollama\"\n")
	_, url := codexAPI(t, path)
	config := codexConfiguration(t, url)
	if config["condition"] != "invalid" || config["provider"] != nil || config["provider_known"] == true {
		t.Fatalf("status: %v", config)
	}
	for _, command := range [][]string{{"setup"}, {"setup", "codex"}, {"setup", "codex", "--undo"}} {
		_, out, errOut := runCLI(t, url, command...)
		if text := out + errOut; strings.Contains(text, "selects") || strings.Contains(text, "no model_provider line") {
			t.Errorf("%v reports a selection from a file that does not parse: %s", command, text)
		}
	}
	// A file that parses and has no provider line says so.
	writeConfig(t, path, "model = \"gpt-5\"\n")
	if config := codexConfiguration(t, url); config["provider_known"] != true || config["provider"] != nil {
		t.Fatalf("no line: %v", config)
	}
}

// The address a result names is the one in the file, not the one this
// Switcher would write.
func TestCodexResultsNameTheAddressInTheFile(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	// The user's own selection line, with no entry, comes back after undo.
	writeConfig(t, path, "model_provider = \"switcher\"\n")
	_, url := codexAPI(t, path)
	if code, out, errOut := runCLI(t, url, "setup", "codex"); code != 0 {
		t.Fatalf("setup: %d %s %s", code, out, errOut)
	}
	code, out, errOut := runCLI(t, url, "setup", "codex", "--undo")
	if code != 0 || strings.Contains(out+errOut, "http://") || !strings.Contains(out, "selects Switcher") {
		t.Fatalf("an address that is not in the file: %d %s %s", code, out, errOut)
	}
	writeConfig(t, path, "model_provider = \"openai\"\n")
	if code, out, errOut := runCLI(t, url, "setup", "codex"); code != 0 || !strings.Contains(out, "(http://127.0.0.1:8787/codex/v1)") {
		t.Fatalf("setup: %d %s %s", code, out, errOut)
	}
	replaceIn(t, path, "http://127.0.0.1:8787/codex/v1", "http://127.0.0.1:9999/codex/v1")
	if code, out, errOut := runCLI(t, url, "setup", "codex", "--reselect"); strings.Contains(out+errOut, ":8787") {
		t.Fatalf("reselect names this Switcher's address: %d %s %s", code, out, errOut)
	}
}

// Hand-back's refusals say what the file selects, as the server's do: they
// share one formatter.
func TestHandBackRefusalsNameTheSelection(t *testing.T) {
	// An interrupted undo with three quote marks in a comment.
	path := filepath.Join(codexTempDir(t), "config.toml")
	setUp(t, path, "model_provider = \"openai\"\n")
	interrupt(t, path, "restore")
	raw, _ := os.ReadFile(path)
	writeConfig(t, path, string(raw)+"# use ''' here\n")
	m := handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787, nil)})
	_, err := m.HandBack(context.Background())
	if err == nil || !strings.Contains(err.Error(), "selects Switcher") || !strings.Contains(err.Error(), "three quote marks in a row") {
		t.Fatalf("hand-back: %v", err)
	}

	// Handed back, then three quote marks added before setting up again.
	path = filepath.Join(codexTempDir(t), "config.toml")
	setUp(t, path, "model_provider = \"openai\"\n")
	m = handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787, nil)})
	if _, err := m.HandBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	raw, _ = os.ReadFile(path)
	writeConfig(t, path, string(raw)+"developer_instructions = 'Wrap SQL in \"\"\" delimiters'\n")
	status, _ := m.SetUp(context.Background())
	found := false
	for _, step := range status.Steps {
		if step.Tool == "codex" {
			found = true
			if !strings.Contains(step.Message, `selects "openai"`) || !strings.Contains(step.Message, "three quote marks in a row") {
				t.Fatalf("set up again: %q", step.Message)
			}
		}
	}
	if !found {
		t.Fatalf("no codex step: %+v", status.Steps)
	}
}

// A failure that is not one of the known refusals keeps its cause.
func TestCodexFailuresKeepTheirCause(t *testing.T) {
	dir := codexTempDir(t)
	path := filepath.Join(dir, "config.toml")
	writeConfig(t, path, "model_provider = \"openai\"\n")
	// The config path is a directory: Switcher cannot read it as a file.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	err := codexcfg.InstallAt(path, 8787)
	if err == nil {
		t.Fatal("installed into a directory")
	}
	const cause = "expected a user-owned regular file"
	if text := codexcfg.Explain(err, codexcfg.Check(path, 8787).Outcome); !strings.Contains(err.Error(), cause) || !strings.Contains(text, "("+cause+")") {
		t.Fatalf("the cause of %q is lost: %q", err, text)
	}
	_, url := codexAPI(t, path)
	if _, out, errOut := runCLI(t, url, "setup", "codex"); !strings.Contains(out+errOut, "("+cause+")") {
		t.Fatalf("server: %s %s", out, errOut)
	}
}

// While Switcher is handed back nothing offers or does pointing Codex at
// it, and hand-back's own way back still does.
func TestHandedBackCodexIsNotOfferedOrConfigured(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	setUp(t, path, "model_provider = \"openai\"\n")
	_, url := codexAPI(t, path)
	if code, out, errOut := runCLI(t, url, "hand-back", "on", "--yes"); code != 0 {
		t.Fatalf("hand back: %d %s %s", code, out, errOut)
	}
	config := codexConfiguration(t, url)
	if len(config["offers"].([]any)) != 0 || config["handed_back"] != true {
		t.Fatalf("status while handed back: %v", config)
	}
	before, _ := os.ReadFile(path)
	for _, command := range [][]string{{"setup", "codex"}, {"setup", "codex", "--reselect"}, {"install"}, {"install", "--reselect"}} {
		code, out, errOut := runCLI(t, url, command...)
		if code == 0 || !strings.Contains(out+errOut, "handed back") {
			t.Fatalf("%v while handed back: %d %s %s", command, code, out, errOut)
		}
		for _, rule := range codexMessageRules(t) {
			if rule.MatchString(strings.TrimPrefix(errOut, "switcher "+command[0]+": ")) {
				t.Errorf("the refusal names a next step (%s): %s", rule, errOut)
			}
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("changed while handed back:\n%s", after)
	}
	if code, out, errOut := runCLI(t, url, "hand-back", "off", "--yes"); code != 0 {
		t.Fatalf("set up again: %d %s %s", code, out, errOut)
	}
	if got := codexcfg.Check(path, 8787); got.Condition != "ready" {
		t.Fatalf("hand-back off did not point Codex at Switcher again: %+v", got)
	}
	if config := codexConfiguration(t, url); config["handed_back"] == true {
		t.Fatalf("still handed back: %v", config)
	}
}

func TestUndoBareSwitcherSelection(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	writeConfig(t, path, switcherLine)
	_, url := codexAPI(t, path)
	for _, flag := range []string{"--undo", "--remove-legacy"} {
		code, out, e := runCLI(t, url, "setup", "codex", flag)
		fact := codexcfg.Selection(codexcfg.Check(path, 8787).Outcome)
		if code == 0 || !strings.Contains(e, fact) || strings.Contains(e, "older Switcher") {
			t.Fatalf("%s: %d %s %s", flag, code, out, e)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != switcherLine {
			t.Fatalf("selection changed: %q %v", raw, err)
		}
	}
}

func TestCodexCommandsRefuseDifferentProfile(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	other := filepath.Join(codexTempDir(t), "other + #&?", "config.toml")
	if err := os.Mkdir(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	const managed = "model_provider = 'openai'\n"
	const requested = "model_provider = 'other'\n"
	writeConfig(t, path, managed)
	writeConfig(t, other, requested)
	_, url := codexAPI(t, path)
	t.Setenv("CODEX_HOME", filepath.Dir(other))
	rules := codexMessageRules(t)
	for _, args := range [][]string{
		{"install"}, {"install", "--reselect"},
		{"setup"}, {"setup", "codex"}, {"setup", "codex", "--reselect"},
		{"setup", "codex", "--test"},
	} {
		code, out, e := runCLI(t, url, append(args, "--json")...)
		var answer struct{ Error string }
		if code == 0 || json.Unmarshal([]byte(out), &answer) != nil || !strings.Contains(answer.Error, path) || !strings.Contains(answer.Error, other) {
			t.Errorf("%v profile mismatch: %d %s %s", args, code, out, e)
		}
		for _, rule := range rules {
			if rule.MatchString(answer.Error) {
				t.Errorf("not facts only: %s", answer.Error)
			}
		}
	}
	for file, want := range map[string]string{path: managed, other: requested} {
		data, err := os.ReadFile(file)
		entries, _ := os.ReadDir(filepath.Dir(file))
		if err != nil || string(data) != want || len(entries) != 1 {
			t.Errorf("changed %s: %q %v %v", file, data, entries, err)
		}
	}
}

func TestHandBackNamesBothProfiles(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	setUp(t, path, "")
	_, url := codexAPI(t, path)
	caller := filepath.Join(codexTempDir(t), "config.toml")
	writeConfig(t, caller, switcherLine)
	t.Setenv("CODEX_HOME", filepath.Dir(caller))
	code, out, e := runCLI(t, url, "hand-back", "on", "--yes", "--json")
	var got struct {
		Handback handback.Status
		Caller   struct {
			Path    string `json:"config_path"`
			Selects bool   `json:"still_selects_switcher"`
		} `json:"caller_codex"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || !got.Handback.HandedBack || got.Handback.CodexPath != path || !got.Caller.Selects || got.Caller.Path != caller {
		t.Fatal(code, out, e)
	}
	if code, out, e := runCLI(t, url, "hand-back", "on", "--yes"); code != 0 || !strings.Contains(out, path) || !strings.Contains(out, caller) || !strings.Contains(out, "still selects Switcher") || strings.Contains(out, "can be removed") {
		t.Fatal(code, out, e)
	}
	if code, out, e := runCLI(t, url, "hand-back"); code != 0 || !strings.Contains(out, path) {
		t.Fatal(code, out, e)
	}
	t.Setenv("CODEX_HOME", caller+".missing")
	if code, out, e := runCLI(t, url, "hand-back", "on", "--yes", "--json"); code != 0 || !strings.Contains(out, `"caller_codex":{"error":`) {
		t.Fatal(code, out, e)
	}
}

func TestProfileGuards(t *testing.T) {
	dir := codexTempDir(t)
	path := filepath.Join(dir, "Profile", "config.toml")
	a := &API{CodexConfigPath: path}
	mux := http.NewServeMux()
	a.Register(mux)
	post := func(route string, want int, reason string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, setupRequest(http.MethodPost, "/api/cli-setup/codex/"+route, "127.0.0.1:1234"))
		if w.Code != want || !strings.Contains(w.Body.String(), reason) {
			t.Fatal(route, w.Code, w.Body.String())
		}
	}
	post("install/profile?config_path="+filepath.Join(dir, "profile", "config.toml"), 409, path)
	for _, op := range []string{"restore", "remove-legacy"} {
		post(op+"/profile?config_path="+path, 404, "")
	}
	a.CodexConfigPath = ""
	a.CodexConfigError = os.ErrPermission
	a.Handback = handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles("", 8787, a.CodexConfigError)})
	for _, op := range []string{"install", "reselect", "restore", "remove-legacy", "test"} {
		post(op, 409, "permission denied")
	}
	if st := a.codexStatus(); len(st.Offers) > 0 || !strings.Contains(st.Refusal, "permission denied") {
		t.Fatal(st)
	}
	st, err := a.Handback.HandBack(t.Context())
	if err != nil || !st.HandedBack || st.CodexPath != "" || !strings.Contains(st.Steps[0].Message, "not checked") || !strings.Contains(st.Steps[0].Message, "permission denied") {
		t.Fatal(st, err)
	}
}

// Like the server, fixtures pass resolved paths to the file editor.
// macOS commonly puts temporary directories under the /var symlink.
func codexTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}
