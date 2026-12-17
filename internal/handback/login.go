package handback

import (
	"errors"
	"slices"

	"switcher/internal/codexcfg"
)

var errLoginUnverified = errors.New("the recorded Codex login could not be verified")

// Retry and rollback must account for the login before resuming accounts.
// Only explicit off can accept an unverifiable login with a warning.
func (t *transition) reclaim() error {
	if t.rec.CodexLogin == "" {
		return nil
	}
	if !t.rec.codexProven() {
		return errLoginUnverified
	}
	result, err := t.takeBackCodexLogin()
	if err != nil {
		return err
	}
	if result == loginUnknown {
		return errLoginUnverified
	}
	t.rec.CodexLogin, t.rec.CodexLoginDigest = "", ""
	return nil
}

func (t *transition) reverseLogin() error {
	if t.rec.CodexLogin == "" {
		return nil
	}
	result, err := t.takeBackCodexLogin()
	if err != nil {
		return err
	}
	switch result {
	case loginUnknown:
		t.note("codex-login", "warning", loginWarning)
	case loginTaken, loginAdopted:
		message := "Switcher took back the login it gave Codex"
		if result == loginAdopted {
			message += ", with the tokens Codex refreshed meanwhile"
		}
		message += "."
		if t.rec.CodexConfig == "" {
			message += " Codex has no login again, as before the hand-back; run codex login to give it one."
		}
		t.note("codex-login", "done", message+" Restart Codex if it is running, so it lets go of that login.")
	}
	return nil
}

type loginResult int

const (
	loginAbsent  loginResult = iota // gone, or clearly another account
	loginUnknown                    // cannot establish ownership
	loginTaken
	loginAdopted
)

// Verification failures leave the login alone. Once a proven reclaim
// starts, an adoption or removal failure must keep the record for retry.
func (t *transition) takeBackCodexLogin() (loginResult, error) {
	c := t.deps.Codex
	if t.rec.CodexPath == "" || c == nil {
		return loginUnknown, nil
	}
	login, err := c.ReadLogin()
	if err != nil || login.Store != "file" {
		return loginUnknown, nil
	}
	if login.Digest() == "" {
		return loginAbsent, nil
	}
	tokens, _, ok := login.Tokens()
	if !ok || t.deps.Accounts == nil {
		return loginUnknown, nil
	}
	account, err := t.deps.Accounts.Get(t.rec.CodexLogin)
	if err != nil {
		return loginUnknown, nil
	}
	id := account.Token.AccountID
	if (id != "" && tokens.AccountID != "" && tokens.AccountID != id) || !sameEmail(tokens.IDToken, account.Email) {
		return loginAbsent, nil
	}
	if login.APIKey {
		return loginUnknown, nil
	}
	sameToken := tokens.RefreshToken == account.Token.RefreshToken
	switch {
	case t.rec.CodexLoginDigest == "":
		// A crash before the digest checkpoint can leave a file. The stored
		// refresh token can identify that file, but cannot prove a refresh.
		if !sameToken || t.removeCodexLogin(login.Digest()) != nil {
			return loginUnknown, nil
		}
		return loginTaken, nil
	case id == "":
		if login.Digest() != t.rec.CodexLoginDigest && !sameToken {
			return loginUnknown, nil
		}
	case tokens.AccountID == "":
		return loginUnknown, nil
	case !sameToken:
		token := account.Token
		token.IDToken, token.AccessToken, token.RefreshToken = tokens.IDToken, tokens.AccessToken, tokens.RefreshToken
		token.ExpiresAt = jwtClaimsOf(tokens.AccessToken).Exp
		if err := t.deps.Accounts.AdoptToken(t.rec.CodexLogin, token); err != nil {
			return loginUnknown, err
		}
		return loginAdopted, t.removeCodexLogin(login.Digest())
	}
	return loginTaken, t.removeCodexLogin(login.Digest())
}

func (m *Manager) removeCodexLogin(read string) error {
	if err := m.deps.Codex.RemoveLoginIfUnchanged(read); err != nil {
		return err
	}
	if login, err := m.deps.Codex.ReadLogin(); err != nil || login.Store != "file" || login.Digest() != "" {
		return errors.New("could not confirm removal of Codex's login")
	}
	return nil
}

// A legacy record names no profile. Report the current selection and
// the planner's own connecting offer without touching the configuration.
func (t *transition) reportLegacyEntry() {
	step := Step{Tool: "codex", Outcome: "warning", Message: "Codex was not reconnected. The hand-back record has no Codex path."}
	reason := codexcfg.ErrNoProfile.Error()
	if c := t.deps.Codex; c != nil {
		if _, err := c.Profile(); err != nil {
			reason = err.Error()
		} else {
			status := c.Check()
			if status.ProviderKnown && status.Provider == "switcher" {
				t.note("codex", "unchanged", "Codex already selects Switcher. Its config.toml was left unchanged.")
				return
			}
			step.Offers = slices.DeleteFunc(status.Offers, func(o codexcfg.Offer) bool { return !o.Connects() })
			reason = status.Refusal
			if reason == "" {
				reason = "The current configuration has no connecting action (" + status.Condition + ")."
			}
		}
	}
	if len(step.Offers) == 0 {
		step.Message += " Setup is unavailable. " + reason
	}
	t.steps = append(t.steps, step)
}
