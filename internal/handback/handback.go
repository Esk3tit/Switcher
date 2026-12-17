// Package handback hands every tool Switcher set up back to its provider, for
// example before Switcher is removed, and sets Switcher up again afterwards.
//
// Handing back undoes what Switcher's setup changed: Codex's provider entry,
// Claude Desktop's relay settings, sharing with other Switchers and the use
// of a paired host. Each tool is left with a login of its own: Claude Code
// and Codex keep theirs, and one that has none gets the account selected in
// Switcher. From then on Switcher stops using its accounts entirely (no
// proxying, no token refresh, no usage polls), because a login rotated by
// two owners signs one of them out.
//
// The record of what was undone lives in handback.json, so turning hand-back
// off redoes exactly that, also after a restart.
package handback

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"switcher/internal/codexcfg"
	"switcher/internal/config"
	"switcher/internal/desktoprelay"
	"switcher/internal/store"
)

// Codex is Switcher's Codex setup, codexcfg in production.
type Codex interface {
	Profile() (string, error)
	Check() codexcfg.Status
	// Recover is Check once an interrupted change is over, for undoing the
	// setup next. Only the record of an entry that is gone changes.
	Recover() (codexcfg.Outcome, error)
	Install() error
	Uninstall() error
	UninstallLegacy() error
	ReadLogin() (codexcfg.Login, error)
	WriteLogin(codexcfg.AuthTokens) (string, error)
	RemoveLoginIfUnchanged(written string) error
	// HasRun reports whether Codex has run here: its directory exists.
	HasRun() bool
}

// Desktop is the Claude Desktop relay's settings setup.
type Desktop interface {
	SetupStatus() desktoprelay.SetupStatus
	Configure(context.Context) error
	Restore(context.Context) error
	SetPassthrough(bool)
}

// Toggle is an on/off choice owned elsewhere: sharing this Switcher, or
// using a paired host.
type Toggle interface {
	On() bool
	Set(bool) error
}

// ClaudeCode is Claude Code's native login as Switcher manages it.
type ClaudeCode interface {
	// LoggedIn reports whether Claude Code has a login, and whether Switcher
	// can see its store at all.
	LoggedIn() (loggedIn, available bool)
	// UseSelected writes the account selected in Switcher as Claude Code's
	// login and returns its email; "" when no account is selected.
	UseSelected(context.Context) (string, error)
}

// Accounts are Switcher's own accounts.
type Accounts interface {
	// SelectedCodex returns the selected Codex account with a current token.
	SelectedCodex(context.Context) (store.Account, bool, error)
	Get(id string) (store.Account, error)
	AdoptToken(id string, token store.Token) error
	// SetHandedBack stops or resumes every use of the accounts.
	SetHandedBack(bool)
}

// Deps are the tools and settings hand-back acts on. Nil ones are skipped.
type Deps struct {
	Codex   Codex
	Desktop Desktop
	Sharing Toggle // hosting other Switchers
	UseHost Toggle // using a paired host; nil or off when not paired
	// Paired says a host is paired, in use or not. A paired computer does
	// not share: that would pass accounts around in a loop.
	Paired     func() bool
	ClaudeCode ClaudeCode
	Accounts   Accounts
	Now        func() time.Time
}

// Step is the outcome for one tool, for the UI.
type Step struct {
	Tool    string           `json:"tool"`
	Outcome string           `json:"outcome"` // done, unchanged, skipped, failed
	Message string           `json:"message"`
	Offers  []codexcfg.Offer `json:"offers,omitempty"`
}

// Status is what the UIs show.
type Status struct {
	HandedBack bool      `json:"handed_back"`
	Since      time.Time `json:"since,omitempty"`
	CodexPath  string    `json:"codex_path,omitempty"`
	Damaged    bool      `json:"damaged,omitempty"`
	// Handing back again finishes an incomplete transition.
	Incomplete bool   `json:"incomplete,omitempty"`
	AlreadyOff bool   `json:"already_off,omitempty"`
	Steps      []Step `json:"steps"`
}

