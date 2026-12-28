package web

import (
	"context"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// When no agent can do a needed kind's review (no strong reviewer
// connection), Needs you says so for that pull request, with two ways on:
// connect one, or a person approves, which counts for the kind (#1234).
func TestNeedsYouKindWaits(t *testing.T) {
	t.Parallel()
	why := dispatch.KindNoStrongWhy("API compatibility", 42)
	r := liveData{Repo: "acme/app"}.stuckRow(0, stuckLine{Item: stuck.Item{Kind: stuck.StartBlocked, Ref: "acme/app", Why: why}})
	if r.Title != "Get the API compatibility review of #42" {
		t.Fatalf("title %q", r.Title)
	}
	if r.Action == nil || r.Action.Label != "Add a strong reviewer" || !strings.Contains(r.Action.Href, "role=reviewer&tier=strong") {
		t.Fatalf("action %+v", r.Action)
	}
	if len(r.Also) != 1 || r.Also[0].Href != whyPRPath("acme/app", 42) {
		t.Fatalf("also %+v", r.Also)
	}
	if len(r.Details) != 2 || r.Details[0] != why || !strings.Contains(r.Details[1], "a person's approval counts for the API compatibility review") {
		t.Fatalf("details %q", r.Details)
	}
	// Any other line that only looks like it is left as it was.
	for _, l := range []stuckLine{
		{Item: stuck.Item{Kind: stuck.StartBlocked, Why: "The Database review of #x needs a strong agent"}},
		{Item: stuck.Item{Kind: stuck.NeedsAnswer, Why: why}},
	} {
		if _, _, ok := kindWaits(l); ok {
			t.Errorf("read as a kind's wait: %+v", l)
		}
	}
}

// A decision that can't read the kinds of reviewers isn't allowed (fail
// closed); one whose needed kinds all approved, or that calls none, stays
// as the rules decided (#1234).
func TestKindsHold(t *testing.T) {
	t.Parallel()
	allowed := func() mergeAnswer {
		a := mergeAnswer{}
		a.Allowed = true
		return a
	}
	a := allowed()
	kindsHold(&a, &prWho{kindsErr: errStartUnread})
	if a.Allowed || !a.kindsHeld || !a.kindsUnread || !strings.Contains(a.Why, kindsUnreadWhy) {
		t.Fatalf("kinds unread: %+v", a)
	}
	a = allowed()
	kindsHold(&a, &prWho{})
	if !a.Allowed || a.kindsHeld {
		t.Fatalf("no kind called: %+v", a)
	}
	if got := KindsWaitWhy([]string{"Database", "Security"}); got != "It waits for the Database and Security reviews: those kinds of reviewers are needed on top of the rules. Mergepace starts those reviewers, or a person with write access approves it." {
		t.Fatalf("two kinds: %q", got)
	}
}

// The dispatcher's facts list a head whose rules allow it but whose needed
// kind waits among WaitingKinds, not WaitingReview, so only that kind's
// reviewer is started for it, never the general one again (#1234).
func TestKindsWaitingInFacts(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{`{"number":1,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"agent/1","sha":"h1","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
	})
	ans := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	ans.Needs, ans.kindsHeld = "", true
	h.app.keepAnswer(ans)
	h.app.Router.Invalidate("acme/app")
	f := h.facts(t)
	if len(f.WaitingKinds) != 1 || f.WaitingKinds[0].PR != 1 || f.WaitingKinds[0].Head != "h1" || len(f.WaitingReview)+len(f.StartApproved) != 0 {
		t.Fatalf("waiting kinds %+v, waiting review %+v, approved %+v", f.WaitingKinds, f.WaitingReview, f.StartApproved)
	}
}

// kindBackend is carryBackend that also keeps what a kind's approval needs
// to stay after a new commit (approvals.KindStore).
type kindBackend struct {
	*carryBackend
	moves    map[approvals.KindMoveAsk]approvals.KindMove
	versions map[string]string // by commit, agent and kind
}

func kindVersionKey(a approvals.Approval) string { return a.SHA + " " + a.Agent + " " + a.Kind }

func (b *kindBackend) NewestKindApproved(_ context.Context, _ string, _ int, base, head, kind string, now time.Time) (string, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sha, ok := approvals.NewestOfKind(b.list, base, head, kind, now)
	return sha, ok, nil
}

func (b *kindBackend) KindMove(_ context.Context, ask approvals.KindMoveAsk) (approvals.KindMove, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.moves[ask]
	return m, ok, nil
}

func (b *kindBackend) SaveKindMove(_ context.Context, ask approvals.KindMoveAsk, m approvals.KindMove) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.moves[ask] = m
	return nil
}

func (b *kindBackend) KindVersion(_ context.Context, a approvals.Approval) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.versions[kindVersionKey(a)], nil
}

func (b *kindBackend) SaveKindVersion(_ context.Context, a approvals.Approval, version string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.versions[kindVersionKey(a)] = version
	return nil
}

// kindCarrySite is kindKeySite's server (the Database kind reads web/**,
// and #42 changes web/app.ts) with approvals in a database, on full SHAs:
// the general reviewer approved #42's head, and the Database reviewer an
// earlier commit, for the kind as it is. Since then README.md changed.
func kindCarrySite(t *testing.T) (*Server, *prHost, *kindBackend) {
	t.Helper()
	app, h, _ := kindKeySite(t, false)
	gh := httptest.NewTLSServer(fullSHAs(h.serve))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	h.compare = compareFiles("ahead", "README.md")
	be := &kindBackend{carryBackend: &carryBackend{}, moves: map[approvals.KindMoveAsk]approvals.KindMove{}, versions: map[string]string{}}
	app.Approvals = &approvals.Store{}
	if err := app.Approvals.UseBackend(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	general := approvals.Approval{Repo: "acme/app", PR: 42, SHA: carryHead, Agent: "rev/r1", At: time.Now().Add(-time.Minute), Base: "main", MakerID: 7}
	db := approvals.Approval{Repo: "acme/app", PR: 42, SHA: carryApproved, Agent: "rev/db", At: time.Now().Add(-time.Hour), Base: "main", MakerID: 7, Kind: "Database"}
	be.list = []approvals.Approval{general, db}
	kinds, err := kindReadsOf(context.Background(), app, "acme/app").kinds("acme/app")
	if err != nil || len(kinds) != 1 {
		t.Fatalf("kinds %+v %v", kinds, err)
	}
	be.versions[kindVersionKey(db)] = kinds[0].Version()
	return app, h, be
}

// compareFiles is GitHub's answer to a compare: its status and the files
// changed.
func compareFiles(status string, files ...string) string {
	list := make([]string, len(files))
	for i, f := range files {
		list[i] = `{"filename":"` + f + `","status":"modified"}`
	}
	return `{"status":"` + status + `","ahead_by":1,"commits":[{"sha":"` + carryHead + `"}],"files":[` + strings.Join(list, ",") + `]}`
}

// With none of its files changed since it approved, a kind's approval
// stays: the pull request may merge, and the check says for which commit
// it was given. What changed is read once and saved (#1235).
func TestKindApprovalStays(t *testing.T) {
	t.Parallel()
	app, _, be := kindCarrySite(t)
	for range 2 {
		app.forgetPR("acme/app", 42)
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		if !ans.Allowed || ans.kindsHeld || len(ans.kindLines) != 1 {
			t.Fatalf("allowed %v (%s), kinds %+v", ans.Allowed, ans.Why, ans.kindLines)
		}
		if c := app.checkDraftOf(ans, false); !hasFact(c.Message.Facts, '✓', "Database: approved aaaaaaa, none of its files changed since") || c.Conclusion != "success" {
			t.Fatalf("check: %+v", c)
		}
	}
	m, ok := be.moves[approvals.KindMoveAsk{Repo: "acme/app", PR: 42, Approved: carryApproved, Head: carryHead}]
	if !ok || !m.Known() || !slices.Equal(m.Files, []string{"README.md"}) {
		t.Fatalf("saved move %+v %v", m, ok)
	}
}

// A kind is asked again when one of its files changed since, when the kind
// itself changed, when the pull request merged into another branch then,
// and whenever what changed can't be told (#1235).
func TestKindApprovalAsksAgain(t *testing.T) {
	t.Parallel()
	many := make([]string, 300) // as many as GitHub lists: some may be missing
	for i := range many {
		many[i] = "docs/" + strconv.Itoa(i) + ".md"
	}
	for _, c := range []struct {
		name string
		edit func(*testing.T, *Server, *prHost, *kindBackend)
	}{
		{"its file changed", func(_ *testing.T, _ *Server, h *prHost, _ *kindBackend) {
			h.compare = compareFiles("ahead", "README.md", "web/page.ts")
		}},
		{"its file renamed away", func(_ *testing.T, _ *Server, h *prHost, _ *kindBackend) {
			h.compare = `{"status":"ahead","ahead_by":1,"files":[{"filename":"old/page.ts","previous_filename":"web/page.ts","status":"renamed"}]}`
		}},
		{"the kind changed", func(t *testing.T, app *Server, _ *prHost, _ *kindBackend) {
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Kinds[0].Text = "Locks and indexes." }); err != nil {
				t.Fatal(err)
			}
		}},
		{"the version of the kind wasn't saved", func(_ *testing.T, _ *Server, _ *prHost, be *kindBackend) { clear(be.versions) }},
		{"another base branch then", func(_ *testing.T, _ *Server, _ *prHost, be *kindBackend) { be.list[1].Base = "release" }},
		{"the branch was rewritten", func(_ *testing.T, _ *Server, h *prHost, _ *kindBackend) {
			h.compare = compareFiles("diverged", "README.md")
		}},
		{"too many files to list", func(_ *testing.T, _ *Server, h *prHost, _ *kindBackend) { h.compare = compareFiles("ahead", many...) }},
		{"the files can't be read", func(_ *testing.T, _ *Server, h *prHost, _ *kindBackend) { h.compare = "500" }},
		{"another kind's approval", func(_ *testing.T, _ *Server, _ *prHost, be *kindBackend) { be.list[1].Kind = "Security" }},
		{"the general reviewer's approval", func(_ *testing.T, _ *Server, _ *prHost, be *kindBackend) { be.list[1].Kind = "" }},
		{"no account behind it", func(_ *testing.T, _ *Server, _ *prHost, be *kindBackend) { be.list[1].MakerID = 0 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, h, be := kindCarrySite(t)
			c.edit(t, app, h, be)
			ans, err := app.decideMerge(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if ans.Allowed || !ans.kindsHeld || len(ans.kindLines) != 1 || ans.kindLines[0].State != approvals.KindWaiting {
				t.Fatalf("allowed %v (%s), kinds %+v; want it to wait for the kind", ans.Allowed, ans.Why, ans.kindLines)
			}
		})
	}
}

// Only the kind's approval stays: the general reviewer's of that same
// earlier commit doesn't, and the kind's never counts in its place (#1235).
func TestKindApprovalStaysNotGeneral(t *testing.T) {
	t.Parallel()
	app, _, be := kindCarrySite(t)
	be.list[0].SHA = carryApproved
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Allowed || ans.facts.ReviewerCount() != 0 || len(ans.kindLines) != 1 || ans.kindLines[0].State != approvals.KindStays {
		t.Fatalf("allowed %v, reviewers %d, kinds %+v", ans.Allowed, ans.facts.ReviewerCount(), ans.kindLines)
	}
}

// Approving as a kind saves which version of the kind it was given for;
// the general reviewer's approval saves none (#1235).
func TestKindApprovalSavesVersion(t *testing.T) {
	t.Parallel()
	app, _, _ := kindKeySite(t, false)
	be := &kindBackend{carryBackend: &carryBackend{}, versions: map[string]string{}}
	app.Approvals = &approvals.Store{}
	if err := app.Approvals.UseBackend(context.Background(), be); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s-00000000a1", "s-00000000e1"} {
		if _, err := approveKindKey(t, app, id); err != nil {
			t.Fatalf("approval %s: %v", id, err)
		}
	}
	kinds, err := kindReadsOf(context.Background(), app, "acme/app").kinds("acme/app")
	if err != nil || len(be.list) != 2 || len(be.versions) != 1 || be.versions[kindVersionKey(be.list[1])] != kinds[0].Version() {
		t.Fatalf("approvals %+v, versions %v (%v)", be.list, be.versions, err)
	}
}

// The dispatcher hears which kinds' approvals stay, so none of them is
// started again for the new commit (#1235).
func TestKindsStayInFacts(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{`{"number":1,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"agent/1","sha":"h1","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
	})
	ans := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	ans.kindLines = []approvals.KindLine{{Kind: "Database", State: approvals.KindStays, At: carryApproved}, {Kind: "Security"}}
	h.app.keepAnswer(ans)
	h.app.Router.Invalidate("acme/app")
	if f := h.facts(t); len(f.KindsStay) != 1 || !slices.Equal(f.KindsStay[1], []string{"Database"}) {
		t.Fatalf("kinds that stay: %v", f.KindsStay)
	}
}
