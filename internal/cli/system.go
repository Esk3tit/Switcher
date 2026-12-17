package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"switcher/internal/codexcfg"
	"switcher/internal/config"
)

// Settings the command line may change. Network access and the dashboard
// password stay in the app, where their prompts and warnings are.
var settingKeys = []string{"merge_accounts", "compact_accounts", "menu_usage_bars", "antigravity_other_models", "reset_notifications", "auto_use_reset", "auto_switch_claude"}

func runSettings(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("settings"), args, 0, -1)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		if pos[0] != "set" || len(pos) < 2 {
			return usagef("use: switcher settings set key=value ...")
		}
		patch := map[string]bool{}
		for _, pair := range pos[1:] {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || !slices.Contains(settingKeys, key) {
				return usagef("%q is not a setting; use one of %s", pair, strings.Join(settingKeys, ", "))
			}
			on, err := strconv.ParseBool(value)
			if err != nil {
				return usagef("%s takes true or false", key)
			}
			patch[key] = on
		}
		if err := c.cl.call(http.MethodPatch, "/api/settings", patch, nil); err != nil {
			return err
		}
	}
	var all map[string]any
	if err := c.cl.call(http.MethodGet, "/api/settings", nil, &all); err != nil {
		return err
	}
	shown := map[string]any{}
	for _, key := range settingKeys {
		if v, ok := all[key]; ok {
			shown[key] = v
		}
	}
	if c.json {
		c.emit(shown)
		return nil
	}
	var rows [][]string
	for _, key := range settingKeys {
		if v, ok := shown[key]; ok {
			rows = append(rows, []string{key, fmt.Sprint(v)})
		}
	}
	fmt.Fprintln(c.out, table(rows))
	return nil
}

const removalHelp = `Removal works locally without a server. To remove Switcher's entry from
another profile: CODEX_HOME=/path/to/profile switcher uninstall
For a recognized older entry without a record, use --legacy-remove with
uninstall, or --remove-legacy with setup codex.`

var errOldSwitcher = errors.New("Nothing was changed: the running Switcher does not support Codex profile and hand-back checks.")

func guardedError(err error) error {
	var api *apiError
	if errors.As(err, &api) && api.Status == http.StatusNotFound {
		return errOldSwitcher
	}
	return err
}

func offerText(offers []codexcfg.Offer) string {
	var commands []string
	for _, offer := range offers {
		commands = append(commands, offer.Command+" ("+offer.Label+")")
	}
	if len(commands) == 0 {
		return ""
	}
	return "offers: " + strings.Join(commands, ", ")
}

// A removal never contacts the server or reads its state. Only the profile
// lock and the local planner determine what can be removed.
func removeCodex(c *ctx, path string, legacy bool) error {
	remove := codexcfg.Uninstall
	if legacy {
		remove = codexcfg.UninstallLegacy
	}
	err := remove(path)
	status := codexcfg.Check(path, c.opt.Port)
	status.Offers = slices.DeleteFunc(status.Offers, codexcfg.Offer.Connects)
	answer := map[string]any{"config_path": path, "codex": status}
	text := "Switcher's entry is gone."
	if err != nil {
		text = codexcfg.Describe(err)
	}
	text = strings.TrimSpace(text + " " + codexcfg.Selection(status.Outcome))
	if !c.json {
		text += "\nconfig.toml: " + path
		if offers := offerText(status.Offers); offers != "" {
			text += "\n" + offers
		}
	}
	if err != nil {
		c.errorData = answer
		return errors.New(text)
	}
	c.result(answer, text)
	return nil
}

func runInstall(c *ctx, args []string) error {
	return setupCommand(c, "install", append([]string{"codex"}, args...))
}

func runUninstall(c *ctx, args []string) error {
	return setupCommand(c, "uninstall", append([]string{"codex"}, args...))
}

func runSetup(c *ctx, args []string) error {
	return setupCommand(c, "setup", args)
}

