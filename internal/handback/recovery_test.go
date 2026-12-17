package handback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"switcher/internal/codexcfg"
	"switcher/internal/store"
)

func TestDamagedRecord(t *testing.T) {
	for _, raw := range []string{"", "{", `{"phase":"handed_back","codex_config":"tracked","desktop":2}`, `{"phase":"unknown"}`, "unreadable"} {
		t.Run(raw, func(t *testing.T) {
			f := newFixture(t)
			file := filepath.Join(f.dir, "handback.json")
			f.leaveRecord(t, raw)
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
	for _, which := range []string{"same", "other", "other missing", "gone", "gone with login", "old"} {
		t.Run(which, func(t *testing.T) {
			f := newFixture(t)
			if which == "gone with login" {
				f, _, _ = handedBackWithCodexLogin(t)
			} else if _, err := New(f.dir, f.deps()).HandBack(t.Context()); err != nil {
				t.Fatal(err)
			}
			if which == "old" {
				f.leaveRecord(t, `{"phase":"handed_back","codex_config":"tracked"}`)
			}
			original := f.codexPath
			if strings.HasPrefix(which, "gone") {
				if err := os.RemoveAll(filepath.Dir(original)); err != nil {
					t.Fatal(err)
				}
			}
			if which != "same" {
				dir := codexTempDir(t)
				if which == "other missing" {
					dir = filepath.Join(dir, ".codex")
				}
				f.codexPath = filepath.Join(dir, "config.toml")
				f.codex = CodexFiles(f.codexPath, 8787, nil)
			}
			m := New(f.dir, f.deps())
			st, err := m.SetUp(t.Context())
			if which != "same" && which != "old" {
				if err == nil || !strings.Contains(err.Error(), original) || !strings.Contains(err.Error(), f.codexPath) || !st.HandedBack || !f.accounts.handedBack || f.desktop.configured || f.sharing.on {
					t.Fatalf("mismatch: %+v %v", st, err)
				}
				return
			}
			if err != nil || st.HandedBack {
				t.Fatalf("off: %+v %v", st, err)
			}
			if which == "old" {
				if f.codex.Check().Condition == "ready" || !strings.Contains(stepText(st), "not reconnected") {
					t.Error("legacy entry was not left alone")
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
			t.Cleanup(func() { os.Chmod(f.dir, 0700) })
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
	raw := strings.Replace(readText(t, filepath.Join(f.dir, "handback.json")), `"handed_back"`, `"handing_back"`, 1)
	f.leaveRecord(t, raw)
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

func TestSwappedProfileNeverReclaimsOrWritesLogin(t *testing.T) {
	for _, retry := range []bool{false, true} {
		f, _, acct := handedBackWithCodexLogin(t)
		if retry {
			markIncomplete(t, f)
		}
		file := filepath.Join(f.dir, "handback.json")
		before := readText(t, file)
		old := filepath.Dir(f.codexPath)
		original := filepath.Join(codexTempDir(t), "original")
		if err := os.Rename(old, original); err != nil {
			t.Fatal(err)
		}
		b := codexTempDir(t)
		if err := os.Symlink(b, old); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(b, "config.toml")
		cfg := []byte("model_provider = 'other'\n")
		if err := os.WriteFile(path, cfg, 0600); err != nil {
			t.Fatal(err)
		}
		auth := codexcfg.AuthPath(path)
		login := []byte(`{"tokens":{"id_token":"` + idToken(acct.Email) + `","access_token":"different","refresh_token":"changed","account_id":"acct"}}`)
		if !retry {
			if err := os.WriteFile(auth, login, 0600); err != nil {
				t.Fatal(err)
			}
		}
		f.codex = CodexFiles(path, 8787, nil)
		m := New(f.dir, f.deps())
		action := m.SetUp
		if retry {
			action = m.HandBack
		}
		st, err := action(t.Context())
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), f.codexPath) || !st.HandedBack || !f.accounts.handedBack {
			t.Errorf("retry=%t did not refuse before changing profile: %v", retry, err)
		}
		if readText(t, path) != string(cfg) || len(f.accounts.adopted) > 0 {
			t.Error("changed B or adopted its login")
		}
		got, err := os.ReadFile(auth)
		if retry && !os.IsNotExist(err) || !retry && (err != nil || string(got) != string(login)) {
			t.Error("changed login in B")
		}
		if _, err := os.Stat(filepath.Join(original, "auth.json")); err != nil {
			t.Error("original login lost")
		}
		if raw, err := os.ReadFile(file); err != nil || string(raw) != before {
			t.Error("checkpoint changed")
		}
	}
}

func TestProfileMustStillBeADirectory(t *testing.T) {
	for _, kind := range []string{"gone unresolved", "symlink", "file", "different without entry"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			if _, err := New(f.dir, f.deps()).HandBack(t.Context()); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(f.codexPath)
			if kind == "different without entry" {
				f.leaveRecord(t, `{"phase":"handed_back","codex_path":"`+f.codexPath+`"}`)
				f.codex = CodexFiles(filepath.Join(codexTempDir(t), "config.toml"), 8787, nil)
			} else {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "file":
					if err := os.WriteFile(dir, nil, 0600); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink(codexTempDir(t), dir); err != nil {
						t.Fatal(err)
					}
				case "gone unresolved":
					f.codex = CodexFiles("", 8787, os.ErrNotExist)
				}
			}
			st, err := New(f.dir, f.deps()).SetUp(t.Context())
			if err == nil || !st.HandedBack || !f.accounts.handedBack || f.sharing.on {
				t.Fatalf("unsafe reversal: %v", err)
			}
		})
	}
}

func TestRecordMustBeRegular(t *testing.T) {
	for _, kind := range []string{"dangling", "symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "handback.json")
			target := filepath.Join(dir, "target")
			if kind == "symlink" {
				if err := os.WriteFile(target, []byte(`{"phase":"handed_back","codex_config":"tracked"}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "directory" {
				if err := os.Mkdir(file, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink(target, file); err != nil {
				t.Fatal(err)
			}
			m := New(dir, Deps{})
			if !m.Status().Damaged || !m.HandedBack() {
				t.Error("record did not stop accounts as damaged")
			}
		})
	}
}

func TestRecordFieldValidation(t *testing.T) {
	for _, field := range []string{
		`"codex_config":"brok3n"`, `"codex_config":null`, `"codex_path":"relative/config.toml"`, `"codex_path":"/tmp/../config.toml"`, `"codex_path":"/tmp/other"`,
		`"codex_login":"../other"`, `"codex_login":null`, `"codex_login":""`, `"codex_login_digest":"bad"`, `"codex_login_digest":"` + strings.Repeat("0", 64) + `"`,
		`"codex_login":"codex-1","codex_login_digest":"` + strings.Repeat("x", 64) + `"`, `"desktop":null`, `"sharing":null`, `"use_host":"false"`, `"since":null`, `"since":"yesterday"`, `"phase":"handing_back"`,
	} {
		t.Run(field, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(codexTempDir(t), "config.toml")
			if err := os.WriteFile(filepath.Join(dir, "handback.json"), []byte(`{"phase":"handed_back",`+field+`}`), 0600); err != nil {
				t.Fatal(err)
			}
			m := New(dir, Deps{Codex: CodexFiles(path, 8787, nil)})
			if st := m.Status(); !st.Damaged || !st.HandedBack || st.CodexPath != "" {
				t.Error("accepted invalid field")
			}
			st, err := m.SetUp(t.Context())
			if err != nil || st.HandedBack || !strings.Contains(stepText(st), loginWarning) {
				t.Error("did not clear with warning")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Error("off installed into untouched profile")
			}
		})
	}
	f := newFixture(t)
	f.leaveRecord(t, `{"phase":"handed_back","future":{"v":true},"codex_config":"legacy","codex_login":"codex-1","codex_login_digest":"`+strings.Repeat("a", 64)+`"}`)
	if st := New(f.dir, f.deps()).Status(); st.Damaged || !st.HandedBack {
		t.Fatal("rejected older record with unknown field")
	}
}

// A running server retains its resolved path. A replacement parent must
// not redirect login recovery even if the last component is a directory.
func TestParentLinkAfterHandBack(t *testing.T) {
	f := newFixture(t)
	parent := filepath.Join(codexTempDir(t), "profiles")
	dir := filepath.Join(parent, "work")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f.codex = CodexFiles(filepath.Join(dir, "config.toml"), 8787, nil)
	m := New(f.dir, f.deps())
	if _, err := m.HandBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(parent, parent+"-old"); err != nil {
		t.Fatal(err)
	}
	b := codexTempDir(t)
	if err := os.Mkdir(filepath.Join(b, "work"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, parent); err != nil {
		t.Fatal(err)
	}
	if st, err := m.SetUp(t.Context()); err == nil || !st.HandedBack || !f.accounts.handedBack {
		t.Fatal("reversal followed a replacement parent")
	}
}

func TestMissingMatchingProfile(t *testing.T) {
	for _, kind := range []string{"never ran", "entry", "login"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			if kind == "never ran" {
				f.codexPath = filepath.Join(codexTempDir(t), ".codex", "config.toml")
				f.codex = CodexFiles(f.codexPath, 8787, nil)
			}
			if kind == "login" {
				if err := f.codex.Uninstall(); err != nil {
					t.Fatal(err)
				}
				f.selectForCodex(store.Account{ID: "codex-1", Provider: "codex",
					Token: store.Token{AccessToken: "a", RefreshToken: "r", AccountID: "acct"}})
			}
			if _, err := New(f.dir, f.deps()).HandBack(t.Context()); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(f.codexPath)
			if kind != "never ran" {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
			st, err := New(f.dir, f.deps()).SetUp(t.Context())
			if err != nil || st.HandedBack || f.accounts.handedBack || !f.desktop.configured || !f.sharing.on {
				t.Fatalf("reversal did not resume the other tools: %v", err)
			}
			if strings.Contains(stepText(st), loginWarning) != (kind != "never ran") {
				t.Error("warning does not match the recorded Codex changes")
			}
			if _, err := os.Lstat(dir); !os.IsNotExist(err) {
				t.Error("created a Codex directory")
			}
		})
	}
}

// Codex creates its own login for the same account between Switcher's
// initial check and the exclusive create in WriteLogin.
type competingLogin struct {
	Codex
	create func()
}

func (c competingLogin) WriteLogin(tokens codexcfg.AuthTokens) (string, error) {
	c.create()
	return c.Codex.WriteLogin(tokens)
}

func TestFailedWriteLoginPreservesIndependentLogin(t *testing.T) {
	f, m, acct := handedBackWithCodexLogin(t)
	if _, err := m.SetUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := codexcfg.AuthPath(f.codexPath)
	var independent string
	original := f.codex
	f.codex = competingLogin{original, func() {
		if _, err := original.WriteLogin(codexcfg.AuthTokens{
			IDToken: idToken(acct.Email), AccountID: acct.Token.AccountID, AccessToken: "other", RefreshToken: "independent",
		}); err != nil {
			t.Fatal(err)
		}
		independent = readText(t, path)
	}}
	st, err := New(f.dir, f.deps()).HandBack(t.Context())
	if !errors.Is(err, os.ErrExist) || st.HandedBack || f.accounts.handedBack || f.codex.Check().Condition != "ready" {
		t.Fatalf("expected failed exclusive creation and completed rollback: %v", err)
	}
	if len(f.accounts.adopted) != 0 {
		t.Error("adopted an independent login")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != independent {
		t.Error("removed or changed an independent login")
	}
}

// A digestless checkpoint blocks retries. Explicit off can still recognize
// the exact stored refresh token, but never adopts another login.
func TestRecoveryRequiresLoginDigest(t *testing.T) {
	for _, retry := range []bool{false, true} {
		f, _, acct := handedBackWithCodexLogin(t)
		path := codexcfg.AuthPath(f.codexPath)
		raw := readText(t, path)
		f.leaveRecord(t, `{"phase":"handing_back","codex_login":"`+acct.ID+`","codex_path":"`+f.codexPath+`"}`)
		m := New(f.dir, f.deps())
		action := m.SetUp
		if retry {
			action = m.HandBack
		}
		st, err := action(t.Context())
		if retry {
			if err == nil || !st.Unverified || !st.HandedBack || m.current().CodexLogin != acct.ID || readText(t, path) != raw {
				t.Error("retry changed a login without proof")
			}
		} else if err != nil || st.HandedBack || len(f.accounts.adopted) > 0 {
			t.Error("could not safely reverse the login")
		}
		if !retry {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Error("matching login stayed")
			}
		}
	}
}

func TestMovedProfileStopsRollback(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		entry, login, replace, adopt bool
	}{
		{"both", true, true, false, false},
		{"entry only", true, false, false, false},
		{"login only", false, true, false, false},
		{"replaced by file", true, true, true, false},
		{"during adoption", true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, m, _ := rotateLoginDuringRestore(t)
			if !tc.login {
				f.accounts.selected = nil
			}
			if !tc.entry {
				if err := f.codex.Uninstall(); err != nil {
					t.Fatal(err)
				}
			}
			dir := filepath.Dir(f.codexPath)
			dest := filepath.Join(t.TempDir(), "moved")
			move := func() {
				if err := os.Rename(dir, dest); err != nil {
					t.Fatal(err)
				}
				if tc.replace {
					writeTestFile(t, dir, "replacement")
				}
			}
			if tc.adopt {
				f.accounts.onAdopt = move
			} else {
				f.desktop.onRestore = move
			}
			f.desktop.restoreErr = errors.New("restore failed")
			st, err := m.HandBack(t.Context())
			if err == nil || !st.HandedBack || !f.accounts.handedBack || !strings.Contains(stepText(st), loginWarning) || !strings.Contains(err.Error(), loginWarning) {
				t.Error("rollback did not stop accounts and warn")
			}
			rec := New(f.dir, f.deps()).current()
			if rec == nil || (rec.CodexConfig != "") != tc.entry || (rec.CodexLogin != "") != tc.login || (rec.CodexLoginDigest != "") != tc.login {
				t.Error("rollback did not retain the recorded claims")
			}
			if tc.replace {
				if readText(t, dir) != "replacement" {
					t.Error("changed replacement file")
				}
			} else if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Error("rollback recreated the missing directory")
			}
			if tc.login {
				if _, err := os.Stat(filepath.Join(dest, "auth.json")); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestReconnectDoesNotRecreateMovedProfile(t *testing.T) {
	f, m, _ := handedBackWithCodexLogin(t)
	dir := filepath.Dir(f.codexPath)
	f.desktop.onConfigure = func() {
		if err := os.Rename(dir, dir+"-moved"); err != nil {
			t.Fatal(err)
		}
	}
	st, err := m.SetUp(t.Context())
	if err == nil || st.HandedBack || !strings.Contains(stepText(st), "not reconnected") {
		t.Error("expected reconnect failure after resuming accounts")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("reconnect recreated the missing directory")
	}
}

type concurrentWriter struct {
	Codex
	rename func()
}

func (w concurrentWriter) RemoveLoginIfUnchanged(d string) error {
	done := make(chan struct{})
	go func() { defer close(done); w.rename() }()
	err := w.Codex.RemoveLoginIfUnchanged(d)
	<-done
	return err
}

func TestSetUpPreservesConcurrentLogin(t *testing.T) {
	for _, proof := range []bool{false, true} {
		t.Run(fmt.Sprintf("digest=%t", proof), func(t *testing.T) {
			f, m, _ := handedBackWithCodexLogin(t)
			r := *m.current()
			r.CodexConfig = ""
			if !proof {
				r.CodexLoginDigest = ""
				r.Phase = "handing_back"
			}
			auth := codexcfg.AuthPath(f.codexPath)
			original := readText(t, auth)
			const independent = `{"OPENAI_API_KEY":"independent"}`
			base := f.codex
			for i := range 500 {
				writeTestFile(t, auth, original)
				writeTestFile(t, auth+".new", independent)
				f.codex = concurrentWriter{base, func() {
					start := time.Now()
					for time.Since(start) < time.Duration(i%125)*time.Microsecond {
					}
					if err := os.Rename(auth+".new", auth); err != nil {
						t.Error(err)
					}
				}}
				m = setCheckpoint(t, f, r)
				st, err := m.SetUp(t.Context())
				if got, e := os.ReadFile(auth); e != nil || string(got) != independent {
					t.Fatalf("round %d: lost independent login, handed back=%t, error=%v", i, st.HandedBack, err)
				}
			}
		})
	}
}

// The file can already select the original provider when the final sync fails.
type uninstallSyncFailure struct {
	Codex
	syncErr error
}

func (c uninstallSyncFailure) Uninstall() error {
	if err := c.Codex.Uninstall(); err != nil {
		return err
	}
	if c.Check().Provider != "openai" {
		return errors.New("previous provider was not restored")
	}
	return c.syncErr
}

func TestReviewUninstallSync(t *testing.T) {
	f := newFixture(t)
	failure := errors.New("disk sync failed")
	f.codex = uninstallSyncFailure{f.codex, failure}
	m := New(f.dir, f.deps())
	st, err := m.HandBack(t.Context())
	if !errors.Is(err, failure) || st.HandedBack || f.accounts.handedBack {
		t.Fatalf("expected failed hand-back and completed rollback: %v", err)
	}
	final := f.codex.Check()
	if final.Condition != "ready" || final.Provider != "switcher" {
		t.Errorf("rollback left Codex selecting %q", final.Provider)
	}
	for _, text := range []string{err.Error(), stepText(st)} {
		if !strings.Contains(text, codexcfg.Selection(final.Outcome)) || strings.Contains(text, `selects "openai"`) {
			t.Errorf("stale rollback result: %s", text)
		}
	}
	off, err := m.SetUp(t.Context())
	if err != nil || !off.AlreadyOff || f.codex.Check().Condition != "ready" {
		t.Errorf("later off: already_off=%t, Codex %s", off.AlreadyOff, f.codex.Check().Condition)
	}
}

func TestReviewOffMoveNoEntry(t *testing.T) {
	f, m, account := rotateLoginDuringRestore(t)
	if err := f.codex.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.HandBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := m.current()
	if before.CodexConfig != "" || before.CodexLoginDigest == "" {
		t.Fatal("expected a verified login without an entry")
	}
	dir := filepath.Dir(f.codexPath)
	moved := filepath.Join(t.TempDir(), "moved")
	f.accounts.onAdopt = func() {
		if err := os.Rename(dir, moved); err != nil {
			t.Fatal(err)
		}
	}
	st, err := m.SetUp(t.Context())
	if _, ok := f.accounts.adopted[account.ID]; !ok {
		t.Fatal("did not reach adoption")
	}
	if _, statErr := os.Stat(filepath.Join(moved, "auth.json")); statErr != nil {
		t.Fatal(statErr)
	}
	if err == nil || !st.HandedBack || !f.accounts.handedBack || !strings.Contains(err.Error(), loginWarning) || !strings.Contains(stepText(st), loginWarning) || strings.Contains(stepText(st), "signed out") {
		t.Errorf("off after move: handed_back=%t, stopped=%t, signed_out=%t, warned=%t", st.HandedBack, f.accounts.handedBack, strings.Contains(stepText(st), "signed out"), strings.Contains(stepText(st), loginWarning))
	}
	rec := New(f.dir, f.deps()).current()
	if rec == nil || rec.CodexPath != before.CodexPath || rec.CodexLogin != account.ID || rec.CodexLoginDigest != before.CodexLoginDigest {
		t.Error("lost the recorded login claim")
	}
}
