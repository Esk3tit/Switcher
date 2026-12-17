package codexcfg

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func offered(st Status, action string) bool {
	return slices.ContainsFunc(st.Offers, func(o Offer) bool { return o.Action == action })
}

func hasConnectOffer(st Status) bool {
	return slices.ContainsFunc(st.Offers, func(o Offer) bool { return operation(o.Route).connects() })
}

// Exercise each offer on its own copy, including the exact record with
// only its absolute path relocated. Check never gets to change the input
// to the existing recovery assertions.
func checkOffers(t *testing.T, path string, port int) Status {
	t.Helper()
	raw, exists := content(path)
	var j journal
	if hasRecord(path) {
		j = readRecord(t, path)
	}
	st := Check(path, port)
	if got, present := content(path); got != raw || present != exists || hasRecord(path) != (j.Phase != "") || hasRecord(path) && readRecord(t, path) != j {
		t.Fatal("status changed its input")
	}
	if st.Condition == "stop_once" && (len(st.Offers) != 1 || st.Offers[0].Route != "restore") {
		t.Fatalf("stop must offer just undo: %+v", st)
	}
	for _, offer := range st.Offers {
		copyPath := filepath.Join(t.TempDir(), "config.toml")
		if exists {
			edit(t, copyPath, func(string) string { return raw })
		}
		if j.Phase != "" {
			j.Path = canonicalSystemAlias(copyPath)
			writeRecord(t, copyPath, j)
		}
		var err error
		switch offer.Route {
		case "install":
			err = InstallAt(copyPath, port)
		case "reselect":
			err = ReselectAt(copyPath, port)
		case "restore":
			err = Uninstall(copyPath)
		case "remove-legacy":
			err = UninstallLegacy(copyPath)
		default:
			t.Fatalf("unknown offer: %+v", offer)
		}
		if err != nil {
			t.Fatalf("%+v refused: %v", offer, err)
		}
		after, present := content(copyPath)
		got := Check(copyPath, port)
		if got.Outcome != offer.Outcome || offer.FileChanged != (present != exists || after != raw) || hasRecord(copyPath) != (got.Ownership == "tracked") {
			t.Fatalf("%+v produced %+v (record %v)", offer, got, hasRecord(copyPath))
		}
		if st.Condition == "stop_once" {
			if hasRecord(copyPath) || offer.FileChanged != st.TablePresent || (offer.Label == "Clear interrupted change") != !st.TablePresent {
				t.Fatalf("wrong undo for %+v", st)
			}
		}
	}
	return st
}

func TestPlanRefusalsAndSelectionFacts(t *testing.T) {
	for name, raw := range map[string]string{
		"inline":         "model_provider = \"local\"\nmodel_providers = { local = { name = \"Mine\" } }\n",
		"invalid":        "x = [",
		"triple quotes":  "# \"\"\"",
		"size":           "#" + strings.Repeat("x", maxFileSize-4),
		"record size":    "model_provider = \"\" #" + strings.Repeat("&", maxFileSize/4),
		"empty provider": "model_provider = \"\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, raw)
			st := checkOffers(t, path, 8787)
			switch name {
			case "empty provider":
				if !st.ProviderPresent || st.Provider != "" || !offered(st, "configure") {
					t.Fatal(st)
				}
				if err := InstallAt(path, 8787); err != nil {
					t.Fatal(err)
				}
				checkOffers(t, path, 8787)
			case "invalid", "triple quotes":
				if len(st.Offers) > 0 {
					t.Fatal(st)
				}
			default:
				if len(st.Offers) > 0 || st.Refusal == "" {
					t.Fatal(st)
				}
			}
		})
	}
}

// A clear is safe only for the file the planner actually inspected.
func TestClearRechecksTheFileBeforeDroppingTheRecord(t *testing.T) {
	path := writeFile(t, "")
	if !stopAt("config_replaced", func() error { return InstallAt(path, 8787) }) {
		t.Fatal("setup did not stop")
	}
	installed := read(t, path)
	edit(t, path, func(string) string { return "model_provider='local'\n" })
	f, err := openConfigFiles(path, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	src, err := snapshotOf(f)
	if err != nil {
		t.Fatal(err)
	}
	change, err := plan(src, restore, 8787)
	if err != nil || change.target.j.Phase != "" || change.prepared.Phase != "" {
		t.Fatalf("clear: %v %+v", err, change)
	}
	edit(t, path, func(string) string { return installed })
	if err := change.commit(f, src); !errors.Is(err, ErrConfigConflict) || readRecord(t, path) != src.j || read(t, path) != installed {
		t.Fatalf("stale clear: %v", err)
	}
}