// record is handback.json: what was undone, so it can be redone.
type record struct {
	Phase     string    `json:"phase"` // handing_back, handed_back
	Since     time.Time `json:"since"`
	CodexPath string    `json:"codex_path,omitempty"`
	// CodexConfig is "tracked" or "legacy" for an entry to reconnect.
	CodexConfig string `json:"codex_config,omitempty"`
	// CodexLogin is the Switcher account written as Codex's login, and the
	// digest of the auth.json written for it.
	CodexLogin       string `json:"codex_login,omitempty"`
	CodexLoginDigest string `json:"codex_login_digest,omitempty"`
	Desktop          bool   `json:"desktop,omitempty"`
	Sharing          bool   `json:"sharing,omitempty"`
	UseHost          bool   `json:"use_host,omitempty"`
}

// ErrBusy is returned while another hand-back or setup runs.
var ErrBusy = errors.New("Switcher is busy")

// errLoginKept: asked for a login, Claude Code turned out to have one.
var errLoginKept = errors.New("Claude Code keeps its login")

// Manager owns the hand-back state.
type Manager struct {
	path     string
	deps     Deps
	mu       sync.Mutex
	changing bool
	active   int // checks and edits that started before the transition
	drained  chan struct{}
	rec      *record
	last     []Step
	lastPath string
}

// New loads handback.json in dir. A Switcher that was handed back, or
// stopped halfway through, stays off its accounts from the first request.
func New(dir string, deps Deps) *Manager {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	m := &Manager{path: filepath.Join(dir, "handback.json"), deps: deps}
	var rec record
	raw, err := os.ReadFile(m.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil || json.Unmarshal(raw, &rec) != nil || (rec.Phase != "handing_back" && rec.Phase != "handed_back"):
		// Never act on partially decoded fields.
		m.rec = &record{Phase: "damaged"}
	default:
		m.rec = &rec
	}
	m.apply(m.rec != nil)
	return m
}

func (m *Manager) apply(on bool) {
	if m.deps.Accounts != nil {
		m.deps.Accounts.SetHandedBack(on)
	}
	if m.deps.Desktop != nil {
		m.deps.Desktop.SetPassthrough(on)
	}
}

// WithStableSetup serializes external config checks and edits with both
// hand-back transitions. The manager's own reversal runs inside a transition.
func (m *Manager) WithStableSetup(fn func()) bool {
	m.mu.Lock()
	if m.changing {
		m.mu.Unlock()
		return false
	}
	m.active++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.active--
		if m.active == 0 && m.drained != nil {
			close(m.drained)
			m.drained = nil
		}
		m.mu.Unlock()
	}()
	fn()
	return true
}

// Stop admitting new checks and edits before waiting for current ones.
// A second transition still gets ErrBusy immediately.
func (m *Manager) beginTransition(ctx context.Context) error {
	m.mu.Lock()
	if m.changing {
		m.mu.Unlock()
		return fmt.Errorf("%w handing back or setting up", ErrBusy)
	}
	m.changing = true
	if m.active == 0 {
		m.mu.Unlock()
		return nil
	}
	drained := make(chan struct{})
	m.drained = drained
	m.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case <-drained:
		return nil
	case <-wait.Done():
		m.endTransition()
		return fmt.Errorf("%w: Codex setup did not finish in time (%w)", ErrBusy, wait.Err())
	}
}

func (m *Manager) endTransition() {
	m.mu.Lock()
	m.changing = false
	m.drained = nil
	m.mu.Unlock()
}

