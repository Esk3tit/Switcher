package server

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/handback"
)

func TestCodexSetupDuringHandBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	setUp(t, path, "model_provider = \"local\"\n")
	paused, resume := make(chan struct{}), make(chan struct{})
	sharing := handback.Funcs{OnFunc: func() bool { return true }, SetFunc: func(on bool) error {
		if !on {
			close(paused)
			<-resume
		}
		return nil
	}}
	a, url := codexAPI(t, path)
	a.Handback = handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(path, 8787), Sharing: sharing})
	done := make(chan error, 1)
	go func() { _, err := a.Handback.HandBack(context.Background()); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("hand-back ended before sharing: %v", err)
	case <-paused:
	}
	if st := a.codexStatus(); st.Condition != "busy" || len(st.Offers) != 0 {
		t.Errorf("during hand-back: %+v", st)
	}
	for _, flag := range []string{"", "--reselect"} {
		args := []string{"setup", "codex"}
		if flag != "" {
			args = append(args, flag)
		}
		if code, out, _ := runCLI(t, url, args...); code == 0 {
			t.Errorf("%v during hand-back succeeded: %s", args, out)
		}
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st := codexcfg.Check(path, 8787); !a.Handback.HandedBack() || st.Condition != "other_provider" {
		t.Fatalf("after hand-back: %+v", st)
	}
}

func TestCodexHandBackFileErrors(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	for _, which := range []string{"read", "write"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			writeConfig(t, path, "model_provider = \"local\"\n")
			if which == "write" {
				setUp(t, path, "model_provider = \"local\"\n")
				if err := os.Chmod(dir, 0500); err != nil {
					t.Fatal(err)
				}
				defer os.Chmod(dir, 0700)
			} else if err := os.Chmod(path, 0000); err != nil {
				t.Fatal(err)
			}
			_, url := codexAPI(t, path)
			code, _, errOut := runCLI(t, url, "hand-back", "on", "--yes")
			if code == 0 || !strings.Contains(errOut, "permission denied") || !strings.Contains(errOut, "Check Codex status") || which == "write" && !strings.Contains(errOut, "selects Switcher") {
				t.Fatal(errOut)
			}
		})
	}
}

func TestCodexSelectionFacts(t *testing.T) {
	for _, which := range []string{"commented address", "moved home", "empty provider"} {
		t.Run(which, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			setUp(t, path, "model_provider = \"\"\n")
			switch which {
			case "commented address":
				replaceIn(t, path, "base_url =", "# base_url =")
			case "moved home":
				dest := filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(dir, dest); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(dest, "config.toml")
			}
			_, url := codexAPI(t, path)
			want := "selects Switcher"
			commands := [][]string{{"setup"}, {"setup", "codex"}, {"hand-back", "on", "--yes"}}
			if which == "empty provider" {
				want = `selects ""`
				commands = [][]string{{"setup", "codex", "--undo"}, {"setup"}}
			}
			for _, cmd := range commands {
				_, out, errOut := runCLI(t, url, cmd...)
				if msg := out + errOut; !strings.Contains(msg, want) || strings.Contains(msg, "no [model_providers.switcher] table") || strings.Contains(msg, "no model_provider line") {
					t.Errorf("%v: %s", cmd, msg)
				}
			}
		})
	}
}

func TestCodexResultWhileHandedBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	_, url := codexAPI(t, path)
	if code, _, e := runCLI(t, url, "hand-back", "on", "--yes"); code != 0 {
		t.Fatal(e)
	}
	code, out, e := runCLI(t, url, "setup", "codex", "--undo", "--json")
	var result struct{ Codex map[string]any }
	if code != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Codex["handed_back"] != true {
		t.Fatalf("undo: %s %s", out, e)
	}
}

func TestHandBackOffAfterRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeConfig(t, path, "x = [")
	_, url := codexAPI(t, path)
	if code, _, _ := runCLI(t, url, "hand-back", "on", "--yes"); code == 0 {
		t.Fatal("invalid config accepted")
	}
	if code, out, e := runCLI(t, url, "hand-back", "off"); code != 0 || strings.Contains(out, "codex") || strings.Contains(out, "set up again") || !strings.Contains(out, "already off") {
		t.Fatal(out, e)
	}
	if code, out, e := runCLI(t, url, "hand-back", "off", "--json"); code != 0 || !strings.Contains(out, `"already_off":true`) || !strings.Contains(out, `"steps":[]`) {
		t.Fatal(out, e)
	}
}

