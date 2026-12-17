package codexcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	newAuthLine = "requires_openai_auth = false"
	oldAuthLine = "requires_openai_auth = true"
)

// olderInstall leaves what an earlier Switcher's setup left: its entry, which
// had Codex ask for its own login, and the record that it owns that entry.
func olderInstall(t *testing.T, path string, port int) {
	t.Helper()
	if err := InstallAt(path, port); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, filepath.Join(filepath.Dir(path), journalName)} {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte(newAuthLine)) {
			t.Fatalf("%s has no %q:\n%s", name, newAuthLine, raw)
		}
		if err := os.WriteFile(name, bytes.Replace(raw, []byte(newAuthLine), []byte(oldAuthLine), 1), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readRecord(t *testing.T, path string) journal {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), journalName))
	if err != nil {
		t.Fatal(err)
	}
	var j journal
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatal(err)
	}
	return j
}

func writeRecord(t *testing.T, path string, j journal) {
	t.Helper()
	raw, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), journalName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSetupTellsCodexItNeedsNoLoginOfItsOwn(t *testing.T) {
	path := writeFile(t, "")
	if err := InstallAt(path, 9123); err != nil {
		t.Fatal(err)
	}
	got := read(t, path)
	if !strings.Contains(got, newAuthLine) || strings.Contains(got, oldAuthLine) {
		t.Fatalf("setup wrote:\n%s", got)
	}
	if st := Check(path, 9123); st.Condition != "ready" || st.Outdated {
		t.Fatalf("fresh setup: %+v", st)
	}
}

func TestAnOlderTrackedEntryIsReportedAndReplacedInPlace(t *testing.T) {
	path := writeFile(t, "model = \"gpt-5\"\nmodel_provider = \"openai\"\n\n[projects.\"/tmp\"]\ntrust_level = \"trusted\"\n")
	olderInstall(t, path, 9123)
	// The user's own edit since setup survives the replacement.
	edited := strings.Replace(read(t, path), "model = \"gpt-5\"", "model = \"gpt-5\"\napproval_policy = \"never\"", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	st := Check(path, 9123)
	if st.Condition != "misconfigured" || st.InstallAction != "update" || !st.Outdated || st.Ownership != "tracked" || st.RestoreAction != "restore" {
		t.Fatalf("older tracked entry at the right port: %+v", st)
	}
	if err := InstallAt(path, 9123); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(edited, oldAuthLine, newAuthLine, 1)
	if got := read(t, path); got != want {
		t.Fatalf("update changed more than the entry:\n got %q\nwant %q", got, want)
	}
	if st := Check(path, 9123); st.Condition != "ready" || st.Outdated {
		t.Fatalf("after update: %+v", st)
	}
	if j := readRecord(t, path); j.OwnedBlock != generatedBlock(9123, "\n") || j.OriginalLine != "model_provider = \"openai\"\n" {
		t.Fatalf("record after update: %+v", j)
	}
	// The previous provider is still what an undo brings back.
	if err := Uninstall(path); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); strings.Contains(got, "switcher") || !strings.Contains(got, "model_provider = \"openai\"\n") || !strings.Contains(got, "approval_policy") {
		t.Fatalf("undo after update:\n%s", got)
	}
}

func TestAnOlderTrackedEntryAtAnotherPortBecomesTheNewOne(t *testing.T) {
	path := writeFile(t, "model_provider = \"openai\"\n")
	olderInstall(t, path, 8787)
	if st := Check(path, 9123); st.Condition != "misconfigured" || st.InstallAction != "update" || !st.Outdated {
		t.Fatalf("older entry, other port: %+v", st)
	}
	if err := InstallAt(path, 9123); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); !strings.Contains(got, "127.0.0.1:9123") || !strings.Contains(got, newAuthLine) || strings.Contains(got, oldAuthLine) {
		t.Fatalf("after update:\n%s", got)
	}
}

func TestAnOlderTrackedEntryIsUndoneAsItWas(t *testing.T) {
	for _, original := range []string{"", "model_provider = \"openai\"\n", "model = \"gpt-5\"\r\nmodel_provider = \"other\"\r\n"} {
		path := writeFile(t, original)
		olderInstall(t, path, 8787)
		if err := Uninstall(path); err != nil {
			t.Fatalf("undo of %q: %v", original, err)
		}
		if got := read(t, path); got != original {
			t.Fatalf("undo of %q left %q", original, got)
		}
	}
}

