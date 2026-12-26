package web

import (
	"cmp"
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// recentLevels is a fakeLevels that also lists recent changes.
type recentLevels struct {
	*fakeLevels
	list []store.RecentChange
	err  error
	got  levels.Ref
	max  int
}

func (r *recentLevels) RecentChanges(_ context.Context, level levels.Ref, limit int) ([]store.RecentChange, error) {
	r.got, r.max = level, limit
	return r.list, r.err
}

func recentSite(t *testing.T, rl func(*fakeLevels) LevelsStore) (string, *Server) {
	t.Helper()
	srv, app, _, fl, _ := levelsSite(t)
	// Built once: the server asks for the store on every request, and a
	// factory that sets fields on a shared fake would race with itself.
	store := rl(fl)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return store })
	return srv.URL, app
}

func TestRulesRecentChanges(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	rl := &recentLevels{list: []store.RecentChange{
		{Setting: levels.Agents, By: store.Who{ID: "1", Login: "alice"}, At: at, Before: levels.AgentRange{Fewest: 1, Most: 3}, After: levels.AgentRange{Fewest: 2, Most: 4}},
		{Setting: levels.Label, By: store.ServerWho, At: at.Add(-time.Hour), Before: nil, After: "ready"},
		{Setting: levels.Instructions, By: store.Who{ID: "2", Login: "bob"}, At: at.Add(-2 * time.Hour), Before: "a\nb", After: "c"},
	}}
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	code, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	inOrder(t, body, `id="recent-changes"`, "Recent changes",
		"alice · Agents at the same time: Fewest 1 · Most 3 → Fewest 2 · Most 4 ·",
		"Mergepace · Task label: not set → &#34;ready&#34; ·",
		"bob · What agents are told with each task: changed ·",
		"Limits changed on Agents show here too.", `id="customize"`)
	if rl.got.Kind != levels.Repo || rl.got.ID != "github.com:9" || rl.max != 5 {
		t.Errorf("read %+v, most %d: the repository's level, the last 5", rl.got, rl.max)
	}
	if strings.Contains(body[strings.Index(body, `id="recent-changes"`):], "Restore") {
		t.Error("offered Restore on changes that aren't their setting's version now")
	}
}

// A choice reads as the pages name it, never as its saved word, and going
// from one level of care to another names both.
func TestRecentChangeTextNamesChoices(t *testing.T) {
	t.Parallel()
	preset := func(name string) mergerule.Policy {
		p, ok := mergerule.Preset(name)
		if !ok {
			t.Fatalf("no preset %s", name)
		}
		return p
	}
	week := settings.Budgets{{Amount: 500_000, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "mon", At: "00:00"}}
	for _, c := range []struct {
		change store.RecentChange
		want   string
	}{
		{store.RecentChange{Setting: levels.Mode, Before: settings.ModeWatch, After: settings.ModeHandOut}, "Watch only → Agents take tasks, people merge"},
		{store.RecentChange{Setting: levels.Mode, After: settings.ModeFull}, "not set → Agents take tasks and merge"},
		{store.RecentChange{Setting: levels.Label, Before: "ready", After: "agent_ready"}, `"ready" → "agent_ready"`},
		{store.RecentChange{Setting: levels.Merge, Before: preset("only_docs"), After: preset("tests_pass")}, "Careful → Fast"},
		{store.RecentChange{Setting: levels.UsageBudgets, After: week}, "none → 500k tokens a week · hold new starts"},
		{store.RecentChange{Setting: levels.UsageBudgets, Before: week, After: settings.Budgets{}}, "500k tokens a week · hold new starts → none"},
		{store.RecentChange{Setting: levels.UsageBudgets, After: "not readable"}, "changed"},
	} {
		if got := recentChangeText(c.change); got != c.want {
			t.Errorf("%s: %q, want %q", c.change.Setting, got, c.want)
		}
	}
}

func TestRulesRecentChangesStates(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		rl   *recentLevels
		want string
		not  string
	}{
		"none":       {&recentLevels{}, "No changes yet.", "Limits changed on Agents"},
		"unreadable": {&recentLevels{err: errors.New("db down")}, "Recent changes can&#39;t be read right now. Try again in a minute.", "No changes yet."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { c.rl.fakeLevels = fl; return c.rl })
			code, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
			if code != http.StatusOK || !strings.Contains(body, c.want) || strings.Contains(body, c.not) {
				t.Fatalf("%d, want %q and not %q in:\n%s", code, c.want, c.not, body)
			}
			// The rest of the page still shows.
			if !strings.Contains(body, `id="customize"`) {
				t.Error("the rest of the page is missing")
			}
		})
	}
}