func setupCommand(c *ctx, name string, args []string) error {
	fs := c.flags(name)
	var undo, test, reselect, legacy bool
	if name == "uninstall" {
		fs.BoolVar(&legacy, "legacy-remove", false, "")
	} else {
		fs.BoolVar(&reselect, "reselect", false, "")
	}
	if name == "setup" {
		fs.BoolVar(&undo, "undo", false, "")
		fs.BoolVar(&test, "test", false, "")
		fs.BoolVar(&legacy, "remove-legacy", false, "")
	}
	pos, err := c.parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	if name == "uninstall" {
		undo = !legacy
	}
	path, actions := "/api/cli-setup/codex/install", 0
	for _, action := range []struct {
		chosen bool
		path   string
	}{
		{undo, "/api/cli-setup/codex/restore"},
		{test, "/api/cli-setup/codex/test"},
		// Another provider was picked in Codex's config since setup.
		{reselect, "/api/cli-setup/codex/reselect"},
		// An older Switcher's setup, left beside the current one.
		{legacy, "/api/cli-setup/codex/remove-legacy"},
	} {
		if action.chosen {
			path = action.path
			actions++
		}
	}
	if actions > 1 {
		return usagef("choose just one of --undo, --test, --reselect and --remove-legacy")
	}
	if actions != 0 && len(pos) == 0 {
		return usagef("Codex actions require setup codex")
	}
	if len(pos) == 1 && pos[0] != "codex" {
		return usagef("only codex is configured by Switcher; Claude Code switches its own login with: switcher use <account>")
	}
	configPath, err := config.ResolveCodexConfigPath(c.opt.Getenv)
	if err != nil {
		return err
	}
	if legacy || undo {
		// SWITCHER_URL is ignored here; only an explicit --url is checked.
		remote := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "url" {
				u, err := url.Parse(c.url)
				remote = err != nil || !loopback(u.Hostname())
			}
		})
		if remote {
			return usagef("Codex removal is local and does not accept a remote --url")
		}
		return removeCodex(c, configPath, legacy)
	}
	profile := "?config_path=" + url.QueryEscape(configPath)
	if len(pos) == 1 {
		if !test {
			path += "/profile"
		}
		var answer json.RawMessage
		if err := c.cl.call(http.MethodPost, path+profile, nil, &answer); err != nil {
			return guardedError(err)
		}
		var result struct {
			Codex   codexcfg.Status `json:"codex"`
			Outcome string          `json:"outcome"`
		}
		if err := json.Unmarshal(answer, &result); err != nil {
			return err
		}
		human := codexcfg.Selection(result.Codex.Outcome)
		if test {
			// One real request through Switcher's Codex route; the Codex CLI
			// itself is not run.
			if result.Outcome != "success" {
				return fmt.Errorf("the Switcher route test did not succeed (%s)", strings.ReplaceAll(orDefault(result.Outcome, "unknown"), "_", " "))
			}
			human = "A test request through Switcher's Codex route succeeded."
		}
		c.result(answer, human)
		return nil
	}
	// The configuration carries what the dashboard shows: whether the file
	// selects Switcher, what can be done about it, and whether the entry is
	// an older Switcher's that has Codex ask for its own login (outdated).
	var answer struct {
		Guarded bool `json:"codex_guarded_edits"`
		Clients []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			Stage         string `json:"stage"`
			NextStep      string `json:"next_step,omitempty"`
			Configuration struct {
				codexcfg.Status
				Scope string `json:"scope,omitempty"`
			} `json:"configuration"`
		} `json:"clients"`
	}
	if err := c.cl.call(http.MethodGet, "/api/cli-setup"+profile, nil, &answer); err != nil {
		return guardedError(err)
	}
	if !answer.Guarded {
		return errOldSwitcher
	}
	if c.json {
		c.emit(answer)
		return nil
	}
	var rows [][]string
	for _, client := range answer.Clients {
		state := client.Configuration.Condition
		if state == "" || state == "not_checked" {
			state = client.Stage
		}
		var offers string
		if client.ID == "codex" {
			config := client.Configuration
			var facts []string
			if config.Outdated && state == "misconfigured" {
				facts = append(facts, "an older Switcher's entry, so Codex asks for its own login")
				state = "needs update"
			}
			if state == "triple_quotes" {
				facts = append(facts, fmt.Sprintf("three quote marks in a row on line %d; Switcher does not edit this file", config.Line))
			}
			if config.PendingOperation != "" {
				facts = append(facts, "an interrupted "+map[string]string{"install": "setup", "update": "update", "reselect": "reselect", "restore": "undo"}[config.PendingOperation]+" is on record")
			}
			if selection := codexcfg.Selection(config.Outcome); selection != "" {
				facts = append(facts, strings.TrimSuffix(strings.TrimPrefix(selection, "Codex's config.toml "), "."))
			}
			if config.HandedBack {
				facts = append(facts, "Switcher is handed back, so it does not point Codex at itself")
			}
			if config.Refusal != "" {
				facts = append(facts, config.Refusal)
			}
			client.NextStep = strings.Join(facts, "; ")
			offers = offerText(config.Offers)
		}
		rows = append(rows, []string{client.Name, strings.ReplaceAll(state, "_", " "), client.NextStep, offers})
	}
	fmt.Fprintln(c.out, table(rows))
	return nil
}

