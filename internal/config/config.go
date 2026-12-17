// Package config resolves Switcher's filesystem layout and default settings.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Defaults for the HTTP server and the OAuth callback listener.
const (
	// DefaultPort is the port the Switcher server (UI + proxy) listens on.
	DefaultPort = 8787
	// CallbackPort must match the redirect URI registered for the Codex
	// OAuth client; changing it breaks the login flow.
	CallbackPort = 1455
	// ClaudeCallbackPort must match the redirect URI registered for the
	// Claude Code OAuth client.
	ClaudeCallbackPort = 54545
	// AntigravityCallbackPort must match the redirect URI registered for
	// the Antigravity Google OAuth client.
	AntigravityCallbackPort = 51121
	// GeminiCallbackPort must match the redirect URI registered for the
	// Gemini CLI Google OAuth client.
	GeminiCallbackPort = 51122
)

// Dir returns the Switcher data directory, creating it if needed and keeping
// it private to this user.
func Dir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		// No home directory is unrecoverable for a tool whose entire
		// purpose is storing per-user credentials.
		panic("switcher: cannot determine home directory: " + err.Error())
	}
	dir := filepath.Join(home, ".switcher")
	_ = os.MkdirAll(dir, 0o700)
	// The menu bar app may have created it with default permissions; the
	// accounts, caches and logs inside are this user's alone.
	if info, err := os.Lstat(dir); err == nil && info.IsDir() && info.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700)
	}
	return dir
}

// ResolveCodexConfigPath follows Codex's home rules: an explicit home must
// exist, and the default one may not yet.
func ResolveCodexConfigPath(getenv func(string) string) (string, error) {
	if home := getenv("CODEX_HOME"); home != "" {
		return CodexConfigIn(home)
	}
	home := getenv("HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	root, suffix := filepath.Join(home, ".codex"), ""
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("Codex home %q is not absolute", root)
	}
	// Lstat distinguishes a missing suffix from a dangling link that
	// EvalSymlinks must reject.
	for {
		_, err := os.Lstat(root)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || root == filepath.Dir(root) {
			return "", err
		}
		suffix = filepath.Join(filepath.Base(root), suffix)
		root = filepath.Dir(root)
	}
	existing, err := CodexConfigIn(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(existing), suffix, "config.toml"), nil
}

// CodexConfigIn is config.toml in an existing Codex home.
func CodexConfigIn(home string) (string, error) {
	if !filepath.IsAbs(home) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		cwd, err = filepath.EvalSymlinks(cwd)
		if err != nil {
			return "", err
		}
		// Not Join: link/.. is the link target's parent, so cleaning it
		// first names another directory.
		home = cwd + string(os.PathSeparator) + home
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", fmt.Errorf("cannot resolve Codex home %q: %w", home, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Codex home %q is not a directory", home)
	}
	return filepath.Join(resolved, "config.toml"), nil
}
