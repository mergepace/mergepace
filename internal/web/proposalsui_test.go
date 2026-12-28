package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/proposals"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// proposalsSite is heldSite (octo signed in with permission perm) with
// proposals kept in memory and settings at levels on, read from a new
// apiLevels.
func proposalsSite(t *testing.T, perm string) (*Server, func(path string, v url.Values) (int, string), func() string, *proposalsMem, *apiLevels) {
	app, press, _, live, mem, fl := proposalsSitePlain(t, perm)
	return app, press, live, mem, fl
}

// proposalsServer is proposalsSite's server and octo's signed-in client.
func proposalsServer(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *proposalsMem, *apiLevels) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	mem := &proposalsMem{}
	app.Proposals = &proposals.Keeper{Store: mem}
	fl := newAPILevels()
	app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return srv, app, c, mem, fl
}

// proposalsSitePlain is proposalsSite with plain posts too (no script):
// their status and answer.
func proposalsSitePlain(t *testing.T, perm string) (*Server, func(path string, v url.Values) (int, string), func(path string) (int, string), func() string, *proposalsMem, *apiLevels) {
	t.Helper()
	srv, app, c, mem, fl := proposalsServer(t, perm)
	press := func(path string, v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, path, v)
		return code, html.UnescapeString(body)
	}
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	plain := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(""))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		cc := *c
		cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := cc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	return app, press, plain, live, mem, fl
}

// propose keeps a proposal of change for acme/app, as an improver run
// sends it (the value in force read as the API reads it).
func propose(t *testing.T, app *Server, title string, c proposals.Change) proposals.Proposal {
	t.Helper()
	var now any
	if c.Kind == proposals.KindSetting {
		now = app.proposalNow(context.Background(), "acme/app", c.Setting)
	}
	p, err := app.Proposals.Propose(context.Background(), proposals.Input{Repo: "acme/app", Title: title, Why: "Seen <b>3 times</b> https://evil.example", Change: c}, now)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// state is proposal id's state in mem, and who decided it.
func (m *proposalsMem) state(id int64) (string, string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == id {
			return r.State, r.DecidedBy
		}
	}
	return "", ""
}

// settingSaves is the values of setting saved at levels.
func settingSaves(fl *apiLevels, s levels.Setting) []any {
	var out []any
	for _, sv := range fl.savesMade() {
		for _, ch := range sv.changes {
			if ch.Setting == s {
				out = append(out, ch.Value)
			}
		}
	}
	return out
}

func applyPath(id int64) string {
	return "/r/acme/app/proposals/" + strconv.FormatInt(id, 10) + "/apply"
}
func skipPath(id int64) string { return "/r/acme/app/proposals/" + strconv.FormatInt(id, 10) + "/skip" }

