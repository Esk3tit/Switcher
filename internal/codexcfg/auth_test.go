package codexcfg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteLoginNeverReplacesCodexsOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if login, err := ReadLogin(path); err != nil || login.Present || login.Store != "file" {
		t.Fatalf("no login yet: %+v %v", login, err)
	}
	written, err := WriteLogin(path, AuthTokens{IDToken: "i", AccessToken: "a", RefreshToken: "r", AccountID: "acct"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	login, err := ReadLogin(path)
	tokens, fresh, ok := login.Tokens()
	if err != nil || !login.Present || !ok || tokens.RefreshToken != "r" || login.AccountID != "acct" || fresh.IsZero() {
		t.Fatalf("written login: %+v %+v %v", login, tokens, err)
	}
	if _, err := WriteLogin(path, AuthTokens{AccessToken: "b", RefreshToken: "s"}, time.Now()); err == nil {
		t.Fatal("replaced an existing auth.json")
	}
	// Codex refreshed it: it is Codex's now, and stays.
	os.WriteFile(AuthPath(path), []byte(`{"tokens":{"access_token":"a2","refresh_token":"r2"}}`), 0o600)
	if err := RemoveLoginIfUnchanged(path, written); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AuthPath(path)); err != nil {
		t.Fatal("removed a login Codex had changed")
	}
}

func TestRemoveLoginIfUnchangedRemovesOnlyWhatSwitcherWrote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	written, err := WriteLogin(path, AuthTokens{AccessToken: "a", RefreshToken: "r"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := RemoveLoginIfUnchanged(path, written); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AuthPath(path)); !os.IsNotExist(err) {
		t.Fatal("auth.json stayed")
	}
}

func TestWriteLoginNeedsCodexsDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "never-ran", "config.toml")
	if _, err := WriteLogin(path, AuthTokens{AccessToken: "a", RefreshToken: "r"}, time.Now()); !errors.Is(err, ErrNoCodex) {
		t.Fatalf("no Codex: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatal("created Codex's directory")
	}
}

// A login read can be removed while the file is still what was read.
func TestALoginReadCanBeRemovedUntilCodexRewritesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(AuthPath(path), []byte(`{"tokens":{"access_token":"a2","refresh_token":"r2","account_id":"acct"}}`), 0o600)
	login, err := ReadLogin(path)
	if err != nil || login.Digest() == "" || login.APIKey {
		t.Fatalf("read: %+v %v", login, err)
	}
	os.WriteFile(AuthPath(path), []byte(`{"tokens":{"access_token":"a3","refresh_token":"r3","account_id":"acct"}}`), 0o600)
	if err := RemoveLoginIfUnchanged(path, login.Digest()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AuthPath(path)); err != nil {
		t.Fatal("removed a login Codex rewrote after it was read")
	}
	login, _ = ReadLogin(path)
	if err := RemoveLoginIfUnchanged(path, login.Digest()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(AuthPath(path)); !os.IsNotExist(err) {
		t.Fatal("the login read stayed")
	}
	os.WriteFile(AuthPath(path), []byte(`{"OPENAI_API_KEY":"sk-x"}`), 0o600)
	if login, _ := ReadLogin(path); !login.APIKey {
		t.Fatal("an API key went unnoticed")
	}
}

func TestReadLoginKeepsWhatItDoesNotUnderstand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, content := range []string{`not json`, `{"OPENAI_API_KEY":"sk-x"}`} {
		os.WriteFile(AuthPath(path), []byte(content), 0o600)
		if login, err := ReadLogin(path); err != nil || !login.Present {
			t.Fatalf("%s: %+v %v", content, login, err)
		}
	}
	os.WriteFile(path, []byte("cli_auth_credentials_store = \"auto\"\n"), 0o600)
	os.Remove(AuthPath(path))
	if login, _ := ReadLogin(path); !login.Present || login.Store != "auto" {
		t.Fatalf("keyring login: %+v", login)
	}
}

