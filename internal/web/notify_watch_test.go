package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
)

// #858: the watcher turns new events into notifications: changes on a
// followed pull request for its followers (a merge ends the follow), and
// alerts for people with write access who saw the repository. Events from
// before it started aren't notified. The page lists them, marked new until
// it is opened, and the bell counts them.
func TestWatcherNotifies(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	get(t, c, srv.URL+"/r/acme/app/today") // octo is seen
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "before"})
	clockAdvances()
	w := newNotifyWatch(time.Now())
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc123"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "lint"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"}) // same head: one notification
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 43, Detail: "tests"}) // not followed
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c2"})
	app.notifyTick(ctx, w)
	app.notifyTick(ctx, w) // nothing new: nothing twice
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	kinds := map[string]int{}
	for _, it := range items {
		kinds[it.Kind]++
	}
	if len(items) != 2 || kinds[notify.KindCIRed] != 1 || kinds[notify.KindMainRed] != 1 {
		t.Fatalf("notifications %+v", items)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/today"); strings.Contains(b, `Notifications: `) {
		t.Fatal("the bell counts unread lines, not open items")
	}
	_, b := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(b, "Tests failed on #42 in acme/app.") || !strings.Contains(b, "Tests are failing on main in acme/app.") || !strings.Contains(b, ">New</span>") || !strings.Contains(b, `href="/r/acme/app/pr/42">Pull request #42 in acme/app</a>`) {
		t.Fatalf("page:\n%s", b)
	}
	// Opening the list doesn't mark it read: the page and the bell on every
	// page keep the same count until "Mark all read" is pressed.
	if _, b := get(t, c, srv.URL+"/notifications"); !strings.Contains(b, ">New</span>") || !strings.Contains(b, "Mark all read") {
		t.Fatal("opening the list changed what is unread")
	}
	clockAdvances()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/notifications/read", nil)
	req.Header.Set("Origin", srv.URL)
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if resp, err := cc.Do(req); err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mark all read: %v %v", resp, err)
	}
	if _, b := get(t, c, srv.URL+"/notifications"); strings.Contains(b, ">New</span>") || strings.Contains(b, "Mark all read") || strings.Contains(b, "Notifications: ") {
		t.Fatal("still unread after Mark all read")
	}
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 42})
	app.notifyTick(ctx, w)
	if fs, _ := st.Follows(ctx, 1, time.Now()); len(fs) != 0 {
		t.Fatalf("the follow didn't end at merge: %+v", fs)
	}
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 3 || items[0].Kind != notify.KindMerged {
		t.Fatalf("after the merge: %+v", items)
	}
}

// #858 review: "changes asked" reaches followers only from an account with
// write access now (anyone can review a public repository's pull
// requests); a read-only reviewer, or one whose access can't be read,
// notifies nobody. A follower who can't read the repository any more gets
// nothing, and can still unfollow a repository they can't open.
func TestWatcherTrustsOnlyWriters(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	ctx := context.Background()
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	w := newNotifyWatch(time.Now())
	clockAdvances()
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock() }
	set(func() { h.perm = "write" })
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Review, PR: 42, Agent: "rev", Detail: "changes_asked c1"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Review, PR: 42, Agent: "rando", Detail: "changes_asked c1"}) // lookup fails
	app.notifyTick(ctx, w)
	set(func() { h.perm = "read" })
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Review, PR: 42, Agent: "lead", Detail: "changes_asked c2"})
	app.notifyTick(ctx, w)
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	if len(items) != 1 || items[0].Text != "rev asked for changes on #42 in acme/app." {
		t.Fatalf("notifications %+v, want only rev's", items)
	}

	// octo can't be checked any more: their follow notifies nothing.
	set(func() { h.octo = "outage" })
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 1 {
		t.Fatalf("a follower whose access can't be read got %+v", items)
	}

	// A follow in a repository octo can't open can still be ended.
	if err := st.AddFollow(ctx, notify.Follow{Person: 1, Login: "octo", Repo: "acme/secret", PR: 5, Since: time.Now(), Ends: time.Now().Add(time.Hour)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, _ := pressFollowIn(t, c, srv.URL, "acme/secret", "follow", "5"); code != http.StatusNotFound {
		t.Fatalf("follow where octo can't see: %d, want 404", code)
	}
	if code, b := pressFollowIn(t, c, srv.URL, "acme/secret", "unfollow", "5"); code != http.StatusSeeOther {
		t.Fatalf("unfollow: %d %s", code, b)
	}
	if fs, _ := st.Followers(ctx, "acme/secret", 5, time.Now()); len(fs) != 0 {
		t.Fatalf("still following: %+v", fs)
	}
}

// #858 review: a change that happened before someone followed the pull
// request, or before they first opened the repository, isn't sent to them
// as new, even when the repository is new to the watcher. Changes after
// that are.
func TestWatcherSkipsOlderChanges(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	ctx := context.Background()
	w := newNotifyWatch(time.Now())
	app.notifyTick(ctx, w) // nobody watches acme/app yet
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "abc"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1"})
	clockAdvances()
	get(t, c, srv.URL+"/r/acme/app/today") // octo opens it for the first time
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 0 {
		t.Fatalf("changes from before the follow and the first look: %+v", items)
	}
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRPushed, PR: 42, Detail: "def"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c2"})
	app.notifyTick(ctx, w)
	items, _ := st.Items(ctx, 1, time.Time{}, 10)
	keys := map[string]bool{}
	for _, it := range items {
		keys[it.Key] = true
	}
	if len(items) != 2 || !keys["ci_red:42:def"] || !keys["main_red:c2"] {
		t.Fatalf("notifications %+v, want the two newer changes", items)
	}
}

// #858 review: a tick that stops early keeps the cursors of the
// repositories it didn't reach, and a repository new to the watcher starts
// from the last tick, not from when the server started.
func TestWatcherKeepsCursors(t *testing.T) {
	t.Parallel()

	_, app, _, st := notifySite(t)
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)
	w := newNotifyWatch(t0.Add(-time.Hour))
	w.last = t0
	w.cursor["acme/app"] = t0.Add(time.Minute)
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: time.Now()})
	_ = st.AddFollow(ctx, notify.Follow{Person: 1, Login: "octo", Repo: "acme/web", PR: 3, Since: time.Now(), Ends: time.Now().Add(time.Hour)}, time.Now())
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	before := time.Now()
	app.notifyTick(stopped, w)
	if got := w.cursor["acme/app"]; !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("acme/app's cursor %v, want it kept", got)
	}
	if got, ok := w.cursor["acme/web"]; !ok || !got.Equal(t0) {
		t.Fatalf("acme/web's cursor %v (%v), want the last tick %v", got, ok, t0)
	}
	if w.last.Before(before) {
		t.Fatalf("last tick %v not moved on", w.last)
	}
}

