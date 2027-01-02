package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const homeChecks = "Checking what you can open…"

// homeHolds is homeFastSite with acme/app and acme/web saved and Home open on its names.
// From here every wait of a page lasts, and waiting tells when one began. The read of the
// list ends when held is released, with readErr.
func homeHolds(t *testing.T, readErr error) (u string, app *Server, c *http.Client, held *heldList, answer func(), waiting chan struct{}) {
	t.Helper()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", at)
	var lasts atomic.Bool
	waiting = make(chan struct{}, 1)
	app.frameAfterFn = func(d time.Duration) <-chan time.Time {
		if !lasts.Load() {
			return firedAfter(d)
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
		return nil
	}
	held.repos = []string{"acme/app", "acme/web"}
	app.setListRepos(func(ctx context.Context, r *http.Request) ([]string, error) {
		repos, err := held.list(ctx, r)
		return repos, errors.Join(err, readErr)
	})
	if _, body := fetch(t, c, srv.URL+"/"); !strings.Contains(body, homeChecks) || !strings.Contains(body, `hx-trigger="load"`) {
		t.Fatalf("Home on a new copy must show the names and ask at once:\n%.1500s", body)
	}
	lasts.Store(true)
	return srv.URL, app, c, held, answer, waiting
}

// While Home has only names, its own ask is held until the list is read, and
// answers with the workspaces: no fixed wait in between (#1650).
func TestHomePartIsHeldUntilTheListIsRead(t *testing.T) {
	t.Parallel()
	u, app, c, held, answer, waiting := homeHolds(t, nil)
	got := make(chan string, 1)
	go func() {
		_, body := fetch(t, c, u+"/home/part")
		got <- body
	}()
	<-waiting
	select {
	case body := <-got:
		t.Fatalf("the part answered before the list was read:\n%.800s", body)
	default:
	}
	answer()
	close(held.release)
	body := <-got
	if strings.Contains(body, homeChecks) || !strings.Contains(body, "acme/app") {
		t.Errorf("once the list is read, the part shows:\n%.1500s", body)
	}
	settleBackground(t, app)
}

// A held ask whose read fails still shows names only, and asks no more.
func TestHomePartHeldReadFails(t *testing.T) {
	t.Parallel()
	u, app, c, held, answer, waiting := homeHolds(t, errors.New("host down"))
	got := make(chan string, 1)
	go func() {
		_, body := fetch(t, c, u+"/home/part")
		got <- body
	}()
	<-waiting
	answer()
	close(held.release)
	body := <-got
	if !strings.Contains(body, "check which repositories") || strings.Contains(body, "Saved line of acme/app") || strings.Contains(body, "hx-trigger=\"load") {
		t.Errorf("after a failed read, the part:\n%.1500s", body)
	}
	settleBackground(t, app)
}

// After more than repoListTTL away, Home shows the names at once, as a new
// copy does, never "Reading your repositories…" (#1650).
func TestHomeShowsNamesAfterALongAbsence(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	answer()
	held.repos = []string{"acme/app", "acme/web"}
	close(held.release)
	fetch(t, c, srv.URL+"/")
	settleBackground(t, app)

	app.mu.Lock()
	app.repoLists[key].at = app.Now().Add(-repoListTTL - time.Minute)
	app.mu.Unlock()
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", time.Now())
	again := &heldList{release: make(chan struct{}), repos: []string{"acme/app", "acme/web"}}
	app.setListRepos(again.list)
	_, body := fetch(t, c, srv.URL+"/")
	close(again.release)
	if !strings.Contains(body, homeChecks) || !strings.Contains(body, `href="/r/acme/app"`) {
		t.Errorf("Home after a long absence:\n%.1500s", body)
	}
	if strings.Contains(body, "Saved line of acme/app") || strings.Contains(body, "Reading your repositories") {
		t.Error("Home shows a row before the read confirmed the list, or no names at all")
	}
	settleBackground(t, app)
}

// While the read is held past every wait, Home shows the workspaces' cards with
// the names as links and the skeleton, none of a repository but its name, and the
// line for screen readers (#1982).
func TestHomeWaitingShowsCardsNotAFlatList(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps) // every wait has run out
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", at)
	_, body := fetch(t, c, srv.URL+"/")
	for _, want := range []string{`class="org-group card"`, `href="/r/acme/app"`, `href="/r/acme/web"`, `skel skel-line short" aria-hidden="true"`, `class="ui-pill skel"`, homeChecks} {
		if !strings.Contains(body, want) {
			t.Errorf("Home while waiting doesn't show %q:\n%.2000s", want, body)
		}
	}
	if strings.Contains(body, "ui-skeleton") || strings.Contains(body, "Saved line of acme/app") || strings.Contains(body, "check which repositories") {
		t.Errorf("Home while waiting shows more than names:\n%.2000s", body)
	}
	answer()
	close(held.release)
	settleBackground(t, app)
}

