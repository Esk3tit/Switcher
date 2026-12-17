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

// ResolveCodexConfigPath follows Codex's two different home rules. An
// explicit home must already exist. In particular, link/.. means the
// parent of the link target, so don't clean the override before resolving.
func ResolveCodexConfigPath(getenv func(string) string) (string, error) {
	root := getenv("CODEX_HOME")
	var suffix string
	if root != "" {
		if !filepath.IsAbs(root) {
			cwd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			cwd, err = filepath.EvalSymlinks(cwd)
			if err != nil {
				return "", err
			}
			root = cwd + string(os.PathSeparator) + root
		}
	} else {
		home := getenv("HOME")
		if home == "" {
			var err error
			home, err = os.UserHomeDir()
			if err != nil {
				return "", err
			}
		}
		root = filepath.Join(home, ".codex")
		if !filepath.IsAbs(root) {
			return "", fmt.Errorf("Codex home %q is not absolute", root)
		}
		// The default may not exist yet. Lstat distinguishes a missing
		// suffix from a dangling link that EvalSymlinks must reject.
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
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("cannot resolve Codex home %q: %w", root, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("Codex home %q is not a directory", root)
	}
	return filepath.Join(resolved, suffix, "config.toml"), nil
}
