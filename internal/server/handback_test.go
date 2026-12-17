package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"switcher/internal/codexcfg"
	"switcher/internal/handback"
	"switcher/internal/remote"
	"switcher/internal/store"
)

func TestHandbackRoutesHandBackAndSetUpFromThisMachineOnly(t *testing.T) {
	config := filepath.Join(codexTempDir(t), "config.toml")
	if err := os.WriteFile(config, []byte(`model_provider = "openai"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := codexcfg.InstallAt(config, 8787); err != nil {
		t.Fatal(err)
	}
	api := &API{Handback: handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(config, 8787, nil)})}
	mux := http.NewServeMux()
	api.registerHandbackRoutes(mux)

	for _, remoteAddr := range []string{"192.168.1.20:5000", "100.101.102.103:443"} {
		if w := phoneRequest(mux, http.MethodPost, "/api/handback", remoteAddr, map[string]bool{"enabled": true}); w.Code != http.StatusForbidden {
			t.Fatalf("hand back from %s: %d", remoteAddr, w.Code)
		}
	}
	if api.handedBack() {
		t.Fatal("handed back from another device")
	}
	if w := phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]string{}); w.Code != http.StatusBadRequest {
		t.Fatalf("missing choice: %d", w.Code)
	}
	w := phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": true})
	var answer struct {
		Handback handback.Status `json:"handback"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.Handback.HandedBack || len(answer.Handback.Steps) == 0 {
		t.Fatalf("hand back: %d %s", w.Code, w.Body)
	}
	if got := codexcfg.Check(config, 8787); got.Condition == "ready" {
		t.Fatal("Codex still uses Switcher")
	}
	if fields := api.LocalStateFields(httptest.NewRequest("GET", "/api/state", nil)); fields["handed_back"] != true {
		t.Fatalf("state: %v", fields["handed_back"])
	}
	if w := phoneRequest(mux, http.MethodGet, "/api/handback", "127.0.0.1:5000", nil); w.Code != http.StatusOK {
		t.Fatalf("status: %d", w.Code)
	}
	w = phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": false})
	if w.Code != http.StatusOK || api.handedBack() || codexcfg.Check(config, 8787).Condition != "ready" {
		t.Fatalf("set up again: %d %s", w.Code, w.Body)
	}
}

// keptAccounts is a Switcher account that cannot take its tokens back.
type keptAccounts struct{ account store.Account }

func (k keptAccounts) SelectedCodex(context.Context) (store.Account, bool, error) {
	return k.account, true, nil
}
func (k keptAccounts) Get(string) (store.Account, error)    { return k.account, nil }
func (k keptAccounts) AdoptToken(string, store.Token) error { return errors.New("disk full") }
func (k keptAccounts) SetHandedBack(bool)                   {}

// A set-up that stays handed back, because Codex's login could not be taken
// back, is an error: the dashboard and tray must not say it is set up.
func TestASetUpThatStaysHandedBackIsAConflict(t *testing.T) {
	codexDir := codexTempDir(t)
	config := filepath.Join(codexDir, "config.toml")
	dir := t.TempDir()
	account := store.Account{ID: "codex-1", Provider: "codex", Token: store.Token{AccessToken: "a", RefreshToken: "r", AccountID: "acct"}}
	api := &API{Handback: handback.New(dir, handback.Deps{Codex: handback.CodexFiles(config, 8787, nil), Accounts: keptAccounts{account}})}
	// Have Switcher write the original login and checkpoint its digest
	// before Codex refreshes it and adoption fails.
	if _, err := api.Handback.HandBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexcfg.AuthPath(config), []byte(`{"tokens":{"access_token":"a2","refresh_token":"codex-r2","account_id":"acct"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.registerHandbackRoutes(mux)
	w := phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": false})
	if w.Code != http.StatusConflict || !api.handedBack() {
		t.Fatalf("set up that stayed handed back: %d %s", w.Code, w.Body)
	}
}

func TestHandbackIsUnavailableWithoutAManager(t *testing.T) {
	api := &API{}
	mux := http.NewServeMux()
	api.registerHandbackRoutes(mux)
	if w := phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": true}); w.Code != http.StatusNotImplemented {
		t.Fatalf("no manager: %d", w.Code)
	}
}

// While handed back, neither sharing nor another Switcher can be turned on.
func TestHandedBackRefusesSharingAndAHost(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(codexTempDir(t), "config.toml")
	m := handback.New(dir, handback.Deps{Codex: handback.CodexFiles(config, 8787, nil)})
	if _, err := m.HandBack(context.Background()); err != nil {
		t.Fatal(err)
	}
	api := &API{Handback: m, RemoteClient: remote.NewClient(t.TempDir(), "k")}
	host, err := remote.NewHost(t.TempDir(), 0, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	api.RemoteHost = host
	mux := http.NewServeMux()
	api.Register(mux)
	for _, c := range []struct{ path, body string }{
		{"/api/remote/host", `{"enabled":true}`},
		{"/api/remote/connect", `{"address":"127.0.0.1","port":1,"code":"abc"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body))
		req.RemoteAddr, req.Host = "127.0.0.1:1", "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "handed back") {
			t.Errorf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
	}
	if host.Status().Enabled {
		t.Fatal("sharing turned on while handed back")
	}
}

func TestHandbackDamagedMenuAndResult(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("missing", filepath.Join(dir, "handback.json")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(codexTempDir(t), "config.toml")
	api := &API{CodexConfigPath: path, Handback: handback.New(dir, handback.Deps{Codex: handback.CodexFiles(path, 8787, nil)})}
	fields := api.LocalStateFields(httptest.NewRequest("GET", "/api/state", nil))
	if fields["handed_back"] != true || fields["handback_damaged"] != true {
		t.Error("menus cannot distinguish damaged state")
	}
	mux := http.NewServeMux()
	api.Register(mux)
	if w := phoneRequest(mux, http.MethodPost, "/api/cli-setup/codex/install", "127.0.0.1:5000", nil); w.Code != 409 {
		t.Errorf("install returned %d", w.Code)
	}
	w := phoneRequest(mux, http.MethodPost, "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": false})
	var reply struct{ Notice string }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || w.Code != 200 || !strings.Contains(reply.Notice, "may still hold") {
		t.Errorf("missing result warning: %d %v", w.Code, err)
	}
}

func TestLegacyHandbackStateAndCombinedNotice(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(codexTempDir(t), "config.toml")
	if err := os.WriteFile(filepath.Join(dir, "handback.json"), []byte(`{"phase":"handed_back","codex_config":"tracked","codex_login":"codex-1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	api := &API{CodexConfigPath: path, Handback: handback.New(dir, handback.Deps{Codex: handback.CodexFiles(path, 8787, nil)})}
	state := api.LocalStateFields(httptest.NewRequest("GET", "/api/state", nil))
	if state["handback_unverified"] != true || state["handback_damaged"] != false || state["handed_back"] != true {
		t.Error("missing unverified state")
	}
	mux := http.NewServeMux()
	api.Register(mux)
	w := phoneRequest(mux, "GET", "/api/handback", "127.0.0.1:5000", nil)
	var status struct{ Unverified bool }
	if json.Unmarshal(w.Body.Bytes(), &status) != nil || !status.Unverified {
		t.Error("unverified flag missing from status")
	}
	w = phoneRequest(mux, "POST", "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": false})
	var result struct {
		Notice   string
		Handback handback.Status
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || w.Code != 200 || result.Handback.HandedBack || !strings.Contains(result.Notice, "may still hold") || !strings.Contains(result.Notice, "not reconnected") || !strings.Contains(result.Notice, "switcher setup codex") {
		t.Error("missing combined notice")
	}
}

type adoptingAccounts struct{ keptAccounts }

func (adoptingAccounts) AdoptToken(string, store.Token) error { return nil }

func TestHandbackSignedOutNotice(t *testing.T) {
	config := filepath.Join(codexTempDir(t), "config.toml")
	account := store.Account{ID: "codex-1", Provider: "codex", Token: store.Token{AccessToken: "a", RefreshToken: "r", AccountID: "acct"}}
	api := &API{Handback: handback.New(t.TempDir(), handback.Deps{Codex: handback.CodexFiles(config, 8787, nil), Accounts: adoptingAccounts{keptAccounts{account}}})}
	if _, err := api.Handback.HandBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexcfg.AuthPath(config), []byte(`{"tokens":{"access_token":"a2","refresh_token":"r2","account_id":"acct"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api.registerHandbackRoutes(mux)
	w := phoneRequest(mux, "POST", "/api/handback", "127.0.0.1:5000", map[string]bool{"enabled": false})
	if _, err := os.Stat(codexcfg.AuthPath(config)); !os.IsNotExist(err) {
		t.Fatal("login remains")
	}
	var result struct{ Notice string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !strings.Contains(result.Notice, "Codex is signed out: sign it in again or set it up with Switcher.") {
		t.Error("signed out without a notice")
	}
}
