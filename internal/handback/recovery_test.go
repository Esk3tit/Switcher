package handback

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/store"
)

func TestDamagedRecord(t *testing.T) {
	for _, raw := range []string{"", "{", `{"phase":"handed_back","codex_config":"tracked","desktop":2}`, `{"phase":"unknown"}`, "unreadable"} {
		t.Run(raw, func(t *testing.T) {
			f := newFixture(t)
			file := filepath.Join(f.dir, "handback.json")
			if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if raw == "unreadable" {
				if os.Getuid() == 0 {
					t.Skip("root")
				}
				os.Chmod(file, 0000)
			}
			m := New(f.dir, f.deps())
			if !m.Status().Damaged || !m.HandedBack() || !f.accounts.handedBack {
				t.Error("accounts running")
			}
			if _, err := m.HandBack(t.Context()); err == nil {
				t.Error("overwrote damaged record")
			}
			if raw == "unreadable" {
				if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0 {
					t.Fatal("unreadable record replaced")
				}
			} else if data, err := os.ReadFile(file); err != nil || string(data) != raw {
				t.Fatal("record changed")
			}
			st, err := m.SetUp(t.Context())
			if err != nil || st.HandedBack || f.accounts.handedBack || !strings.Contains(stepText(st), "may still hold") {
				t.Errorf("off: %+v %v", st, err)
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Error("record remains")
			}
		})
	}
}

func stepText(s Status) string {
	var b strings.Builder
	for _, step := range s.Steps {
		b.WriteString(step.Message)
	}
	return b.String()
}

func TestRecordedProfile(t *testing.T) {
	for _, which := range []string{"same", "other", "gone", "gone with login", "old"} {
		t.Run(which, func(t *testing.T) {
			f := newFixture(t)
			if which == "gone with login" {
				f, _, _ = handedBackWithCodexLogin(t)
			} else if _, err := New(f.dir, f.deps()).HandBack(t.Context()); err != nil {
				t.Fatal(err)
			}
			if which == "old" {
				os.WriteFile(filepath.Join(f.dir, "handback.json"), []byte(`{"phase":"handed_back","codex_config":"tracked"}`), 0600)
			}
			original := f.codexPath
			if strings.HasPrefix(which, "gone") {
				if err := os.RemoveAll(filepath.Dir(original)); err != nil {
					t.Fatal(err)
				}
			}
			if which != "same" {
				f.codexPath = filepath.Join(codexTempDir(t), "config.toml")
				f.codex = CodexFiles(f.codexPath, 8787, nil)
			}
			m := New(f.dir, f.deps())
			st, err := m.SetUp(t.Context())
			if which == "other" {
				if err == nil || !strings.Contains(err.Error(), original) || !strings.Contains(err.Error(), f.codexPath) || !st.HandedBack || !f.accounts.handedBack || f.desktop.configured || f.sharing.on {
					t.Fatalf("mismatch: %+v %v", st, err)
				}
				return
			}
			if err != nil || st.HandedBack {
				t.Fatalf("off: %+v %v", st, err)
			}
			if strings.HasPrefix(which, "gone") {
				if f.codex.Check().Condition == "ready" || !strings.Contains(stepText(st), "directory") || strings.Contains(stepText(st), "may still hold") != (which == "gone with login") {
					t.Fatalf("missing: %+v", st)
				}
			} else if f.codex.Check().Condition != "ready" {
				t.Fatal("not reconnected")
			}
		})
	}
}

func TestDeleteFailureNeverReconnects(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root")
	}
	for _, rollback := range []bool{false, true} {
		f := newFixture(t)
		m := New(f.dir, f.deps())
		makeReadOnly := func() {
			if err := os.Chmod(f.dir, 0500); err != nil {
				t.Fatal(err)
			}
			deferCleanup := f.dir
			t.Cleanup(func() { os.Chmod(deferCleanup, 0700) })
		}
		if rollback {
			f.desktop.onRestore = makeReadOnly
			f.desktop.restoreErr = errors.New("restore failed")
		}
		_, err := m.HandBack(t.Context())
		if !rollback {
			if err != nil {
				t.Fatal(err)
			}
			makeReadOnly()
			_, err = m.SetUp(t.Context())
		}
		if err == nil || !m.HandedBack() || !f.accounts.handedBack || f.codex.Check().Condition == "ready" || !New(f.dir, Deps{}).HandedBack() {
			t.Errorf("rollback=%v, err=%v, still handed back=%v", rollback, err, m.HandedBack())
		}
	}
}

func TestRollbackAdoptsRewrittenLogin(t *testing.T) {
	f, m, acct := rotateLoginDuringRestore(t)
	f.host.err = errors.New("later failure")
	st, err := m.HandBack(t.Context())
	if err == nil || st.HandedBack || f.accounts.adopted[acct.ID].RefreshToken != "rotated" {
		t.Fatalf("rollback: %+v %v", st, err)
	}
	if _, err := os.Stat(codexcfg.AuthPath(f.codexPath)); !os.IsNotExist(err) {
		t.Fatal("login remains")
	}
}