// Without a database (a store that keeps no history) the section isn't shown.
func TestRulesRecentChangesNeedsHistory(t *testing.T) {
	t.Parallel()
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { return fl })
	_, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
	if strings.Contains(body, "Recent changes") {
		t.Fatal("shown without history")
	}
}

// recentHist is histLevels that also lists recent changes from the history
// it keeps, as the database does: newest first, each with the value before
// and after it.
type recentHist struct{ *histLevels }

func (r recentHist) RecentChanges(_ context.Context, _ levels.Ref, limit int) ([]store.RecentChange, error) {
	r.hmu.Lock()
	defer r.hmu.Unlock()
	r.fakeLevels.mu.Lock()
	defer r.fakeLevels.mu.Unlock()
	var out []store.RecentChange
	for setting, list := range r.hist {
		for i, h := range list {
			var after any
			if i > 0 {
				after = list[i-1].ValueBefore
			} else if r.fakeLevels.repo != nil {
				after = r.fakeLevels.repo.Level.Settings[setting].Value
			}
			out = append(out, store.RecentChange{Setting: setting, Version: h.Version, By: store.Who{ID: "1", Login: "octo"},
				At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC).Add(time.Duration(h.Version) * time.Minute), Before: h.ValueBefore, After: after})
		}
	}
	slices.SortFunc(out, func(a, b store.RecentChange) int { return cmp.Compare(b.Version, a.Version) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// restoreSite is undoSite with Recent changes, the organization allowing 5
// merges an hour and the repository's own saves of merges per hour.
func restoreSite(t *testing.T, perHour ...int) (string, *Server, *prHost, *histLevels, *http.Client) {
	t.Helper()
	srv, app, h, hl, c := undoSite(t)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return recentHist{hl} })
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 5})
	for _, n := range perHour {
		savePerHour(t, hl, n)
	}
	return srv.URL, app, h, hl, c
}

// savePerHour saves n as the repository's own merges per hour.
func savePerHour(t *testing.T, hl *histLevels, n int) {
	t.Helper()
	hl.fakeLevels.mu.Lock()
	v := hl.fakeLevels.repo.Version(levels.MaxPerHour)
	hl.fakeLevels.mu.Unlock()
	if _, err := hl.Save(context.Background(), levelsRepo, store.Who{Login: "octo", ID: "1"}, []store.Change{{Setting: levels.MaxPerHour, Op: store.SetValue, Value: n, Version: v}}); err != nil {
		t.Fatal(err)
	}
}

var restoreForm = regexp.MustCompile(`(?s)<form method="post" action="/r/acme/app/rules/undo"[^>]*>(.*?)</form>`)

// restoreForms are the hidden fields of each Restore in Recent changes.
func restoreForms(t *testing.T, page string) []url.Values {
	t.Helper()
	i := strings.Index(page, `id="recent-changes"`)
	if i < 0 {
		t.Fatalf("no Recent changes:\n%s", page)
	}
	section := page[i:]
	section = section[:strings.Index(section, "</section>")]
	var out []url.Values
	for _, m := range restoreForm.FindAllStringSubmatch(section, -1) {
		f := url.Values{}
		for _, h := range regexp.MustCompile(`<input type="hidden" name="(\w+)" value="([^"]*)">`).FindAllStringSubmatch(m[1], -1) {
			f.Set(h[1], html.UnescapeString(h[2]))
		}
		out = append(out, f)
	}
	return out
}

