package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
)

// otherMergeHost is a code host that isn't GitHub: it answers merges in
// turn (the last answer repeats) and knows only the newest repository ID.
type otherMergeHost struct {
	codehost.Host
	answers []error
	reads   int
	merges  []string
}

func (h *otherMergeHost) Repo(context.Context, string) (codehost.Repo, error) {
	h.reads++
	return codehost.Repo{ID: strings.Repeat("i", h.reads)}, nil
}

func (h *otherMergeHost) Merge(_ context.Context, id string, _ int, sha string) error {
	h.merges = append(h.merges, id+" "+sha)
	return h.answers[min(len(h.merges), len(h.answers))-1]
}

// Mergepace's own merge goes to the connected code host, whichever it is,
// and acts on why it was refused.
func TestMergepaceMergesOnAnotherHost(t *testing.T) {
	t.Parallel()

	refused := func(why codehost.MergeWhy) error {
		return &codehost.MergeRefusal{Why: why, Status: 406, Message: "it has\nconflicts"}
	}
	for _, c := range []struct {
		name    string
		answers []error
		merges  string // the calls: repository ID and commit
		event   string // the merge_failed event ("" for none)
		again   bool   // whether the next check a minute later tries again
	}{
		{"merged", []error{nil}, "i abc123", "", false},
		{"base moved", []error{refused(codehost.MergeBaseMoved), nil}, "i abc123,i abc123", "", false},
		{"not ready", []error{refused(codehost.MergeNotReady)}, "i abc123", "abc123 406 it has conflicts", true},
		{"refused", []error{refused(codehost.MergeOther)}, "i abc123", "abc123 406 it has conflicts", false},
		{"no permission", []error{refused(codehost.MergeNoPermission)}, "i abc123", "abc123 406 it has conflicts", false},
		{"new commits", []error{codehost.ErrStale}, "i abc123", "abc123 - " + codehost.ErrStale.Error(), false},
		{"an old repository ID", []error{codehost.ErrNotFound, nil}, "i abc123,ii abc123", "", false},
		{"lost answer", []error{context.DeadlineExceeded}, "i abc123", "", true},
	} {
		app, gh := approvedSite(t, true)
		host := &otherMergeHost{Host: app.revertHost(), answers: c.answers}
		app.RevertHost = host
		app.mergeSleep = func(time.Duration) {}
		now := time.Now()
		app.Now = func() time.Time { return now }
		ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
		app.mergeAllowed(context.Background(), ans)
		if got := strings.Join(host.merges, ","); got != c.merges {
			t.Errorf("%s: merges %q, want %q", c.name, got, c.merges)
		}
		event := ""
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.MergeFailed {
				event = e.Detail
			}
		}
		if event != c.event {
			t.Errorf("%s: event %q, want %q", c.name, event, c.event)
		}
		before := len(host.merges)
		now = now.Add(61 * time.Second)
		app.mergeAllowed(context.Background(), ans)
		if again := len(host.merges) > before; again != c.again {
			t.Errorf("%s: tried again a minute later: %v, want %v", c.name, again, c.again)
		}
		if got := merges(gh); len(got) != 0 {
			t.Errorf("%s: merged through GitHub: %v", c.name, got)
		}
	}
}
