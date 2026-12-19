package events

import (
	"testing"
	"time"
)

// A hand-off's "pull request opened" event stays among the events kept
// longer as long as the pull request can be open (#220): on a busy
// repository, hundreds of newer reviews and pushes over more than
// KeepLongerFor used to push it out, and the hand-off's pull request then
// got no builder for requested changes, failing tests or missing checks.
// It is bounded on its own: KeepHandoffFor and KeepHandoffMost.
func TestHandoffOpenedOutlivesBusyKinds(t *testing.T) {
	t.Parallel()
	var l Log
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "acme/app", Kind: HandoffPROpened, PR: 7, Detail: "feat/7-x"})
	// A busy day: more than KeepLongerPerRepo newer kept-longer events,
	// spread over more than KeepLongerFor.
	step := 4 * KeepLongerFor / time.Duration(3*KeepLongerPerRepo)
	for i := range 3 * KeepLongerPerRepo {
		l.Add(Event{At: at.Add(time.Hour + time.Duration(i)*step), Repo: "acme/app", Kind: Review, PR: 100 + i})
	}
	if !hasHandoff(l.KeptLonger("acme/app"), 7) {
		t.Fatal("the hand-off's pull request opened event was dropped by newer reviews")
	}
	// Older than KeepHandoffFor: it goes.
	var old Log
	old.Add(Event{At: at, Repo: "acme/app", Kind: HandoffPROpened, PR: 7, Detail: "feat/7-x"})
	for i := range 3 * KeepLongerPerRepo {
		old.Add(Event{At: at.Add(KeepHandoffFor + time.Duration(i)*time.Second), Repo: "acme/app", Kind: Review, PR: 100 + i})
	}
	if hasHandoff(old.KeptLonger("acme/app"), 7) {
		t.Fatalf("kept a hand-off older than %v", KeepHandoffFor)
	}
	// Bounded: at most KeepHandoffMost, the newest.
	var many Log
	for i := range KeepHandoffMost + 50 {
		many.Add(Event{At: at.Add(time.Duration(i) * time.Second), Repo: "acme/app", Kind: HandoffPROpened, PR: i, Detail: "b"})
	}
	n := 0
	for _, e := range many.KeptLonger("acme/app") {
		if e.Kind == HandoffPROpened {
			n++
		}
	}
	if n > KeepHandoffMost+longerSlack || !hasHandoff(many.KeptLonger("acme/app"), KeepHandoffMost+49) {
		t.Fatalf("kept %d hand-offs (most %d), or dropped the newest", n, KeepHandoffMost)
	}
}

func hasHandoff(list []Event, pr int) bool {
	for _, e := range list {
		if e.Kind == HandoffPROpened && e.PR == pr {
			return true
		}
	}
	return false
}
