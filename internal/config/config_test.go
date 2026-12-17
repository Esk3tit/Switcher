package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCodexConfigPathRespectsCodexHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	resolved, _ := filepath.EvalSymlinks(root)
	got, err := ResolveCodexConfigPath(os.Getenv)
	if want := filepath.Join(resolved, "config.toml"); err != nil || got != want {
		t.Fatalf("Codex config path = %q, want %q", got, want)
	}
}

// The menu bar app may create the data directory with default permissions
// before the server starts; Dir makes it this user's alone again.
func TestDirIsPrivateEvenWhenCreatedOpen(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	open := filepath.Join(home, ".switcher")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Dir(); got != open {
		t.Fatalf("Dir() = %q, want %q", got, open)
	}
	info, err := os.Stat(open)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("data directory mode %o, want 700", perm)
	}
}

func TestProfileResolver(t *testing.T) {
	t.Setenv("CODEX_HOME", "/var")
	real, err := filepath.EvalSymlinks("/var")
	if err != nil {
		t.Fatal(err)
	}
	if path, err := ResolveCodexConfigPath(os.Getenv); err != nil || path != filepath.Join(real, "config.toml") {
		t.Fatalf("/var: %q %v", path, err)
	}
	root := t.TempDir()
	t.Chdir(root)
	actual, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"real/child", "real/.codex", "private/var", "default", "empty", "dangling"} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{"link": "real/child", "var": "private/var", "default/.codex": "../real/.codex", "dangling/.codex": "absent", "bad": "absent"} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ override, home, want string }{
		{"link/../.codex", "", "real/.codex"}, {root + "/link/../.codex", "", "real/.codex"}, {"real", "", "real"}, {"var", "", "private/var"}, {"/", "", "/"},
		{"missing", "", ""}, {"bad", "", ""}, {"file", "", ""}, {"", root + "/file", ""}, {"", root + "/bad", ""}, {"", root + "/dangling", ""},
		{"", root + "/link/..", ".codex"}, {"", root + "/default", "real/.codex"}, {"", root + "/link/absent", "real/child/absent/.codex"},
	} {
		t.Setenv("CODEX_HOME", tc.override)
		t.Setenv("HOME", tc.home)
		got, err := ResolveCodexConfigPath(os.Getenv)
		if tc.want == "" {
			if err == nil || got != "" {
				t.Errorf("accepted %+v: %q", tc, got)
			}
			continue
		}
		want := filepath.Join(actual, tc.want, "config.toml")
		if tc.want == "/" {
			want = "/config.toml"
		}
		if err != nil || got != want {
			t.Errorf("%+v: %q %v want %s", tc, got, err, want)
		}
	}
	t.Setenv("CODEX_HOME", "")
	t.Setenv("HOME", root+"/link/new")
	before, err := ResolveCodexConfigPath(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"/real/child/new/.codex", 0700); err != nil {
		t.Fatal(err)
	}
	after, err := ResolveCodexConfigPath(os.Getenv)
	if err != nil || after != before {
		t.Fatalf("%q then %q %v", before, after, err)
	}
}
