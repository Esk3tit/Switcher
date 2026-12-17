package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
)

func localCommand(t *testing.T, home, profile, url string, args ...string) (int, string, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	env := map[string]string{"HOME": home, "CODEX_HOME": profile, "SWITCHER_URL": url}
	code := Run(args, Options{Port: 8787, Stdout: &out, Stderr: &stderr, Getenv: func(k string) string { return env[k] }, DeviceToken: func() string { t.Fatal("removal requested server credentials"); return "" }})
	return code, out.String(), stderr.String()
}

func installForRemoval(t *testing.T, dir string, legacy bool) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := codexcfg.InstallAt(path, 8787); err != nil {
		t.Fatal(err)
	}
	if legacy {
		if err := os.Remove(path + ".switcher-state.json"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestLocalRemoval(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("contacted old server at %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	defer old.Close()
	for _, command := range []string{"uninstall", "setup codex --undo", "uninstall --legacy-remove", "setup codex --remove-legacy"} {
		for _, scenario := range []string{"offline", "unreadable", "1.1.0", "handed back", "second profile", "remote URL"} {
			t.Run(command+"/"+scenario, func(t *testing.T) {
				home := t.TempDir()
				root := filepath.Join(home, ".switcher")
				profile := filepath.Join(home, ".codex")
				url := "http://127.0.0.1:1"
				switch scenario {
				case "unreadable", "handed back":
					if err := os.Mkdir(root, 0700); err != nil {
						t.Fatal(err)
					}
					file, raw, mode := "state.json", "", os.FileMode(0)
					if scenario == "handed back" {
						file, raw, mode = "handback.json", `{"phase":"handed_back"}`, 0600
					}
					if err := os.WriteFile(filepath.Join(root, file), []byte(raw), mode); err != nil {
						t.Fatal(err)
					}
				case "1.1.0":
					url = old.URL
				case "remote URL":
					url = "https://remote.invalid"
				case "second profile":
					primary := installForRemoval(t, profile, false)
					profile = filepath.Join(home, "second")
					defer func() {
						if codexcfg.Check(primary, 8787).Condition != "ready" {
							t.Error("primary changed")
						}
					}()
				}
				path := installForRemoval(t, profile, strings.Contains(command, "legacy"))
				code, out, e := localCommand(t, home, profile, url, append(strings.Fields(command), "--json")...)
				var result struct {
					Path  string `json:"config_path"`
					Codex codexcfg.Status
				}
				if code != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Path != path || result.Codex.Offers == nil || len(result.Codex.Offers) != 0 || result.Codex.Provider == "switcher" || codexcfg.Check(path, 8787).Provider == "switcher" {
					t.Fatalf("%d %s %s", code, out, e)
				}
				if code, out, e := localCommand(t, home, profile, url, strings.Fields(command)...); code != 0 || !strings.Contains(out, path) || strings.Contains(out, "Configure Codex") {
					t.Errorf("%d %s %s", code, out, e)
				}
			})
		}
	}
}

func TestRemovalRefusals(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "profile")
	path := installForRemoval(t, dir, true)
	if code, _, _ := localCommand(t, home, dir, "", "uninstall", "--legacy-remove", "--url", "https://remote.invalid"); code != exitUsage {
		t.Fatal("remote --url accepted")
	}
	code, out, e := localCommand(t, home, dir, "", "uninstall", "--json")
	var result struct {
		Path        string `json:"config_path"`
		Codex       codexcfg.Status
		Error, Code string
	}
	if code != exitFail || json.Unmarshal([]byte(out), &result) != nil || result.Path != path || result.Error == "" || result.Code != "failed" || len(result.Codex.Offers) != 1 || result.Codex.Offers[0].Action != "remove_legacy" {
		t.Fatalf("%d %s %s", code, out, e)
	}
	if code, _, e := localCommand(t, home, dir, "", "setup", "codex", "--undo"); code != exitFail || !strings.Contains(e, path+"\noffers: switcher setup codex --remove-legacy") || strings.Contains(e, "Check Codex status") {
		t.Fatalf("%d %s", code, e)
	}
	original := installForRemoval(t, filepath.Join(home, "original"), false)
	moved := filepath.Join(filepath.Dir(filepath.Dir(original)), "moved")
	if err := os.Rename(filepath.Dir(original), moved); err != nil {
		t.Fatal(err)
	}
	if code, _, e := localCommand(t, home, moved, "", "uninstall"); code == 0 || !strings.Contains(e, original) || !strings.Contains(e, moved) {
		t.Fatalf("moved record: %d %s", code, e)
	}
	if code, _, _ := localCommand(t, home, filepath.Dir(original), "", "uninstall"); code == 0 {
		t.Fatal("missing override accepted")
	}
}

func TestConnectNeedsServer(t *testing.T) {
	if code, _, _ := run(t, "http://127.0.0.1:1", "", "install"); code != exitNotRunning {
		t.Fatal(code)
	}
}
