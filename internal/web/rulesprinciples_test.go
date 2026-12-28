package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
)

// principlesSection is the panel an answer comes with, and the page after it.
func principlesSection(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `data-panel="`)
	if i < 0 {
		t.Fatalf("no panel:\n%s", page)
	}
	return page[i:]
}

var principlesVersionField = regexp.MustCompile(`name="v" value="([^"]*)"`)

// principlesPanel is a panel of Knowledge as htmx gets it.
func principlesPanel(t *testing.T, c *http.Client, site, id string) string {
	t.Helper()
	code, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("panel %s: %d\n%s", id, code, body)
	}
	return body
}

// principlesPost sends form without script, with the version Knowledge shows
// now (unless it sets one), and answers the status and the page.
func principlesPost(t *testing.T, c *http.Client, site string, form url.Values) (int, string) {
	t.Helper()
	if !form.Has("v") {
		// The ready-made sets' panel carries the version.
		form.Set("v", "x")
		if m := principlesVersionField.FindStringSubmatch(principlesPanel(t, c, site, "z_packs")); m != nil {
			form.Set("v", m[1])
		} else if m = principlesVersionField.FindStringSubmatch(principlesPanel(t, c, site, "r1.p1")); m != nil {
			form.Set("v", m[1])
		}
	}
	req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/rules/principles", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func ownPrinciples(t *testing.T, app *Server) []agentrules.Block {
	t.Helper()
	var out []agentrules.Block
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { out = append(out, st.AgentRules...) }); err != nil {
		t.Fatal(err)
	}
	return out
}

func newPrinciple(title string, extra url.Values) url.Values {
	f := url.Values{"action": {"save"}, "title": {title}, "text": {"Say what it means."}, "checked_by": {"rule"},
		"kind": {"code_without_tests"}, "when_fails": {"warn"}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

// A principle is added, shows its check and what happens in plain words,
// is saved with an id, and says what it did with an Undo; Undo removes it.
func TestPrinciplesAddAndUndo(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	code, body := principlesPost(t, c, srv.URL, newPrinciple("Tests with code", nil))
	sec := principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: “Tests with code” → added: checked by mergepace, only warn") ||
		!strings.Contains(sec, "Undo</button>") || !strings.Contains(sec, "Checked by Mergepace.") || !strings.Contains(sec, "Only warn") {
		t.Fatalf("add: %d\n%s", code, sec)
	}
	if got := ownPrinciples(t, app); len(got) != 1 || got[0].ID != "p1" || got[0].CheckedBy != agentrules.ByRule || got[0].Check == nil || got[0].Fails() != agentrules.Warn {
		t.Fatalf("saved: %+v", got)
	}
	// Undo is the form in the Saved line: it removes what was added, which
	// is looser (a Warn principle goes), so it asks first.
	m := regexp.MustCompile(`(?s)<form[^>]*>(.*?)Undo</button>`).FindStringSubmatch(sec)
	if m == nil || !strings.Contains(m[1], `value="remove"`) {
		t.Fatalf("undo form:\n%s", sec)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"p1"}})
	sec = principlesSection(t, body)
	if code != http.StatusConflict || !strings.Contains(sec, "Looser: repo:p1") || len(ownPrinciples(t, app)) != 1 {
		t.Fatalf("remove asks: %d\n%s", code, sec)
	}
	// The Undo asks "Undo it" or "Leave it", over the rule as it is saved,
	// and one yes takes it out.
	_, body = principlesPost(t, c, srv.URL, formFields(t, m[0], "Undo"))
	sec = principlesSection(t, body)
	if !strings.Contains(sec, ">Leave it</a>") || !strings.Contains(sec, `value="Tests with code"`) || len(ownPrinciples(t, app)) != 1 {
		t.Fatalf("undo asks:\n%s", sec)
	}
	if code, body = principlesPost(t, c, srv.URL, formFields(t, sec, "Undo it")); code != http.StatusOK || len(ownPrinciples(t, app)) != 0 {
		t.Fatalf("undo: %d\n%s", code, principlesSection(t, body))
	}
}

