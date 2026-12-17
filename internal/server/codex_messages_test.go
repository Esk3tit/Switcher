package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/handback"
	"switcher/internal/settings"
)

// codexMessageRules are the phrases no message about Codex's config may
// hold: a command, an action, or a provider assumed instead of read back.
func codexMessageRules(t *testing.T) []*regexp.Regexp {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex_message_rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var rules struct{ Forbidden []string }
	if err := json.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	var out []*regexp.Regexp
	for _, rule := range rules.Forbidden {
		out = append(out, regexp.MustCompile("(?i)"+rule))
	}
	return out
}

// codexState is a Codex config, with Switcher's record when it has one, as
// a user can leave it.
type codexState struct {
	name  string
	place func(t *testing.T, path string)
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// interrupt marks the record as an operation that stopped partway, which
// wrote neither the file before nor the one after.
func interrupt(t *testing.T, path, operation string) {
	t.Helper()
	recordPath := path + ".switcher-state.json"
	var record map[string]any
	raw, err := os.ReadFile(recordPath)
	if err != nil || json.Unmarshal(raw, &record) != nil {
		t.Fatalf("record: %v", err)
	}
	record["phase"], record["operation"], record["target_port"] = "prepared", operation, 8787
	record["source_digest"], record["target_digest"], record["source_exists"], record["target_exists"] = "a", "b", true, true
	raw, _ = json.Marshal(record)
	writeConfig(t, recordPath, string(raw))
}

func setUp(t *testing.T, path, before string) {
	t.Helper()
	writeConfig(t, path, before)
	if err := codexcfg.InstallAt(path, 8787); err != nil {
		t.Fatal(err)
	}
}

func replaceIn(t *testing.T, path, old, new string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeConfig(t, path, strings.Replace(string(raw), old, new, 1))
}

const switcherLine = `model_provider = "switcher"` + "\n"

var codexStates = []codexState{
	{"no file", func(*testing.T, string) {}},
	{"openai", func(t *testing.T, p string) { writeConfig(t, p, "model_provider = \"openai\"\n") }},
	{"ready", func(t *testing.T, p string) { setUp(t, p, "model_provider = \"openai\"\n") }},
	{"another provider beside the entry", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		replaceIn(t, p, switcherLine, "model_provider = \"ollama\"\n")
	}},
	{"provider line deleted", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		replaceIn(t, p, switcherLine, "")
	}},
	{"interrupted update, provider line deleted", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		interrupt(t, p, "update")
		replaceIn(t, p, switcherLine, "")
	}},
	{"interrupted undo, user picked ollama", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		interrupt(t, p, "restore")
		replaceIn(t, p, switcherLine, "model_provider = \"ollama\"\n")
	}},
	{"interrupted setup, entry edited", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		interrupt(t, p, "install")
		replaceIn(t, p, `name = "Switcher"`, `name = "Mine"`)
	}},
	{"entry edited", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		replaceIn(t, p, `name = "Switcher"`, `name = "Mine"`)
	}},
	{"older entry without a record", func(t *testing.T, p string) {
		writeConfig(t, p, switcherLine+"\n[model_providers.switcher]\nname = \"Switcher\"\nbase_url = \"http://127.0.0.1:8787/codex/v1\"\nwire_api = \"responses\"\nrequires_openai_auth = true\n")
	}},
	{"multiline string", func(t *testing.T, p string) {
		writeConfig(t, p, "model_provider = \"openai\"\ndeveloper_instructions = \"\"\"\nBe brief.\n\"\"\"\n")
	}},
	{"three quotes in a single-line string", func(t *testing.T, p string) {
		writeConfig(t, p, "model_provider = \"openai\"\ndeveloper_instructions = 'Wrap SQL in \"\"\" delimiters'\n")
	}},
	{"three quotes in a comment, set up", func(t *testing.T, p string) {
		setUp(t, p, "model_provider = \"openai\"\n")
		replaceIn(t, p, switcherLine, switcherLine+"# see ''' in the docs\n")
	}},
	{"invalid", func(t *testing.T, p string) { writeConfig(t, p, "model_provider = \"openai\"\nx = [\n") }},
}

