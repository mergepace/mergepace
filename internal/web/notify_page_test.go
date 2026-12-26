package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/notify"
)

func TestNotificationsOff(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	if app.Notify != nil {
		t.Fatal("notifications on without a store")
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); strings.Contains(b, `href="/notifications"`) || strings.Contains(b, ">Follow</button>") {
		t.Fatal("bell or Follow without notifications")
	}
	if _, b := get(t, c, srv.URL+"/notifications"); !strings.Contains(b, "Notifications need sign-in with GitHub and Mergepace&#39;s database") {
		t.Fatalf("off page:\n%s", b)
	}
}

// hxPost sends a form as htmx does (HX-Request) and returns the answer.
func hxPost(t *testing.T, c *http.Client, site, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestNotificationsPressesSwapOnlyTheBlock(t *testing.T) {
	t.Parallel()

	srv, _, c, st := notifySite(t)
	if code, _ := pressFollow(t, c, srv.URL, "follow", "42"); code != http.StatusSeeOther {
		t.Fatalf("follow: %d", code)
	}
	_, page := get(t, c, srv.URL+"/notifications")
	for _, want := range []string{`method="post" action="/r/acme/app/unfollow"`, `hx-post="/r/acme/app/unfollow"`, `hx-target="#notes"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q:\n%s", want, page)
		}
	}
	resp, b := hxPost(t, c, srv.URL, "/r/acme/app/unfollow", url.Values{"pr": {"42"}, "from": {"notifications"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("unfollow: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if strings.Contains(b, "<html") || !strings.Contains(b, `id="notes"`) || strings.Contains(b, "Stop following #42") {
		t.Fatalf("unfollow answer:\n%s", b)
	}
	if fs, _ := st.Follows(context.Background(), 1, time.Now()); len(fs) != 0 {
		t.Fatalf("still following: %+v", fs)
	}
	resp, b = hxPost(t, c, srv.URL, "/notifications/read", url.Values{})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" || strings.Contains(b, "<html") || !strings.Contains(b, `id="notes"`) {
		t.Fatalf("mark all read: %d\n%s", resp.StatusCode, b)
	}
}

func TestNotificationsUnfollowRefusalsSwapTheBlock(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := notifySite(t)
	for path, want := range map[string]string{
		"/r/acme/app/unfollow":  "Say which pull request to stop following",
		"/r/ac~me/app/unfollow": "no repository at that address",
	} {
		resp, b := hxPost(t, c, srv.URL, path, url.Values{"pr": {"abc"}, "from": {"notifications"}})
		if resp.StatusCode != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, `id="notes"`) || !strings.Contains(b, want) {
			t.Errorf("%s: %d\n%s", path, resp.StatusCode, b)
		}
	}
	// Without script the refusal stays a plain answer.
	if code, b := pressFollow(t, c, srv.URL, "unfollow", "abc"); code != http.StatusConflict || !strings.Contains(b, "Say which pull request to stop following") {
		t.Errorf("no script: %d %s", code, b)
	}

	off, _, _, browser := signedInMergeSite(t) // no notifications store
	resp, b := hxPost(t, browser, off.URL, "/r/acme/app/unfollow", url.Values{"pr": {"42"}, "from": {"notifications"}})
	if resp.StatusCode != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, `id="notes"`) || !strings.Contains(b, "Following pull requests needs sign-in") {
		t.Errorf("notifications off: %d\n%s", resp.StatusCode, b)
	}
}

func TestNotificationsNoToolName(t *testing.T) {
	t.Parallel()

	srv, _, c, _ := notifySite(t)
	code, b := get(t, c, srv.URL+"/notifications")
	if code != http.StatusOK || !strings.Contains(b, "or ask your agent to follow one") {
		t.Fatalf("notifications page: %d, want the plain hint\n%s", code, b)
	}
	if strings.Contains(b, "follow_pr") {
		t.Errorf("notifications page names a tool:\n%s", b)
	}
}

func TestNotificationsOpenWithAnAnswer(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	_, empty := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(empty, "Nothing needs you") || strings.Contains(empty, "Latest") {
		t.Fatalf("empty page:\n%s", empty)
	}
	now := time.Now()
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindBudgetUsedUp, Text: "Today's starts were used up.", Key: "b", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindLauncherBroken, Link: "/r/acme/app/agents?open=connections", Text: "A launcher stopped.", Key: "l", At: now.Add(-3 * time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindMerged, PR: 7, Link: "https://github.com/acme/app/pull/7", Text: "Merged.", Key: "m", At: now.Add(-2 * time.Minute)},
	})
	// Nothing in Needs you: the same lines say Resolved and the answer is
	// "Nothing needs you.", even for a kind that can need a person.
	_, quiet := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(quiet, "Nothing needs you") || strings.Contains(quiet, ">Needs you</span>") {
		t.Fatalf("no Needs-you item, but the page says one does:\n%s", quiet)
	}
	// Two Needs-you lines for acme/app: the answer says 2, as Your
	// repositories counts them.
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{
		{Text: "acme/app: tests are failing on main", Link: "/r/acme/app", red: true},
		{Text: "acme/app #4 Fix: waiting for you", Link: "/r/acme/app"},
	}, now)
	_, page := get(t, c, srv.URL+"/notifications")
	for _, want := range []string{
		"2 need you", ">Needs you</span>", "✓ Resolved",
		"The same items as Today › Needs you", "2 things need you", `href="/r/acme/app/today"`, "Alerts still open",
		`href="/r/acme/app/agents?open=z_starts"`, ">Agent starts a day<", `href="/r/acme/app/agents?open=connections"`,
		`href="https://github.com/acme/app/pull/7"`, `/docs/how-to/get-told-on-github`, "Mark all read",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	o := app.orgPage(context.Background(), []string{"acme/app"})
	if got := len(o.NeedsYou) + len(o.NeedsMore); got != 2 {
		t.Errorf("All repositories lists %d Needs-you lines, the card says 2", got)
	}
}

func TestBellCountsOpenItemsLikeTheCard(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	// Three unread lines, two open items.
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindMainRed, Text: "Tests fail on main", Key: "a", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindBudgetUsedUp, Text: "Used up.", Key: "b", At: now.Add(-2 * time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindMerged, PR: 7, Text: "Merged.", Key: "m", At: now.Add(-3 * time.Minute)},
	})
	// Opening a page builds the rows again, so keep the two lines each time.
	keep := func() {
		app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{
			{Text: "acme/app: tests are failing on main", Link: "/r/acme/app", red: true},
			{Text: "acme/app #4 Fix: waiting for you", Link: "/r/acme/app"},
		}, time.Now())
	}
	// Pages that read nothing from the code host: once a repository page has
	// been opened the router holds its pull requests, and the rows are then
	// built from them, not from the two lines kept here.
	for _, path := range []string{"/notifications", "/account", "/docs/notifications"} {
		keep()
		_, page := get(t, c, srv.URL+path)
		if !strings.Contains(page, `aria-label="2 things need you in all your repositories: open the list" title="In all your repositories">2 need you</a>`) {
			t.Errorf("%s: the bell doesn't count the 2 open items\n%s", path, page)
		}
	}
	keep()
	_, page := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(page, "2 need you") {
		t.Errorf("the card disagrees with the bell:\n%s", page)
	}
	if !strings.Contains(page, `<div class="actions"><form method="post" action="/notifications/read"`) || strings.Contains(page, `<p class="actions">`) {
		t.Errorf("Mark all read isn't in a div:\n%s", page)
	}
	_, acct := get(t, c, srv.URL+"/account")
	if !strings.Contains(acct, "2 need you") {
		t.Errorf("Account doesn't count what needs you, as the bell does:\n%s", acct)
	}
}

func TestNotificationsHeadingCountsWhatItLists(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: one", Key: "l1", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: two", Key: "l2", At: now.Add(-2 * time.Minute)},
	})
	_, page := get(t, c, srv.URL+"/notifications")
	if !strings.Contains(page, "2 need you") || strings.Contains(page, "Nothing needs you") {
		t.Errorf("heading doesn't count the 2 listed items:\n%s", page)
	}
}

func TestTodayNeedsYouListsLooserChanges(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	_, _ = st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: reviewers now 1", Key: "settings_looser:acme/app:reviewers:1", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/other", Kind: notify.KindSettingsLooser, Text: "Looser: elsewhere", Key: "settings_looser:acme/other:x:2", At: now.Add(-time.Minute)},
	})
	_, page := get(t, c, srv.URL+"/r/acme/app/live")
	if !strings.Contains(page, "Looser: reviewers now 1") || !strings.Contains(page, "Keep it") {
		t.Errorf("Today's Needs you doesn't list the Looser change:\n%s", page)
	}
	if strings.Contains(page, "elsewhere") {
		t.Errorf("Today lists another repository's change:\n%s", page)
	}
}

func TestNotificationsLinksDigestWhenOn(t *testing.T) {
	t.Parallel()

	srv, app, c, _ := notifySite(t)
	withMyRepos(t, app)
	app.Connectables = &integration.Registry[integration.Connectable]{}
	_, page := get(t, c, srv.URL+"/notifications")
	if strings.Contains(page, "See the daily digest") {
		t.Errorf("the digest is off but the page links it:\n%s", page)
	}
	integration.RegisterConnectableIn(app.Connectables, &digest.Webhook{})
	_, page = get(t, c, srv.URL+"/notifications")
	if !strings.Contains(page, `<a href="/account/digest">See the daily digest</a>`) {
		t.Errorf("the digest is on but the page doesn't link it:\n%s", page)
	}
}

// An alert whose problem ended says Resolved even while its repository
// needs something else, and your own old "Looser:" change stops asking you,
// here and in the pill (#476).
func TestNotificationsEndedAlertsAreResolved(t *testing.T) {
	t.Parallel()

	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	looser := func(who string, days int) notify.Item {
		return notify.Item{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: " + who + " Agent starts a day: 24 → 1,000.",
			Key: "settings_looser:acme/app:" + who + "-setting:" + strconv.Itoa(days), At: now.AddDate(0, 0, -days)}
	}
	if _, err := st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindPaused, Text: "Everything is paused in acme/app by octo.", Key: "p", At: now.Add(-48 * time.Hour)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindCIRed, PR: 7, Text: "Tests failed on #7.", Key: "c7", At: now.Add(-3 * time.Hour)},
		{Person: 1, Repo: "acme/app", Kind: notify.KindCIRed, PR: 8, Text: "Tests failed on #8.", Key: "c8", At: now.Add(-3 * time.Hour)},
		looser("octo", 8), looser("dev", 8),
	}); err != nil {
		t.Fatal(err)
	}
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 7, At: now.Add(-time.Hour)})
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{{Text: "acme/app #8 Fix: waiting for you", Link: "/r/acme/app"}}, now)

	_, page := get(t, c, srv.URL+"/notifications")
	need, more, ok := strings.Cut(page, "Earlier, fixed")
	if !ok {
		t.Fatalf("nothing under Earlier, fixed:\n%s", page)
	}
	for text, open := range map[string]bool{
		"Everything is paused in acme/app by octo.": false, "Tests failed on #7.": false, "Tests failed on #8.": true,
		"Looser: octo Agent starts": false, "Looser: dev Agent starts": true,
	} {
		if strings.Contains(need, text) != open || strings.Contains(more, text) == open {
			t.Errorf("%q: needs the person %v, want %v", text, strings.Contains(need, text), open)
		}
	}
	// The pill: #8 and the change dev made.
	if !strings.Contains(page, ">2 need you</a>") {
		t.Errorf("the pill doesn't say 2:\n%s", need)
	}
}
