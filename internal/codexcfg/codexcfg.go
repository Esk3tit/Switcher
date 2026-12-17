// Package codexcfg installs and removes Switcher's model provider entry in
// the Codex CLI configuration while preserving the preceding provider
// selection and unrelated settings. Its journal makes interrupted edits
// recoverable without restoring an old full-file backup.
package codexcfg

import (
	"errors"
	"fmt"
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
	// ErrTripleQuotes means config.toml has three quote marks in a row
	// somewhere: a multiline string, or inside a comment or another string.
	// Switcher does not edit such a file, since it cannot tell its own lines
	// from a multiline string's. A *TripleQuotesError says on which line; it
	// also counts as ErrConfigConflict.
	// ErrHandedBack: Switcher is handed back, so it does not point Codex at
	// itself; hand-back's own way back does that.
	ErrHandedBack   = errors.New("Switcher is handed back")
	ErrTripleQuotes = errors.New("Codex's config.toml has three quote marks in a row")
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
func InstallAt(path string, port int) error { return execute(path, port, install) }

// Uninstall restores the recorded provider selection when ownership is
// tracked. An untracked legacy block requires UninstallLegacy explicitly.
func Uninstall(path string) error { return execute(path, 0, restore) }

// UninstallLegacy removes a recognized older Switcher block. Its former
// provider selection cannot be recovered from a legacy configuration.
func UninstallLegacy(path string) error { return execute(path, 0, removeLegacy) }

// ReselectAt explicitly makes Switcher active after a user chose another
// provider. Ordinary InstallAt never takes over that selection silently.
func ReselectAt(path string, port int) error { return execute(path, port, reselect) }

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
	Outcome
	Offers  []Offer `json:"offers,omitzero"`
	Refusal string  `json:"refusal,omitempty"`
}

// Offer describes one verified action. Outcome contains the target file
// and record facts, without recursively predicting another set of offers.
type Offer struct {
	Action      string  `json:"action"`
	Label       string  `json:"label"`
	Route       string  `json:"route"`
	Command     string  `json:"command"`
	FileChanged bool    `json:"file_changed"`
	Outcome     Outcome `json:"outcome"`
}

// Outcome is the observable configuration after an edit. Only the server
// fills HandedBack, when composing the offers with its own policy.
type Outcome struct {
	HandedBack       bool   `json:"handed_back,omitempty"`
	Condition        string `json:"condition"`
	ExpectedURL      string `json:"expected_url,omitempty"`
	Ownership        string `json:"ownership,omitempty"`
	PendingOperation string `json:"pending_operation,omitempty"`
	// Outdated reports an entry an older Switcher wrote, which makes Codex
	// ask for its own login (requires_openai_auth = true). Setting Codex up
	// again replaces it; Codex and tools that run it, such as T3 Code, then
	// need a restart.
	Outdated bool `json:"outdated,omitempty"`
	// Presence is separate from the value: an empty string is a
	// selection, and a table can exist without a base_url.
	ProviderPresent bool   `json:"provider_present,omitempty"`
	TablePresent    bool   `json:"table_present,omitempty"`
	Provider        string `json:"provider,omitempty"`
	// ProviderKnown says the whole file parsed, so Provider is what it
	// selects; false means it could not be read as TOML and the selection
	// is unknown, which is not the same as no model_provider line.
	ProviderKnown bool `json:"provider_known,omitempty"`
	// BaseURL is the base_url of the [model_providers.switcher] table in the
	// file, when the file has one.
	BaseURL string `json:"base_url,omitempty"`
	// Line is, for condition triple_quotes, the line where three quote marks
	// in a row first appear.
	Line int `json:"line,omitempty"`
}

// TripleQuotesError is ErrTripleQuotes with the line it was found on.
type TripleQuotesError struct{ Line int }

func (e *TripleQuotesError) Error() string {
	return fmt.Sprintf("%v on line %d", ErrTripleQuotes, e.Line)
}