// A Restore that makes things stricter saves at once and says "Saved: X →
// Y". Only the newest change of a setting has Restore: an older one would
// silently undo the later change. The restore is a change of its own: in
// Recent changes and in What happened.
func TestRecentChangesRestoreStricter(t *testing.T) {
	t.Parallel()
	site, app, _, hl, c := restoreSite(t, 2, 3)
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	forms := restoreForms(t, page)
	if len(forms) != 1 || forms[0].Get("setting") != string(levels.MaxPerHour) || forms[0].Get("v") != strconv.FormatInt(hl.fakeLevels.repo.Version(levels.MaxPerHour), 10) {
		t.Fatalf("want one Restore, on the newest change: %v\n%s", forms, page)
	}
	if !strings.Contains(page, ">Restore</button>") {
		t.Errorf("the button doesn't say Restore:\n%s", page)
	}
	code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0])
	if code != http.StatusSeeOther || loc != "/r/acme/app/rules?saved=undo&changed="+string(levels.MaxPerHour)+"#saved-line" {
		t.Fatalf("restore: %d %s", code, loc)
	}
	if v := perHourOwn(hl); v != 2 {
		t.Fatalf("merges per hour %v, want 2 back", v)
	}
	_, page = get(t, c, site+loc)
	if !strings.Contains(page, "Saved: Merges per hour: 3 → 2") {
		t.Errorf("no Saved line:\n%s", page)
	}
	if !strings.Contains(page, "octo · Merges per hour: 3 → 2 ·") {
		t.Errorf("the restore isn't in Recent changes:\n%s", page)
	}
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "Merges per hour: 3 an hour → 2 an hour") {
		t.Fatalf("What happened: %+v", evs)
	}
	if looser, _ := events.ParseSettingChanged(evs[0].Detail); looser {
		t.Error("a stricter restore marked looser")
	}
}

// A Restore that makes anything looser saves nothing until "Use it": the
// page lists the "Looser:" lines with Use it and Keep first.
func TestRecentChangesRestoreLooserAsks(t *testing.T) {
	t.Parallel()
	site, app, _, hl, c := restoreSite(t, 2)
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	forms := restoreForms(t, page)
	if len(forms) != 1 {
		t.Fatalf("Restore forms: %v", forms)
	}
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0])
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo="+string(levels.MaxPerHour)+"&v=") {
		t.Fatalf("restore: %d %s", code, loc)
	}
	if len(hl.savesMade()) != saves || perHourOwn(hl) != 2 {
		t.Fatal("a looser restore saved before Use it")
	}
	_, page = get(t, c, site+loc)
	const line = undoPerHourLine
	if !strings.Contains(page, line) || !strings.Contains(page, ">Use it</button>") || !strings.Contains(page, `href="/r/acme/app/merging">Keep</a>`) {
		t.Fatalf("no question:\n%s", page)
	}
	use := undoFields(page)
	if code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || !strings.Contains(loc, "?saved=undo") {
		t.Fatalf("use it: %d %s", code, loc)
	}
	if v := perHourOwn(hl); v != nil {
		t.Fatalf("merges per hour still the repository's own: %v", v)
	}
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 {
		t.Fatalf("What happened: %+v", evs)
	}
	if looser, _ := events.ParseSettingChanged(evs[0].Detail); !looser {
		t.Error("a looser restore not marked looser")
	}
}

// Only admins see Restore, and a Restore sent by anyone else is refused
// with nothing saved, whatever the page showed (the admin check is fresh).
func TestRecentChangesRestoreAdminsOnly(t *testing.T) {
	t.Parallel()
	site, app, h, hl, c := restoreSite(t, 2, 3)
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	forms := restoreForms(t, page)
	if len(forms) != 1 {
		t.Fatalf("Restore forms: %v", forms)
	}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	_, page = get(t, c, site+"/r/acme/app/rules?open=more")
	if got := restoreForms(t, page); len(got) != 0 || strings.Contains(page[strings.Index(page, `id="recent-changes"`):], "Restore") {
		t.Fatalf("Restore shown to someone who isn't an admin: %v", got)
	}
	saves := len(hl.savesMade())
	if code, _ := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0]); code != http.StatusForbidden {
		t.Fatalf("restore by a non-admin: %d, want 403", code)
	}
	if len(hl.savesMade()) != saves || perHourOwn(hl) != 3 {
		t.Fatal("a non-admin's restore saved")
	}
}

