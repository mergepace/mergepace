package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// #840, item 2: without the GitHub App, review authors' access is asked of
// the code host as the merge rules ask it, and "maintain" counts: a
// maintainer's review ends a hand-out, a reader's doesn't.
func TestReviewCountsWithoutTheApp(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		perm := map[string]string{"keeper": "maintain", "boss": "admin", "dev": "write", "reader": "read"}[path.Base(path.Dir(r.URL.Path))]
		if perm == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"permission":%q,"user":{"id":1}}`, perm)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = nil
	for _, l := range []string{"keeper", "boss", "dev", "reader", "nobody"} {
		app.Events.Add(events.Event{At: *now, Repo: "acme/app", Kind: events.Review, PR: 8, Agent: l, Detail: "approved bbb111222233"})
	}
	counts := app.reviewCounts(context.Background(), "acme/app", app.Events.KeptLonger("acme/app"), *now)
	for l, want := range map[string]bool{"keeper": true, "boss": true, "dev": true, "reader": false, "nobody": false} {
		if counts(l, 42) != want {
			t.Errorf("counts(%s) = %v, want %v", l, !want, want)
		}
	}
}

// For the pace (#1647), a review counts as a reviewer's from a trusted
// reviewer or an account with write access, not from a reader. Access
// that can't be found out (a lookup error, or past maxReviewChecks
// authors) counts as a reviewer's, and answers are cached: a second
// snapshot asks the code host nothing again.
func TestPaceReviewCounts(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	var asked atomic.Int32
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		login := path.Base(path.Dir(r.URL.Path))
		switch {
		case login == "flaky":
			http.Error(w, "down", http.StatusInternalServerError)
		case login == "dev":
			fmt.Fprint(w, `{"permission":"write","user":{"id":1}}`)
		default:
			fmt.Fprint(w, `{"permission":"read","user":{"id":1}}`)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = nil
	app.Config.Merge.Reviewers = []string{"Helper[bot]"}

	logins := []string{"helper[bot]", "dev", "reader", "flaky"}
	for i := len(logins); i <= maxReviewChecks+1; i++ {
		logins = append(logins, fmt.Sprintf("reader%d", i))
	}
	logins = append(logins, "late") // past the cap: not looked up
	counts := app.PaceReviewCounts(context.Background(), "acme/app", logins)
	for l, want := range map[string]bool{"helper[bot]": true, "Dev": true, "reader": false, "flaky": true, "late": true} {
		if counts(l, 42) != want {
			t.Errorf("counts(%s) = %v, want %v", l, !want, want)
		}
	}
	first := asked.Load()
	if first == 0 {
		t.Fatal("no access was looked up")
	}
	again := app.PaceReviewCounts(context.Background(), "acme/app", []string{"dev", "reader"})
	if !again("dev", 42) || again("reader", 42) || asked.Load() != first {
		t.Fatalf("a second snapshot asked the code host %d more times, want 0", asked.Load()-first)
	}
}

// #1952: approvedAs matches a binding's key or connector account with the
// approvals of the head that may count, under any name, and never a key
// with a connector account.
func TestApprovedAs(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ans := waitingAnswer(8, "bbb111")
	for _, a := range []approvals.Approval{
		{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "octo/first", MakerID: 1},
		{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "first", TokenNonce: "n1", MakerID: 2},
		{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "grouped", TokenNonce: "n2", MakerID: 2, Group: "g1"},
		{Repo: "acme/app", PR: 8, SHA: "bbb111", Agent: "bare"}, // doesn't count
		{Repo: "acme/app", PR: 8, SHA: "aaa000", Agent: "octo/old", MakerID: 3},
	} {
		app.Approvals.Add(a)
	}
	for _, c := range []struct {
		name string
		b    binding
		want bool
	}{
		{"the account that approved", binding{maker: 1, connector: true}, true},
		{"another account", binding{maker: 2, connector: true}, false},
		{"an account that approved an older head", binding{maker: 3, connector: true}, false},
		{"the key that approved", binding{nonce: "n1", maker: 2}, true},
		{"another key of the same maker", binding{nonce: "n9", maker: 2}, false},
		{"a key of the group that approved", binding{nonce: "n3", maker: 2, group: "g1", grouped: true}, true},
		{"a key named like an account", binding{nonce: "account:1", maker: 1}, false},
		{"no key", binding{}, false},
	} {
		if got := app.approvedAs(context.Background(), ans, c.b); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// #2028, item 4: as in the merge rules (#1652), a trusted reviewer account
// that isn't a bot counts only once a write lookup confirms it: without
// write access, or when the lookup fails, its review doesn't end a
// hand-out (fail closed). A trusted bot still counts with no lookup. For
// the pace an unknown answer stays on the pace's safe side.
func TestReviewersCountTrustedNonBot(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	var asked sync.Map
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login := path.Base(path.Dir(r.URL.Path))
		asked.Store(login, true)
		switch login {
		case "flaky":
			http.Error(w, "down", http.StatusInternalServerError)
		case "boss":
			fmt.Fprint(w, `{"permission":"write","user":{"id":1}}`)
		default:
			fmt.Fprint(w, `{"permission":"read","user":{"id":1}}`)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = nil
	app.Config.Merge.Reviewers = []string{"Lead", "Boss", "Flaky", "Helper[bot]"}

	logins := []string{"lead", "boss", "flaky", "helper[bot]"}
	counts := app.reviewersCount(context.Background(), "acme/app", logins, reviewsOf(nil), false)
	for l, want := range map[string]bool{"lead": false, "Boss": true, "flaky": false, "helper[bot]": true} {
		if counts(l, 42) != want {
			t.Errorf("hand-outs: counts(%s) = %v, want %v", l, !want, want)
		}
	}
	if _, ok := asked.Load("helper[bot]"); ok {
		t.Error("a trusted bot's access was looked up")
	}
	pace := app.PaceReviewCounts(context.Background(), "acme/app", logins)
	for l, want := range map[string]bool{"lead": false, "boss": true, "flaky": true, "helper[bot]": true} {
		if pace(l, 42) != want {
			t.Errorf("pace: counts(%s) = %v, want %v", l, !want, want)
		}
	}
}

// #2124, item 6: with Only another person on, as in the merge rules, a
// review by one of who built a pull request doesn't end its hand-out, mark
// it reviewed for the pace or reach its followers; the same account's
// review of another pull request still counts. Builders not known: the
// hand-out stays, the pace counts it, and no notification is sent. #2181:
// builders are matched by account ID first (a renamed builder), and only
// for the head they were kept for.
func TestReviewersCountLeavesOutBuilders(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ids := map[string]int{"dev": 7, "dev-renamed": 7, "boss": 8}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login := path.Base(path.Dir(r.URL.Path))
		fmt.Fprintf(w, `{"permission":"write","user":{"id":%d}}`, ids[login])
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = nil
	app.Config.Merge.Reviewers = []string{"Helper[bot]"}
	app.Config.Merge.Review.OtherPerson = true
	now := app.Now()
	const head = "aaaa1111bbbb2222"
	built := func(pr int, logins map[string]bool, ids map[int64]bool) {
		app.noteBuilders("acme/app", pr, builtFor{head: head, logins: logins, ids: ids}, true, now)
	}
	built(42, map[string]bool{"Dev": true}, map[int64]bool{7: true})
	built(43, nil, nil)
	built(45, map[string]bool{"lead": true}, nil)
	// Each review is on the head its builders were kept for, but on #45,
	// boss's is on a newer one (pushed since the decision).
	for _, r := range []struct {
		login, commit string
		pr            int
	}{{"dev", head[:12], 42}, {"dev-renamed", head[:12], 42}, {"boss", head[:12], 42}, {"dev", head[:12], 43}, {"boss", "cccc3333dddd", 44}, {"boss", "cccc3333dddd", 45}} {
		app.Events.Add(events.Event{At: now.Add(time.Second), Repo: "acme/app", Kind: events.Review, PR: r.pr, Agent: r.login, Detail: "approved " + r.commit})
	}
	reviews := app.Events.KeptLonger("acme/app")

	logins := []string{"dev", "boss", "dev-renamed"}
	counts := app.reviewersCount(context.Background(), "acme/app", logins, reviewsOf(reviews), false)
	pace := app.PaceReviewCounts(context.Background(), "acme/app", logins)
	ctx := context.Background()
	for _, c := range []struct {
		login     string
		pr        int
		hand, sum bool // hand-outs, pace
		notify    bool
	}{
		{"DEV", 42, false, false, false},         // built #42
		{"dev-renamed", 42, false, false, false}, // built #42, by account ID
		{"dev", 43, true, true, true},            // didn't build #43
		{"boss", 42, true, true, true},
		{"boss", 44, false, true, false}, // #44's builders aren't known
		{"boss", 45, false, true, false}, // #45's are kept for another head
	} {
		if got := counts(c.login, c.pr); got != c.hand {
			t.Errorf("hand-outs: %s on #%d = %v, want %v", c.login, c.pr, got, c.hand)
		}
		if got := pace(c.login, c.pr); got != c.sum {
			t.Errorf("pace: %s on #%d = %v, want %v", c.login, c.pr, got, c.sum)
		}
		if got := app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), c.login, c.pr, keptReviewsOn(app, c.login, c.pr)); got != c.notify {
			t.Errorf("notify: %s on #%d = %v, want %v", c.login, c.pr, got, c.notify)
		}
	}
	// A decision that couldn't read who built it forgets them.
	app.noteBuilders("acme/app", 42, builtFor{}, false, now)
	if counts := app.reviewersCount(ctx, "acme/app", logins, reviewsOf(reviews), false); counts("boss", 42) {
		t.Error("hand-outs: builders forgotten, still counted")
	}
	// With the option off, builders don't matter.
	app.Config.Merge.Review.OtherPerson = false
	built(42, map[string]bool{"dev": true}, nil)
	if counts := app.reviewersCount(ctx, "acme/app", logins, reviewsOf(reviews), false); !counts("dev", 42) {
		t.Error("off: a builder's review doesn't count")
	}
	if !app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "dev", 42, keptReviewsOn(app, "dev", 42)) {
		t.Error("off: a builder's review doesn't notify")
	}
}

// #2124: settings that can't be read count Only another person as on with
// no builder known (fail closed): a writer's review doesn't end a hand-out
// or notify, and counts for the pace (holds builders).
func TestReviewersCountSettingsUnreadable(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.ClaimMinutes = 60 })
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"permission":"write","user":{"id":1}}`)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = nil
	ctx := context.Background()
	if !app.reviewersCount(ctx, "acme/app", []string{"dev"}, reviewsOf(nil), false)("dev", 42) || !app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "dev", 42, keptReviewsOn(app, "dev", 42)) {
		t.Fatal("readable, option off: a writer's review doesn't count")
	}
	h.set("acme/app", "")
	if _, err := app.policyChecked(ctx, "acme/app"); !settingsStop(err) {
		t.Fatalf("settings readable: %v", err)
	}
	if app.reviewersCount(ctx, "acme/app", []string{"dev"}, reviewsOf(nil), false)("dev", 42) {
		t.Error("hand-outs: a review counts with settings unreadable")
	}
	if !app.PaceReviewCounts(ctx, "acme/app", []string{"dev"})("dev", 42) {
		t.Error("pace: a review doesn't hold builders with settings unreadable")
	}
	if app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "dev", 42, keptReviewsOn(app, "dev", 42)) {
		t.Error("notify: a review notifies with settings unreadable")
	}
}