func runStart(c *ctx, args []string) error {
	if _, err := c.parse(c.flags("start"), args, 0, 0); err != nil {
		return err
	}
	st, _, err := c.state()
	if err == nil {
		c.result(map[string]any{"running": true, "version": st.Version, "url": c.url}, "Switcher is already running.")
		return nil
	}
	if !errors.Is(err, errNotRunning) {
		return err
	}
	if c.opt.Start == nil {
		return errors.New("this build cannot start Switcher; open the app")
	}
	if err := c.opt.Start(); err != nil {
		return err
	}
	err = wait(20*time.Second, 250*time.Millisecond, func() (bool, error) {
		var e error
		st, _, e = c.state()
		if errors.Is(e, errNotRunning) {
			return false, nil
		}
		return e == nil, e
	})
	if err != nil {
		return fmt.Errorf("Switcher did not start: %w (see ~/.switcher/server.log)", err)
	}
	c.result(map[string]any{"running": true, "version": st.Version, "url": c.url}, fmt.Sprintf("Switcher %s is running at %s.", st.Version, c.url))
	return nil
}

func runOpen(c *ctx, args []string) error {
	if _, err := c.parse(c.flags("open"), args, 0, 0); err != nil {
		return err
	}
	if _, _, err := c.state(); err != nil {
		return err
	}
	if c.opt.Getenv("SSH_CONNECTION") != "" {
		c.result(map[string]string{"url": c.url}, "The dashboard only opens on the computer that runs Switcher; from here, forward it with ssh -L 8787:127.0.0.1:8787 and open "+c.url)
		return nil
	}
	openURL(c.url)
	c.result(map[string]string{"url": c.url}, "Opened "+c.url)
	return nil
}

func runInstallCLI(c *ctx, args []string) error {
	fs := c.flags("install-cli")
	dir := fs.String("dir", "", "")
	force := fs.Bool("force", false, "")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(c.opt.Executable)
	if err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	candidates := []string{*dir}
	if *dir == "" {
		candidates = []string{"/usr/local/bin", "/opt/homebrew/bin", filepath.Join(home, ".local", "bin")}
		if runtime.GOOS == "linux" {
			// The Linux install keeps Switcher in the user's own bin, which
			// most distributions put on the PATH.
			candidates = []string{filepath.Join(home, ".local", "bin")}
		}
	}
	for i, d := range candidates {
		last := i == len(candidates)-1
		if last {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		link := filepath.Join(d, "switcher")
		if link == target {
			// The binary itself lives here, as the Linux install puts it.
			onPath := slices.Contains(filepath.SplitList(c.opt.Getenv("PATH")), d)
			c.result(map[string]any{"path": link, "target": target, "on_path": onPath}, "switcher is already installed at "+link)
			return nil
		}
		if info, err := os.Lstat(link); err == nil {
			// Only a link to a Switcher binary is ours to replace; another
			// tool called switcher stays.
			current, _ := os.Readlink(link)
			ours := info.Mode()&os.ModeSymlink != 0 && (current == target || filepath.Base(current) == "SwitcherServer" || *force)
			if !ours {
				if last {
					return fmt.Errorf("%s already exists and is not Switcher; remove it, pass --force, or choose --dir", link)
				}
				continue
			}
			if os.Remove(link) != nil {
				continue
			}
		}
		if err := os.Symlink(target, link); err != nil {
			if last {
				return err
			}
			continue
		}
		onPath := slices.Contains(filepath.SplitList(c.opt.Getenv("PATH")), d)
		human := "Installed " + link
		if !onPath {
			rc := "~/.zshrc"
			if runtime.GOOS == "linux" {
				rc = "~/.bashrc"
			}
			human += fmt.Sprintf("\nAdd it to your PATH: echo 'export PATH=\"%s:$PATH\"' >> %s", d, rc)
		}
		c.result(map[string]any{"path": link, "target": target, "on_path": onPath}, human)
		return nil
	}
	return errors.New("no writable directory for the switcher command")
}