// A reviewer-checked principle needs no rule; an incomplete form saves
// nothing and marks its own fields.
func TestPrinciplesFieldProblems(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	code, body := principlesPost(t, c, srv.URL, newPrinciple("", url.Values{"text": {""}}))
	sec := principlesSection(t, body)
	if code != http.StatusUnprocessableEntity || !strings.Contains(sec, "Give it a short title.") || !strings.Contains(sec, "Say it in a sentence or two.") || len(ownPrinciples(t, app)) != 0 {
		t.Fatalf("empty: %d\n%s", code, sec)
	}
	code, body = principlesPost(t, c, srv.URL, newPrinciple("Small", url.Values{"kind": {"max_lines"}, "number": {"zero"}}))
	if sec = principlesSection(t, body); code != http.StatusUnprocessableEntity || !strings.Contains(sec, "Give the number") {
		t.Fatalf("number: %d\n%s", code, sec)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"save"}, "title": {"Clean code"}, "text": {"No dead code."}, "checked_by": {"reviewer"}})
	if sec = principlesSection(t, body); code != http.StatusOK || !strings.Contains(sec, "added: checked by a reviewer, only warn") {
		t.Fatalf("reviewer: %d\n%s", code, sec)
	}
	if got := ownPrinciples(t, app); len(got) != 1 || got[0].Check != nil || got[0].Fails() != agentrules.Warn {
		t.Fatalf("saved: %+v", got)
	}
}

// A stricter edit saves at once; an edit that lets more through asks first,
// listing what gets looser, and saves only when sent back.
func TestPrinciplesEditLooserAsks(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	if code, body := principlesPost(t, c, srv.URL, newPrinciple("Small PRs", url.Values{"kind": {"max_lines"}, "number": {"400"}})); code != http.StatusOK {
		t.Fatalf("add: %d\n%s", code, body)
	}
	if code, body := principlesPost(t, c, srv.URL, newPrinciple("Small PRs", url.Values{"id": {"p1"}, "kind": {"max_lines"}, "number": {"200"}, "when_fails": {"send_back"}})); code != http.StatusOK {
		t.Fatalf("stricter: %d\n%s", code, body)
	}
	loose := newPrinciple("Small PRs", url.Values{"id": {"p1"}, "kind": {"max_lines"}, "number": {"900"}, "when_fails": {"warn"}})
	code, body := principlesPost(t, c, srv.URL, loose)
	sec := principlesSection(t, body)
	if code != http.StatusConflict || !strings.Contains(sec, "ui-looser") || !strings.Contains(sec, "Looser: repo:p1") {
		t.Fatalf("ask: %d\n%s", code, sec)
	}
	if got := ownPrinciples(t, app); got[0].Fails() != agentrules.SendBack || got[0].Check.Max != 200 {
		t.Fatalf("saved before asking: %+v", got)
	}
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	if confirm == nil {
		t.Fatalf("no confirm:\n%s", sec)
	}
	loose.Set("confirm", html2text(confirm[1]))
	if code, body = principlesPost(t, c, srv.URL, loose); code != http.StatusOK || !strings.Contains(principlesSection(t, body), "Saved: “Small PRs”:") {
		t.Fatalf("use it: %d\n%s", code, principlesSection(t, body))
	}
	if got := ownPrinciples(t, app); got[0].Fails() != agentrules.Warn || got[0].Check.Max != 900 || got[0].ID != "p1" {
		t.Fatalf("after: %+v", got)
	}
}

func html2text(s string) string {
	return strings.NewReplacer("&#39;", "'", "&#34;", `"`, "&amp;", "&", "&lt;", "<", "&gt;", ">").Replace(s)
}

