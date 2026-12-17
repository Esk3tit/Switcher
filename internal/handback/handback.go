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
	"slices"
	"strings"
	"sync"
	"time"

	"switcher/internal/codexcfg"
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
	Outcome string           `json:"outcome"` // done, unchanged, skipped, failed, warning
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
	m.rec = loadRecord(m.path)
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
	cur := m.current()
	if cur == nil || cur.Phase != "handed_back" {
		return nil
	}
	rec := *cur
	var on []toggle
	var steps []Step
	for _, s := range m.toggles(&rec) {
		if s.On() {
			*s.recorded = true
			on = append(on, s)
			steps = append(steps, Step{Tool: s.tool, Outcome: "done", Message: s.settled})
		}
	}
	if len(on) == 0 {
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
	for _, s := range on {
		errs = append(errs, s.Set(false))
	}
	return errors.Join(errs...)
}

// toggle is a Toggle with its place in the record and what its steps say.
type toggle struct {
	Toggle
	tool          string
	recorded      *bool
	done, settled string
}

func (t toggle) turnOn() error { return t.Set(true) }

// toggles are the ones present, in the order hand-back turns them off.
func (m *Manager) toggles(rec *record) []toggle {
	return slices.DeleteFunc([]toggle{
		{m.deps.Sharing, "sharing", &rec.Sharing,
			"Sharing is off. Switchers that used this one can work without it.",
			"Sharing was on while handed back; it is off again until Switcher is set up again."},
		{m.deps.UseHost, "host", &rec.UseHost,
			"This Switcher no longer uses its paired host; the pairing stays.",
			"The paired host was in use while handed back; it is not used again until Switcher is set up again."},
	}, func(t toggle) bool { return t.Toggle == nil })
}

func (m *Manager) current() *record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rec
}

func (m *Manager) setRecord(rec *record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rec = rec
}

// HandedBack reports whether the tools are handed back, fully or halfway.
func (m *Manager) HandedBack() bool { return m.current() != nil }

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

