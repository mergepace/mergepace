package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

var (
	notesHeading = regexp.MustCompile(`id="notes-title">(\d+) needs? you<`)
	notesGroup   = regexp.MustCompile(` data-needs="(\d+)"`)
	homeWaiting  = regexp.MustCompile(`Waiting for you</span><span class="num">(?:at least )?(\d+)<`)
)

// firstNumber is the number re finds in page, 0 when it finds none.
func firstNumber(re *regexp.Regexp, page string) int {
	m := re.FindStringSubmatch(page)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// groupsSum adds up the groups of the page that lists what needs the person.
func groupsSum(page string) int {
	sum := 0
	for _, m := range notesGroup.FindAllStringSubmatch(page, -1) {
		n, _ := strconv.Atoi(m[1])
		sum += n
	}
	return sum
}

// needsYouNumbers is the number each page says: Today's list, Home's
// Waiting for you, the page's heading, the sum of its groups, and the pill
// on each of the three pages.
func needsYouNumbers(t *testing.T, srv *httptest.Server, c *http.Client) map[string]int {
	t.Helper()
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	_, home := get(t, c, srv.URL+"/")
	_, page := get(t, c, srv.URL+"/notifications")
	list := between(today, `id="waiting-title"`, `<div id="junction"`)
	return map[string]int{
		"Today":               strings.Count(list, `<li class="today-need"`) + strings.Count(list, `<li class="ui-row"`),
		"Home":                firstNumber(homeWaiting, home),
		"page heading":        firstNumber(notesHeading, page),
		"page groups":         groupsSum(page),
		"pill on Today":       pillOf(t, today),
		"pill on Home":        pillOf(t, home),
		"pill on Needs you":   pillOf(t, page),
		"pill on another one": pillOf(t, second(get(t, c, srv.URL+"/r/acme/app/tasks"))),
	}
}

func second(_ int, body string) string { return body }

// One repository's line, one looser change and one thing only this person
// sees: the pill, the page's heading and the sum of its groups all say 3.
func TestPillAndNeedsYouPageAgree(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	app.ServerAdmins = []string{"octo"}
	app.RotationLeft = func() string { return "MERGEPACE_TOKEN_KEY_OLD" }
	addLooserChange(t, st)
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), []orgNeed{{Text: "acme/app #4 Fix: waiting for you", Link: "/r/acme/app"}}, time.Now())
	_, page := get(t, c, srv.URL+"/notifications")
	for where, n := range map[string]int{"pill": pillOf(t, page), "heading": firstNumber(notesHeading, page), "groups": groupsSum(page)} {
		if n != 3 {
			t.Errorf("the %s says %d, want 3", where, n)
		}
	}
	if t.Failed() {
		t.Log(between(page, `id="notes"`, `id="email-me"`))
	}
}

// Answering one thing takes one off every number.
func TestAnswerLowersEveryCount(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 2)
	before := needsYouNumbers(t, srv, c)
	for where, n := range before {
		if n != before["Today"] || n < 3 {
			t.Errorf("%s says %d, Today lists %d (want the 2 stuck ones and the looser change at least)", where, n, before["Today"])
		}
	}
	items, err := notify.List(context.Background(), app.Notify, 1, notifyShown, time.Now())
	if err != nil || len(items) != 1 {
		t.Fatalf("items %+v, %v", items, err)
	}
	if resp, b := hxPost(t, c, srv.URL, "/notifications/keep", url.Values{"id": {strconv.FormatInt(int64(items[0].ID), 10)}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("Keep it: %d\n%s", resp.StatusCode, b)
	}
	for where, n := range needsYouNumbers(t, srv, c) {
		if n != before[where]-1 {
			t.Errorf("%s says %d after the answer, want %d", where, n, before[where]-1)
		}
	}
}

