package codexcfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// stoppedChange is an operation that stopped partway, and what it had been
// doing to Switcher's two settings.
type stoppedChange struct {
	name            string
	port            int
	original        string // the file before setup, "" for none
	older, moved    bool   // an older entry was set up first; the user then picked "other"
	setup, reselect bool   // what stopped: setup or reselect, otherwise undo
	first           bool   // setup where there was none
	before          string // the user's provider line undo gives back
}

var stoppedChanges = []stoppedChange{
	{name: "install", port: 8787, original: "model_provider = \"openai\"\nm = 1\n", setup: true, first: true, before: "model_provider = \"openai\"\n"},
	{name: "install, no provider", port: 8787, original: "m = 1\n", setup: true, first: true},
	{name: "install, no file", port: 8787, setup: true, first: true},
	{name: "move", port: 9123, original: "model_provider = \"openai\"\nm = 1\n", setup: true, before: "model_provider = \"openai\"\n"},
	{name: "upgrade", port: 8787, original: "m = 1\n", older: true, setup: true},
	{name: "upgrade and move", port: 9123, original: "m = 1\n", older: true, setup: true},
	{name: "reselect", port: 8787, original: "m = 1\n", moved: true, reselect: true, before: "model_provider = \"other\"\n"},
	{name: "reselect and move", port: 9123, original: "m = 1\n", moved: true, reselect: true, before: "model_provider = \"other\"\n"},
	{name: "reselect and upgrade", port: 8787, original: "m = 1\n", older: true, moved: true, reselect: true, before: "model_provider = \"other\"\n"},
	{name: "reselect, upgrade and move", port: 9123, original: "m = 1\n", older: true, moved: true, reselect: true, before: "model_provider = \"other\"\n"},
	{name: "undo", port: 8787, original: "model_provider = \"openai\"\nm = 1\n", before: "model_provider = \"openai\"\n"},
	{name: "undo, no file before", port: 8787},
}

func (c stoppedChange) run(path string) error {
	switch {
	case c.setup:
		return InstallAt(path, c.port)
	case c.reselect:
		return ReselectAt(path, c.port)
	}
	return Uninstall(path)
}

// stop makes the change stop after it wrote the file, or before for an undo,
// and returns the file, which has both of Switcher's settings, and the record.
func (c stoppedChange) stop(t *testing.T) (string, journal) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if c.original != "" {
		edit(t, path, func(string) string { return c.original })
	}
	if c.older {
		olderInstall(t, path, 8787)
	} else if !c.first {
		if err := InstallAt(path, 8787); err != nil {
			t.Fatal(err)
		}
	}
	if c.moved {
		edit(t, path, func(s string) string { return strings.Replace(s, providerLine, `model_provider = "other"`, 1) })
	}
	stage := "config_replaced"
	if !c.setup && !c.reselect {
		stage = "journal_prepared"
	}
	if !stopAt(stage, func() error { return c.run(path) }) {
		t.Fatalf("%s did not stop", c.name)
	}
	return read(t, path), readRecord(t, path)
}

// Codex reads one table however its headers are spelled, so what a user adds
// to Switcher's under another spelling is an edit of the entry, not a setting
// elsewhere: undo could not take out the entry and leave it.
func TestAnAdditionToTheEntryUnderAnotherHeaderIsAConflict(t *testing.T) {
	for _, header := range []string{`[model_providers.switcher.http_headers]`, `[model_providers."switcher".http_headers]`,
		`[model_providers.'switcher'.http_headers]`, `[ model_providers . switcher . http_headers ]`, `["model_providers".switcher.http_headers]`} {
		path := writeFile(t, "model_provider = \"openai\"\n")
		if err := InstallAt(path, 8787); err != nil {
			t.Fatal(err)
		}
		installed := read(t, path)
		added := installed + "\n" + header + "\nX-Project = 'mine'\n"
		if err := verifyEdit([]byte("model_provider = \"openai\"\n"), []byte(added), "", 8787); err == nil {
			t.Fatalf("%s: accepted as setup's result", header)
		}
		edit(t, path, func(string) string { return added })
		if st := Check(path, 8787); st.Condition != "conflict" {
			t.Fatalf("%s: %+v", header, st)
		}
		for _, err := range []error{InstallAt(path, 8787), InstallAt(path, 9123), ReselectAt(path, 8787), Uninstall(path)} {
			if !errors.Is(err, ErrConfigConflict) || read(t, path) != added {
				t.Fatalf("%s: %v", header, err)
			}
		}
		edit(t, path, func(string) string { return installed })
		if err := Uninstall(path); err != nil || read(t, path) != "model_provider = \"openai\"\n" {
			t.Fatalf("%s: after taking it out: %v", header, err)
		}
	}
}

