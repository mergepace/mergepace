package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// usageSite is a signed-in site for the rows under the sizes, with post
// (the card's own address) and the page's version.
type usageSite struct {
	t   *testing.T
	srv *httptest.Server
	app *Server
	h   *prHost
	c   *http.Client
}

func (u usageSite) page() string {
	u.t.Helper()
	_, b := getForms(u.t, u.c, u.srv.URL+"/r/acme/app/agents")
	return b
}

func (u usageSite) version() string {
	u.t.Helper()
	b := u.page()
	m := regexp.MustCompile(`name="v" value="([0-9a-f]+)"`).FindStringSubmatch(b)
	if m == nil {
		u.t.Fatalf("no version on the page:\n%s", b)
	}
	return m[1]
}

func (u usageSite) post(v url.Values) (int, string, string) {
	u.t.Helper()
	return u.send(v, nil)
}

// send posts v with extra headers (an htmx post sends HX-Request).
func (u usageSite) send(v url.Values, hdr map[string]string) (int, string, string) {
	u.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, u.srv.URL+"/r/acme/app/agents/usage", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u.srv.URL)
	for k, h := range hdr {
		req.Header.Set(k, h)
	}
	u.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := u.c.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

func (u usageSite) numbers() (fewest, most, reviewers, starts int) {
	st := u.app.Settings.For("acme/app")
	in := st.Apply(u.app.Settings.Base)
	return in.Pace.MinAgents, in.Pace.MaxAgents, st.Reviewers(), in.Pace.DailyStarts
}

func newUsageSite(t *testing.T, perm string) usageSite {
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = perm
	h.mu.Unlock()
	return usageSite{t, srv, app, h, c}
}

