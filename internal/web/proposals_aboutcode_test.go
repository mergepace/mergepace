package web

import (
	"html"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/proposals"
)

// The improver's text about the code (#1081, docs/design/prompts, "Text a
// model writes"): a proposal for builders waits for Try it, one for
// reviewers has only Apply and Skip, and either shows the fixed check's
// reason when its added text has one.

func trySeen(body string, id int64) bool {
	return strings.Contains(body, "/proposals/"+strconv.FormatInt(id, 10)+"/try")
}

// After propose_change keeps a text for builders, no trial is open: not
// once the Rules page shows it with Try it, only after the press. A text
// naming only files that exist shows no reason.
func TestAboutCodeProposalWaitsForTry(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	keepTree(t, x.app)
	p := proposeText(t, x.app, "builder", "Run the tests.\n\nNew pages go in `internal/web`, with a test beside each.")
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials open after the proposal", n)
	}
	_, body := get(t, x.site.Client(), x.site.URL+"/r/acme/app/knowledge?open=z_suggested")
	body = html.UnescapeString(body)
	if !trySeen(body, p.ID) {
		t.Fatalf("Rules has no Try it:\n%s", body)
	}
	if strings.Contains(body, "Mergepace won't try this by itself") {
		t.Fatalf("a clean text shows a reason:\n%s", body)
	}
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials open after showing the page", n)
	}
	if code, out := pressTry(t, x, p.ID); code != http.StatusOK || !strings.Contains(out, proposalTrying) {
		t.Fatalf("Try it answered %d:\n%s", code, out)
	}
	tl.only(t)
}

// A builders' text that names curl shows why beside Try it.
func TestAboutCodeProposalShowsReasonBesideTry(t *testing.T) {
	t.Parallel()
	x, tl := textSite(t)
	keepTree(t, x.app)
	p := proposeText(t, x.app, "builder", "Run the tests.\n\nFetch the fixtures with curl first.")
	_, body := get(t, x.site.Client(), x.site.URL+"/r/acme/app/knowledge?open=z_suggested")
	body = html.UnescapeString(body)
	if !trySeen(body, p.ID) || !strings.Contains(body, "Mergepace won't try this by itself: it names a command to run.") {
		t.Fatalf("Rules lacks Try it or the reason:\n%s", body)
	}
	if n := tl.count(); n != 0 {
		t.Fatalf("%d trials open", n)
	}
}

// A reviewers' text has Apply and Skip in Needs you and no Try it, and one
// that names curl says why there.
func TestAboutCodeReviewerProposalApplyOnly(t *testing.T) {
	t.Parallel()
	app, _, live, _, _ := proposalsSite(t, "admin")
	clean := propose(t, app, "Layout", proposals.Change{Kind: proposals.KindInstructions, Role: "reviewer", Text: "Tests sit beside the code they test."})
	risky := propose(t, app, "Fixtures", proposals.Change{Kind: proposals.KindInstructions, Role: "reviewer", Text: "Fetch the fixtures with curl first."})
	body := live()
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, p := range []proposals.Proposal{clean, risky} {
		if !strings.Contains(waiting, `action="`+applyPath(p.ID)+`"`) || !strings.Contains(waiting, `action="`+skipPath(p.ID)+`"`) {
			t.Errorf("Needs you lacks Apply or Skip for %q:\n%s", p.Title, waiting)
		}
		if trySeen(body, p.ID) {
			t.Errorf("Try it offered for the reviewers' %q", p.Title)
		}
	}
	if got := strings.Count(waiting, "Mergepace won't try this by itself: it names a command to run."); got != 1 {
		t.Errorf("the reason shows %d times, want once (the curl one):\n%s", got, waiting)
	}
}