// Settle keeps a handed-back Switcher off sharing and its paired host.
// Older releases let either be turned back on while handed back, which left
// the menu saying both at once; each is turned off again and recorded, so
// setting up again turns it back on.
func (m *Manager) Settle() error {
	if err := m.beginTransition(context.Background()); err != nil {
		return err
	}
	defer m.endTransition()
	m.mu.Lock()
	cur := m.rec
	m.mu.Unlock()
	if cur == nil || cur.Phase != "handed_back" {
		return nil
	}
	rec := *cur
	var toggles []Toggle
	var steps []Step
	if s := m.deps.Sharing; s != nil && s.On() {
		rec.Sharing = true
		toggles = append(toggles, s)
		steps = append(steps, Step{Tool: "sharing", Outcome: "done", Message: "Sharing was on while handed back; it is off again until Switcher is set up again."})
	}
	if h := m.deps.UseHost; h != nil && h.On() {
		rec.UseHost = true
		toggles = append(toggles, h)
		steps = append(steps, Step{Tool: "host", Outcome: "done", Message: "The paired host was in use while handed back; it is not used again until Switcher is set up again."})
	}
	if len(toggles) == 0 {
		return nil
	}
	// Recorded first: a Switcher that stops halfway still turns them back
	// on when set up again.
	if err := m.save(&rec); err != nil {
		return err
	}
	m.mu.Lock()
	m.rec = &rec
	m.last = append(m.last, steps...)
	m.mu.Unlock()
	var errs []error
	for _, t := range toggles {
		errs = append(errs, t.Set(false))
	}
	return errors.Join(errs...)
}

// HandedBack reports whether the tools are handed back, fully or halfway.
func (m *Manager) HandedBack() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rec != nil
}

// Status reports the state and the last action's steps.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Status{Steps: append([]Step{}, m.last...), CodexPath: m.lastPath}
	if m.rec != nil {
		s.HandedBack, s.Since, s.Incomplete = true, m.rec.Since, m.rec.Phase == "handing_back"
		s.Damaged = m.rec.Phase == "damaged"
		s.CodexPath = m.rec.CodexPath
	}
	return s
}

func (m *Manager) save(rec *record) error {
	if rec == nil {
		if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.path), 0o700); err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}

const loginWarning = "Codex may still hold a Switcher account's login."

// checkProfile runs before changing anything on recovery or reversal. Older
// records lack a path and refer to the profile of this running Switcher.
func (m *Manager) checkProfile(rec *record) (skip string, err error) {
	var current string
	var resolveErr error
	if m.deps.Codex != nil {
		current, resolveErr = m.deps.Codex.Profile()
	} else {
		resolveErr = errors.New("Codex profile unavailable")
	}
	bound := rec.CodexConfig != "" || rec.CodexLogin != ""
	if rec.CodexPath != "" {
		dir := filepath.Dir(rec.CodexPath)
		if _, e := os.Lstat(dir); errors.Is(e, os.ErrNotExist) {
			msg := "The recorded Codex directory is gone. Codex was skipped."
			if rec.CodexLogin != "" {
				msg += " " + loginWarning
			}
			return msg, nil
		}
		recorded, e := config.ResolveCodexConfigPath(func(string) string { return dir })
		if e != nil {
			return "", fmt.Errorf("could not check recorded Codex profile %q: %w", rec.CodexPath, e)
		}
		if bound && resolveErr == nil && current != recorded {
			return "", fmt.Errorf("Switcher stays handed back. The record names %q and this Switcher manages %q", rec.CodexPath, current)
		}
	}
	if resolveErr != nil {
		if bound {
			return "", fmt.Errorf("Switcher stays handed back. Codex was not checked: %w", resolveErr)
		}
		return "Codex was not checked: " + resolveErr.Error(), nil
	}
	if rec.CodexPath == "" || (!bound && rec.Phase == "handing_back") {
		rec.CodexPath = current
	}
	return "", nil
}

// The record's removal is the durable decision to resume. Neither a
// reversal nor a rollback may reconnect Codex before it succeeds.
func (m *Manager) resume() error {
	if err := m.save(nil); err != nil {
		return fmt.Errorf("could not clear the hand-back record: %w", err)
	}
	m.mu.Lock()
	m.rec = nil
	m.mu.Unlock()
	m.apply(false)
	return nil
}

func (m *Manager) finish(path string, steps []Step) Status {
	m.mu.Lock()
	m.lastPath, m.last = path, steps
	m.mu.Unlock()
	return m.Status()
}

func (m *Manager) reconnect() (Step, error) {
	c := m.deps.Codex
	if err := c.Install(); err != nil {
		status := c.Check()
		msg := "Codex was not reconnected. " + codexcfg.Explain(err, status.Outcome)
		return Step{Tool: "codex", Outcome: "failed", Message: msg, Offers: status.Offers}, errors.New(msg)
	}
	return Step{Tool: "codex", Outcome: "done", Message: codexcfg.Selection(c.Check().Outcome)}, nil
}

