package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"switcher/internal/codexcfg"
	"switcher/internal/config"
	"switcher/internal/handback"
)

const handBackHelp = `Hand every tool back to its provider, for example before you remove
Switcher. The changes apply to this computer.

  - Switcher removes its entry from Codex's config.toml. A Codex with no
    login of its own gets the Codex account selected in Switcher.
  - Claude Code keeps its login; one with none gets the selected Claude
    account. Claude Code refreshes it itself from then on.
  - Claude Desktop's settings are restored; restart Desktop when you can.
  - Sharing with your other computers, and using a paired host, turn off.
  - Switcher stops using its accounts: nothing is routed, refreshed or
    switched.

  switcher hand-back           show whether the tools are handed back
  switcher hand-back on --yes  hand them back
  switcher hand-back off       resume accounts and reverse verified changes

Hand-back checks the running server's Codex profile. For another profile:
  CODEX_HOME=/path/to/profile switcher uninstall
`

// The caller can use another profile, including one connected by an older
// Switcher. Check that profile locally without changing the server's result.
type callerCodex struct {
	Path    string `json:"config_path,omitempty"`
	Selects *bool  `json:"still_selects_switcher,omitempty"`
	Error   string `json:"error,omitempty"`
}

func checkCaller(c *ctx) callerCodex {
	path, err := config.ResolveCodexConfigPath(c.opt.Getenv)
	if err != nil {
		return callerCodex{Error: err.Error()}
	}
	status := codexcfg.Check(path, c.opt.Port)
	if !status.ProviderKnown {
		return callerCodex{Path: path, Error: orDefault(status.Refusal, "The selected provider could not be determined.")}
	}
	selected := status.Provider == "switcher"
	return callerCodex{Path: path, Selects: &selected}
}

func runHandBack(c *ctx, args []string) error {
	fs := c.flags("hand-back")
	yes := fs.Bool("yes", false, "")
	pos, err := c.parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		var st handback.Status
		if err := c.cl.call(http.MethodGet, "/api/handback/guarded", nil, &st); err != nil {
			return guardedError(err)
		}
		human := "Switcher manages your tools."
		switch {
		case st.Damaged:
			human = "The hand-back record could not be read. Switcher does not use its accounts."
		case st.Unverified:
			human = "Switcher could not verify the recorded Codex changes. Accounts are stopped. Codex may still hold a Switcher account's login. switcher hand-back off clears the record."
		case st.Incomplete:
			human = "Handing back stopped halfway. Switcher does not use its accounts."
		case st.HandedBack:
			human = "Your tools are handed back to their providers. Switcher does not use its accounts."
		}
		if st.CodexPath != "" {
			human += "\nconfig.toml: " + st.CodexPath
		}
		c.result(st, human)
		return nil
	}
	on := pos[0] == "on"
	if !on && pos[0] != "off" {
		return usagef("use on or off, not %q", pos[0])
	}
	if on && !*yes {
		return usagef("this changes Codex's and Claude Desktop's settings and stops Switcher using its accounts; add --yes to confirm")
	}
	var answer struct {
		Caller   *callerCodex    `json:"caller_codex,omitempty"`
		Handback handback.Status `json:"handback"`
		Warning  string          `json:"warning,omitempty"`
		Notice   string          `json:"notice,omitempty"`
	}
	err = c.cl.call(http.MethodPost, "/api/handback/guarded", map[string]bool{"enabled": on}, &answer)
	if err != nil {
		var api *apiError
		if !errors.As(err, &api) || len(api.Handback) == 0 || json.Unmarshal(api.Handback, &answer.Handback) != nil {
			return guardedError(err)
		}
	} else if answer.Warning != "" {
		err = errors.New(answer.Warning)
	} else if on {
		caller := checkCaller(c)
		answer.Caller = &caller
	}
	if c.json {
		if err != nil {
			c.errorData = map[string]any{"handback": answer.Handback}
			if answer.Warning != "" {
				c.errorData["warning"] = answer.Warning
			}
			if answer.Notice != "" {
				c.errorData["notice"] = answer.Notice
			}
			return err
		}
		c.emit(answer)
		return nil
	}
	var b strings.Builder
	if file := answer.Handback.CodexPath; file != "" {
		fmt.Fprintln(&b, "config.toml:", file)
	}
	if answer.Notice != "" {
		fmt.Fprintln(&b, "!", answer.Notice)
	}
	for _, step := range answer.Handback.Steps {
		// Menus receive the same warnings and offers in one notice. Avoid
		// repeating a step that the notice already displayed.
		if answer.Notice != "" && strings.Contains(answer.Notice, step.Message) {
			continue
		}
		mark := map[string]string{"done": "✓", "unchanged": "·", "skipped": "–", "failed": "✗", "warning": "!"}[step.Outcome]
		fmt.Fprintf(&b, "%s %s: %s\n", orDefault(mark, "·"), step.Tool, step.Message)
		if offers := offerText(step.Offers); offers != "" && answer.Notice == "" {
			fmt.Fprintln(&b, offers)
		}
	}
	switch {
	case err != nil:
		fmt.Fprint(c.out, b.String())
		return err
	case answer.Handback.AlreadyOff:
		b.WriteString("Hand-back was already off. Nothing changed.")
	case on:
		b.WriteString("Your tools are handed back.")
		caller := answer.Caller
		if caller.Path != "" {
			fmt.Fprint(&b, "\nCaller config.toml: ", caller.Path)
		}
		switch {
		case caller.Error != "":
			fmt.Fprint(&b, "\nCaller profile was not checked: ", caller.Error)
		case *caller.Selects:
			b.WriteString("\nThe caller’s Codex profile still selects Switcher.")
		default:
			b.WriteString("\nThe caller’s Codex profile does not select Switcher.")
		}
	default:
		b.WriteString("Hand-back is off.")
	}
	fmt.Fprintln(c.out, strings.TrimRight(b.String(), "\n"))
	return nil
}