// Whoever made a looser change saw its "Looser:" lines and isn't asked about
// it, from the first minute; another admin's change is asked. Their own stays
// on the page, with Undo, under what needs nothing.
func TestOwnLooserChangeIsNotAnItem(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), nil, time.Now())
	for i, who := range []string{"octo", "dev"} {
		d, ok := notify.SettingsLooser("acme/app", who, "Setting of "+who, "Setting of "+who+": 1 → 2", time.Now().Add(-time.Duration(i+1)*time.Minute), notify.Links{})
		if !ok {
			t.Fatal("no draft")
		}
		d.Person = 1
		if _, err := st.AddItems(context.Background(), []notify.Item{d.Item}); err != nil {
			t.Fatal(err)
		}
	}
	_, page := get(t, c, srv.URL+"/notifications")
	need, more, _ := strings.Cut(page, `id="notes-more"`)
	if strings.Contains(need, "Setting of octo") || !strings.Contains(need, "Setting of dev") {
		t.Errorf("under Needs you, want dev's change and not the person's own:\n%s", between(page, `id="notes-title"`, `id="email-me"`))
	}
	if !strings.Contains(more, "Setting of octo") || !strings.Contains(more, ">Undo</a>") {
		t.Errorf("the person's own change left no trace:\n%s", more)
	}
	if p, h := pillOf(t, page), firstNumber(notesHeading, page); p != 1 || h != 1 {
		t.Errorf("the pill says %d and the heading %d, want 1: dev's change", p, h)
	}
	_, live := get(t, c, srv.URL+"/r/acme/app/live")
	if strings.Contains(live, "Setting of octo") || !strings.Contains(live, "Setting of dev") {
		t.Errorf("Today should ask about dev's change only:\n%s", between(live, `id="waiting-title"`, `<div id="junction"`))
	}
}

// A looser change of a repository not listed now counts nowhere, on the page
// too; it stays there with Keep it and Undo.
func TestNeedsLeaveOutUnlistedRepositories(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	app.orgLast.put("acme/app", orgBlankRow("acme/app"), nil, time.Now())
	if _, err := st.AddItems(context.Background(), []notify.Item{{Person: 1, Repo: "acme/gone", Kind: notify.KindSettingsLooser,
		Text: "Looser: elsewhere", Key: "settings_looser:acme/gone:x:1", At: time.Now().Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, srv.URL+"/notifications")
	need, more, _ := strings.Cut(page, `id="notes-more"`)
	if pillOf(t, page) != 0 || !strings.Contains(need, "Nothing needs you") || strings.Contains(need, "elsewhere") {
		t.Errorf("a repository not listed asks something:\n%s", between(page, `id="notes-title"`, `id="email-me"`))
	}
	if !strings.Contains(more, "elsewhere") || !strings.Contains(more, ">Keep it</button>") {
		t.Errorf("the change is lost:\n%s", more)
	}
}

// An answer that lets more through carries its "Looser:" lines with it, and
// rows that read the same but answer different things are different items.
func TestNeedsRowAsItem(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app"}
	ask := func(pr string) uiRow {
		return uiRow{Title: "Blocked", Line: "Fix it or close it.", Include: "#open", Action: d.needPost("Allow", "/allow", "pr", pr),
			Also: []*uiAction{needWhy("/why")}, Fold: &uiFold{Looser: uiLooserAsk("ask", &uiAction{Label: "Let it merge", Post: "/let"}, nil, "It merges without tests.")}}
	}
	it := rowItem("acme/app", ask("1"))
	if it.Else == nil || it.Else.Label != "Let it merge" || len(it.Looser) != 1 || it.Why != "Fix it or close it." || it.Do.Include != "#open" || it.Do.Primary {
		t.Errorf("item %+v", it)
	}
	if again := rowItem("acme/app", ask("1")); again.ID != it.ID || rowItem("acme/app", ask("2")).ID == it.ID {
		t.Error("the ID isn't stable, or two pull requests share one")
	}
}
