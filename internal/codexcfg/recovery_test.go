package codexcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"
)

// recordedState is a config and its ownership record as one release left
// them when it stopped at Stages of Operation, or finished it.
// testdata/recorded_states.json holds what fork-v1.0.10 and fork-v1.1.0
// themselves wrote; currentStates makes the same states with this code.
type recordedState struct {
	Release, Shape, Operation string
	Stages                    []string
	Original                  string
	HadFile                   bool
	Config                    string
	HasConfig                 bool
	Record                    json.RawMessage
}

func (s recordedState) pending() bool { return !slices.Contains(s.Stages, "finished") }

// describes reports that the record gives this as the file before or after
// the interrupted operation.
func (s recordedState) describes(config string, exists bool) bool {
	var j journal
	_ = json.Unmarshal(s.Record, &j)
	sum := digest([]byte(config))
	return s.pending() && (sum == j.SourceDigest && exists == j.SourceExists || sum == j.TargetDigest && exists == j.TargetExists)
}

func (s recordedState) upgrade() bool { return strings.HasPrefix(s.Operation, "upgrade") }

// provider is what undo must give back.
func (s recordedState) provider() string {
	if s.Operation == "reselect" {
		return "other"
	}
	return settings(s.Original)["model_provider"].(string)
}

func (s recordedState) place(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if s.HasConfig {
		if err := os.WriteFile(path, []byte(s.Config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var record map[string]any
	if err := json.Unmarshal(s.Record, &record); err != nil {
		t.Fatal(err)
	}
	record["path"] = canonicalSystemAlias(path)
	raw, _ := json.Marshal(record)
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), journalName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stopAt(stage string, run func() error) (stopped bool) {
	codexFault = func(s string) error {
		if s == stage {
			stopped = true
			return errors.New("simulated process exit")
		}
		return nil
	}
	defer func() { codexFault = func(string) error { return nil } }()
	_ = run()
	return stopped
}

// currentStates stops this code at the two points that leave a different
// state: before and after it writes the file.
func currentStates(t *testing.T, recorded []recordedState) []recordedState {
	t.Helper()
	var states []recordedState
	for _, from := range recorded {
		if from.Operation != "install" || from.pending() {
			continue // one of each shape and release
		}
		operations := []string{"install", "update", "reselect", "restore"}
		if from.Release == "fork-v1.0.10" {
			operations = []string{"upgrade", "upgrade and move"}
		}
		for _, operation := range operations {
			for _, stage := range []string{"journal_prepared", "config_replaced"} {
				path := from.place(t)
				run := func() error { return InstallAt(path, 8787) }
				switch operation {
				case "install":
					if err := Uninstall(path); err != nil {
						t.Fatal(err)
					}
					if from.HadFile {
						edit(t, path, func(string) string { return from.Original })
					}
				case "update", "upgrade and move":
					run = func() error { return InstallAt(path, 9123) }
				case "restore":
					run = func() error { return Uninstall(path) }
				case "reselect":
					edit(t, path, func(s string) string { return strings.Replace(s, providerLine, `model_provider = "other"`, 1) })
					run = func() error { return ReselectAt(path, 8787) }
				}
				if !stopAt(stage, run) {
					t.Fatalf("%s did not reach %s", operation, stage)
				}
				record, err := os.ReadFile(filepath.Join(filepath.Dir(path), journalName))
				if err != nil {
					t.Fatal(err)
				}
				config, exists := content(path)
				states = append(states, recordedState{"current", from.Shape, operation, []string{stage}, from.Original, from.HadFile, config, exists, record})
			}
		}
	}
	return states
}

func edit(t *testing.T, path string, change func(string) string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(change(string(raw))), 0o600); err != nil {
		t.Fatal(err)
	}
}

// settings are a file's values, read independently of the code under test.
func settings(content string) map[string]any {
	values := map[string]any{}
	if err := toml.Unmarshal([]byte(content), &values); err != nil {
		return map[string]any{"invalid": err.Error()}
	}
	if _, ok := values["model_provider"].(string); !ok {
		values["model_provider"] = ""
	}
	return values
}

func others(content string) string {
	values := settings(content)
	delete(values, "model_provider")
	if providers, ok := values["model_providers"].(map[string]any); ok {
		delete(providers, "switcher")
		if len(providers) == 0 {
			delete(values, "model_providers")
		}
	}
	return fmt.Sprintf("%#v", values)
}

func content(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	return string(raw), err == nil
}

func hasRecord(path string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(path), journalName))
	return err == nil
}