func (m *Manager) reclaim(rec *record) (bool, bool, error) {
	if rec.CodexLogin == "" {
		return false, false, nil
	}
	if m.deps.Accounts == nil || m.deps.Codex == nil {
		return false, false, errors.New("the recorded login could not be checked")
	}
	took, adopted, err := m.takeBackCodexLogin(rec.CodexLogin, rec.CodexLoginDigest)
	if err == nil {
		rec.CodexLogin, rec.CodexLoginDigest = "", ""
	}
	return took, adopted, err
}

// HandBack checkpoints each change before making it. A retry continues
// the incomplete record without first reconnecting any of the tools.
func (m *Manager) HandBack(ctx context.Context) (Status, error) {
	if err := m.beginTransition(ctx); err != nil {
		return m.Status(), err
	}
	defer m.endTransition()
	m.mu.Lock()
	prev := m.rec
	m.mu.Unlock()
	rec := record{Phase: "handing_back", Since: m.deps.Now().UTC()}
	if prev != nil {
		switch prev.Phase {
		case "damaged":
			return m.Status(), errors.New("The hand-back record could not be read. Switcher stays handed back.")
		case "handed_back":
			return m.Status(), nil
		}
		rec = *prev
	}
	skip, err := m.checkProfile(&rec)
	if err != nil {
		return m.Status(), err
	}
	var steps []Step
	note := func(tool, outcome, message string) {
		steps = append(steps, Step{Tool: tool, Outcome: outcome, Message: message})
	}
	checkpoint := func() error {
		if err := m.save(&rec); err != nil {
			return fmt.Errorf("could not save the hand-back: %w", err)
		}
		return nil
	}
	if prev != nil && skip == "" {
		if _, _, err := m.reclaim(&rec); err != nil {
			return m.Status(), fmt.Errorf("could not take back the Codex login: %w", err)
		}
	}
	if err := checkpoint(); err != nil {
		return m.Status(), err
	}
	var undo []func() error
	if prev != nil {
		// Restore carried changes only if this attempt rolls back.
		if d := m.deps.Desktop; rec.Desktop && d != nil {
			undo = append(undo, func() error { return d.Configure(context.Background()) })
		}
		if s := m.deps.Sharing; rec.Sharing && s != nil {
			undo = append(undo, func() error { return s.Set(true) })
		}
		if h := m.deps.UseHost; rec.UseHost && h != nil {
			undo = append(undo, func() error { return h.Set(true) })
		}
		// The record and transition remain in force. Preparing the login
		// needs temporary access to Switcher's accounts.
		m.apply(false)
	}
	fail := func(tool string, cause error) (Status, error) {
		m.apply(true)
		note(tool, "failed", cause.Error())
		var rollback error
		if skip == "" {
			_, _, rollback = m.reclaim(&rec)
		}
		if rollback == nil {
			for i := len(undo) - 1; i >= 0; i-- {
				rollback = errors.Join(rollback, undo[i]())
			}
		}
		if rollback == nil {
			rollback = m.resume()
		}
		if rollback != nil {
			rec.Phase = "handing_back"
			rollback = errors.Join(rollback, m.save(&rec))
			m.mu.Lock()
			m.rec = &rec
			m.mu.Unlock()
			return m.finish(rec.CodexPath, steps), fmt.Errorf("%s: %w; rollback failed (%v), so Switcher stays handed back", tool, cause, rollback)
		}
		if rec.CodexConfig != "" && skip == "" {
			result, reinstallErr := m.reconnect()
			replaced := false
			for i, step := range steps {
				if step.Tool == "codex" && step.Outcome != "failed" {
					steps[i] = result
					replaced = true
				}
			}
			if !replaced {
				steps = append(steps, result)
			}
			if reinstallErr != nil {
				return m.finish(rec.CodexPath, steps), fmt.Errorf("%s: %w. Hand-back is off. %v", tool, cause, reinstallErr)
			}
		}
		return m.finish(rec.CodexPath, steps), &notHandedBack{tool: tool, err: cause}
	}

	// Logins first: they need Switcher's accounts, which it stops using as
	// soon as the tools have logins of their own.
	if c := m.deps.ClaudeCode; c != nil {
		loggedIn, available := c.LoggedIn()
		switch {
		case !available:
			note("claude-code", "skipped", "Switcher has not managed Claude Code's login here; Claude Code keeps whatever login it has.")
		case loggedIn:
			note("claude-code", "unchanged", "Claude Code keeps its current login and refreshes it itself from now on.")
		default:
			email, err := c.UseSelected(ctx)
			switch {
			case errors.Is(err, errLoginKept):
				note("claude-code", "unchanged", "Claude Code keeps its current login and refreshes it itself from now on.")
			case err != nil:
				return fail("claude-code", fmt.Errorf("could not give Claude Code a login: %w", err))
			case email == "":
				note("claude-code", "skipped", "Claude Code has no login and no Claude account is selected in Switcher; run /login in Claude Code.")
			default:
				note("claude-code", "done", "Claude Code is now logged in as "+email+" and refreshes that login itself.")
			}
		}
	}
	if skip != "" {
		note("codex", "skipped", skip)
	} else {
		if err := m.handBackCodex(ctx, &rec, checkpoint, note); err != nil {
			return fail("codex", err)
		}
	}
	m.apply(true)

	if d := m.deps.Desktop; d != nil {
		setup := d.SetupStatus()
		switch {
		case setup.Configured || setup.Condition == "pending":
			// A restore that stopped halfway leaves Desktop's own setup
			// pending; restoring again finishes it.
			rec.Desktop = true
			if err := checkpoint(); err != nil {
				return fail("switcher", err)
			}
			if err := d.Restore(ctx); err != nil {
				return fail("claude-desktop", err)
			}
			if prev == nil || !prev.Desktop {
				undo = append(undo, func() error { return d.Configure(context.Background()) })
			}
			note("claude-desktop", "done", "Claude Desktop's settings are restored. Until you restart Desktop it keeps running through Switcher, on its own login.")
		case setup.Condition == "unavailable":
			note("claude-desktop", "skipped", "Claude Desktop routing is unavailable here.")
		default:
			note("claude-desktop", "unchanged", "Claude Desktop was not routed through Switcher.")
		}
	}
	if s := m.deps.Sharing; s != nil && s.On() {
		rec.Sharing = true
		if err := checkpoint(); err != nil {
			return fail("switcher", err)
		}
		if err := s.Set(false); err != nil {
			return fail("sharing", err)
		}
		if prev == nil || !prev.Sharing {
			undo = append(undo, func() error { return s.Set(true) })
		}
		note("sharing", "done", "Sharing is off. Switchers that used this one can work without it.")
	}
	if h := m.deps.UseHost; h != nil && h.On() {
		rec.UseHost = true
		if err := checkpoint(); err != nil {
			return fail("switcher", err)
		}
		if err := h.Set(false); err != nil {
			return fail("host", err)
		}
		if prev == nil || !prev.UseHost {
			undo = append(undo, func() error { return h.Set(true) })
		}
		note("host", "done", "This Switcher no longer uses its paired host; the pairing stays.")
	}

	rec.Phase = "handed_back"
	if err := checkpoint(); err != nil {
		return fail("switcher", err)
	}
	note("switcher", "done", "Switcher no longer uses its accounts: nothing is routed, refreshed or switched until you set it up again.")
	m.mu.Lock()
	m.rec, m.last = &rec, steps
	m.mu.Unlock()
	return m.Status(), nil
}

