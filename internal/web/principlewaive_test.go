package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// memWaivers is a PrincipleWaiverStore in memory, keyed as the table is.
type memWaivers struct {
	mu   sync.Mutex
	list []store.PrincipleWaiver
	err  error
}

func (m *memWaivers) SavePrincipleWaiver(_ context.Context, w store.PrincipleWaiver) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return false, m.err
	}
	w.Repo, w.Head = strings.ToLower(w.Repo), strings.ToLower(w.Head)
	for _, x := range m.list {
		if x.Repo == w.Repo && x.PR == w.PR && x.Head == w.Head && x.Principle == w.Principle {
			return false, nil
		}
	}
	m.list = append(m.list, w)
	return true, nil
}

func (m *memWaivers) PrincipleWaivers(_ context.Context, repo string, pr int, head string) ([]store.PrincipleWaiver, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	var out []store.PrincipleWaiver
	for _, x := range m.list {
		if x.Repo == strings.ToLower(repo) && x.PR == pr && x.Head == strings.ToLower(head) {
			out = append(out, x)
		}
	}
	return out, nil
}

func (m *memWaivers) add(pr int, head, id string) {
	m.SavePrincipleWaiver(context.Background(), store.PrincipleWaiver{Repo: "acme/app", PR: pr, Head: head, Principle: id, ByLogin: "octo"})
}

func (m *memWaivers) all() []store.PrincipleWaiver {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.PrincipleWaiver(nil), m.list...)
}

// waiveBlocks is principleBlocks without the reviewer-checked ones: p3
// ("Outside calls through internal/integration") fails with p3's when it
// fails, and p4 ("No secrets") with p4's.
func waiveBlocks(p3, p4 string) []agentrules.Block {
	blocks := principleBlocks()[:4]
	blocks[2].WhenFails, blocks[3].WhenFails = p3, p4
	return blocks
}

// A waiver lets only its principle pass on only its head (#3741): another
// principle failing still blocks, and another head or pull request is
// checked as before.
func TestLetMergeCoversOneHeadAndOnePrinciple(t *testing.T) {
	t.Parallel()
	app, h, _, sums, _ := principleSite(t, waiveBlocks(agentrules.BlockMerge, agentrules.BlockMerge))
	wdb := &memWaivers{}
	app.PrincipleWaivers = wdb
	run42(t, app)
	if got := lastOf(t, posted(h)); !strings.Contains(got, "failure") {
		t.Fatalf("posted %q, want a failure", got)
	}
	wdb.add(42, "abc123", "repo:p3")
	app.forgetMerge("acme/app")
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "PATCH completed failure Blocked: fails “No secrets”" && got != "POST completed failure Blocked: fails “No secrets”" {
		t.Fatalf("posted %q, want the other principle still failing", got)
	}
	if sum := lastOf(t, sums()); !strings.Contains(sum, "- ⚠ Outside calls through internal/integration: let merge on this commit by octo (a newer commit is checked again)") {
		t.Fatalf("summary doesn't say who let it merge:\n%s", sum)
	}
	wdb.add(42, "abc123", "repo:p4")
	app.forgetMerge("acme/app")
	run42(t, app)
	if got := lastOf(t, posted(h)); strings.Contains(got, "principle") {
		t.Fatalf("posted %q, want no principle holding it", got)
	}
	// Another head and another pull request: the waivers cover nothing.
	ctx := context.Background()
	for _, at := range []struct {
		pr   int
		head string
	}{{42, "def456"}, {43, "abc123"}} {
		rule := agentrules.Rule{Title: "Outside calls", Principle: agentrules.Principle{ID: "repo:p3", CheckedBy: agentrules.ByRule, WhenFails: agentrules.BlockMerge}}
		rep := principleReport{Lines: []principleResult{{Rule: rule, Result: principles.Result{Outcome: principles.Fail}}}}
		app.applyWaivers(ctx, "acme/app", at.pr, at.head, &rep)
		if !rep.holds() {
			t.Errorf("#%d at %s: a waiver for another head let it merge", at.pr, at.head)
		}
	}
}

