package web

import (
	"context"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// histLevels is fakeLevels that also keeps each setting's history, as the
// database does: what a save replaced, newest first.
type histLevels struct {
	*fakeLevels
	hmu  sync.Mutex
	hist map[levels.Setting][]store.HistoryEntry
}

func (h *histLevels) Save(ctx context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	h.fakeLevels.mu.Lock()
	old := map[levels.Setting]levels.Entry{}
	if h.fakeLevels.repo != nil {
		maps.Copy(old, h.fakeLevels.repo.Level.Settings)
	}
	h.fakeLevels.mu.Unlock()
	v, err := h.fakeLevels.Save(ctx, level, who, changes)
	if err != nil {
		return v, err
	}
	h.hmu.Lock()
	defer h.hmu.Unlock()
	for _, c := range changes {
		e := store.HistoryEntry{Version: v, ValueBefore: old[c.Setting].Value, LockBefore: old[c.Setting].Lock, Summary: c.Summary}
		h.hist[c.Setting] = append([]store.HistoryEntry{e}, h.hist[c.Setting]...)
	}
	return v, nil
}

func (h *histLevels) SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error) {
	return h.Save(ctx, level, store.ServerWho, changes)
}

func (h *histLevels) History(_ context.Context, _ levels.Ref, s levels.Setting) ([]store.HistoryEntry, error) {
	h.hmu.Lock()
	defer h.hmu.Unlock()
	return slices.Clone(h.hist[s]), nil
}

func (h *histLevels) LevelsBelow(context.Context, levels.Ref, levels.Setting) (store.Below, error) {
	return store.Below{}, nil
}

// undoSite is the Rules page signed in as an admin with settings kept at
// levels and their history. A client that doesn't follow redirects.
func undoSite(t *testing.T) (*httptest.Server, *Server, *prHost, *histLevels, *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	hl := &histLevels{fakeLevels: &fakeLevels{version: 1}, hist: map[levels.Setting][]store.HistoryEntry{}}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return hl })
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return srv, app, h, hl, &nc
}

// undoPost sends form to path and answers its status and Location.
func undoPost(t *testing.T, c *http.Client, site, path string, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("Location")
}

// undoPick presses answer name on the Merging page as it is now.
func undoPick(t *testing.T, c *http.Client, site, name string, extra url.Values) (int, string) {
	t.Helper()
	_, b := get(t, c, site+"/r/acme/app/rules?open=more")
	form := url.Values{"action": {"answer:" + name}, "v": {rulesVersionOn(t, b)}}
	for k, v := range extra {
		form[k] = v
	}
	return undoPost(t, c, site, "/r/acme/app/settings/merge", form)
}

var undoForm = regexp.MustCompile(`(?s)<form method="post" action="/r/acme/app/rules/undo"[^>]*>(.*?)</form>`)

// undoFields are the hidden fields of the Undo (or "Use it") form on page.
func undoFields(page string) url.Values {
	m := undoForm.FindStringSubmatch(page)
	if m == nil {
		return nil
	}
	out := url.Values{}
	for _, f := range regexp.MustCompile(`<input type="hidden" name="(\w+)" value="([^"]*)">`).FindAllStringSubmatch(m[1], -1) {
		out.Set(f[1], html.UnescapeString(f[2]))
	}
	return out
}