func (m *Manager) handBackCodex(ctx context.Context, rec *record, checkpoint func() error, note func(tool, outcome, message string)) error {
	c := m.deps.Codex
	// A stopped undo is finished as one, so setting Switcher up again does
	// not bring the entry back.
	undoing := c.Check().PendingOperation == "restore"
	status, err := c.Recover()
	if err != nil {
		return codexConfigError(err, c.Check().Outcome)
	}
	// Only a Codex that used Switcher is pointed at it again afterwards; an
	// entry the user had switched away from is just removed.
	inUse := !undoing && (status.Condition == "ready" || status.Condition == "misconfigured")
	uninstall := func(kind string, run func() error) error {
		before := rec.CodexConfig
		if inUse {
			rec.CodexConfig = kind
			if err := checkpoint(); err != nil {
				rec.CodexConfig = before
				return err
			}
		}
		if err := run(); err != nil {
			rec.CodexConfig = before
			return codexConfigError(err, c.Check().Outcome)
		}
		return nil
	}
	switch {
	case status.Ownership == "tracked":
		if err := uninstall("tracked", c.Uninstall); err != nil {
			return err
		}
		note("codex", "done", "Switcher's entry is gone. "+codexcfg.Selection(c.Check().Outcome))
	case status.Ownership == "legacy_candidate":
		if err := uninstall("legacy", c.UninstallLegacy); err != nil {
			return err
		}
		note("codex", "done", "The older Switcher entry is gone. "+codexcfg.Selection(c.Check().Outcome))
	case status.Condition == "triple_quotes":
		return codexConfigError(&codexcfg.TripleQuotesError{Line: status.Line}, status)
	case status.Condition == "invalid":
		return codexConfigError(codexcfg.ErrInvalidConfig, status)
	case status.Condition == "conflict":
		return codexConfigError(codexcfg.ErrConfigConflict, status)
	case undoing:
		note("codex", "done", "Switcher's entry is gone. "+codexcfg.Selection(status))
	case status.Provider == "switcher":
		note("codex", "unchanged", codexcfg.Selection(status))
	case rec.CodexConfig != "":
		note("codex", "unchanged", "Codex was not using Switcher. "+codexcfg.Selection(status))
	default:
		note("codex", "unchanged", strings.TrimSpace("Codex was not set up to use Switcher. "+codexcfg.Selection(status)))
	}

	login, err := c.ReadLogin()
	if err != nil {
		return fmt.Errorf("could not read Codex's login: %w", err)
	}
	switch {
	case login.Present && login.Store != "file":
		note("codex-login", "unchanged", "Codex keeps its login in the system keyring; Switcher leaves it alone.")
		return nil
	case login.Present:
		note("codex-login", "unchanged", "Codex keeps its own login.")
		return nil
	case m.deps.Accounts == nil:
		note("codex-login", "skipped", "Codex has no login; run codex login.")
		return nil
	case !c.HasRun():
		// A login nobody uses would only rotate alongside Switcher's copy
		// once Codex is installed.
		note("codex-login", "skipped", "Codex has not run on this computer, so it gets no login; run codex login if you install it.")
		return nil
	}
	account, ok, err := m.deps.Accounts.SelectedCodex(ctx)
	if err != nil {
		return fmt.Errorf("could not prepare the selected Codex account: %w", err)
	}
	if !ok {
		note("codex-login", "skipped", "Codex has no login and no Codex account is selected in Switcher; run codex login.")
		return nil
	}
	rec.CodexLogin = account.ID
	if err := checkpoint(); err != nil {
		return err
	}
	written, err := c.WriteLogin(codexcfg.AuthTokens{IDToken: account.Token.IDToken, AccessToken: account.Token.AccessToken,
		RefreshToken: account.Token.RefreshToken, AccountID: account.Token.AccountID})
	if errors.Is(err, codexcfg.ErrNoCodex) {
		rec.CodexLogin = ""
		note("codex-login", "skipped", "Codex has not run on this computer, so it gets no login; run codex login if you install it.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not give Codex a login: %w", err)
	}
	rec.CodexLoginDigest = written
	if err := checkpoint(); err != nil {
		return err
	}
	note("codex-login", "done", "Codex is now logged in as "+account.Email+" and refreshes that login itself.")
	return nil
}