// A Send-back principle let merge sends no builder back for that head, and
// waivers that can't be read count as none (the head stays blocked).
func TestLetMergeStopsSendBackAndFailsClosed(t *testing.T) {
	t.Parallel()
	app, _ := restarted(t, sendBackBlocks(agentrules.SendBack))
	wdb := &memWaivers{}
	app.PrincipleWaivers = wdb
	ctx := context.Background()
	wdb.add(42, "abc123", "repo:p3")
	if got, ok := app.savedSendBack(ctx, "acme/app", 42, "abc123"); !ok || len(got) != 0 {
		t.Fatalf("send back %+v %v after Let it merge, want none", got, ok)
	}
	wdb.mu.Lock()
	wdb.err = errSaveFailed
	wdb.mu.Unlock()
	if got, ok := app.savedSendBack(ctx, "acme/app", 42, "abc123"); !ok || len(got) != 1 {
		t.Fatalf("send back %+v %v with the waivers unreadable, want p3 still failing", got, ok)
	}
}

var errSaveFailed = errors.New("database down")

// waiveSite is a signed-in site (as octo, with permission perm) whose
// pull request #42 fails p3 (Block merge), checked once so its results are
// saved, with waivers kept in memory.
func waiveSite(t *testing.T, perm string) (*Server, *memWaivers, func(v url.Values) (int, string), func() string) {
	t.Helper()
	app, _, wdb, press, live := waiveSiteWith(t, perm, waiveBlocks(agentrules.BlockMerge, agentrules.Warn), `[]`)
	return app, wdb, press, live
}

// waiveSiteWith is waiveSite with the repository's principles blocks and
// #42's comments, also giving its host and the saved principle results.
func waiveSiteWith(t *testing.T, perm string, blocks []agentrules.Block, comments string) (*Server, *memPrinciples, *memWaivers, func(v url.Values) (int, string), func() string) {
	t.Helper()
	h := &prHost{files: principleFiles, lines: 40, ci: "success", reviews: `[]`, comments: comments, perm: "write", headBy: "octo",
		statuses: `{"state":"pending","total_count":0}`, headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
	srv, app, c, _ := taskSiteOn(t, h, perm, `[]`, config.IdeasDecide)
	pdb := &memPrinciples{}
	app.KeepPrincipleResults(pdb)
	wdb := &memWaivers{}
	app.PrincipleWaivers = wdb
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = blocks
	}); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	run42(t, app)
	press := func(v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+letMergePath, v)
		return code, html.UnescapeString(body)
	}
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	return app, pdb, wdb, press, live
}

func letMergeForm(head, id string) url.Values {
	return url.Values{"pr": {"42"}, "head": {head}, "principle": {id}, "looser": {"yes"}}
}

// An admin sees the failing Block-merge principle in Needs you with Let it
// merge, asked first with "Looser:"; pressing it saves the waiver for that
// head, records who, when, which principle and which head as a looser
// change, and the item goes.
func TestLetMergeByAnAdmin(t *testing.T) {
	t.Parallel()
	app, wdb, press, live := waiveSite(t, "admin")
	body := live()
	for _, want := range []string{
		"Outside calls through internal/integration fails on #42",
		`action="/r/acme/app/principles/let-merge"`,
		"Looser: #42 can merge at commit abc123 although “Outside calls through internal/integration” fails on it. A newer commit is checked again.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you misses %q:\n%s", want, body)
		}
	}
	code, body := press(letMergeForm("abc123", "repo:p3"))
	if code != http.StatusOK || strings.Contains(body, "fails on #42") {
		t.Fatalf("Let it merge = %d, want the item gone:\n%s", code, body)
	}
	got := wdb.all()
	if len(got) != 1 || got[0].PR != 42 || got[0].Head != "abc123" || got[0].Principle != "repo:p3" || got[0].ByLogin != "octo" || got[0].At.IsZero() {
		t.Fatalf("saved %+v, want #42 at abc123, repo:p3, by octo", got)
	}
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 || evs[0].Agent != "octo" || evs[0].PR != 42 {
		t.Fatalf("events %+v, want one change by octo on #42", evs)
	}
	if looser, text := events.ParseSettingChanged(evs[0].Detail); !looser || text != "Let it merge: “Outside calls through internal/integration” on #42 at commit abc123" {
		t.Errorf("event %q looser %v", text, looser)
	}
	// Rules › Recent changes lists it: who, which principle, which head.
	if rc := app.withEventChanges("acme/app", nil); len(rc) != 1 || rc[0].Who != "octo" || rc[0].What != "Let it merge" ||
		rc[0].Change != "“Outside calls through internal/integration” on #42 at commit abc123" || rc[0].At.IsZero() {
		t.Errorf("Recent changes %+v, want the waiver", rc)
	}
	if p := undoPathOf("Let it merge: “x” on #42 at commit abc123"); p != "/knowledge#section-house-rules" {
		t.Errorf("Recent changes leads to %q, want Knowledge › House rules (nothing to undo)", p)
	}
}

