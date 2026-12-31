// Package notifytest checks a notify.Store: every store (the database's,
// Memory) runs Run, so they behave the same.
package notifytest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
)

// T0 is the time the checks start from.
var T0 = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

var links = notify.Links{
	PR:   func(repo string, pr int) string { return fmt.Sprintf("https://host/%s/pull/%d", repo, pr) },
	Repo: func(repo string) string { return "/r/" + repo },
}

// Run checks a store; fresh makes an empty one for each check.
func Run(t *testing.T, fresh func(t *testing.T) notify.Store) {
	for name, check := range map[string]func(*testing.T, notify.Store){
		"deliver": deliver, "limits": limits, "list": listUnreadDigest, "clean": clean, "case": repoCase,
		"dated": datedAtDelivery, "follower access": followerAccess, "older changes": olderChanges, "looser replaces": looserReplaces,
		"looser by two people": looserByTwo,
	} {
		t.Run(name, func(t *testing.T) {
			// Each check has its own store, so the checks run in parallel: a
			// database store's setup and queries wait on the server, and that
			// wait overlaps (#5993).
			t.Parallel()
			check(t, fresh(t))
		})
	}
}

func follow(t *testing.T, st notify.Store, person int64, repo string, pr int) {
	t.Helper()
	if err := st.AddFollow(context.Background(), notify.Follow{Person: person, Login: "p", Repo: repo, PR: pr, Since: T0, Ends: T0.Add(notify.FollowFor)}, T0); err != nil {
		t.Fatal(err)
	}
}