// A read that ends within Home's first wait makes the first answer the full
// page, with no names-only step (#1982).
func TestHomeFirstAnswerWaitsForTheRead(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	answer()
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app"}, at); err != nil {
		t.Fatal(err)
	}
	// The first wait asked for is the frame's: it has run out. The second is
	// the first answer's own: the read ends while it waits, and nothing else
	// ends that wait.
	var asked atomic.Int32
	app.frameAfterFn = func(time.Duration) <-chan time.Time {
		if asked.Add(1) == 1 {
			return firedAfter(0)
		}
		close(held.release)
		return nil
	}
	held.repos = []string{"acme/app"}
	_, body := fetch(t, c, srv.URL+"/")
	if strings.Contains(body, homeChecks) || strings.Contains(body, "ui-skeleton") || !strings.Contains(body, "acme/app") {
		t.Errorf("the first answer after a read that ended in time:\n%.2000s", body)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("waits asked for = %d, want the frame's and the first answer's", n)
	}
	settleBackground(t, app)
}

// The first answer asks for homeFirstWait in all, frameWait of it spent; the
// page's own second ask keeps accessHold (#1982). In tests pageWait makes
// every wait a minute, so the values are checked where they are chosen.
func TestHomeReadWaitIsChosenPerAsk(t *testing.T) {
	t.Parallel()
	if got := homeReadWait("/"); got+frameWait != homeFirstWait {
		t.Errorf("first answer waits %v after frameWait %v, want %v in all", got, frameWait, homeFirstWait)
	}
	if got := homeReadWait(homePartPath); got != accessHold {
		t.Errorf("second ask waits %v, want accessHold %v", got, accessHold)
	}
}

// A read that failed shows no endless skeleton: names, and a line saying the
// list couldn't be checked, with a way to try again (#1982).
func TestHomeFailedReadOffersTryAgain(t *testing.T) {
	t.Parallel()
	u, app, c, held, answer, waiting := homeHolds(t, errors.New("host down"))
	got := make(chan string, 1)
	go func() {
		_, body := fetch(t, c, u+"/home/part")
		got <- body
	}()
	<-waiting
	answer()
	close(held.release)
	body := <-got
	if !strings.Contains(body, "check which repositories") {
		t.Errorf("a failed read says nothing about it:\n%.2000s", body)
	}
	if strings.Contains(body, "ui-skeleton") || strings.Contains(body, homeChecks) || !strings.Contains(body, `href="/r/acme/app"`) || !strings.Contains(body, ">Try again<") {
		t.Errorf("a failed read shows:\n%.2000s", body)
	}
	settleBackground(t, app)
}

// waitingPage is Home while acme/web, beta/api and acme/app are checked, in that
// saved order, with several workspaces (or one) and the read failed or not.
func waitingPage(t *testing.T, s *Server, several, failed bool) string {
	t.Helper()
	place := func(repo string) (crumb, bool) {
		owner, _, _ := strings.Cut(repo, "/")
		return crumb{owner, "/w/" + owner}, true
	}
	o := homeChecking(orgView{Show: orgShowAll, Page: 1}, repoList{repos: []string{"acme/web", "beta/api", "acme/app"}, saved: true, rereading: !failed, at: time.Now()}, place)
	o.Several = several
	return renderOrg(t, s, o)
}

