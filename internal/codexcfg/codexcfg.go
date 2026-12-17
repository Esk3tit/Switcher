// Package codexcfg installs and removes Switcher's model provider entry in
// the Codex CLI configuration while preserving the preceding provider
// selection and unrelated settings. Its journal makes interrupted edits
// recoverable without restoring an old full-file backup.
package codexcfg

import (
	"errors"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var (
	// ErrConfigConflict means Switcher cannot prove that an edit is safe.
	ErrConfigConflict = errors.New("Codex configuration conflict")
	// ErrInvalidConfig means the existing TOML needs manual repair first.
	ErrInvalidConfig = errors.New("invalid Codex configuration")
	// ErrLegacyOwnershipUnknown means an untracked Switcher-looking block
	// cannot be removed without the explicit legacy-removal action.
	ErrLegacyOwnershipUnknown = errors.New("legacy Switcher configuration has no ownership record")
	// ErrSelectionChanged means a user switched away from Switcher after setup,
	// or chose another provider since an interrupted change stopped.
	ErrSelectionChanged = errors.New("Codex provider selection changed")
	// ErrEntryRemoved means an interrupted change was not resumed: the user
	// has since changed the file, and Switcher is not in it. Only a new setup
	// adds it.
	ErrEntryRemoved = errors.New("the Codex configuration changed after an interrupted change and no longer has Switcher in it")
	// ErrMultilineString means config.toml holds a multiline string (three
	// quotes), which Switcher does not edit: its lines cannot be told from
	// the string's. It also counts as ErrConfigConflict.
	ErrMultilineString = errors.New("Codex's config.toml has a multiline string, which Switcher does not edit")
)

// Switcher's proxy owns Codex's authentication: it drops whatever
// credential Codex sends and signs each request with the selected account,
// on a host, on a computer using a host and on one working on its own
// accounts alike. So the entry tells Codex that this provider needs no
// OpenAI login (requires_openai_auth = false). Codex then never sends its
// own login to Switcher, never asks to sign in, and reports itself ready to
// tools such as T3 Code on a computer that has no Codex login at all.
const (
	providerID  = "switcher"
	blockHeader = "[model_providers." + providerID + "]"
	block       = blockHeader + `
name = "Switcher"
base_url = "http://127.0.0.1:8787/codex/v1"
wire_api = "responses"
requires_openai_auth = false
`
	// olderBlock is the entry Switcher wrote before: Codex then asked for a
	// login of its own. Setup still recognizes it, and replaces it.
	olderBlock = blockHeader + `
name = "Switcher"
base_url = "http://127.0.0.1:8787/codex/v1"
wire_api = "responses"
requires_openai_auth = true
`
	providerLine = `model_provider = "switcher"`
)

// Install configures the default Switcher listener in the Codex user file.
func Install(path string) error { return InstallAt(path, 8787) }

// InstallAt configures the given listener, but never silently takes over a
// selection the user changed after an earlier Switcher installation.
func InstallAt(path string, port int) error { return installAt(path, port, false) }

// Uninstall restores the recorded provider selection when ownership is
// tracked. An untracked legacy block requires UninstallLegacy explicitly.
func Uninstall(path string) error { return uninstallAt(path, false) }

// UninstallLegacy removes a recognized older Switcher block. Its former
// provider selection cannot be recovered from a legacy configuration.
func UninstallLegacy(path string) error { return uninstallAt(path, true) }

// ReselectAt explicitly makes Switcher active after a user chose another
// provider. Ordinary InstallAt never takes over that selection silently.
func ReselectAt(path string, port int) error { return installAt(path, port, true) }

// Recover is Check for a caller about to undo the setup: it looks past an
// interrupted change at what the file now holds. It drops a record whose
// entry is gone and otherwise writes nothing, so whatever fails next leaves
// the interrupted change on record.
func Recover(path string, port int) (Status, error) { return recoverAt(path, port) }

func blockForPort(port int) string { return templateForPort(block, port) }

func templateForPort(template string, port int) string {
	return strings.Replace(template, ":8787/codex/v1", ":"+strconv.Itoa(port)+"/codex/v1", 1)
}

// Status inspects a user file, not a native Codex login or live request.
type Status struct {
	Condition        string `json:"condition"`
	ExpectedURL      string `json:"expected_url"`
	Ownership        string `json:"ownership,omitempty"`
	InstallAction    string `json:"install_action,omitempty"`
	RestoreAction    string `json:"restore_action,omitempty"`
	PendingOperation string `json:"pending_operation,omitempty"`
	// Outdated reports an entry an older Switcher wrote, which makes Codex
	// ask for its own login (requires_openai_auth = true). Setting Codex up
	// again replaces it; Codex and tools that run it, such as T3 Code, then
	// need a restart.
	Outdated bool `json:"outdated,omitempty"`
}

// Check is read-only. Interrupted transitions are reported as pending until
// a later explicit InstallAt or Uninstall reconciles the journal.
func Check(path string, port int) Status { return checkAt(path, port) }

func validateTOML(raw []byte) error {
	var config map[string]any
	return toml.Unmarshal(raw, &config)
}