// After a pick of an answer the page says "Saved: X → Y · Undo"; Undo puts
// back what was saved just before. An undo that makes the rules looser asks
// with the "Looser:" lines first and saves nothing until "Use it".
func TestSavedLineUndoesAnAnswer(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	code, loc := undoPick(t, c, srv.URL, "people_approve", nil)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge") {
		t.Fatalf("pick: %d %s", code, loc)
	}
	_, page := get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Careful → Only people approve") {
		t.Fatalf("no Saved line:\n%s", page)
	}
	f := undoFields(page)
	if f.Get("setting") != "merge" || f.Get("v") == "" || f.Get("confirm") != "" {
		t.Fatalf("Undo form: %v", f)
	}
	saves := len(hl.savesMade())

	// Going back to what the repository followed is looser: asked first.
	code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo=merge&v="+f.Get("v")) {
		t.Fatalf("undo: %d %s", code, loc)
	}
	if n := len(hl.savesMade()); n != saves {
		t.Fatalf("saved %d times before Use it", n-saves)
	}
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Looser:") || !strings.Contains(page, "Use it") || !strings.Contains(page, `href="/r/acme/app/merging">Keep`) {
		t.Fatalf("no Looser question:\n%s", page)
	}
	use := undoFields(page)
	if len(use.Get("confirm")) != 64 {
		t.Fatalf("Use it form: %v", use)
	}
	// "Use it" without the lines it was shown asks again.
	if code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", url.Values{"setting": {"merge"}, "v": {use.Get("v")}, "confirm": {"1"}}); code != http.StatusSeeOther ||
		!strings.Contains(loc, "?undo=merge&v=") || len(hl.savesMade()) != saves {
		t.Fatalf("confirm=1 without the lines: %d %s", code, loc)
	}
	code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use)
	if code != http.StatusSeeOther || loc != "/r/acme/app/rules?saved=undo&changed=merge#saved-line" {
		t.Fatalf("use it: %d %s", code, loc)
	}
	if hl.fakeLevels.repo.Level.Settings[levels.Merge].IsSet() {
		t.Errorf("the repository still has its own rules: %+v", hl.fakeLevels.repo.Level.Settings[levels.Merge])
	}
	// The undo has its own line, and undoing that goes the stricter way:
	// saved at once.
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Only people approve → Careful") || strings.Contains(page, "level above") {
		t.Fatalf("no line after the undo:\n%s", page)
	}
	f = undoFields(page)
	code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/r/acme/app/rules?saved=undo") {
		t.Fatalf("undo the undo: %d %s", code, loc)
	}
	if got, _ := hl.fakeLevels.repo.Level.Settings[levels.Merge].Value.(mergerule.Policy); answerNameOf(got) != "people_approve" {
		t.Errorf("not back to Only people approve: %+v", got)
	}
}