// The rows under the sizes: lowering saves at once and says "Saved: X → Y"
// with Undo; Fewest follows Most down; the Undo of a lowering asks
// "Looser:" first; a number outside the range is refused.
func TestUsageRowsLowerSavesWithUndo(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	// Raise Fewest to 3 through the confirmation, then lower Most below it.
	st := u.app.Settings.For("acme/app")
	st.MinAgents, st.MaxAgents = 3, 10
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	b := u.page()
	for _, want := range []string{"Fewest agents at once", "Most agents at once", "Reviewers at once", "Agent starts a day", "Changed here", "default 8"} {
		if !strings.Contains(b, want) {
			t.Errorf("the rows don't say %q:\n%s", want, b)
		}
	}
	// Fewest equal to Most: its + can't do anything, so it is off (#3271).
	st.MinAgents, st.MaxAgents = 10, 10
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if b := u.page(); !strings.Contains(b, `value="11"`) || !regexp.MustCompile(`value="\d+" disabled aria-label="One more: Fewest agents at once"`).MatchString(b) {
		t.Errorf("Fewest at Most should have its + off:\n%s", b)
	}
	st.MinAgents, st.MaxAgents = 3, 10
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	code, loc, body := u.post(url.Values{"most": {"2"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusSeeOther || !strings.Contains(loc, "#how-much") {
		t.Fatalf("lower: %d %q\n%s", code, loc, body)
	}
	if f, m, _, _ := u.numbers(); f != 2 || m != 2 {
		t.Fatalf("fewest %d most %d, want Fewest to follow Most to 2", f, m)
	}
	_, page := get(t, u.c, u.srv.URL+onTeam(loc))
	if !strings.Contains(page, "Saved:") || !strings.Contains(page, "Most agents at once 10 → 2") || !strings.Contains(page, "Fewest agents at once 3 → 2") || !strings.Contains(page, ">Undo</button>") {
		t.Fatalf("saved line:\n%s", page)
	}
	// Undo goes through the same save and, loosening, asks first.
	undo := url.Values{"most": {"10"}, "fewest": {"3"}, "v": {u.version()}, "back": {"agents"}}
	code, _, body = u.post(undo)
	if code != http.StatusOK || !strings.Contains(body, "Looser: up to 10 agents at once, instead of 2.") {
		t.Fatalf("undo: %d\n%s", code, body)
	}
	if _, m, _, _ := u.numbers(); m != 2 {
		t.Fatalf("undo saved before the yes button: %d", m)
	}
	undo.Set("confirm", "1")
	if code, _, body := u.post(undo); code != http.StatusSeeOther {
		t.Fatalf("undo confirmed: %d\n%s", code, body)
	}
	if f, m, _, _ := u.numbers(); f != 3 || m != 10 {
		t.Fatalf("after undo: %d %d", f, m)
	}
	// Out of range, not a number, and Fewest above Most: nothing saved, with what to do.
	for _, bad := range []url.Values{{"most": {"0"}}, {"most": {"101"}}, {"starts": {"0"}}, {"reviewers": {"51"}}, {"most": {"many"}}, {"fewest": {"11"}}} {
		bad.Set("v", u.version())
		bad.Set("back", "agents")
		code, _, body := u.post(bad)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") {
			t.Errorf("%v: %d\n%s", bad, code, body)
		}
	}
	if f, m, r, d := u.numbers(); f != 3 || m != 10 || r != 2 || d != 24 {
		t.Errorf("a refused change saved: %d %d %d %d", f, m, r, d)
	}
}

// Raising a row or a bigger size saves nothing yet: it lists every line
// that gets looser, saves only on the yes button with the version the page showed,
// and a stale version saves nothing.
func TestUsageRowsRaiseAsksLooser(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	post := func(extra url.Values, v string) (int, string, string) {
		extra.Set("v", v)
		extra.Set("back", "agents")
		return u.post(extra)
	}
	v := u.version()
	code, _, body := post(url.Values{"starts": {"50"}}, v)
	if code != http.StatusOK || !strings.Contains(body, "Looser: up to 50 agent starts a day, instead of 24.") || !strings.Contains(body, ">Allow more</") || !strings.Contains(body, "Keep 24") {
		t.Fatalf("raise: %d\n%s", code, body)
	}
	if _, _, _, d := u.numbers(); d != 24 {
		t.Fatalf("saved before the yes button: %d", d)
	}
	// A bigger size lists every line.
	code, _, body = post(url.Values{"preset": {"large"}}, v)
	for _, want := range []string{"Looser: up to 200 agent starts a day, instead of 24.", "Looser: up to 20 agents at once, instead of 8.", "Looser: up to 3 reviewers at once, instead of 2.", "Keep Normal"} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("size %q: %d\n%s", want, code, body)
		}
	}
	// A stale version saves nothing and says so.
	code, _, body = post(url.Values{"starts": {"50"}, "confirm": {"1"}}, "0000")
	if code != http.StatusConflict || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("stale: %d\n%s", code, body)
	}
	if _, _, _, d := u.numbers(); d != 24 {
		t.Fatalf("a stale the yes button saved: %d", d)
	}
	if code, _, body = post(url.Values{"starts": {"50"}, "confirm": {"1"}}, v); code != http.StatusSeeOther {
		t.Fatalf("the yes button: %d\n%s", code, body)
	}
	if _, _, _, d := u.numbers(); d != 50 {
		t.Fatalf("the yes button saved %d", d)
	}
}

// Only admins (asked fresh) change the numbers; others see them.
func TestUsageRowsOnlyAdmins(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "write")
	if code, _, body := u.post(url.Values{"most": {"2"}, "v": {u.version()}, "back": {"agents"}}); code != http.StatusForbidden {
		t.Fatalf("write access: %d\n%s", code, body)
	}
	if _, m, _, _ := u.numbers(); m != 8 {
		t.Fatalf("saved without admin access: %d", m)
	}
	b := u.page()
	if !strings.Contains(b, "Only the repository's admins can change this.") || strings.Contains(b, `aria-label="One less`) {
		t.Errorf("the rows still offer steppers:\n%s", b)
	}
}

