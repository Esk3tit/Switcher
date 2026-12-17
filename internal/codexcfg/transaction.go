package codexcfg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const journalName = "config.toml.switcher-state.json"
const journalVersion = 1

type journal struct {
	Version        int    `json:"version"`
	Path           string `json:"path"`
	Phase          string `json:"phase"`     // prepared or active
	Operation      string `json:"operation"` // install, update, restore, or reselect
	SourceDigest   string `json:"source_digest,omitempty"`
	TargetDigest   string `json:"target_digest,omitempty"`
	SourceExists   bool   `json:"source_exists,omitempty"`
	TargetExists   bool   `json:"target_exists,omitempty"`
	OriginalLine   string `json:"original_line,omitempty"`
	OwnedLine      string `json:"owned_line"`
	InsertedPrefix string `json:"inserted_prefix,omitempty"`
	BlockSeparator string `json:"block_separator,omitempty"`
	OwnedBlock     string `json:"owned_block"`
	InstalledPort  int    `json:"installed_port"`
	TargetPort     int    `json:"target_port,omitempty"`
	TargetBlock    string `json:"target_block,omitempty"` // the entry an update or reselect writes; older releases left it out
	CreatedConfig  bool   `json:"created_config,omitempty"`
}

type textSpan struct{ start, end int }

func (s textSpan) valid() bool { return s.end > s.start }