// An undo of a version that is no longer the latest is refused: the page
// says it changed since it was shown.
func TestSavedLineUndoStale(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	if code, loc := undoPick(t, c, srv.URL, "people_approve", nil); code != http.StatusSeeOther {
		t.Fatalf("pick: %d %s", code, loc)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge")
	f := undoFields(page)
	if code, loc := undoPick(t, c, srv.URL, "small_changes", url.Values{"confirm": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("second pick: %d %s", code, loc)
	}
	saves := len(hl.savesMade())
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther {
		t.Fatalf("stale undo: %d %s", code, loc)
	}
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, html.EscapeString(undoStale)) || len(hl.savesMade()) != saves {
		t.Fatalf("stale undo not refused (%d saves):\n%s", len(hl.savesMade())-saves, page)
	}
}

// Rules carrying the repository's own file rules can't be restored
// (mergeCarriesOwn): no Undo link, and the line says why in plain words.
func TestSavedLineRefusedRestoreHasNoUndo(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	if code, loc := undoPick(t, c, srv.URL, "people_approve", nil); code != http.StatusSeeOther {
		t.Fatalf("pick: %d %s", code, loc)
	}
	hl.hmu.Lock()
	hl.hist[levels.Merge][0].ValueBefore = mergerule.Policy{Reviewers: []string{"octo"}}
	hl.hmu.Unlock()
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge")
	if !strings.Contains(page, "Saved: Careful → Only people approve") || undoFields(page) != nil ||
		!strings.Contains(page, "Undo isn&#39;t available here: these rules include this repository&#39;s own file rules. Change them on the page Folders with their own rule.") {
		t.Fatalf("refused restore:\n%s", page)
	}
}

// Without a settings history the Saved line has no Undo and no reason.
func TestSavedLineWithoutHistory(t *testing.T) {
	t.Parallel()

	srv, app, _, _, c := undoSite(t)
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge")
	if !strings.Contains(page, "Saved: Careful → Only people approve") || undoFields(page) != nil || strings.Contains(page, "Undo isn") {
		t.Fatalf("no history:\n%s", page)
	}
}

// With no settings history, a Save in More settings still says what changed,
// with no Undo and no reason line.
func TestSavedLineWithoutHistoryMoreSettings(t *testing.T) {
	t.Parallel()

	srv, app, _, _, c := undoSite(t)
	_, body := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	v := pageForm(t, body)
	v.Set("repo", "acme/app")
	v.Set("action", saveAllAction)
	v.Set("claim_minutes", "90")
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/settings", v)
	if code != http.StatusSeeOther || !strings.Contains(loc, "changed=claim_minutes") {
		t.Fatalf("save: %d %s", code, loc)
	}
	_, page := get(t, c, srv.URL+loc)
	if !strings.Contains(page, " → 90") || !strings.Contains(page, "Saved: Take a task back after: ") || undoFields(page) != nil || strings.Contains(page, "Undo isn") {
		t.Fatalf("no line:\n%s", page)
	}
}

// Without settings history the Saved line never shows text from the link:
// the value now is read from the saved settings, and ?was= only counts as a
// value the setting can have, said in Mergepace's own words.
func TestSavedLineWithoutHistoryIgnoresLinkText(t *testing.T) {
	t.Parallel()

	srv, app, _, _, c := undoSite(t)
	app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return nil })
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.ClaimMinutes, st.Label = 90, "ready" }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ query, want string }{
		{"changed=claim_minutes&was=60&now=" + url.QueryEscape("90. Sign in at evil.example"), "Saved: Take a task back after: 60 → 90<"},
		{"changed=claim_minutes&was=" + url.QueryEscape("60. Sign in at evil.example"), "Saved: Take a task back after: 90<"},
		{"changed=claim_minutes&was=100000", "Saved: Take a task back after: 90<"},
		{"changed=label&was=" + url.QueryEscape("Sign in at evil.example"), "Saved: Task label: ready<"},
		{"changed=merge&was=" + url.QueryEscape("Sign in at evil.example"), "Saved: "},
	} {
		_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=all&"+tc.query)
		if strings.Contains(page, "evil.example") || strings.Contains(page, "100000") || !strings.Contains(page, tc.want) || undoFields(page) != nil {
			t.Fatalf("%s:\n%s", tc.query, page)
		}
	}
}

// The earlier value travels in a link only as a value its setting can have,
// and reads back in words; free text never travels.
func TestWasLink(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		setting levels.Setting
		v       any
		link    string
		words   string
	}{
		{levels.ClaimMinutes, 60, "60", "60"},
		{levels.Agents, levels.AgentRange{Fewest: 1, Most: 3}, "1-3", "1 to 3"},
		{levels.Planner, "questions", "questions", "questions"},
		{levels.Label, "agent-ready", "", ""},
		{levels.Instructions, "do this", "", ""},
		{levels.Planner, "Sign in", "", ""},
		{levels.ClaimMinutes, 0, "", ""},
	} {
		link, ok := wasToLink(tc.setting, tc.v)
		if link != tc.link || ok != (tc.link != "") {
			t.Fatalf("%s %v: link %q %v, want %q", tc.setting, tc.v, link, ok, tc.link)
		}
		if tc.link == "" {
			continue
		}
		if words, ok := wasFromLink(tc.setting, link); !ok || words != tc.words {
			t.Fatalf("%s %q: words %q %v, want %q", tc.setting, link, words, ok, tc.words)
		}
	}
	for _, raw := range []string{"", "own ", "Sign in", "1-", "-1-3"} {
		if _, ok := wasFromLink(levels.Agents, raw); ok {
			t.Fatalf("agents %q read", raw)
		}
	}
	if w, ok := wasFromLink(levels.Merge, answerOwn); !ok || w != "Your own rules" {
		t.Fatalf("merge own: %q %v", w, ok)
	}
	if _, ok := wasFromLink(levels.Label, "ready"); ok {
		t.Fatal("free text read from a link")
	}
}