// A Restore from a page shown before the setting changed again saves
// nothing: the page says so, with Recent changes as they are now.
func TestRecentChangesRestoreStale(t *testing.T) {
	t.Parallel()
	site, _, _, hl, c := restoreSite(t, 2, 3)
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	forms := restoreForms(t, page)
	if len(forms) != 1 {
		t.Fatalf("Restore forms: %v", forms)
	}
	savePerHour(t, hl, 4)
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0])
	if code != http.StatusSeeOther {
		t.Fatalf("stale restore: %d %s", code, loc)
	}
	if len(hl.savesMade()) != saves || perHourOwn(hl) != 4 {
		t.Fatal("a stale restore saved")
	}
	_, page = get(t, c, site+loc)
	if !strings.Contains(page, html.EscapeString(undoStale)) || !strings.Contains(page, "octo · Merges per hour: 3 → 4 ·") {
		t.Fatalf("the page doesn't say it changed, with the list as it is now:\n%s", page)
	}
	if now := restoreForms(t, page); len(now) != 1 || now[0].Get("v") == forms[0].Get("v") {
		t.Errorf("Restore now: %v, want one on the newest change", now)
	}
}

// A change last made by the setting's lock isn't restored here: no
// Restore, and a Restore sent anyway is refused with the existing sentence.
func TestRecentChangesRestoreLockChanged(t *testing.T) {
	t.Parallel()
	site, _, _, hl, c := restoreSite(t, 2, 3)
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	forms := restoreForms(t, page)
	if len(forms) != 1 {
		t.Fatalf("Restore forms: %v", forms)
	}
	hl.hmu.Lock()
	hl.hist[levels.MaxPerHour][0].LockBefore = levels.Locked
	hl.hmu.Unlock()
	_, page = get(t, c, site+"/r/acme/app/rules?open=more")
	if got := restoreForms(t, page); len(got) != 0 {
		t.Fatalf("Restore offered on a change made by the lock: %v", got)
	}
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, site, "/r/acme/app/rules/undo", forms[0])
	if code != http.StatusSeeOther {
		t.Fatalf("restore: %d %s", code, loc)
	}
	_, page = get(t, c, site+loc)
	if !strings.Contains(page, "was last changed here by its lock. Answer the lock question again instead of restoring.") || len(hl.savesMade()) != saves {
		t.Fatalf("not refused with the lock's sentence:\n%s", page)
	}
}

// A lock from above that won't let the earlier value be saved hides
// Restore, so it never fails only on save; once the lock is gone it shows
// again (#3405).
func TestRecentChangesRestoreHiddenUnderLockAbove(t *testing.T) {
	t.Parallel()
	site, _, _, hl, c := restoreSite(t, 2, 3)
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 5, Lock: levels.Locked})
	_, page := get(t, c, site+"/r/acme/app/rules?open=more")
	if got := restoreForms(t, page); len(got) != 0 {
		t.Fatalf("Restore offered under a lock from above: %v", got)
	}
	if !strings.Contains(page, "octo · Merges per hour: 2 → 3 ·") {
		t.Errorf("the change itself isn't listed:\n%s", page)
	}
	hl.fakeLevels.set(&hl.fakeLevels.org, levelsOrg, levels.MaxPerHour, levels.Entry{Value: 5})
	_, page = get(t, c, site+"/r/acme/app/rules?open=more")
	if got := restoreForms(t, page); len(got) != 1 {
		t.Fatalf("Restore not offered once the lock is gone: %v", got)
	}
}

// #3661: a launcher set to run as an account shows in Recent changes with
// who, what and before → after, among the saved settings' changes, newest
// first.
func TestRulesRecentChangesRunsAs(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	rl := &recentLevels{list: []store.RecentChange{
		{Setting: levels.Agents, By: store.Who{ID: "1", Login: "alice"}, At: at.Add(-time.Hour), Before: levels.AgentRange{Fewest: 1, Most: 3}, After: levels.AgentRange{Fewest: 2, Most: 4}},
	}}
	url, app := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "carol", Launcher: "l-1",
		Detail: "l-1 (claude_code_task reviewer, ): now runs as carol (was no one)"})
	code, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	inOrder(t, body, `id="recent-changes"`,
		"carol · Reviewer runs as: no one → carol ·",
		"alice · Agents at the same time: Fewest 1 · Most 3 → Fewest 2 · Most 4 ·")
}

func TestRunsAsOf(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		detail        string
		to, was, role string
		looser        bool
	}{
		{"l-1 (claude_code_task reviewer, ): now runs as octo (was no one)", "octo", "no one", "reviewer", true},
		{"l-1 (claude_code_task reviewer, ): now runs as octo (was alice)", "octo", "alice", "reviewer", true}, // a move: read against the launchers
		{"l-1 (claude_code_task reviewer, ): now runs as no one (was alice)", "no one", "alice", "reviewer", false},
		{"l-1 (claude_code_task reviewer, ): now runs as octo", "octo", "", "reviewer", true},
		{"something else", "", "", "", true}, // unreadable: counts as looser
	} {
		got := runsAsOf(events.Event{Kind: events.LauncherRunsAsChanged, Agent: "sjn", Detail: c.detail})
		if got.To != c.to || got.Was != c.was || got.Role != c.role || got.Looser != c.looser || got.Who != "sjn" {
			t.Errorf("%q: %+v", c.detail, got)
		}
	}
}