// notHandedBack is a failed hand-back: the tool, what went wrong, and that
// nothing was handed back.
type notHandedBack struct {
	tool string
	err  error
}

func (e *notHandedBack) Error() string {
	return e.tool + ": " + strings.TrimSuffix(e.err.Error(), ".") + "; nothing was handed back"
}

func (e *notHandedBack) Unwrap() error { return e.err }

// codexConfigError is a refused Codex change in the words the server uses
// too (codexcfg.Explain): what happened, its cause, and what config.toml
// selects as read back. The error itself stays wrapped.
func codexConfigError(err error, status codexcfg.Outcome) error {
	return &codexError{err, status}
}

type codexError struct {
	err    error
	status codexcfg.Outcome
}

func (e *codexError) Error() string { return codexcfg.Explain(e.err, e.status) }

func (e *codexError) Unwrap() error { return e.err }

// SetUp redoes what the hand-back undid and lets Switcher use its accounts
// again. A step that fails is reported; the rest still run, and that tool
// can be set up again from its own settings.
func (m *Manager) SetUp(ctx context.Context) (Status, error) {
	if err := m.beginTransition(ctx); err != nil {
		return m.Status(), err
	}
	defer m.endTransition()
	m.mu.Lock()
	if m.rec == nil {
		m.last = nil
		m.lastPath = ""
		m.mu.Unlock()
		return Status{AlreadyOff: true, Steps: []Step{}}, nil
	}
	rec := *m.rec
	m.mu.Unlock()

	var steps []Step
	var failed []string
	note := func(tool, outcome, message string) {
		steps = append(steps, Step{Tool: tool, Outcome: outcome, Message: message})
	}
	failure := func(tool, message string, err error) {
		note(tool, "failed", message+": "+err.Error())
		failed = append(failed, message+": "+err.Error())
	}

	if rec.Phase == "damaged" {
		if err := m.resume(); err != nil {
			return m.Status(), err
		}
		note("switcher", "done", "The hand-back record could not be read and was cleared. Codex was not reconnected. "+loginWarning)
		return m.finish("", steps), nil
	}
	skip, err := m.checkProfile(&rec)
	if err != nil {
		return m.Status(), err
	}
	// A login handed to Codex must go back to Switcher, with any refreshed
	// tokens, before the accounts can resume.
	if skip != "" {
		note("codex", "skipped", skip)
	} else if rec.CodexLogin != "" {
		took, adopted, err := m.reclaim(&rec)
		if err != nil {
			note("codex-login", "failed", "Could not take back the login Codex was given: "+err.Error())
			return m.finish(rec.CodexPath, steps), fmt.Errorf("could not take back the login Codex was given: %w. Switcher stays handed back.", err)
		}
		if took {
			message := "Switcher took back the login it gave Codex"
			if adopted {
				message += ", with the tokens Codex refreshed meanwhile"
			}
			message += "."
			if rec.CodexConfig == "" {
				message += " Codex has no login again, as before the hand-back; run codex login to give it one."
			}
			note("codex-login", "done", message+" Restart Codex if it is running, so it lets go of that login.")
		}
	}
	if err := m.resume(); err != nil {
		return m.finish(rec.CodexPath, steps), err
	}
	if rec.UseHost && m.deps.UseHost != nil {
		if err := m.deps.UseHost.Set(true); err != nil {
			failure("host", "Could not use the paired host again", err)
		} else {
			note("host", "done", "This Switcher uses its paired host again.")
		}
	}
	paired := m.deps.Paired != nil && m.deps.Paired()
	if rec.Sharing && m.deps.Sharing != nil && paired {
		// Paired with a host since sharing was handed back, as an older
		// release allowed: sharing would loop accounts between them.
		note("sharing", "skipped", "Sharing stays off: this computer uses another Switcher's accounts, and one that does cannot share.")
	} else if rec.Sharing && m.deps.Sharing != nil {
		if err := m.deps.Sharing.Set(true); err != nil {
			failure("sharing", "Could not turn sharing back on", err)
		} else {
			note("sharing", "done", "Sharing is on again.")
		}
	}
	if d := m.deps.Desktop; rec.Desktop && d != nil {
		// A restore that stopped halfway has to finish before Desktop can be
		// connected again.
		var err error
		if d.SetupStatus().Condition == "pending" {
			err = d.Restore(ctx)
		}
		if err == nil {
			err = d.Configure(ctx)
		}
		if err != nil {
			failure("claude-desktop", "Could not connect Claude Desktop again", err)
		} else {
			note("claude-desktop", "done", "Claude Desktop is connected again; restart it when your work is done.")
		}
	}
	note("switcher", "done", "Switcher uses its accounts again.")
	if c := m.deps.ClaudeCode; c != nil {
		note("claude-code", "done", "Switcher manages Claude Code's account again; switch accounts as before.")
	}
	if rec.CodexConfig != "" && skip == "" {
		result, err := m.reconnect()
		steps = append(steps, result)
		if err != nil {
			failed = append(failed, err.Error())
		}
	}
	status := m.finish(rec.CodexPath, steps)
	if len(failed) > 0 {
		return status, errors.New("Hand-back is off. " + strings.Join(failed, " "))
	}
	return status, nil
}