// A read-only person gets no Undo, and the server refuses their undo.
func TestSavedLineReadOnly(t *testing.T) {
	t.Parallel()

	srv, _, h, hl, c := undoSite(t)
	hl.fakeLevels.set(&hl.fakeLevels.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsNever})
	hl.hist[levels.Merge] = []store.HistoryEntry{{Version: 2, LockBefore: levels.Open}}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge")
	if !strings.Contains(page, "Saved: Careful → Only people approve") || undoFields(page) != nil {
		t.Fatalf("read-only person:\n%s", page)
	}
	saves := len(hl.savesMade())
	code, _ := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", url.Values{"setting": {"merge"}, "v": {"2"}, "confirm": {"1"}})
	if code != http.StatusForbidden || len(hl.savesMade()) != saves {
		t.Fatalf("undo without admin: %d, %d saves", code, len(hl.savesMade())-saves)
	}
}

// One Save in More settings that changes one field says the field with its
// old and new value, and Undo puts the old one back; changing several says
// "Saved: 2 changes" with no Undo.
func TestSavedLineAfterMoreSettings(t *testing.T) {
	t.Parallel()

	srv, _, _, hl, c := undoSite(t)
	_, body := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	v := pageForm(t, body)
	v.Set("repo", "acme/app")
	v.Set("action", saveAllAction)
	v.Set("claim_minutes", "90")
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/settings", v)
	if code != http.StatusSeeOther || !strings.Contains(loc, "saved=all&changed=claim_minutes") {
		t.Fatalf("save: %d %s", code, loc)
	}
	_, page := get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: Take a task back after: ") || !strings.Contains(page, " → 90") || strings.Contains(page, "level above") {
		t.Fatalf("no line:\n%s", page)
	}
	f := undoFields(page)
	if f.Get("setting") != "claim_minutes" {
		t.Fatalf("Undo form: %v\n%s", f, page)
	}
	// Back to the server's 120 minutes: a quiet agent keeps its task
	// longer, looser, so it asks first with a normal save's line (#4516).
	code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", f)
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo=claim_minutes") || !hl.fakeLevels.repo.Level.Settings[levels.ClaimMinutes].IsSet() {
		t.Fatalf("undo: %d %s", code, loc)
	}
	_, page = get(t, c, srv.URL+loc)
	use := undoFields(page)
	if !strings.Contains(page, "Looser: a quiet agent keeps its task") || len(use.Get("confirm")) != 64 {
		t.Fatalf("no question:\n%s", page)
	}
	if code, loc = undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || !strings.Contains(loc, "saved=undo") {
		t.Fatalf("use it: %d %s", code, loc)
	}
	if hl.fakeLevels.repo.Level.Settings[levels.ClaimMinutes].IsSet() {
		t.Errorf("claim minutes not put back: %+v", hl.fakeLevels.repo.Level.Settings[levels.ClaimMinutes])
	}
	// Two fields in one Save.
	_, body = get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	v = pageForm(t, body)
	v.Set("repo", "acme/app")
	v.Set("action", saveAllAction)
	v.Set("claim_minutes", "75")
	v.Set("label", "go")
	code, loc = undoPost(t, c, srv.URL, "/r/acme/app/settings", v)
	if code != http.StatusSeeOther || !strings.Contains(loc, "changed=claim_minutes,label") {
		t.Fatalf("save two: %d %s", code, loc)
	}
	_, page = get(t, c, srv.URL+loc)
	if !strings.Contains(page, "Saved: 2 changes") || undoFields(page) != nil {
		t.Fatalf("two changes:\n%s", page)
	}
}