// A "Saved:" line only follows a real save: a made-up address shows no line
// and no Undo, and neither does a real address with other numbers.
func TestUsageSavedLineNeedsARealSave(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	for _, fake := range []string{
		"?usage=saved&c=most:10:8#how-much",
		"?usage=saved&c=most:10:8&u=1#how-much",
	} {
		_, page := getForms(t, u.c, u.srv.URL+"/r/acme/app/agents"+fake)
		if strings.Contains(page, "Saved:") || strings.Contains(page, ">Undo</button>") {
			t.Fatalf("%s shows a Saved line:\n%s", fake, page)
		}
	}
	code, loc, body := u.post(url.Values{"most": {"5"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, body)
	}
	_, page := get(t, u.c, u.srv.URL+onTeam(loc))
	if !strings.Contains(page, "Saved:") || !strings.Contains(page, ">Undo</button>") {
		t.Fatalf("a real save shows no Saved line:\n%s", page)
	}
	// The same stamp with numbers nobody saved shows nothing.
	forged := strings.Replace(loc, "most%3A8%3A5", "most%3A8%3A1", 1)
	if forged == loc {
		t.Fatalf("unexpected address %q", loc)
	}
	if _, page := get(t, u.c, u.srv.URL+forged); strings.Contains(page, "Saved:") {
		t.Errorf("forged numbers show a Saved line:\n%s", page)
	}
}

// Without sign-in a real save still shows "Saved: X → Y · Undo", and an
// address with numbers nobody saved still shows nothing.
func TestUsageSavedLineWithoutSignIn(t *testing.T) {
	t.Parallel()
	srv, app := settingsSite(t)
	u := usageSite{t: t, srv: srv, app: app, c: &http.Client{}}
	if _, page := getForms(t, u.c, srv.URL+"/r/acme/app/agents?usage=saved&c=most:10:8&u=1#how-much"); strings.Contains(page, "Saved:") {
		t.Fatalf("a made-up address shows a Saved line:\n%s", page)
	}
	code, loc, body := u.post(url.Values{"most": {"5"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, body)
	}
	_, page := get(t, u.c, srv.URL+onTeam(loc))
	if !strings.Contains(page, "Saved:") || !strings.Contains(page, ">Undo</button>") {
		t.Fatalf("a real save without sign-in shows no Saved line (%s):\n%s", loc, page)
	}
	forged := strings.Replace(loc, "most%3A8%3A5", "most%3A8%3A1", 1)
	if forged == loc {
		t.Fatalf("unexpected address %q", loc)
	}
	if _, page := get(t, u.c, srv.URL+forged); strings.Contains(page, "Saved:") {
		t.Errorf("forged numbers show a Saved line:\n%s", page)
	}
}

// Fewest can't be saved above the Most the workspace set on the
// repository (a project's before #327), even when the repository's own
// saved Most is higher.
func TestUsageFewestAboveProjectMostRefused(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
	u.app.LevelsChanged()
	st := u.app.Settings.For("acme/app")
	st.MaxAgents = 10
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	code, _, body := u.post(url.Values{"fewest": {"6"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, "Most (4 from the workspace") {
		t.Fatalf("fewest above the workspace's Most: %d\n%s", code, body)
	}
}

// A value that is simply the workspace's says nothing about where it comes
// from (#234).
func TestUsageRowsShowTheLevel(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
	u.app.LevelsChanged()
	b := u.page()
	if strings.Contains(b, "From organization") || strings.Contains(b, "From server") || strings.Contains(b, "Changed here") || strings.Contains(b, `id="team-differs"`) || !strings.Contains(b, `name="most" value="4"`) || !strings.Contains(b, "default 4<") {
		t.Errorf("a row says where the workspace's value comes from:\n%s", b)
	}
}

// #3106: the usage choice answers an htmx press with its own block (and
// "Your team" for the forms to pick out), 200 and never kept, whatever
// happened: saved at once with Undo, the "Looser:" question first, or a
// problem said inside it. Without script the forms post as before.
func TestUsageChoiceAnswersHTMX(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "admin")
	page := u.page()
	for _, want := range []string{
		`hx-target="this" hx-swap="outerHTML" hx-select="#how-much" hx-select-oob="#team"`,
		`<form method="post" action="/r/acme/app/agents/usage" hx-post="/r/acme/app/agents/usage" hx-trigger="submit, change" hx-sync="this:drop" class="inline">`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("agents page lacks %q\n%s", want, page)
		}
	}
	block := func(what string, code int, h http.Header, b string, want ...string) {
		t.Helper()
		if code != http.StatusOK || h.Get("Cache-Control") != "no-store" || h.Get("Location") != "" || strings.Contains(b, "<html") || !strings.Contains(b, `id="how-much"`) {
			t.Fatalf("%s: %d %q %q, want the block only\n%s", what, code, h.Get("Cache-Control"), h.Get("Location"), b)
		}
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("%s: the block lacks %q\n%s", what, w, b)
			}
		}
	}
	// Stricter: saved at once, said with Undo.
	code, h, b := postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"preset": {"small"}, "v": {u.version()}, "back": {"agents"}})
	block("low", code, h, b, "Saved: Most agents at once 8 → 2", ">Undo</button>", `value="small" checked`)
	if _, m, _, _ := u.numbers(); m != 2 {
		t.Fatalf("low: most %d, want 2", m)
	}
	// The same again: nothing changed.
	code, h, b = postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"preset": {"small"}, "v": {u.version()}, "back": {"agents"}})
	block("low again", code, h, b, "Nothing changed:")
	// Looser: asked first, nothing saved yet.
	code, h, b = postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"preset": {"large"}, "v": {u.version()}, "back": {"agents"}})
	block("high", code, h, b, "Looser:", ">Save the changes</button>", `href="/r/acme/app/agents#how-much"`)
	if _, m, _, _ := u.numbers(); m != 2 {
		t.Fatalf("high saved before the yes button: most %d", m)
	}
	// A stale version and a refused number: said in the block, nothing saved.
	code, h, b = postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"preset": {"medium"}, "v": {"0123"}, "back": {"agents"}})
	block("stale", code, h, b, "Nothing was saved: this changed while you were looking.")
	code, h, b = postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"most": {"0"}, "v": {u.version()}, "back": {"agents"}})
	block("out of range", code, h, b, "Nothing was saved")
	if _, m, _, _ := u.numbers(); m != 2 {
		t.Fatalf("a refused change saved: most %d", m)
	}
	// Without script: the redirect, as before.
	if code, loc, body := u.post(url.Values{"most": {"1"}, "v": {u.version()}, "back": {"agents"}}); code != http.StatusSeeOther || !strings.Contains(loc, "usage=saved") {
		t.Fatalf("no script: %d %q\n%s", code, loc, body)
	}
}

