package codexcfg

import (
	"bytes"
	"fmt"
)

type operation string

const (
	install      operation = "install"
	reselect     operation = "reselect"
	restore      operation = "restore"
	removeLegacy operation = "remove-legacy"
)

func (op operation) connects() bool { return op == install || op == reselect }

// checkPort refuses a port Switcher cannot listen on; undoing needs none.
func (op operation) checkPort(port int) error {
	if op.connects() && (port < 1 || port > 65535) {
		return fmt.Errorf("invalid listener port")
	}
	return nil
}

type snapshot struct {
	raw    []byte
	exists bool
	j      journal // Path is set even without a record (empty Phase).
}

// A stop is a deliberate record-only change followed by an error. A
// refusal, in contrast, returns no plan and commits nothing.
type editPlan struct {
	target   snapshot
	prepared journal // of an edit the record tracks, until it is finished
	backup   bool
	stop     error
}

// plan is pure. Both Check and the locked command use it, including the
// verification of generated TOML and the size of the durable record.
func plan(src snapshot, op operation, port int) (editPlan, error) {
	if err := op.checkPort(port); err != nil {
		return editPlan{}, err
	}
	s, err := src.settle()
	if err != nil {
		return editPlan{}, err
	}
	// Nothing to edit: at most the record is settled.
	settled := editPlan{target: snapshot{src.raw, src.exists, s.journal}}
	switch {
	case op.connects() && s.moved:
		stop := ErrEntryRemoved
		if s.state == owned {
			stop = ErrSelectionChanged
		}
		settled.stop = fmt.Errorf("%w: %w", ErrConfigConflict, stop)
		return settled, nil
	case op.connects() && s.state == owned:
		out, j, err := updateInstall(src.raw, s.journal, port, op == reselect)
		if err != nil {
			return editPlan{}, err
		}
		if bytes.Equal(out, src.raw) {
			return settled, nil
		}
		return src.transaction(out, j)
	case s.state == owned:
		out, err := restoreInstall(src.raw, s.journal)
		if err != nil {
			return editPlan{}, err
		}
		j := s.journal
		j.Operation, j.TargetPort = "restore", j.InstalledPort
		return src.transaction(out, j)
	case !op.connects() && s.state == released:
		return settled, nil
	}

	// No record names an entry, so one in the file is an older Switcher's
	// or not Switcher's at all.
	layout, err := parseLayout(src.raw)
	if err != nil {
		return editPlan{}, err
	}
	legacy, known := knownLegacy(src.raw, layout)
	switch {
	case !layout.block.valid() && op.connects():
		out, j, err := createInstall(src.raw, src.exists, port, src.j.Path)
		if err != nil {
			return editPlan{}, err
		}
		return src.transaction(out, j)
	case !layout.block.valid() && layout.selected != providerID:
		return settled, nil
	case !layout.block.valid():
		return editPlan{}, ErrLegacyOwnershipUnknown
	case !known && op.connects():
		return editPlan{}, fmt.Errorf("%w: Switcher provider ID is already in use", ErrConfigConflict)
	case !known:
		return editPlan{}, fmt.Errorf("%w: untracked Switcher table changed", ErrConfigConflict)
	case op.connects() && layout.line == legacy.OwnedLine && legacy.InstalledPort == port && !outdated(legacy):
		return settled, nil
	case op != removeLegacy:
		return editPlan{}, ErrLegacyOwnershipUnknown
	}
	out, err := restoreInstall(src.raw, legacy)
	if err != nil {
		return editPlan{}, err
	}
	if err := verifyEdit(src.raw, out, legacy.OriginalLine, 0); err != nil {
		return editPlan{}, err
	}
	settled.target.raw, settled.backup = out, true
	return settled, nil
}

func (src snapshot) transaction(out []byte, j journal) (editPlan, error) {
	restoring := j.Operation == "restore"
	port := j.TargetPort
	if restoring {
		port = 0
	}
	if err := verifyEdit(src.raw, out, j.OriginalLine, port); err != nil {
		return editPlan{}, err
	}
	j.Phase = "prepared"
	j.SourceDigest, j.TargetDigest = digest(src.raw), digest(out)
	j.SourceExists = src.exists
	j.TargetExists = !(restoring && j.CreatedConfig && len(out) == 0)
	// The prepared record includes all the final record's fields and
	// the source/target metadata. It is the larger of the two writes.
	if _, err := encodeJournal(j); err != nil {
		return editPlan{}, err
	}
	target := snapshot{out, j.TargetExists, journal{Path: j.Path}}
	if !restoring {
		entry := ownedEntry{j.OwnedBlock, j.InstalledPort}
		if j.TargetBlock != "" {
			entry = ownedEntry{j.TargetBlock, j.TargetPort}
		}
		target.j = settledAs(j, entry)
	}
	return editPlan{target: target, prepared: j, backup: j.Operation == "install" && src.exists}, nil
}