// #3661: a looser change is a Needs you item until an admin opens it; a
// stricter one isn't.
func TestRunsAsNeedsYou(t *testing.T) {
	t.Parallel()
	url, app := recentSite(t, func(fl *fakeLevels) LevelsStore { return &recentLevels{fakeLevels: fl} })
	now := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	add := func(at time.Time, detail string) {
		app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "carol", Launcher: "l-1", Detail: detail})
	}
	if app.runsAsNeedFor("acme/app") != nil {
		t.Fatal("an item with no change")
	}
	add(now, "l-1 (claude_code_task reviewer, ): now runs as no one (was carol)")
	if app.runsAsNeedFor("acme/app") != nil {
		t.Fatal("a stricter change is an item")
	}
	add(now.Add(time.Minute), "l-1 (claude_code_task reviewer, ): now runs as carol (was no one)")
	n := app.runsAsNeedFor("acme/app")
	if n == nil || !strings.Contains(n.Text, "carol set the reviewer launcher to run as carol, so its approvals now count.") {
		t.Fatalf("item %+v", n)
	}
	// The old link only goes to Recent changes: it records nothing (#3786).
	if code, loc := pressRunsAs(t, noFollow(), http.MethodGet, url+"/r/acme/app/today?"+runsAsSeenParam+"=1", url); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=changes" {
		t.Fatalf("GET: %d %q", code, loc)
	}
	if app.runsAsNeedFor("acme/app") == nil {
		t.Fatal("a GET ended the item")
	}
	// An admin presses it (no sign-in here, so everyone is one): it goes,
	// and they land on Recent changes.
	if code, loc := pressRunsAs(t, noFollow(), http.MethodPost, url+n.Action, url); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=changes" {
		t.Fatalf("POST: %d %q", code, loc)
	}
	if n := app.runsAsNeedFor("acme/app"); n != nil {
		t.Fatalf("still an item after it was opened: %+v", n)
	}
	// A later looser change is an item again.
	add(app.Now().Add(time.Hour), "l-2 (claude_code_task reviewer, ): now runs as bob (was no one)")
	if app.runsAsNeedFor("acme/app") == nil {
		t.Fatal("no item for a change after it was opened")
	}
}

// pressRunsAs sends method to u from origin and answers the status and
// where it sends the browser.
func pressRunsAs(t *testing.T, c *http.Client, method, u, origin string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, u, nil)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// #3786: with sign-in on, a GET of the old link records nothing, even for
// an admin; See the change is a POST form, and only an admin's press from
// Mergepace's own pages ends the item.
func TestRunsAsSeenSignedIn(t *testing.T) {
	t.Parallel()
	const recent = "/settings?repo=acme/app&open=changes"
	for _, c := range []struct {
		name, perm, method, origin, key string // key "hx": an htmx press
		code                            int
		ends                            bool
	}{
		{"an admin's GET", "admin", http.MethodGet, "", "", http.StatusSeeOther, false},
		{"an admin's press", "admin", http.MethodPost, "self", "", http.StatusSeeOther, true},
		{"a press from another site", "admin", http.MethodPost, "https://evil.example", "", http.StatusForbidden, false},
		{"an access key", "admin", http.MethodPost, "self", "Bearer tok", 0, false},
		{"an admin's htmx press", "admin", http.MethodPost, "self", "hx", http.StatusOK, true},
		{"a writer's press", "write", http.MethodPost, "self", "", http.StatusSeeOther, false},
		{"access can't be read", "outage", http.MethodPost, "self", "", http.StatusSeeOther, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, browser, _ := heldSite(t, c.perm)
			app.Events.Add(events.Event{At: app.Now(), Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "carol", Launcher: "l-1", Detail: "l-1 (claude_code_task reviewer, ): now runs as carol (was no one)"})
			n := app.runsAsNeedFor("acme/app")
			if n == nil || n.Action != "/r/acme/app"+runsAsSeenPath {
				t.Fatalf("item %+v", n)
			}
			u := srv.URL + n.Action
			if c.method == http.MethodGet {
				u = srv.URL + "/r/acme/app/today?" + runsAsSeenParam + "=1"
			}
			req, _ := http.NewRequest(c.method, u, nil)
			if c.method == http.MethodPost {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				origin := c.origin
				if origin == "self" {
					origin = srv.URL
				}
				req.Header.Set("Origin", origin)
			}
			if c.key == "hx" {
				req.Header.Set("HX-Request", "true")
			} else if c.key != "" {
				req.Header.Set("Authorization", c.key)
			}
			resp, err := browser.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if c.code != 0 && resp.StatusCode != c.code {
				t.Errorf("status %d, want %d", resp.StatusCode, c.code)
			}
			if resp.StatusCode == http.StatusSeeOther && resp.Header.Get("Location") != recent {
				t.Errorf("sent to %q, want %q", resp.Header.Get("Location"), recent)
			}
			if c.key == "hx" && resp.Header.Get("HX-Redirect") != recent {
				t.Errorf("htmx press sent to %q, want %q", resp.Header.Get("HX-Redirect"), recent)
			}
			if ended := app.runsAsNeedFor("acme/app") == nil; ended != c.ends {
				t.Errorf("item ended %v, want %v", ended, c.ends)
			}
		})
	}
}