// While the list is checked Home is the full page's own layout (#1982): Find in
// its place, switched off; the same line under the heading with only its end
// changed, said once; Pause all and Invite people held in place, out of reach;
// and each card drawn by the full card's own template.
func TestHomeWaitingIsTheFullPagesLayout(t *testing.T) {
	t.Parallel()
	s, _ := orgSite(t)
	for _, several := range []bool{true, false} {
		body := waitingPage(t, s, several, false)
		lede := "Numbers for the last 7 days. " + homeChecks
		if several {
			lede = "A workspace is one team: its repositories, its people and its rules. " + homeChecks
		}
		wantIn(t, "waiting", body, lede, `id="org-find"`, `id="find-repo" type="search" name="q" value="" maxlength="100" autocomplete="off" disabled>`,
			`class="secondary" disabled>Find</button>`, `<a class="button held" aria-hidden="true">Pause all</a>`,
			`<a class="held" aria-hidden="true">Invite people</a>`, `<a class="button" href="/w/acme" aria-label="Open acme">Open</a>`,
			`<details class="org-numbers held" aria-hidden="true">`, `hx-get="/home/part?order=saved"`)
		wantNotIn(t, "waiting", body, `href="/pause-all"`, "people?open=people", "Updated", "updated", "repositories</span>")
		if n := strings.Count(body, homeChecks); n != 1 {
			t.Errorf("several=%v: %q is said %d times, want once", several, homeChecks, n)
		}
		if !several {
			wantIn(t, "one waiting", body, `name="show" value="needs" disabled>`)
		}
	}
	// A failed read: the same sentence, ending with the list's age, and no shapes.
	body := waitingPage(t, s, true, true)
	wantIn(t, "failed", body, "A workspace is one team: its repositories, its people and its rules. Updated ", ">Try again<")
	wantNotIn(t, "failed", body, homeChecks, "skel-line")
}

// The full page ends the same sentence with its age (#1982).
func TestHomeFullPageLedeEndsWithItsAge(t *testing.T) {
	t.Parallel()
	s, _ := orgSite(t)
	o := orgData{Several: true, Updated: time.Now(), View: orgView{Show: orgShowAll, Page: 1},
		Groups: []orgGroup{{Name: "acme", Link: "/w/acme", Rows: []orgRow{{Name: "acme/app", Link: "/r/acme/app", hasData: true}}}}}
	body := renderOrg(t, s, o)
	wantIn(t, "full", body, "A workspace is one team: its repositories, its people and its rules. Updated ", `href="/pause-all"`,
		`<a class="held" aria-hidden="true">Invite people</a>`)
	wantNotIn(t, "full", body, homeChecks, "disabled>Find")
}

// The waiting cards keep the saved list's order, grouped by workspace in the
// order each first comes; the full page that replaces them keeps it, where
// without it the one that needs the person most comes first (#1982).
func TestHomeFullPageKeepsTheWaitingOrder(t *testing.T) {
	t.Parallel()
	s, _ := orgSite(t)
	body := waitingPage(t, s, true, false)
	if a, b, c := strings.Index(body, `href="/r/acme/web"`), strings.Index(body, `href="/r/acme/app"`), strings.Index(body, `href="/r/beta/api"`); a < 0 || !(a < b && b < c) {
		t.Errorf("waiting order: acme/web %d, acme/app %d, beta/api %d; want acme's card first, in the saved order", a, b, c)
	}
	saved := []string{"acme/web", "beta/api", "acme/app"}
	full := func() orgData {
		return orgData{Groups: []orgGroup{
			{Name: "beta", Link: "/w/beta", Rows: []orgRow{{Name: "beta/api", Link: "/r/beta/api", needs: 3}}},
			{Name: "acme", Link: "/w/acme", Rows: []orgRow{{Name: "acme/app", Link: "/r/acme/app", needs: 2}, {Name: "acme/web", Link: "/r/acme/web"}}},
		}}
	}
	o := full()
	keepOrder(&o, saved)
	if o.Groups[0].Name != "acme" || !o.Kept {
		t.Errorf("kept groups = %s, %s (kept %v), want acme first", o.Groups[0].Name, o.Groups[1].Name, o.Kept)
	}
	if rows := o.Groups[0].Short(); rows[0].Href != "/r/acme/web" {
		t.Errorf("kept rows start with %s, want acme/web as it waited", rows[0].Href)
	}
	if o.AskHref() != "/home/part?order=saved" {
		t.Errorf("a kept page asks again at %s, want its order kept", o.AskHref())
	}
	o = full()
	if rows := o.Groups[1].Short(); rows[0].Href != "/r/acme/app" {
		t.Errorf("rows on a new visit start with %s, want acme/app, which needs the person", rows[0].Href)
	}
	if o.AskHref() != "/home/part" {
		t.Errorf("a new visit asks again at %s", o.AskHref())
	}
	for target, want := range map[string]bool{"/home/part?order=saved": true, "/home/part?q=x&order=saved": true, "/home/part": false, "/?order=saved": false} {
		if got := keepOrderAsked(httptest.NewRequest("GET", target, nil)); got != want {
			t.Errorf("keepOrderAsked(%s) = %v, want %v", target, got, want)
		}
	}
}
