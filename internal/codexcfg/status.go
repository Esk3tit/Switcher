package codexcfg

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

// Check reports what the file holds and plans the available actions in
// memory, without changing the file or the record.
func Check(path string, port int) Status {
	st, _ := checkAt(path, port)
	return st
}

func checkAt(path string, port int) (Status, error) {
	f, err := openConfigFiles(path, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return snapshot{j: journal{Path: canonicalSystemAlias(filepath.Clean(path))}}.status(port), nil
	}
	var src snapshot
	if err == nil {
		defer f.close()
		src, err = snapshotOf(f)
	}
	if err != nil {
		file := newOutcome(port).conflict()
		if src.exists {
			file.readSelection(src.raw)
		}
		return Status{Outcome: file, Offers: []Offer{}, Refusal: Describe(err)}, err
	}
	return src.status(port), nil
}

// Recover looks past an interrupted change at what the file now holds, for
// a caller about to undo the setup. It drops a record whose entry is gone
// and otherwise writes nothing, so whatever fails next leaves the
// interrupted change on record.
func Recover(path string, port int) (Outcome, error) {
	status, err := checkAt(path, port)
	if path == "" {
		return status.Outcome, err
	}
	// Without a record there is nothing to do, so not even a lock is left.
	if _, missing := os.Lstat(filepath.Join(filepath.Dir(path), journalName)); errors.Is(missing, os.ErrNotExist) {
		return status.Outcome, err
	}
	f, err := openConfigFiles(path, false, true)
	if err != nil {
		return status.Outcome, err
	}
	defer f.close()
	var src snapshot
	var s settlement
	src.j, _, err = readJournal(f)
	if err == nil {
		src.raw, src.exists, err = f.read(f.base, false)
	}
	if err == nil {
		s, err = src.settle()
	}
	if err == nil && s.state == released {
		err = f.remove(journalName)
	}
	if err != nil {
		return status.Outcome, err
	}
	src.j = s.journal
	return src.outcome(port), nil
}

// commands are the command line's names for the operations.
var commands = map[operation]string{
	install:      "switcher setup codex",
	reselect:     "switcher setup codex --reselect",
	restore:      "switcher setup codex --undo",
	removeLegacy: "switcher setup codex --remove-legacy",
}

func (src snapshot) status(port int) Status {
	st := Status{Outcome: src.outcome(port), Offers: []Offer{}}
	if src.j.Phase == "prepared" {
		s, err := src.settle()
		switch {
		case err != nil:
			if st.Condition != "invalid" && st.Condition != "triple_quotes" {
				st.Outcome = st.conflict()
			}
			st.PendingOperation = src.j.Operation
			return st
		case s.moved:
			st.Condition, st.Ownership, st.PendingOperation = "stop_once", "pending", src.j.Operation
		case s.state == owned:
			st.Condition, st.Ownership, st.PendingOperation = "pending", "pending", src.j.Operation
		}
	}

	// Choose the relevant operations, then let the same planner as the
	// command decide which are possible. Pending is never itself an offer.
	offer := func(op operation, action, label string) {
		change, err := plan(src, op, port)
		if err != nil {
			st.Refusal = causeOf(err)
			if st.Refusal == "" {
				st.Refusal = Describe(err)
			}
			return
		}
		if change.stop != nil {
			return
		}
		target := change.target
		changed := src.exists != target.exists || !bytes.Equal(src.raw, target.raw)
		if op == restore && !changed {
			label = "Clear interrupted change"
		}
		st.Offers = append(st.Offers, Offer{
			Action: action, Label: label, Route: string(op), Command: commands[op],
			FileChanged: changed, Outcome: target.outcome(port),
		})
	}
	undo := func() { offer(restore, "restore", "Undo") }
	switch {
	case st.Condition == "invalid" || st.Ownership == "conflict":
	case st.Condition == "stop_once":
		undo()
	case st.Condition == "pending":
		switch st.PendingOperation {
		case "restore":
			undo()
		case "reselect":
			offer(reselect, "reselect", "Resume Codex change")
		default:
			offer(install, "resume", "Resume Codex change")
		}
	case st.Ownership == "legacy_candidate":
		offer(removeLegacy, "remove_legacy", "Remove legacy entry")
	case st.Ownership == "tracked":
		switch st.Condition {
		case "misconfigured":
			offer(install, "update", "Update Codex config")
		case "not_selected":
			offer(reselect, "reselect", "Select Switcher again")
		}
		undo()
	default:
		offer(install, "configure", "Configure Codex")
	}
	return st
}

func newOutcome(port int) Outcome {
	return Outcome{Condition: "missing", Ownership: "none", ExpectedURL: fmt.Sprintf("http://127.0.0.1:%d/codex/v1", port)}
}

func (o Outcome) conflict() Outcome {
	o.Condition, o.Ownership = "conflict", "conflict"
	return o
}

// outcome describes the file and a finished record; what an interrupted
// change means for them is status's to add.
func (src snapshot) outcome(port int) Outcome {
	o := newOutcome(port)
	if !src.exists {
		o.ProviderKnown = true
		return o
	}
	o.readSelection(src.raw)
	layout, err := parseLayout(src.raw)
	var quotes *TripleQuotesError
	switch {
	case errors.As(err, &quotes):
		o.Condition, o.Ownership, o.Line = "triple_quotes", "conflict", quotes.Line
		return o
	case errors.Is(err, ErrConfigConflict):
		return o.conflict()
	case err != nil:
		o.Condition = "invalid"
		return o
	}
	var entry journal
	var known bool
	switch {
	case src.j.Phase == "active" && !entryGone(layout, src.j):
		_, err := ownedBlockSpan(src.raw, layout, src.j.OwnedBlock)
		entry, known, o.Ownership = src.j, err == nil, "tracked"
	case layout.block.valid():
		entry, known = knownLegacy(src.raw, layout)
		o.Ownership = "legacy_candidate"
	case layout.selected == providerID:
		o.Condition = "misconfigured"
		return o
	default:
		if o.ProviderKnown && o.ProviderPresent {
			o.Condition = "other_provider"
		}
		return o
	}
	if !known {
		return o.conflict()
	}
	o.Outdated = outdated(entry)
	switch {
	case layout.selected != providerID:
		o.Condition = "not_selected"
	case layout.line != entry.OwnedLine:
		return o.conflict()
	case entry.InstalledPort != port || o.Outdated:
		o.Condition = "misconfigured"
	default:
		o.Condition = "ready"
	}
	return o
}

// readSelection sets what the file selects, read from a whole file that
// parsed. A file that does not parse leaves it unknown: partial data is no
// selection.
func (o *Outcome) readSelection(raw []byte) {
	var parsed map[string]any
	if toml.Unmarshal(raw, &parsed) != nil {
		return
	}
	_, o.ProviderPresent = parsed["model_provider"]
	provider, isString := parsed["model_provider"].(string)
	o.Provider, o.ProviderKnown = provider, !o.ProviderPresent || isString
	providers, _ := parsed["model_providers"].(map[string]any)
	entry, present := providers[providerID].(map[string]any)
	o.TablePresent = present
	o.BaseURL, _ = entry["base_url"].(string)
}