// #3106: a person who isn't an admin pressing a size over htmx is told
// inside the block, not with an answer htmx drops.
func TestUsageChoiceHTMXRefusedForNonAdmins(t *testing.T) {
	t.Parallel()
	u := newUsageSite(t, "write")
	code, h, b := postHX(t, u.c, u.srv.URL, "/r/acme/app/agents/usage", url.Values{"preset": {"small"}, "v": {"x"}, "back": {"agents"}})
	if code != http.StatusOK || h.Get("Cache-Control") != "no-store" || strings.Contains(b, "<html") || !strings.Contains(b, `id="how-much"`) || !strings.Contains(b, "Only the repository&#39;s admins can change how much agents use.") {
		t.Fatalf("not an admin: %d\n%s", code, b)
	}
	if _, m, _, _ := u.numbers(); m != 8 {
		t.Fatalf("not an admin: most %d, want 8", m)
	}
}

// usageLevelSite is a signed-in site (with perm) whose levels are read, with
// set run on its fake levels first.
func usageLevelSite(t *testing.T, perm string, set func(fl *fakeLevels, st *settings.Settings)) (usageSite, *fakeLevels) {
	t.Helper()
	u := newUsageSite(t, perm)
	fl := heldLevels(u.app)
	u.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	st := u.app.Settings.For("acme/app")
	set(fl, &st)
	if err := u.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	u.app.LevelsChanged()
	return u, fl
}

// ownMost is the repository's own Agents value at its level, 0 when none.
func ownMost(fl *fakeLevels) int {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return 0
	}
	a, _ := fl.repo.Level.Settings[levels.Agents].Value.(levels.AgentRange)
	return a.Most
}

