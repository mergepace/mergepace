package web

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/safe"
)

// makerOutage is how long a kept answer about a key maker's access may be
// used for reads while GitHub can't answer. After that, the key is refused.
// Writes never use it: once the cached answer (permTTL) has expired and
// GitHub can't answer, they are refused (fail closed, #1677).
const makerOutage = time.Hour

// makerPerm is the maker's permission on repo, as makerCanWrite reads it
// (cached up to permTTL, by login for keys with no account ID). While
// GitHub can't answer, a read (writes false) falls back to keptPerm, the
// kept answer up to makerOutage old that MCP reads (need) use too; a write
// gets the error.
func (s *Server) makerPerm(ctx context.Context, login string, id int64, repo string, writes bool) (string, error) {
	perm, err := s.permissionOf(ctx, login, id, repo, false, true)
	if err != nil {
		if writes {
			return "", err
		}
		kept, ok := s.keptPerm(permKey(login, id, repo, id == 0), makerOutage)
		if !ok {
			return "", err
		}
		perm = kept
	}
	return perm, nil
}

// ownedKeyCheck is the maker check for a repository-owned key: it keeps
// working while its maker is an admin, and for OwnedGrace after Mergepace
// first sees them without admin, then stops (docs/design/access).
// Approvals through it still stop at once when the maker loses write
// (mergepaceApprovals). writes says whether the call changes anything
// (see makerPerm). code is 0 when the key may be used, else the status to
// answer with msg.
func (s *Server) ownedKeyCheck(ctx context.Context, c agenttoken.Claims, writes bool) (msg string, code int) {
	perm, err := s.makerPerm(ctx, c.By, c.ID, c.Repo, writes)
	if err != nil {
		s.Log.Warn("repository-owned key maker check", "repo", c.Repo, "err", err)
		return "Couldn't check with GitHub whether the admin who made this key still has admin access to " + c.Repo + ". Try again in a minute.", http.StatusServiceUnavailable
	}
	if perm == "admin" {
		s.Issued.SetLostAdmin(c.Nonce, time.Time{})
		return "", 0
	}
	now := s.Now()
	lost := s.Issued.SetLostAdmin(c.Nonce, now)
	if lost.IsZero() {
		// Not in the token list (it can't be cancelled either): refuse.
		return "This repository-owned key isn't in Mergepace's list of keys. Ask an admin of " + c.Repo + " to make a new one.", http.StatusForbidden
	}
	if now.Sub(lost) >= agenttoken.OwnedGrace {
		return "Stopped: " + c.By + " made this repository-owned key and hasn't had admin access to " + c.Repo + " for 7 days, so it no longer works. Ask an admin to make a new one.", http.StatusForbidden
	}
	return "", 0
}

// makerCanWrite reports whether the person who made an access key (login,
// with GitHub account ID id) still has write access to repo. It uses the
// same cached answer as permission (up to permTTL old). While GitHub can't
// answer, a kept answer up to makerOutage old is used; past that, the error
// comes back and the caller refuses the key (#388). It is for reads: a
// call that changes anything asks makerMayWrite.
func (s *Server) makerCanWrite(ctx context.Context, login string, id int64, repo string) (bool, error) {
	return s.makerCheck(ctx, login, id, repo, false)
}

// makerMayWrite is makerCanWrite for a call that changes anything: no kept
// answer older than permTTL counts, so while GitHub can't answer the error
// comes back and the caller refuses the call (#1677).
func (s *Server) makerMayWrite(ctx context.Context, login string, id int64, repo string) (bool, error) {
	return s.makerCheck(ctx, login, id, repo, true)
}

// makerCheck is makerCanWrite (writes false) or makerMayWrite (true).
func (s *Server) makerCheck(ctx context.Context, login string, id int64, repo string, writes bool) (bool, error) {
	// A key made before the maker's account ID was stored (id 0) is
	// checked by the stored login: whoever holds that login now must
	// have write, or the key stops.
	perm, err := s.makerPerm(ctx, login, id, repo, writes)
	if err != nil {
		return false, err
	}
	return perm == "admin" || perm == "maintain" || perm == "write", nil
}

// makerChecked reports whether keys made by a person are checked against
// that person's access: with the GitHub App, whenever the key names its
// maker. Keys made before the maker's account ID was stored (id 0) are
// checked by login (makerCanWrite), not exempt (docs/design/access). Keys
// with no maker are refused while sign-in is on (madeBeforeSignIn).
func (s *Server) makerChecked(by string, id int64) bool {
	return s.App != nil && s.GitHub != nil && strings.TrimSpace(by) != ""
}

// msgMadeBeforeSignIn refuses a key with no maker while sign-in is on
// (#1630).
const msgMadeBeforeSignIn = "This access key was made before sign-in was turned on. Make a new one on the repository's Agents tab."