// Remove asks (it is looser), then removes; a version that is out of date
// saves nothing.
func TestPrinciplesRemoveAndStale(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	principlesPost(t, c, srv.URL, newPrinciple("Tests with code", nil))
	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"p1"}, "v": {"old"}})
	if sec := principlesSection(t, body); code != http.StatusConflict || !strings.Contains(sec, panelStale) || len(ownPrinciples(t, app)) != 1 {
		t.Fatalf("stale: %d\n%s", code, sec)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"p1"}})
	sec := principlesSection(t, body)
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	if code != http.StatusConflict || confirm == nil {
		t.Fatalf("ask: %d\n%s", code, sec)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"p1"}, "confirm": {html2text(confirm[1])}})
	if sec = principlesSection(t, body); code != http.StatusOK || !strings.Contains(sec, "Saved: “Tests with code” → removed") || len(ownPrinciples(t, app)) != 0 {
		t.Fatalf("remove: %d\n%s", code, sec)
	}
}

// Someone who may not change rules sees the list read only and can't save.
func TestPrinciplesReadOnly(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Tests with code", Text: "Say what it means.",
			Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}}}
	}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	sec := principlesPanel(t, c, srv.URL, "r1.p1")
	if !strings.Contains(sec, "Tests with code") || !strings.Contains(sec, "Say what it means.") || strings.Contains(sec, "Remove") || strings.Contains(sec, "<form") ||
		!strings.Contains(sec, "Only the repository's admins can change them.") {
		t.Fatalf("not read only:\n%s", sec)
	}
	code, _ := principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"p1"}, "v": {"x"}})
	if code != http.StatusForbidden || len(ownPrinciples(t, app)) != 1 {
		t.Fatalf("saved by a writer: %d", code)
	}
}

// A principle from the server can't be edited or removed here, only made
// stricter; a weaker value is refused, and "As set by" takes the override
// off (looser: asks).
func TestPrinciplesInheritedOnlyStricter(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	app.Settings.Base.AgentRules = append(slices.Clone(app.Settings.Base.AgentRules), agentrules.Block{Title: "No secrets", Text: "Never.",
		Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn}})
	sec := principlesPanel(t, c, srv.URL, "r1.server:p1")
	if !strings.Contains(sec, "No secrets") || !strings.Contains(sec, "From this server.") || strings.Contains(sec, `name="title"`) || strings.Contains(sec, "Remove") ||
		!strings.Contains(sec, `name="when_fails" value="send_back"`) || strings.Contains(sec, `value="advise"`) || strings.Contains(sec, `value="warn"`) {
		t.Fatalf("inherited:\n%s", sec)
	}
	if code, _ := principlesPost(t, c, srv.URL, url.Values{"action": {"remove"}, "id": {"server:p1"}}); code != http.StatusConflict && code != http.StatusUnprocessableEntity {
		t.Fatalf("removed an inherited one: %d", code)
	}
	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"server:p1"}, "when_fails": {"block_merge"}})
	sec = principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: “No secrets” → stop the merge") || !strings.Contains(sec, `value="block_merge" checked`) || !strings.Contains(sec, "Only warn") {
		t.Fatalf("stricter: %d\n%s", code, sec)
	}
	var overrides []agentrules.Override
	app.Settings.Update("acme/app", func(st *settings.Settings) { overrides = st.PrincipleOverrides })
	if len(overrides) != 1 || overrides[0].Principle != "server:p1" || overrides[0].WhenFails != agentrules.BlockMerge {
		t.Fatalf("override: %+v", overrides)
	}
	if code, _ = principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"server:p1"}, "when_fails": {"advise"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a weaker value: %d", code)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"server:p1"}, "when_fails": {""}})
	if sec = principlesSection(t, body); code != http.StatusConflict || !strings.Contains(sec, "Looser:") {
		t.Fatalf("taking it off asks: %d\n%s", code, sec)
	}
}