// notify.Deliver: followers get changes on their pull request, once each; a merge
// ends the follows; alerts go only to people who write and saw the
// repository within notify.SeenFor, and their access now counts (an error leaves
// them out).
func deliver(t *testing.T, st notify.Store) {
	ctx := context.Background()
	follow(t, st, 1, "acme/app", 7)
	follow(t, st, 2, "Acme/App", 7)
	follow(t, st, 3, "acme/app", 8)
	red, _ := notify.FromEvent(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 7, At: T0}, "h", links)
	for range 2 {
		if _, err := notify.Deliver(ctx, st, red, notify.Recipients{}, T0); err != nil {
			t.Fatal(err)
		}
	}
	for p, want := range map[int64]int{1: 1, 2: 1, 3: 0} {
		if got, _ := st.Items(ctx, p, time.Time{}, 10); len(got) != want {
			t.Errorf("person %d: %d notifications, want %d", p, len(got), want)
		}
	}
	merged, _ := notify.FromEvent(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 7, At: T0}, "", links)
	if n, err := notify.Deliver(ctx, st, merged, notify.Recipients{}, T0); err != nil || n != 2 {
		t.Fatalf("merged: %d, %v", n, err)
	}
	if fs, _ := st.Followers(ctx, "acme/app", 7, T0); len(fs) != 0 {
		t.Fatalf("follows of a merged pull request still run: %+v", fs)
	}

	for _, v := range []notify.Viewer{
		{Person: 10, Repo: "acme/app", Access: "write", Seen: T0.Add(-time.Hour)},
		{Person: 11, Repo: "acme/app", Access: "read", Seen: T0},
		{Person: 12, Repo: "acme/app", Access: "admin", Seen: T0.Add(-notify.SeenFor - time.Hour)}, // too long ago
		{Person: 13, Repo: "acme/app", Access: "write", Seen: T0},                                  // lost access since
		{Person: 14, Repo: "acme/app", Access: "admin", Seen: T0},                                  // access unknown now
		{Person: 15, Repo: "acme/web", Access: "admin", Seen: T0},
	} {
		if err := st.SeeRepo(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	now := map[int64]string{10: "write", 11: "read", 12: "admin", 13: "read"}
	r := notify.Recipients{Access: func(_ context.Context, v notify.Viewer) (string, error) {
		if a, ok := now[v.Person]; ok {
			return a, nil
		}
		return "", errors.New("the code host didn't answer")
	}}
	alert, _ := notify.FromEvent(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1", At: T0}, "", links)
	if n, err := notify.Deliver(ctx, st, alert, r, T0); err != nil || n != 1 {
		t.Fatalf("alert: %d, %v", n, err)
	}
	if got, _ := st.Items(ctx, 10, time.Time{}, 10); len(got) != 1 || got[0].Kind != notify.KindMainRed {
		t.Fatalf("the writer got %+v", got)
	}
	sec := notify.Draft{Item: notify.Item{Repo: "acme/app", Kind: notify.KindSecurity, Text: "Security finding in acme/app: open Mergepace", Key: "sec:1", At: T0}, To: notify.Admins}
	now[14] = "admin"
	if n, _ := notify.Deliver(ctx, st, sec, r, T0); n != 1 {
		t.Fatalf("security notice reached %d people, want 1 (the admin)", n)
	}
}

// A notification is dated when it is delivered, not when the thing
// happened: a pull request stuck since before the person last opened their
// list still counts as new, for the bell and the digest.
func datedAtDelivery(t *testing.T, st notify.Store) {
	ctx := context.Background()
	follow(t, st, 1, "acme/app", 7)
	if err := st.MarkRead(ctx, 1, T0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	d, ok := notify.FromStuck("acme/app", notify.Stuck{Kind: "review_waiting", Ref: "PR #7", Why: "waits", Since: T0.Add(-time.Hour)}, links)
	if !ok {
		t.Fatal("no draft")
	}
	at := T0.Add(2 * time.Hour)
	if n, err := notify.Deliver(ctx, st, d, notify.Recipients{}, at); err != nil || n != 1 {
		t.Fatalf("delivered %d, %v", n, err)
	}
	if n, err := notify.Unread(ctx, st, 1, at); err != nil || n != 1 {
		t.Fatalf("unread %d, %v; want 1", n, err)
	}
	items, err := notify.List(ctx, st, 1, 10, at)
	if err != nil || len(items) != 1 || !items[0].New || !items[0].At.Equal(at) {
		t.Fatalf("list %+v, %v", items, err)
	}
	if got, err := notify.ForDigest(ctx, st, 1, T0.Add(time.Hour), at); err != nil || len(got) != 1 {
		t.Fatalf("digest %d, %v; want 1", len(got), err)
	}
}

// Followers' access counts now, as for alerts: someone who can't read the
// repository any more, or whose access can't be checked, gets nothing.
func followerAccess(t *testing.T, st notify.Store) {
	ctx := context.Background()
	for p := int64(1); p <= 4; p++ {
		follow(t, st, p, "acme/app", 7)
	}
	now := map[int64]string{1: "read", 2: "write", 3: "none"} // 4: the code host doesn't answer
	r := notify.Recipients{Access: func(_ context.Context, v notify.Viewer) (string, error) {
		if v.Repo != "acme/app" {
			t.Errorf("asked about %q", v.Repo)
		}
		if a, ok := now[v.Person]; ok {
			return a, nil
		}
		return "", errors.New("the code host didn't answer")
	}}
	red, _ := notify.FromEvent(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 7, At: T0}, "h", links)
	if n, err := notify.Deliver(ctx, st, red, r, T0); err != nil || n != 2 {
		t.Fatalf("delivered %d, %v; want 2", n, err)
	}
	for p, want := range map[int64]int{1: 1, 2: 1, 3: 0, 4: 0} {
		if got, _ := st.Items(ctx, p, time.Time{}, 10); len(got) != want {
			t.Errorf("person %d: %d notifications, want %d", p, len(got), want)
		}
	}
}

// Limits: a person keeps their newest notify.MaxPerPerson notifications, and
// follows at most notify.MaxFollows pull requests at once; renewing one they
// follow is fine, and an ended follow frees its place.
func limits(t *testing.T, st notify.Store) {
	ctx := context.Background()
	var items []notify.Item
	for i := range notify.MaxPerPerson + 20 {
		items = append(items, notify.Item{Person: 1, Repo: "acme/app", Kind: notify.KindCIRed, Key: fmt.Sprint(i), At: T0.Add(time.Duration(i) * time.Second)})
	}
	if _, err := st.AddItems(ctx, items); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Items(ctx, 1, time.Time{}, 1000)
	if len(got) != notify.MaxPerPerson || got[0].Key != fmt.Sprint(notify.MaxPerPerson+19) || got[len(got)-1].Key != "20" {
		t.Fatalf("%d kept, newest %q, oldest %q", len(got), got[0].Key, got[len(got)-1].Key)
	}
	for pr := 1; pr <= notify.MaxFollows; pr++ {
		follow(t, st, 1, "acme/app", pr)
	}
	f := notify.Follow{Person: 1, Repo: "acme/app", PR: 999, Since: T0, Ends: T0.Add(notify.FollowFor)}
	if err := st.AddFollow(ctx, f, T0); !errors.Is(err, notify.ErrTooManyFollows) {
		t.Fatalf("follow %d: %v", notify.MaxFollows+1, err)
	}
	follow(t, st, 1, "ACME/app", 3) // renewing one already followed
	if ok, _ := st.EndFollow(ctx, 1, "acme/app", 3); !ok {
		t.Fatal("EndFollow found nothing")
	}
	if err := st.AddFollow(ctx, f, T0); err != nil {
		t.Fatal(err)
	}
	// After notify.FollowFor, follows have ended by themselves.
	if fs, _ := st.Follows(ctx, 1, T0.Add(notify.FollowFor+time.Second)); len(fs) != 0 {
		t.Fatalf("%d follows still run after %s", len(fs), notify.FollowFor)
	}
}

// notify.List marks what came after the person last opened it; notify.Unread counts
// those; notify.ForDigest gives the items since a time, oldest first; nothing
// older than notify.KeepFor is shown.
func listUnreadDigest(t *testing.T, st notify.Store) {
	ctx := context.Background()
	now := T0.Add(notify.KeepFor)
	_, _ = st.AddItems(ctx, []notify.Item{
		{Person: 1, Repo: "a/b", Key: "old", At: T0.Add(-time.Hour)},
		{Person: 1, Repo: "a/b", Key: "1", At: now.Add(-3 * time.Hour)},
		{Person: 1, Repo: "a/b", Key: "2", At: now.Add(-2 * time.Hour)},
		{Person: 1, Repo: "a/b", Key: "3", At: now.Add(-time.Hour)},
	})
	if n, _ := notify.Unread(ctx, st, 1, now); n != 3 {
		t.Fatalf("unread %d, want 3 (the old one is past notify.KeepFor)", n)
	}
	_ = st.MarkRead(ctx, 1, now.Add(-2*time.Hour))
	list, _ := notify.List(ctx, st, 1, 0, now)
	if len(list) != 3 || !list[0].New || list[1].New || list[2].New {
		t.Fatalf("list %+v", list)
	}
	if n, _ := notify.Unread(ctx, st, 1, now); n != 1 {
		t.Fatalf("unread %d after reading, want 1", n)
	}
	d, _ := notify.ForDigest(ctx, st, 1, now.Add(-150*time.Minute), now)
	if len(d) != 2 || d[0].Key != "2" || d[1].Key != "3" {
		t.Fatalf("digest %+v", d)
	}
}

// Clean drops notifications past notify.KeepFor, ended follows and old views.
func clean(t *testing.T, st notify.Store) {
	ctx := context.Background()
	_, _ = st.AddItems(ctx, []notify.Item{{Person: 1, Repo: "a/b", Key: "x", At: T0}})
	follow(t, st, 1, "a/b", 1)
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Repo: "a/b", Seen: T0})
	later := T0.Add(notify.KeepFor + time.Hour)
	_ = st.Clean(ctx, later)
	if got, _ := st.Items(ctx, 1, time.Time{}, 10); len(got) != 0 {
		t.Fatal("old notification kept")
	}
	if rs, _ := st.FollowedRepos(ctx, T0); len(rs) != 0 {
		t.Fatal("ended follow kept")
	}
	if rs, _ := st.ViewedRepos(ctx, time.Time{}); len(rs) != 0 {
		t.Fatal("old view kept")
	}
}