// takeBackCodexLogin takes back the login hand-back gave Codex. Only a file
// that holds nothing but that account's ChatGPT login goes: Switcher adopts
// its tokens if Codex refreshed them, then removes it. Any other login is
// Codex's own and stays, and Switcher keeps its own tokens, so neither has
// two owners.
func (m *Manager) takeBackCodexLogin(id, written string) (took, adopted bool, err error) {
	c := m.deps.Codex
	login, err := c.ReadLogin()
	if err != nil {
		return false, false, err
	}
	tokens, _, ok := login.Tokens()
	if !ok || login.APIKey {
		return false, false, nil
	}
	account, err := m.deps.Accounts.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		return false, false, nil // removed from Switcher meanwhile: the login is Codex's alone
	}
	if err != nil {
		return false, false, err
	}
	if account.Token.AccountID == "" {
		// Without an account id only the file as written, or one still
		// holding the account's own refresh token, is known to be Switcher's.
		if login.Digest() != written && tokens.RefreshToken != account.Token.RefreshToken {
			return false, false, nil
		}
		return true, false, m.removeCodexLogin(login.Digest())
	}
	// Team seats share an account id; the email tells them apart.
	if tokens.AccountID != account.Token.AccountID || !sameEmail(tokens.IDToken, account.Email) {
		return false, false, nil
	}
	if tokens.RefreshToken != account.Token.RefreshToken {
		token := account.Token
		token.IDToken, token.AccessToken, token.RefreshToken = tokens.IDToken, tokens.AccessToken, tokens.RefreshToken
		token.ExpiresAt = jwtClaimsOf(tokens.AccessToken).Exp
		if err := m.deps.Accounts.AdoptToken(id, token); err != nil {
			return false, false, err
		}
		adopted = true
	}
	return true, adopted, m.removeCodexLogin(login.Digest())
}