type tomlLayout struct {
	selection  textSpan
	block      textSpan
	firstTable int
	selected   string
	line       string // the selection line as written, with its ending
	blockPort  int
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func parseLayout(raw []byte) (tomlLayout, error) {
	var layout tomlLayout
	layout.firstTable = len(raw)
	// Invalid TOML is reported as such first, an unfinished multiline
	// string too.
	if err := validateTOML(raw); err != nil {
		return layout, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if line := tripleQuoteLine(raw); line > 0 {
		return layout, &TripleQuotesError{Line: line}
	}
	// The validated TOML is also decoded by Check. Source spans below are
	// conservative: when a valid TOML form is not unambiguously editable,
	// return a conflict instead of rewriting a user's config.
	section := ""
	for start := 0; start < len(raw); {
		end := start + bytes.IndexByte(raw[start:], '\n') + 1
		if end <= start {
			end = len(raw)
		}
		trimmed := strings.TrimSpace(string(raw[start:end]))
		if strings.HasPrefix(trimmed, "[") {
			closing := strings.Index(trimmed, "]")
			if closing < 0 {
				return layout, fmt.Errorf("%w: unsupported table header", ErrConfigConflict)
			}
			header := trimmed[:closing+1]
			if strings.HasPrefix(header, "[[model_providers.switcher") || strings.HasPrefix(header, "[model_providers.switcher.") {
				return layout, fmt.Errorf("%w: nested Switcher table is not owned by this setup", ErrConfigConflict)
			}
			if layout.block.valid() && layout.block.end == len(raw) {
				layout.block.end = start
			}
			if layout.firstTable == len(raw) {
				layout.firstTable = start
			}
			section = strings.Trim(header, "[]")
			if header == blockHeader {
				if layout.block.valid() {
					return layout, fmt.Errorf("%w: duplicate Switcher table", ErrConfigConflict)
				}
				layout.block = textSpan{start, len(raw)}
			}
		} else if section == "" && strings.HasPrefix(trimmed, "model_provider") {
			key, _, ok := strings.Cut(trimmed, "=")
			if ok && strings.TrimSpace(key) == "model_provider" {
				if layout.selection.valid() {
					return layout, fmt.Errorf("%w: duplicate model_provider", ErrConfigConflict)
				}
				layout.selection = textSpan{start, end}
				layout.line = string(raw[start:end])
			}
		}
		start = end
	}
	var parsed map[string]any
	if err := toml.Unmarshal(raw, &parsed); err != nil {
		return layout, err
	}
	layout.selected, _ = parsed["model_provider"].(string)
	if _, exists := parsed["model_provider"]; exists && !layout.selection.valid() {
		return layout, fmt.Errorf("%w: quoted or dotted provider selection is unsupported", ErrConfigConflict)
	}
	providers, _ := parsed["model_providers"].(map[string]any)
	if block, ok := providers["switcher"].(map[string]any); ok {
		if !layout.block.valid() {
			return layout, fmt.Errorf("%w: inline Switcher table is unsupported", ErrConfigConflict)
		}
		// The same table can be added to under a header spelled another way.
		_, _, here, err := splitSettings(raw[layout.block.start:layout.block.end])
		if err != nil || !sameValue(here, any(block)) {
			return layout, fmt.Errorf("%w: part of the Switcher table is outside its entry", ErrConfigConflict)
		}
		base, _ := block["base_url"].(string)
		if u, err := url.Parse(base); err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.Path == "/codex/v1" {
			layout.blockPort, _ = strconv.Atoi(u.Port())
		}
	}
	return layout, nil
}

// tripleQuoteLine is the line where three quote marks in a row first
// appear, or 0.
func tripleQuoteLine(raw []byte) int {
	at := -1
	for _, quotes := range []string{`"""`, `'''`} {
		if i := bytes.Index(raw, []byte(quotes)); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	if at < 0 {
		return 0
	}
	return bytes.Count(raw[:at], []byte("\n")) + 1
}

func eol(raw []byte) string {
	if bytes.Contains(raw, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

func replaceSpan(raw []byte, span textSpan, replacement string) []byte {
	out := append([]byte(nil), raw[:span.start]...)
	out = append(out, replacement...)
	return append(out, raw[span.end:]...)
}

func generatedBlock(port int, newline string) string { return blockFrom(block, port, newline) }

func blockFrom(template string, port int, newline string) string {
	return strings.ReplaceAll(templateForPort(template, port), "\n", newline)
}

// knownBlocks are the entries a Switcher has written for a listener, the
// current one first. An older one is recognized so it can be replaced or
// removed, never written again.
func knownBlocks(port int, newline string) []string {
	return []string{generatedBlock(port, newline), blockFrom(olderBlock, port, newline)}
}

// ownedNewline is the line ending the journal's owned lines use.
func ownedNewline(j journal) string { return strings.TrimPrefix(j.OwnedLine, providerLine) }

// outdated reports an owned entry that is not the one this Switcher writes.
// It is judged in the entry's own line endings: an untracked entry can end
// its lines differently from the selection line above it.
func outdated(j journal) bool {
	newline := "\n"
	if strings.Contains(j.OwnedBlock, "\r\n") {
		newline = "\r\n"
	}
	return j.OwnedBlock != generatedBlock(j.InstalledPort, newline)
}

func createInstall(raw []byte, exists bool, port int, path string) ([]byte, journal, error) {
	layout, err := parseLayout(raw)
	if err != nil {
		return nil, journal{}, err
	}
	if layout.block.valid() {
		return nil, journal{}, fmt.Errorf("%w: an untracked Switcher table already exists", ErrConfigConflict)
	}
	newline := eol(raw)
	if len(raw) > 0 && !bytes.HasSuffix(raw, []byte("\n")) {
		raw = append(slices.Clone(raw), newline...)
		if layout, err = parseLayout(raw); err != nil {
			return nil, journal{}, err
		}
	}
	j := journal{Version: journalVersion, Path: path, Phase: "active", OwnedLine: providerLine + newline,
		OriginalLine: "", OwnedBlock: generatedBlock(port, newline), InstalledPort: port, CreatedConfig: !exists}
	out := append([]byte(nil), raw...)
	if layout.selection.valid() {
		j.OriginalLine = string(raw[layout.selection.start:layout.selection.end])
		out = replaceSpan(out, layout.selection, j.OwnedLine)
	} else {
		j.InsertedPrefix = j.OwnedLine + newline
		out = append([]byte(j.InsertedPrefix), out...)
	}
	if len(out) > 0 && !bytes.HasSuffix(out, []byte(newline+newline)) {
		j.BlockSeparator = newline
	}
	out = append(out, j.BlockSeparator...)
	out = append(out, j.OwnedBlock...)
	if err := validateTOML(out); err != nil {
		return nil, journal{}, fmt.Errorf("%w: generated Codex config: %v", ErrConfigConflict, err)
	}
	return out, j, nil
}

// onlyComments reports whether raw, the rest of a table below Switcher's
// lines, adds no setting to it. Comments there are the user's.
func onlyComments(raw []byte) bool {
	for line := range bytes.Lines(raw) {
		if line = bytes.TrimSpace(line); len(line) > 0 && line[0] != '#' {
			return false
		}
	}
	return true
}

func ownedBlockSpan(raw []byte, layout tomlLayout, owned string) (textSpan, error) {
	if !layout.block.valid() || !bytes.HasPrefix(raw[layout.block.start:layout.block.end], []byte(owned)) ||
		!onlyComments(raw[layout.block.start+len(owned):layout.block.end]) {
		return textSpan{}, fmt.Errorf("%w: Switcher provider block changed", ErrConfigConflict)
	}
	return textSpan{layout.block.start, layout.block.start + len(owned)}, nil
}

func updateInstall(raw []byte, j journal, port int, reselect bool) ([]byte, journal, error) {
	layout, err := parseLayout(raw)
	if err != nil {
		return nil, j, err
	}
	blockSpan, err := ownedBlockSpan(raw, layout, j.OwnedBlock)
	if err != nil {
		return nil, j, err
	}
	if layout.selected != "switcher" || !layout.selection.valid() || string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
		if !reselect {
			return nil, j, fmt.Errorf("%w: %w", ErrConfigConflict, ErrSelectionChanged)
		}
		if !layout.selection.valid() {
			return nil, j, fmt.Errorf("%w: cannot reselect without a top-level selection", ErrConfigConflict)
		}
		j.OriginalLine = string(raw[layout.selection.start:layout.selection.end])
		j.InsertedPrefix = ""
		raw = replaceSpan(raw, layout.selection, j.OwnedLine)
		layout, err = parseLayout(raw)
		if err != nil {
			return nil, j, err
		}
		blockSpan, err = ownedBlockSpan(raw, layout, j.OwnedBlock)
		if err != nil {
			return nil, j, err
		}
	}
	newBlock := generatedBlock(port, ownedNewline(j))
	out := replaceSpan(raw, blockSpan, newBlock)
	j.OwnedBlock, j.InstalledPort = newBlock, port
	if err := validateTOML(out); err != nil {
		return nil, j, err
	}
	return out, j, nil
}

func restoreInstall(raw []byte, j journal) ([]byte, error) {
	layout, err := parseLayout(raw)
	if err != nil {
		return nil, err
	}
	span, err := ownedBlockSpan(raw, layout, j.OwnedBlock)
	if err != nil {
		return nil, err
	}
	start := span.start
	if j.BlockSeparator != "" {
		// Only the blank line goes. An older record's separator also holds
		// the ending of the user's last line, which stays.
		above, blank := bytes.CutSuffix(raw[:start], []byte(ownedNewline(j)))
		if blank && bytes.HasSuffix(above, []byte("\n")) {
			start = len(above)
		}
	}
	out := replaceSpan(raw, textSpan{start, span.end}, "")
	layout, err = parseLayout(out)
	if err != nil {
		return nil, err
	}
	if layout.selected == "switcher" {
		if !layout.selection.valid() || string(out[layout.selection.start:layout.selection.end]) != j.OwnedLine {
			return nil, fmt.Errorf("%w: Switcher selection line changed", ErrConfigConflict)
		}
		if j.InsertedPrefix != "" {
			span := layout.selection
			blank := strings.TrimPrefix(j.InsertedPrefix, j.OwnedLine)
			if bytes.HasPrefix(out[span.end:], []byte(blank)) {
				span.end += len(blank)
			}
			out = replaceSpan(out, span, "")
		} else {
			original := j.OriginalLine
			if original != "" && !strings.HasSuffix(original, "\n") {
				original += ownedNewline(j)
			}
			out = replaceSpan(out, layout.selection, original)
		}
	}
	if err := validateTOML(out); err != nil {
		return nil, err
	}
	return out, nil
}

func knownLegacy(raw []byte, layout tomlLayout) (journal, bool) {
	if !layout.block.valid() || layout.blockPort <= 0 {
		return journal{}, false
	}
	for _, owned := range append(knownBlocks(layout.blockPort, "\n"), knownBlocks(layout.blockPort, "\r\n")...) {
		newline := "\n"
		if strings.HasSuffix(owned, "\r\n") {
			newline = "\r\n"
		}
		if !bytes.HasPrefix(raw[layout.block.start:layout.block.end], []byte(owned)) ||
			!onlyComments(raw[layout.block.start+len(owned):layout.block.end]) {
			continue
		}
		ownedLine := providerLine + newline
		if layout.selected == "switcher" && layout.selection.valid() {
			line := string(raw[layout.selection.start:layout.selection.end])
			if line == providerLine+"\n" || line == providerLine+"\r\n" {
				ownedLine = line
			}
		}
		return journal{Version: journalVersion, OwnedLine: ownedLine, OwnedBlock: owned,
			InstalledPort: layout.blockPort}, true
	}
	return journal{}, false
}

func readJournal(f *configFiles) (journal, bool, error) {
	raw, present, err := f.read(journalName, true)
	if err != nil || !present {
		return journal{}, present, err
	}
	var j journal
	if json.Unmarshal(raw, &j) != nil || j.Version != journalVersion || j.Path != f.path ||
		(j.Phase != "active" && j.Phase != "prepared") || j.OwnedLine == "" || j.OwnedBlock == "" ||
		j.InstalledPort < 1 || j.InstalledPort > 65535 {
		return journal{}, true, fmt.Errorf("%w: untrusted Codex ownership record", ErrConfigConflict)
	}
	// A record an older Switcher kept names the entry it wrote then.
	newline := ownedNewline(j)
	if (newline != "\n" && newline != "\r\n") || !slices.Contains(knownBlocks(j.InstalledPort, newline), j.OwnedBlock) ||
		(j.Phase == "active" && (j.Operation != "" || j.TargetPort != 0 || j.SourceDigest != "" || j.TargetDigest != "" || j.SourceExists || j.TargetExists || j.TargetBlock != "")) {
		return journal{}, true, fmt.Errorf("%w: malformed Codex ownership record", ErrConfigConflict)
	}
	if j.Phase == "prepared" && (j.SourceDigest == "" || j.TargetDigest == "" ||
		j.TargetPort < 1 || j.TargetPort > 65535 ||
		(j.Operation != "install" && j.Operation != "update" && j.Operation != "restore" && j.Operation != "reselect")) {
		return journal{}, true, fmt.Errorf("%w: incomplete Codex transaction", ErrConfigConflict)
	}
	if j.TargetBlock != "" && !slices.Contains(knownBlocks(j.TargetPort, newline), j.TargetBlock) {
		return journal{}, true, fmt.Errorf("%w: malformed Codex transaction", ErrConfigConflict)
	}
	return j, true, nil
}

func writeJournal(f *configFiles, j journal) error {
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return f.replace(journalName, raw)
}

// settledAs is the record once the operation is over and left entry.
func settledAs(j journal, entry ownedEntry) journal {
	j.Phase, j.Operation, j.SourceDigest, j.TargetDigest = "active", "", "", ""
	j.SourceExists, j.TargetExists = false, false
	j.OwnedBlock, j.InstalledPort = entry.block, entry.port
	j.TargetBlock, j.TargetPort = "", 0
	return j
}

type ownedEntry struct {
	block string
	port  int
}

// writtenEntries are the entries an interrupted operation can have left
// beside the file's selection: the one it recorded, and for a change also the
// one it was writing. A reselect writes the entry and the selection at once,
// so beside Switcher's selection only its new entry is Switcher's work.
func writtenEntries(raw []byte, layout tomlLayout, j journal) []ownedEntry {
	recorded := []ownedEntry{{j.OwnedBlock, j.InstalledPort}}
	switch {
	case j.Operation != "update" && j.Operation != "reselect":
		return recorded
	case j.Operation == "reselect" && layout.selected == providerID:
		return targetEntries(raw, layout, j)
	}
	return append(recorded, targetEntries(raw, layout, j)...)
}

// targetEntries is the entry an update or reselect was writing. An older
// release did not record it: it wrote the current entry, or changed an older
// one to an older one. Which of them shows while the rest of the file is as
// it was, since Switcher's two settings then complete the file it recorded.
func targetEntries(raw []byte, layout tomlLayout, j journal) []ownedEntry {
	if j.TargetBlock != "" {
		return []ownedEntry{{j.TargetBlock, j.TargetPort}}
	}
	newline := ownedNewline(j)
	targets := []ownedEntry{{generatedBlock(j.TargetPort, newline), j.TargetPort}}
	if j.OwnedBlock == blockFrom(olderBlock, j.InstalledPort, newline) {
		targets = append(targets, ownedEntry{blockFrom(olderBlock, j.TargetPort, newline), j.TargetPort})
	}
	if !layout.selection.valid() {
		return targets
	}
	for _, present := range append(targets, ownedEntry{j.OwnedBlock, j.InstalledPort}) {
		span, err := ownedBlockSpan(raw, layout, present.block)
		if err != nil {
			continue
		}
		for _, target := range targets {
			if digest(replaceSpan(replaceSpan(raw, span, target.block), layout.selection, j.OwnedLine)) == j.TargetDigest {
				return []ownedEntry{target}
			}
		}
	}
	return targets
}

// recordState is what the ownership record says once it has been compared
// with the file.
type recordState int

const (
	unrecorded recordState = iota // there is no record
	owned                         // Switcher's entry is in the file
	released                      // the entry is not in the file, so the record is over
)

type settlement struct {
	journal             // without the interrupted operation
	state   recordState // of the entry in the file
	pending bool        // the record still names an interrupted operation
	moved   bool        // the user has chosen something else since it stopped
}

// settle compares the ownership record with the file as it is now. It writes
// nothing: the operation asked for next starts from there, like any other,
// and only its success or a deliberate stop changes the record, so one that
// fails forgets nothing.
//
// An interrupted operation can be resumed only from a state it went through.
// Otherwise the file decides. While Codex selects Switcher, the selection
// line and the entry must be a pair Switcher wrote, or it is a conflict. Once
// Codex selects something else, that is the user's choice: the operation is
// over, and the entry left behind only has to be one Switcher wrote.
func settle(j journal, raw []byte, exists bool) (settlement, error) {
	s := settlement{journal: j, state: owned, pending: j.Phase == "prepared"}
	now := expectedFile{digest(raw), exists}
	untouched := s.pending && now == expectedFile{j.SourceDigest, j.SourceExists}
	written := s.pending && now == expectedFile{j.TargetDigest, j.TargetExists}
	if untouched && j.Operation == "install" || written && j.Operation == "restore" {
		return settlement{state: released}, nil
	}
	layout, err := parseLayout(raw)
	if err != nil {
		return settlement{}, err
	}
	if entryGone(layout, j) {
		return settlement{state: released, moved: s.pending && leftBehind(j, exists, layout)}, nil
	}
	if layout.selected == providerID && string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
		return settlement{}, fmt.Errorf("%w: owned provider selection line was edited", ErrConfigConflict)
	}
	if !s.pending {
		return s, nil
	}
	for _, entry := range writtenEntries(raw, layout, j) {
		if _, err := ownedBlockSpan(raw, layout, entry.block); err != nil {
			continue
		}
		s.journal = settledAs(j, entry)
		resumable := layout.selected == providerID ||
			j.Operation == "reselect" && entry.block == j.OwnedBlock && keptLine(layout, j)
		s.moved = !resumable
		if !untouched && !written {
			// The file is not one Switcher wrote, so it is not its to delete.
			s.CreatedConfig = false
		}
		return s, nil
	}
	return settlement{}, fmt.Errorf("%w: Switcher's entry changed after an interrupted change", ErrConfigConflict)
}

// leftBehind reports that a file without Switcher's entry is not one the
// interrupted operation started from or was writing: the user deleted it,
// took out an entry that was there, or chose another provider.
func leftBehind(j journal, exists bool, layout tomlLayout) bool {
	return j.SourceExists && !exists ||
		j.Operation == "update" || j.Operation == "reselect" ||
		!keptLine(layout, j)
}

// keptLine reports that the file's provider selection is still the line the
// record holds from before Switcher's, apart from the ending of the line. A
// line the user wrote since, even one naming the same provider in other
// words or with a comment, is their choice.
func keptLine(layout tomlLayout, j journal) bool {
	return withoutEnding(layout.line) == withoutEnding(j.OriginalLine)
}

func withoutEnding(line string) string {
	if trimmed, ok := strings.CutSuffix(line, "\n"); ok {
		return strings.TrimSuffix(trimmed, "\r")
	}
	return line
}

// settleRecord settles the record against the file, for a caller that holds the
// lock, and drops a record that is over.
func settleRecord(f *configFiles) (settlement, error) {
	j, present, err := readJournal(f)
	if err != nil || !present {
		return settlement{}, err
	}
	raw, exists, err := f.read(f.base, false)
	if err != nil {
		return settlement{}, err
	}
	s, err := settle(j, raw, exists)
	if err == nil && s.state == released {
		err = f.remove(journalName)
	}
	return s, err
}

// entryGone reports that neither Switcher's entry nor its selection is in the
// file. A user may have had that selection before setup, without an entry.
func entryGone(layout tomlLayout, j journal) bool {
	return !layout.block.valid() && (layout.selected != providerID || recordedProvider(j) == providerID)
}

// recordedProvider is the provider the user had before Switcher's.
func recordedProvider(j journal) string {
	name, _ := providerIn(j.OriginalLine).(string)
	return name
}

func providerIn(line string) any {
	var parsed map[string]any
	if toml.Unmarshal([]byte(line), &parsed) != nil {
		return nil
	}
	return parsed["model_provider"]
}

// readSelection sets what the file selects, read from a whole file that
// parsed. A file that does not parse leaves it unknown: partial data is no
// selection.
func readSelection(status *Status, raw []byte) {
	var parsed map[string]any
	if toml.Unmarshal(raw, &parsed) != nil {
		return
	}
	provider, isString := parsed["model_provider"].(string)
	if _, present := parsed["model_provider"]; present && !isString {
		return
	}
	status.Provider, status.ProviderKnown = provider, true
	providers, _ := parsed["model_providers"].(map[string]any)
	entry, _ := providers[providerID].(map[string]any)
	status.BaseURL, _ = entry["base_url"].(string)
}

func applyTransaction(f *configFiles, source []byte, sourceExists bool, target []byte, j journal, operation string) error {
	port := j.TargetPort
	if operation == "restore" {
		port = 0
	}
	if err := verifyEdit(source, target, j.OriginalLine, port); err != nil {
		return err
	}
	j.Phase, j.Operation = "prepared", operation
	j.SourceDigest, j.TargetDigest = digest(source), digest(target)
	j.SourceExists = sourceExists
	j.TargetExists = !(operation == "restore" && j.CreatedConfig && len(target) == 0)
	if err := writeJournal(f, j); err != nil {
		return err
	}
	if err := codexFault("journal_prepared"); err != nil {
		return err
	}
	current, present, err := f.read(f.base, false)
	if err != nil || present != j.SourceExists || digest(current) != j.SourceDigest {
		return fmt.Errorf("%w: config changed before write", ErrConfigConflict)
	}
	if err := codexFault("before_config_replace"); err != nil {
		return err
	}
	current, present, err = f.read(f.base, false)
	if err != nil || present != j.SourceExists || digest(current) != j.SourceDigest {
		return fmt.Errorf("%w: config changed before rename", ErrConfigConflict)
	}
	if operation == "restore" && j.CreatedConfig && len(target) == 0 {
		if err = f.remove(f.base, expectedFile{j.SourceDigest, j.SourceExists}); err != nil {
			return err
		}
	} else if err = f.replace(f.base, target, expectedFile{j.SourceDigest, j.SourceExists}); err != nil {
		return err
	}
	if err := codexFault("config_replaced"); err != nil {
		return err
	}
	if saved, present, err := f.read(f.base, false); err != nil || present != j.TargetExists || digest(saved) != j.TargetDigest {
		return fmt.Errorf("%w: config changed after write", ErrConfigConflict)
	}
	if operation == "restore" {
		return f.remove(journalName)
	}
	entry := ownedEntry{j.OwnedBlock, j.InstalledPort}
	if j.TargetBlock != "" {
		entry = ownedEntry{j.TargetBlock, j.TargetPort}
	}
	return writeJournal(f, settledAs(j, entry))
}

// codexFault is replaced by transaction tests to simulate an interrupted
// process between durable writes. Production always uses the no-op.
var codexFault = func(string) error { return nil }

func installAt(path string, port int, reselect bool) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid listener port")
	}
	f, err := openConfigFiles(path, true, true)
	if err != nil {
		return err
	}
	defer f.close()
	s, err := settleRecord(f)
	if err != nil {
		return err
	}
	if s.moved {
		// This stops once: asked again, it is a new setup.
		stop := ErrEntryRemoved
		if s.state == owned {
			stop = ErrSelectionChanged
			if err := writeJournal(f, s.journal); err != nil {
				return err
			}
		}
		return fmt.Errorf("%w: %w", ErrConfigConflict, stop)
	}
	raw, exists, err := f.read(f.base, false)
	if err != nil {
		return err
	}
	if s.state != owned {
		layout, err := parseLayout(raw)
		if err != nil {
			return err
		}
		if layout.block.valid() {
			legacy, known := knownLegacy(raw, layout)
			if known && layout.selected == "switcher" && !outdated(legacy) &&
				layout.selection.valid() && string(raw[layout.selection.start:layout.selection.end]) == legacy.OwnedLine && legacy.InstalledPort == port {
				return nil // a matching untracked legacy install is left as-is
			}
			if known {
				return ErrLegacyOwnershipUnknown
			}
			return fmt.Errorf("%w: Switcher provider ID is already in use", ErrConfigConflict)
		}
		out, pending, err := createInstall(raw, exists, port, f.path)
		if err != nil {
			return err
		}
		pending.TargetPort = port
		if exists {
			if err := f.backupOnce(raw); err != nil {
				return err
			}
		}
		return applyTransaction(f, raw, exists, out, pending, "install")
	}
	j := s.journal
	layout, err := parseLayout(raw)
	if err != nil {
		return err
	}
	if _, err := ownedBlockSpan(raw, layout, j.OwnedBlock); err != nil {
		return err
	}
	selectionChanged := layout.selected != "switcher" || !layout.selection.valid() ||
		string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine
	if selectionChanged && !reselect {
		return fmt.Errorf("%w: %w", ErrConfigConflict, ErrSelectionChanged)
	}
	// An older Switcher's entry is replaced here too, at the same port.
	out, next, err := updateInstall(raw, j, port, reselect)
	if err != nil {
		return err
	}
	if bytes.Equal(out, raw) {
		if s.pending {
			return writeJournal(f, j)
		}
		return nil
	}
	j.TargetPort, j.TargetBlock = port, next.OwnedBlock
	if selectionChanged {
		j.OriginalLine, j.InsertedPrefix = next.OriginalLine, next.InsertedPrefix
	}
	operation := "update"
	if selectionChanged {
		operation = "reselect"
	}
	return applyTransaction(f, raw, true, out, j, operation)
}

func recoverAt(path string, port int) (Status, error) {
	status := Check(path, port)
	// Without a record there is nothing to do, so not even a lock is left.
	if _, err := os.Lstat(filepath.Join(filepath.Dir(path), journalName)); errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	f, err := openConfigFiles(path, false, true)
	if err != nil {
		return status, err
	}
	defer f.close()
	s, err := settleRecord(f)
	if err != nil {
		return status, err
	}
	raw, exists, err := f.read(f.base, false)
	if err != nil {
		return status, err
	}
	return statusOf(raw, exists, s.journal, s.state == owned, port), nil
}

func uninstallAt(path string, allowLegacy bool) error {
	f, err := openConfigFiles(path, false, true)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.close()
	s, err := settleRecord(f)
	if err != nil || s.state == released {
		return err
	}
	raw, _, err := f.read(f.base, false)
	if err != nil {
		return err
	}
	if s.state == owned {
		j := s.journal
		out, err := restoreInstall(raw, j)
		if err != nil {
			return err
		}
		j.TargetPort = j.InstalledPort
		return applyTransaction(f, raw, true, out, j, "restore")
	}
	layout, err := parseLayout(raw)
	if err != nil {
		return err
	}
	if !layout.block.valid() {
		if layout.selected == "switcher" {
			return ErrLegacyOwnershipUnknown
		}
		return nil
	}
	legacy, known := knownLegacy(raw, layout)
	if !known {
		return fmt.Errorf("%w: untracked Switcher table changed", ErrConfigConflict)
	}
	if !allowLegacy {
		return ErrLegacyOwnershipUnknown
	}
	out, err := restoreInstall(raw, legacy)
	if err != nil {
		return err
	}
	if err := verifyEdit(raw, out, legacy.OriginalLine, 0); err != nil {
		return err
	}
	if err := f.backupOnce(raw); err != nil {
		return err
	}
	return f.replace(f.base, out, expectedFile{digest(raw), true})
}

func newStatus(port int) Status {
	return Status{Condition: "missing", ExpectedURL: fmt.Sprintf("http://127.0.0.1:%d/codex/v1", port), Ownership: "none", InstallAction: "configure"}
}

func checkAt(path string, port int) Status {
	status := newStatus(port)
	f, err := openConfigFiles(path, false, false)
	if errors.Is(err, os.ErrNotExist) {
		status.ProviderKnown = true
		return status
	}
	if err != nil {
		status.Condition, status.Ownership, status.InstallAction = "conflict", "conflict", ""
		return status
	}
	defer f.close()
	j, tracked, err := readJournal(f)
	if err != nil {
		status.Condition, status.Ownership, status.InstallAction = "conflict", "conflict", ""
		return status
	}
	raw, exists, err := f.read(f.base, false)
	if err != nil {
		status.Condition, status.Ownership, status.InstallAction = "conflict", "conflict", ""
		return status
	}
	if tracked && j.Phase == "prepared" {
		// The status is what the next command finds once it has settled the
		// record, which writes nothing: an interrupted change whose two
		// settings are gone is nothing to resume.
		s, err := settle(j, raw, exists)
		if err != nil {
			status = statusOf(raw, exists, journal{}, false, port)
			if status.Condition != "invalid" && status.Condition != "triple_quotes" {
				status.Condition, status.Ownership, status.InstallAction, status.RestoreAction = "conflict", "conflict", "", ""
			}
			status.PendingOperation = j.Operation
			return status
		}
		if s.state == released {
			return statusOf(raw, exists, journal{}, false, port)
		}
		status.Condition, status.Ownership, status.InstallAction = "pending", "pending", ""
		status.PendingOperation = j.Operation
		readSelection(&status, raw)
		return status
	}
	return statusOf(raw, exists, j, tracked, port)
}

// statusOf describes a file whose record names no interrupted operation.
func statusOf(raw []byte, exists bool, j journal, tracked bool, port int) Status {
	status := newStatus(port)
	if !exists {
		status.ProviderKnown = true
		return status
	}
	readSelection(&status, raw)
	layout, err := parseLayout(raw)
	if err != nil {
		status.Condition, status.InstallAction = "invalid", ""
		var quotes *TripleQuotesError
		switch {
		case errors.As(err, &quotes):
			status.Condition, status.Ownership, status.Line = "triple_quotes", "conflict", quotes.Line
		case errors.Is(err, ErrConfigConflict):
			status.Condition, status.Ownership = "conflict", "conflict"
		}
		return status
	}
	if tracked && !entryGone(layout, j) {
		if _, err := ownedBlockSpan(raw, layout, j.OwnedBlock); err != nil {
			status.Condition, status.Ownership, status.InstallAction = "conflict", "conflict", ""
			return status
		}
		status.Ownership, status.RestoreAction, status.Outdated = "tracked", "restore", outdated(j)
		if layout.selected == "switcher" && layout.selection.valid() && string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
			status.Condition, status.Ownership, status.InstallAction, status.RestoreAction = "conflict", "conflict", "", ""
			return status
		}
		if layout.selected != "switcher" || !layout.selection.valid() || string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
			status.Condition, status.InstallAction = "not_selected", ""
			if layout.selection.valid() {
				status.InstallAction = "reselect"
			}
			return status
		}
		if j.InstalledPort == port && !status.Outdated {
			status.Condition, status.InstallAction = "ready", ""
		} else {
			status.Condition, status.InstallAction = "misconfigured", "update"
		}
		return status
	}
	if layout.block.valid() {
		legacy, known := knownLegacy(raw, layout)
		if !known {
			status.Condition, status.Ownership, status.InstallAction = "conflict", "conflict", ""
			return status
		}
		status.Ownership, status.RestoreAction, status.InstallAction = "legacy_candidate", "remove_legacy", ""
		status.Outdated = outdated(legacy)
		if layout.selected == "switcher" && (!layout.selection.valid() || string(raw[layout.selection.start:layout.selection.end]) != legacy.OwnedLine) {
			status.Condition, status.Ownership, status.RestoreAction = "conflict", "conflict", ""
			return status
		}
		if layout.selected == "switcher" && legacy.InstalledPort == port {
			status.Condition = "ready"
		} else {
			status.Condition = "not_selected"
		}
		if layout.selected == "switcher" && (legacy.InstalledPort != port || status.Outdated) {
			status.Condition = "misconfigured"
		}
		return status
	}
	if layout.selected != "" && layout.selected != "switcher" {
		status.Condition = "other_provider"
	}
	if layout.selected == "switcher" {
		status.Condition = "misconfigured"
	}
	return status
}