// #2259: with the GitHub App, an account's write access and its account
// ID come from one lookup (permissionWithID), and an ID the answer didn't
// name is looked up only for a writer no builder's login matches on a
// pull request they reviewed (needsID). The reviews are read only while
// Only another person is on. The answers stay as before.
func TestReviewersCountLooksUpLess(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	// rev and lead (IDs 5 and 9) as prHost answers them; dev and boss
	// with write access and no account ID in the answer.
	var mu sync.Mutex
	lookups := map[string]int{}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/collaborators/"); ok {
			login := strings.TrimSuffix(rest, "/permission")
			mu.Lock()
			lookups[login]++
			mu.Unlock()
			if login == "dev" || login == "boss" {
				fmt.Fprint(w, `{"permission":"write","user":{}}`)
				return
			}
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	key := testAppKey(t)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	cfg := app.Settings.Base
	cfg.Merge.Review.OtherPerson = true
	app.Settings = &settings.Store{Base: cfg}
	now := app.Now()
	const head = "aaaa1111bbbb2222"
	app.noteBuilders("acme/app", 42, builtFor{head: head, logins: map[string]bool{"rev": true, "dev": true}, ids: map[int64]bool{5: true}}, true, now)
	app.noteBuilders("acme/app", 43, builtFor{head: head, logins: map[string]bool{"someone": true}, ids: map[int64]bool{77: true}}, true, now)
	for _, r := range []struct {
		login string
		pr    int
	}{{"rev", 42}, {"lead", 42}, {"dev", 42}, {"boss", 42}, {"rev", 43}} {
		app.Events.Add(events.Event{At: now.Add(time.Second), Repo: "acme/app", Kind: events.Review, PR: r.pr, Agent: r.login, Detail: "approved " + head[:12]})
	}
	ctx := context.Background()
	reads := 0
	reviews := func() []events.Event { reads++; return app.Events.KeptLonger("acme/app") }

	// Notifications first: one lookup gives lead's access and ID.
	if !app.reviewerWritesOn(ctx, "acme/app", app.repoIDOnce(ctx, "acme/app"), "lead", 42, keptReviewsOn(app, "lead", 42)) {
		t.Error("notify: lead's review on #42 doesn't count")
	}
	mu.Lock()
	if lookups["lead"] != 1 {
		t.Errorf("notify: lead looked up %d times, want once", lookups["lead"])
	}
	mu.Unlock()

	counts := app.reviewersCount(ctx, "acme/app", []string{"rev", "lead", "dev", "boss"}, reviews, false)
	for _, c := range []struct {
		login string
		pr    int
		want  bool
	}{
		{"rev", 42, false}, // built #42
		{"dev", 42, false}, // built #42, by login
		{"lead", 42, true},
		{"boss", 42, false}, // no ID to tell: not known
		{"rev", 43, true},   // ID 5 didn't build #43
	} {
		if got := counts(c.login, c.pr); got != c.want {
			t.Errorf("%s on #%d = %v, want %v", c.login, c.pr, got, c.want)
		}
	}
	mu.Lock()
	// rev, lead: the access answer named the ID; lead's was kept from
	// notifications. dev: matched by login, no ID asked. boss: the access
	// answer named none, so the ID is asked once more.
	want := map[string]int{"rev": 1, "lead": 1, "dev": 1, "boss": 2}
	for login, n := range want {
		if lookups[login] != n {
			t.Errorf("%s looked up %d times, want %d", login, lookups[login], n)
		}
	}
	mu.Unlock()
	if reads != 1 {
		t.Errorf("rule on: reviews read %d times, want once", reads)
	}

	cfg.Merge.Review.OtherPerson = false
	app.Settings = &settings.Store{Base: cfg}
	reads = 0
	if counts := app.reviewersCount(ctx, "acme/app", []string{"rev"}, reviews, false); !counts("rev", 42) {
		t.Error("off: a builder's review doesn't count")
	}
	if reads != 0 {
		t.Errorf("rule off: reviews read %d times, want none", reads)
	}
}