// Add from a pack: one click adds the pack's principles, each shown with
// what it checks; Security basics turns the risky-files rule on (a
// stricter change: no "Looser:"); a pack that doesn't fit is refused.
func TestPrinciplesPacks(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	sec := principlesPanel(t, c, srv.URL, "z_packs")
	for _, want := range []string{"Ready-made sets", "Security basics", "Small pull requests", "Tests with code", "Docs in step", "Clean code",
		"Keep passwords and keys out of the code", "A change that adds a password or a key can't merge."} {
		if !strings.Contains(sec, want) {
			t.Errorf("the pack list lacks %q", want)
		}
	}
	// Security basics: three lines, the risky-files merge rule on.
	app.Settings.Update("acme/app", func(st *settings.Settings) {
		m := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
		st.Merge = &m
	})
	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"security"}})
	if code != http.StatusOK || strings.Contains(body, "Looser:") || !strings.Contains(body, "Saved: added Security basics (3 rules).") {
		t.Fatalf("add Security basics: %d\n%s", code, principlesSection(t, body))
	}
	var st settings.Settings
	app.Settings.Update("acme/app", func(s *settings.Settings) { st = *s })
	if len(st.AgentRules) != 3 || st.AgentRules[0].Fails() != agentrules.BlockMerge {
		t.Fatalf("blocks: %+v", st.AgentRules)
	}
	if st.AgentRules[2].Fails() != agentrules.Advise {
		t.Errorf("outside calls is %s; it stays off until a folder is picked", st.AgentRules[2].Fails())
	}
	if st.Merge == nil || !hasRiskyRule(*st.Merge) {
		t.Fatalf("the risky-files rule is still off: %+v", st.Merge)
	}
	if lines := mergerule.ChangesLines(mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}, *st.Merge); slices.ContainsFunc(lines, func(l mergerule.Change) bool { return l.Kind == mergerule.ChangeLooser }) {
		t.Errorf("turning the rule on is looser: %v", lines)
	}
	// Added again: nothing changes.
	if code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"security"}}); code != http.StatusOK || !strings.Contains(body, "Added") {
		t.Fatalf("add again: %d", code)
	}
	if len(ownPrinciples(t, app)) != 3 {
		t.Fatal("a pack added twice")
	}
	// Small pull requests has three lines; with 8 of 10 blocks used there
	// is no room: refused with the usual words, nothing added.
	app.Settings.Update("acme/app", func(s *settings.Settings) {
		for len(s.AgentRules) < 8 {
			s.AgentRules = append(s.AgentRules, agentrules.Block{Title: "Rule " + strconv.Itoa(len(s.AgentRules)), Text: "x"})
		}
	})
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"small"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "the most is 10") || len(ownPrinciples(t, app)) != 8 {
		t.Fatalf("a pack that doesn't fit: %d, %d blocks\n%s", code, len(ownPrinciples(t, app)), principlesSection(t, body))
	}
	// An unknown pack is refused.
	if code, _ := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"nope"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown pack: %d", code)
	}
}

// A repository whose merge rules already hold risky files back keeps them
// as they are.
func TestWithRiskyRuleLeavesWhatIsOn(t *testing.T) {
	t.Parallel()
	on := mergerule.Default()
	if p, changed := withRiskyRule(on); changed || len(p.Rules) != len(on.Rules) {
		t.Fatalf("default rules changed: %+v", p)
	}
	off := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Tests", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	p, changed := withRiskyRule(off)
	if !changed || len(p.Rules) != 2 || p.Rules[0].Then.Kind != mergerule.Never || !hasRiskyRule(p) {
		t.Fatalf("the rule goes after the tests line: %+v", p.Rules)
	}
}

// With settings kept in levels, a pack saves too.
func TestPrinciplesPackWithLevels(t *testing.T) {
	t.Parallel()
	srv, _, _, hl, c := undoSite(t)
	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"tests"}})
	if code != http.StatusOK || !strings.Contains(body, "Saved: added Tests with code (1 rule).") {
		t.Fatalf("add Tests with code: %d\n%s", code, principlesSection(t, body))
	}
	_ = hl
}

// formFields are the hidden fields of the form in sec whose button says
// button.
func formFields(t *testing.T, sec, button string) url.Values {
	t.Helper()
	m := regexp.MustCompile(`(?s)<form[^>]*>((?:[^<]|<[^/]|</[^f])*?)` + regexp.QuoteMeta(button) + `</button>`).FindStringSubmatch(sec)
	if m == nil {
		t.Fatalf("no %q form:\n%s", button, sec)
	}
	out := url.Values{}
	for _, f := range regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)">`).FindAllStringSubmatch(m[1], -1) {
		out.Add(f[1], html2text(f[2]))
	}
	return out
}

