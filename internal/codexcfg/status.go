package codexcfg

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func newStatus(port int) Status {
	return Status{
		Outcome: Outcome{Condition: "missing", Ownership: "none", ExpectedURL: fmt.Sprintf("http://127.0.0.1:%d/codex/v1", port)},
		Offers:  []Offer{},
	}
}

func checkAt(path string, port int) (Status, error) {
	f, err := openConfigFiles(path, false, false)
	var src snapshot
	if errors.Is(err, os.ErrNotExist) {
		src.j.Path = canonicalSystemAlias(filepath.Clean(path))
	} else {
		if err == nil {
			defer f.close()
			src, err = snapshotOf(f)
		}
		if err != nil {
			status := newStatus(port)
			status.Condition, status.Ownership, status.Refusal = "conflict", "conflict", Describe(err)
			if src.exists {
				readSelection(&status, src.raw)
			}
			return status, err
		}
	}
	return src.status(port), nil
}

func (src snapshot) status(port int) Status {
	st := statusOf(src.raw, src.exists, src.j, src.j.Phase == "active", port)
	if src.j.Phase == "prepared" {
		s, err := src.settle()
		switch {
		case err != nil:
			if st.Condition != "invalid" && st.Condition != "triple_quotes" {
				st.Condition, st.Ownership = "conflict", "conflict"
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
	offer := func(op operation, action, label, flag string) {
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
		outcome := statusOf(target.raw, target.exists, target.j, target.j.Phase == "active", port).Outcome
		changed := src.exists != target.exists || !bytes.Equal(src.raw, target.raw)
		if op == restore && !changed {
			label = "Clear interrupted change"
		}
		st.Offers = append(st.Offers, Offer{
			Action: action, Label: label, Route: string(op), Command: "switcher setup codex" + flag,
			FileChanged: changed, Outcome: outcome,
		})
	}
	undo := func() { offer(restore, "restore", "Undo", " --undo") }
	switch {
	case st.Condition == "invalid" || st.Ownership == "conflict":
	case st.Condition == "stop_once":
		undo()
	case st.Condition == "pending":
		switch st.PendingOperation {
		case "restore":
			undo()
		case "reselect":
			offer(reselect, "reselect", "Resume Codex change", " --reselect")
		default:
			offer(install, "resume", "Resume Codex change", "")
		}
	case st.Ownership == "legacy_candidate":
		offer(removeLegacy, "remove_legacy", "Remove legacy entry", " --remove-legacy")
	case st.Ownership == "tracked":
		switch st.Condition {
		case "misconfigured":
			offer(install, "update", "Update Codex config", "")
		case "not_selected":
			offer(reselect, "reselect", "Select Switcher again", " --reselect")
		}
		undo()
	default:
		offer(install, "configure", "Configure Codex", "")
	}
	return st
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
		status.Condition = "invalid"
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
			status.Condition, status.Ownership = "conflict", "conflict"
			return status
		}
		status.Ownership, status.Outdated = "tracked", outdated(j)
		if layout.selected == "switcher" && layout.selection.valid() && string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
			status.Condition, status.Ownership = "conflict", "conflict"
			return status
		}
		if layout.selected != "switcher" || !layout.selection.valid() || string(raw[layout.selection.start:layout.selection.end]) != j.OwnedLine {
			status.Condition = "not_selected"
			return status
		}
		if j.InstalledPort == port && !status.Outdated {
			status.Condition = "ready"
		} else {
			status.Condition = "misconfigured"
		}
		return status
	}
	if layout.block.valid() {
		legacy, known := knownLegacy(raw, layout)
		if !known {
			status.Condition, status.Ownership = "conflict", "conflict"
			return status
		}
		status.Ownership = "legacy_candidate"
		status.Outdated = outdated(legacy)
		if layout.selected == "switcher" && (!layout.selection.valid() || string(raw[layout.selection.start:layout.selection.end]) != legacy.OwnedLine) {
			status.Condition, status.Ownership = "conflict", "conflict"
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
	if status.ProviderKnown && status.ProviderPresent && layout.selected != "switcher" {
		status.Condition = "other_provider"
	}
	if layout.selected == "switcher" {
		status.Condition = "misconfigured"
	}
	return status
}