// Every message the server, the CLI and the hand-back give about Codex's
// config, in every state a user can leave it in, states facts only: what
// happened and what the file holds. What can be done next is the status's
// to offer, so a message never names a command or an action, and a result
// is the provider read back from the file, never one assumed.
func TestCodexMessagesStateFactsOnly(t *testing.T) {
	rules := codexMessageRules(t)
	check := func(t *testing.T, where, message string) {
		t.Helper()
		for _, rule := range rules {
			if rule.MatchString(message) {
				t.Errorf("%s names a next step or assumes a result (%s):\n%s", where, rule, message)
			}
		}
	}
	// The table's offers come from the status and are the one place that
	// names commands.
	offers := regexp.MustCompile(`(?m)offers: .*$`)
	commands := [][]string{
		{"setup"}, {"setup", "codex"}, {"setup", "codex", "--undo"},
		{"setup", "codex", "--reselect"}, {"setup", "codex", "--remove-legacy"},
	}
	messages := 0
	for _, state := range codexStates {
		for _, command := range commands {
			t.Run(state.name+"/"+strings.Join(command, " "), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.toml")
				state.place(t, path)
				a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: path, Port: 8787}
				mux := http.NewServeMux()
				a.Register(mux)
				srv := httptest.NewServer(mux)
				t.Cleanup(srv.Close)
				_, out, errOut := runCLI(t, srv.URL, command...)
				if command[0] == "setup" && len(command) == 1 {
					for _, line := range strings.Split(out, "\n") {
						if strings.HasPrefix(line, "Codex CLI") {
							check(t, "the status table", offers.ReplaceAllString(line, ""))
						}
					}
				} else {
					// The CLI names itself before an error; that is not advice.
					check(t, strings.Join(command, " "), out+strings.TrimPrefix(errOut, "switcher setup: "))
				}
				messages++
			})
		}
		for _, setUpAfter := range []bool{false, true} {
			t.Run(state.name+"/hand-back", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "config.toml")
				state.place(t, path)
				m := handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787)})
				status, err := m.HandBack(context.Background())
				if setUpAfter && err == nil {
					status, err = m.SetUp(context.Background())
				}
				for _, step := range status.Steps {
					if step.Tool == "codex" {
						check(t, "a hand-back note", step.Message)
					}
				}
				if err != nil {
					check(t, "a hand-back error", err.Error())
				}
				messages++
			})
		}
	}
	t.Logf("%d states, %d runs", len(codexStates), messages)
}

// A finished undo reports the provider config.toml now selects: the one
// the user picked after the undo stopped, not the one Switcher recorded.
func TestCodexResultsAreReadBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	codexStates[6].place(t, path) // interrupted undo, user picked ollama
	a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: path, Port: 8787}
	mux := http.NewServeMux()
	a.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	code, out, errOut := runCLI(t, srv.URL, "setup", "codex", "--undo")
	if code != 0 || !strings.Contains(out, `"ollama"`) || strings.Contains(out, "openai") {
		t.Fatalf("undo: %d %q %q", code, out, errOut)
	}

	path = filepath.Join(t.TempDir(), "config.toml")
	codexStates[6].place(t, path)
	m := handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787)})
	status, err := m.HandBack(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range status.Steps {
		if step.Tool == "codex" && !strings.Contains(step.Message, `"ollama"`) {
			t.Fatalf("hand-back: %q", step.Message)
		}
	}
}

// Three quote marks in a row anywhere stop Switcher, also in a comment or a
// single-line string, and the status and the message say on which line.
func TestTripleQuotesAreReportedWithTheirLine(t *testing.T) {
	for _, tc := range []struct {
		config string
		line   string
	}{
		{"model_provider = \"openai\"\ndeveloper_instructions = 'Wrap SQL in \"\"\" delimiters'\n", "2"},
		{"# notes\nmodel_provider = \"openai\"\n# see ''' in the docs\n", "3"},
		{"developer_instructions = \"\"\"\nBe brief.\n\"\"\"\n", "1"},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		writeConfig(t, path, tc.config)
		a := &API{Settings: settings.New(t.TempDir()), CodexConfigPath: path, Port: 8787}
		mux := http.NewServeMux()
		a.Register(mux)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		_, out, _ := runCLI(t, srv.URL, "setup", "--json")
		if !strings.Contains(out, `"condition":"triple_quotes"`) || !strings.Contains(out, `"line":`+tc.line) {
			t.Fatalf("%q status: %s", tc.config, out)
		}
		code, out, errOut := runCLI(t, srv.URL, "setup", "codex")
		if code == 0 || !strings.Contains(out+errOut, "three quote marks in a row on line "+tc.line) {
			t.Fatalf("%q setup: %d %s %s", tc.config, code, out, errOut)
		}
	}
}