// Adding a pack offers Undo, which takes out in one step the principles
// the pack added that nobody changed since (#3568), asking first as any
// looser change does; the risky-files merge rule stays on. Its own Undo
// adds the pack back.
func TestPrinciplesPackUndo(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.Settings.Update("acme/app", func(st *settings.Settings) {
		m := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
		st.Merge = &m
		st.AgentRules = []agentrules.Block{{Title: "Mine", Text: "Kept.", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer}}}
	})
	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"security"}})
	sec := principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: added Security basics (3 rules).") {
		t.Fatalf("add: %d\n%s", code, sec)
	}
	undo := formFields(t, sec, "Undo")
	if undo.Get("action") != "unpack" || undo.Get("pack") != "security" || len(strings.Fields(undo.Get("added"))) != 3 {
		t.Fatalf("undo form: %v", undo)
	}
	// One of them is changed meanwhile, and the page is out of date.
	app.Settings.Update("acme/app", func(st *settings.Settings) {
		for i := range st.AgentRules {
			if st.AgentRules[i].Title == "Outside calls in one place" {
				st.AgentRules[i].ExceptIn = []string{"internal/integration/**"}
			}
		}
	})
	code, body = principlesPost(t, c, srv.URL, undo)
	sec = principlesSection(t, body)
	if code != http.StatusConflict || !strings.Contains(sec, "ui-looser") || len(ownPrinciples(t, app)) != 4 {
		t.Fatalf("undo asks first (a Block merge principle goes): %d\n%s", code, sec)
	}
	use := formFields(t, sec, "Undo it")
	code, body = principlesPost(t, c, srv.URL, use)
	sec = principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: removed Security basics (2 rules). 1 rule was changed since, so it stays.") ||
		!strings.Contains(sec, "Risky files still need a reviewer agent") {
		t.Fatalf("undo: %d\n%s", code, sec)
	}
	var st settings.Settings
	app.Settings.Update("acme/app", func(s *settings.Settings) { st = *s })
	var titles []string
	for _, b := range st.AgentRules {
		titles = append(titles, b.Title)
	}
	if !slices.Equal(titles, []string{"Mine", "Outside calls in one place"}) {
		t.Fatalf("left: %v", titles)
	}
	if st.Merge == nil || !hasRiskyRule(*st.Merge) {
		t.Errorf("Undo turned the risky-files rule off: %+v", st.Merge)
	}
	// Nothing left to take out: nothing changes.
	if code, body = principlesPost(t, c, srv.URL, use); code != http.StatusOK || !strings.Contains(principlesSection(t, body), levelUnchanged) {
		t.Fatalf("again: %d\n%s", code, principlesSection(t, body))
	}
	// Undo's Undo adds the pack back.
	again := formFields(t, sec, "Undo")
	if again.Get("action") != "pack" || again.Get("pack") != "security" {
		t.Fatalf("undo of undo: %v", again)
	}
	again.Del("v")
	if code, body = principlesPost(t, c, srv.URL, again); code != http.StatusOK || len(ownPrinciples(t, app)) != 4 {
		t.Fatalf("added back: %d, %d blocks\n%s", code, len(ownPrinciples(t, app)), principlesSection(t, body))
	}
}

// A pack's Undo whose list isn't one, or names no known pack, saves
// nothing.
func TestPrinciplesPackUndoRefused(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	if code, _ := principlesPost(t, c, srv.URL, url.Values{"action": {"pack"}, "pack": {"small"}}); code != http.StatusOK {
		t.Fatalf("add: %d", code)
	}
	print := blockPrint(ownPrinciples(t, app)[0])
	for _, f := range []url.Values{
		{"action": {"unpack"}, "pack": {"small"}, "added": {""}},
		{"action": {"unpack"}, "pack": {"small"}, "added": {"not-hex"}},
		{"action": {"unpack"}, "pack": {"nope"}, "added": {print}},
	} {
		if code, _ := principlesPost(t, c, srv.URL, f); code != http.StatusUnprocessableEntity || len(ownPrinciples(t, app)) != 3 {
			t.Errorf("%v: %d, %d blocks", f, code, len(ownPrinciples(t, app)))
		}
	}
}