// The server keeps its resolved path until it restarts. Check ancestors
// too, since Lstat of just the leaf would follow a replaced parent.
func checkProfileDirectory(dir string) error {
	var missing error
	for {
		info, err := os.Lstat(dir)
		switch {
		case errors.Is(err, os.ErrNotExist):
			missing = err // Still check for a symlink above the missing component.
		case err != nil:
			return err
		case !info.IsDir():
			return fmt.Errorf("%q is not a plain directory", dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return missing
		}
		dir = parent
	}
}

// A checkpoint records the physical path used at hand-back. Resolving it
// again could follow a replacement symlink into someone else's profile.
func (m *Manager) checkProfile(rec *record) (string, error) {
	current, err := "", codexcfg.ErrNoProfile
	if m.deps.Codex != nil {
		current, err = m.deps.Codex.Profile()
	}
	if rec.CodexPath != "" {
		if err != nil {
			return "", fmt.Errorf("Switcher stays handed back. The record names %q. Codex was not checked: %w", rec.CodexPath, err)
		}
		if current != rec.CodexPath {
			return "", fmt.Errorf("Switcher stays handed back. The record names %q and this Switcher manages %q.", rec.CodexPath, current)
		}
		err := checkProfileDirectory(filepath.Dir(current))
		if errors.Is(err, os.ErrNotExist) {
			if rec.CodexConfig == "" && rec.CodexLogin == "" {
				return "", nil
			}
			return "The recorded Codex directory is gone. Codex was skipped. " + loginWarning, nil
		}
		if err != nil {
			return "", fmt.Errorf("Switcher stays handed back. Could not check the recorded profile %q: %w", current, err)
		}
		return "", nil
	}
	// A new hand-back, or a 1.1.0 record without a profile.
	if err != nil {
		if rec.CodexConfig != "" || rec.CodexLogin != "" {
			return "", fmt.Errorf("Switcher stays handed back. Codex was not checked: %w", err)
		}
		return "Codex was not checked: " + err.Error(), nil
	}
	rec.CodexPath = current
	return "", nil
}

// The record's removal is the durable decision to resume. Neither a
// reversal nor a rollback may reconnect Codex before it succeeds.
func (m *Manager) resume() error {
	if err := os.Remove(m.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("could not clear the hand-back record: %w", err)
	}
	m.setRecord(nil)
	m.apply(false)
	return nil
}

// transition is one HandBack or SetUp under way. Setting up and rolling back
// share an order: reclaim the login, resume, and reconnect Codex last.
type transition struct {
	*Manager
	rec   record
	skip  string // why Codex is left alone; "" when it is not
	steps []Step
	undo  []func() error // turns tools on again; a rollback runs the last first
}

func (t *transition) note(tool, outcome, message string) {
	t.steps = append(t.steps, Step{Tool: tool, Outcome: outcome, Message: message})
}

func (t *transition) checkpoint() error {
	if err := t.save(&t.rec); err != nil {
		return fmt.Errorf("could not save the hand-back: %w", err)
	}
	return nil
}

func (t *transition) finish() Status {
	t.mu.Lock()
	t.lastPath, t.last = t.rec.CodexPath, t.steps
	t.mu.Unlock()
	return t.Status()
}

// reclaim takes back the login the record says Codex was given, if any.
func (t *transition) reclaim() (took, adopted bool, err error) {
	if t.skip != "" || t.rec.CodexLogin == "" {
		return false, false, nil
	}
	// The first checkpoint records intent. Only a successful exclusive
	// write supplies a digest. A competing Codex login can use the same
	// account, so matching the account alone cannot authorize reclaim.
	if t.rec.CodexLoginDigest == "" {
		t.rec.CodexLogin = ""
		return false, false, nil
	}
	if t.deps.Accounts == nil || t.deps.Codex == nil {
		return false, false, errors.New("the recorded login could not be checked")
	}
	took, adopted, err = t.takeBackCodexLogin(t.rec.CodexLogin, t.rec.CodexLoginDigest)
	if err == nil {
		t.rec.CodexLogin, t.rec.CodexLoginDigest = "", ""
	}
	return took, adopted, err
}

// reconnect points Codex at Switcher again if it was before. Its step
// replaces the one a rolled-back removal left.
func (t *transition) reconnect() error {
	if t.skip != "" || t.rec.CodexConfig == "" {
		return nil
	}
	err := t.deps.Codex.Install()
	status := t.deps.Codex.Check()
	step := Step{Tool: "codex", Outcome: "done", Message: codexcfg.Selection(status.Outcome)}
	if err != nil {
		err = errors.New("Codex was not reconnected. " + codexcfg.Explain(err, status.Outcome))
		step = Step{Tool: "codex", Outcome: "failed", Message: err.Error(), Offers: status.Offers}
	}
	if i := slices.IndexFunc(t.steps, func(s Step) bool { return s.Tool == "codex" && s.Outcome != "failed" }); i >= 0 {
		t.steps[i] = step
	} else {
		t.steps = append(t.steps, step)
	}
	return err
}

// turnOff records a tool before turning it off. One that an earlier attempt
// recorded is already queued for a rollback. A failure names its step.
func (t *transition) turnOff(tool string, recorded *bool, off, on func() error, done string) (string, error) {
	carried := *recorded
	*recorded = true
	if err := t.checkpoint(); err != nil {
		return "switcher", err
	}
	if err := off(); err != nil {
		return tool, err
	}
	if !carried {
		t.undo = append(t.undo, on)
	}
	t.note(tool, "done", done)
	return "", nil
}

// rollback puts back what a failed hand-back changed. Anything that cannot
// be put back keeps Switcher handed back, on record.
func (t *transition) rollback(tool string, cause error) (Status, error) {
	t.apply(true)
	t.note(tool, "failed", cause.Error())
	_, _, err := t.reclaim()
	if err == nil {
		for _, on := range slices.Backward(t.undo) {
			err = errors.Join(err, on())
		}
	}
	if err == nil {
		err = t.resume()
	}
	if err != nil {
		t.rec.Phase = "handing_back"
		err = errors.Join(err, t.save(&t.rec))
		t.setRecord(&t.rec)
		return t.finish(), fmt.Errorf("%s: %w; rollback failed (%v), so Switcher stays handed back", tool, cause, err)
	}
	if err := t.reconnect(); err != nil {
		return t.finish(), fmt.Errorf("%s: %w. Hand-back is off. %v", tool, cause, err)
	}
	return t.finish(), &notHandedBack{tool: tool, err: cause}
}

// HandBack checkpoints each change before making it. A retry continues
// the incomplete record without first reconnecting any of the tools.
func (m *Manager) HandBack(ctx context.Context) (Status, error) {
	if err := m.beginTransition(ctx); err != nil {
		return m.Status(), err
	}
	defer m.endTransition()
	t := &transition{Manager: m, rec: record{Phase: "handing_back", Since: m.deps.Now().UTC()}}
	if prev := m.current(); prev != nil {
		switch prev.Phase {
		case "damaged":
			return m.Status(), errors.New("The hand-back record could not be read. Switcher stays handed back.")
		case "handed_back":
			return m.Status(), nil
		}
		t.rec = *prev
	}
	var err error
	if t.skip, err = m.checkProfile(&t.rec); err != nil {
		return m.Status(), err
	}
	if _, _, err := t.reclaim(); err != nil {
		return m.Status(), fmt.Errorf("could not take back the Codex login: %w", err)
	}
	if err := t.checkpoint(); err != nil {
		return m.Status(), err
	}
	// What an earlier attempt turned off goes on again only if this one
	// rolls back.
	desktop, toggles := m.deps.Desktop, m.toggles(&t.rec)
	connectDesktop := func() error { return desktop.Configure(context.Background()) }
	if t.rec.Desktop && desktop != nil {
		t.undo = append(t.undo, connectDesktop)
	}
	for _, s := range toggles {
		if *s.recorded {
			t.undo = append(t.undo, s.turnOn)
		}
	}

	// Logins first: they need Switcher's accounts, also on a retry. It stops
	// using them as soon as the tools have logins of their own.
	m.apply(false)
	if err := t.handBackClaudeCode(ctx); err != nil {
		return t.rollback("claude-code", err)
	}
	if t.skip != "" {
		t.note("codex", "skipped", t.skip)
	} else if err := t.handBackCodex(ctx); err != nil {
		return t.rollback("codex", err)
	}
	m.apply(true)

	if desktop != nil {
		setup := desktop.SetupStatus()
		switch {
		case setup.Configured || setup.Condition == "pending":
			// A restore that stopped halfway leaves Desktop's own setup
			// pending; restoring again finishes it.
			if step, err := t.turnOff("claude-desktop", &t.rec.Desktop, func() error { return desktop.Restore(ctx) }, connectDesktop,
				"Claude Desktop's settings are restored. Until you restart Desktop it keeps running through Switcher, on its own login."); err != nil {
				return t.rollback(step, err)
			}
		case setup.Condition == "unavailable":
			t.note("claude-desktop", "skipped", "Claude Desktop routing is unavailable here.")
		default:
			t.note("claude-desktop", "unchanged", "Claude Desktop was not routed through Switcher.")
		}
	}
	for _, s := range toggles {
		if !s.On() {
			continue
		}
		if step, err := t.turnOff(s.tool, s.recorded, func() error { return s.Set(false) }, s.turnOn, s.done); err != nil {
			return t.rollback(step, err)
		}
	}

	t.rec.Phase = "handed_back"
	if err := t.checkpoint(); err != nil {
		return t.rollback("switcher", err)
	}
	t.note("switcher", "done", "Switcher no longer uses its accounts: nothing is routed, refreshed or switched until you set it up again.")
	m.mu.Lock()
	m.rec, m.last = &t.rec, t.steps
	m.mu.Unlock()
	return m.Status(), nil
}

func (t *transition) handBackClaudeCode(ctx context.Context) error {
	const kept = "Claude Code keeps its current login and refreshes it itself from now on."
	c := t.deps.ClaudeCode
	if c == nil {
		return nil
	}
	loggedIn, available := c.LoggedIn()
	if !available {
		t.note("claude-code", "skipped", "Switcher has not managed Claude Code's login here; Claude Code keeps whatever login it has.")
		return nil
	}
	if loggedIn {
		t.note("claude-code", "unchanged", kept)
		return nil
	}
	email, err := c.UseSelected(ctx)
	switch {
	case errors.Is(err, errLoginKept):
		t.note("claude-code", "unchanged", kept)
	case err != nil:
		return fmt.Errorf("could not give Claude Code a login: %w", err)
	case email == "":
		t.note("claude-code", "skipped", "Claude Code has no login and no Claude account is selected in Switcher; run /login in Claude Code.")
	default:
		t.note("claude-code", "done", "Claude Code is now logged in as "+email+" and refreshes that login itself.")
	}
	return nil
}

func (t *transition) handBackCodex(ctx context.Context) error {
	c := t.deps.Codex
	// A stopped undo is finished as one, so setting Switcher up again does
	// not bring the entry back.
	undoing := c.Check().PendingOperation == "restore"
	status, err := c.Recover()
	if err != nil {
		return &codexError{err, c.Check().Outcome}
	}
	// Only a Codex that used Switcher is pointed at it again afterwards; an
	// entry the user had switched away from is just removed.
	inUse := !undoing && (status.Condition == "ready" || status.Condition == "misconfigured")
	kind, uninstall, gone := "tracked", c.Uninstall, "Switcher's entry is gone. "
	if status.Ownership == "legacy_candidate" {
		kind, uninstall, gone = "legacy", c.UninstallLegacy, "The older Switcher entry is gone. "
	}
	switch {
	case status.Ownership == "tracked" || status.Ownership == "legacy_candidate":
		before := t.rec.CodexConfig
		if inUse {
			t.rec.CodexConfig = kind
			if err := t.checkpoint(); err != nil {
				t.rec.CodexConfig = before
				return err
			}
		}
		if err := uninstall(); err != nil {
			t.rec.CodexConfig = before
			return &codexError{err, c.Check().Outcome}
		}
		t.note("codex", "done", gone+codexcfg.Selection(c.Check().Outcome))
	case status.Condition == "triple_quotes":
		return &codexError{&codexcfg.TripleQuotesError{Line: status.Line}, status}
	case status.Condition == "invalid":
		return &codexError{codexcfg.ErrInvalidConfig, status}
	case status.Condition == "conflict":
		return &codexError{codexcfg.ErrConfigConflict, status}
	case undoing:
		t.note("codex", "done", "Switcher's entry is gone. "+codexcfg.Selection(status))
	case status.Provider == "switcher":
		t.note("codex", "unchanged", codexcfg.Selection(status))
	case t.rec.CodexConfig != "":
		t.note("codex", "unchanged", "Codex was not using Switcher. "+codexcfg.Selection(status))
	default:
		t.note("codex", "unchanged", strings.TrimSpace("Codex was not set up to use Switcher. "+codexcfg.Selection(status)))
	}

	login, err := c.ReadLogin()
	if err != nil {
		return fmt.Errorf("could not read Codex's login: %w", err)
	}
	switch {
	case login.Present && login.Store != "file":
		t.note("codex-login", "unchanged", "Codex keeps its login in the system keyring; Switcher leaves it alone.")
		return nil
	case login.Present:
		t.note("codex-login", "unchanged", "Codex keeps its own login.")
		return nil
	case t.deps.Accounts == nil:
		t.note("codex-login", "skipped", "Codex has no login; run codex login.")
		return nil
	case !c.HasRun():
		// A login nobody uses would only rotate alongside Switcher's copy
		// once Codex is installed.
		t.note("codex-login", "skipped", "Codex has not run on this computer, so it gets no login; run codex login if you install it.")
		return nil
	}
	account, ok, err := t.deps.Accounts.SelectedCodex(ctx)
	if err != nil {
		return fmt.Errorf("could not prepare the selected Codex account: %w", err)
	}
	if !ok {
		t.note("codex-login", "skipped", "Codex has no login and no Codex account is selected in Switcher; run codex login.")
		return nil
	}
	t.rec.CodexLogin = account.ID
	if err := t.checkpoint(); err != nil {
		return err
	}
	written, err := c.WriteLogin(codexcfg.AuthTokens{IDToken: account.Token.IDToken, AccessToken: account.Token.AccessToken,
		RefreshToken: account.Token.RefreshToken, AccountID: account.Token.AccountID})
	if errors.Is(err, codexcfg.ErrNoCodex) {
		t.rec.CodexLogin = ""
		t.note("codex-login", "skipped", "Codex has not run on this computer, so it gets no login; run codex login if you install it.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not give Codex a login: %w", err)
	}
	t.rec.CodexLoginDigest = written
	if err := t.checkpoint(); err != nil {
		return err
	}
	t.note("codex-login", "done", "Codex is now logged in as "+account.Email+" and refreshes that login itself.")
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

// codexError is a refused Codex change in the words the server uses too
// (codexcfg.Explain): what happened, its cause, and what config.toml
// selects as read back. The error itself stays wrapped.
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
		m.last, m.lastPath = nil, ""
		m.mu.Unlock()
		return Status{AlreadyOff: true, Steps: []Step{}}, nil
	}
	t := &transition{Manager: m, rec: *m.rec}
	m.mu.Unlock()

	if t.rec.Phase == "damaged" {
		if err := m.resume(); err != nil {
			return m.Status(), err
		}
		t.note("switcher", "warning", "The hand-back record could not be read and was cleared. Codex was not reconnected. "+loginWarning)
		return t.finish(), nil
	}
	var err error
	if t.skip, err = m.checkProfile(&t.rec); err != nil {
		return m.Status(), err
	}
	if t.skip != "" {
		t.note("codex", "skipped", t.skip)
	} else if t.rec.CodexLogin != "" && t.rec.CodexLoginDigest == "" {
		t.note("codex-login", "warning", "Switcher could not verify that it wrote the Codex login and left it alone. "+loginWarning)
	}
	// A login handed to Codex must go back to Switcher, with any refreshed
	// tokens, before the accounts can resume.
	took, adopted, err := t.reclaim()
	if err != nil {
		t.note("codex-login", "failed", "Could not take back the login Codex was given: "+err.Error())
		return t.finish(), fmt.Errorf("could not take back the login Codex was given: %w. Switcher stays handed back.", err)
	}
	if took {
		message := "Switcher took back the login it gave Codex"
		if adopted {
			message += ", with the tokens Codex refreshed meanwhile"
		}
		message += "."
		if t.rec.CodexConfig == "" {
			message += " Codex has no login again, as before the hand-back; run codex login to give it one."
		}
		t.note("codex-login", "done", message+" Restart Codex if it is running, so it lets go of that login.")
	}
	if err := t.resume(); err != nil {
		return t.finish(), err
	}

	var failed []string
	redone := func(tool string, err error, done, failure string) {
		if err != nil {
			failure += ": " + err.Error()
			t.note(tool, "failed", failure)
			failed = append(failed, failure)
			return
		}
		t.note(tool, "done", done)
	}
	if h := m.deps.UseHost; t.rec.UseHost && h != nil {
		redone("host", h.Set(true), "This Switcher uses its paired host again.", "Could not use the paired host again")
	}
	if s := m.deps.Sharing; t.rec.Sharing && s != nil {
		if m.deps.Paired != nil && m.deps.Paired() {
			// Paired with a host since sharing was handed back, as an older
			// release allowed: sharing would loop accounts between them.
			t.note("sharing", "skipped", "Sharing stays off: this computer uses another Switcher's accounts, and one that does cannot share.")
		} else {
			redone("sharing", s.Set(true), "Sharing is on again.", "Could not turn sharing back on")
		}
	}
	if d := m.deps.Desktop; t.rec.Desktop && d != nil {
		// A restore that stopped halfway has to finish before Desktop can be
		// connected again.
		var err error
		if d.SetupStatus().Condition == "pending" {
			err = d.Restore(ctx)
		}
		if err == nil {
			err = d.Configure(ctx)
		}
		redone("claude-desktop", err, "Claude Desktop is connected again; restart it when your work is done.", "Could not connect Claude Desktop again")
	}
	t.note("switcher", "done", "Switcher uses its accounts again.")
	if m.deps.ClaudeCode != nil {
		t.note("claude-code", "done", "Switcher manages Claude Code's account again; switch accounts as before.")
	}
	if err := t.reconnect(); err != nil {
		failed = append(failed, err.Error())
	}
	if len(failed) > 0 {
		return t.finish(), errors.New("Hand-back is off. " + strings.Join(failed, " "))
	}
	return t.finish(), nil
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