// Repository names compare in any case; the same key in another
// repository is another notification.
func repoCase(t *testing.T, st notify.Store) {
	ctx := context.Background()
	n, err := st.AddItems(ctx, []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindMainRed, Text: "x", Key: "k", At: T0},
		{Person: 1, Repo: "ACME/App", Kind: notify.KindMainRed, Text: "x", Key: "k", At: T0},
		{Person: 1, Repo: "acme/web", Kind: notify.KindMainRed, Text: "x", Key: "k", At: T0},
	})
	if err != nil || n != 2 {
		t.Fatalf("added %d, %v; want 2", n, err)
	}
	follow(t, st, 1, "acme/app", 3)
	if fs, _ := st.Followers(ctx, "ACME/APP", 0, T0); len(fs) != 1 || fs[0].PR != 3 {
		t.Fatalf("followers %+v", fs)
	}
	if rs, _ := st.FollowedRepos(ctx, T0); len(rs) != 1 {
		t.Fatalf("followed repos %v", rs)
	}
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "a", Repo: "acme/app", Access: "read", Seen: T0})
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "a", Repo: "Acme/App", Access: "write", Seen: T0.Add(time.Minute)})
	vs, _ := st.Viewers(ctx, "acme/APP", T0)
	if len(vs) != 1 || vs[0].Access != "write" {
		t.Fatalf("viewers %+v", vs)
	}
	if err := st.MarkRead(ctx, 1, T0); err != nil {
		t.Fatal(err)
	}
	_ = st.MarkRead(ctx, 1, T0.Add(-time.Hour)) // never back
	if at, _ := st.ReadUntil(ctx, 1); !at.Equal(T0) {
		t.Fatalf("read until %v", at)
	}
	if at, _ := st.ReadUntil(ctx, 2); !at.IsZero() {
		t.Fatalf("never read: %v", at)
	}
}