// rotateLoginDuringRestore has Codex refresh the login it was given while a
// later hand-back restores Desktop, after a full hand-back and set-up.
func rotateLoginDuringRestore(t *testing.T) (*fixture, *Manager, store.Account) {
	t.Helper()
	f, m, acct := handedBackWithCodexLogin(t)
	if _, err := m.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.desktop.onRestore = func() {
		if err := os.WriteFile(codexcfg.AuthPath(f.codexPath), []byte(`{"tokens":{"id_token":"`+idToken(acct.Email)+`","access_token":"new","refresh_token":"rotated","account_id":"acct"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return f, m, acct
}

// markIncomplete turns the finished hand-back record into one that stopped
// halfway, and returns what it wrote.
func markIncomplete(t *testing.T, f *fixture) string {
	t.Helper()
	file := filepath.Join(f.dir, "handback.json")
	raw := strings.Replace(readText(t, file), `"handed_back"`, `"handing_back"`, 1)
	if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	return raw
}

type countInstalls struct {
	Codex
	calls int
}

func (c *countInstalls) Install() error { c.calls++; return c.Codex.Install() }

func TestRetryNeverReinstallsDuringHandBack(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f, _, _ := handedBackWithCodexLogin(t)
		markIncomplete(t, f)
		watched := &countInstalls{Codex: f.codex}
		f.codex = watched
		if fail {
			f.accounts.adoptErr = errors.New("adopt failed")
			f.sharing.err = errors.New("sharing failed")
			f.desktop.configured = true
			f.desktop.restoreErr = errors.New("restore failed")
		}
		m := New(f.dir, f.deps())
		st, err := m.HandBack(context.Background())
		if (err != nil) != fail || !st.HandedBack || !f.accounts.handedBack || watched.calls != 0 || f.codex.Check().Condition == "ready" {
			t.Errorf("fail=%v calls=%d state=%+v err=%v", fail, watched.calls, st, err)
		}
		if !fail {
			if login, err := f.codex.ReadLogin(); err != nil || !login.Present {
				t.Fatal("no login")
			}
		}
	}
}

func TestReversalReinstallsOnlyAfterClearingRecord(t *testing.T) {
	f := newFixture(t)
	watched := &watchedCodex{Codex: f.codex, dir: f.dir, before: map[string]record{}, installErr: errors.New("read only")}
	f.codex = watched
	m := New(f.dir, f.deps())
	if _, err := m.HandBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, err := m.SetUp(t.Context())
	if err == nil || !strings.Contains(err.Error(), "Hand-back is off") || st.HandedBack || f.accounts.handedBack || New(f.dir, Deps{}).HandedBack() {
		t.Fatalf("reversal: %+v %v", st, err)
	}
	last := st.Steps[len(st.Steps)-1]
	if last.Tool != "codex" || last.Outcome != "failed" || len(last.Offers) != 1 || !last.Offers[0].Connects() {
		t.Fatalf("reinstall: %+v", last)
	}
	if rec, ok := watched.before["install"]; !ok || rec.Phase != "" {
		t.Fatal("reinstall ran with a record")
	}
}

func TestRetryChecksLoginProfileBeforeTakingItBack(t *testing.T) {
	f, _, _ := handedBackWithCodexLogin(t)
	before := markIncomplete(t, f)
	file := filepath.Join(f.dir, "handback.json")
	original := f.codex
	other := filepath.Join(codexTempDir(t), "config.toml")
	f.codex = CodexFiles(other, 8787, nil)
	st, err := New(f.dir, f.deps()).HandBack(t.Context())
	if err == nil || !strings.Contains(err.Error(), other) || !strings.Contains(err.Error(), f.codexPath) || !st.HandedBack || !f.accounts.handedBack || readText(t, file) != before {
		t.Fatalf("retry: %+v %v", st, err)
	}
	if login, err := original.ReadLogin(); err != nil || !login.Present {
		t.Fatal("original login missing")
	}
	if files, err := os.ReadDir(filepath.Dir(other)); err != nil || len(files) != 0 {
		t.Fatal("changed different profile")
	}
}

func TestRollbackCannotReclaimChangedLogin(t *testing.T) {
	f, m, _ := rotateLoginDuringRestore(t)
	f.host.err = errors.New("later failure")
	f.accounts.adoptErr = errors.New("adopt failed")
	st, err := m.HandBack(t.Context())
	if err == nil || !st.HandedBack || !f.accounts.handedBack || f.codex.Check().Condition == "ready" || !New(f.dir, Deps{}).HandedBack() {
		t.Fatalf("unsafe rollback: %+v %v", st, err)
	}
	if login, err := f.codex.ReadLogin(); err != nil || !login.Present {
		t.Fatal("rewritten login lost")
	}
}

func TestHandBackReportsBareSwitcherSelection(t *testing.T) {
	path := filepath.Join(codexTempDir(t), "config.toml")
	if err := os.WriteFile(path, []byte("model_provider = \"switcher\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := CodexFiles(path, 8787, nil)
	st, err := New(t.TempDir(), Deps{Codex: c}).HandBack(t.Context())
	if err != nil || !st.HandedBack || c.Check().Provider != "switcher" || !strings.Contains(stepText(st), "selects Switcher") || strings.Contains(stepText(st), "not set up") {
		t.Fatalf("%+v %v", st, err)
	}
}