// removeCodexLogin removes auth.json while it is still the file as read. One
// Codex rewrote since is newer still: that is an error, so Switcher stays
// handed back and the next set-up takes the newer tokens.
func (m *Manager) removeCodexLogin(read string) error {
	if err := m.deps.Codex.RemoveLoginIfUnchanged(read); err != nil {
		return err
	}
	if login, err := m.deps.Codex.ReadLogin(); err != nil || login.Digest() != "" {
		return errors.New("Codex changed its login meanwhile; set Switcher up again to take the newer one")
	}
	return nil
}

// sameEmail reports whether an id token belongs to email. A token or account
// without an email cannot tell, and does not refuse.
func sameEmail(idToken, email string) bool {
	claim := jwtClaimsOf(idToken).Email
	return claim == "" || email == "" || strings.EqualFold(claim, email)
}

type jwtClaims struct {
	Exp   int64  `json:"exp"`
	Email string `json:"email"`
}

// jwtClaimsOf reads a JWT's claims without verifying it: the token came from
// Codex's own store, and the claims only decide when Switcher refreshes it
// and whose it is. A zero exp means unknown, and the first rejection
// refreshes it.
func jwtClaimsOf(token string) jwtClaims {
	var claims jwtClaims
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims
	}
	_ = json.Unmarshal(raw, &claims)
	return claims
}
