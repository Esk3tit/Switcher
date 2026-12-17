package handback

import (
	"cmp"
	"errors"
	"slices"

	"switcher/internal/codexcfg"
	"switcher/internal/store"
)

var errLoginUnverified = errors.New("the recorded Codex login could not be verified")

// Retry and rollback must account for the login before resuming accounts.
// Only explicit off can accept an unverifiable login with a warning.
func (t *transition) reclaim() error {
	if err := t.requireClaimedProfile(); err != nil {
		return err
	}
	if t.rec.CodexLogin == "" {
		return nil
	}
	if !t.rec.codexProven() {
		return errLoginUnverified
	}
	verdict, err := t.takeBackCodexLogin()
	if err != nil {
		return err
	}
	if verdict == loginUnknown {
		return errLoginUnverified
	}
	t.rec.CodexLogin, t.rec.CodexLoginDigest = "", ""
	return nil
}

// A repeated on must not report success for a login that moved to the
// keyring, but does not reclaim a completed hand-back either.
func (t *transition) confirmLogin() error {
	if t.rec.CodexLogin == "" {
		return nil
	}
	if err := t.bindProfile(); err != nil {
		return err
	}
	if _, ok := t.readFileLogin(); !ok {
		return errors.New("Switcher cannot verify the recorded file login. Switcher stays handed back. hand-back off clears the record.")
	}
	return nil
}

func (t *transition) reverseLogin() error {
	if t.rec.CodexLogin == "" {
		return nil
	}
	verdict, err := t.takeBackCodexLogin()
	if err != nil {
		return err
	}
	switch verdict {
	case loginUnknown:
		t.note("codex-login", "warning", loginWarning)
	case loginOurs, loginRefreshed:
		message := "Switcher took back the login it gave Codex"
		if verdict == loginRefreshed {
			message += ", with the tokens Codex refreshed meanwhile"
		}
		t.note("codex-login", "done", message+". Restart Codex if it is running, so it lets go of that login.")
		if t.rec.CodexConfig == "" {
			t.note("codex-login", "warning", "Codex is signed out: sign it in again or set it up with Switcher.")
		}
	}
	return nil
}

// loginVerdict says whose login Codex holds, and so what may happen to it.
type loginVerdict int

const (
	loginAbsent    loginVerdict = iota // gone, or clearly another account's: nothing to take back
	loginUnknown                       // cannot establish ownership: leave it alone
	loginOurs                          // remove it
	loginRefreshed                     // adopt the tokens Codex refreshed, then remove it
)

// judgeLogin weighs the login read from Codex's file storage against the
// record and the account it names, nil when Switcher cannot supply that.
func judgeLogin(rec *record, login codexcfg.Login, account *store.Account) loginVerdict {
	if login.Digest() == "" {
		return loginAbsent
	}
	tokens, _, ok := login.Tokens()
	if !ok || account == nil {
		return loginUnknown
	}
	id := account.Token.AccountID
	if (id != "" && tokens.AccountID != "" && tokens.AccountID != id) || !sameEmail(tokens.IDToken, account.Email) {
		return loginAbsent
	}
	sameToken := tokens.RefreshToken == account.Token.RefreshToken
	switch {
	case login.APIKey:
		return loginUnknown
	case rec.CodexLoginDigest == "" || id == "":
		// Only an exact match identifies the file. A refresh cannot be
		// told from a login of Codex's own.
		if sameToken || login.Digest() == rec.CodexLoginDigest {
			return loginOurs
		}
		return loginUnknown
	case tokens.AccountID == "":
		return loginUnknown
	case sameToken:
		return loginOurs
	}
	return loginRefreshed
}

// takeBackCodexLogin carries out the verdict. Once a proven reclaim starts,
// an adoption or removal failure must keep the record for retry.
func (t *transition) takeBackCodexLogin() (loginVerdict, error) {
	if t.rec.CodexPath == "" {
		return loginUnknown, nil // the managed profile may not be the one it names
	}
	verdict, err := t.takeBackFileLogin()
	// A missing directory looks like an absent login. Recheck it after
	// adoption and read-back before any caller accepts the removal.
	return verdict, errors.Join(err, t.requireClaimedProfile())
}

func (t *transition) takeBackFileLogin() (loginVerdict, error) {
	login, ok := t.readFileLogin()
	if !ok {
		return loginUnknown, nil
	}
	var account *store.Account
	if t.deps.Accounts != nil {
		if a, err := t.deps.Accounts.Get(t.rec.CodexLogin); err == nil {
			account = &a
		}
	}
	verdict := judgeLogin(&t.rec, login, account)
	switch verdict {
	case loginAbsent, loginUnknown:
		return verdict, nil
	case loginRefreshed:
		tokens, _, _ := login.Tokens()
		token := account.Token
		token.IDToken, token.AccessToken, token.RefreshToken = tokens.IDToken, tokens.AccessToken, tokens.RefreshToken
		token.ExpiresAt = jwtClaimsOf(tokens.AccessToken).Exp
		if err := t.deps.Accounts.AdoptToken(t.rec.CodexLogin, token); err != nil {
			return verdict, err
		}
	}
	err := t.removeCodexLogin(login.Digest())
	if err != nil && t.rec.CodexLoginDigest == "" && !errors.Is(err, codexcfg.ErrLoginKept) {
		return loginUnknown, nil // never proven, so off may still finish with a warning
	}
	return verdict, err
}

// readFileLogin reads Codex's login; false when it cannot be read or is not
// kept in auth.json, where Switcher could verify it.
func (m *Manager) readFileLogin() (codexcfg.Login, bool) {
	if m.deps.Codex == nil {
		return codexcfg.Login{}, false
	}
	login, err := m.deps.Codex.ReadLogin()
	return login, err == nil && login.Store == "file"
}

func (m *Manager) removeCodexLogin(read string) error {
	if err := m.deps.Codex.RemoveLoginIfUnchanged(read); err != nil {
		return err
	}
	if login, ok := m.readFileLogin(); !ok || login.Digest() != "" {
		return errors.New("could not confirm removal of Codex's login")
	}
	return nil
}

// A legacy record names no profile. Report the current selection and
// the planner's own connecting offer without touching the configuration.
func (t *transition) reportLegacyEntry() {
	step := Step{Tool: "codex", Outcome: "warning", Message: "Codex was not reconnected. The hand-back record has no Codex path."}
	var reason string
	if _, err := t.profile(); err != nil {
		reason = err.Error()
	} else {
		status := t.deps.Codex.Check()
		if status.ProviderKnown && status.Provider == "switcher" {
			t.note("codex", "unchanged", "Codex already selects Switcher. Its config.toml was left unchanged.")
			return
		}
		step.Offers = slices.DeleteFunc(status.Offers, func(o codexcfg.Offer) bool { return !o.Connects() })
		reason = cmp.Or(status.Refusal, "The current configuration has no connecting action ("+status.Condition+").")
	}
	if len(step.Offers) == 0 {
		step.Message += " Setup is unavailable. " + reason
	}
	t.steps = append(t.steps, step)
}