// #225: each How much row draws the shared marker: a lock from above is a
// "Locked by ..." link to that level's How much tab, with who can unlock,
// the value as text and no stepper; a size or a number that would change it
// is refused with that sentence and nothing is saved.
func TestUsageRowLockedFromAbove(t *testing.T) {
	t.Parallel()
	u, _ := usageLevelSite(t, "admin", func(fl *fakeLevels, _ *settings.Settings) {
		fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Locked})
	})
	b := u.page()
	for _, want := range []string{"Set by the workspace", `href="/w/acme/defaults"`, "Only workspace admins can change this."} {
		if !strings.Contains(b, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, gone := range []string{`aria-label="One less: Most agents at once"`, `aria-label="One less: Fewest agents at once"`} {
		if strings.Contains(b, gone) {
			t.Errorf("a locked number has a stepper: %q", gone)
		}
	}
	if !strings.Contains(b, `aria-label="One less: Reviewers at once"`) {
		t.Errorf("a number nobody locks lost its stepper")
	}
	before := u.app.Settings.For("acme/app")
	for name, v := range map[string]url.Values{"number": {"most": {"3"}}, "size": {"preset": {"small"}}} {
		v.Set("v", u.version())
		v.Set("back", "agents")
		code, _, body := u.post(v)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, "is locked. Set by the workspace. Only workspace admins can change this.") {
			t.Errorf("%s: %d\n%s", name, code, body)
		}
		if st := u.app.Settings.For("acme/app"); st.MaxAgents != before.MaxAgents || st.MinAgents != before.MinAgents || st.DailyStarts != before.DailyStarts {
			t.Errorf("%s: saved %+v", name, st)
		}
	}
	// A number nobody locks still saves with the lock in place.
	if code, _, body := u.post(url.Values{"reviewers": {"1"}, "v": {u.version()}, "back": {"agents"}}); code != http.StatusSeeOther {
		t.Errorf("an unlocked number: %d\n%s", code, body)
	}
}

// An own value kept below a lock is said, and "Use the locked value and
// forget mine" removes it without a question.
func TestUsageRowKeptBelowLockAndForget(t *testing.T) {
	t.Parallel()
	u, fl := usageLevelSite(t, "admin", func(fl *fakeLevels, st *settings.Settings) {
		fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Locked})
		fl.set(&fl.repo, levelsRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
		st.MinAgents, st.MaxAgents = 1, 3
	})
	b := u.page()
	for _, want := range []string{"This repository&#39;s own value (1 to 3 agents) is kept but doesn&#39;t apply while the workspace locks this. It applies again if they unlock.",
		"Use the locked value and forget mine"} {
		if !strings.Contains(b, want) {
			t.Fatalf("the page lacks %q\n%s", want, b)
		}
	}
	code, _, body := u.post(url.Values{"forget": {"most"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusSeeOther || strings.Contains(body, "Looser") {
		t.Fatalf("forget: %d\n%s", code, body)
	}
	if ownMost(fl) != 0 {
		t.Errorf("own value kept: %d", ownMost(fl))
	}
	if strings.Contains(u.page(), "is kept but") {
		t.Errorf("the sentence stays after forgetting")
	}
}

// A row set here under a level that sets the value (here the workspace,
// on the repository) gets "Use the organization X value"; pressing it removes the own value: at once when that is stricter,
// after "Looser:" when it is looser. People who can't change the
// repository see the markers and no buttons.
func TestUsageRowUseTheLevelValue(t *testing.T) {
	t.Parallel()
	own := func(most int) func(*fakeLevels, *settings.Settings) {
		return func(fl *fakeLevels, st *settings.Settings) {
			fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
			fl.set(&fl.repo, levelsRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: most}})
			st.MinAgents, st.MaxAgents = 1, most
		}
	}
	// Stricter: the workspace's 4 is below the own 6.
	u, fl := usageLevelSite(t, "admin", own(6))
	if b := u.page(); !strings.Contains(b, "Use the workspace value") || !strings.Contains(b, ">Changed here</span>") {
		t.Fatalf("set here, no button:\n%s", b)
	}
	if code, _, body := u.post(url.Values{"forget": {"most"}, "v": {u.version()}, "back": {"agents"}}); code != http.StatusSeeOther {
		t.Fatalf("use the project value: %d\n%s", code, body)
	}
	if n := ownMost(fl); n != 0 {
		t.Errorf("own value kept: %d", n)
	}
	if b := u.page(); strings.Contains(b, "Changed here") || strings.Contains(b, "Use the workspace value") {
		t.Errorf("after: %s", b)
	}
	// Looser: asked first, then saved.
	u, fl = usageLevelSite(t, "admin", own(2))
	code, _, body := u.post(url.Values{"forget": {"most"}, "v": {u.version()}, "back": {"agents"}})
	if code != http.StatusOK || !strings.Contains(body, "Looser:") || ownMost(fl) != 2 {
		t.Fatalf("looser: %d\n%s", code, body)
	}
	if code, _, body := u.post(url.Values{"forget": {"most"}, "v": {u.version()}, "back": {"agents"}, "confirm": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("looser, confirmed: %d\n%s", code, body)
	}
	if n := ownMost(fl); n != 0 {
		t.Errorf("own value kept after confirming: %d", n)
	}
	// Someone who can't change it sees the marker and no button.
	r, _ := usageLevelSite(t, "write", own(6))
	if b := r.page(); !strings.Contains(b, ">Changed here</span>") || strings.Contains(b, "Use the workspace value") || strings.Contains(b, `name="forget"`) {
		t.Errorf("read-only:\n%s", b)
	}
}

// The agents range is one value at the levels: with Fewest and Most both
// locked, the kept-below-the-lock sentence and its button show once.
func TestUsageRowKeptBelowLockShownOnce(t *testing.T) {
	t.Parallel()
	u, _ := usageLevelSite(t, "admin", func(fl *fakeLevels, st *settings.Settings) {
		fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Locked})
		fl.set(&fl.repo, levelsRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
		st.MinAgents, st.MaxAgents = 1, 3
	})
	b := u.page()
	if n := strings.Count(b, "is kept but doesn&#39;t apply"); n != 1 {
		t.Errorf("the sentence shows %d times, want once", n)
	}
	if n := strings.Count(b, "Use the locked value and forget mine"); n != 1 {
		t.Errorf("the button shows %d times, want once", n)
	}
}