// olderChanges: a change that happened before someone followed the pull
// request, or before they first opened the repository, isn't delivered to
// them; a Stuck now item (still true now) is. The store keeps a viewer's
// first look across later ones.
func olderChanges(t *testing.T, st notify.Store) {
	ctx := context.Background()
	follow(t, st, 1, "acme/app", 42) // since T0
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 2, Login: "b", Repo: "acme/app", Access: "write", Seen: T0})
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 2, Login: "b", Repo: "acme/app", Access: "write", Seen: T0.Add(time.Hour)})
	if vs, _ := st.Viewers(ctx, "acme/app", T0); len(vs) != 1 || !vs[0].First.Equal(T0) || !vs[0].Seen.Equal(T0.Add(time.Hour)) {
		t.Fatalf("viewers %+v, want first look T0 kept", vs)
	}
	now := T0.Add(2 * time.Hour)
	for _, e := range []events.Event{
		{Repo: "acme/app", Kind: events.CIFailed, PR: 42, At: T0.Add(-time.Minute)},
		{Repo: "acme/app", Kind: events.MainRed, Detail: "old", At: T0.Add(-time.Minute)},
	} {
		d, _ := notify.FromEvent(e, "h1", links)
		if n, err := notify.Deliver(ctx, st, d, notify.Recipients{}, now); err != nil || n != 0 {
			t.Fatalf("%s from before: delivered %d, %v", e.Kind, n, err)
		}
	}
	for _, e := range []events.Event{
		{Repo: "acme/app", Kind: events.CIFailed, PR: 42, At: T0.Add(time.Minute)},
		{Repo: "acme/app", Kind: events.MainRed, Detail: "new", At: T0.Add(time.Minute)},
	} {
		d, _ := notify.FromEvent(e, "h2", links)
		if n, err := notify.Deliver(ctx, st, d, notify.Recipients{}, now); err != nil || n != 1 {
			t.Fatalf("%s from after: delivered %d, %v", e.Kind, n, err)
		}
	}
	d, _ := notify.FromStuck("acme/app", notify.Stuck{Kind: "no_review", Ref: "PR #42", Why: "no review", Since: T0.Add(-time.Hour)}, links)
	if n, err := notify.Deliver(ctx, st, d, notify.Recipients{}, now); err != nil || n != 1 {
		t.Fatalf("stuck since before the follow: delivered %d, %v", n, err)
	}
}