// An admin sees a new proposal with Apply and Skip, its why as words (no
// link); Apply on a stricter setting saves it at the repository's level at
// once, with "Saved: X → Y" and Undo, marks it applied by who pressed it,
// and adds a What happened line.
func TestProposalApplyStricterSetting(t *testing.T) {
	t.Parallel()
	app, press, live, mem, fl := proposalsSite(t, "admin")
	p := propose(t, app, "Fewer merges an hour", proposals.Change{Kind: proposals.KindSetting, Setting: levels.MaxPerHour, Value: 2})
	body := live()
	waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
	for _, want := range []string{
		"Proposed: “Fewer merges an hour”", "Set Merges an hour to 2 an hour.",
		"Why, as the improver wrote it: Seen <b>3 times</b> https://evil.example",
		`action="` + applyPath(p.ID) + `"`, `action="` + skipPath(p.ID) + `"`, ">Apply</button>", ">Skip</button>",
	} {
		if !strings.Contains(waiting, want) {
			t.Errorf("Needs you lacks %q:\n%s", want, waiting)
		}
	}
	if strings.Contains(waiting, `href="https://evil.example"`) || strings.Contains(waiting, proposalAdminOnly) {
		t.Errorf("the why acts as a link, or an admin is told to ask one:\n%s", waiting)
	}
	code, out := press(applyPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Saved: Merges an hour: 30 an hour → 2 an hour") ||
		!strings.Contains(out, `action="/r/acme/app/rules/undo"`) || !strings.Contains(out, `name="setting" value="merge.max_per_hour"`) {
		t.Fatalf("apply answered %d:\n%s", code, out)
	}
	if got := settingSaves(fl, levels.MaxPerHour); len(got) != 1 || got[0] != 2 {
		t.Fatalf("saved %v, want 2 once", got)
	}
	if st, by := mem.state(p.ID); st != store.ProposalApplied || by != "octo" {
		t.Fatalf("proposal %s by %q, want applied by octo", st, by)
	}
	if strings.Contains(out, "Proposed: “Fewer merges an hour”") {
		t.Fatalf("an applied proposal still waits:\n%s", out)
	}
	evs := kindEvents(app, events.ProposalApplied)
	if len(evs) != 1 || evs[0].Agent != "octo" || eventText(evs[0]) != "octo applied the proposal “Fewer merges an hour”" {
		t.Fatalf("What happened: %+v", evs)
	}
}

// A looser proposal is never applied without its "Looser:" confirmation:
// Apply asks (the yes button, Keep) and saves nothing; a confirmation for other
// lines asks again; the yes button with the lines shown saves it.
func TestProposalLooserAsksFirst(t *testing.T) {
	t.Parallel()
	app, press, _, mem, fl := proposalsSite(t, "admin")
	p := propose(t, app, "More merges an hour", proposals.Change{Kind: proposals.KindSetting, Setting: levels.MaxPerHour, Value: 60})
	if !p.Looser {
		t.Fatalf("raising merges an hour isn't marked looser: %+v", p)
	}
	for _, confirm := range []string{"", "not-the-lines"} {
		code, out := press(applyPath(p.ID), url.Values{"confirm": {confirm}})
		if code != http.StatusOK || !strings.Contains(out, "Before you apply “More merges an hour”") || !strings.Contains(out, "Looser:") ||
			!strings.Contains(out, ">Allow more</button>") || !strings.Contains(out, ">Keep 30 an hour</a>") {
			t.Fatalf("confirm %q: answered %d without the question:\n%s", confirm, code, out)
		}
		if got := settingSaves(fl, levels.MaxPerHour); len(got) != 0 {
			t.Fatalf("confirm %q: saved %v before the yes button", confirm, got)
		}
		if st, _ := mem.state(p.ID); st != store.ProposalNew {
			t.Fatalf("confirm %q: proposal %s before the yes button", confirm, st)
		}
	}
	_, out := press(applyPath(p.ID), nil)
	m := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no confirmation to send back:\n%s", out)
	}
	code, out := press(applyPath(p.ID), url.Values{"confirm": {m[1]}})
	if code != http.StatusOK || !strings.Contains(out, "Saved: Merges an hour: 30 an hour → 60 an hour") {
		t.Fatalf("the yes button answered %d:\n%s", code, out)
	}
	if got := settingSaves(fl, levels.MaxPerHour); len(got) != 1 || got[0] != 60 {
		t.Fatalf("saved %v after the yes button, want 60", got)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalApplied {
		t.Fatalf("proposal %s after the yes button", st)
	}
}

// Applying an instructions proposal sets the role's instruction block, so
// the next start of that role gets it in its role_text, and no other role
// does; Undo puts it back as it was.
func TestProposalInstructionsChangeRoleText(t *testing.T) {
	t.Parallel()
	app, press, _, mem, _ := proposalsSite(t, "admin")
	db := roleStarts(time.Now().Add(-time.Minute))
	app.Launch.Store = db
	// Each call is a new start of the role, as the next run would be.
	var n int
	roleText := func(role launcher.Role) string {
		t.Helper()
		n++
		st := launcher.Start{ID: fmt.Sprintf("s-00000001%02x", n), Repo: "acme/app", LauncherID: "l-1", Role: role, Rule: "new_work", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent}
		db.mu.Lock()
		db.starts = append(db.starts, st)
		db.mu.Unlock()
		ans, err := app.startInfo(context.Background(), st, "holder-"+st.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return ans.RoleText
	}
	const text = "Run the linter before you push."
	if strings.Contains(roleText(launcher.RoleBuilder), text) {
		t.Fatal("the text is there before the proposal")
	}
	p := propose(t, app, "Lint first", proposals.Change{Kind: proposals.KindInstructions, Role: "builder", Text: text})
	code, out := press(applyPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Saved: what builders are told: added.") || !strings.Contains(out, `action="/r/acme/app/proposals/undo-instructions"`) {
		t.Fatalf("apply answered %d:\n%s", code, out)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalApplied {
		t.Fatalf("proposal %s", st)
	}
	if got := roleText(launcher.RoleBuilder); !strings.Contains(got, "- For builders: "+text) {
		t.Fatalf("the builder's role_text lacks the block:\n%s", got)
	}
	if got := roleText(launcher.RoleReviewer); strings.Contains(got, text) {
		t.Fatalf("the reviewer's role_text has the builders' block:\n%s", got)
	}
	// Undo, with the fields the answer gave.
	v := url.Values{}
	for _, f := range regexp.MustCompile(`name="(role|text|now)" value="([^"]*)"`).FindAllStringSubmatch(out, -1) {
		v.Set(f[1], f[2])
	}
	code, out = press("/r/acme/app/proposals/undo-instructions", v)
	if code != http.StatusOK || !strings.Contains(out, "Undone: what builders are told is back as it was.") {
		t.Fatalf("undo answered %d:\n%s", code, out)
	}
	if got := roleText(launcher.RoleBuilder); strings.Contains(got, text) {
		t.Fatalf("the block is still there after Undo:\n%s", got)
	}
	// The same Undo again changes nothing: the block isn't what Apply set.
	if _, out = press("/r/acme/app/proposals/undo-instructions", v); !strings.Contains(out, "Nothing was undone") {
		t.Fatalf("a stale Undo:\n%s", out)
	}
}

// Skip hides the proposal and says so; the same change isn't accepted
// again for 30 days (a fake clock), and is after.
func TestProposalSkipHidesFor30Days(t *testing.T) {
	t.Parallel()
	app, press, live, mem, fl := proposalsSite(t, "admin")
	var mu sync.Mutex
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	app.Proposals.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	change := proposals.Change{Kind: proposals.KindSetting, Setting: levels.ClaimMinutes, Value: 90}
	p := propose(t, app, "Longer claims", change)
	code, out := press(skipPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Skipped “Longer claims”. Not proposed again for 30 days.") || strings.Contains(out, "Proposed: “Longer claims”") {
		t.Fatalf("skip answered %d:\n%s", code, out)
	}
	if st, by := mem.state(p.ID); st != store.ProposalSkipped || by != "octo" {
		t.Fatalf("proposal %s by %q", st, by)
	}
	if strings.Contains(live(), "Longer claims") || len(fl.savesMade()) != 0 {
		t.Fatal("a skipped proposal still shows, or something was saved")
	}
	evs := kindEvents(app, events.ProposalSkipped)
	if len(evs) != 1 || evs[0].Agent != "octo" || !strings.HasSuffix(eventText(evs[0]), "not proposed again for 30 days") {
		t.Fatalf("What happened: %+v", evs)
	}
	advance(29 * 24 * time.Hour)
	in := proposals.Input{Repo: "acme/app", Title: "Longer claims", Change: change}
	if _, err := app.Proposals.Propose(context.Background(), in, nil); err != proposals.ErrSkipped {
		t.Fatalf("29 days later: %v, want skipped", err)
	}
	advance(2 * 24 * time.Hour)
	if _, err := app.Proposals.Propose(context.Background(), in, nil); err != nil {
		t.Fatalf("31 days later: %v", err)
	}
}

// Someone who isn't an admin sees the proposal without buttons, and a
// sent Apply or Skip is refused with 403: nothing saved or decided.
func TestProposalNotAdmin(t *testing.T) {
	t.Parallel()
	app, press, plain, live, mem, fl := proposalsSitePlain(t, "write")
	p := propose(t, app, "Fewer merges an hour", proposals.Change{Kind: proposals.KindSetting, Setting: levels.MaxPerHour, Value: 2})
	body := live()
	if !strings.Contains(body, "Proposed: “Fewer merges an hour”") || !strings.Contains(body, proposalAdminOnly) || strings.Contains(body, applyPath(p.ID)) {
		t.Fatalf("not an admin: the item without buttons expected:\n%s", body)
	}
	for _, path := range []string{applyPath(p.ID), skipPath(p.ID)} {
		code, _ := plain(path)
		if code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", path, code)
		}
		code, out := press(path, nil)
		if !strings.Contains(out, proposalRefusedText) {
			t.Errorf("%s in place: %d without the refusal:\n%s", path, code, out)
		}
	}
	if st, _ := mem.state(p.ID); st != store.ProposalNew || len(fl.savesMade()) != 0 {
		t.Fatalf("refused presses changed something: %s, %d saves", st, len(fl.savesMade()))
	}
}

// fakeIssues opens issues in memory (route.StatusIssueWriter).
type fakeIssues struct {
	mu     sync.Mutex
	opened []string
}

func (f *fakeIssues) FindIssue(context.Context, string, string, string) (int, bool, string, error) {
	return 0, false, "", nil
}
func (f *fakeIssues) CreateIssue(_ context.Context, owner, name, title, body string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, owner+"/"+name+": "+title+" | "+body)
	return 70 + len(f.opened), nil
}
func (f *fakeIssues) EditIssue(context.Context, string, string, int, string, bool) error { return nil }

// An issue proposal opens its issue only when Apply is pressed; on a
// server that can't open issues it says so and the proposal waits.
func TestProposalIssueOpensOnApply(t *testing.T) {
	t.Parallel()
	app, press, _, mem, _ := proposalsSite(t, "admin")
	app.StatusIssues = nil
	p := propose(t, app, "File the flaky test", proposals.Change{Kind: proposals.KindIssue, IssueTitle: "Flaky TestX", IssueBody: "Failed 3 times."})
	if _, out := press(applyPath(p.ID), nil); !strings.Contains(out, proposalIssueOff) {
		t.Fatalf("no issue writer:\n%s", out)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("proposal %s without an issue opened", st)
	}
	fi := &fakeIssues{}
	app.StatusIssues = fi
	if len(fi.opened) != 0 {
		t.Fatal("an issue opened before Apply")
	}
	code, out := press(applyPath(p.ID), nil)
	if code != http.StatusOK || !strings.Contains(out, "Opened the issue.") || !strings.Contains(out, `/acme/app/issues/71">#71</a>`) {
		t.Fatalf("apply answered %d:\n%s", code, out)
	}
	if len(fi.opened) != 1 || fi.opened[0] != "acme/app: Flaky TestX | Failed 3 times." {
		t.Fatalf("opened %v", fi.opened)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalApplied {
		t.Fatalf("proposal %s", st)
	}
}

// Without settings at levels a setting proposal isn't applied: it says
// where to change it, and the proposal waits.
func TestProposalSettingNeedsLevels(t *testing.T) {
	t.Parallel()
	app, press, _, mem, _ := proposalsSite(t, "admin")
	p := propose(t, app, "Longer claims", proposals.Change{Kind: proposals.KindSetting, Setting: levels.ClaimMinutes, Value: 90})
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
	if _, out := press(applyPath(p.ID), nil); !strings.Contains(out, "Change “Take a task back after” on the Merging page.") {
		t.Fatalf("levels off:\n%s", out)
	}
	if st, _ := mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("proposal %s", st)
	}
}

// splitHost is a GitHub fake for Apply split: it records each write,
// opens issues from #60 on (listed open, as Mergepace's, until closed),
// and fails a write whose method and path are in fail.
type splitHost struct {
	mu     sync.Mutex
	writes []string
	opened []string // JSON of each issue opened
	fail   map[string]bool
}

func (h *splitHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	const issues = "/repos/acme/app/issues"
	if r.Method == http.MethodGet {
		githubtest.Routes{"/search/issues": `{"items":[]}`, issues: "[" + strings.Join(h.opened, ",") + "]"}.ServeHTTP(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	if h.fail[r.Method+" "+r.URL.Path] {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, `{"message":"down"}`)
		return
	}
	h.writes = append(h.writes, r.Method+" "+r.URL.Path+" "+string(b))
	n := 60 + len(h.opened)
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/app/issues") {
		var in struct{ Title string }
		_ = json.Unmarshal(b, &in)
		title, _ := json.Marshal(in.Title)
		h.opened = append(h.opened, fmt.Sprintf(`{"number":%d,"title":%s,"state":"open","user":{"login":"mp[bot]"}}`, n, title))
	}
	githubtest.Routes{issues: fmt.Sprintf(`{"number":%d}`, n), issues + "/40": `{}`, issues + "/50": `{}`, issues + "/50/comments": `{}`}.ServeHTTP(w, r)
}

func (h *splitHost) written() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.writes...)
}

