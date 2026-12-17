# Command line

Switch accounts, sign in, share between Macs, set up Claude Desktop and Codex,
and change settings from a terminal, over SSH or as an agent. Per-conversation
Desktop picks, banked resets and the Usage tab stay in the app for now. The
`switcher` command is a thin client for the Switcher running on
the same Mac: it talks to `http://127.0.0.1:8787`, and the running app does the
work, including Keychain access for Claude Code. Codex removal also works offline.

## Install

The app contains the command. Put it on your PATH once:

```sh
/Applications/Switcher.app/Contents/MacOS/SwitcherServer install-cli
```

It links `switcher` into `/usr/local/bin`, `/opt/homebrew/bin` or
`~/.local/bin`, whichever is writable. The [install script](../install.sh)
does this for you, and a source build (`make install`) is the same binary.

## Commands

| Command | What it does |
|---|---|
| `switcher status` | Accounts with usage, sharing, Claude Desktop, Away from home |
| `switcher accounts [--provider P]` | Accounts with their usage windows and prepaid credits (Codex credits, Claude usage credits) |
| `switcher use <account>` | Use an account; for Claude this also switches Claude Code's login, or with the Desktop relay the account its requests use |
| `switcher login <provider>` | Sign in and add an account (see below) |
| `switcher login finish <address>` | Finish a sign-in done in a browser on another device |
| `switcher login import <provider>` | Adopt the login of the provider's own CLI on this Mac |
| `switcher add-key <provider> [--key K]` | Add an API-key account; pipe the key on stdin to keep it out of shell history |
| `switcher remove <account> --yes` | Remove an account from Switcher |
| `switcher refresh [account]` | Refresh usage for one or all accounts |
| `switcher limit <account> [percent\|off]` | Keep a share of an account's weekly usage: Switcher switches away at that much left (1–95, or `off`); without a share, show the limit |
| `switcher inactive <account> [on\|off]` | Make an account inactive instead of removing it: Switcher keeps it but leaves it out of the menu bar, forgets its usage, and never checks, selects or switches to it; `off` makes it active again; without a setting, show which it is |
| `switcher fable-reset <account> [fable\|weekly\|both\|off]` | Let a Claude account spend a banked Fable reset by itself once Fable's limit (`fable`), the weekly limit (`weekly`) or either (`both`) is used up; `off`, the default, never; without a setting, show it |
| `switcher auto-reset <account> [on\|off\|global]` | Whether an account spends its banked resets by itself: always (`on`), never (`off`) or as the `auto_use_reset` setting says (`global`; Codex accounts follow it, Claude accounts only when `on`) |
| `switcher ends <account> [YYYY-MM-DD\|off]` | Tell Switcher the day an account's subscription ends: until then it uses that account first, moving its provider onto it whenever it has room unless you picked another account yourself; `off` forgets the day; without a day, show it |
| `switcher load [computer] [--apps]` | CPU, memory and GPU load of every computer: this one, the host whose accounts it uses and the other computers paired with it, with the busiest reading; name one (by name, part of its name, id, `this` or `host`) for only that computer. `--apps` adds what is using it, by app; without a computer, this one or the host |
| `switcher load menu [computers\|auto] [--layout L]` | Which computers the menu bar's load card shows on this computer, and as `rings`, `rows`, `peak` (the busiest reading only) or `auto`; `all` shows every computer, `auto` the computer doing the work |
| `switcher insights [--range 7\|30\|90\|365\|all] [--full]` | Tokens and their cost at API prices by model, provider and computer, the busiest day and hour, sessions, streaks, this week and month against the last; `--full` adds every day, hour and month |
| `switcher forecast [--days 1\|7\|30] [--burn 1\|3\|6\|24] [--full]` | Each provider's accounts added up per window: what is left, how fast it goes, when the first and every account run out at that pace, the next reset, and what happened (switches, limits, resets); `--full` adds the recorded and projected points |
| `switcher reset <account\|provider> [--kind K] --yes` | Spend a banked reset (Codex, Claude) on an account, or on a provider's active account. Claude banks kinds of reset (a Fable reset, a weekly reset): `--kind` picks one by the start of its name; without it the one Claude suggests is used |
| `switcher share [on\|off\|code\|devices\|revoke <id> --yes]` | Share this Mac's accounts with your other Macs |
| `switcher share tailnet [on\|off]` | Let your own Tailscale devices connect without a code, or make them use one; on for a Mac that starts sharing now, off for one that shared before |
| `switcher connect <address> [--code CODE] [--yes]` | Use the accounts of a Mac that shares them: your own Tailscale devices need no code; `--yes` switches from the host in use, which stays if the new one fails |
| `switcher disconnect --yes` | Use this Mac's own accounts again |
| `switcher use-host [on\|off]` | Work without the paired host and stay paired (off), or use it again (on) |
| `switcher update-host [--yes]` | Show the paired host's Switcher version; with `--yes` the host installs the newest release |
| `switcher discover` | Find sharing Switchers on your network and tailnet |
| `switcher away [on\|off\|remove --yes]` | The Tailscale add-on for use away from home |
| `switcher phone [on\|off\|approve <code>\|deny <id>\|revoke <id> --yes]` | Use Switcher from your phone over Tailscale; see [phone](phone.md) |
| `switcher desktop [connect\|disconnect\|restart --yes\|sync --yes]` | Route Claude Desktop through Switcher; `sync` copies the session pointers each account is missing so every account lists every Claude Code session (quits and reopens Claude Desktop, after backing up its indexes) |
| `switcher install [--reselect]` | Alias for `switcher setup codex [--reselect]`. Both require the running server and refuse while handed back. |
| `switcher uninstall [--legacy-remove]` | Alias for `switcher setup codex --undo`, or `--remove-legacy` with the flag. Both operate on the command’s local profile, even offline. |
| `switcher setup [codex [--undo\|--test\|--reselect\|--remove-legacy]]` | Show CLI setup and verified Codex edits, change the Codex user file, or test the route. See [Codex setup](#codex-setup). |
| `switcher hand-back [on --yes\|off]` | Hand every tool back to its provider before removing Switcher (Codex config, Claude Desktop settings, sharing, logins), or set everything up again |
| `switcher settings [set key=value ...]` | Display, banked-reset and automatic Claude switching (`auto_switch_claude`) settings |
| `switcher providers [order <p>...\|hide <p>\|show <p>]` | The order of the providers in the dashboard and menu bar (those named first, the rest after), and which are hidden there; a hidden provider keeps working |
| `switcher antigravity [local on\|off\|sync\|dismiss\|mode local\|oauth --yes]` | How Antigravity's quota is read: Safe local through `agy` (on, off, read now, stop offering the card) or Direct OAuth |
| `switcher awake [on [2h\|18:30]\|off] [--display-sleep on\|off] [--lid on\|off] [--battery N]` | macOS: keep the Mac awake until turned off, for a while or until a time; let the screen sleep, run with the lid closed, stop on battery at N% |
| `switcher start` | Start Switcher in the background if it is not running |
| `switcher update [check\|install --yes]` | Show cached versions, check for a release or install it and confirm the restart |
| `switcher quit --yes` | Stop Switcher; routing stops until it starts again |
| `switcher autostart [on\|off]` | Linux: start Switcher at login (systemd user service and the tray) |
| `switcher tray` | Linux: the tray icon |
| `switcher open` | Open the dashboard |
| `switcher skill [install\|remove] [--on here\|host\|both]` | The skill that teaches AI agents to use Switcher, in `~/.agents/skills/switcher` and linked for Claude Code in `~/.claude/skills`. On a computer that uses a host it acts on both, or the one `--on` names; this computer's part needs no running Switcher |
| `switcher install-cli [--dir DIR]` | Put `switcher` on your PATH; another tool called `switcher` is left alone |

An `<account>` is its id, its email, `provider:email` when the same email has
accounts with several providers, the start of its id, or a unique part of its
email. `switcher help <command>` explains one command.

## Updating Switcher

`switcher update check --json` asks for the latest release. Before updating,
check `switcher desktop --json` for requests in flight. A restart cuts them off.

`switcher update install --yes` checks again and waits for Switcher to
report the expected version or a newer one. With `--json`, `from` is the
previous version and `current` is the running version. If already up to date,
the command returns `current`, `latest` and `update_available: false`.
A failed check or install exits nonzero, as does a restart the command
cannot confirm within 30 seconds. Use `switcher update` to check again.

## Codex setup

To connect, read `switcher setup --json`. The CLI requires
`codex_guarded_edits` for this view. Connecting and hand-back use routes
introduced in 1.2.0. The server rejects a different resolved profile for
setup and reports both paths. Start the server with the same `CODEX_HOME`
to connect that profile. An explicit directory must exist. A relative
path starts at the command's working directory. Without an override,
Codex uses `~/.codex`.

**Removal works even if setup status is unavailable.** For another profile,
use `CODEX_HOME=/path/to/profile switcher uninstall --json`. All four
removal forms lock the local profile, ignore `SWITCHER_URL`, refuse a remote
`--url` and need no running server. Success and refusal both return
`config_path` and the local `codex` read-back with only removal offers.
Edited Switcher lines can still prevent removal. Offline removal covers
only Codex. Full hand-back requires the server.

In the `codex` client's `configuration`, `offers` lists edits verified against the current
file and ownership record. The same list supplies the table's `offers:`
column and the dashboard buttons. Each offer gives its `action`, button
`label`, API `route`, CLI `command`, whether the file changes
(`file_changed`) and the predicted `outcome`. The outcome contains the
resulting configuration facts without another list of offers. Execution
checks again under lock. An intervening edit or an I/O failure can still
change the result. Read the returned `codex` status after a change.

| Request | Offered action | Command |
| --- | --- | --- |
| Connect, update an older entry or resume setup or update | `configure`, `update`, `resume` | `switcher setup codex --json` |
| Select Switcher again or resume that selection | `reselect` | `switcher setup codex --reselect --json` |
| Undo or clear an interrupted change | `restore` | `switcher setup codex --undo --json` |
| Remove a recognized entry without a record | `remove_legacy` | `switcher setup codex --remove-legacy --json` |

These commands need no `--yes`. Choose at most one flag. The separate
`switcher setup codex --test --json` spends quota on one route probe.
It does not edit the file or test the native CLI.

- `condition` describes the file at `scope`. `ownership` describes the record.
  `pending_operation` identifies an interrupted change. Use only `offers`
  to choose an action. In `stop_once` a later choice wins. Only undo is
  offered. **Clear interrupted change** leaves the file untouched.
  Reconnect only on explicit request.
- `refusal` explains a blocked edit, including an incompatible inline
  table or a result over 4 MiB. `invalid` means TOML failed to parse.
  `triple_quotes` includes the first matching `line`, even in a comment.
  `conflict` means Switcher cannot verify ownership or edit safely.
- `provider_known` means the file parsed and its selection is known.
  `provider_present` distinguishes an empty `provider` from a missing line.
  `table_present` identifies a Switcher table even without a `base_url`.
  `expected_url` is this listener's address. `outdated` marks an older
  entry that asks for Codex's own login.
- `handed_back` blocks connecting. During a transition `busy` has no offers.
  `switcher hand-back on --yes` removes Switcher's entry. `switcher hand-back off`
  reverses the recorded changes. If already off, `handback.already_off`
  is true and `steps` is empty. The route test is blocked while handed
  back or during a transition.
- `handback.codex_path` names the server's file. After hand-back on,
  `caller_codex.config_path` names the CLI's file and `still_selects_switcher`
  reports its selection. An `error` there means the check was inconclusive.
  The status command returns hand-back fields directly. A `damaged` record
  keeps accounts stopped. Only explicit `hand-back off` clears it, without
  reconnecting Codex. Read the login warning and any failed step's `offers`.
  `unverified` means the record lacks a profile path for a Codex change
  or a digest for a login. It blocks retry and keeps accounts stopped.
  `switcher status --json` reports the local flags `handback_damaged`
  and `handback_unverified`, even when paired with a host.
- Read the complete `notice` on success. It combines login warnings,
  the reconnect result and any setup offer. If it says Codex is signed
  out, sign in again or use `switcher setup codex`. If a concurrent
  login prevented cleanup, the error names the private copy Switcher
  kept. Preserve both files until you identify them. A `warning` means
  a step failed after hand-back turned off. An error with
  `handback.handed_back` true means accounts remain stopped.
- Moving or renaming the Codex folder during a hand-back command is
  unsupported. Switcher keeps accounts stopped when it detects a move
  during recovery, but some moves can go undetected.
- If Switcher is killed after moving `auth.json` aside and before
  deleting it, the Codex folder may contain a private (`0600`) copy
  named `.switcher-auth-*` or `auth.json.switcher-kept-*`. Codex ignores
  both. Delete leftover copies once Codex works.
- A recorded path must match exactly. If that directory is already missing
  when reversal starts, Switcher skips it. A 1.1.0 record has no path.
  Reversal leaves Codex's login and configuration alone. If a warning
  identifies a possible Switcher login, confirm its origin, quit Codex
  and delete `auth.json` only in that Codex folder. Avoid `codex logout`
  and `codex login` for cleanup because both attempt revocation. Sign in
  to Switcher again if Codex already refreshed the login. See
  [Codex recovery](details.md#codex-recovery).

See [how Switcher edits config.toml](details.md#how-switcher-edits-configtoml).

## For agents and scripts

- Every command takes `--json` (before or after the command) and then prints
  one JSON document on stdout. Commands that wait (`login`, `away on`) print
  one JSON object per line, one per event (`started`, `sign_in`), ending with
  a `done` event, or with the error document below if they fail.
- Exit codes: `0` ok, `1` failed, `2` usage error, `3` Switcher is not running.
  With `--json`, a failure also prints `{"error": "...", "code": "failed" | "usage" | "not_running"}`.
- Nothing prompts. Destructive or disruptive commands need `--yes`
  (`remove`, `disconnect`, `share revoke`, `away remove`, `desktop restart`,
  and `connect` while another host is in use).
- `connect` without `--code` pairs over Tailscale without a code when both
  computers belong to the same Tailscale user. When the host wants a code, it
  fails with `"needs_code": true` in the JSON answer.
  `add-key` refuses to wait on a terminal: pass `--key`, or pipe the key in.
- `--url` reaches a Switcher on another port; `SWITCHER_URL` does the same.
  The dashboard's device token is only ever sent to this Mac.
- Accounts in JSON have `id`, `provider`, `email`, `plan`, `active`,
  `claude_code` (Claude Code's own login uses it), `health`, `usage`
  (`label`, `used_percent`, `resets_at`) and, with a usage limit,
  `usage_limit` (the share kept) and `at_limit`; with an end date,
  `end_date` (YYYY-MM-DD) and `ending` (not over yet, so it is used first);
  for Codex, `paid_through` (Unix seconds) while that is ahead; with a
  prepaid balance, `credits`: `balance` (credits for Codex, money in
  `currency` for Claude), `unlimited`, `auto_reload` (absent when unknown),
  `reload_below`, `reload_to`, `expires_at` and `expiring` (the part that
  expires first), and for Claude `month_spent` and `month_limit` (this
  month's extra usage and its cap).
- `switcher skill install` gives agents the [skill](../internal/agentskill/SKILL.md)
  that explains all of this, including how to read requests such as "keep 10%
  on this account and switch automatically".

## Signing in over SSH

Provider sign-ins return to a page on `localhost`, the machine with the
browser. That still works when Switcher runs on another Mac:

1. `switcher login claude` prints a sign-in link. Open it in a browser on any
   device and sign in.
2. The browser ends on a page that cannot load, because nothing listens on
   that device's `localhost`. Copy its address, which starts with
   `http://localhost:54545/callback?code=...`.
3. Paste it into the waiting command, or run
   `switcher login finish '<address>'`. Switcher delivers it to its own
   callback on its Mac and adds the account.

An agent runs `switcher login claude --no-wait --json`, shows the user the
`url` it prints, and passes the address the user pastes back to
`switcher login finish '<address>' --json`, which prints the new account.

Grok and GitHub Copilot use a device code instead: open the printed page and
enter the code. OpenCode Go takes an API key: `switcher add-key opencode`.
If the provider's own CLI is already signed in on that Mac,
`switcher login import claude` adopts it.

Forwarding the callback port also works when the device with the browser does
not run Switcher itself: `ssh -L 54545:127.0.0.1:54545 other-mac` for Claude
(Codex uses 1455, Antigravity 51121, Gemini 51122).

## Setting up a Mac over SSH

```sh
ssh you@other-mac
curl -fsSL https://raw.githubusercontent.com/esk3labs/Switcher/main/install.sh | sh

# Use your main Mac's accounts: no sign-ins needed on this Mac.
switcher connect studio.local --code K7QF-M2XP-9WDH    # code from: switcher share code

# Or, with this Mac on your tailnet (switcher away on, or the Tailscale app):
switcher discover
switcher connect switcher-studio.tail1234.ts.net  # your own device: no code

# Or give this Mac its own accounts.
switcher login claude
switcher setup codex
```

Switcher starts in the logged-in user's desktop session when there is one.
Without one, `switcher start` runs the server on its own; Claude Code login
switching then needs the user to be logged in, because the login lives in the
Keychain.
