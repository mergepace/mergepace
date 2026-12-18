package ghapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Agents' git access (#6510). A builder on a person's own machine gets its
// GitHub access from Mergepace, for each run, instead of a token someone
// makes by hand: an installation token minted for that one repository that
// can push a branch and nothing else, so the agent's code can't open a pull
// request as the App (owner, 2026-12-13). A builder that pushed hands its
// branch back (release_claim with pushed_branch) and Mergepace opens the
// pull request itself (handoff.open_pull_request). It is kept apart from
// the tokens the server uses itself (RepoToken), which carry every
// permission the installation has.

// AgentPermissions is the most an agent run's token may do: push, and read
// the pull requests and issues a fix needs to see (#81: a run sent to fix a
// review's changes couldn't read the pull request or its task). Contents
// is the only write: it can't open or approve a pull request or write an
// issue.
var AgentPermissions = map[string]string{
	"contents":      "write",
	"metadata":      "read",
	"pull_requests": "read",
	"issues":        "read",
}

// maxAgentTokens bounds the agents' tokens kept, one per repository.
const maxAgentTokens = 500

// AgentToken returns a token for an agent run on owner/name: that one
// repository, at most AgentPermissions, and its expiry. One is reused
// until tokenMargin before it expires, so git asking again and again costs
// no new token. ErrNoAgentAccess when the installation can't write the
// repository's contents.
func (a *App) AgentToken(ctx context.Context, owner, name string) (string, time.Time, error) {
	acc, err := a.Access(ctx, owner, name)
	if err != nil {
		return "", time.Time{}, err
	}
	perms := agentPerms(acc.Permissions)
	if perms["contents"] != "write" {
		return "", time.Time{}, ErrNoAgentAccess
	}
	key := tokenKey{id: acc.ID, repo: strings.ToLower(owner + "/" + name)}
	now := a.Now()
	a.mu.Lock()
	if t, ok := a.agentTok[key]; ok && now.Add(tokenMargin).Before(t.expires) {
		a.mu.Unlock()
		return t.value, t.expires, nil
	}
	a.mu.Unlock()
	body, err := json.Marshal(map[string]any{"repositories": []string{name}, "permissions": perms})
	if err != nil {
		return "", time.Time{}, err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if _, err := a.callBody(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", acc.ID), body, &out); err != nil {
		return "", time.Time{}, err
	}
	if out.Token == "" {
		return "", time.Time{}, errors.New("github: no installation token in the reply")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.agentTok == nil {
		a.agentTok = map[tokenKey]token{}
	}
	if _, ok := a.agentTok[key]; !ok && len(a.agentTok) >= maxAgentTokens {
		for k, t := range a.agentTok {
			if !now.Before(t.expires) || len(a.agentTok) >= maxAgentTokens {
				delete(a.agentTok, k)
			}
		}
	}
	a.agentTok[key] = token{value: out.Token, expires: out.ExpiresAt}
	return out.Token, out.ExpiresAt, nil
}

// ErrNoAgentAccess: the App's installation can't write the repository's
// contents, so an agent couldn't push with its token.
var ErrNoAgentAccess = errors.New("the GitHub App can't write this repository's contents, so it can't give an agent push access")

// agentPerms is AgentPermissions within what the installation has (have).
// A permission it doesn't have is left out, and write falls to read where
// only read was accepted, so asking never fails for one GitHub refuses.
func agentPerms(have map[string]string) map[string]string {
	out := map[string]string{}
	for p, want := range AgentPermissions {
		switch got := have[p]; {
		case got == "write" || got == "admin":
			out[p] = want
		case got == "read" || (p == "metadata" && got == ""):
			out[p] = "read"
		}
	}
	return out
}