// Applies to and Except in offer the repository's top folders as choices,
// with typing folded under "Other folder"; ticking a folder saves the same
// value as typing it (#3568), and an edit that only reorders them keeps the
// order saved.
func TestPrinciplesFolderChoices(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.pickerHost = &pickerFake{head: "h1", paths: []string{"internal/integration/a.go", "docs/a.md", "cmd/x/main.go", "README.md"}}
	reset := func() {
		app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.AgentRules = []agentrules.Block{{Title: "Outside calls", Text: "One place.", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByRule,
				Check: &principles.Check{Kind: principles.AddsPattern, Pattern: "net/http"}, WhenFails: agentrules.Warn,
				AppliesTo: []string{"cmd/**", "internal/**"}, ExceptIn: []string{"vendor/x/**", "internal/**"}}}}
		})
	}
	reset()
	id := ownPrinciples(t, app)[0].ID
	// Only the file list Mergepace keeps is used; a page never reads one.
	if sec := principlesPanel(t, c, srv.URL, "check."+id); strings.Contains(sec, "_pick") {
		t.Fatalf("folders without a kept list:\n%s", sec)
	}
	app.topFolders(context.Background(), "acme/app")
	sec := principlesPanel(t, c, srv.URL, "check."+id)
	for _, want := range []string{
		`name="except_in_pick" value="internal/**" checked> internal/`,
		`name="except_in_pick" value="cmd/**"> cmd/`,
		`name="applies_to_pick" value="docs/**"> docs/`,
		"Another path, one a line",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("the form lacks %q:\n%s", want, sec)
		}
	}
	if !regexp.MustCompile(`name="except_in"[^>]*>vendor/x/\*\*</textarea>`).MatchString(sec) {
		t.Errorf("the typed rest isn't under Other folder:\n%s", sec)
	}
	save := func(extra url.Values) agentrules.Block {
		t.Helper()
		f := url.Values{"action": {"save"}, "id": {id}, "title": {"Outside calls"}, "text": {"One place."}, "checked_by": {"rule"},
			"kind": {"adds_pattern"}, "pattern": {"net/http"}, "when_fails": {"warn"}}
		for k, v := range extra {
			f[k] = v
		}
		if code, body := principlesPost(t, c, srv.URL, f); code != http.StatusOK {
			t.Fatalf("save %v: %d\n%s", extra, code, principlesSection(t, body))
		}
		return ownPrinciples(t, app)[0]
	}
	// Ticked as shown: nothing changes, the order saved stays.
	if b := save(url.Values{"applies_to_pick": {"internal/**", "cmd/**"}, "except_in_pick": {"internal/**"}, "except_in": {"vendor/x/**"}}); !slices.Equal(b.AppliesTo, []string{"cmd/**", "internal/**"}) || !slices.Equal(b.ExceptIn, []string{"vendor/x/**", "internal/**"}) {
		t.Fatalf("reordered: %v %v", b.AppliesTo, b.ExceptIn)
	}
	picked := save(url.Values{"applies_to_pick": {"internal/**", "cmd/**"}, "except_in_pick": {"internal/**"}})
	reset()
	typed := save(url.Values{"applies_to": {"cmd/**\ninternal/**"}, "except_in": {"internal/**"}})
	if !slices.Equal(picked.ExceptIn, []string{"internal/**"}) || !slices.Equal(picked.AppliesTo, typed.AppliesTo) || !slices.Equal(picked.ExceptIn, typed.ExceptIn) {
		t.Fatalf("picked %v %v, typed %v %v", picked.AppliesTo, picked.ExceptIn, typed.AppliesTo, typed.ExceptIn)
	}
}

