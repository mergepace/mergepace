package web

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

func TestWatcherOneCIRedPerCommitWithoutPush(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	app.Router.Src = headSource{app.Router.Src, "abc123def4567890"}
	ctx := context.Background()
	w := newNotifyWatch(time.Now())
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "lint"})
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "build"})
	app.notifyTick(ctx, w)
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	if len(items) != 1 || items[0].Key != "ci_red:42:abc123def456" {
		t.Fatalf("notifications %+v, want one ci_red for the head", items)
	}
}

func TestWatcherNoCIRedWithoutRunner(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	w := newNotifyWatch(time.Now())
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	app.noteCleanup("acme/app", 42, "abc123def4567890", noRunner)
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc123def456"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 0 {
		t.Fatalf("notifications %+v, want none for a head with no runner", items)
	}
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "fff000111222"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 1 || items[0].Key != "ci_red:42:fff000111222" {
		t.Fatalf("notifications %+v, want ci_red for the new head", items)
	}
}

func TestWatcherHoldsCIRedForDispatcher(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	var now time.Time
	app.Now = func() time.Time { return now }
	app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	keys := func() []string {
		items, _ := st.Items(ctx, 1, time.Time{}, 10)
		var out []string
		for i := len(items) - 1; i >= 0; i-- {
			out = append(out, items[i].Key)
		}
		return out
	}
	w := newNotifyWatch(time.Now())
	clockAdvances()

	// The head the dispatcher reads as no runner within the hold.
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc123def456"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.forgetCleanup("acme/app", 42, "abc123def4567890") // as the webhook does
	now = time.Now().Add(10 * time.Second)
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v before the dispatcher read the head, want none", k)
	}
	app.noteCleanup("acme/app", 42, "abc123def4567890", noRunner)
	now = time.Now().Add(ciRedHold + time.Second)
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v for a head with no runner, want none", k)
	}

	// A head the dispatcher doesn't read as no runner: sent after the
	// hold, and the merge after it waits with it.
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "fff000111222"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 42})
	now = time.Now().Add(10 * time.Second)
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v within the hold, want none", k)
	}
	now = time.Now().Add(ciRedHold + time.Second)
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 2 || k[0] != "ci_red:42:fff000111222" || k[1] != "pr_merged:42" {
		t.Fatalf("notifications %v, want ci_red for the new head, then merged", k)
	}
}

func TestWatcherCIRedAtOnceWithoutDispatcher(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	app.Launch.Held = nil
	w := newNotifyWatch(time.Now())
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc123def456"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 1 || items[0].Key != "ci_red:42:abc123def456" {
		t.Fatalf("notifications %+v, want ci_red at once", items)
	}
}

// headSource answers open pull requests with head commit sha.
type headSource struct {
	route.Source
	sha string
}

func (h headSource) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	prs, err := h.Source.OpenChanges(ctx, owner, name)
	for i := range prs {
		prs[i].HeadSHA = h.sha
	}
	return prs, err
}

func TestHeadAtOpened(t *testing.T) {
	t.Parallel()

	t0 := time.Now()
	evs := []events.Event{ // newest first
		{Kind: events.PRPushed, PR: 7, Detail: "new", At: t0.Add(3 * time.Second)},
		{Kind: events.CIFailed, PR: 7, At: t0.Add(2 * time.Second)},
		{Kind: events.CIFailed, PR: 7, At: t0.Add(time.Second)},
		{Kind: events.PROpened, PR: 7, At: t0},
	}
	open := func(int) string { return "new" }
	a, b := headAt(evs, 1, open), headAt(evs, 2, open)
	if a == "" || a != b || a == "new" {
		t.Fatalf("heads %q %q, want one key for the opening commit", a, b)
	}
	if h := headAt(evs[1:], 0, open); h != "new" {
		t.Fatalf("no push since: %q, want the open head", h)
	}
	if h := headAt(evs[:3], 1, open); h != "" {
		t.Fatalf("nothing known: %q", h)
	}
}

func TestWatcherCIRedEndsWhenDispatcherRead(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	var now time.Time
	app.Now = func() time.Time { return now }
	app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	keys := func() []string {
		items, _ := st.Items(ctx, 1, time.Time{}, 10)
		var out []string
		for i := len(items) - 1; i >= 0; i-- {
			out = append(out, items[i].Key)
		}
		return out
	}
	w := newNotifyWatch(time.Now())
	clockAdvances()

	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc123def456"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	now = time.Now().Add(10 * time.Second)
	// A read of an older head doesn't end the hold.
	app.noteCIRead("acme/app", 42, "000000000000ffff")
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v after a read of another head, want none", k)
	}
	// A read of the head, no runner: nothing is sent.
	app.noteCleanup("acme/app", 42, "abc123def4567890", noRunner)
	app.noteCIRead("acme/app", 42, "abc123def4567890")
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v for a head with no runner, want none", k)
	}
	// Another head, read as failing: sent at the next tick, well inside
	// the hold.
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "fff000111222"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	now = time.Now().Add(10 * time.Second)
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 0 {
		t.Fatalf("notifications %v before the head was read, want none", k)
	}
	app.noteCIRead("acme/app", 42, "fff000111222aaaa")
	app.notifyTick(ctx, w)
	if k := keys(); len(k) != 1 || k[0] != "ci_red:42:fff000111222" {
		t.Fatalf("notifications %v, want ci_red once the head was read", k)
	}
}

func TestNoteCIReadCapped(t *testing.T) {
	t.Parallel()

	_, app, _, _ := notifySite(t)
	for i := 0; i < dispatchSeenMax+5; i++ {
		app.noteCIRead("acme/app", i+1, "abc")
	}
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if n := q.dispatch.ciRead.len(); n > dispatchSeenMax {
		t.Fatalf("%d reads kept, want at most %d", n, dispatchSeenMax)
	}
}