func withFinalNewline(s string) string {
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += eol([]byte(s))
	}
	return s
}

func squeezed(s string) string {
	var lines []string
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// The shapes whose states go through every edit; the others differ from them
// only in how the file begins and ends, which undoing and setting up covers.
// Each release, operation and series of stages is edited in one of them, in
// turn, so the checks stay quick. SWITCHER_FULL_MATRIX=1 runs every edit on
// every shape, and the pairs with every other setting.
var editedShapes = []string{"no file", "CRLF without final newline", "switcher without entry"}

// fullMatrix is read while the tests run, never before, so that go test's
// cache tells a full run from a quick one by the variable.
func fullMatrix() bool { return os.Getenv("SWITCHER_FULL_MATRIX") != "" }

// The tests never lose power, so flushing to disk only slows them; the full
// matrix keeps it, to run as the app does.
func init() {
	syncFile = func(f *os.File) error {
		if fullMatrix() {
			return f.Sync()
		}
		return nil
	}
	syncDir = func(fd int) error {
		if fullMatrix() {
			return unix.Fsync(fd)
		}
		return nil
	}
}

// stateGroup is a release, operation and every stage it stopped at.
func stateGroup(s recordedState) string {
	return s.Release + "/" + s.Operation + "/" + strings.Join(s.Stages, ",")
}

// editedStates picks the states that go through every edit: all of them in
// the full matrix, otherwise one of each group, from the edited shapes in
// turn, or the group's first state when it has none of them.
func editedStates(states []recordedState, full bool) map[int]bool {
	chosen := map[int]bool{}
	var order []string
	members := map[string][]int{}
	for i, s := range states {
		if full {
			chosen[i] = true
			continue
		}
		group := stateGroup(s)
		if _, seen := members[group]; !seen {
			order = append(order, group)
		}
		members[group] = append(members[group], i)
	}
	for turn, group := range order {
		pick := members[group][0]
		for offset := range editedShapes {
			shape := editedShapes[(turn+offset)%len(editedShapes)]
			if i := slices.IndexFunc(members[group], func(i int) bool { return states[i].Shape == shape }); i >= 0 {
				pick = members[group][i]
				break
			}
		}
		chosen[pick] = true
	}
	return chosen
}

func recordedStates(t *testing.T) []recordedState {
	t.Helper()
	raw, err := os.ReadFile("testdata/recorded_states.json")
	if err != nil {
		t.Fatal(err)
	}
	var states []recordedState
	if err := json.Unmarshal(raw, &states); err != nil {
		t.Fatal(err)
	}
	return append(states, currentStates(t, states)...)
}

// The quick run edits every release, operation and series of stages, so
// skipping shapes never skips one of them.
func TestTheQuickMatrixEditsEveryGroup(t *testing.T) {
	states := recordedStates(t)
	chosen := editedStates(states, false)
	covered, groups := map[string]int{}, map[string]bool{}
	for i, s := range states {
		groups[stateGroup(s)] = true
		if chosen[i] {
			covered[stateGroup(s)]++
		}
	}
	for group := range groups {
		if covered[group] != 1 {
			t.Errorf("%s is edited in %d states", group, covered[group])
		}
	}
	if len(groups) < 45 || len(editedStates(states, true)) != len(states) {
		t.Fatalf("%d groups", len(groups))
	}
	t.Logf("%d groups, %d of %d states edited", len(groups), len(chosen), len(states))
}

func TestEveryRecordedStateRecovers(t *testing.T) {
	states := recordedStates(t)
	edited := editedStates(states, fullMatrix())
	checks := 0
	for i, s := range states {
		port := 8787
		if s.Operation == "update" || s.Operation == "upgrade and move" {
			port = 9123
		}
		setup := func(path string) error {
			if s.Operation == "reselect" {
				return ReselectAt(path, port)
			}
			return InstallAt(path, port)
		}
		run := func(name string, check func(t *testing.T, path string)) {
			checks++
			t.Run(fmt.Sprintf("%s/%s/%s/%s/%s", s.Release, s.Shape, s.Operation, s.Stages[0], name), func(t *testing.T) {
				// Simulated exits share one hook, so those run alone, first.
				if !strings.Contains(name, "stopped again") {
					t.Parallel()
				}
				check(t, s.place(t))
			})
		}
		undone := func(t *testing.T, path, want string) {
			t.Helper()
			settled := !hasRecord(path)
			// With no record left, the user's own line that names Switcher
			// is not undo's to change, and undo says so.
			err := Uninstall(path)
			if err != nil && !(errors.Is(err, ErrLegacyOwnershipUnknown) && settled && s.provider() == "switcher") {
				t.Fatalf("undo: %v", err)
			}
			got, _ := content(path)
			if squeezed(got) != squeezed(want) || settings(got)["model_provider"] != s.provider() || others(got) != others(want) || hasRecord(path) {
				t.Fatalf("undo left (record %v)\n got %q\nwant %q", hasRecord(path), got, want)
			}
		}
		original := s.Original
		if s.Operation == "reselect" {
			line := ""
			for l := range strings.Lines(original) {
				if strings.HasPrefix(l, "model_provider") {
					line = strings.TrimRight(l, "\r\n")
				}
			}
			if line == "" {
				original = "model_provider = \"other\"\n" + original
			} else {
				original = strings.Replace(original, line, `model_provider = "other"`, 1)
			}
		}

		run("undo", func(t *testing.T, path string) {
			checkOffers(t, path, port)
			undone(t, path, original)
			got, exists := content(path)
			if exists != (s.HadFile || s.Operation == "reselect") {
				t.Fatalf("file exists=%v, existed before=%v", exists, s.HadFile)
			}
			if s.Operation != "reselect" && got != original && got != withFinalNewline(original) {
				t.Fatalf("undo: got %q, want %q", got, original)
			}
		})
		run("setup then undo", func(t *testing.T, path string) {
			if err := setup(path); err != nil {
				t.Fatal(err)
			}
			got, _ := content(path)
			if st := Check(path, port); st.Condition != "ready" || st.Outdated || others(got) != others(original) {
				t.Fatalf("after setup: %+v\n%s", st, got)
			}
			undone(t, path, original)
		})
		if !edited[i] {
			continue
		}
		run("recovery alone only looks", func(t *testing.T, path string) {
			was := Check(path, port)
			before, existed := content(path)
			st, err := Recover(path, port)
			if err != nil || st.Condition == "pending" || hasRecord(path) != (st.Ownership == "tracked") {
				t.Fatalf("recovery: %v %+v", err, st)
			}
			if after, exists := content(path); after != before || exists != existed || hasRecord(path) && !reflect.DeepEqual(Check(path, port), was) {
				t.Fatalf("recovery: %q -> %q, %+v", before, after, Check(path, port))
			}
			undone(t, path, original)
		})
		for _, stage := range []string{"journal_prepared", "config_replaced"} {
			run("undo stopped again at "+stage, func(t *testing.T, path string) {
				stopAt(stage, func() error { return Uninstall(path) })
				checkOffers(t, path, port)
				undone(t, path, original)
			})
		}

		for name, change := range map[string]func(string) string{
			"codex appends a project": func(f string) string {
				return withFinalNewline(f) + "[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
			},
			"comment at the end": func(f string) string { return withFinalNewline(f) + "# my note\n" },
			"comment at the top": func(f string) string { return "# my note\n" + f },
		} {
			added := change(original)
			run(name+", undo", func(t *testing.T, path string) {
				edit(t, path, change)
				checkOffers(t, path, port)
				undone(t, path, added)
			})
			run(name+", setup, undo", func(t *testing.T, path string) {
				edit(t, path, change)
				if err := setup(path); err != nil {
					t.Fatal(err)
				}
				if st := Check(path, port); st.Condition != "ready" {
					t.Fatalf("after setup: %+v", st)
				}
				undone(t, path, added)
			})
		}

		const mine = "model_provider = 'mine'\nkeep = 1\n"
		run("user takes Switcher out", func(t *testing.T, path string) {
			edit(t, path, func(string) string { return mine })
			checkOffers(t, path, port)
			err := setup(path)
			if s.pending() {
				if got, _ := content(path); !errors.Is(err, ErrEntryRemoved) || got != mine || hasRecord(path) {
					t.Fatalf("resumed setup took the provider over: %v %q", err, got)
				}
				err = InstallAt(path, port)
			}
			if err != nil || Check(path, port).Condition != "ready" {
				t.Fatalf("a new setup: %v %+v", err, Check(path, port))
			}
			if err := Uninstall(path); err != nil {
				t.Fatal(err)
			}
			if got, _ := content(path); got != mine {
				t.Fatalf("undo: %q", got)
			}
		})
		run("user takes Switcher out, undo", func(t *testing.T, path string) {
			edit(t, path, func(string) string { return mine })
			if err := Uninstall(path); err != nil {
				t.Fatal(err)
			}
			if got, _ := content(path); got != mine || hasRecord(path) {
				t.Fatalf("undo: %q", got)
			}
		})
		run("user deletes the file", func(t *testing.T, path string) {
			_ = os.Remove(path)
			if err := Uninstall(path); err != nil {
				t.Fatal(err)
			}
			if _, exists := content(path); exists || hasRecord(path) {
				t.Fatal("undo brought something back")
			}
			if err := InstallAt(path, port); err != nil {
				t.Fatal(err)
			}
		})
		run("user deletes the file, setup", func(t *testing.T, path string) {
			_ = os.Remove(path)
			checkOffers(t, path, port)
			err := setup(path)
			if s.pending() && !s.describes("", false) {
				if _, exists := content(path); !errors.Is(err, ErrEntryRemoved) || exists || hasRecord(path) {
					t.Fatalf("resumed setup brought the file back: %v", err)
				}
				err = InstallAt(path, port)
			}
			if err != nil || Check(path, port).Condition != "ready" {
				t.Fatalf("a new setup: %v %+v", err, Check(path, port))
			}
		})
		run("user breaks the file", func(t *testing.T, path string) {
			before, _ := content(path)
			edit(t, path, func(string) string { return before + "\nx = [\n" })
			broken, _ := content(path)
			checkOffers(t, path, port)
			for _, err := range []error{setup(path), Uninstall(path)} {
				if !errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrConfigConflict) {
					t.Fatalf("invalid file: %v", err)
				}
			}
			if got, _ := content(path); got != broken || !hasRecord(path) {
				t.Fatal("an invalid file was touched")
			}
			edit(t, path, func(string) string { return before })
			undone(t, path, original)
		})
		if strings.Contains(s.Config, blockHeader) {
			run("user edits Switcher's entry", func(t *testing.T, path string) {
				edit(t, path, func(f string) string { return strings.Replace(f, `name = "Switcher"`, `name = "Mine"`, 1) })
				before, _ := content(path)
				checkOffers(t, path, port)
				for _, err := range []error{setup(path), Uninstall(path)} {
					if !errors.Is(err, ErrConfigConflict) {
						t.Fatalf("edited entry: %v", err)
					}
				}
				if got, _ := content(path); got != before || !hasRecord(path) {
					t.Fatal("an edited entry was changed")
				}
			})
			run("user picks another provider and keeps the entry", func(t *testing.T, path string) {
				edit(t, path, func(f string) string {
					if !strings.Contains(f, providerLine) {
						return strings.Replace(f, `model_provider = "other"`, `model_provider = "third"`, 1)
					}
					return strings.Replace(f, providerLine, `model_provider = "third"`, 1)
				})
				picked, _ := content(path)
				checkOffers(t, path, port)
				stops := []func() error{func() error { return InstallAt(path, port) }}
				if s.pending() {
					stops = []func() error{func() error { return setup(path) }, stops[0]}
				}
				for _, again := range stops {
					if err := again(); !errors.Is(err, ErrSelectionChanged) {
						t.Fatalf("setup: %v", err)
					}
				}
				if got, _ := content(path); got != picked || Check(path, port).Condition != "not_selected" {
					t.Fatalf("the choice was overridden: %q", got)
				}
				if err := ReselectAt(path, port); err != nil || Check(path, port).Condition != "ready" {
					t.Fatalf("asked again: %v", err)
				}
				if err := Uninstall(path); err != nil {
					t.Fatal(err)
				}
				if got, _ := content(path); settings(got)["model_provider"] != "third" || strings.Contains(got, "switcher") {
					t.Fatalf("undo: %q", got)
				}
			})
		}
		if strings.Contains(s.Config, providerLine) && strings.Contains(s.Config, blockHeader) {
			run("user comments Switcher's selection", func(t *testing.T, path string) {
				before, _ := content(path)
				was := Check(path, port)
				edit(t, path, func(f string) string { return strings.Replace(f, providerLine, providerLine+" # mine", 1) })
				checkOffers(t, path, port)
				for _, err := range []error{Uninstall(path), setup(path)} {
					if !errors.Is(err, ErrConfigConflict) {
						t.Fatalf("commented selection: %v", err)
					}
				}
				edit(t, path, func(string) string { return before })
				if now := Check(path, port); !reflect.DeepEqual(now, was) {
					t.Fatalf("a failed undo or setup forgot what was interrupted: %+v, was %+v", now, was)
				}
				undone(t, path, original)
			})
		}
		flip := func(f string) string {
			if strings.Contains(f, newAuthLine) {
				return strings.Replace(f, newAuthLine, oldAuthLine, 1)
			}
			return strings.Replace(f, oldAuthLine, newAuthLine, 1)
		}
		// An upgrade in place goes from one form to the other, so the flipped
		// file can be the one the record describes.
		if strings.Contains(s.Config, blockHeader) && !s.describes(flip(s.Config), true) {
			changes := map[string]func(string) string{"user flips the login setting": flip}
			// With a second edit elsewhere only a record that names its target,
			// or one entry, still tells. An upgrade in place wrote both forms.
			var j journal
			_ = json.Unmarshal(s.Record, &j)
			oneEntry := j.Operation != "update" && j.Operation != "reselect" || j.TargetBlock != ""
			if !(s.Operation == "upgrade" && s.pending()) && oneEntry {
				changes["user flips the login setting and adds a project"] = func(f string) string {
					return withFinalNewline(flip(f)) + "[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
				}
			}
			for name, change := range changes {
				run(name, func(t *testing.T, path string) {
					edit(t, path, change)
					before, _ := content(path)
					checkOffers(t, path, port)
					for _, err := range []error{Uninstall(path), setup(path)} {
						if !errors.Is(err, ErrConfigConflict) {
							t.Fatalf("flipped setting: %v", err)
						}
					}
					if got, _ := content(path); got != before {
						t.Fatalf("the edit was lost: %q", got)
					}
				})
			}
		}
	}
	t.Logf("%d states, %d checks", len(states), checks)
}