// Without the repository's folders, the paths are typed as before.
func TestPrinciplesFolderChoicesUnread(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.pickerHost = &pickerFake{head: "h1", fail: true}
	principlesPost(t, c, srv.URL, newPrinciple("Tests with code", nil))
	sec := principlesPanel(t, c, srv.URL, "check.p1")
	if strings.Contains(sec, "_pick") || !strings.Contains(sec, "Looks only in these folders, one a line") {
		t.Fatalf("no folders, still choices:\n%s", sec)
	}
}

// #5021: a repository makes a principle from its organization or project
// stricter on Rules, as it does the server's: the Saved line names the
// principle and its new "when it fails", Undo puts the previous value back,
// and only stricter choices are offered at every level.
func TestPrinciplesStricterForOrganizationAndProject(t *testing.T) {
	t.Parallel()
	srv, app, _, hl, c := undoSite(t)
	app.Settings.Base.AgentRules = append(slices.Clone(app.Settings.Base.AgentRules), reviewerPrinciple("p1", "Server principle", agentrules.Warn))
	hl.set(&hl.org, levelsOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Org principle", agentrules.Warn)}})
	hl.setWorkspace(levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Project principle", agentrules.BlockMerge)}})
	app.LevelsChanged()
	app.keepRepoFacts("acme/app", false, 5) // still acme's, as saved for the levels

	page := knowledgeOf(t, c, srv.URL)
	for _, want := range []string{"Org principle", "From the workspace.", "Project principle", "From group " + levelsProject.Name + "."} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %q:\n%s", want, page)
		}
	}
	if sec := principlesPanel(t, c, srv.URL, "r1.org:p1"); !strings.Contains(sec, "As set by the workspace.") {
		t.Fatalf("the workspace's own answer isn't offered:\n%s", sec)
	}
	// Only stricter choices: the project's Block merge offers Send back alone.
	sel := principlesPanel(t, c, srv.URL, "r1.project:p1")
	if !strings.Contains(sel, "As set by group "+levelsProject.Name) || !strings.Contains(sel, `value="send_back"`) || strings.Contains(sel, `value="block_merge"`) || strings.Contains(sel, `value="warn"`) || strings.Contains(sel, `value="advise"`) {
		t.Fatalf("project choices:\n%s", sel)
	}

	code, body := principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"org:p1"}, "when_fails": {"block_merge"}})
	sec := principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: “Org principle” → stop the merge") || !strings.Contains(sec, `value="block_merge" checked`) {
		t.Fatalf("org stricter: %d\n%s", code, sec)
	}
	// A project principle that is not stricter than it already is is refused.
	if code, _ = principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"project:p1"}, "when_fails": {"warn"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a looser project value: %d", code)
	}
	if code, _ = principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"project:p9"}, "when_fails": {"send_back"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown principle: %d", code)
	}
	code, body = principlesPost(t, c, srv.URL, url.Values{"action": {"stricter"}, "id": {"project:p1"}, "when_fails": {"send_back"}})
	sec = principlesSection(t, body)
	if code != http.StatusOK || !strings.Contains(sec, "Saved: “Project principle” → send it back") {
		t.Fatalf("project stricter: %d\n%s", code, sec)
	}
	// Undo of the project's override puts the previous value back (none: as
	// set by the project, Block merge); it is looser, so it asks first.
	undo := formFields(t, sec, "Undo")
	if undo.Get("id") != "project:p1" || undo.Get("when_fails") != "" {
		t.Fatalf("undo fields: %v", undo)
	}
	undo.Set("v", principlesVersionField.FindStringSubmatch(sec)[1])
	code, body = principlesPost(t, c, srv.URL, undo)
	if sec = principlesSection(t, body); code != http.StatusConflict || !strings.Contains(sec, "Looser:") {
		t.Fatalf("undo asks: %d\n%s", code, sec)
	}
	use := formFields(t, sec, "Undo it")
	use.Set("v", principlesVersionField.FindStringSubmatch(sec)[1])
	if code, body = principlesPost(t, c, srv.URL, use); code != http.StatusOK || !strings.Contains(principlesSection(t, body), "Saved: “Project principle” → stop the merge") {
		t.Fatalf("undo: %d\n%s", code, principlesSection(t, body))
	}
	var overrides []agentrules.Override
	app.Settings.Update("acme/app", func(st *settings.Settings) { overrides = st.PrincipleOverrides })
	if len(overrides) != 1 || overrides[0] != (agentrules.Override{Principle: "org:p1", WhenFails: agentrules.BlockMerge}) {
		t.Fatalf("overrides after undo: %+v", overrides)
	}
}