func TestAnOlderEntryTheUserSwitchedAwayFromIsLeftUntilReselected(t *testing.T) {
	path := writeFile(t, "model_provider = \"openai\"\n")
	olderInstall(t, path, 8787)
	away := strings.Replace(read(t, path), providerLine, `model_provider = "mine"`, 1)
	if err := os.WriteFile(path, []byte(away), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := Check(path, 8787); st.Condition != "not_selected" || st.InstallAction != "reselect" || !st.Outdated {
		t.Fatalf("switched away: %+v", st)
	}
	if err := InstallAt(path, 8787); !errors.Is(err, ErrSelectionChanged) {
		t.Fatalf("setup took the selection back: %v", err)
	}
	if got := read(t, path); got != away {
		t.Fatal("a refused setup changed the file")
	}
	if err := ReselectAt(path, 8787); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); !strings.Contains(got, providerLine) || !strings.Contains(got, newAuthLine) {
		t.Fatalf("reselect:\n%s", got)
	}
	if err := Uninstall(path); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "model_provider = \"mine\"\n" {
		t.Fatalf("undo after reselect: %q", got)
	}
}

func TestAnEditedOlderEntryIsNotReplaced(t *testing.T) {
	path := writeFile(t, "")
	olderInstall(t, path, 8787)
	edited := strings.Replace(read(t, path), oldAuthLine, oldAuthLine+"\nstream_idle_timeout_ms = 1000", 1)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if st := Check(path, 8787); st.Condition != "conflict" {
		t.Fatalf("edited entry: %+v", st)
	}
	if err := InstallAt(path, 8787); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("edited entry replaced: %v", err)
	}
	if got := read(t, path); got != edited {
		t.Fatal("the user's edit was changed")
	}
}

func TestUntrackedEntriesOfBothFormsNeedTheExplicitRemoval(t *testing.T) {
	for _, tc := range []struct {
		name, entry string
		condition   string
		outdated    bool
	}{
		{"older", olderBlock, "misconfigured", true},
		{"current", block, "ready", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, newline := range []string{"\n", "\r\n"} {
				content := strings.ReplaceAll(providerLine+"\n\n"+tc.entry, "\n", newline)
				path := writeFile(t, content)
				st := Check(path, 8787)
				if st.Ownership != "legacy_candidate" || st.RestoreAction != "remove_legacy" || st.InstallAction != "" || st.Condition != tc.condition || st.Outdated != tc.outdated {
					t.Fatalf("untracked %s entry: %+v", tc.name, st)
				}
				err := InstallAt(path, 8787)
				if tc.outdated && !errors.Is(err, ErrLegacyOwnershipUnknown) || !tc.outdated && err != nil {
					t.Fatalf("setup over an untracked %s entry: %v", tc.name, err)
				}
				if got := read(t, path); got != content {
					t.Fatal("setup adopted an untracked entry")
				}
				if err := Uninstall(path); !errors.Is(err, ErrLegacyOwnershipUnknown) {
					t.Fatalf("untracked entry silently removed: %v", err)
				}
				if err := UninstallLegacy(path); err != nil {
					t.Fatal(err)
				}
				if got := read(t, path); strings.Contains(got, "switcher") {
					t.Fatalf("legacy removal left %q", got)
				}
				if err := InstallAt(path, 8787); err != nil {
					t.Fatal(err)
				}
				if st := Check(path, 8787); st.Condition != "ready" || st.Ownership != "tracked" || st.Outdated {
					t.Fatalf("setup after legacy removal: %+v", st)
				}
			}
		})
	}
}