// looserReplaces: ten looser changes to one setting leave one notice for
// the person, the newest; another setting's notice, another person's and
// other kinds stay (#3771).
func looserReplaces(t *testing.T, st notify.Store) {
	ctx := context.Background()
	for i := 0; i < 10; i++ {
		at := T0.Add(time.Duration(i) * time.Minute)
		d, ok := notify.SettingsLooser("acme/app", "octo", "Agent starts a day", fmt.Sprintf("Agent starts a day: %d → %d", i, i+1), at, links)
		if !ok {
			t.Fatal("no notice")
		}
		other, _ := notify.SettingsLooser("acme/app", "octo", "Reviewers at once", "Reviewers at once: 1 → 2", at.Add(time.Second), links)
		for _, p := range []int64{1, 2} {
			it := d.Item
			it.Person, it.At = p, at
			if _, err := st.AddItems(ctx, []notify.Item{it}); err != nil {
				t.Fatal(err)
			}
		}
		if i == 0 {
			o := other.Item
			o.Person, o.At = 1, at.Add(time.Second)
			if _, err := st.AddItems(ctx, []notify.Item{o, {Person: 1, Repo: "acme/app", Kind: notify.KindMerged, At: at, Key: "merged:1"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, p := range []int64{1, 2} {
		items, err := st.Items(ctx, p, T0.Add(-time.Hour), notify.MaxPerPerson)
		if err != nil {
			t.Fatal(err)
		}
		starts, total := 0, len(items)
		for _, it := range items {
			if it.Kind == notify.KindSettingsLooser && strings.Contains(it.Text, "Agent starts") {
				starts++
				if !strings.Contains(it.Text, "9 → 10") {
					t.Errorf("person %d kept %q, want the newest", p, it.Text)
				}
			}
		}
		want := 1
		if p == 1 {
			want = 3
		}
		if starts != 1 || total != want {
			t.Errorf("person %d: %d starts notices of %d, want 1 of %d: %+v", p, starts, total, want, items)
		}
	}
}

// looserByTwo: two admins make the same setting looser, one after the other.
// Each is asked about the other's change and not about their own, whichever
// came last, until they answer.
func looserByTwo(t *testing.T, st notify.Store) {
	ctx := context.Background()
	logins := map[int64]string{1: "ann", 2: "bo"}
	now := T0.Add(time.Hour)
	for i, p := range []int64{1, 2} {
		at := T0.Add(time.Duration(i) * time.Minute)
		d, ok := notify.SettingsLooser("acme/app", logins[p], "Agent starts a day", fmt.Sprintf("Agent starts a day: %d → %d", i+1, i+2), at, links)
		if !ok {
			t.Fatal("no notice")
		}
		for to := range logins {
			it := d.Item
			it.Person = to
			if _, err := st.AddItems(ctx, []notify.Item{it}); err != nil {
				t.Fatal(err)
			}
		}
	}
	asked := func(p int64) []notify.Item {
		t.Helper()
		items, err := notify.List(ctx, st, p, 100, now)
		if err != nil {
			t.Fatal(err)
		}
		var out []notify.Item
		for _, it := range items {
			if !notify.OwnLooser(it, logins[p]) {
				out = append(out, it)
			}
		}
		return out
	}
	for p, by := range map[int64]string{1: "bo", 2: "ann"} {
		if got := asked(p); len(got) != 1 || !strings.HasPrefix(got[0].Text, by+" made a rule less strict") {
			t.Fatalf("%s is asked %+v, want %s's change", logins[p], got, by)
		}
	}
	if ok, err := notify.Keep(ctx, st, 2, asked(2)[0].ID, now); !ok || err != nil {
		t.Fatalf("Keep it: %v, %v", ok, err)
	}
	if got := asked(2); len(got) != 0 {
		t.Errorf("answered, but still asked: %+v", got)
	}
	if got := asked(1); len(got) != 1 {
		t.Errorf("one person's answer cleared the other's: %+v", got)
	}
}