// Forgetting an own value kept below a lock changes no numbers, and still
// offers Undo; Undo puts the value back, and is refused while it is locked.
func TestUsageForgetOffersUndo(t *testing.T) {
	t.Parallel()
	u, fl := usageLevelSite(t, "admin", func(fl *fakeLevels, st *settings.Settings) {
		fl.setWorkspace(levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		fl.set(&fl.repo, levelsRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		st.MinAgents, st.MaxAgents = 1, 4
	})
	hx := map[string]string{"HX-Request": "true"}
	code, _, body := u.send(url.Values{"forget": {"most"}, "v": {u.version()}, "back": {"agents"}}, hx)
	if code != http.StatusOK || !strings.Contains(body, "own value is gone") || !strings.Contains(body, ">Undo<") || !strings.Contains(body, `name="restore"`) {
		t.Fatalf("forget offers no Undo: %d\n%s", code, body)
	}
	if ownMost(fl) != 0 {
		t.Fatalf("own value kept: %d", ownMost(fl))
	}
	undo := url.Values{"restore": {"most"}, "own.most": {`{"fewest":1,"most":4}`}, "back": {"agents"}}
	if code, _, body := u.send(undo, hx); code != http.StatusOK {
		t.Fatalf("undo: %d\n%s", code, body)
	}
	if ownMost(fl) != 4 {
		t.Errorf("own value not back: %d", ownMost(fl))
	}
	// With an own value there again, a second Undo changes nothing.
	if _, _, body := u.send(undo, hx); !strings.Contains(body, "changed while you were looking") {
		t.Errorf("second undo: %s", body)
	}
	// Locked from above: refused, nothing written.
	u, fl = usageLevelSite(t, "admin", func(fl *fakeLevels, st *settings.Settings) {
		fl.set(&fl.org, levelsOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Locked})
	})
	if _, _, body := u.send(undo, hx); !strings.Contains(body, "is locked") || ownMost(fl) != 0 {
		t.Errorf("locked undo: own=%d\n%s", ownMost(fl), body)
	}
}