func TestLoginFilesRefuseReplacedDirectoriesAndUnreadableSettings(t *testing.T) {
	configs := map[string]string{"malformed": "x=[", "empty store": "cli_auth_credentials_store=''", "keyring": "cli_auth_credentials_store='keyring'"}
	for _, kind := range []string{"directory", "parent", "config", "malformed", "empty store", "keyring"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, "profile", "config.toml")
			if err := os.Mkdir(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			tok := AuthTokens{AccessToken: "a", RefreshToken: "r"}
			written, err := WriteLogin(path, tok, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "directory", "parent":
				dir := filepath.Dir(path)
				if kind == "parent" {
					dir = base
				}
				dest := filepath.Join(t.TempDir(), "other")
				if err := os.Rename(dir, dest); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dest, dir); err != nil {
					t.Fatal(err)
				}
			case "config":
				if err := os.Symlink(filepath.Join(base, "missing"), path); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(configs[kind]), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := ReadLogin(path); kind != "keyring" && err == nil {
				t.Error("read through unsafe profile")
			}
			if err := RemoveLoginIfUnchanged(path, written); err == nil {
				t.Error("unsafe removal was allowed")
			}
			if err := os.Remove(AuthPath(path)); err != nil {
				t.Error("login lost")
			}
			if _, err := WriteLogin(path, tok, time.Now()); err == nil {
				t.Error("unsafe write was allowed")
			}
		})
	}
}

func TestLoginCleanupUsesOriginalDirectory(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "profile")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	files, err := openConfigFiles(filepath.Join(dir, "config.toml"), false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	created, err := os.OpenFile(filepath.Join(dir, "auth.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer created.Close()
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(path, []byte("independent"), 0600); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("failed write")
	if err := files.failedLoginWrite(cause, created); err != cause {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(dir + "-old"); err != nil || len(left) != 0 {
		t.Error("left incomplete login in original directory")
	}
	if err := files.failedLoginWrite(cause, created); err != cause {
		t.Error("missing file should count as cleaned up")
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("removed login in redirected directory")
	}
	if err := os.Mkdir(filepath.Join(dir+"-old", "auth.json"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := files.failedLoginWrite(cause, created); !errors.Is(err, ErrLoginWriteUncertain) || !errors.Is(err, cause) {
		t.Error("lost cleanup failure")
	}
}

func TestFailedWritePreservesReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	auth := AuthPath(path)
	files, err := openConfigFiles(path, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	if err := os.WriteFile(auth, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	created, err := os.Open(auth)
	if err != nil {
		t.Fatal(err)
	}
	defer created.Close()
	const independent = `{"OPENAI_API_KEY":"own"}`
	if err := os.WriteFile(auth+".new", []byte(independent), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(auth+".new", auth); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("sync failed")
	err = files.failedLoginWrite(cause, created)
	if got, e := os.ReadFile(auth); e != nil || string(got) != independent || err != cause {
		t.Fatalf("lost replacement during cleanup: %v, %v", err, e)
	}
}

func TestLoginPutBackCollisionKeepsBothFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	files, err := openConfigFiles(path, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	auth := AuthPath(path)
	if err := os.WriteFile(auth, []byte("earlier"), 0644); err != nil {
		t.Fatal(err)
	}
	original := filepath.Dir(auth)
	moved := filepath.Join(t.TempDir(), "moved")
	err = files.removeLogin(func(*os.File) (bool, error) {
		if err := os.Rename(original, moved); err != nil {
			t.Fatal(err)
		}
		auth = filepath.Join(moved, "auth.json")
		return false, os.WriteFile(auth, []byte("later"), 0600)
	})
	paths, _ := filepath.Glob(auth + ".switcher-kept-*")
	if len(paths) != 1 || !errors.Is(err, ErrLoginKept) || !strings.Contains(err.Error(), filepath.Base(paths[0])) || strings.Contains(err.Error(), original) || !strings.Contains(err.Error(), "Codex folder") {
		t.Fatalf("expected kept filename without a stale directory: %v", err)
	}
	for name, want := range map[string]string{auth: "later", paths[0]: "earlier"} {
		got, err := os.ReadFile(name)
		if err != nil || string(got) != want {
			t.Error("lost login", name)
		}
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0600 {
			t.Error("login is not private", name)
		}
	}
}
