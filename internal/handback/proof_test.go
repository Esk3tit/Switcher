package handback

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/config"
)

func setCheckpoint(t *testing.T, f *fixture, rec record) *Manager {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	f.leaveRecord(t, string(raw))
	return New(f.dir, f.deps())
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOffNeverChangesCurrentProfile(t *testing.T) {
	for _, kind := range []string{"same", "swapped", "already connected", "another connected", "unresolved", "setup unavailable"} {
		t.Run(kind, func(t *testing.T) {
			f, m, acct := handedBackWithCodexLogin(t)
			rec := *m.current()
			rec.CodexPath = ""
			original := f.codexPath
			switch kind {
			case "swapped", "another connected":
				b := codexTempDir(t)
				if kind == "swapped" {
					dir := filepath.Dir(original)
					if err := os.Rename(dir, dir+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(b, dir); err != nil {
						t.Fatal(err)
					}
				}
				f.codexPath = filepath.Join(b, "config.toml")
				f.codex = CodexFiles(f.codexPath, 8787, nil)
				writeTestFile(t, f.codexPath, "model_provider='other'\n")
				writeTestFile(t, codexcfg.AuthPath(f.codexPath), `{"tokens":{"account_id":"acct","id_token":"`+idToken(acct.Email)+`","access_token":"other","refresh_token":"other"}}`)
			case "unresolved":
				f.codex = CodexFiles("", 8787, errors.New("profile missing"))
			case "already connected":
				rec.Phase = "handing_back"
			case "setup unavailable":
				writeTestFile(t, f.codexPath, "invalid = [")
			}
			connected := strings.Contains(kind, "connected")
			if connected {
				if err := f.codex.Install(); err != nil {
					t.Fatal(err)
				}
			}
			auth := codexcfg.AuthPath(f.codexPath)
			before, login := readText(t, f.codexPath), readText(t, auth)
			m = setCheckpoint(t, f, rec)
			st, err := m.SetUp(t.Context())
			if err != nil || st.HandedBack || f.accounts.handedBack {
				t.Fatalf("legacy off failed: %v", err)
			}
			if got, err := os.ReadFile(auth); err != nil || string(got) != login || len(f.accounts.adopted) != 0 {
				t.Error("adopted or changed an unowned login")
			}
			if readText(t, f.codexPath) != before || st.CodexPath != "" {
				t.Error("changed or claimed an unowned profile")
			}
			msg := stepText(st)
			if !strings.Contains(msg, "may still hold") || !strings.Contains(msg, "auth.json") {
				t.Error("missing login warning")
			}
			if connected {
				if !strings.Contains(msg, "selects Switcher") {
					t.Error("missing existing selection")
				}
				return
			}
			if !strings.Contains(msg, "not reconnected") {
				t.Error("missing reconnect result")
			}
			if kind == "unresolved" || kind == "setup unavailable" {
				if !strings.Contains(msg, "unavailable") {
					t.Error("missing reason for unavailable setup")
				}
			} else {
				for _, step := range st.Steps {
					for _, o := range step.Offers {
						if o.Connects() {
							return
						}
					}
				}
				t.Error("missing setup offer")
			}
		})
	}
}

type observedAccounts struct {
	Accounts
	resumed bool
}

func (a *observedAccounts) SetHandedBack(on bool) {
	if !on {
		a.resumed = true
	}
	a.Accounts.SetHandedBack(on)
}

type observedProfile struct {
	Codex
	checked bool
}

func (c *observedProfile) Profile() (string, error) { c.checked = true; return c.Codex.Profile() }

func TestUnverifiedHandBackRefusesBeforeAnyChange(t *testing.T) {
	for _, kind := range []string{"legacy complete", "legacy interrupted", "entry only", "no digest", "no file", "own login", "would roll back", "directory gone"} {
		t.Run(kind, func(t *testing.T) {
			f, m, _ := handedBackWithCodexLogin(t)
			r := *m.current()
			r.Phase = "handing_back"
			switch kind {
			case "legacy complete":
				r.CodexPath = ""
				r.Phase = "handed_back"
			case "legacy interrupted":
				r.CodexPath = ""
			case "entry only":
				r.CodexPath = ""
				r.CodexLogin = ""
				r.CodexLoginDigest = ""
			case "directory gone":
				if err := os.RemoveAll(filepath.Dir(f.codexPath)); err != nil {
					t.Fatal(err)
				}
			default:
				r.CodexLoginDigest = ""
				if kind == "no file" {
					if err := os.Remove(codexcfg.AuthPath(f.codexPath)); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "own login" {
					writeTestFile(t, codexcfg.AuthPath(f.codexPath), `{"tokens":{"refresh_token":"own","account_id":"acct"}}`)
				}
				if kind == "would roll back" {
					f.desktop.configured = true
					f.desktop.restoreErr = errors.New("stopped")
				}
			}
			setCheckpoint(t, f, r)
			deps := f.deps()
			accounts := &observedAccounts{Accounts: f.accounts}
			deps.Accounts = accounts
			c := &observedProfile{Codex: f.codex}
			deps.Codex = c
			m = New(f.dir, deps)
			path := filepath.Join(f.dir, "handback.json")
			before := readText(t, path)
			st, err := m.HandBack(t.Context())
			if err == nil || !st.HandedBack || accounts.resumed || !strings.Contains(err.Error(), "hand-back off") {
				t.Error("did not refuse early")
			}
			if kind != "directory gone" && c.checked {
				t.Error("consulted the unverified profile")
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != before {
				t.Error("changed checkpoint")
			}
		})
	}
}

func TestLoginRecoveryEvidence(t *testing.T) {
	for _, kind := range []string{"missing", "matching", "own", "key", "other", "removed", "missing account", "unreadable", "config symlink", "auth symlink", "invalid config", "unknown id", "signed out", "refreshed"} {
		t.Run(kind, func(t *testing.T) {
			f, m, acct := handedBackWithCodexLogin(t)
			r := *m.current()
			r.CodexConfig = ""
			auth := codexcfg.AuthPath(f.codexPath)
			switch kind {
			case "missing", "matching", "own", "key", "missing account":
				r.CodexLoginDigest = ""
			}
			switch kind {
			case "missing":
				if err := os.Remove(auth); err != nil {
					t.Fatal(err)
				}
			case "own":
				writeTestFile(t, auth, `{"tokens":{"refresh_token":"own","account_id":"acct"}}`)
			case "key":
				writeTestFile(t, auth, `{"OPENAI_API_KEY":"mock","tokens":{"refresh_token":"switcher-r","account_id":"acct"}}`)
			case "other":
				writeTestFile(t, auth, `{"tokens":{"refresh_token":"own","account_id":"other"}}`)
			case "removed", "missing account":
				delete(f.accounts.accounts, acct.ID)
			case "unreadable":
				writeTestFile(t, auth, "{")
			case "invalid config":
				writeTestFile(t, f.codexPath, "x = [")
			case "config symlink", "auth symlink":
				p := f.codexPath
				if kind == "auth symlink" {
					p = auth
				}
				if err := os.Rename(p, p+"-real"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(p+"-real", p); err != nil {
					t.Fatal(err)
				}
			case "unknown id":
				acct.Token.AccountID = ""
				f.accounts.accounts[acct.ID] = acct
				writeTestFile(t, auth, `{"tokens":{"refresh_token":"other"}}`)
			case "refreshed":
				writeTestFile(t, auth, `{"tokens":{"refresh_token":"new","account_id":"acct"}}`)
			}
			before, _ := os.ReadFile(auth)
			m = setCheckpoint(t, f, r)
			st, err := m.SetUp(t.Context())
			if err != nil || st.HandedBack {
				t.Fatalf("off failed: %v", err)
			}
			took := kind == "matching" || kind == "signed out" || kind == "refreshed"
			warn := !took && kind != "missing" && kind != "other"
			if strings.Contains(stepText(st), "may still hold") != warn || strings.Contains(stepText(st), "codex login to give it one") != took {
				t.Error("incorrect recovery notice")
			}
			got, e := os.ReadFile(auth)
			if (took || kind == "missing") != os.IsNotExist(e) || (!took && string(got) != string(before)) {
				t.Error("unexpected login change")
			}
			if (len(f.accounts.adopted) > 0) != (kind == "refreshed") {
				t.Error("unexpected adoption")
			}
		})
	}
}

func TestUnreclaimableStorage(t *testing.T) {
	for _, storage := range []string{"keyring", "auto"} {
		for _, proof := range []string{"verified", "no digest"} {
			for _, action := range []string{"off", "retry", "rollback", "repeat"} {
				t.Run(storage+"/"+proof+"/"+action, func(t *testing.T) {
					f, m, _ := handedBackWithCodexLogin(t)
					rec := *m.current()
					rec.Phase = "handing_back"
					if action == "repeat" {
						rec.Phase = "handed_back"
					}
					if proof == "no digest" {
						rec.CodexLoginDigest = ""
					}
					writeTestFile(t, f.codexPath, "cli_auth_credentials_store = '"+storage+"'\n")
					m = setCheckpoint(t, f, rec)
					accounts := &observedAccounts{Accounts: f.accounts}
					m.deps.Accounts = accounts
					var st Status
					var err error
					switch action {
					case "off":
						st, err = m.SetUp(t.Context())
					case "retry", "repeat":
						st, err = m.HandBack(t.Context())
					case "rollback":
						tr := transition{Manager: m, rec: rec}
						st, err = tr.rollback("test", errors.New("later failure"))
					}
					if action == "off" {
						if err != nil || st.HandedBack || !strings.Contains(stepText(st), "may still hold") {
							t.Error("off did not warn and finish")
						}
					} else if err == nil || !st.HandedBack || accounts.resumed || m.current().CodexLogin != rec.CodexLogin || m.current().CodexLoginDigest != rec.CodexLoginDigest {
						t.Error("lost claim or resumed accounts")
					}
					if _, err := os.Stat(codexcfg.AuthPath(f.codexPath)); err != nil {
						t.Error("changed login")
					}
				})
			}
		}
	}
}

func TestHandBackChecksDirectoryBeforeClaude(t *testing.T) {
	for _, kind := range []string{"fresh", "retry", "resolved"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			f.claude.loggedIn = false
			target := codexTempDir(t)
			link := filepath.Join(codexTempDir(t), ".codex")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(link, "config.toml")
			if kind == "resolved" {
				var err error
				path, err = config.ResolveCodexConfigPath(func(key string) string {
					if key == "CODEX_HOME" {
						return link
					}
					return ""
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			f.codex = CodexFiles(path, 8787, nil)
			if kind == "retry" {
				f.leaveRecord(t, `{"phase":"handing_back"}`)
			}
			p := filepath.Join(f.dir, "handback.json")
			before, _ := os.ReadFile(p)
			st, err := New(f.dir, f.deps()).HandBack(t.Context())
			if kind == "resolved" {
				if err != nil || !st.HandedBack {
					t.Error("refused a resolved symlink")
				}
				return
			}
			after, _ := os.ReadFile(p)
			if err == nil || f.claude.used || string(before) != string(after) {
				t.Error("late profile check")
			}
		})
	}
}

func TestRollbackRefusesSwappedDirectory(t *testing.T) {
	f, m, acct := rotateLoginDuringRestore(t)
	f.desktop.onRestore = func() {
		dir := filepath.Dir(f.codexPath)
		b := codexTempDir(t)
		if err := os.Rename(dir, dir+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(b, dir); err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, codexcfg.AuthPath(f.codexPath), `{"tokens":{"id_token":"`+idToken(acct.Email)+`","refresh_token":"other","account_id":"acct"}}`)
	}
	f.desktop.restoreErr = errors.New("stop")
	st, err := m.HandBack(t.Context())
	if err == nil || !st.HandedBack || len(f.accounts.adopted) != 0 {
		t.Error("rollback followed a symlink")
	}
	if _, err := os.Stat(codexcfg.AuthPath(f.codexPath)); err != nil {
		t.Error("removed competing login")
	}
}

func TestReclaimDetectsStorageSwitch(t *testing.T) {
	f, m, _ := handedBackWithCodexLogin(t)
	auth := codexcfg.AuthPath(f.codexPath)
	writeTestFile(t, auth, `{"tokens":{"refresh_token":"first","account_id":"acct"}}`)
	f.accounts.onAdopt = func() {
		writeTestFile(t, auth, `{"tokens":{"refresh_token":"second","account_id":"acct"}}`)
		writeTestFile(t, f.codexPath, "cli_auth_credentials_store = 'keyring'\n")
	}
	st, err := m.SetUp(t.Context())
	if err == nil || !st.HandedBack || strings.Contains(stepText(st), "took back") {
		t.Error("reported a login taken despite storage change")
	}
}

type failedLoginWrite struct {
	Codex
	err error
}

func (c failedLoginWrite) WriteLogin(codexcfg.AuthTokens) (string, error) { return "", c.err }
func TestFailedLoginWriteAccounting(t *testing.T) {
	for _, kind := range []string{"ordinary", "uncertain", "checkpoint"} {
		t.Run(kind, func(t *testing.T) {
			f, m, _ := handedBackWithCodexLogin(t)
			if _, err := m.SetUp(t.Context()); err != nil {
				t.Fatal(err)
			}
			if kind == "checkpoint" {
				if err := f.codex.Uninstall(); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(f.dir, "handback.json.tmp"), 0700); err != nil {
					t.Fatal(err)
				}
				tr := transition{Manager: m, rec: record{Phase: "handing_back", CodexPath: f.codexPath}}
				if err := tr.handBackCodex(t.Context()); err == nil || tr.rec.CodexLogin != "" {
					t.Error("failed checkpoint retained claim")
				}
				return
			}
			cause := errors.New("write failed")
			if kind == "uncertain" {
				cause = codexcfg.ErrLoginWriteUncertain
			}
			f.codex = failedLoginWrite{f.codex, cause}
			m = New(f.dir, f.deps())
			st, err := m.HandBack(t.Context())
			if err == nil || st.HandedBack != (kind == "uncertain") {
				t.Error("unexpected rollback")
			}
			if kind == "uncertain" {
				r := New(f.dir, f.deps()).current()
				if r == nil || r.CodexLogin == "" || r.CodexLoginDigest != "" || !f.accounts.handedBack {
					t.Error("lost uncertain claim")
				}
			}
		})
	}
}

type cannotRemoveLogin struct{ Codex }

func (c cannotRemoveLogin) RemoveLoginIfUnchanged(string) error { return os.ErrPermission }

func TestLoginDeletionFailure(t *testing.T) {
	for _, proof := range []bool{true, false} {
		f, m, _ := handedBackWithCodexLogin(t)
		rec := *m.current()
		if proof {
			writeTestFile(t, codexcfg.AuthPath(f.codexPath), `{"tokens":{"refresh_token":"new","account_id":"acct"}}`)
		} else {
			rec.CodexLoginDigest = ""
		}
		f.codex = cannotRemoveLogin{f.codex}
		m = setCheckpoint(t, f, rec)
		st, err := m.SetUp(t.Context())
		if (err != nil) != proof || st.HandedBack != proof || f.accounts.handedBack != proof || (len(f.accounts.adopted) > 0) != proof {
			t.Errorf("wrong reversal after deletion failure with proof=%v", proof)
		}
		if !proof && !strings.Contains(stepText(st), loginWarning) {
			t.Error("missing login warning")
		}
		if _, err := os.Stat(codexcfg.AuthPath(f.codexPath)); err != nil {
			t.Error("login was lost")
		}
	}
}