// #3786: the item's button is a POST form to its own address, one press.
func TestRunsAsButtonPosts(t *testing.T) {
	t.Parallel()
	srv, app, browser, _ := heldSite(t, "admin")
	app.Events.Add(events.Event{At: app.Now(), Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "carol", Launcher: "l-1", Detail: "l-1 (claude_code_task reviewer, ): now runs as carol (was no one)"})
	_, body := get(t, browser, srv.URL+"/r/acme/app/live")
	want := `<form method="post" action="/r/acme/app` + runsAsSeenPath + `" hx-post="/r/acme/app` + runsAsSeenPath + `" hx-target="this" hx-swap="outerHTML" hx-sync="this:drop" hx-include="` + seenInclude + `" class="ui-act"><button type="submit"`
	if !strings.Contains(body, want) || !strings.Contains(body, `>See the change</button>`) {
		t.Fatalf("no POST form for See the change:\n%s", body)
	}
	if strings.Contains(body, runsAsSeenParam+"=1") {
		t.Fatalf("still a link that records on a GET:\n%s", body)
	}
	// The answer banner names it and goes to its button.
	d := liveData{Repo: "acme/app", RunsAs: app.runsAsNeedFor("acme/app")}
	if n := d.FirstNeed(); n == nil || n.Href != "#waiting" || strings.Contains(n.Href, runsAsSeenParam) {
		t.Fatalf("banner %+v", n)
	}
}

// #3931: a move from one account to another is looser unless, among the
// launchers, the launcher runs as the builders' account and no other
// reviewer now counts as another reviewer. Launchers not read, or the
// launcher not among them, count as looser.
func TestRunsAsMoved(t *testing.T) {
	t.Parallel()
	b := launcher.Launcher{ID: "l-b", Role: launcher.RoleBuilder, RunsAs: "octo"}
	r := launcher.Launcher{ID: "l-r", Role: launcher.RoleReviewer, RunsAs: "mallory"}
	ls := []launcher.Launcher{b, r}
	for name, c := range map[string]struct {
		c      runsAsChange
		ls     []launcher.Launcher
		read   bool
		looser bool
	}{
		"the builder moves off the reviewer's account":  {runsAsChange{Launcher: "l-b", Was: "mallory", To: "octo"}, ls, true, true},
		"the builder moves onto the reviewer's account": {runsAsChange{Launcher: "l-b", Was: "octo", To: "mallory"}, ls, true, false},
		"the reviewer moves off the builders' account":  {runsAsChange{Launcher: "l-r", Was: "octo", To: "mallory"}, ls, true, true},
		"the reviewer moves onto the builders' account": {runsAsChange{Launcher: "l-r", Was: "mallory", To: "octo"}, ls, true, false},
		"the reviewer moves to another person":          {runsAsChange{Launcher: "l-r", Was: "alice", To: "mallory"}, ls, true, true},
		"launchers not read":                            {runsAsChange{Launcher: "l-r", Was: "mallory", To: "octo"}, nil, false, true},
		"the launcher is gone":                          {runsAsChange{Launcher: "l-x", Was: "mallory", To: "octo"}, ls, true, true},
		"no launcher named":                             {runsAsChange{Was: "mallory", To: "octo"}, ls, true, true},
	} {
		if got := runsAsMoved(c.c, c.ls, c.read); got != c.looser {
			t.Errorf("%s: looser %v, want %v", name, got, c.looser)
		}
	}
}