// #5021: the organization's and project's principle text follows "Rules text
// on public repositories": a viewer without live write on a public
// repository sees only the server's principles (no title, text or "Make it
// stricter here" from above), and a writer, or anyone on a private
// repository, sees all of them.
func TestPrinciplesFromAboveOnlyToWhoMaySeeThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, perm string
		private    bool
		see        bool
	}{
		{"reader on a public repository", "read", false, false},
		{"writer on a public repository", "write", false, true},
		{"reader on a private repository", "read", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, hl, cl := undoSite(t)
			h.octo = c.perm
			app.Settings.Base.AgentRules = append(slices.Clone(app.Settings.Base.AgentRules), reviewerPrinciple("p1", "Server principle", agentrules.Warn))
			hl.set(&hl.org, levelsOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Org principle", agentrules.Warn)}})
			hl.setWorkspace(levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Project principle", agentrules.Warn)}})
			app.LevelsChanged()
			app.keepRepoFacts("acme/app", false, 5) // still acme's, as saved for the levels
			if c.private {
				app.queue().mu.Lock()
				if app.queue().visible == nil {
					app.queue().visible = map[string]repoVisibility{}
				}
				app.queue().visible["acme/app"] = repoVisibility{private: true, ownerID: 5, at: time.Now()}
				app.queue().mu.Unlock()
			}
			knowledgeOf(t, cl, srv.URL) // the person's access is known from here on
			sec := knowledgeOf(t, cl, srv.URL)
			if !strings.Contains(sec, "Server principle") {
				t.Fatalf("the server's principle is missing:\n%s", sec)
			}
			for _, w := range []string{"Org principle", "Project principle"} {
				if strings.Contains(sec, w) != c.see {
					t.Fatalf("%q shown: want %v:\n%s", w, c.see, sec)
				}
			}
			if !c.see && strings.Contains(sec, "org:p1") {
				t.Fatalf("an id from above is on the page:\n%s", sec)
			}
			if !c.see {
				if code, _ := principlesPost(t, cl, srv.URL, url.Values{"action": {"stricter"}, "id": {"org:p1"}, "when_fails": {"block_merge"}}); code == http.StatusOK {
					t.Fatalf("an organization principle was changed by someone who can't see it")
				}
			}
		})
	}
}

// #5043: a principle from an organization or project with no name reads
// "the workspace" or "your project" on Rules, not the bare level word;
// one with a name still reads the name.
func TestRuleLevelWordsWithoutName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    agentrules.From
		want string
	}{
		{"organization without a name", agentrules.From{Level: agentrules.LevelOrganization}, "the workspace"},
		{"organization with a name", agentrules.From{Level: agentrules.LevelOrganization, Name: "acme"}, "the workspace"},
		{"group without a name", agentrules.From{Level: agentrules.LevelProject}, "your group"},
		{"group with a name", agentrules.From{Level: agentrules.LevelProject, Name: "Mobile app"}, "group Mobile app"},
	} {
		if got := ruleLevelWords(tc.f); got != tc.want {
			t.Errorf("%s: ruleLevelWords = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// #1028: a viewer who may see the principles anyway doesn't wait for the
// repository's visibility, a read of the code host.
func TestPrinciplesAboveAsksVisibilityOnlyWhenItDecides(t *testing.T) {
	t.Parallel()
	_, app, _, _, _ := undoSite(t)
	app.Auth = nil // everyone who reaches the page may see them
	app.principlesAbove(httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil), "acme/app", true)
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if v, asked := q.visible["acme/app"]; asked {
		t.Fatalf("the visibility was read: %+v", v)
	}
}