// splitSite is a signed-in site (octo, with permission perm) whose task
// #50 is set aside after 3 review rounds on pull request #40, with
// proposals kept in memory on a fake clock and a GitHub fake (splitHost)
// for what Apply split writes. view is what octo's Needs you holds: the
// page's data and the rendered Needs you.
type splitFixture struct {
	app   *Server
	press func(path string, v url.Values) (int, string)
	view  func() (liveData, string)
	mem   *proposalsMem
	host  *splitHost
	book  *roundBook
	clk   *fakeClock
}

func splitSite(t *testing.T, perm string) splitFixture {
	t.Helper()
	srv, app, c, book := roundsSite(t, perm)
	app.TaskRounds = asideBook{book}
	clk := &fakeClock{t: time.Now()}
	app.Now = clk.Now
	mem := &proposalsMem{}
	app.Proposals = &proposals.Keeper{Store: mem, Now: clk.Now}
	host := &splitHost{fail: map[string]bool{}}
	gh := githubtest.NewServer(t, http.HandlerFunc(host.serve))
	t.Cleanup(gh.Close)
	app.StatusIssues = github.IssueWriter{C: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, Author: func(context.Context) string { return "mp[bot]" }}
	press := func(path string, v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, path, v)
		return code, html.UnescapeString(body)
	}
	view := func() (liveData, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil)
		u, _ := url.Parse(srv.URL)
		for _, ck := range c.Jar.Cookies(u) {
			req.AddCookie(ck)
		}
		d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", []stuck.Item{
			{Kind: stuck.Held, Ref: "acme/app", Why: dispatch.ReviewRoundsWhy("#50", 3, 40)},
		})}
		d.Waiting = d.stuckNeedsYou()
		app.liveForViewer(context.Background(), req, &d)
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		body := html.UnescapeString(rec.Body.String())
		waiting, _, _ := strings.Cut(body[strings.Index(body, `id="waiting"`):], "</section>")
		return d, waiting
	}
	return splitFixture{app: app, press: press, view: view, mem: mem, host: host, book: book, clk: clk}
}