// Feed the web tests the same statuses as real commands, and check each
// offered command with the server gate both open and closed.
func TestCodexOffersThroughCLI(t *testing.T) {
	states := append(slices.Clone(codexStates),
		codexState{"stop without entry", func(t *testing.T, p string) {
			setUp(t, p, "")
			interrupt(t, p, "install")
			writeConfig(t, p, "model_provider = 'local'\n")
		}},
		codexState{"inline", func(t *testing.T, p string) {
			writeConfig(t, p, "model_provider = 'local'\nmodel_providers = { local = { name = 'Mine' } }\n")
		}},
		codexState{"large", func(t *testing.T, p string) { writeConfig(t, p, "#"+strings.Repeat("x", (4<<20)-8)) }},
		codexState{"pending setup", func(t *testing.T, p string) {
			setUp(t, p, "")
			interrupt(t, p, "install")
		}},
		codexState{"pending reselect", func(t *testing.T, p string) { setUp(t, p, "model_provider = 'local'\n"); interrupt(t, p, "reselect") }},
		codexState{"pending undo", func(t *testing.T, p string) { setUp(t, p, ""); interrupt(t, p, "restore") }},
		codexState{"wrong port", func(t *testing.T, p string) {
			if err := codexcfg.InstallAt(p, 9123); err != nil {
				t.Fatal(err)
			}
		}},
		codexState{"empty provider", func(t *testing.T, p string) { writeConfig(t, p, "model_provider = \"\"\n") }},
		codexState{"no address", func(t *testing.T, p string) {
			setUp(t, p, "")
			replaceIn(t, p, "base_url =", "# base_url =")
		}},
	)
	fixtures := map[string]cliSetupConfig{}
	for _, state := range states {
		for _, handedBack := range []bool{false, true} {
			name := state.name
			if handedBack {
				name += " handed back"
			}
			t.Run(name, func(t *testing.T) {
				fresh := func() (*API, string) {
					path := filepath.Join(t.TempDir(), "config.toml")
					a, url := codexAPI(t, path)
					if handedBack {
						if _, err := a.Handback.HandBack(context.Background()); err != nil {
							t.Fatal(err)
						}
					}
					state.place(t, path)
					return a, url
				}
				a, url := fresh()
				before := a.codexStatus()
				if before.HandedBack != handedBack || before.Offers == nil {
					t.Fatal(before)
				}
				if !handedBack || state.name == "openai" {
					fixtures[name] = before
				}
				code, table, e := runCLI(t, url, "setup")
				if code != 0 || strings.Contains(table, "offers:") != (len(before.Offers) > 0) {
					t.Fatal(table, e)
				}
				if before.Condition == "stop_once" && (len(before.Offers) != 1 || before.Offers[0].Route != "restore") {
					t.Fatal(before)
				}
				for _, offer := range before.Offers {
					if handedBack && (offer.Route == "install" || offer.Route == "reselect") {
						t.Fatal(offer)
					}
					if !strings.Contains(table, offer.Command+" ("+offer.Label+")") {
						t.Fatal(table, offer)
					}
					_, url := fresh()
					args := append(strings.Fields(offer.Command)[1:], "--json")
					code, out, e := runCLI(t, url, args...)
					var result struct{ Codex map[string]any }
					if code != 0 || json.Unmarshal([]byte(out), &result) != nil {
						t.Fatal(offer, out, e)
					}
					if got := codexConfiguration(t, url); !reflect.DeepEqual(result.Codex, got) {
						t.Fatalf("POST = %+v, GET = %+v", result.Codex, got)
					}
					var typed struct{ Codex codexcfg.Status }
					if err := json.Unmarshal([]byte(out), &typed); err != nil || typed.Codex.Outcome != offer.Outcome {
						t.Fatalf("%+v produced %s (%v)", offer, out, err)
					}
				}
			})
		}
	}
	const file = "testdata/codex_statuses.json"
	raw, err := json.MarshalIndent(fixtures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if os.Getenv("SWITCHER_UPDATE_CODEX_FIXTURES") == "1" {
		if err := os.WriteFile(file, raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, want) {
		t.Fatal("refresh web fixtures with SWITCHER_UPDATE_CODEX_FIXTURES=1 go test ./internal/server -run TestCodexOffersThroughCLI")
	}
}
