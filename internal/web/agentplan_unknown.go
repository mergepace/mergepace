package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// A pull request whose review state stays "not known yet" (planDecision
// answers false: its merge check is queued or running, or the plan's
// reads are spent) would count for no reviewer however long it lasts
// (#5924, #5925). Since when each has been unknown at its head is saved
// (Server.UnknownSince), so a restart or another server copy keeps the
// time. Past unknownCountAfter, one whose tests passed on its newest
// commit counts as waiting for one review, and the reviewers' line says
// why; one with no test result known shows in repo_status as stuck. It
// never counts as approved or merged, and nothing is read from the git
// host for it: the tests come from the kept events (the webhooks).

// unknownCountAfter is how long a pull request stays only "not known yet"
// before the plan counts it or shows it as stuck.
const unknownCountAfter = 10 * time.Minute

// stuckReviewUnknown is the kind of repo_status's stuck item for a pull
// request whose review state has been unknown past unknownCountAfter with
// no test result known on its newest commit.
const stuckReviewUnknown = "review_unknown"

// unknownFix is what to do about a pull request whose review state stays
// unknown: the check's Re-run asks Mergepace to decide it again.
const unknownFix = "press Re-run on its “Mergepace merge rules” check on the pull request"

// UnknownSinceStore keeps since when each open pull request's review state
// has been unknown at its head (Server.UnknownSince, #5925): *store.DB
// once the database is up.
type UnknownSinceStore interface {
	// NoteUnknown saves repo's whole list of unknown pull requests and
	// answers since when each has been unknown (store.DB.NoteUnknown).
	NoteUnknown(ctx context.Context, repo string, unknown []store.UnknownPR, now time.Time) (map[int]time.Time, error)
}

// unknownLate is what the plan makes of the pull requests it couldn't
// decide: Young are still only "not known yet", Counted wait for one
// review each (Lines say why) and Stuck are repo_status's items.
type unknownLate struct {
	Young   []int
	Counted []agentplan.Review
	Lines   []string
	Stuck   []stuck.Item
}

// unknownTooLong sorts the pull requests in unknown (numbers from open)
// by how long they have been unknown, saving the list first. decided says
// unknown is the whole list: the rules and settings were read and open
// gone over. Without a store, or when it can't be saved or read, all stay
// young: as before, never counted on a guess.
func (s *Server) unknownTooLong(ctx context.Context, repo string, open []github.PullRequest, unknown []int, decided bool) unknownLate {
	if s.UnknownSince == nil || !decided {
		// The rules or settings couldn't be read: nothing to note, and the
		// saved times are kept rather than dropped, so one failed read
		// never resets the 10 minutes.
		return unknownLate{Young: unknown}
	}
	if len(open) == 0 {
		// An empty list is either "none open" or a failed read (callers
		// pass nil for both). Only the first drops the saved rows, so a
		// pull request closed and reopened at the same head starts young
		// again (#5931). The router's cached snapshot says which; a failed
		// read keeps the saved times.
		if again, err := s.Router.OpenPulls(ctx, repo); err == nil && len(again) == 0 {
			if _, err := s.UnknownSince.NoteUnknown(ctx, repo, nil, s.Now()); err != nil && ctx.Err() == nil {
				s.Log.Warn("agent plan: couldn't drop since when pull requests were unknown", "repo", repo, "err", err)
			}
		}
		return unknownLate{Young: unknown}
	}
	heads := make(map[int]string, len(open))
	for _, p := range open {
		heads[p.Number] = p.Head.SHA
	}
	list := make([]store.UnknownPR, 0, len(unknown))
	for _, n := range unknown {
		list = append(list, store.UnknownPR{PR: n, Head: heads[n]})
	}
	now := s.Now()
	since, err := s.UnknownSince.NoteUnknown(ctx, repo, list, now)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("agent plan: couldn't save since when pull requests are unknown; they stay not known yet", "repo", repo, "err", err)
		}
		return unknownLate{Young: unknown}
	}
	var out unknownLate
	var evs []events.Event
	read := false
	for _, n := range unknown {
		at, ok := since[n]
		if !ok || now.Sub(at) <= unknownCountAfter {
			out.Young = append(out.Young, n)
			continue
		}
		if !read {
			evs, read = s.Events.Recent(repo, events.KeepPerRepo), true
		}
		running := s.checksOn() && !s.checkOff(repo) && s.checkWaiting(repo, n)
		mins := int(now.Sub(at) / time.Minute)
		if testsPassedOn(evs, n, heads[n]) {
			out.Counted = append(out.Counted, agentplan.Review{Reviewers: 1})
			out.Lines = append(out.Lines, unknownCountedLine(n, running, mins))
			continue
		}
		out.Stuck = append(out.Stuck, unknownStuckItem(n, running, mins, at))
	}
	return out
}

// testsPassedOn says the newest test result kept for pull request pr is a
// pass after its newest push, and that push (when one is kept) is head:
// a pass on an older commit, or a push not seen, doesn't count. When no
// push is kept any more, the newest pass counts even if it was on an older
// head: the risk is only a reviewer started early, never a merge. evs are
// newest first.
func testsPassedOn(evs []events.Event, pr int, head string) bool {
	for _, e := range evs {
		if e.PR != pr {
			continue
		}
		switch e.Kind {
		case events.CIPassed:
			// No push came after it (that would have been met first):
			// the newest push kept, older, must be head.
			for _, p := range evs {
				if p.PR == pr && p.Kind == events.PRPushed {
					return p.Detail != "" && head != "" && strings.HasPrefix(head, p.Detail)
				}
			}
			return true
		case events.CIFailed, events.TestsCancelled, events.PRPushed, events.PROpened, events.PRReopened:
			return false
		}
	}
	return false
}

// unknownCountedLine is the reviewers' line part for pull request n,
// counted as waiting for a review after mins minutes unknown.
func unknownCountedLine(n int, running bool, mins int) string {
	why := fmt.Sprintf("Mergepace hasn't been able to check its merge rules for %d minutes", mins)
	if running {
		why = fmt.Sprintf("its merge check has been running for %d minutes", mins)
	}
	return fmt.Sprintf("#%d waits for a review, but %s: %s", n, why, unknownFix)
}

// unknownStuckItem is repo_status's stuck item for pull request n, unknown
// since at (mins minutes) with no test result known on its newest commit.
func unknownStuckItem(n int, running bool, mins int, at time.Time) stuck.Item {
	why := "Mergepace can't check its merge rules yet"
	if running {
		why = "its merge check is still running"
	}
	return stuck.Item{
		Kind:  stuckReviewUnknown,
		Ref:   fmt.Sprintf("PR #%d", n),
		Since: at,
		Why:   fmt.Sprintf("Review state unknown for %d min: %s, and no test result is known for its newest commit", mins, why),
		Fix:   "Run its tests if they haven't run on its newest commit, then " + unknownFix + ".",
	}
}

// sayUnknownLate adds to the reviewers' line why each pull request counted
// after unknownCountAfter waits for a review, and joins p.Text again.
func sayUnknownLate(p *agentplan.Plan, lines []string) {
	if len(lines) == 0 {
		return
	}
	for _, l := range lines {
		p.Reviewers.Add(l)
	}
	p.SetText()
}