// Nothing in the record or the file can tell a block the user copied in from
// one setup wrote and Codex then edited around. Undo removes either, since
// that is what it was asked for, but leaves the user's file.
func TestAnInterruptedFirstSetupDoesNotDeleteAFileTheUserMade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	stopAt("journal_prepared", func() error { return InstallAt(path, 8787) })
	edit(t, path, func(string) string { return providerLine + "\n" + block })
	if err := Uninstall(path); err != nil {
		t.Fatal(err)
	}
	if got, exists := content(path); !exists || got != "" {
		t.Fatalf("exists=%v %q", exists, got)
	}
}

func TestUndoNeverJoinsLines(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		for _, tc := range []struct {
			name, original string
			change         func(string) string
			want           string
		}{
			{"a setting added below the provider", `model_provider = "openai" # chosen`,
				func(f string) string {
					return strings.Replace(f, providerLine+"\n", providerLine+"\nmodel = \"gpt-5\"\n", 1)
				},
				"model_provider = \"openai\" # chosen\nmodel = \"gpt-5\"\n"},
			{"a table added below the entry", `model = 'abc' # mine`,
				func(f string) string { return f + "[features]\nweb_search = true\n" },
				"model = 'abc' # mine\n[features]\nweb_search = true\n"},
			{"a setting in place of the blank line", "a = 1\n",
				func(f string) string {
					return strings.Replace(f, "\n\n"+blockHeader, "\nb = 2 # c\n"+blockHeader, 1) + "[features]\nq = true\n"
				},
				"a = 1\nb = 2 # c\n[features]\nq = true\n"},
			{"nothing", `a = 1`, func(f string) string { return f }, "a = 1\n"},
		} {
			crlf := func(s string) string { return strings.ReplaceAll(s, "\n", newline) }
			lf := func(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
			path := writeFile(t, "top = 1"+newline+crlf(tc.original))
			if err := InstallAt(path, 8787); err != nil {
				t.Fatal(err)
			}
			edit(t, path, func(s string) string { return crlf(tc.change(lf(s))) })
			if err := Uninstall(path); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if got, want := read(t, path), "top = 1"+newline+crlf(tc.want); got != want {
				t.Fatalf("%s:\n got %q\nwant %q", tc.name, got, want)
			}
		}
	}
}

