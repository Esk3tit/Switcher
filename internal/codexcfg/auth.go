package codexcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"
)

// Codex keeps its own login in auth.json beside config.toml, unless
// cli_auth_credentials_store sends it to the system keyring (Keychain on
// macOS, Secret Service on Linux). Switcher writes that file only when Codex
// has no login at all, so a tool handed back to OpenAI can still start.

// AuthTokens is a ChatGPT login in Codex's auth.json shape.
type AuthTokens struct {
	IDToken      string `json:"id_token"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id,omitempty"`
}

// Login describes Codex's own login, without exposing it.
type Login struct {
	// Store is where Codex keeps it: "file", "keyring" or "auto".
	Store string `json:"store"`
	// Present reports a login Codex can use: tokens or an API key.
	Present bool `json:"present"`
	// AccountID is the ChatGPT account of a token login.
	AccountID string `json:"account_id,omitempty"`
	// APIKey reports an OpenAI API key beside or instead of the tokens.
	APIKey    bool `json:"api_key,omitempty"`
	tokens    *AuthTokens
	lastFresh time.Time
	digest    string
}

// Digest identifies the auth.json the login was read from, for
// RemoveLoginIfUnchanged; "" when there was none.
func (l Login) Digest() string { return l.digest }

// Tokens returns the login's tokens, if it is a ChatGPT login.
func (l Login) Tokens() (AuthTokens, time.Time, bool) {
	if l.tokens == nil {
		return AuthTokens{}, time.Time{}, false
	}
	return *l.tokens, l.lastFresh, true
}

type authFile struct {
	AuthMode     string      `json:"auth_mode,omitempty"`
	OpenAIAPIKey *string     `json:"OPENAI_API_KEY"`
	Tokens       *AuthTokens `json:"tokens,omitempty"`
	LastRefresh  string      `json:"last_refresh,omitempty"`
}

// AuthPath is Codex's auth.json for the given config.toml.
func AuthPath(configPath string) string {
	if configPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(configPath), "auth.json")
}

// Read both settings and credentials relative to the same pinned profile.
// Only a missing setting means file storage by default.
func (f *configFiles) authStore() (string, error) {
	raw, _, err := f.read(f.base, false)
	if err != nil {
		return "", err
	}
	var cfg struct {
		Store *string `toml:"cli_auth_credentials_store"`
	}
	if toml.Unmarshal(raw, &cfg) != nil {
		return "", errors.New("could not read the login storage setting in config.toml")
	}
	if cfg.Store == nil {
		return "file", nil
	}
	switch *cfg.Store {
	case "file", "keyring", "auto":
		return *cfg.Store, nil
	default:
		return "", errors.New("unknown Codex login storage setting")
	}
}

func (f *configFiles) requireFileStorage() error {
	storage, err := f.authStore()
	if err != nil {
		return err
	}
	if storage != "file" {
		return errors.New("Codex does not use file login storage")
	}
	return nil
}

func (f *configFiles) authFile() ([]byte, bool, error) {
	raw, exists, err := f.read("auth.json", false)
	if err == nil && len(raw) > 1<<20 {
		return nil, false, errors.New("Codex auth.json is too large")
	}
	return raw, exists, err
}

// ReadLogin inspects Codex's own login. A login kept in the keyring is not
// read: Present is then true because Switcher cannot tell, and leaves it be.
func ReadLogin(configPath string) (Login, error) {
	if configPath == "" {
		return Login{}, ErrNoCodex
	}
	files, err := openConfigFiles(configPath, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return Login{Store: "file"}, nil
	}
	if err != nil {
		return Login{}, err
	}
	defer files.close()
	storage, err := files.authStore()
	if err != nil {
		return Login{}, err
	}
	login := Login{Store: storage}
	if storage != "file" {
		login.Present = true
		return login, nil
	}
	raw, exists, err := files.authFile()
	if err != nil || !exists {
		return login, err
	}
	login.digest = digest(raw)
	var f authFile
	if len(bytes.TrimSpace(raw)) == 0 {
		return login, nil
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		// Something Codex wrote that Switcher does not understand is still
		// Codex's: never replace it.
		login.Present = true
		return login, nil
	}
	if f.OpenAIAPIKey != nil && *f.OpenAIAPIKey != "" {
		login.Present, login.APIKey = true, true
	}
	if f.Tokens != nil && f.Tokens.RefreshToken != "" {
		login.Present = true
		tokens := *f.Tokens
		login.tokens, login.AccountID = &tokens, tokens.AccountID
		login.lastFresh, _ = time.Parse(time.RFC3339Nano, f.LastRefresh)
	}
	return login, nil
}

// ErrNoCodex reports that Codex has never run here: its directory is missing.
var ErrNoCodex = errors.New("Codex has not run on this computer")

// ErrLoginWriteUncertain means the failed write could not be cleaned up.
var ErrLoginWriteUncertain = errors.New("the incomplete Codex login could not be removed")

// HasRun reports whether Codex has run here: its directory exists.
func HasRun(configPath string) bool {
	if configPath == "" {
		return false
	}
	info, err := os.Lstat(filepath.Dir(configPath))
	return err == nil && info.IsDir()
}

// WriteLogin creates auth.json with a ChatGPT login and returns the digest of
// what it wrote. It never replaces an existing file, and never creates
// Codex's directory: a login nobody uses would only rotate alongside
// Switcher's copy once Codex is installed.
func WriteLogin(configPath string, tokens AuthTokens, now time.Time) (string, error) {
	if configPath == "" {
		return "", ErrNoCodex
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" {
		return "", errors.New("the account has no complete login to hand to Codex")
	}
	files, err := openConfigFiles(configPath, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNoCodex
	}
	if err != nil {
		return "", err
	}
	defer files.close()
	if err := files.requireFileStorage(); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(authFile{AuthMode: "chatgpt", Tokens: &tokens, LastRefresh: now.UTC().Format(time.RFC3339Nano)}, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	fd, err := unix.Openat(files.dir, "auth.json", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), "auth.json")
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", files.failedLoginWrite(err)
	}
	return digest(raw), nil
}

func (f *configFiles) failedLoginWrite(cause error) error {
	if err := unix.Unlinkat(f.dir, "auth.json", 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return errors.Join(ErrLoginWriteUncertain, cause, err)
	}
	return cause
}

// RemoveLoginIfUnchanged only removes the login observed by the caller.
func RemoveLoginIfUnchanged(configPath, written string) error {
	if configPath == "" {
		return ErrNoCodex
	}
	files, err := openConfigFiles(configPath, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer files.close()
	if err := files.requireFileStorage(); err != nil {
		return err
	}
	raw, exists, err := files.authFile()
	if err != nil || !exists || digest(raw) != written {
		return err
	}
	return unix.Unlinkat(files.dir, "auth.json", 0)
}
