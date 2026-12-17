package handback

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"switcher/internal/store"
)

// Only an absent directory entry means off. A link, unreadable file or
// partial record must stop account use without supplying any recovery data.
func loadRecord(path string) *record {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	damaged := &record{Phase: "damaged"}
	if err != nil || !info.Mode().IsRegular() {
		return damaged
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return damaged
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return damaged
	}
	raw, err := io.ReadAll(f)
	var rec record
	if err != nil || !rec.decode(raw) {
		return damaged
	}
	return &rec
}

// Read each known field once, rejecting null (which encoding/json otherwise
// silently accepts for scalar fields). Future top-level fields are harmless.
func (r *record) decode(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	fields := map[string]any{
		"phase": &r.Phase, "since": &r.Since, "codex_path": &r.CodexPath, "codex_config": &r.CodexConfig,
		"codex_login": &r.CodexLogin, "codex_login_digest": &r.CodexLoginDigest,
		"desktop": &r.Desktop, "sharing": &r.Sharing, "use_host": &r.UseHost,
	}
	for d.More() {
		key, err := d.Token()
		var value json.RawMessage
		if err != nil || d.Decode(&value) != nil {
			return false
		}
		name := key.(string)
		target, known := fields[name]
		if !known {
			continue
		}
		if target == nil || string(value) == "null" || json.Unmarshal(value, target) != nil {
			return false
		}
		fields[name] = nil
		switch name {
		case "codex_config":
			if r.CodexConfig != "tracked" && r.CodexConfig != "legacy" {
				return false
			}
		case "codex_path":
			p := r.CodexPath
			if !filepath.IsAbs(p) || filepath.Clean(p) != p || filepath.Base(p) != "config.toml" || strings.ContainsRune(p, 0) {
				return false
			}
		case "codex_login":
			if !store.ValidAccountID(r.CodexLogin) {
				return false
			}
		case "codex_login_digest":
			if len(r.CodexLoginDigest) != 64 {
				return false
			}
			if _, err := hex.DecodeString(r.CodexLoginDigest); err != nil {
				return false
			}
		}
	}
	// A checkpoint precedes writing auth.json, so an account can legitimately
	// appear without its digest. The reverse is never written.
	return (r.Phase == "handing_back" || r.Phase == "handed_back") && (r.CodexLoginDigest == "" || r.CodexLogin != "")
}

func (r *record) hasCodexClaim() bool { return r.CodexConfig != "" || r.CodexLogin != "" }

// Evidence belongs to the original write. A restart cannot supply it.
func (r *record) codexProven() bool {
	return !r.hasCodexClaim() || r.CodexPath != "" && (r.CodexLogin == "" || r.CodexLoginDigest != "")
}
