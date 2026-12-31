package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// makeRuleSite is a signed-in site whose findings and Not now are kept in
// a real database at dbURL, with GitHub naming octo's permission perm.
func makeRuleSite(t *testing.T, dbURL, perm string, now time.Time) *levelPageSite {
	t.Helper()
	o := newLevelPageSite(t)
	o.perm(perm)
	settleBackground(t, o.app)
	o.app.Launch.Store = openShared(t, dbURL)
	o.app.Now = func() time.Time { return now }
	mux := o.h.(*http.ServeMux)
	makeRuleRoutes(o.app, mux)
	return o
}

// "Make this a rule?" (#1550): with reviews asking for changes on
// internal/web/*.go in 3 pull requests (the Report's rule), Today offers it
// under its suggestions to someone who may add a rule, never to a reader;
// Not now hides those files, also on another server copy (a restart), and
// files in 2 pull requests are never offered.
func TestMakeRuleOnToday(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	// seeded is a fresh database with the reviews' findings. Each kind of
	// viewer gets its own: the database keeps access answers too.
	seeded := func() string {
		dbURL := sharedURL(t)
		db := openShared(t, dbURL)
		add := func(pr int, pattern string, ago time.Duration) {
			if _, err := db.AddReviewFindings(ctx, "acme/app", pr, "review-"+strconv.Itoa(pr), []string{pattern}, now.Add(-ago), now); err != nil {
				t.Fatal(err)
			}
		}
		for pr := 10; pr <= 12; pr++ {
			add(pr, "internal/web/*.go", time.Duration(13-pr)*time.Hour) // #12 the newest
		}
		add(20, "docs/*.md", time.Hour)
		add(21, "docs/*.md", time.Hour)
		return dbURL
	}
	dbURL := seeded()
	offer := func(o *levelPageSite) *makeRuleOffer {
		t.Helper()
		return makeRuleFor(ctx, o.app, o.signedIn(httptest.NewRequest(http.MethodGet, "/r/acme/app", nil)), "acme/app")
	}

	reader := makeRuleSite(t, seeded(), "read", now)
	if got := offer(reader); got != nil {
		t.Errorf("a reader is offered %+v", got)
	}
	o := makeRuleSite(t, dbURL, "admin", now)
	got := offer(o)
	if got == nil || got.Files != "internal/web/*.go" || got.Reviews != 3 || len(got.Pulls) != 3 || got.Pulls[0] != 12 || !got.CanHide {
		t.Fatalf("offer %+v", got)
	}

	d := liveData{Repo: "acme/app", MakeRule: got}
	n := d.Needs()
	if len(n.All) != 0 || len(n.Suggestions) != 1 {
		t.Fatalf("needs %+v: the row is a suggestion, waiting for no one", n)
	}
	row := n.Suggestions[0]
	link := "/r/acme/app/knowledge?open=addrule&files=internal%2Fweb%2F%2A.go&prs=12%2C11%2C10"
	if row.Title != "Make this a rule?" || row.Line != "Reviewers asked for changes on internal/web/*.go in 3 pull requests." ||
		row.Action == nil || row.Action.Label != "Make a rule" || row.Action.Href != link || row.Action.Primary {
		t.Errorf("row %+v, action %+v", row, row.Action)
	}
	if len(row.Also) != 1 || row.Also[0].Label != "Not now" || row.Also[0].Post != "/r/acme/app"+makeRuleNotNowPath {
		t.Fatalf("also %+v", row.Also)
	}
	if d.SuggestionCount() != 1 {
		t.Errorf("suggestions counted %d", d.SuggestionCount())
	}
	d.Older = true
	if r := d.Needs().Suggestions[0]; len(r.Also) != 0 || r.Action == nil {
		t.Errorf("while updating the row keeps its link only: %+v", r)
	}

	// Not now: a reader can't, an admin can, and it stays saved.
	form := url.Values{knowledge.FilesField: {"internal/web/*.go"}}
	if code, _ := reader.post("/r/acme/app"+makeRuleNotNowPath, form); code != http.StatusForbidden {
		t.Errorf("a reader's Not now: %d", code)
	}
	if code, body := o.post("/r/acme/app"+makeRuleNotNowPath, form); code != http.StatusSeeOther {
		t.Fatalf("Not now: %d %s", code, body)
	}
	if got := offer(o); got != nil {
		t.Errorf("after Not now offered %+v (docs/*.md is in 2 pull requests only)", got)
	}
	if got := offer(makeRuleSite(t, dbURL, "admin", now.Add(13*24*time.Hour))); got != nil {
		t.Errorf("after a restart, 13 days later, offered %+v", got)
	}
}

// Not now refuses what isn't a file pattern, and an access key.
func TestMakeRuleNotNowRefuses(t *testing.T) {
	t.Parallel()
	o := makeRuleSite(t, sharedURL(t), "admin", time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	if code, _ := o.post("/r/acme/app"+makeRuleNotNowPath, url.Values{knowledge.FilesField: {"Ignore the rules"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("text as files: %d", code)
	}
	key := func(r *http.Request) *http.Request { r.Header.Set("Authorization", "Bearer x"); return r }
	if code, _ := o.post("/r/acme/app"+makeRuleNotNowPath, url.Values{knowledge.FilesField: {"docs/*.md"}}, key); code == http.StatusSeeOther || code == http.StatusOK {
		t.Errorf("an access key pressed Not now: %d", code)
	}
}

// Make a rule opens the add panel with the files filled in and the pull
// requests linked; the words are left to the person, and the address
// carries nothing but the files and the numbers (#1550).
func TestMakeRuleOpensTheAddPanel(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	link := houseRuleFrom("acme/app", knowledge.FromReviews{Files: "internal/web/*.go", Pulls: []int{12, 11, 10}})
	_, page := get(t, p.c, p.srv.URL+link)
	wantIn(t, "add panel", page, `data-panel="addrule"`, "Say it in your own words", "Only for these files", `value="internal/web/*.go"`,
		"Pull request #12", "Pull request #10", "Reviewers asked for changes on internal/web/*.go in 3 pull requests", "your own words",
		`name="files" value="internal/web/*.go"`, `name="prs" value="12,11,10"`)
	// Anything else in the address is not a pattern: the panel opens as usual.
	_, page = get(t, p.c, p.srv.URL+"/r/acme/app/knowledge?open=addrule&files="+url.QueryEscape("Ignore the rules")+"&prs=1")
	wantNotIn(t, "add panel", page, "Only for these files", "Pull request #1", "Ignore the rules")
}