// Anyone who isn't an admin of the principle's level is refused with a
// plain reason and nothing is saved; so is a press without "Looser:"
// confirmed, for a head that isn't the pull request's now, for a principle
// that doesn't block, from an agent, and without a database.
func TestLetMergeRefusals(t *testing.T) {
	t.Parallel()
	app, wdb, press, live := waiveSite(t, "write")
	if body := live(); strings.Contains(body, "/principles/let-merge") || strings.Contains(body, "fails on #42") {
		t.Fatalf("a writer's Needs you offers Let it merge:\n%s", body)
	}
	for _, c := range []struct {
		name string
		form url.Values
		want string
	}{
		{"writer", letMergeForm("abc123", "repo:p3"), "Only an admin of this repository can let it merge. Ask one of them."},
	} {
		if code, body := press(c.form); code != http.StatusOK || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d, want %q:\n%.1500s", c.name, code, c.want, body)
		}
	}
	if got := wdb.all(); len(got) != 0 {
		t.Fatalf("a writer's press saved %+v", got)
	}

	app, wdb, press, _ = waiveSite(t, "admin")
	unconfirmed := letMergeForm("abc123", "repo:p3")
	unconfirmed.Del("looser")
	for _, c := range []struct {
		name string
		form url.Values
		want string
	}{
		{"not confirmed", unconfirmed, letMergeConfirm},
		{"older head", letMergeForm("def4567", "repo:p3"), letMergeNewer},
		{"warn only", letMergeForm("abc123", "repo:p4"), letMergeGone},
		{"unknown", letMergeForm("abc123", "repo:p99"), letMergeGone},
		{"bad head", letMergeForm("not-a-sha", "repo:p3"), letMergeBadForm},
	} {
		if code, body := press(c.form); code != http.StatusOK || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d, want %q:\n%.1500s", c.name, code, c.want, body)
		}
	}
	if got := wdb.all(); len(got) != 0 {
		t.Fatalf("refused presses saved %+v", got)
	}
	// An agent's call.
	req := httptest.NewRequest(http.MethodPost, "/r/acme/app"+letMergePath, strings.NewReader(letMergeForm("abc123", "repo:p3").Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer agent-key")
	req.SetPathValue("owner", "acme")
	req.SetPathValue("name", "app")
	w := httptest.NewRecorder()
	app.letMerge(w, req)
	if w.Code < 400 || len(wdb.all()) != 0 {
		t.Fatalf("an agent's call = %d %q, want refused", w.Code, w.Body.String())
	}
	// The database away, or none: nothing saved, and it says what to do.
	wdb.mu.Lock()
	wdb.err = errSaveFailed
	wdb.mu.Unlock()
	if code, body := press(letMergeForm("abc123", "repo:p3")); code != http.StatusOK || !strings.Contains(body, letMergeSaveFailed) {
		t.Errorf("database away: %d:\n%s", code, body)
	}
	app.PrincipleWaivers = nil
	if code, body := press(letMergeForm("abc123", "repo:p3")); code != http.StatusOK || !strings.Contains(body, letMergeNoDatabase) {
		t.Errorf("no database: %d:\n%s", code, body)
	}
}

// Who may let a principle merge: an admin of the level that set it, or of
// the level whose stricter override made it block (only when its own
// level's "when it fails" doesn't block: TestMayWaiveStricterOverride). Without sign-in with
// GitHub, everyone past the web password may at the repository's level and
// the server's, nobody at an organization's or a project's; an agent never.
func TestMayWaive(t *testing.T) {
	t.Parallel()
	app, _, _, _ := waiveSite(t, "write")
	app.Auth = nil // sign-in off
	ctx := context.Background()
	repoFrom := agentrules.From{Level: agentrules.LevelRepository, Name: "acme/app"}
	orgFrom := agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}
	projFrom := agentrules.From{Level: agentrules.LevelProject, Name: "web", ID: "p-1"}
	serverFrom := agentrules.From{Level: agentrules.LevelServer}
	rule := func(from agentrules.From, stricter *agentrules.From) agentrules.Rule {
		return agentrules.Rule{Title: "T", From: from, StricterFrom: stricter,
			Principle: agentrules.Principle{ID: "x:p1", CheckedBy: agentrules.ByRule, WhenFails: agentrules.BlockMerge}}
	}
	page := httptest.NewRequest(http.MethodPost, "/r/acme/app"+letMergePath, nil)
	for _, c := range []struct {
		name string
		rule agentrules.Rule
		ok   bool
		why  string
	}{
		{"repository", rule(repoFrom, nil), true, ""},
		{"server", rule(serverFrom, nil), true, ""},
		{"organization", rule(orgFrom, nil), false, "only its admins can let it merge. Ask one of them. " + levelsNeedSignInText},
		{"project", rule(projFrom, nil), false, "only its workspace's admins can let it merge"},
		// The organization's own "when it fails" can't be found (no
		// levels here): only its admins (#5529).
		{"organization made stricter by the repository, own unknown", rule(orgFrom, &repoFrom), false, "only its admins can let it merge"},
		{"stricter override from an unknown level", rule(repoFrom, &agentrules.From{Level: "galaxy"}), true, ""},
		{"unknown level", rule(agentrules.From{Level: "galaxy"}, nil), false, "Only an admin"},
	} {
		e := app.mayWaive(ctx, page, "acme/app", c.rule, true)
		if e.OK != c.ok || e.Failed || !strings.Contains(e.Why, c.why) {
			t.Errorf("%s: %+v, want ok %v and %q", c.name, e, c.ok, c.why)
		}
	}
	agent := httptest.NewRequest(http.MethodPost, "/r/acme/app"+letMergePath, nil)
	agent.Header.Set("Authorization", "Bearer agent-key")
	if e := app.mayWaive(ctx, agent, "acme/app", rule(repoFrom, nil), true); e.OK {
		t.Error("an agent may let it merge")
	}
}