// #858 review: without the GitHub App, access is asked with the server's
// token, so alerts reach viewers who write there and follows people who
// still read it; an answer Mergepace can't get leaves them out.
func TestNotifyAccessWithoutApp(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	app.App = nil
	ctx := context.Background()
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock() }
	forget := func() { app.permMu.Lock(); app.perms = nil; app.permMu.Unlock() }
	start := time.Now()
	w := newNotifyWatch(start)
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "read", Seen: start})
	_ = st.AddFollow(ctx, notify.Follow{Person: 1, Login: "octo", Repo: "acme/app", PR: 42, Since: start, Ends: start.Add(time.Hour)}, start)
	clockAdvances()
	set(func() { h.octo = "write" })
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 42, Detail: "tests"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 2 {
		t.Fatalf("with write access: %+v, want the alert and the follow's change", items)
	}
	set(func() { h.octo = "read" })
	forget()
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c2"})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 2 {
		t.Fatalf("read access got an alert: %+v", items)
	}
	set(func() { h.octo = "outage" })
	forget()
	clockAdvances()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 42})
	app.notifyTick(ctx, w)
	if items, _ := st.Items(ctx, 1, time.Time{}, 10); len(items) != 2 {
		t.Fatalf("access unknown, still notified: %+v", items)
	}
}

// #858 review: a notification is dated when it is delivered, not when the
// tick started, so a person who opened their list during the tick still
// gets it as New (the bell counts it).
func TestWatcherDatesAtDelivery(t *testing.T) {
	t.Parallel()

	_, app, _, st := notifySite(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Hour)
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: start, First: start})
	w := newNotifyWatch(start)
	w.last = start
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1", At: start.Add(time.Minute)})
	clock := start.Add(2 * time.Minute)
	app.Now = func() time.Time { return clock }
	// The tick reads its time first; the person opens their list right
	// after, before the item is saved.
	read := clock.Add(10 * time.Second)
	_ = st.MarkRead(ctx, 1, read)
	calls := 0
	app.Now = func() time.Time {
		calls++
		if calls == 1 {
			return clock
		}
		return read.Add(5 * time.Second)
	}
	app.notifyTick(ctx, w)
	n, err := notify.Unread(ctx, st, 1, read.Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("unread %d (%v), want the item saved after the read", n, err)
	}
}

// #2028, item 4: a trusted reviewer account that isn't a bot asks for
// changes to followers only while it has write access, as the merge rules
// count it (#1652); an access lookup that fails counts as no (fail
// closed). A trusted bot counts with no lookup.
func TestReviewerWritesTrustedNonBot(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	cfg := app.Settings.Base
	cfg.Merge.Reviewers = []string{"Lead", "Rando", "Helper[bot]"}
	app.Settings = &settings.Store{Base: cfg}
	ctx := context.Background()
	set := func(f func()) { h.mu.Lock(); f(); h.mu.Unlock() }
	set(func() { h.perm = "read" })
	for login, want := range map[string]bool{"lead": false, "rando": false, "helper[bot]": true} {
		if got := app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), login, 42, keptReviewsOn(app, login, 42)); got != want {
			t.Errorf("read access: reviewerWritesOn(%s) = %v, want %v", login, got, want)
		}
	}
	set(func() { h.perm = "write" })
	if !app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "lead", 42, keptReviewsOn(app, "lead", 42)) {
		t.Error("a trusted account with write access didn't count")
	}
	set(func() { h.badPerm = "lead" })
	if app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "lead", 42, keptReviewsOn(app, "lead", 42)) {
		t.Error("a trusted account whose access can't be read counted")
	}
}

// #2926: a main_fixed alone ends the failing line with one "pass again"
// line; beside a main_green it adds no second line.
func TestWatcherMainFixedOneLine(t *testing.T) {
	t.Parallel()

	for _, withGreen := range []bool{false, true} {
		srv, app, c, st := notifySite(t)
		ctx := context.Background()
		get(t, c, srv.URL+"/r/acme/app/today") // octo is seen
		w := newNotifyWatch(time.Now())
		clockAdvances()
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1"})
		clockAdvances()
		if withGreen {
			app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "c2"})
		}
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainFixed, Detail: "tests pass on main again"})
		app.notifyTick(ctx, w)
		items, _ := st.Items(ctx, 1, time.Time{}, 10)
		kinds := map[string]int{}
		for _, it := range items {
			kinds[it.Kind]++
		}
		if len(items) != 2 || kinds[notify.KindMainRed] != 1 || kinds[notify.KindMainGreen] != 1 {
			t.Fatalf("with main_green %v: notifications %+v, want the failing line and one pass-again line", withGreen, items)
		}
	}
}
