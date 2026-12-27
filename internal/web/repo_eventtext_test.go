package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

func TestEventTextRerunAfterMain(t *testing.T) {
	t.Parallel()

	got := eventText(events.Event{Kind: events.PRRerunAfterMain, PR: 5985, Detail: "0123456789ab"})
	if want := "Ran #5985's tests again: they failed while main was broken"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A kind's approval (#1234) says which review it was for.
func TestEventTextKindApproved(t *testing.T) {
	t.Parallel()

	got := eventText(events.Event{Kind: events.KindApproved, PR: 7, Agent: "octo/db-s-1", Detail: "0123456789abcdef Database"})
	if want := "approved #7 at 0123456 for the Database review"; len(got) < len(want) || got[len(got)-len(want):] != want {
		t.Errorf("got %q, want it to end %q", got, want)
	}
}
