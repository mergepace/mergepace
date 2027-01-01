package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/mustread"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// mustReadCheckDB is mustReadDB that also reads the receipts back
// (MustReadReceiptStore).
type mustReadCheckDB struct {
	mustReadDB
}

func (d mustReadCheckDB) ReferenceReceipts(_ context.Context, repo, run string) ([]store.ReferenceReceipt, error) {
	d.refs.mu.Lock()
	defer d.refs.mu.Unlock()
	var out []store.ReferenceReceipt
	for _, r := range d.refs.receipts {
		if strings.EqualFold(r.Repo, repo) && r.Run == run {
			out = append(out, r)
		}
	}
	return out, nil
}

// mustReadCheckApp is mustReadApp (acme/app private, #6 for web/**) whose
// receipts are read back, and the merge answer of pull request #2, which
// does #6 and changes web/a.go.
func mustReadCheckApp(t *testing.T) (*Server, *refsDB, mergeAnswer) {
	t.Helper()
	app, db, kept := mustReadApp(t, true)
	app.Launch.Store = mustReadCheckDB{mustReadDB{skillStartsDB{newStartsDB(), db}, kept}}
	return app, db, mergeAnswer{Repo: "acme/app", PR: 2, Head: strings.Repeat("ab", 20), tasks: []string{"#6"}, files: []string{"web/a.go"}}
}

// mustReadLinesOf is the must-read lines of ans, as "id result".
func mustReadLinesOf(t *testing.T, app *Server, ans mergeAnswer) ([]principleResult, []string) {
	t.Helper()
	lines, _, err := mustReadLines(context.Background(), app, ans)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range lines {
		out = append(out, l.Rule.ID+" "+string(l.Result.Outcome))
	}
	return lines, out
}

// A pull request whose builder claimed its task through Mergepace holds on
// each must-read its builder gets (Send it back, the default), at the
// versions the task keeps: the guides and the handbook, not the API guide
// (api/**) nor the reviewers' one. Reading them with get_reference and
// asking can_merge again is enough: the same head then passes, each with
// one "✓ Read:" line that never says it was followed.
func TestMustReadCheckReadingIsEnough(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	lines, got := mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:8 fail,mustread:7 fail" {
		t.Fatalf("lines %v", got)
	}
	rep := principleReport{Lines: lines}
	if !rep.holds() || len(sendBackFails(rep)) != 2 || lines[0].Rule.WhenFails != agentrules.SendBack {
		t.Fatalf("Send it back: holds %v, sent back for %+v", rep.holds(), sendBackFails(rep))
	}
	text := principleText(rep)
	if !strings.Contains(text, "✗ Not received: Guides (version bbb222). **Next:** the agent reads it and checks its change.") {
		t.Fatalf("check text:\n%s", text)
	}
	d := checkDraft{}
	var allowed mergeAnswer
	allowed.Allowed = true
	applyPrinciples(&d, &allowed, rep)
	if allowed.Allowed || d.Check.Conclusion != "failure" || !strings.Contains(d.Check.Message.Next, "No new commit is needed") {
		t.Fatalf("applied: allowed %v, %q, %q", allowed.Allowed, d.Check.Conclusion, d.Check.Message.Next)
	}
	if why := principlesWhy(rep, false); !strings.Contains(why, "asks can_merge again: no new commit is needed") {
		t.Fatalf("can_merge why: %q", why)
	}

	get := mcpTool(t, app, "get_reference")
	for _, args := range []string{`{"repo":"acme/app","id":7,"agent":"b1"}`, `{"repo":"acme/app","id":8,"doc":"docs/a.md","agent":"b1"}`} {
		if _, err := get(ctx, args); err != nil {
			t.Fatalf("get_reference %s: %v", args, err)
		}
	}
	lines, got = mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:8 pass,mustread:7 pass" {
		t.Fatalf("after reading: %v", got)
	}
	rep = principleReport{Lines: lines}
	text = principleText(rep)
	for _, want := range []string{"✓ Read: Guides bbb222", "✓ Read: Handbook aaa111"} {
		if !strings.Contains(text, want) {
			t.Fatalf("check text lacks %q:\n%s", want, text)
		}
	}
	for _, l := range lines {
		if strings.Contains(mustReadLineText(l), "follow") {
			t.Fatalf("a line says it was followed: %q", mustReadLineText(l))
		}
	}
	if rep.holds() {
		t.Fatal("still holds after reading")
	}
	part, _, _ := app.principlesFor(context.Background(), "acme/app", rep)
	if len(part.MustReadCheck) != 2 || !part.MustReadCheck[0].Received || part.MustReadCheck[0].Version != "bbb222" || len(part.Principles) != 0 {
		t.Fatalf("can_merge part %+v", part)
	}
}