func TestLegacyRemovalKeepsACommentBelowTheEntry(t *testing.T) {
	path := writeFile(t, providerLine+"\n\n"+block+"# my note\n")
	if st := Check(path, 8787); !offered(st, "remove_legacy") {
		t.Fatalf("%+v", st)
	}
	if err := UninstallLegacy(path); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); strings.TrimSpace(got) != "# my note" {
		t.Fatalf("%q", got)
	}
}

func TestUnusualValuesSurviveSetupAndUndo(t *testing.T) {
	for _, original := range []string{"x = nan\n", "x = +nan\n", "x = -nan\n", "x = [nan, 1.0]\n", "x = {b = nan, a = -0.0}\n",
		"t = 1979-05-27T07:32:00-08:00\nd = 1979-05-27\n", "[model_providers]\n", "[model_providers]\n# none yet\n[a]\nb = inf\n",
		"# only a comment", "[[a]]\nx = 1\n[[a]]\nx = nan\n"} {
		path := writeFile(t, original)
		if err := InstallAt(path, 8787); err != nil {
			t.Fatalf("%q: %v", original, err)
		}
		if err := InstallAt(path, 9123); err != nil {
			t.Fatalf("%q: %v", original, err)
		}
		if err := Uninstall(path); err != nil {
			t.Fatalf("%q: %v", original, err)
		}
		if got := read(t, path); got != withFinalNewline(original) {
			t.Fatalf("got %q, want %q", got, original)
		}
	}
}