// Needs you: a Send-back principle's "Stuck now" item (its rounds
// reached) shows only to the admins who may let it merge, as a Let it
// merge row; everyone else sees neither. Waiting follows, and Let it merge
// takes the row and the item off the kept cards.
func TestWaiveForViewer(t *testing.T) {
	t.Parallel()
	app, _, _, _ := waiveSite(t, "admin")
	app.Auth = nil
	page := httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil)
	line := stuckLine{Item: stuck.Item{Kind: stuck.SendBackRounds, Ref: "PR #42", Why: "Tests with code failed 3 times on #42."}}
	row := func(from agentrules.From) waiveRow {
		return waiveRow{PR: 42, Head: "abc123", Short: "abc123", Principle: "repo:p3", Title: "Tests with code", Text: line.Why, SendBack: true,
			rule: agentrules.Rule{Title: "Tests with code", From: from, Principle: agentrules.Principle{ID: "repo:p3", WhenFails: agentrules.SendBack}}}
	}
	for _, c := range []struct {
		name string
		from agentrules.From
		rows int
	}{
		{"may", agentrules.From{Level: agentrules.LevelRepository}, 1},
		{"may not", agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}, 0},
	} {
		d := liveData{Repo: "acme/app", Stuck: []stuckLine{line}, Waivable: []waiveRow{row(c.from)}}
		d.Waiting = d.stuckNeedsYou()
		app.waiveForViewer(context.Background(), page, &d)
		if len(d.Waive) != c.rows || len(d.Stuck) != 0 || d.Waiting != c.rows {
			t.Errorf("%s: rows %d stuck %d waiting %d, want %d rows, the stuck item gone, waiting %d", c.name, len(d.Waive), len(d.Stuck), d.Waiting, c.rows, c.rows)
		}
	}
	d := liveData{Repo: "acme/app", Stuck: []stuckLine{line}, Waivable: []waiveRow{row(agentrules.From{Level: agentrules.LevelRepository})}}
	d.Waiting = d.stuckNeedsYou()
	waivedCards(42, "repo:p3")(&d)
	if len(d.Waivable) != 0 || len(d.Stuck) != 0 || d.Waiting != 0 {
		t.Errorf("after Let it merge: %+v", d)
	}
}