// The states a stopped change and later edits to Switcher's own two settings
// can combine into, all of them: every provider line with every entry. Each
// is finished, stopped once for the user's newer choice, or refused with the
// file and the record as they were, and removing both settings by hand always
// gets past a refusal. Nothing stays interrupted for good.
func TestEveryPairOfSwitchersTwoSettingsAfterAStoppedChange(t *testing.T) {
	const project = "\n[projects.\"/x\"]\ntrust_level = \"trusted\"\n"
	checks, full := 0, fullMatrix()
	for _, c := range stoppedChanges {
		both, record := c.stop(t)
		recorded, target := record.OwnedBlock, record.TargetBlock
		if target == "" {
			target = recorded
		}
		flipped := strings.Replace(target, newAuthLine, oldAuthLine, 1)
		entries := map[string]string{
			"recorded entry": recorded, "new entry": target, "no entry": "",
			"renamed entry":           strings.Replace(target, `"Switcher"`, `"Mine"`, 1),
			"entry with a subtable":   target + "\n[model_providers.\"switcher\".http_headers]\nX-Project = 'mine'\n",
			"entry with a dotted key": target + "http_headers.X-Project = 'mine'\n",
		}
		if flipped != recorded && flipped != target {
			entries["flipped entry"] = flipped
		}
		selections := map[string]string{
			"Switcher": providerLine + "\n", "Switcher, commented": providerLine + " # mine\n",
			"provider from before": c.before, "third provider": "model_provider = \"third\"\n", "no provider": "",
		}
		if c.before != "" {
			// The same provider in the user's own words is their choice too.
			selections["provider from before, commented"] = strings.TrimSuffix(c.before, "\n") + " # stay direct\n"
		}
		for selectionName, selection := range selections {
			for entryName, entry := range entries {
				for _, elsewhere := range []string{"", project} {
					for _, named := range []bool{true, false} {
						// A release that did not record its target leaves it to
						// the rest of the file, when that is as it was.
						if !named && (record.TargetBlock == "" || elsewhere != "" || selection == "") {
							continue
						}
						// A setting elsewhere changes what a release that did not
						// record its target can tell, which the entries it wrote
						// show; the full matrix adds it to every pair.
						if elsewhere != "" && !full && entryName != "recorded entry" && entryName != "new entry" {
							continue
						}
						file := strings.Replace(both, record.OwnedLine, selection, 1)
						if c.setup || c.reselect {
							file = strings.Replace(file, target, entry, 1)
						} else {
							file = strings.Replace(file, recorded, entry, 1)
						}
						file += elsewhere

						ours := selectionName == "Switcher"
						written := []string{recorded, target}
						if c.reselect && ours {
							written = []string{target}
						}
						known := slices.Contains(written, entry)
						refused := selectionName == "Switcher, commented" || entry != "" && !known || entry == "" && ours
						var resumes bool
						switch {
						case entry == "":
							resumes = selection == c.before && (c.first || !c.setup && !c.reselect)
						case c.reselect:
							resumes = ours || selection == c.before && entry == recorded
						default:
							resumes = ours
						}

						place := func(t *testing.T) (path, journal string) {
							path = writeFile(t, file)
							j := record
							j.Path = canonicalSystemAlias(path)
							if !named {
								j.TargetBlock = ""
							}
							writeRecord(t, path, j)
							return path, readText(t, filepath.Join(filepath.Dir(path), journalName))
						}
						unchanged := func(t *testing.T, path, journal string) {
							t.Helper()
							if got := read(t, path); got != file || readText(t, filepath.Join(filepath.Dir(path), journalName)) != journal {
								t.Fatalf("a refusal changed something: %q", got)
							}
						}
						undone := func(t *testing.T, path string) {
							t.Helper()
							if err := Uninstall(path); err != nil {
								t.Fatalf("undo: %v", err)
							}
							provider := selection
							if ours {
								provider = c.before
							}
							got, _ := content(path)
							if strings.Contains(got, "switcher") || hasRecord(path) ||
								settings(got)["model_provider"] != settings(provider)["model_provider"] || others(got) != others(c.original+elsewhere) {
								t.Fatalf("undo left (record %v) %q", hasRecord(path), got)
							}
						}
						name := fmt.Sprintf("%s/%s, %s/elsewhere=%v named=%v", c.name, selectionName, entryName, elsewhere != "", named)
						checks++
						t.Run(name, func(t *testing.T) {
							t.Parallel()
							path, journal := place(t)
							status := checkOffers(t, path, c.port)
							if (status.Condition == "stop_once") != (!refused && !resumes) {
								t.Fatalf("stop=%t, got %+v", !refused && !resumes, status)
							}
							st, err := Recover(path, c.port)
							if (err != nil) != refused || err == nil && st.Condition == "pending" {
								t.Fatalf("recover: %v %+v, refused should be %v", err, st, refused)
							}
							if err == nil && entry == "" {
								if hasRecord(path) || read(t, path) != file {
									t.Fatal("the record outlived the entry")
								}
							} else {
								unchanged(t, path, journal)
							}

							path, journal = place(t)
							if refused {
								for _, err := range []error{Uninstall(path), c.run(path), InstallAt(path, c.port), ReselectAt(path, c.port)} {
									if !errors.Is(err, ErrConfigConflict) {
										t.Fatalf("not refused: %v", err)
									}
									unchanged(t, path, journal)
								}
								if err := os.WriteFile(path, []byte(c.original+elsewhere), 0o600); err != nil {
									t.Fatal(err)
								}
								if err := Uninstall(path); err != nil || hasRecord(path) || read(t, path) != c.original+elsewhere {
									t.Fatalf("after removing both settings: %v", err)
								}
								return
							}
							undone(t, path)

							path, _ = place(t)
							again := func() error {
								if c.reselect {
									return ReselectAt(path, c.port)
								}
								return InstallAt(path, c.port)
							}
							err = again()
							if resumes {
								if st := Check(path, c.port); err != nil || st.Condition != "ready" {
									t.Fatalf("resumed: %v %+v", err, st)
								}
								if err := Uninstall(path); err != nil {
									t.Fatal(err)
								}
								return
							}
							stop := ErrEntryRemoved
							if entry != "" {
								stop = ErrSelectionChanged
							}
							if !errors.Is(err, stop) || read(t, path) != file || Check(path, c.port).Condition == "pending" {
								t.Fatalf("the newer choice: %v %+v", err, Check(path, c.port))
							}
							undone(t, path)
						})
					}
				}
			}
		}
	}
	t.Logf("%d states", checks)
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