// verifyEdit stands between a fault in the editing code and the user's file,
// so each result here is one such a fault could produce.
func TestVerifyEditRefusesFaultyResults(t *testing.T) {
	const original = "# top\nmodel_provider = \"openai\" # chosen\nx = {a = 1, b = 2} # why\n\n[model_providers]\n\n[features]\nq = nan\n"
	source := []byte(original)
	installed, j, err := createInstall(source, true, 8787, "")
	if err != nil {
		t.Fatal(err)
	}
	restored, err := restoreInstall(installed, j)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEdit(source, installed, j.OriginalLine, 8787); err != nil {
		t.Fatal(err)
	}
	if err := verifyEdit(installed, restored, j.OriginalLine, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"comment lost", "# top\n", ""},
		{"inline comment lost", " # why", ""},
		{"inline table reordered", "{a = 1, b = 2}", "{b = 2, a = 1}"},
		{"empty table lost", "[model_providers]\n", ""},
		{"setting moved into a table", "[features]\nq = nan\n", "q = nan\n[features]\n"},
		{"lines joined in a comment", "# why\n\n", "# why"},
		{"value changed", "q = nan", "q = 1"},
		{"line added", "q = nan\n", "q = nan\n# new\n"},
	} {
		for _, edit := range []struct {
			before, after []byte
			port          int
		}{{source, installed, 8787}, {installed, restored, 0}} {
			faulty := bytes.Replace(edit.after, []byte(tc.old), []byte(tc.new), 1)
			if bytes.Equal(faulty, edit.after) {
				t.Fatalf("%s: no change", tc.name)
			}
			if err := verifyEdit(edit.before, faulty, j.OriginalLine, edit.port); err == nil {
				t.Errorf("%s (port %d) accepted:\n%s", tc.name, edit.port, faulty)
			}
		}
	}
	for _, tc := range []struct {
		name, old, new string
		before, after  []byte
		port           int
	}{
		{"wrong port", ":8787/", ":9123/", source, installed, 8787},
		{"selection lost", providerLine + "\n", "", source, installed, 8787},
		{"login setting wrong", newAuthLine, oldAuthLine, source, installed, 8787},
		{"entry spaced differently", `wire_api = "responses"`, `wire_api  =  "responses"`, source, installed, 8787},
		{"entry quoted differently", `name = "Switcher"`, `name = 'Switcher'`, source, installed, 8787},
		{"comment in the entry", newAuthLine, newAuthLine + " # x", source, installed, 8787},
		{"line ending of the selection wrong", providerLine + "\n", providerLine + "\r\n", source, installed, 8787},
		{"entry kept", "", "", source, installed, 0},
		{"provider lost", "model_provider = \"openai\" # chosen\n", "", installed, restored, 0},
		{"provider wrong", `"openai"`, `"other"`, installed, restored, 0},
		{"provider's comment lost", " # chosen", "", installed, restored, 0},
	} {
		faulty := bytes.Replace(tc.after, []byte(tc.old), []byte(tc.new), 1)
		if err := verifyEdit(tc.before, faulty, j.OriginalLine, tc.port); err == nil {
			t.Errorf("%s accepted:\n%s", tc.name, faulty)
		}
	}
}