// normalSaveLooser is the "Looser:" lines a normal save at the repository's
// level (the settings API's PUT or DELETE, changeLevel) shows for change.
func normalSaveLooser(t *testing.T, app *Server, change store.Change) []string {
	t.Helper()
	ctx := context.Background()
	c := app.undoCall(ctx, httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app")
	d, ok := levels.Lookup(change.Setting)
	if c == nil || !ok {
		t.Fatalf("no level for %s", change.Setting)
	}
	ck, p := app.checkLevelChange(ctx, c, d, change)
	if p != nil {
		t.Fatalf("normal save of %s: %s", change.Setting, p.detail)
	}
	return ck.allLooser()
}

// assertAsksOnce checks that page asks with exactly lines, each shown once,
// and that "Use it" confirms exactly them.
func assertAsksOnce(t *testing.T, page string, lines []string) url.Values {
	t.Helper()
	if len(lines) == 0 {
		t.Fatal("a normal save shows no Looser: lines")
	}
	for _, l := range lines {
		if n := strings.Count(page, html.EscapeString(l)); n != 1 {
			t.Fatalf("line %q shown %d times:\n%s", l, n, page)
		}
	}
	use := undoFields(page)
	if use.Get("confirm") != undoKey(lines) {
		t.Fatalf("Use it confirms other lines than %q: %v", lines, use)
	}
	return use
}

// An undo that loosens a setting asks with the "Looser:" lines a normal
// save of that value shows, each once, and the saved history row keeps the
// same lines (#4516).
func TestUndoLooserSameAsNormalSave(t *testing.T) {
	t.Parallel()

	srv, app, hl, c, loc := undoPerHourSiteApp(t)
	want := normalSaveLooser(t, app, store.Change{Setting: levels.MaxPerHour, Op: store.UseParent, Version: hl.fakeLevels.repo.Version(levels.MaxPerHour)})
	if !slices.Equal(want, []string{undoPerHourLine}) {
		t.Fatalf("normal save's lines %q", want)
	}
	_, page := get(t, c, srv.URL+loc)
	use := assertAsksOnce(t, page, want)
	if strings.Contains(page, "goes back to") {
		t.Fatalf("the undo's own wording shown too:\n%s", page)
	}
	if code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || !strings.Contains(loc, "saved=undo") {
		t.Fatalf("use it: %d %s", code, loc)
	}
	saves := hl.savesMade()
	sum := saves[len(saves)-1].changes[0].Summary
	for _, l := range want {
		if strings.Count(sum, l) != 1 {
			t.Errorf("history row %q doesn't keep %q once", sum, l)
		}
	}
	hist, _ := hl.History(context.Background(), levelsRepo, levels.MaxPerHour)
	if len(hist) == 0 || hist[0].Summary != sum {
		t.Errorf("history: %+v, want summary %q", hist, sum)
	}
}

// An undo of the merge rules that loosens them lists every line a normal
// save of the same rules shows, each once, and "Use it" saves them with
// those lines (#4516).
func TestUndoMergeLooserSameAsNormalSave(t *testing.T) {
	t.Parallel()

	srv, app, _, hl, c := undoSite(t)
	if code, loc := undoPick(t, c, srv.URL, "people_approve", nil); code != http.StatusSeeOther {
		t.Fatalf("pick: %d %s", code, loc)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?saved=answer&from=only_docs&to=people_approve&changed=merge")
	code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", undoFields(page))
	if code != http.StatusSeeOther || !strings.Contains(loc, "?undo=merge") {
		t.Fatalf("undo: %d %s", code, loc)
	}
	want := normalSaveLooser(t, app, store.Change{Setting: levels.Merge, Op: store.UseParent, Version: hl.fakeLevels.repo.Version(levels.Merge)})
	_, page = get(t, c, srv.URL+loc)
	use := assertAsksOnce(t, page, want)
	if code, _ := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", use); code != http.StatusSeeOther || hl.fakeLevels.repo.Level.Settings[levels.Merge].IsSet() {
		t.Fatalf("use it: %d", code)
	}
	saves := hl.savesMade()
	sum := saves[len(saves)-1].changes[0].Summary
	for _, l := range want {
		if strings.Count(sum, l) != 1 {
			t.Errorf("history row %q doesn't keep %q once", sum, l)
		}
	}
}

// undoFailClosed adds a line whenever an undo may be looser and the checked
// change's own lines don't say so, and never one they say already.
func TestUndoFailClosed(t *testing.T) {
	t.Parallel()

	merge, _ := levels.Lookup(levels.Merge)
	perHour, _ := levels.Lookup(levels.MaxPerHour)
	strict, loose := levelsNever, levelsReviewer
	if strict.Validate() != nil || loose.Validate() != nil {
		t.Fatal("test policies don't validate")
	}
	var looseLines []string
	for _, ch := range mergerule.ChangesLines(strict, loose) {
		if ch.Kind == mergerule.ChangeLooser {
			looseLines = append(looseLines, ch.Text)
		}
	}
	if len(looseLines) == 0 {
		t.Fatal("test policies: loose isn't looser")
	}
	have := []string{"Looser: something the normal save said."}
	for _, tc := range []struct {
		name    string
		d       levels.Def
		have    []string
		cur, to any
		unread  bool
		want    []string
	}{
		{"can't be read", perHour, nil, 2, 5, true, []string{inForceLooserText}},
		{"can't be read, said already", perHour, []string{inForceLooserText}, 2, 5, true, nil},
		{"merge rules not rules", merge, have, "x", loose, false, []string{undoCantCompareText}},
		{"merge rules that don't validate", merge, have, strict, mergerule.Policy{Rules: []mergerule.Rule{{Name: "x"}}}, false, []string{undoCantCompareText}},
		{"merge rules, said already", merge, have, strict, loose, false, nil},
		{"merge rules looser, nothing said", merge, nil, strict, loose, false, looseLines},
		{"merge rules stricter", merge, nil, loose, strict, false, nil},
		{"setting looser, nothing said", perHour, nil, 2, 5, false, []string{"Looser: Merges per hour goes back to 5 (now 2)."}},
		{"setting looser, said already", perHour, have, 2, 5, false, nil},
		{"setting stricter", perHour, nil, 5, 2, false, nil},
	} {
		if got := undoFailClosed(tc.d, tc.have, tc.cur, tc.to, tc.unread); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Undo after "Try changes" takes back the ranges saved with it, and only
// those saved in the same save (#960).
func TestUndoAfterTryTakesBackTheRanges(t *testing.T) {
	t.Parallel()
	for name, sameSave := range map[string]bool{"saved together": true, "ranges saved earlier": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, _, _, hl, c := undoSite(t)
			ctx := context.Background()
			who := store.Who{Login: "alice", ID: "1"}
			ranges := config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 1, Most: 4}}
			if sameSave {
				if _, err := hl.Save(ctx, levelsRepo, who, []store.Change{
					{Setting: levels.SuggestionsApply, Op: store.SetValue, Value: "try"},
					{Setting: levels.SuggestionsRanges, Op: store.SetValue, Value: ranges},
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := hl.Save(ctx, levelsRepo, who, []store.Change{{Setting: levels.SuggestionsRanges, Op: store.SetValue, Value: ranges}}); err != nil {
					t.Fatal(err)
				}
				if _, err := hl.Save(ctx, levelsRepo, who, []store.Change{{Setting: levels.SuggestionsApply, Op: store.SetValue, Value: "try", Version: hl.repo.Version(levels.SuggestionsApply)}}); err != nil {
					t.Fatal(err)
				}
			}
			v := hl.repo.Version(levels.SuggestionsApply)
			code, loc := undoPost(t, c, srv.URL, "/r/acme/app/rules/undo", map[string][]string{"setting": {"suggestions.apply"}, "v": {strconv.FormatInt(v, 10)}})
			if code != 303 {
				t.Fatalf("undo: %d %s", code, loc)
			}
			_, hasApply := hl.repo.Level.Settings[levels.SuggestionsApply]
			_, hasRanges := hl.repo.Level.Settings[levels.SuggestionsRanges]
			if hasApply {
				t.Errorf("Apply suggestions wasn't taken back: %+v", hl.repo.Level.Settings)
			}
			if hasRanges == sameSave {
				t.Errorf("ranges kept = %v, want %v (saved together: %v)", hasRanges, !sameSave, sameSave)
			}
		})
	}
}