// A read counts for the task of the agent's newest claim after it gave
// the claim back, as can_merge asks it to.
func TestMustReadCheckReadAfterTheClaim(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	ctx := connectorCtx("octo", 1)
	res, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`)
	if err != nil {
		t.Fatal(err)
	}
	l := res.(withRepo).Lease
	app.ClaimEvent("granted", *l) // as the claim store reports it
	if err := app.Router.Leases.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mcpTool(t, app, "get_reference")(ctx, `{"repo":"acme/app","id":7,"agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	if _, got := mustReadLinesOf(t, app, ans); strings.Join(got, ",") != "mustread:8 fail,mustread:7 pass" {
		t.Fatalf("lines %v", got)
	}
}

// Nothing holds a pull request no agent claimed (its task keeps no
// version and nobody claimed it), and a must-read marked after the work
// started (its task keeps no version of it) only says so.
func TestMustReadCheckHoldsNothingUnclaimed(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	ans.tasks = []string{"#99"}
	if _, got := mustReadLinesOf(t, app, ans); len(got) != 0 {
		t.Fatalf("a pull request nobody claimed: %v", got)
	}

	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	// Marked after #6 was claimed: the API guide, for web/** now.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences[2].Files = []string{"web/**"}
	}); err != nil {
		t.Fatal(err)
	}
	app.refsDBOf(t).setFiles(9, []string{"web/**"})
	ans.tasks = []string{"#6"}
	lines, got := mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:9 pass,mustread:8 fail,mustread:7 fail" {
		t.Fatalf("lines %v", got)
	}
	if !lines[0].MustRead.After || !strings.Contains(mustReadLineText(lines[0]), "marked after this started") {
		t.Fatalf("marked after: %+v %q", lines[0].MustRead, mustReadLineText(lines[0]))
	}
}

// With the claim's files known (the claim store reports its events), a
// must-read marked after the claim for files the claim covers still says
// "marked after this started": only a must-read the claim's files never
// matched is brought in from outside.
func TestMustReadCheckMarkedAfterWithClaimKnown(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	app.Router.Leases.OnEvent = app.ClaimEvent // as the server wires it
	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	if got := claimPathsOf(context.Background(), app.Events, app.TaskClaims, "acme/app", []string{"#6"}); len(got) == 0 {
		t.Fatal("the claim's files are unknown: the test would only cover the fallback")
	}
	// Marked after #6 was claimed: the API guide, for web/** now.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences[2].Files = []string{"web/**"}
	}); err != nil {
		t.Fatal(err)
	}
	app.refsDBOf(t).setFiles(9, []string{"web/**"})
	lines, got := mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:9 pass,mustread:8 fail,mustread:7 fail" {
		t.Fatalf("lines %v", got)
	}
	if !lines[0].MustRead.After || !strings.Contains(mustReadLineText(lines[0]), "marked after this started") {
		t.Fatalf("marked after: %+v %q", lines[0].MustRead, mustReadLineText(lines[0]))
	}
}

