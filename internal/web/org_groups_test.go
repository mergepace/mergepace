package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
)

// Many repositories are built a few at a time; a visit whose time is up
// shows the rest as "—" at once rather than working on.
func TestOrgManyReposWithinTime(t *testing.T) {
	t.Parallel()

	s, reads := orgSite(t)
	var repos []string
	for i := 0; i < orgReposMax+20; i++ {
		repos = append(repos, fmt.Sprintf("acme/r%03d", i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	o := s.orgPage(ctx, repos)
	n := 0
	for _, g := range o.Groups {
		n += len(g.Rows)
	}
	if n != orgReposMax {
		t.Errorf("%d rows, want %d", n, orgReposMax)
	}
	if reads.Load() != 0 {
		t.Errorf("%d host reads", reads.Load())
	}
}

// #4128: a group's repositories sit slowest first (the longest time to
// merge, then the biggest wait, then by name), repositories with no numbers
// last; groups sit problems first (tests failing on main, then setup to
// finish), then the most waiting; a group with a problem is open, one
// without is closed, unless it's the only group.
func TestOrgSortAndOpenGroups(t *testing.T) {
	t.Parallel()

	row := func(name string, hours, wait float64) orgRow {
		return orgRow{Name: name, mergeHours: hours, waitSecs: wait}
	}
	rows := []orgRow{
		row("a/none", 0, 0), row("a/fast", 1, 9000), row("a/slow", 30, 0), row("a/b-wait", 5, 60),
		row("a/a-wait", 5, 9000), row("a/b-none", 0, 0), row("a/waits", 0, 100),
	}
	sort.SliceStable(rows, func(i, j int) bool { return orgRowBefore(rows[i], rows[j]) })
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if got, want := strings.Join(names, ","), "a/slow,a/a-wait,a/b-wait,a/fast,a/waits,a/b-none,a/none"; got != want {
		t.Errorf("order %s, want %s", got, want)
	}

	// Two organizations with no numbers held: no problem, so both closed.
	s, _ := orgSite(t)
	o := s.orgPage(context.Background(), []string{"b/x", "a/y"})
	if len(o.Groups) != 2 || o.Groups[0].Open || o.Groups[1].Open {
		t.Fatalf("groups without a problem are closed: %+v", o.Groups)
	}
	body := renderOrg(t, s, o)
	if strings.Contains(body, "org-group card\" aria-label=\"a\" open") ||
		!strings.Contains(body, "Groups that need you are open. Open a group to see its repositories.") ||
		strings.Contains(body, "Groups with a problem") {
		// #2089: a group with only a server-limit line is open too, so
		// the hint says "need you", not "a problem".
		t.Error("a closed group renders open, or the hint is missing or out of date")
	}
	// One with setup to finish: open, and first.
	o.Groups[1].Going = goingSetup
	o.Groups[1].Open = true
	if body := renderOrg(t, s, o); !strings.Contains(body, "aria-label=\"b\" open>") {
		t.Error("a group with a problem renders closed")
	}
	// The only group on the page stays open: closing it would only add a
	// click.
	if o := s.orgPage(context.Background(), []string{"a/y"}); len(o.Groups) != 1 || !o.Groups[0].Open {
		t.Errorf("the only group is closed: %+v", o.Groups)
	}
}

// #245, state many_repos: 40 repositories in several groups; only the
// groups with a problem are open, problems first, and each group holds
// all of its repositories until the page is cut (orgPick).
func TestOrgManyReposGroups(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	var repos []string
	for o, n := range map[string]int{"client": 12, "mobile": 9, "web": 7, "data": 4, "tools": 8} {
		for i := range n {
			repos = append(repos, fmt.Sprintf("%s/r%02d", o, i))
		}
	}
	o := s.orgPage(context.Background(), repos)
	if len(o.Groups) != 5 {
		t.Fatalf("%d groups", len(o.Groups))
	}
	for _, g := range o.Groups {
		if g.Open {
			t.Errorf("%s: open without a problem", g.Name)
		}
		if g.Name == "client" && len(g.Rows) != 12 {
			t.Errorf("client: %d rows, want 12", len(g.Rows))
		}
	}
}

// #4129: pages of 25 with "Showing N of M" and Previous/Next 25, for 1,
// 25, 26 and 300 repositories; a page past the last shows the last.
func TestOrgPagesOf25(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	req := httptest.NewRequest("GET", "/", nil)
	var builds atomic.Int64
	build := orgFakeBuild(s, nil, &builds)
	view := func(page int) orgView { return orgView{Show: orgShowAll, Page: page} }
	link := func(l *orgLink) string {
		if l == nil {
			return ""
		}
		return l.Text + " " + l.Href + " " + l.Get
	}
	for _, c := range []struct {
		repos, page, shown  int
		showing, prev, next string
	}{
		{1, 1, 1, "", "", ""},
		{25, 1, 25, "", "", ""},
		{26, 1, 25, "Showing 25 of 26", "", "Next 1 /?page=2 /home/part?page=2"},
		{26, 2, 1, "Showing 26 of 26", "Previous 25 / /home/part", ""},
		{300, 1, 25, "Showing 25 of 300", "", "Next 25 /?page=2 /home/part?page=2"},
		{300, 2, 25, "Showing 26–50 of 300", "Previous 25 / /home/part", "Next 25 /?page=3 /home/part?page=3"},
		{300, 12, 25, "Showing 276–300 of 300", "Previous 25 /?page=11 /home/part?page=11", ""},
		{300, 99, 25, "Showing 276–300 of 300", "Previous 25 /?page=11 /home/part?page=11", ""},
	} {
		repos := orgRepos(fmt.Sprintf("o%d", c.repos), c.repos)
		o := s.orgForView(context.Background(), req, repos, view(c.page), build)
		names := orgPageNames(o)
		if len(names) != c.shown || o.Shown != c.shown || o.Total != c.repos {
			t.Errorf("%d repositories, page %d: %d on the page (Shown %d, Total %d), want %d", c.repos, c.page, len(names), o.Shown, o.Total, c.shown)
		}
		if got := o.Showing(); got != c.showing {
			t.Errorf("%d repositories, page %d: %q, want %q", c.repos, c.page, got, c.showing)
		}
		if got := link(o.Prev); got != c.prev {
			t.Errorf("%d repositories, page %d: previous %q, want %q", c.repos, c.page, got, c.prev)
		}
		if got := link(o.Next); got != c.next {
			t.Errorf("%d repositories, page %d: next %q, want %q", c.repos, c.page, got, c.next)
		}
		// Every page follows on from the one before, in the list's order.
		if want := (min(c.page, (c.repos+orgPageSize-1)/orgPageSize) - 1) * orgPageSize; len(names) > 0 && names[0] != repos[want] {
			t.Errorf("%d repositories, page %d starts at %s, want %s", c.repos, c.page, names[0], repos[want])
		}
		if o.Empty() != nil {
			t.Errorf("%d repositories: the empty line shows", c.repos)
		}
	}
	// No repository at all: the page says so, with nothing to click.
	o := s.orgForView(context.Background(), req, nil, view(1), build)
	if e := o.Empty(); e == nil || e.Action != nil || o.Showing() != "" || o.Next != nil {
		t.Errorf("no repository: empty %+v, showing %q", e, o.Showing())
	}
}

// #4129: each group on a page keeps its heading and its summary over all
// of its repositories, on every page.
func TestOrgPagesKeepGroupHeadings(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	var builds atomic.Int64
	repos := append(orgRepos("a", 30), orgRepos("b", 10)...)
	o := s.orgForView(context.Background(), httptest.NewRequest("GET", "/", nil), repos, orgView{Show: orgShowAll, Page: 2}, orgFakeBuild(s, nil, &builds))
	if len(o.Groups) != 2 || o.Groups[0].Name != "a" || o.Groups[1].Name != "b" {
		t.Fatalf("page 2 groups: %+v", o.Groups)
	}
	a, b := o.Groups[0], o.Groups[1]
	if len(a.Rows) != 5 || a.Total != 30 || !strings.HasPrefix(a.Summary, "30 repositories") || len(b.Rows) != 10 || b.Total != 10 {
		t.Errorf("a: %d rows of %d (%q); b: %d rows of %d", len(a.Rows), a.Total, a.Summary, len(b.Rows), b.Total)
	}
	body := renderOrg(t, s, o)
	for _, want := range []string{`<a href="/w/a">a</a>`, `<a href="/w/b">b</a>`, "Showing 26–40 of 40",
		`href="/w/a?open=group">Projects and their limits in a</a>`, `href="/w/b?open=group">Projects and their limits in b</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page 2 lacks %q", want)
		}
	}
}

// #4129: Find a repository matches any part of the name in any case; Show
// keeps the repositories that need the person, or those with a time to
// merge or a wait; nothing matching says so with the way back.
func TestOrgFindAndShow(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	s.Now = func() time.Time { return overviewNow }
	s.mu.Lock()
	s.jobs["a"] = &job{ID: "a", Repo: "acme/Web-shop", Days: 7, Done: true, Started: overviewNow,
		Report: &replay.Report{PullsMerged: 3, MergeHoursMedian: 5}}
	s.mu.Unlock()
	repos := []string{"acme/api", "acme/Web-shop", "acme/webhooks", "acme/docs"}
	var builds atomic.Int64
	build := orgFakeBuild(s, map[string]bool{"acme/api": true, "acme/webhooks": true}, &builds)
	req := httptest.NewRequest("GET", "/", nil)
	for _, c := range []struct {
		view orgView
		want string
	}{
		{orgView{Q: "WEB", Show: orgShowAll, Page: 1}, "acme/Web-shop,acme/webhooks"},
		{orgView{Show: orgShowNeeds, Page: 1}, "acme/api,acme/webhooks"},
		{orgView{Q: "web", Show: orgShowNeeds, Page: 1}, "acme/webhooks"},
		{orgView{Show: orgShowSlowest, Page: 1}, "acme/Web-shop"},
		{orgView{Show: orgShowAll, Page: 1}, "acme/Web-shop,acme/api,acme/docs,acme/webhooks"},
	} {
		o := s.orgForView(context.Background(), req, repos, c.view, build)
		if got := strings.Join(orgPageNames(o), ","); got != c.want {
			t.Errorf("%+v: %s, want %s", c.view, got, c.want)
		}
		// The answer card counts every repository, whatever is shown.
		if o.Answer.Lead != "2 repositories need you" {
			t.Errorf("%+v: answer %q", c.view, o.Answer.Lead)
		}
		if c.view.Filtered() && o.Showing() != fmt.Sprintf("Showing %d of %d", o.Shown, o.Total) {
			t.Errorf("%+v: showing %q", c.view, o.Showing())
		}
		for _, g := range o.Groups {
			if !g.Open {
				t.Errorf("%+v: group %s is closed", c.view, g.Name)
			}
		}
	}
	for _, c := range []struct {
		view orgView
		want string
	}{
		{orgView{Q: "mobile", Show: orgShowAll, Page: 1}, "No repository's name has “mobile” in it."},
		{orgView{Q: "docs", Show: orgShowNeeds, Page: 1}, "Nothing needs you in the repositories named like “docs”."},
		{orgView{Q: "api", Show: orgShowSlowest, Page: 1}, "No times to merge yet in the repositories named like “api”."},
	} {
		o := s.orgForView(context.Background(), req, repos, c.view, build)
		e := o.Empty()
		if e == nil || e.Text != c.want || e.Action == nil || e.Action.Href != "/" || len(o.Groups) != 0 {
			t.Errorf("%+v: empty %+v, %d groups", c.view, e, len(o.Groups))
		}
	}
}

// #4129: the address keeps the view; anything not understood is the
// default.
func TestOrgViewOf(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		q     string
		want  orgView
		query string
	}{
		{"", orgView{Show: orgShowAll, Page: 1}, ""},
		{"q=+web+&show=needs&page=3", orgView{Q: "web", Show: orgShowNeeds, Page: 3}, "page=3&q=web&show=needs"},
		{"show=slowest", orgView{Show: orgShowSlowest, Page: 1}, "show=slowest"},
		{"show=everything&page=-2", orgView{Show: orgShowAll, Page: 1}, ""},
		{"page=x", orgView{Show: orgShowAll, Page: 1}, ""},
		{"page=100000", orgView{Show: orgShowAll, Page: 1}, ""},
		{"q=" + strings.Repeat("é", orgQueryMax+5), orgView{Q: strings.Repeat("é", orgQueryMax), Show: orgShowAll, Page: 1}, ""},
	} {
		v, _ := url.ParseQuery(c.q)
		got := orgViewOf(v)
		if got != c.want {
			t.Errorf("%q: %+v, want %+v", c.q, got, c.want)
		}
		if c.query != "" && got.Query() != c.query {
			t.Errorf("%q: query %q, want %q", c.q, got.Query(), c.query)
		}
	}
}

// #4129: the page works without JavaScript (a GET form, links with
// addresses) and with htmx (the list alone, the address kept); the search
// has a label, Show is a named radio group, the links go to Add a
// repository and Projects. "Find" with nothing typed puts the person in
// the box (app.js).
func TestOrgFindHandlers(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	repos := orgRepos("acme", 30)
	s.listReposFn = func(context.Context, *http.Request) ([]string, error) { return repos, nil }

	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), `"form[role=search]"`) || !strings.Contains(string(js), "if (box && !box.value.trim()) box.focus();") {
		t.Error("app.js doesn't answer Find pressed with nothing typed")
	}

	w := httptest.NewRecorder()
	s.home(w, httptest.NewRequest("GET", "/?q=r0&show=slowest", nil))
	body := w.Body.String()
	for _, want := range []string{
		`<form id="org-find" class="org-find" role="search" method="get" action="/"`,
		`<label for="find-repo">Find a repository</label>`,
		`<input id="find-repo" type="search" name="q" value="r0"`,
		`<div id="org-show" class="org-show"><div class="choices" role="radiogroup" aria-label="Show">`,
		`<input type="radio" name="show" value="slowest" checked>`,
		`<input type="radio" name="show" value="all">`,
		`<button type="submit" class="secondary">Find</button>`,
		"No times to merge yet in the repositories named like “r0”.",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /?q=r0&show=slowest lacks %q", want)
		}
	}

	w = httptest.NewRecorder()
	s.home(w, httptest.NewRequest("GET", "/?page=2", nil))
	body = w.Body.String()
	for _, want := range []string{"Showing 26–30 of 30", `href="/" hx-get="/home/part" hx-target="#org-list" hx-select="#org-list" hx-swap="outerHTML show:#repos-title:top">Previous 25</a>`, `>acme/r029</a>`, `href="/w/acme?open=group">Projects and their limits</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /?page=2 lacks %q", want)
		}
	}
	if strings.Contains(body, ">acme/r000</a>") || strings.Contains(body, "Next ") {
		t.Error("page 2 shows page 1's rows or a next page")
	}

	r := httptest.NewRequest("GET", "/home/part?q=r02&page=1", nil)
	r.Header.Set("HX-Request", "true")
	w = httptest.NewRecorder()
	s.homePart(w, r)
	body = w.Body.String()
	if got := w.Header().Get("HX-Replace-Url"); got != "/?q=r02" {
		t.Errorf("HX-Replace-Url %q, want /?q=r02", got)
	}
	if !strings.Contains(body, `<div id="org-list">`) || strings.Contains(body, "<html") || !strings.Contains(body, "Showing 10 of 10") {
		t.Errorf("the list for htmx:\n%s", body)
	}

	// Add a repository sits at the bottom with the other links.
	o := s.orgForView(context.Background(), httptest.NewRequest("GET", "/", nil), repos, orgView{Show: orgShowAll, Page: 1}, s.orgRowFor)
	o.InstallURL = "https://git.example/apps/mergepace/installations/new"
	body = renderOrg(t, s, o)
	pager := body[strings.Index(body, `<div class="org-pager">`):]
	if !strings.Contains(pager, `href="https://git.example/apps/mergepace/installations/new" rel="noopener noreferrer">Add a repository ↗</a>`) ||
		!strings.Contains(pager, `href="/?page=2" hx-get="/home/part?page=2"`) || !strings.Contains(pager, ">Next 5</a>") {
		t.Errorf("the links under the list:\n%s", pager)
	}
}

// #5801: a group holding a repository with anything in Needs you is open
// with that count, and never says "All good".
func TestOrgGroupsNeedOpensWithCount(t *testing.T) {
	t.Parallel()

	d := orgData{Groups: []orgGroup{
		{Name: "quiet", Going: goingOK, Tone: toneGreen, Rows: []orgRow{{Name: "a/q"}}},
		{Name: "busy", Going: goingOK, Tone: toneGreen, Rows: []orgRow{{Name: "a/b", needs: 2}, {Name: "a/c", alertN: 1}}},
		{Name: "red", Going: goingRed, Tone: toneRed, Rows: []orgRow{{Name: "a/r", needs: 1}}},
	}}
	orgGroupsNeed(&d)
	if g := d.Groups[0]; g.Open || g.Going != goingOK || g.NeedsN != 0 {
		t.Errorf("quiet group %+v", g)
	}
	if g := d.Groups[1]; !g.Open || g.Going != "3 need you" || g.Tone != toneAmber || g.NeedsN != 3 {
		t.Errorf("busy group %+v", g)
	}
	if g := d.Groups[2]; !g.Open || g.Going != goingRed || g.NeedsN != 1 {
		t.Errorf("a problem keeps its word: %+v", g)
	}
}

// The home lists projects flat for a person in one organization and under
// each organization's name for a person in more than one (#5828).
func TestOrgHomeGroupsOnlyForMoreThanOneOrganization(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		repos   []string
		groups  int
		plain   bool
		heading []string
	}{
		{"none", nil, 0, false, nil},
		{"one", []string{"acme/a", "acme/b"}, 1, true, nil},
		{"two", []string{"acme/a", "beta/b", "beta/c"}, 2, false, []string{"acme", "beta"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, _ := orgSite(t)
			o := s.orgPage(context.Background(), c.repos)
			if len(o.Groups) != c.groups {
				t.Fatalf("groups = %d, want %d: %+v", len(o.Groups), c.groups, o.Groups)
			}
			body := renderOrg(t, s, o)
			for i, g := range o.Groups {
				if g.Plain != c.plain {
					t.Errorf("group %d Plain = %v, want %v", i, g.Plain, c.plain)
				}
			}
			for i, h := range c.heading {
				if o.Groups[i].Name != h || !strings.Contains(body, `aria-label="`+h+`"`) {
					t.Errorf("group %d should be headed %q: %q", i, h, o.Groups[i].Name)
				}
			}
			if c.plain && strings.Contains(body, "<details class=\"org-group card\" aria-label=\"acme\"") {
				t.Error("one organization must show the flat list")
			}
		})
	}
}