func (e *TripleQuotesError) Is(target error) bool {
	return target == ErrTripleQuotes || target == ErrConfigConflict
}

// Describe says what a refused setup, undo or reselect means, as facts:
// what happened and what config.toml holds. It never says what to do next;
// that is the status's to offer. A failure that is not one of the known
// refusals (ownership, a lock, reading or writing) keeps its cause.
func Describe(err error) string {
	text := describe(err)
	if cause := causeOf(err); cause != "" {
		text = strings.TrimSuffix(text, ".") + " (" + cause + ")."
	}
	return text
}

func describe(err error) string {
	var quotes *TripleQuotesError
	switch {
	case errors.As(err, &quotes):
		return fmt.Sprintf("Nothing was changed: Codex's config.toml has three quote marks in a row on line %d (a multiline string, or inside a comment or another string), and Switcher does not edit a file that has them anywhere.", quotes.Line)
	case errors.Is(err, ErrHandedBack):
		return "Nothing was changed: Switcher is handed back, and while it is, it does not point Codex at itself."
	case errors.Is(err, ErrSelectionChanged):
		return "Nothing was changed: Codex's config.toml does not select Switcher."
	case errors.Is(err, ErrEntryRemoved):
		return "Nothing was changed: Codex's config.toml changed after an interrupted change and no longer has Switcher in it."
	case errors.Is(err, ErrLegacyOwnershipUnknown):
		return "Nothing was changed: an older Switcher's entry in Codex's config.toml has no record of the provider selected before it."
	case errors.Is(err, ErrInvalidConfig):
		return "Nothing was changed: Codex's config.toml is not valid TOML."
	case errors.Is(err, ErrConfigConflict):
		return "Nothing was changed: Switcher's own lines in Codex's config.toml are not as Switcher wrote them, or the file has a form Switcher does not edit."
	}
	return "Codex's config.toml could not be changed."
}

// causeOf is the error's own text when it says more than the refusal it
// is: where an ownership, lock or I/O failure happened, or why the file
// does not parse.
func causeOf(err error) string {
	var quotes *TripleQuotesError
	if errors.As(err, &quotes) {
		return ""
	}
	cause := err.Error()
	for _, known := range []error{ErrHandedBack, ErrSelectionChanged, ErrEntryRemoved, ErrLegacyOwnershipUnknown, ErrInvalidConfig, ErrConfigConflict} {
		if cause == known.Error() {
			return ""
		}
		// The refusal is already said; its details are the cause.
		cause = strings.TrimPrefix(cause, known.Error()+": ")
	}
	return cause
}

// Explain is the one message for a refused Codex change, on the server and
// in hand-back alike: what happened, with its cause, what config.toml
// selects as read back, and where to see what can be done.
func Explain(err error, status Status) string {
	text := Describe(err)
	if selection := Selection(status); selection != "" {
		text += " " + selection
	}
	return text + " Check Codex status for what Switcher can do."
}

// Selection says which provider config.toml selects, as read back from a
// file that parsed; empty when that is unknown.
func Selection(status Status) string {
	switch {
	case !status.ProviderKnown:
		return ""
	case status.Provider == providerID && status.BaseURL != "":
		return fmt.Sprintf("Codex's config.toml selects Switcher (%s).", status.BaseURL)
	case status.Provider == providerID && status.TablePresent:
		return "Codex's config.toml selects Switcher, with no non-empty base_url in its table."
	case status.Provider == providerID:
		return "Codex's config.toml selects Switcher, with no [model_providers.switcher] table."
	case status.ProviderPresent || status.Provider != "":
		return fmt.Sprintf("Codex's config.toml selects %q.", status.Provider)
	}
	return "Codex's config.toml has no model_provider line."
}

// Check plans the available actions in memory without changing the file or record.
func Check(path string, port int) Status {
	st, _ := checkAt(path, port)
	return st
}

func validateTOML(raw []byte) error {
	var config map[string]any
	return toml.Unmarshal(raw, &config)
}