func TestAnInterruptedUpgradeFinishes(t *testing.T) {
	for _, stage := range []string{"journal_prepared", "before_config_replace", "config_replaced"} {
		t.Run(stage, func(t *testing.T) {
			path := writeFile(t, "model_provider = \"openai\"\n")
			olderInstall(t, path, 8787)
			codexFault = func(s string) error {
				if s == stage {
					return errors.New("simulated process exit")
				}
				return nil
			}
			err := InstallAt(path, 8787)
			codexFault = func(string) error { return nil }
			if err == nil {
				t.Fatal("the interruption was not reported")
			}
			if st := Check(path, 8787); st.Condition != "pending" || st.PendingOperation != "update" {
				t.Fatalf("interrupted upgrade: %+v", st)
			}
			if err := InstallAt(path, 8787); err != nil {
				t.Fatal(err)
			}
			if st := Check(path, 8787); st.Condition != "ready" || st.Outdated {
				t.Fatalf("after recovery: %+v", st)
			}
			if got := read(t, path); !strings.Contains(got, newAuthLine) || strings.Contains(got, oldAuthLine) {
				t.Fatalf("after recovery:\n%s", got)
			}
			if err := Uninstall(path); err != nil {
				t.Fatal(err)
			}
			if got := read(t, path); got != "model_provider = \"openai\"\n" {
				t.Fatalf("undo after recovery: %q", got)
			}
		})
	}
}

// An older Switcher stopped partway through moving its entry to another
// port: the record names the result it was writing, in its own form. That
// operation is finished as it was, then the entry is replaced.
func TestAnOlderSwitchersInterruptedChangeIsFinishedThenReplaced(t *testing.T) {
	for _, written := range []bool{false, true} {
		path := writeFile(t, "model_provider = \"openai\"\n")
		olderInstall(t, path, 8787)
		source := []byte(read(t, path))
		target := bytes.Replace(source, []byte(":8787/"), []byte(":9123/"), 1)
		j := readRecord(t, path)
		j.Phase, j.Operation, j.TargetPort = "prepared", "update", 9123
		j.SourceDigest, j.TargetDigest, j.SourceExists, j.TargetExists = digest(source), digest(target), true, true
		writeRecord(t, path, j)
		if written {
			if err := os.WriteFile(path, target, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if st := Check(path, 9123); st.Condition != "pending" {
			t.Fatalf("written=%v: %+v", written, st)
		}
		if err := InstallAt(path, 9123); err != nil {
			t.Fatalf("written=%v: %v", written, err)
		}
		got := read(t, path)
		if !strings.Contains(got, "127.0.0.1:9123") || !strings.Contains(got, newAuthLine) || strings.Contains(got, oldAuthLine) {
			t.Fatalf("written=%v:\n%s", written, got)
		}
		if st := Check(path, 9123); st.Condition != "ready" || st.Outdated {
			t.Fatalf("written=%v after: %+v", written, st)
		}
	}
}

func TestARecordOfAnUnknownEntryIsRefused(t *testing.T) {
	path := writeFile(t, "")
	if err := InstallAt(path, 8787); err != nil {
		t.Fatal(err)
	}
	j := readRecord(t, path)
	j.OwnedBlock = strings.Replace(j.OwnedBlock, newAuthLine, "requires_openai_auth = \"maybe\"", 1)
	writeRecord(t, path, j)
	if st := Check(path, 8787); st.Condition != "conflict" {
		t.Fatalf("unknown entry in the record: %+v", st)
	}
	if err := InstallAt(path, 8787); !errors.Is(err, ErrConfigConflict) {
		t.Fatalf("unknown entry accepted: %v", err)
	}
}

// The user picked another provider; an older untracked Switcher entry sits
// below it. It is reported, offered for removal only, and removing it keeps
// their choice. (Setting Codex up would select Switcher: the skill says not
// to unless they ask.)
func TestAnUntrackedOlderEntryBesideAnotherProviderKeepsTheirChoice(t *testing.T) {
	path := writeFile(t, `model_provider = "openai"`+"\n\n"+olderBlock)
	st := Check(path, 8787)
	if st.Condition != "not_selected" || st.Ownership != "legacy_candidate" || !st.Outdated || st.InstallAction != "" || st.RestoreAction != "remove_legacy" {
		t.Fatalf("older entry beside another provider: %+v", st)
	}
	if err := UninstallLegacy(path); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); strings.Contains(got, "switcher") || !strings.HasPrefix(got, `model_provider = "openai"`+"\n") {
		t.Fatalf("removal changed the user's choice: %q", got)
	}
	if st := Check(path, 8787); st.Condition != "other_provider" {
		t.Fatalf("after removal: %+v", st)
	}
}

// An undo of an older entry stopped partway is finished by undo. Setup
// instead finishes it and then sets Codex up again, which is why the
// dashboard and the skill resume a pending restore with undo.
func TestAnInterruptedUndoIsFinishedByUndo(t *testing.T) {
	for _, stage := range []string{"journal_prepared", "config_replaced"} {
		for _, resume := range []string{"undo", "setup"} {
			t.Run(stage+"/"+resume, func(t *testing.T) {
				path := writeFile(t, `model_provider = "openai"`+"\n")
				olderInstall(t, path, 8787)
				codexFault = func(s string) error {
					if s == stage {
						return errors.New("simulated process exit")
					}
					return nil
				}
				err := Uninstall(path)
				codexFault = func(string) error { return nil }
				if st := Check(path, 8787); err == nil || st.Condition != "pending" || st.PendingOperation != "restore" {
					t.Fatalf("interrupted undo: %v %+v", err, st)
				}
				if resume == "undo" {
					if err := Uninstall(path); err != nil {
						t.Fatal(err)
					}
					if got := read(t, path); got != `model_provider = "openai"`+"\n" {
						t.Fatalf("undo resumed: %q", got)
					}
					return
				}
				if err := InstallAt(path, 8787); err != nil {
					t.Fatal(err)
				}
				if st := Check(path, 8787); st.Condition != "ready" {
					t.Fatalf("setup over a pending undo: %+v", st)
				}
			})
		}
	}
}

// An untracked entry may end its lines differently from the selection line
// above it. Whether it is the current entry is judged in its own endings.
func TestAnUntrackedEntryWithOtherLineEndingsThanItsSelection(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		outdated      bool
	}{
		{"current LF entry, CRLF selection", providerLine + "\r\n\n" + block, false},
		{"current CRLF entry, LF selection", providerLine + "\n\n" + strings.ReplaceAll(block, "\n", "\r\n"), false},
		{"older LF entry, CRLF selection", providerLine + "\r\n\n" + olderBlock, true},
		{"older CRLF entry, LF selection", providerLine + "\n\n" + strings.ReplaceAll(olderBlock, "\n", "\r\n"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeFile(t, tc.content)
			st := Check(path, 8787)
			want := map[bool]string{false: "ready", true: "misconfigured"}[tc.outdated]
			if st.Condition != want || st.Outdated != tc.outdated || st.Ownership != "legacy_candidate" {
				t.Fatalf("got %+v, want %s outdated=%v", st, want, tc.outdated)
			}
			err := InstallAt(path, 8787)
			if tc.outdated && !errors.Is(err, ErrLegacyOwnershipUnknown) || !tc.outdated && err != nil {
				t.Fatalf("setup: %v", err)
			}
			if got := read(t, path); got != tc.content {
				t.Fatal("setup changed an untracked entry")
			}
		})
	}
}

