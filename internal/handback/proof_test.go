package handback

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// arrange changes what a hand-back left before the next action.
type arrange func(*testing.T, *fixture)

func asLeft(*testing.T, *fixture) {}

func noLogin(t *testing.T, f *fixture) { remove(t, codexcfg.AuthPath(f.codexPath)) }

func noAccount(_ *testing.T, f *fixture) { clear(f.accounts.accounts) }

func holding(login string) arrange {
	return func(t *testing.T, f *fixture) { writeTestFile(t, codexcfg.AuthPath(f.codexPath), login) }
}

// replaceWithLink moves path aside and links it to target instead.
func replaceWithLink(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Rename(path, path+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOffNeverChangesCurrentProfile(t *testing.T) {
	for _, kind := range []string{"same", "swapped", "already connected", "another connected", "unresolved", "setup unavailable"} {
		t.Run(kind, func(t *testing.T) {
			f, m, acct := handedBackWithCodexLogin(t)
			rec := *m.current()
			rec.CodexPath = ""
			switch kind {
			case "swapped", "another connected":
				b := codexTempDir(t)
				if kind == "swapped" {
					replaceWithLink(t, filepath.Dir(f.codexPath), b)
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
			if readText(t, auth) != login || len(f.accounts.adopted) != 0 {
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
			} else if !slices.ContainsFunc(st.Steps, func(s Step) bool { return slices.ContainsFunc(s.Offers, codexcfg.Offer.Connects) }) {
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
	noPath := func(r *record) { r.CodexPath = "" }
	noDigest := func(r *record) { r.CodexLoginDigest = "" }
	proven := func(*record) {}
	for _, c := range []struct {
		name    string
		record  func(*record)
		arrange arrange
	}{
		{"legacy complete", func(r *record) { r.CodexPath, r.Phase = "", "handed_back" }, asLeft},
		{"legacy interrupted", noPath, asLeft},
		{"entry only", func(r *record) { r.CodexPath, r.CodexLogin, r.CodexLoginDigest = "", "", "" }, asLeft},
		{"no digest", noDigest, asLeft},
		{"no file", noDigest, noLogin},
		{"own login", noDigest, holding(`{"tokens":{"refresh_token":"own","account_id":"acct"}}`)},
		{"would roll back", noDigest, func(_ *testing.T, f *fixture) {
			f.desktop.configured, f.desktop.restoreErr = true, errors.New("stopped")
		}},
		{"directory gone", proven, func(t *testing.T, f *fixture) { remove(t, filepath.Dir(f.codexPath)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, m, _ := handedBackWithCodexLogin(t)
			r := *m.current()
			r.Phase = "handing_back"
			c.record(&r)
			c.arrange(t, f)
			setCheckpoint(t, f, r)
			deps := f.deps()
			accounts := &observedAccounts{Accounts: f.accounts}
			codex := &observedProfile{Codex: f.codex}
			deps.Accounts, deps.Codex = accounts, codex
			path := filepath.Join(f.dir, "handback.json")
			before := readText(t, path)
			st, err := New(f.dir, deps).HandBack(t.Context())
			if err == nil || !st.HandedBack || accounts.resumed || !strings.Contains(err.Error(), "hand-back off") {
				t.Error("did not refuse early")
			}
			if c.name != "directory gone" && codex.checked {
				t.Error("consulted the unverified profile")
			}
			if readText(t, path) != before {
				t.Error("changed checkpoint")
			}
		})
	}
}

func TestLoginRecoveryEvidence(t *testing.T) {
	const digest, noDigest = true, false
	for _, c := range []struct {
		name    string
		digest  bool
		arrange arrange
		want    loginVerdict
	}{
		{"missing", noDigest, noLogin, loginAbsent},
		{"matching", noDigest, asLeft, loginOurs},
		{"own", noDigest, holding(`{"tokens":{"refresh_token":"own","account_id":"acct"}}`), loginUnknown},
		{"key", noDigest, holding(`{"OPENAI_API_KEY":"mock","tokens":{"refresh_token":"switcher-r","account_id":"acct"}}`), loginUnknown},
		{"other", digest, holding(`{"tokens":{"refresh_token":"own","account_id":"other"}}`), loginAbsent},
		{"removed", digest, noAccount, loginUnknown},
		{"missing account", noDigest, noAccount, loginUnknown},
		{"unreadable", digest, holding("{"), loginUnknown},
		{"config symlink", digest, func(t *testing.T, f *fixture) { replaceWithLink(t, f.codexPath, f.codexPath+"-old") }, loginUnknown},
		{"auth symlink", digest, func(t *testing.T, f *fixture) {
			auth := codexcfg.AuthPath(f.codexPath)
			replaceWithLink(t, auth, auth+"-old")
		}, loginUnknown},
		{"invalid config", digest, func(t *testing.T, f *fixture) { writeTestFile(t, f.codexPath, "x = [") }, loginUnknown},
		{"unknown id", digest, func(t *testing.T, f *fixture) {
			acct := *f.accounts.selected
			acct.Token.AccountID = ""
			f.accounts.accounts[acct.ID] = acct
			holding(`{"tokens":{"refresh_token":"other"}}`)(t, f)
		}, loginUnknown},
		{"signed out", digest, asLeft, loginOurs},
		{"refreshed", digest, holding(`{"tokens":{"refresh_token":"new","account_id":"acct"}}`), loginRefreshed},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, m, _ := handedBackWithCodexLogin(t)
			r := *m.current()
			r.CodexConfig = ""
			if !c.digest {
				r.CodexLoginDigest = ""
			}
			auth := codexcfg.AuthPath(f.codexPath)
			c.arrange(t, f)
			before, _ := os.ReadFile(auth)
			m = setCheckpoint(t, f, r)
			st, err := m.SetUp(t.Context())
			if err != nil || st.HandedBack {
				t.Fatalf("off failed: %v", err)
			}
			took := c.want == loginOurs || c.want == loginRefreshed
			if strings.Contains(stepText(st), "may still hold") != (c.want == loginUnknown) || strings.Contains(stepText(st), "Codex is signed out") != took {
				t.Error("incorrect recovery notice")
			}
			got, err := os.ReadFile(auth)
			if gone := took || before == nil; os.IsNotExist(err) != gone || !gone && string(got) != string(before) {
				t.Error("unexpected login change")
			}
			if (len(f.accounts.adopted) > 0) != (c.want == loginRefreshed) {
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
		replaceWithLink(t, filepath.Dir(f.codexPath), codexTempDir(t))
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

type cannotRemoveLogin struct {
	Codex
	err error
}

func (c cannotRemoveLogin) RemoveLoginIfUnchanged(string) error { return c.err }

func TestLoginDeletionFailure(t *testing.T) {
	for _, proof := range []bool{true, false} {
		f, m, _ := handedBackWithCodexLogin(t)
		rec := *m.current()
		if proof {
			writeTestFile(t, codexcfg.AuthPath(f.codexPath), `{"tokens":{"refresh_token":"new","account_id":"acct"}}`)
		} else {
			rec.CodexLoginDigest = ""
		}
		f.codex = cannotRemoveLogin{f.codex, os.ErrPermission}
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

func TestKeptLoginBlocksReversalEvenWithoutDigest(t *testing.T) {
	for _, proof := range []bool{true, false} {
		f, m, _ := handedBackWithCodexLogin(t)
		rec := *m.current()
		if !proof {
			rec.CodexLoginDigest = ""
		}
		const name = "auth.json.switcher-kept-test"
		f.codex = cannotRemoveLogin{f.codex, errors.Join(codexcfg.ErrLoginKept, errors.New(name))}
		m = setCheckpoint(t, f, rec)
		st, err := m.SetUp(t.Context())
		if !errors.Is(err, codexcfg.ErrLoginKept) || !st.HandedBack || !f.accounts.handedBack || !strings.Contains(stepText(st), name) {
			t.Errorf("kept login was not reported with proof=%v", proof)
		}
	}
}