// #3931: moving the builder off the reviewer's account makes the reviewer
// count as another reviewer, so the move is a Needs you item on Today;
// moving a reviewer onto the builders' account isn't one.
func TestRunsAsNeedsYouBuilderMoved(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/agents/launcher-change"
	save := func(t *testing.T, site string, browser *http.Client, v url.Values) {
		t.Helper()
		v.Set("v", formValue(t, changeForm(t, browser, site, v.Get("launcher")), "v"))
		code, hd, body := postHX(t, browser, site, path, v)
		if hd.Get("HX-Retarget") != "" {
			v.Set("confirm", formValue(t, html.UnescapeString(body), "confirm"))
			code, hd, body = postHX(t, browser, site, path, v)
		}
		if code != http.StatusOK || hd.Get("HX-Retarget") != "" {
			t.Fatalf("saving %v: %d %v\n%s", v, code, hd, body)
		}
	}

	// Both run as mallory; the builder moves to octo. Today shows the
	// item (liveForViewer).
	site, app, _, browser, _ := connSite(t)
	save(t, site, browser, url.Values{"launcher": {"l-b"}, "role": {"builder"}, "tier": {"standard"}, "runs_as": {"octo"}})
	n := app.runsAsNeedFor("acme/app")
	if n == nil || !strings.Contains(n.Text, "to run as octo, so the reviewer's approvals of its pull requests now count.") {
		t.Fatalf("no item for the builder's move off the reviewer's account: %+v", n)
	}

	// The builder runs as octo; the reviewer moves onto its account.
	site, app, db, browser, _ := connSite(t)
	db.mu.Lock()
	b := db.saved["l-b"]
	b.RunsAs, b.RunsAsID = "octo", 1
	db.saved["l-b"] = b
	db.mu.Unlock()
	save(t, site, browser, url.Values{"launcher": {"l-r"}, "role": {"reviewer"}, "tier": {"standard"}, "runs_as": {"octo"}})
	if n := app.runsAsNeedFor("acme/app"); n != nil {
		t.Fatalf("an item for moving the reviewer onto the builders' account: %+v", n)
	}
}

// #4496: on the Change form, stopping the builder launcher building makes
// the reviewer on its account count: Needs you says so in plain words
// until an admin opens it with See the change, and Recent changes lists
// it. A roles change that makes nothing count is no item.
func TestRolesChangeNeedsYou(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/agents/launcher-change"
	save := func(t *testing.T, site string, browser *http.Client, v url.Values) {
		t.Helper()
		v.Set("v", formValue(t, changeForm(t, browser, site, v.Get("launcher")), "v"))
		code, hd, body := postHX(t, browser, site, path, v)
		if hd.Get("HX-Retarget") != "" {
			v.Set("confirm", formValue(t, html.UnescapeString(body), "confirm"))
			code, hd, body = postHX(t, browser, site, path, v)
		}
		if code != http.StatusOK || hd.Get("HX-Retarget") != "" {
			t.Fatalf("saving %v: %d %v\n%s", v, code, hd, body)
		}
	}

	t.Run("looser", func(t *testing.T) {
		t.Parallel()
		// Both run as mallory; the builder now plans instead.
		site, app, _, browser, _ := connSite(t)
		save(t, site, browser, url.Values{"launcher": {"l-b"}, "role": {"planner"}, "tier": {"standard"}})
		n := app.runsAsNeedFor("acme/app")
		want := "stopped the builder launcher building, so the reviewer's approvals of its pull requests now count. Check that it is the change you want."
		if n == nil || !strings.Contains(n.Text, want) {
			t.Fatalf("item %+v, want %q", n, want)
		}
		if code, loc := pressRunsAs(t, browser, http.MethodPost, site+n.Action, site); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=changes" {
			t.Fatalf("See the change: %d %q", code, loc)
		}
		if n := app.runsAsNeedFor("acme/app"); n != nil {
			t.Fatalf("still an item after it was opened: %+v", n)
		}
	})
	t.Run("nothing counts", func(t *testing.T) {
		t.Parallel()
		// The reviewer now plans: no reviewer is left to count.
		site, app, _, browser, _ := connSite(t)
		save(t, site, browser, url.Values{"launcher": {"l-r"}, "role": {"planner"}, "tier": {"standard"}})
		if n := app.runsAsNeedFor("acme/app"); n != nil {
			t.Fatalf("an item for a change that makes nothing count: %+v", n)
		}
		ev := app.Events.KeptLonger("acme/app")
		if len(ev) == 0 || ev[0].Kind != events.LauncherRolesChanged || ev[0].Detail != "l-r (pasted planner, "+urlHost(fakeURL)+"): was reviewer" {
			t.Fatalf("events kept: %+v", ev)
		}
	})
}

