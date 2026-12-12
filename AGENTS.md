# Project guidance

## Versioning

Bump `VERSION` without being asked when committing a user-facing change (a
feature or a fix a user would notice) to main: after the change, raise it to
the next release number in its own commit, "Release vX.Y.0: <what changed>".
Bump once per release, not per commit: while `VERSION` is ahead of the newest
`v*` tag, later changes ship under that number. Build-time version strings
and the app bundle versions come from `VERSION` and the tag, so nothing else
is edited. Internal work (tests, docs, refactors), local installs and test
builds keep the current version; never invent preview versions.

Release numbers after v1.1.0 raise the middle number by one, with the last
number at 0: v1.1.0, then v1.11.0, v1.12.0, v1.13.0 and so on. Do not use
v1.2.0 or patch releases such as v1.1.1. Confirm the number with the user
right before tagging.

## Runtime and reference material

Keep active Claude Desktop and CLI sessions intact during development. Use
temporary profiles, mock credentials and isolated upstreams for verification.
Restart or reconfigure the user's running applications only when requested.

Before changing Desktop routing, native credential ownership, or setup, read
`docs/README.md` and the relevant linked contract. The pinned reference projects
and local clone paths are documented in `docs/desktop-reference-map.md`.

## Agents come first: the command line and the skill

AI agents use Switcher through the `switcher` command and learn it from the
skill, `internal/agentskill/SKILL.md`, which Switcher installs for them and
updates with every release. Whenever a feature is added, changed or
removed, in the same change:

- Give it a `switcher` command (or change or remove the command), with
  `--json` output that carries every field the app shows, and a test in
  `internal/cli`.
- Teach it in the skill: the command, what its JSON fields mean, how to
  turn what a user says into it, and whether it needs `--yes` (anything
  the user cannot undo, or that interrupts their work).
- List it in `docs/cli.md`.

What agents must not do (the dashboard password, network access) stays in
the app; say so in the skill. `internal/cli/coverage_test.go` fails when a
server route has no command and no reason in `notForAgents`, or when a
command or setting is missing from the skill or `docs/cli.md`. Keep it
passing by covering the feature, never by widening the list without a
reason. After the change, try the commands against a test Switcher the way
an agent would: read the skill, then do what a user asks.

## The phone keeps up too

The phone page (`web/phone.js`, `web/phone-views.js`, served and filtered by
`internal/phone/handler.go`) is how the user sees and drives Switcher away
from the computer. In the same change as any feature:

- Show it on the phone if it is about the accounts, their usage, credits,
  limits or forecast, or the computers' load, and make the everyday actions
  work there (switch, refresh, banked reset, inactive, usage limit). Pass on
  only the fields the page draws, and test the route in `internal/phone`
  and the view in `web/phone-views_test.mjs` or `web/phone_test.mjs`.
- Leave setup, sign-in, security, sharing and the app's own settings on the
  computer, with the reason written in `internal/phone/coverage_test.go`.

That test fails when the server gains a route, a `/api/state` key or an
account field that neither reaches the phone nor is left out with a reason.
Keep it passing by bringing the feature to the phone, never by listing it
away without a reason. Look at the phone page at a phone's width before
calling the change done.

## This fork's releases

This is a fork of 00xmario/Switcher. Updates, install.sh and the Tailscale
add-on come from this fork's releases (`internal/fork`), signed with the
fork's key. In this fork the Versioning section above applies to
`FORK_VERSION`, not `VERSION`: `VERSION` is upstream's and is changed only by
upstream syncs.

The fork numbers its releases on its own, X.Y.Z in `FORK_VERSION` from
1.0.0, tagged `fork-vX.Y.Z` (the repository also holds upstream's `vX.Y.Z`
tags). A minor release (1.1.0, 1.2.0) adds or changes the fork's own
features; a patch release (1.0.1, 1.0.2) brings in an upstream sync. With a
user-facing fork change, raise `FORK_VERSION` to the next minor number in its
own commit, "Release fork vX.Y.0: <what changed>", once per release: while
`FORK_VERSION` is ahead of the newest `fork-v*` tag, later changes ship under
that number. Never raise it for a sync; the Fork release workflow does.

Merging an upstream sync into main (a merge, not a rebase) releases it as a
patch through the Fork release workflow (`build/fork-release.sh`), which
commits the raised `FORK_VERSION` to main and tags it. Fork-only changes ship
when that workflow is run by hand, as a patch or a minor release; confirm the
number with the user first. Every release's notes name the upstream
`VERSION` and commit it is built on. `internal/fork`'s tests fail if a sync
brings back an upstream release address or a build that takes `VERSION`.