// madeBeforeSignIn reports whether c is a key with no maker while sign-in
// is on: nobody's access stands behind it, so it is refused (fail closed,
// #1630). A CI job's start key has no maker by design (its launcher stands
// in for one) and isn't refused here. Turning sign-in off again lets such
// keys work as before: nothing is cancelled.
func (s *Server) madeBeforeSignIn(c agenttoken.Claims) bool {
	return s.Auth != nil && strings.TrimSpace(c.By) == "" && !c.FromCI() && !c.Recovery()
}

// tokenStopped is the Agents tab's line for a token refused because its
// maker no longer has write access (#388), or "" while it works or when
// that can't be told now. The list keeps the maker's login only, so
// whoever holds it now is asked (cached like every permission answer).
func (s *Server) tokenStopped(ctx context.Context, t agenttoken.Issued) string {
	if s.Auth != nil && strings.TrimSpace(t.By) == "" && !strings.HasPrefix(t.Parent, agenttoken.CIParentPrefix) && !strings.HasPrefix(t.Parent, agenttoken.RecoveryParentPrefix) {
		return "Made before sign-in: make a new one."
	}
	if !s.makerChecked(t.By, 0) {
		return ""
	}
	if t.Owned {
		if t.LostAdmin.IsZero() {
			return ""
		}
		end := t.LostAdmin.Add(agenttoken.OwnedGrace)
		if !s.Now().Before(end) {
			return "Stopped: made by " + t.By + ", who no longer has admin access. Make a new one."
		}
		return "Made by " + t.By + ", who no longer has admin access: replace it before " + end.UTC().Format("2 Jan 15:04 UTC") + "."
	}
	// The maker's account ID is kept for keys made since #465; older ones
	// are asked by login.
	if ok, err := s.makerCanWrite(ctx, t.By, t.MakerID, t.Repo); err == nil && !ok {
		return "Stopped: " + t.By + " no longer has write access. Make a new access key."
	}
	return ""
}

// SweepOwnedKeys checks every working repository-owned key's maker each
// every, so the 7-day grace starts within that long of the maker losing
// admin even when the key isn't used (#388). The first sweep comes after a
// random part of every, not at start, so a deploy doesn't repeat a sweep
// that ran less than every ago (#3694). It stops when ctx ends.
func (s *Server) SweepOwnedKeys(ctx context.Context, every time.Duration) {
	wait := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	s.sweepOwnedKeysEvery(ctx, every, wait, rand.N[time.Duration])
}

// SweepOwnedKeysOnce is one pass of SweepOwnedKeys, for a due-work job in
// requests mode (#4905): the scheduler's lease keeps it to one copy.
func (s *Server) SweepOwnedKeysOnce(ctx context.Context) {
	if s.Issued == nil {
		return
	}
	safe.Step(ctx, "owned key sweep", func() { s.sweepOwnedKeys(ctx) })
}

// sweepOwnedKeysEvery is SweepOwnedKeys with the timer and the random start
// given: wait sleeps for d and reports false when the sweep should stop;
// jitter picks a delay below its argument. No sweep runs before the first
// wait, which is below every, so the bound "within every" stays.
func (s *Server) sweepOwnedKeysEvery(ctx context.Context, every time.Duration, wait func(time.Duration) bool, jitter func(time.Duration) time.Duration) {
	if s.Issued == nil || every <= 0 {
		return
	}
	if !wait(jitter(every)) {
		return
	}
	for {
		safe.Step(ctx, "owned key sweep", func() { s.sweepOwnedKeys(ctx) })
		if !wait(every) {
			return
		}
	}
}

// sweepOwnedKeys is one sweep: it records each owned key's maker losing
// admin. A key whose maker can't be checked now is left
// for the next sweep or its next use.
func (s *Server) sweepOwnedKeys(ctx context.Context) {
	// Every owned key is checked; GitHub is asked once per maker and
	// repository (keys of the same pair share the answer).
	perms := map[string]string{}
	for _, t := range s.Issued.Live(s.Now()) {
		if !t.Owned || !s.makerChecked(t.By, 0) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		pair := strings.ToLower(t.By + "|" + t.Repo)
		perm, seen := perms[pair]
		if !seen {
			p, err := s.makerPerm(ctx, t.By, 0, t.Repo, false)
			if err != nil {
				continue
			}
			perm, perms[pair] = p, p
		}
		// The list keeps only the maker's login, so the sweep only starts
		// the grace; clearing it is left to a use, checked by account ID
		// (a login taken over by another admin must not reset it).
		if perm != "admin" {
			s.Issued.SetLostAdmin(t.Nonce, s.Now())
		}
	}
}