// A file Switcher could not read back would block every later setup and undo.
func TestSetupRefusesAFileItCouldNotReadBack(t *testing.T) {
	for name, original := range map[string]string{
		"config": "# " + strings.Repeat("x", maxFileSize-10) + "\n",
		"record": "model_provider = \"openai\" # " + strings.Repeat("\\", maxFileSize*3/4) + "\n",
	} {
		path := writeFile(t, original)
		if err := InstallAt(path, 8787); !errors.Is(err, ErrConfigConflict) {
			t.Fatalf("%s: %v", name, err)
		}
		if got := read(t, path); got != original || hasRecord(path) {
			t.Fatalf("%s: the refused setup left something", name)
		}
		if err := Uninstall(path); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// After an interruption, a provider line the user wrote is their choice even
// when it names the provider they had before: only the recorded line itself,
// ending aside, means nothing has changed since.
func TestAnInterruptedChangeStopsForAnEditedProviderLine(t *testing.T) {
	const before = "model_provider = \"openai\"\nmodel = \"gpt-5\"\n"
	for _, mine := range []string{
		`model_provider = "openai" # stay direct`,
		`model_provider = 'openai'`,
		`model_provider="openai"`,
	} {
		chosen := strings.Replace(before, `model_provider = "openai"`, mine, 1)
		for _, stage := range []string{"journal_prepared", "config_replaced"} {
			t.Run("reselect/"+mine+"/"+stage, func(t *testing.T) {
				path := writeFile(t, before)
				if err := InstallAt(path, 8787); err != nil {
					t.Fatal(err)
				}
				edit(t, path, func(f string) string { return strings.Replace(f, providerLine, `model_provider = "openai"`, 1) })
				if !stopAt(stage, func() error { return ReselectAt(path, 8787) }) {
					t.Fatal("reselect did not stop")
				}
				edit(t, path, func(f string) string {
					return strings.Replace(strings.Replace(f, providerLine, `model_provider = "openai"`, 1), `model_provider = "openai"`, mine, 1)
				})
				picked := read(t, path)
				if err := ReselectAt(path, 8787); !errors.Is(err, ErrSelectionChanged) {
					t.Fatalf("reselect after the user's edit: %v", err)
				}
				if got := read(t, path); got != picked {
					t.Fatalf("the user's line was replaced:\n%q", got)
				}
				if err := ReselectAt(path, 8787); err != nil || Check(path, 8787).Condition != "ready" {
					t.Fatalf("asked again: %v", err)
				}
				if err := Uninstall(path); err != nil {
					t.Fatal(err)
				}
				if got := read(t, path); !strings.Contains(got, mine+"\n") || strings.Contains(got, "switcher") {
					t.Fatalf("undo: %q", got)
				}
			})
			t.Run("setup/"+mine+"/"+stage, func(t *testing.T) {
				path := writeFile(t, before)
				if !stopAt(stage, func() error { return InstallAt(path, 8787) }) {
					t.Fatal("setup did not stop")
				}
				edit(t, path, func(string) string { return chosen })
				if err := InstallAt(path, 8787); !errors.Is(err, ErrEntryRemoved) {
					t.Fatalf("setup after the user's edit: %v", err)
				}
				if got := read(t, path); got != chosen || hasRecord(path) {
					t.Fatalf("the user's line was replaced (record %v):\n%q", hasRecord(path), got)
				}
				if err := InstallAt(path, 8787); err != nil || Check(path, 8787).Condition != "ready" {
					t.Fatalf("asked again: %v", err)
				}
			})
		}
	}
	// The recorded line, with or without its ending, is not the user's edit.
	t.Run("unchanged line resumes", func(t *testing.T) {
		path := writeFile(t, "model_provider = \"openai\"")
		if !stopAt("config_replaced", func() error { return InstallAt(path, 8787) }) {
			t.Fatal("setup did not stop")
		}
		edit(t, path, func(string) string { return "model_provider = \"openai\"" })
		if err := InstallAt(path, 8787); err != nil || Check(path, 8787).Condition != "ready" {
			t.Fatalf("resumed setup: %v", err)
		}
	})
}

// Status offers only what the next command would do. Once the user has
// taken both of Switcher's settings out after an interrupted first setup,
// nothing is left to resume: following the status must not set Codex up.
func TestStatusAfterAnInterruptedSetupIsWhatTheFileHolds(t *testing.T) {
	for _, original := range []string{"m = 1\n", ""} {
		path := writeFile(t, original)
		if original == "" {
			path = filepath.Join(t.TempDir(), "config.toml")
		}
		if !stopAt("config_replaced", func() error { return InstallAt(path, 8787) }) {
			t.Fatal("setup did not stop")
		}
		edit(t, path, func(f string) string { return strings.Replace(f, `name = "Switcher"`, `name = "Mine"`, 1) })
		if st := Check(path, 8787); st.Condition != "conflict" || st.PendingOperation != "install" || hasConnectOffer(st) {
			t.Fatalf("%q: edited lines during a pending setup: %+v", original, st)
		}
		edit(t, path, func(string) string { return original })
		st := Check(path, 8787)
		if st.Condition == "pending" || st.PendingOperation != "" {
			t.Fatalf("%q: both settings removed, status still offers to resume: %+v", original, st)
		}
		if got, _ := content(path); got != original || !hasRecord(path) {
			t.Fatalf("%q: checking changed something", original)
		}
		// Undo is the command that makes nothing of it.
		if err := Uninstall(path); err != nil || hasRecord(path) {
			t.Fatalf("%q: undo: %v", original, err)
		}
		if got, _ := content(path); got != original {
			t.Fatalf("%q: undo changed the file: %q", original, got)
		}
	}
}

// Three quote marks in a row are valid TOML Switcher does not edit, in a
// multiline string, a comment or another string alike, which is not the
// same as Switcher's lines having been edited; an unfinished multiline
// string is invalid.
func TestTripleQuotesAreTheirOwnRefusal(t *testing.T) {
	for _, quote := range []string{`"""`, `'''`} {
		other := `'`
		if quote != `"""` {
			other = `"`
		}
		for _, tc := range []struct {
			config string
			line   int
		}{
			{"model = 1\ndeveloper_instructions = " + quote + "\nBe brief.\n" + quote + "\n", 2},
			{"model = 1\n\n# see " + quote + " in the docs\n", 3},
			{"developer_instructions = " + other + "Wrap SQL in " + quote + " delimiters" + other + "\n", 1},
		} {
			path := writeFile(t, tc.config)
			for _, err := range []error{InstallAt(path, 8787), ReselectAt(path, 8787)} {
				var quotes *TripleQuotesError
				if !errors.Is(err, ErrTripleQuotes) || !errors.Is(err, ErrConfigConflict) || !errors.As(err, &quotes) || quotes.Line != tc.line {
					t.Fatalf("%q: %v", tc.config, err)
				}
			}
			if st := Check(path, 8787); st.Condition != "triple_quotes" || st.Line != tc.line || hasConnectOffer(st) {
				t.Fatalf("%q: %+v", tc.config, st)
			}
			if got := read(t, path); got != tc.config {
				t.Fatalf("%q: changed %q", tc.config, got)
			}
		}
		broken := writeFile(t, "developer_instructions = "+quote+"\nBe brief.\n")
		for _, err := range []error{InstallAt(broken, 8787), Uninstall(broken)} {
			if !errors.Is(err, ErrInvalidConfig) || errors.Is(err, ErrConfigConflict) {
				t.Fatalf("%s unfinished: %v", quote, err)
			}
		}
		if st := Check(broken, 8787); st.Condition != "invalid" {
			t.Fatalf("%s unfinished: %+v", quote, st)
		}
	}
}