// proposeSplit keeps the planner's split of #50 (closing #40) in f.
func (f splitFixture) proposeSplit(t *testing.T) proposals.Proposal {
	t.Helper()
	p, err := f.app.Proposals.Propose(context.Background(), proposals.Input{Repo: "acme/app", Title: "Split #50", Why: "3 rounds on <b>a.go</b>",
		Change: proposals.Change{Kind: proposals.KindSplit, Task: "#50", ClosePR: 40, NewTasks: []proposals.NewTask{
			{Title: "Part one", Body: "Paths: a.go"}, {Title: "Part <two>", Body: "Paths: b.go"},
		}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// #4973: a split shows as one Needs-you item in place of its task's row:
// "#50 was set aside after 3 review rounds. Split it into 2 smaller
// tasks?", with the new tasks' titles as words. An admin gets Apply split
// (the primary button), Hand it out again and Close; someone with write
// access only Hand it out again; a reader no buttons; each is told who can
// press the rest.
func TestSplitNeedsYouItem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		perm             string
		apply, handOut   bool
		adminNote, wNote bool
	}{
		{"admin", true, true, false, false},
		{"write", false, true, true, false},
		{"read", false, false, true, true},
	} {
		f := splitSite(t, c.perm)
		p := f.proposeSplit(t)
		d, got := f.view()
		for _, want := range []string{
			`href="https://github.com/acme/app/issues/50"`, "#50 was set aside after 3 review rounds", "Split it into 2 smaller tasks?",
			"“Part one”", "“Part <two>”", "closes pull request #40 and closes #50.",
			"Why, as the planner wrote it: 3 rounds on <b>a.go</b>",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: Needs you lacks %q:\n%s", c.perm, want, got)
			}
		}
		if strings.Contains(got, "Needs a person or a split") || len(d.Stuck) != 0 || d.Waiting != 1 {
			t.Errorf("%s: the task's own row stays (%d rows, %d waiting):\n%s", c.perm, len(d.Stuck), d.Waiting, got)
		}
		if has := strings.Contains(got, `action="`+applyPath(p.ID)+`"`) && strings.Contains(got, `<button type="submit">Apply split</button>`) &&
			strings.Contains(got, `action="`+skipPath(p.ID)+`"`) && strings.Contains(got, ">Close</button>"); has != c.apply {
			t.Errorf("%s: Apply split and Close shown %v:\n%s", c.perm, has, got)
		}
		if has := strings.Contains(got, `action="/r/acme/app/tasks/hand-out-again"`) && strings.Contains(got, `name="task" value="#50"`); has != c.handOut {
			t.Errorf("%s: Hand it out again shown %v:\n%s", c.perm, has, got)
		}
		if has := strings.Contains(got, "An admin can apply or close this."); has != c.adminNote {
			t.Errorf("%s: admin note %v", c.perm, has)
		}
		if has := strings.Contains(got, "can hand it out again."); has != c.wNote {
			t.Errorf("%s: write note %v", c.perm, has)
		}
	}
}

// A split whose task isn't set aside any more isn't shown, and the task's
// own row stays for a task with no split.
func TestSplitNeedsYouOnlyWhileSetAside(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	if _, err := f.app.Proposals.Propose(context.Background(), proposals.Input{Repo: "acme/app", Title: "Split #51",
		Change: proposals.Change{Kind: proposals.KindSplit, Task: "#51", ClosePR: 41, NewTasks: []proposals.NewTask{{Title: "a", Body: "b"}, {Title: "c", Body: "d"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	d, got := f.view()
	if strings.Contains(got, "Split #51") || strings.Contains(got, "#51 was set aside") || !strings.Contains(got, "Needs a person or a split") || len(d.Stuck) != 1 {
		t.Fatalf("Needs you:\n%s", got)
	}
}

// Apply split by an admin, against a GitHub fake: it opens each new task
// as an issue with the task label, closes pull request #40, then comments
// on and closes #50, marks the split applied by octo with a What happened
// line, and answers what it did. A write that fails leaves the split
// waiting, and pressing again opens nothing twice.
func TestApplySplit(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	p := f.proposeSplit(t)
	f.host.fail["PATCH /repos/acme/app/issues/40"] = true
	_, out := f.press(applyPath(p.ID), nil)
	if !strings.Contains(out, "Opened the new tasks (#60 and #61), but couldn't close pull request #40") {
		t.Fatalf("closing fails:\n%s", out)
	}
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("after a failure the split is %s", st)
	}
	f.host.fail = map[string]bool{}
	_, out = f.press(applyPath(p.ID), nil)
	if !strings.Contains(out, "Split #50 into #60 and #61 and closed pull request #40.") {
		t.Fatalf("apply split:\n%s", out)
	}
	writes := f.host.written()
	want := []string{
		`POST /repos/acme/app/issues {"body":"Paths: a.go","labels":["agent-ready"],"title":"Part one"}`,
		`POST /repos/acme/app/issues {"body":"Paths: b.go","labels":["agent-ready"],"title":"Part \u003ctwo\u003e"}`,
		`PATCH /repos/acme/app/issues/40 {"state":"closed"}`,
		`POST /repos/acme/app/issues/50/comments {"body":"Split into #60 and #61 in Mergepace, applied by octo; pull request #40 is closed."}`,
		`PATCH /repos/acme/app/issues/50 {"state":"closed"}`,
	}
	if strings.Join(writes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes:\n%s\nwant:\n%s", strings.Join(writes, "\n"), strings.Join(want, "\n"))
	}
	if st, by := f.mem.state(p.ID); st != store.ProposalApplied || by != "octo" {
		t.Fatalf("split %s by %q", st, by)
	}
	if evs := kindEvents(f.app, events.ProposalApplied); len(evs) != 1 || evs[0].Agent != "octo" {
		t.Fatalf("events: %+v", evs)
	}
}

// Apply split closes only the pull request saved with the task: with none
// saved, or another one, it writes nothing; nor does a writer or a task
// that isn't set aside (#4973).
func TestApplySplitRefused(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	p := f.proposeSplit(t)
	f.app.TaskRounds = noPRBook{f.book}
	if _, out := f.press(applyPath(p.ID), nil); !strings.Contains(out, "Nothing was changed: Mergepace has no pull request saved with #50") {
		t.Fatalf("no pull request saved:\n%s", out)
	}
	f.app.TaskRounds = asideBook{f.book}
	f.book.set("#50", 1)
	if _, out := f.press(applyPath(p.ID), nil); !strings.Contains(out, "Nothing was changed: #50 isn't set aside") {
		t.Fatalf("not set aside:\n%s", out)
	}
	if w := f.host.written(); len(w) != 0 {
		t.Fatalf("wrote %q", w)
	}
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("split %s", st)
	}
	w := splitSite(t, "write")
	wp := w.proposeSplit(t)
	if _, out := w.press(applyPath(wp.ID), nil); !strings.Contains(out, proposalRefusedText) || len(w.host.written()) != 0 {
		t.Fatalf("a writer applied a split:\n%s", out)
	}
	if st, _ := w.mem.state(wp.ID); st != store.ProposalNew {
		t.Fatalf("a writer's press left the split %s", st)
	}
}

// noPRBook is asideBook with no pull request saved with the tasks.
type noPRBook struct{ *roundBook }

func (b noPRBook) TasksSetAside(ctx context.Context, repo string, most, limit int) ([]store.TaskRoundState, error) {
	return b.roundBook.TasksSetAside(ctx, repo, most, limit)
}

// Close hides the split and records who pressed it; Hand it out again
// resets the task's rounds, drops the split (a later one is accepted) and
// records who pressed it (#4973).
func TestSplitCloseAndHandOutAgain(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	p := f.proposeSplit(t)
	if code, out := f.press(skipPath(p.ID), nil); code != http.StatusOK || !strings.Contains(out, "Closed the split of #50.") {
		t.Fatalf("close: %d\n%s", code, out)
	}
	if st, by := f.mem.state(p.ID); st != store.ProposalSkipped || by != "octo" {
		t.Fatalf("closed split %s by %q", st, by)
	}
	if evs := kindEvents(f.app, events.ProposalSkipped); len(evs) != 1 || evs[0].Agent != "octo" {
		t.Fatalf("close events: %+v", evs)
	}
	if _, got := f.view(); strings.Contains(got, "was set aside after") || !strings.Contains(got, "Needs a person or a split") {
		t.Fatalf("after close:\n%s", got)
	}

	h := splitSite(t, "admin")
	hp := h.proposeSplit(t)
	if code, _ := h.press("/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}}); code != http.StatusOK {
		t.Fatalf("hand it out again: %d", code)
	}
	if h.book.rounds("#50") != 0 || h.mem.count() != 0 {
		t.Fatalf("after hand it out again: %d rounds, %d proposals", h.book.rounds("#50"), h.mem.count())
	}
	if evs := kindEvents(h.app, events.ProposalDropped); len(evs) != 1 || evs[0].Agent != "octo" || !strings.HasPrefix(evs[0].Detail, strconv.FormatInt(hp.ID, 10)+" ") {
		t.Fatalf("hand-out events: %+v", evs)
	}
	h.book.set("#50", 3)
	h.proposeSplit(t)
	if len(h.host.written()) != 0 {
		t.Fatal("Close or Hand it out again wrote to GitHub")
	}
}

// With no answer for 24 hours (fake clock) the split is agreed on a page
// visit, once, with a What happened line by Mergepace; the item then says
// the planner splits the task next, and nothing is written to GitHub.
func TestSplitAgreedAfter24Hours(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	p := f.proposeSplit(t)
	f.clk.Add(proposals.AgreeAfter - time.Minute)
	if _, got := f.view(); strings.Contains(got, "Agreed on its own") || len(kindEvents(f.app, events.ProposalAgreed)) != 0 {
		t.Fatalf("agreed before 24 hours:\n%s", got)
	}
	f.clk.Add(time.Minute)
	_, got := f.view()
	if !strings.Contains(got, "Agreed on its own after 24 hours. The planner files it next; Apply split does it now.") {
		t.Fatalf("after 24 hours:\n%s", got)
	}
	if strings.Contains(got, `class="primary">Apply split`) || !strings.Contains(got, `>Apply split</button>`) {
		t.Fatalf("an agreed split's Apply split isn't secondary:\n%s", got)
	}
	f.view()
	evs := kindEvents(f.app, events.ProposalAgreed)
	if len(evs) != 1 || evs[0].Agent != proposals.AgreedBy || !strings.HasPrefix(evs[0].Detail, strconv.FormatInt(p.ID, 10)+" ") {
		t.Fatalf("events: %+v", evs)
	}
	if w := f.host.written(); len(w) != 0 {
		t.Fatalf("Mergepace wrote to GitHub on its own: %q", w)
	}
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("agreed split is %s", st)
	}
}

// #5127: a split agreed and filed by the planner (its task no longer set
// aside) is marked applied, so it stops keeping a split slot; one whose
// task is still set aside, or one not agreed, stays; a failed read of the
// tasks marks nothing.
func TestAgreedSplitFiledIsMarkedApplied(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	ctx := context.Background()
	p := f.proposeSplit(t)
	f.clk.Add(proposals.AgreeAfter)
	f.view()
	if got := f.app.agreedSplits(ctx, "acme/app", mustAside(t, f)); len(got) != 1 {
		t.Fatalf("agreed split of a task still set aside: %+v", got)
	}
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("task still set aside, split is %s", st)
	}
	f.book.mu.Lock()
	delete(f.book.reviews, "#50") // the planner closed the task
	f.book.mu.Unlock()
	if got := f.app.agreedSplits(ctx, "acme/app", mustAside(t, f)); len(got) != 0 {
		t.Fatalf("filed split still listed: %+v", got)
	}
	if st, by := f.mem.state(p.ID); st != store.ProposalApplied || by != proposals.FiledBy {
		t.Fatalf("filed split is %s by %q", st, by)
	}
	if n, _ := f.app.Proposals.New(ctx, "acme/app"); len(n) != 0 {
		t.Fatalf("filed split still counts: %+v", n)
	}
}

func TestSplitNotAgreedIsNotMarkedApplied(t *testing.T) {
	t.Parallel()
	f := splitSite(t, "admin")
	p := f.proposeSplit(t)
	f.book.mu.Lock()
	delete(f.book.reviews, "#50")
	f.book.mu.Unlock()
	f.app.agreedSplits(context.Background(), "acme/app", mustAside(t, f))
	if st, _ := f.mem.state(p.ID); st != store.ProposalNew {
		t.Fatalf("a split nobody agreed is %s", st)
	}
}

func mustAside(t *testing.T, f splitFixture) []store.TaskRoundState {
	t.Helper()
	list, err := f.app.setAsideStates(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return list
}
