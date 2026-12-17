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

type snapshot struct {
	raw    []byte
	exists bool
	j      journal // Path is set even without a record (empty Phase).
}

// A stop is a deliberate record-only change followed by an error. A
// refusal, in contrast, returns no plan and commits nothing.
type editPlan struct {
	target         snapshot
	prepared       journal
	backup, legacy bool
	stop           error
}

func (src snapshot) settle() (settlement, error) {
	if src.j.Phase == "" {
		return settlement{}, nil
	}
	return settle(src.j, src.raw, src.exists)
}

// plan is pure. Both Check and the locked command use it, including the
// verification of generated TOML and the size of the durable record.
func plan(src snapshot, op operation, port int) (editPlan, error) {
	s, err := src.settle()
	if err != nil {
		return editPlan{}, err
	}
	target := src
	if s.state == released {
		target.j = journal{Path: src.j.Path}
	}
	if op.connects() {
		if port < 1 || port > 65535 {
			return editPlan{}, fmt.Errorf("invalid listener port")
		}
		if s.moved {
			stop := ErrEntryRemoved
			if s.state == owned {
				target.j, stop = s.journal, ErrSelectionChanged
			}
			return editPlan{target: target, stop: fmt.Errorf("%w: %w", ErrConfigConflict, stop)}, nil
		}
		if s.state == owned {
			out, next, err := updateInstall(src.raw, s.journal, port, op == reselect)
			if err != nil {
				return editPlan{}, err
			}
			if bytes.Equal(out, src.raw) {
				target.j = s.journal
				if s.pending {
					if _, err := encodeJournal(target.j); err != nil {
						return editPlan{}, err
					}
				}
				return editPlan{target: target}, nil
			}
			return src.transaction(out, next, next.Operation)
		}
	} else {
		switch s.state {
		case released:
			return editPlan{target: target}, nil
		case owned:
			j := s.journal
			out, err := restoreInstall(src.raw, j)
			if err != nil {
				return editPlan{}, err
			}
			j.TargetPort = j.InstalledPort
			return src.transaction(out, j, "restore")
		}
	}

	layout, err := parseLayout(src.raw)
	if err != nil {
		return editPlan{}, err
	}
	if !layout.block.valid() {
		if op.connects() {
			out, j, err := createInstall(src.raw, src.exists, port, src.j.Path)
			if err != nil {
				return editPlan{}, err
			}
			j.TargetPort = port
			return src.transaction(out, j, "install")
		}
		if layout.selected == providerID {
			return editPlan{}, ErrLegacyOwnershipUnknown
		}
		return editPlan{target: target}, nil
	}
	legacy, known := knownLegacy(src.raw, layout)
	if !known {
		if op.connects() {
			return editPlan{}, fmt.Errorf("%w: Switcher provider ID is already in use", ErrConfigConflict)
		}
		return editPlan{}, fmt.Errorf("%w: untracked Switcher table changed", ErrConfigConflict)
	}
	if op.connects() && layout.selected == providerID && !outdated(legacy) && layout.line == legacy.OwnedLine && legacy.InstalledPort == port {
		return editPlan{target: target}, nil
	}
	if op != removeLegacy {
		return editPlan{}, ErrLegacyOwnershipUnknown
	}
	out, err := restoreInstall(src.raw, legacy)
	if err != nil {
		return editPlan{}, err
	}
	if err := verifyEdit(src.raw, out, legacy.OriginalLine, 0); err != nil {
		return editPlan{}, err
	}
	target.raw = out
	return editPlan{target: target, backup: true, legacy: true}, nil
}

func (src snapshot) transaction(out []byte, j journal, operation string) (editPlan, error) {
	port := j.TargetPort
	if operation == "restore" {
		port = 0
	}
	if err := verifyEdit(src.raw, out, j.OriginalLine, port); err != nil {
		return editPlan{}, err
	}
	j.Phase, j.Operation = "prepared", operation
	j.SourceDigest, j.TargetDigest = digest(src.raw), digest(out)
	j.SourceExists = src.exists
	j.TargetExists = !(operation == "restore" && j.CreatedConfig && len(out) == 0)
	// The prepared record includes all the final record's fields and
	// the source/target metadata. It is the larger of the two writes.
	if _, err := encodeJournal(j); err != nil {
		return editPlan{}, err
	}
	target := snapshot{out, j.TargetExists, journal{Path: j.Path}}
	if operation != "restore" {
		entry := ownedEntry{j.OwnedBlock, j.InstalledPort}
		if j.TargetBlock != "" {
			entry = ownedEntry{j.TargetBlock, j.TargetPort}
		}
		target.j = settledAs(j, entry)
	}
	return editPlan{target: target, prepared: j, backup: operation == "install" && src.exists}, nil
}