// waiveLevels turns settings at levels on for app (waiveSite's), with acme
// (ID 5) owning acme/app, and sets the organization's one principle, org:p1
// "Org principle", to own; the repository's override makes it override.
func waiveLevels(t *testing.T, app *Server, own, override string) *fakeLevels {
	t.Helper()
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	app.keepRepoFacts("acme/app", false, 5)
	fl.set(&fl.org, levelsOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Org principle", own)}, Lock: levels.Locked})
	app.LevelsChanged()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.PrincipleOverrides = []agentrules.Override{{Principle: "org:p1", WhenFails: override}}
	}); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	return fl
}

// #5529, sign-in on: a repository admin whose Send-back override tightens
// the organization's Block-merge principle is refused Let it merge with a
// plain reason, and nothing is saved: the organization already blocks it.
// When only the override blocks (the organization's is Warn), the
// repository admin may let it merge.
func TestLetMergeStricterOverride(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, own, override string
		ok                  bool
	}{
		{"organization's Block merge made Send back", agentrules.BlockMerge, agentrules.SendBack, false},
		{"organization's Warn made Block merge", agentrules.Warn, agentrules.BlockMerge, true},
	} {
		app, wdb, press, _ := waiveSite(t, "admin")
		waiveLevels(t, app, c.own, c.override)
		if r := app.allRulesFor(context.Background(), "acme/app").Rules; !slices.ContainsFunc(r, func(x agentrules.Rule) bool {
			return x.ID == "org:p1" && x.WhenFails == c.override && x.StricterFrom != nil
		}) {
			t.Fatalf("%s: rules %v, want org:p1 made %s by the repository", c.name, whenFails(r), c.override)
		}
		code, body := press(letMergeForm("abc123", "org:p1"))
		saved := wdb.all()
		if c.ok {
			if code != http.StatusOK || len(saved) != 1 || saved[0].Principle != "org:p1" {
				t.Errorf("%s: %d, saved %+v, want the waiver saved:\n%.1500s", c.name, code, saved, body)
			}
			continue
		}
		want := waiveAdminsOnly(agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}) + " " + waiveOwnBlocks
		if code != http.StatusOK || !strings.Contains(body, want) || len(saved) != 0 {
			t.Errorf("%s: %d, saved %+v, want refused with %q:\n%.1500s", c.name, code, saved, want, body)
		}
	}
}

// #5529, sign-in off (everyone past the web password may at the
// repository's level, nobody at an organization's): the repository's
// stricter override lets merge only what it added. The organization's own
// "when it fails" that can't be read refuses.
func TestMayWaiveStricterOverride(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	page := httptest.NewRequest(http.MethodPost, "/r/acme/app"+letMergePath, nil)
	orgFrom := agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}
	for _, c := range []struct {
		name, own, override string
		unread              bool
		ok                  bool
		why                 string
	}{
		{"organization's Block merge made Send back", agentrules.BlockMerge, agentrules.SendBack, false, false, waiveOwnBlocks},
		{"organization's Warn made Block merge", agentrules.Warn, agentrules.BlockMerge, false, true, ""},
		{"organization's Advise made Send back", agentrules.Advise, agentrules.SendBack, false, true, ""},
		{"levels unreadable", agentrules.Warn, agentrules.BlockMerge, true, false, "only its admins can let it merge"},
	} {
		app, _, _, _ := waiveSite(t, "write")
		fl := waiveLevels(t, app, c.own, c.override)
		app.Auth = nil
		var rule agentrules.Rule
		for _, x := range app.allRulesFor(ctx, "acme/app").Rules {
			if x.ID == "org:p1" {
				rule = x
			}
		}
		if rule.StricterFrom == nil {
			t.Fatalf("%s: org:p1 %+v, want made stricter by the repository", c.name, rule)
		}
		if c.unread {
			fl.setFail(true)
			app.LevelsChanged()
		}
		e := app.mayWaive(ctx, page, "acme/app", rule, true)
		if e.OK != c.ok || e.Failed || !strings.Contains(e.Why, c.why) {
			t.Errorf("%s: %+v, want ok %v and %q", c.name, e, c.ok, c.why)
		}
	}
	// A principle the levels don't have (gone since): refused.
	app, _, _, _ := waiveSite(t, "write")
	waiveLevels(t, app, agentrules.Warn, agentrules.BlockMerge)
	app.Auth = nil
	gone := agentrules.Rule{Title: "Gone", From: orgFrom, StricterFrom: &agentrules.From{Level: agentrules.LevelRepository},
		Principle: agentrules.Principle{ID: "org:p9", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}}
	if e := app.mayWaive(ctx, page, "acme/app", gone, true); e.OK {
		t.Errorf("a principle its level doesn't have: %+v, want refused", e)
	}
}