// A selection that was the file's last line, with no line ending, is put
// back on a line of its own when the user added a line below it meanwhile.
func TestUndoKeepsALineAddedBelowASelectionWithoutLineEnding(t *testing.T) {
	for _, tc := range []struct{ original, added, want string }{
		{`model_provider = "openai" # chosen`, `model = "gpt-5"` + "\n",
			`model_provider = "openai" # chosen` + "\n" + `model = "gpt-5"` + "\n"},
		{"approval_policy = \"never\"\r\nmodel_provider = \"openai\" # chosen", "model = \"gpt-5\"\r\n",
			"approval_policy = \"never\"\r\nmodel_provider = \"openai\" # chosen\r\nmodel = \"gpt-5\"\r\n"},
		{`model_provider = "openai" # chosen`, "", `model_provider = "openai" # chosen`},
	} {
		path := writeFile(t, tc.original)
		if err := InstallAt(path, 8787); err != nil {
			t.Fatal(err)
		}
		raw := read(t, path)
		owned := providerLine + eol([]byte(raw))
		if !strings.Contains(raw, owned) {
			t.Fatalf("no owned selection in %q", raw)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(raw, owned, owned+tc.added, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := Uninstall(path); err != nil {
			t.Fatal(err)
		}
		if got := read(t, path); got != tc.want {
			t.Fatalf("undo of %q with %q added:\n got %q\nwant %q", tc.original, tc.added, got, tc.want)
		}
	}
}