// #2270 item 6: reviewersCount reads the repository's ID once, for the
// merge rules and for who built each pull request alike.
func TestReviewersCountReadsRepoIDOnce(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) {
		p := mergerule.Default()
		p.Review.OtherPerson = true
		p.Reviewers = []string{"trusted[bot]"}
		st.Merge = &p
	})
	ctx := context.Background()
	app.noteBuilders("acme/app", 42, builtFor{repoID: app.readRepoID(ctx, "acme/app").key(), head: "abc1234def", logins: map[string]bool{"dev": true}}, true, app.Now())
	reviews := []events.Event{{At: app.Now(), Repo: "acme/app", Kind: events.Review, PR: 42, Agent: "trusted[bot]", Detail: "approved abc1234"}}
	h.mu.Lock()
	before := h.n
	h.mu.Unlock()
	if !app.reviewersCount(ctx, "acme/app", []string{"trusted[bot]"}, reviewsOf(reviews), false)("trusted[bot]", 42) {
		t.Fatal("the trusted reviewer's review on #42 doesn't count")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := h.n - before; n != 1 {
		t.Errorf("the ID read %d times in one reviewersCount, want once", n)
	}
}

// With the permission cache full of one organization's answers, another
// organization's answer is still kept.
func TestPermCacheEvictsPerOrganization(t *testing.T) {
	t.Parallel()

	c := newPermCache()
	now := time.Now()
	c.m.Put("small/app\x00octo", hostAnswer{perm: "write", id: 1, at: now})
	for i := 0; i < permCacheMax+5; i++ {
		c.m.Put(fmt.Sprintf("big/app\x00user%d", i), hostAnswer{perm: "read", at: now})
	}
	if n := c.m.Len(); n > permCacheMax {
		t.Fatalf("kept %d; want at most %d", n, permCacheMax)
	}
	if _, ok := c.m.Get("small/app\x00octo"); !ok {
		t.Error("the other organization's answer was dropped")
	}
	if _, ok := c.m.Get("big/app\x00user0"); ok {
		t.Error("big's oldest answer was kept past the cap")
	}
}

// The remembered write access of hand-outs evicts per organization too.
func TestHandOutBindingMemoEvictsPerOrganization(t *testing.T) {
	t.Parallel()

	var m bindingMemo
	reads := m.cache()
	now := time.Now()
	reads.Put("small/app\x00n1", now)
	for i := 0; i < handOutBindingMax+5; i++ {
		reads.Put(fmt.Sprintf("big/app\x00n%d", i), now)
	}
	if _, ok := m.cache().Get("small/app\x00n1"); !ok {
		t.Error("the other organization's answer was dropped")
	}
	if n := reads.Len(); n > handOutBindingMax {
		t.Fatalf("kept %d; want at most %d", n, handOutBindingMax)
	}
}

// A permission read that failed isn't kept: asking again reads again.
func TestHostAccountFailedReadNotCached(t *testing.T) {
	app, _ := approvedSite(t, true)
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	for i := 0; i < 2; i++ {
		if p, _, err := app.hostAccount(context.Background(), "acme/app", "octo"); err == nil || p != "" {
			t.Fatalf("read %d: %q, %v; want an error and no access", i, p, err)
		}
	}
	if n := calls.Load(); n < 2 {
		t.Fatalf("%d reads for 2 asks; the failure was served from the cache", n)
	}
}
