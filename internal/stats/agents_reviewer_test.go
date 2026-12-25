package stats

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// With no claim on its task, a pull request is the first agent's that asked
// can_merge about it, never the reviewer's that approved it: with only the
// reviewer, it is the account's that opened it.
func TestReviewerIsNotTheBuilder(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	ev := func(m int, kind, agent string, pr int, detail string) Event {
		return Event{Event: events.Event{Repo: "acme/app", At: now.Add(time.Duration(m-60) * time.Minute), Kind: kind, Agent: agent, PR: pr, Detail: detail}}
	}
	evs := []Event{
		ev(1, events.PROpened, "octo", 1, "agent fix-1"),
		ev(2, events.CanMerge, "octo/reviewer-a", 1, ""),
		ev(3, events.Approved, "octo/reviewer-a", 1, ""),
		ev(4, events.PRMerged, "octo", 1, "agent fix-1"),
		ev(5, events.PROpened, "octo", 2, "agent fix-2"),
		ev(6, events.CanMerge, "octo/reviewer-a", 2, ""),
		ev(7, events.CanMerge, "octo/builder-a", 2, ""),
		ev(8, events.Approved, "octo/reviewer-a", 2, ""),
		ev(9, events.PRMerged, "octo", 2, "agent fix-2"),
	}
	ix := newIndex(evs)
	if agent, account := ix.attribute("acme/app", 1, "", ix.opened[pullKey{"acme/app", 1}]); agent != "" || account != "octo" {
		t.Errorf("#1: agent %q, account %q, want the account octo", agent, account)
	}
	if agent, _ := ix.attribute("acme/app", 2, "", ix.opened[pullKey{"acme/app", 2}]); agent != "octo/builder-a" {
		t.Errorf("#2: agent %q, want octo/builder-a", agent)
	}
}