// A claim that matched no must-read keeps no version, yet its pull request
// can bring one in from a file outside the claim's paths (#1662): that one
// waits to be read, and reading it clears it.
func TestMustReadCheckClaimKeptNothing(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	app.Router.Leases.OnEvent = app.ClaimEvent // as the server wires it
	// Nothing for #6's files (web/**) is a must-read when it is claimed.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences[0].Files = []string{"none/**"}
		st.AgentReferences[1].Files = []string{"none/**"}
	}); err != nil {
		t.Fatal(err)
	}
	app.refsDBOf(t).setFiles(7, []string{"none/**"})
	app.refsDBOf(t).setFiles(8, []string{"none/**"})
	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	// The pull request also changes api/**, outside the claim: the API guide.
	ans.files = []string{"web/a.go", "api/b.go"}
	lines, got := mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:9 fail" {
		t.Fatalf("lines %v", got)
	}
	if lines[0].MustRead.After || strings.Contains(mustReadLineText(lines[0]), "marked after this started") {
		t.Fatalf("said marked after: %+v %q", lines[0].MustRead, mustReadLineText(lines[0]))
	}
	if _, err := mcpTool(t, app, "get_reference")(ctx, `{"repo":"acme/app","id":9,"agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	if _, got := mustReadLinesOf(t, app, ans); strings.Join(got, ",") != "mustread:9 pass" {
		t.Fatalf("after reading: %v", got)
	}
}

// refsDBOf is the refsDB under a mustReadCheckApp's launcher store.
func (s *Server) refsDBOf(t *testing.T) *refsDB {
	t.Helper()
	return s.Launch.Store.(mustReadCheckDB).refs
}

// setFiles sets the files a saved reference is for.
func (f *refsDB) setFiles(id int64, files []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.repo {
		if f.repo[i].ID == id {
			f.repo[i].Reference.Files = files
		}
	}
}

// A must-read whose text can't be read (never read from its source) holds
// nothing and is no line: admins get one Needs-you item for it instead.
func TestMustReadCheckUnreadableHoldsNothing(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	down := agentrules.Reference{Source: "web", Address: "https://docs.example.com/down", Title: "Down guide", MustRead: true}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = append(st.AgentReferences, down)
	}); err != nil {
		t.Fatal(err)
	}
	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	lines, unread, err := mustReadLines(context.Background(), app, ans)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.Rule.Title == "Down guide" {
			t.Fatalf("an unreadable must-read is a line: %+v", l)
		}
	}
	if len(unread) != 1 || unread[0].Title != "Down guide" {
		t.Fatalf("unread %+v", unread)
	}
	keepMustRead(app, ans.Repo, ans.PR, ans.Head, principleReport{Lines: lines}, unread)
	d := liveData{Repo: "acme/app", Unread: mustReadUnread(app, "acme/app")}
	rows := d.NeedRows()
	if len(rows) != 1 || rows[0].Title != "Fix “Down guide”: it can't be read" || rows[0].Action == nil || rows[0].Action.Href != "/r/acme/app/knowledge?open=docs2" {
		t.Fatalf("rows %+v", rows)
	}
	if n := d.FirstNeed(); n == nil || n.Text != rows[0].Title {
		t.Fatalf("banner %+v", n)
	}
	// Only a viewer who may change the rules gets it.
	r := httptest.NewRequest(http.MethodGet, "/r/acme/app", nil)
	r.Header.Set("Authorization", "Bearer x")
	if got := unreadNeedsFor(context.Background(), app, r, "acme/app"); len(got) != 0 {
		t.Fatalf("an agent's call gets %+v", got)
	}
	// Readable again: the next check forgets it.
	keepMustRead(app, ans.Repo, ans.PR, ans.Head, principleReport{}, nil)
	if got := mustReadUnread(app, "acme/app"); len(got) != 0 {
		t.Fatalf("still kept: %+v", got)
	}
}

// Each of the three choices does what it does for a principle, through
// the same lines: Warn shows it and holds nothing; Send it back holds the
// head and sends a builder back; Block the merge holds it without a send
// back until an admin lets this commit merge (applyWaivers), and Let it
// merge finds it after the check (savedReport, keptMustReadRule).
func TestMustReadCheckThreeChoices(t *testing.T) {
	t.Parallel()
	ref := servedRef{out: referenceOut{ID: 7, Title: "Database guide", Pin: "4f2a91c0", From: agentrules.Repository("acme/app", nil).From}}
	cands := []mustReadCand{{id: 7, title: "Database guide", text: "Use the pool.", kept: true,
		ref: mustreadRef("7", "Database guide", "4f2a91c0")}}
	for _, tc := range []struct {
		choice        string
		holds, sent   bool
		mark, outcome string
	}{
		{agentrules.Warn, false, false, "⚠ Not received", "fail"},
		{agentrules.SendBack, true, true, "✗ Not received", "fail"},
		{agentrules.BlockMerge, true, false, "✗ Not received", "fail"},
	} {
		lines := mustReadDecide(cands, []servedRef{ref}, nil, nil, tc.choice)
		rep := principleReport{Lines: lines}
		if len(lines) != 1 || string(lines[0].Result.Outcome) != tc.outcome || rep.holds() != tc.holds || (len(sendBackFails(rep)) > 0) != tc.sent {
			t.Fatalf("%s: lines %+v, holds %v, sent back %v", tc.choice, lines, rep.holds(), sendBackFails(rep))
		}
		if !strings.HasPrefix(mustReadLineText(lines[0]), tc.mark) {
			t.Fatalf("%s: %q", tc.choice, mustReadLineText(lines[0]))
		}
	}

	_, app := connectorApp(t, "admin")
	head := strings.Repeat("cd", 20)
	waivers := &memWaivers{}
	app.PrincipleWaivers = waivers
	lines := mustReadDecide(cands, []servedRef{ref}, nil, nil, agentrules.BlockMerge)
	keepMustRead(app, "acme/app", 3, head, principleReport{Lines: lines}, nil)
	rule, ok := keptMustReadRule(app, "acme/app", 3, head, "mustread:7")
	if !ok || rule.Title != "Database guide" {
		t.Fatalf("Let it merge doesn't find it: %+v %v", rule, ok)
	}
	if _, ok := keptMustReadRule(app, "acme/app", 3, strings.Repeat("ef", 20), "mustread:7"); ok {
		t.Fatal("found on another head")
	}
	if _, err := waivers.SavePrincipleWaiver(context.Background(), store.PrincipleWaiver{Repo: "acme/app", PR: 3, Head: head, Principle: "mustread:7", ByLogin: "octo"}); err != nil {
		t.Fatal(err)
	}
	rep := principleReport{Lines: keptMustReadLines(app, "acme/app", 3, head)}
	app.applyWaivers(context.Background(), "acme/app", 3, head, &rep)
	if rep.holds() || rep.Lines[0].Result.Outcome != waivedOutcome || !strings.Contains(mustReadLineText(rep.Lines[0]), "let merge on this commit by octo") {
		t.Fatalf("waived: %+v %q", rep.Lines, mustReadLineText(rep.Lines[0]))
	}
	if w := (waiveRow{PR: 3, Short: "cdcdcdc", Principle: "mustread:7", Title: "Database guide"}).Looser(); !strings.HasPrefix(w, "Looser: #3 can merge") || !strings.Contains(w, "Database guide") {
		t.Fatalf("looser %q", w)
	}
}

// mustreadRef is a must-read reference for every task and role.
func mustreadRef(id, name, version string) mustread.Ref {
	return mustread.Ref{ID: id, Name: name, Version: version, MustRead: true, Readable: true}
}

// A text longer than one answer serves (sources.MaxDocBytes) counts as
// received once its first part was read, and its line says only the first
// part was read, never that it was read whole.
func TestMustReadCheckCutText(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", sources.MaxDocBytes+10)
	ref := servedRef{out: referenceOut{ID: 7, Title: "Database guide", Pin: "4f2a91c0"}}
	cands := []mustReadCand{{id: 7, title: "Database guide", text: long, kept: true, ref: mustreadRef("7", "Database guide", "4f2a91c0")}}
	lines := mustReadDecide(cands, []servedRef{ref}, nil, []mustread.Read{{ID: "7", Version: "4f2a91c0"}}, agentrules.SendBack)
	if len(lines) != 1 || lines[0].Result.Outcome != principles.Pass || !lines[0].MustRead.Part {
		t.Fatalf("lines %+v", lines)
	}
	if got := mustReadLineText(lines[0]); got != "✓ Read: Database guide 4f2a91c (only its first 200 KB: the rest is cut, so it wasn't read whole)" {
		t.Fatalf("line %q", got)
	}
	short := mustReadDecide([]mustReadCand{{id: 7, title: "Database guide", text: "Use the pool.", kept: true, ref: mustreadRef("7", "Database guide", "4f2a91c0")}},
		[]servedRef{ref}, nil, []mustread.Read{{ID: "7", Version: "4f2a91c0"}}, agentrules.SendBack)
	if got := mustReadLineText(short[0]); got != "✓ Read: Database guide 4f2a91c" {
		t.Fatalf("line %q", got)
	}
	// A folder counts by its first document.
	guides := agentrules.Reference{Source: "git", Address: "acme/handbook:docs"}
	if !cutWhenRead(guides, "## docs/a.md\n\n"+long+"\n\n## docs/b.md\n\nShort.") || cutWhenRead(guides, "## docs/a.md\n\nShort.\n\n## docs/b.md\n\n"+long) {
		t.Fatal("a folder's first document decides")
	}
}

// A start key's run that received a skill in place before it claimed its
// task carries it over to the task when it claims it; any other caller
// carries nothing.
func TestMustReadCheckStartCarriesItsReceipts(t *testing.T) {
	t.Parallel()
	app, db, _ := mustReadCheckApp(t)
	got := app.Launch.Store.(mustReadCheckDB)
	if err := got.SaveReferenceReceipt(context.Background(), store.ReferenceReceipt{Repo: "acme/app", Run: "start:s-1", ReferenceID: 7, Version: "aaa111", How: store.ReadInPlace}); err != nil {
		t.Fatal(err)
	}
	carryStartReceipts(connectorCtx("octo", 1), app, "acme/app", "#6")
	if r := db.receiptsOf(7); len(r) != 1 {
		t.Fatalf("a connector session carried %v", r)
	}
	ctx := context.WithValue(context.Background(), keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-1"})
	carryStartReceipts(ctx, app, "acme/app", "#6")
	if r := db.receiptsOf(7); !containsAll(r, "start:s-1@aaa111", "task:#6@aaa111") {
		t.Fatalf("receipts %v", r)
	}
}

// A must-read that only a file outside the task's Paths brings in (the API
// guide, api/**, for a task on web/**) wasn't marked after the work started:
// it waits to be read, and reading it clears it (#1662).
func TestMustReadCheckOutsidePathsWaitsToBeRead(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	app.Router.Leases.OnEvent = app.ClaimEvent // as the server wires it: the claim keeps its files
	ctx := connectorCtx("octo", 1)
	if _, err := mcpTool(t, app, "next_task")(ctx, `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	ans.files = []string{"web/a.go", "api/x.go"}
	lines, got := mustReadLinesOf(t, app, ans)
	if strings.Join(got, ",") != "mustread:9 fail,mustread:8 fail,mustread:7 fail" {
		t.Fatalf("lines %v", got)
	}
	if lines[0].MustRead.After || strings.Contains(mustReadLineText(lines[0]), "marked after this started") {
		t.Fatalf("outside the Paths shown as marked after: %q", mustReadLineText(lines[0]))
	}
	for _, args := range []string{`{"repo":"acme/app","id":7,"agent":"b1"}`, `{"repo":"acme/app","id":8,"doc":"docs/a.md","agent":"b1"}`, `{"repo":"acme/app","id":9,"agent":"b1"}`} {
		if _, err := mcpTool(t, app, "get_reference")(ctx, args); err != nil {
			t.Fatalf("get_reference %s: %v", args, err)
		}
	}
	if _, got := mustReadLinesOf(t, app, ans); strings.Join(got, ",") != "mustread:9 pass,mustread:8 pass,mustread:7 pass" {
		t.Fatalf("after reading: %v", got)
	}
}