// #4496: a roles change Mergepace can't read, or one from before it said
// whose approvals count, is an item (fail closed); the newest looser
// change leads, a runs-as one or a roles one.
func TestRolesChangeOfFailsClosed(t *testing.T) {
	t.Parallel()
	for detail, looser := range map[string]bool{
		"l-1 (pasted reviewer, )": true,
		"something else":          true,
		"l-1 (pasted reviewer, ): was planner" + rolesCountsSelf:  true,
		"l-1 (pasted reviewer, ): was planner" + rolesCountsMaybe: true,
		"l-1 (pasted reviewer, ): was planner":                    false,
	} {
		if got := rolesChangeOf(events.Event{Kind: events.LauncherRolesChanged, Agent: "sjn", Detail: detail}); got.Looser != looser || !got.Roles || got.moved() {
			t.Errorf("%q: %+v", detail, got)
		}
	}
	url, app := recentSite(t, func(fl *fakeLevels) LevelsStore { return &recentLevels{fakeLevels: fl} })
	now := time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)
	app.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.LauncherRunsAsChanged, Agent: "carol", Launcher: "l-1",
		Detail: "l-1 (claude_code_task reviewer, ): now runs as carol (was no one)"})
	app.Events.Add(events.Event{At: now.Add(time.Minute), Repo: "acme/app", Kind: events.LauncherRolesChanged, Agent: "dave", Launcher: "l-2",
		Detail: "l-2 (claude_code_task reviewer, )"})
	n := app.runsAsNeedFor("acme/app")
	if n == nil || n.Text != "dave changed what the reviewer launcher starts, so reviewer approvals may now count. 1 other change too. Check that it is the change you want." {
		t.Fatalf("item %+v", n)
	}
	// See the change lands on Recent changes, which lists both.
	app.Events.Add(events.Event{At: now.Add(2 * time.Minute), Repo: "acme/app", Kind: events.LauncherRolesChanged, Agent: "erin", Launcher: "l-3",
		Detail: "l-3 (claude_code_task planner, ): was builder" + rolesCountsOther})
	code, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	inOrder(t, body, `id="recent-changes"`,
		"erin · Planner starts: builder → planner ·",
		"dave · Reviewer starts: changed ·",
		"carol · Reviewer runs as: no one → carol ·")
}

// #5635: Recent changes says what risky files got before and after a
// change of the merge rules, in What's on now's words, instead of only
// "changed"; with other lines changed too, it says so.
func TestRulesRecentChangesRiskyFiles(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	one := riskyReviewerRules()
	two, _ := riskyTwoReviewers(one)
	people, _ := mergerule.Preset("people_approve")
	rl := &recentLevels{list: []store.RecentChange{
		{Setting: levels.Merge, By: store.Who{ID: "1", Login: "alice"}, At: at, Before: two, After: one},
		{Setting: levels.Merge, By: store.Who{ID: "2", Login: "bob"}, At: at.Add(-time.Hour), Before: people, After: two},
	}}
	url, _ := recentSite(t, func(fl *fakeLevels) LevelsStore { rl.fakeLevels = fl; return rl })
	_, body := get(t, noFollow(), url+"/r/acme/app/rules?open=more")
	inOrder(t, html.UnescapeString(body), `id="recent-changes"`,
		"alice · Merge rules: Risky files and open security alerts: 2 reviewer agents → 1 reviewer agent ·",
		"bob · Merge rules: Risky files and open security alerts: 1 person approves → 2 reviewer agents, and other lines changed ·")
}