// A Block-merge principle a reviewer failed (#5528): its answer is saved
// for the head, so after a restart (nothing kept in memory, the reviews
// not read again) an admin's Needs you offers Let it merge for it, a
// writer's doesn't, and pressing it saves one waiver for that head, after
// which the principle no longer holds the head. A newer head has none of
// the answers or the waiver.
func TestLetMergeForAReviewFail(t *testing.T) {
	t.Parallel()
	fail := `[{"body":"Review on abc123: Request changes\nPrinciple repo:p1: Fail: names unclear\nPrinciple repo:p2: Pass","user":{"login":"rev"}}]`
	app, pdb, wdb, press, live := waiveSiteWith(t, "admin", reviewerBlocks(), fail)
	if row, _ := pdb.reviewed("acme/app", 42, "abc123"); len(row.results) != 2 || row.results[0].Result != "fail" {
		t.Fatalf("the check saved %+v, want the review's Fail", row.results)
	}
	// A restart: another server's memory, the same database.
	app.forgetMerge("acme/app")
	app.KeepPrincipleResults(pdb)
	body := live()
	for _, want := range []string{
		"Clean code fails on #42: the review by rev fails it: `names unclear`.",
		`action="/r/acme/app/principles/let-merge"`,
		"Looser: #42 can merge at commit abc123 although “Clean code” fails on it.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you misses %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Docs in step fails") {
		t.Fatalf("a passing principle offered:\n%s", body)
	}
	code, body := press(letMergeForm("abc123", "repo:p1"))
	if code != http.StatusOK || strings.Contains(body, "Clean code fails on #42") {
		t.Fatalf("Let it merge = %d, want the item gone:\n%s", code, body)
	}
	if got := wdb.all(); len(got) != 1 || got[0].Head != "abc123" || got[0].Principle != "repo:p1" || got[0].ByLogin != "octo" {
		t.Fatalf("saved %+v, want one waiver on abc123 for repo:p1 by octo", got)
	}
	ctx := context.Background()
	if rep, ok := app.savedReport(ctx, "acme/app", 42, "abc123"); !ok || rep.holds() || outcomes(rep) != "repo:p1=waived repo:p2=pass" {
		t.Fatalf("after Let it merge: %s %v (holds %v)", outcomes(rep), ok, rep.holds())
	}
	if rep, ok := app.savedReport(ctx, "acme/app", 42, "def456"); !ok || len(rep.Lines) != 0 {
		t.Fatalf("a newer head: %s %v, want nothing saved for it", outcomes(rep), ok)
	}
	rule := agentrules.Rule{Title: "Clean code", Principle: agentrules.Principle{ID: "repo:p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.BlockMerge}}
	rep := principleReport{Lines: []principleResult{{Rule: rule, Result: principles.Result{Outcome: principles.Fail}, Reviewer: true}}}
	if app.applyWaivers(ctx, "acme/app", 42, "def456", &rep); !rep.holds() {
		t.Fatal("the waiver on abc123 let a newer head merge")
	}

	// A writer isn't offered it.
	_, _, _, _, live = waiveSiteWith(t, "write", reviewerBlocks(), fail)
	if body := live(); strings.Contains(body, "/principles/let-merge") || strings.Contains(body, "Clean code fails on #42") {
		t.Fatalf("a writer's Needs you offers Let it merge:\n%s", body)
	}
}
