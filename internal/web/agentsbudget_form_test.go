package web

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// ---- The usage budget form (#3139) ----

// savedBudgets is the usage_budgets the repository's level holds now.
func savedBudgets(fl *fakeLevels) (settings.Budgets, bool) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	if fl.repo == nil {
		return nil, false
	}
	e, ok := fl.repo.Level.Settings[levels.UsageBudgets]
	bs, _ := e.Value.(settings.Budgets)
	return bs, ok
}

func budgetForm(amount, each, v string) url.Values {
	return url.Values{"act": {"save"}, "amount": {amount}, "each": {each}, "v": {v}}
}

// The form sets a first budget: nothing gets looser, so it saves at once
// and says "Saved: … → …" with Undo; the summary shows the value; no
// separate Budget card is left.
func TestBudgetFormSetsAFirstBudget(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	body := e.page()
	if !strings.Contains(body, "Usage budget: none. Set one") {
		t.Errorf("summary of no budget:\n%s", budgetSection(t, body))
	}
	if strings.Contains(body, "Change budgets") || strings.Contains(body, "No usage budget") {
		t.Error("the old Budget card's words are still on the page")
	}
	code, card := e.postHX(budgetForm("2M", "week", e.version()))
	if code != http.StatusOK {
		t.Fatalf("answer %d:\n%s", code, card)
	}
	got, ok := savedBudgets(e.fl)
	if !ok || len(got) != 1 || got[0].Amount != 2_000_000 || got[0].Window != settings.WindowFixed || got[0].Every != settings.EveryWeek || got[0].Day != "mon" {
		t.Fatalf("saved %+v", got)
	}
	inOrder(t, card, `id="how-much"`, "Usage budget: 2M tokens a week · hold new starts", "Saved:", "Usage budget none → 2M tokens a week", ">Undo</button>")
	if page := e.page(); !strings.Contains(page, "Usage budget: 2M tokens a week · hold new starts") {
		t.Errorf("page after the save:\n%s", budgetSection(t, page))
	}
	// Typed any way people write a number.
	for in, want := range map[string]int64{"500k": 500_000, "1.5M": 1_500_000, "2,500,000": 2_500_000, "3m tokens": 3_000_000} {
		if got, ok := parseBudgetAmount(in); !ok || got != want {
			t.Errorf("parseBudgetAmount(%q) = %d, %v, want %d", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "lots", "-1", "0", "500", "9999B"} {
		if bad == "500" {
			continue // a number below the least is the checks' to refuse, see below
		}
		if _, ok := parseBudgetAmount(bad); ok {
			t.Errorf("parseBudgetAmount(%q) worked", bad)
		}
	}
	// Under the least a budget may be: refused with what to do next, nothing saved.
	before := len(e.fl.savesMade())
	_, card = e.postHX(budgetForm("500", "week", e.version()))
	if !strings.Contains(card, "A usage budget must be from 1000 to") || !strings.Contains(card, "Nothing was saved") || len(e.fl.savesMade()) != before {
		t.Errorf("a budget under the least:\n%s", card)
	}
}

// A lower budget saves at once with Undo; Undo goes back through the same
// path, so it asks "Looser:" first and saves only on the yes button.
func TestBudgetFormLowerSavesAndUndoAsks(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	_, card := e.postHX(budgetForm("3M", "week", e.version()))
	inOrder(t, card, "Saved:", "Usage budget 5M tokens a week → 3M tokens a week", ">Undo</button>")
	if got, _ := savedBudgets(e.fl); got[0].Amount != 3_000_000 || got[0].At != "00:00" {
		t.Fatalf("saved %+v", got)
	}
	m := regexp.MustCompile(`name="v" value="(\d+)">\s*<input type="hidden" name="act" value="save"><input type="hidden" name="amount" value="5000000"><input type="hidden" name="each" value="week">`).FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("Undo doesn't send the budget back:\n%s", card)
	}
	saves := len(e.fl.savesMade())
	_, ask := e.postHX(budgetForm("5000000", "week", m[1]))
	if !strings.Contains(ask, "Looser:") || !strings.Contains(ask, ">Allow more</button>") || !strings.Contains(ask, "Keep 3M tokens a week") || len(e.fl.savesMade()) != saves {
		t.Fatalf("Undo of a lower budget didn't ask first:\n%s", ask)
	}
	key := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(ask)
	v := budgetForm("5000000", "week", m[1])
	v.Set("confirm", key[1])
	_, done := e.postHX(v)
	if got, _ := savedBudgets(e.fl); got[0].Amount != 5_000_000 || !strings.Contains(done, "Usage budget 3M tokens a week → 5M tokens a week") {
		t.Errorf("after the yes button: %+v\n%s", got, done)
	}
}

// A bigger budget, and Remove, ask with "Looser:" and save nothing until
// the yes button; the page shows the same lines as the settings API's answer.
func TestBudgetFormLooserAsksFirst(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	saves := len(e.fl.savesMade())
	_, ask := e.postHX(budgetForm("9M", "week", e.version()))
	if !strings.Contains(ask, "Looser:") || !strings.Contains(ask, ">Allow more</button>") || !strings.Contains(ask, "Keep 5M tokens a week") {
		t.Fatalf("a bigger budget:\n%s", ask)
	}
	if got, _ := savedBudgets(e.fl); got[0].Amount != 5_000_000 || len(e.fl.savesMade()) != saves {
		t.Fatalf("saved before the yes button: %+v", got)
	}
	// The question's lines are the API's own: one function checks both.
	d, _ := levels.Lookup(levels.UsageBudgets)
	c := e.app.undoCall(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/app")
	ck, p := e.app.checkLevelChange(context.Background(), c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: weekly(9_000_000), Version: c.own.Version(d.Setting)})
	if p != nil || len(ck.allLooser()) == 0 {
		t.Fatalf("the shared check: %v %v", p, ck)
	}
	for _, l := range ck.allLooser() {
		if !strings.Contains(ask, template.HTMLEscapeString(l)) {
			t.Errorf("the page's question lacks the API's line %q:\n%s", l, ask)
		}
	}
	key := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(ask)
	v := budgetForm("9M", "week", e.version())
	v.Set("confirm", key[1])
	if _, done := e.postHX(v); !strings.Contains(done, "Usage budget 5M tokens a week → 9M tokens a week") {
		t.Errorf("after the yes button:\n%s", done)
	}
	if got, _ := savedBudgets(e.fl); got[0].Amount != 9_000_000 {
		t.Errorf("saved %+v", got)
	}

	// Remove asks too, and saves only on the yes button.
	saves = len(e.fl.savesMade())
	rm := url.Values{"act": {"remove"}, "v": {e.version()}}
	_, ask = e.postHX(rm)
	if !strings.Contains(ask, "Looser:") || len(e.fl.savesMade()) != saves {
		t.Fatalf("Remove didn't ask first:\n%s", ask)
	}
	key = regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(ask)
	rm.Set("confirm", key[1])
	if _, done := e.postHX(rm); !strings.Contains(done, "Usage budget 9M tokens a week → none") {
		t.Errorf("after the yes button:\n%s", done)
	}
	if _, has := savedBudgets(e.fl); has {
		t.Error("the repository's budget is still set after Remove")
	}
	// A key for other lines doesn't confirm: the question asks again.
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(1_000_000)})
	v = budgetForm("4M", "week", e.version())
	v.Set("confirm", "0000")
	if _, again := e.postHX(v); !strings.Contains(again, ">Allow more</button>") {
		t.Errorf("a wrong key saved:\n%s", again)
	}
	if got, _ := savedBudgets(e.fl); got[0].Amount != 1_000_000 {
		t.Errorf("a wrong key saved %+v", got)
	}
}

// A form whose version is out of date saves nothing and says so.
func TestBudgetFormStaleSavesNothing(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	v := e.version()
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(4_000_000)}) // changed meanwhile
	saves := len(e.fl.savesMade())
	_, card := e.postHX(budgetForm("1M", "week", v))
	if !strings.Contains(card, "Nothing was saved: the budget changed while you were looking") || len(e.fl.savesMade()) != saves {
		t.Errorf("stale form:\n%s", card)
	}
	if got, _ := savedBudgets(e.fl); got[0].Amount != 4_000_000 {
		t.Errorf("saved %+v", got)
	}
}

// A lock from above is shown and refuses the post, in the API's words; so
// does "only stricter" for a looser budget.
func TestBudgetFormLocks(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(9_000_000), Lock: levels.Locked})
	body := e.page()
	if !strings.Contains(body, "Set by the workspace") || !strings.Contains(body, `href="/w/acme/defaults"`) || strings.Contains(body, `class="usage-budget-form"`) {
		t.Errorf("a locked budget:\n%s", budgetSection(t, body))
	}
	_, card := e.postHX(budgetForm("1M", "week", "0"))
	if !strings.Contains(card, "locked by the workspace") || len(e.fl.savesMade()) != 0 {
		t.Errorf("a post under a lock:\n%s", card)
	}
}

// Only admins see the form, and the handler refuses anyone else.
func TestBudgetFormAdminsOnly(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "write", &budgetDB{})
	body := e.page()
	if strings.Contains(body, `class="usage-budget-form"`) || !strings.Contains(body, "Usage budget: none") || strings.Contains(body, "Set one") {
		t.Errorf("a person with write access sees the form:\n%s", budgetSection(t, body))
	}
	_, card := e.postHX(budgetForm("2M", "week", "0"))
	if !strings.Contains(card, "Only the repository&#39;s admins can change the usage budget") || len(e.fl.savesMade()) != 0 {
		t.Errorf("a post by a person who isn't an admin:\n%s", card)
	}
	// No script: the same refusal on the page.
	req, _ := http.NewRequest(http.MethodPost, e.site.URL+"/r/acme/app/agents/budget", strings.NewReader(budgetForm("2M", "week", "0").Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.site.URL)
	resp, err := e.browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || len(e.fl.savesMade()) != 0 {
		t.Errorf("without script: %d", resp.StatusCode)
	}
	// And a post from another site (no Origin of ours) is refused: CSRF.
	req, _ = http.NewRequest(http.MethodPost, e.site.URL+"/r/acme/app/agents/budget", strings.NewReader(budgetForm("2M", "week", "0").Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = e.browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 || len(e.fl.savesMade()) != 0 {
		t.Errorf("a post from another site: %d", resp.StatusCode)
	}
}

// Budgets from other levels, and this repository's others, are listed
// under Budgets from elsewhere with where they come from; one the form can't show
// is left to the API.
func TestBudgetFormMoreBudgets(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(9_000_000)})
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	body := e.page()
	inOrder(t, body, `id="budget"`, "Usage budget: 5M tokens a week · hold new starts", "<summary>Budgets from elsewhere</summary>", "Workspace acme has a weekly budget")
	// Saving the repository's budget keeps its other budgets as they are.
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: append(weekly(5_000_000), settings.Budget{Amount: 100_000, Window: settings.WindowRolling, Hours: 5})})
	e.postHX(budgetForm("4M", "week", e.version()))
	got, _ := savedBudgets(e.fl)
	if len(got) != 2 || got[0].Amount != 4_000_000 || got[1].Window != settings.WindowRolling || got[1].Hours != 5 {
		t.Errorf("saved %+v", got)
	}
	// A first budget with a rolling window can't be shown: no form.
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 100_000, Window: settings.WindowRolling, Hours: 5}}})
	body = e.page()
	if strings.Contains(body, `class="usage-budget-form"`) || !strings.Contains(body, "can&#39;t be changed here") {
		t.Errorf("a rolling budget:\n%s", budgetSection(t, body))
	}
}

// The starting points come from the last 7 days' usage, with the coverage;
// with under a week of numbers only the typed number is offered. A pick
// fills the form in and saves nothing.
func TestBudgetFormPicks(t *testing.T) {
	t.Parallel()
	now := budgetNow
	used := 2_000_000.0
	db := &budgetDB{}
	e := budgetEnvOf(t, "admin", db)
	// No usage known: no line.
	if b := e.page(); strings.Contains(b, "in the last 7 days.") {
		t.Errorf("a used line with no usage:\n%s", budgetSection(t, b))
	}
	// One day of numbers: only "My own number".
	db.days = []store.UsageDay{{Repo: "acme/app", Day: now, Usage: &used, RunsReported: 3, RunsNotKnown: 1}}
	body := e.page()
	if strings.Contains(body, "Like last week") || !strings.Contains(body, `>Usage budget <span class="hint">`) {
		t.Errorf("picks with under a week of numbers:\n%s", budgetSection(t, body))
	}
	// What was used shows next to the field even then.
	if !strings.Contains(body, "You used 2M in the last 7 days. Text an agent writes counts 5 times, text it reads again counts a tenth.") {
		t.Errorf("no used line:\n%s", budgetSection(t, body))
	}
	// A week of numbers.
	first, _ := usage.CoverageRange(now)
	db.days = []store.UsageDay{{Repo: "acme/app", Day: first, Usage: &used, RunsReported: 6, RunsNotKnown: 2}, {Repo: "acme/app", Day: now, Usage: &used, RunsReported: 3, RunsNotKnown: 1}}
	body = e.page()
	inOrder(t, body, "Like last week (4M)", "A bit more (5M)", "Half (2M)", "from 9 of 12 runs, last 7 days", "My own number")
	saves := len(e.fl.savesMade())
	_, card := e.postHX(url.Values{"pick": {"more"}, "v": {"0"}})
	if !strings.Contains(card, `value="5000000"`) || len(e.fl.savesMade()) != saves {
		t.Errorf("a pick:\n%s", card)
	}
}

// The page and PUT /api/v1/levels/settings/usage_budgets give the same
// result for the same change: the same value saved, and the same "Looser:"
// lines for a bigger one.
func TestBudgetFormAndAPIAgree(t *testing.T) {
	t.Parallel()
	// put is what PUT /api/v1/levels/settings/usage_budgets does with a
	// decoded value (apiLevelSet), as the signed-in person.
	put := func(e budgetEnv, bs settings.Budgets, version string) (int, map[string]any) {
		t.Helper()
		e.app.LevelsChanged()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/levels/settings/usage_budgets?repo=acme/app", nil)
		u, _ := url.Parse(e.site.URL)
		for _, c := range e.browser.Jar.Cookies(u) {
			req.AddCookie(c)
		}
		v, _ := strconv.ParseInt(version, 10, 64)
		d, _ := levels.Lookup(levels.UsageBudgets)
		c := e.app.undoCall(req.Context(), req, "acme/app")
		w := httptest.NewRecorder()
		e.app.changeLevel(w, req, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: bs, Version: v}, "")
		var out map[string]any
		_ = json.NewDecoder(w.Body).Decode(&out)
		return w.Code, out
	}
	page := budgetEnvOf(t, "admin", &budgetDB{})
	api := budgetEnvOf(t, "admin", &budgetDB{})
	for _, e := range []budgetEnv{page, api} {
		e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	}
	// A bigger one.
	_, ask := page.postHX(budgetForm("9M", "week", page.version()))
	code, out := put(api, weekly(9_000_000), api.version())
	if code != http.StatusOK {
		t.Fatalf("API answer %d: %v", code, out)
	}
	looser, _ := out["looser"].([]any)
	if len(looser) == 0 {
		t.Fatalf("the API shows no looser lines: %v", out)
	}
	for _, l := range looser {
		if !strings.Contains(ask, template.HTMLEscapeString(l.(string))) {
			t.Errorf("the page's question lacks the API's line %q", l)
		}
	}
	// The page saves what the API saved.
	key := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(ask)
	v := budgetForm("9M", "week", page.version())
	v.Set("confirm", key[1])
	page.postHX(v)
	a, _ := savedBudgets(page.fl)
	b, _ := savedBudgets(api.fl)
	if len(a) != 1 || len(b) != 1 || a[0].Amount != b[0].Amount || a[0].Window != b[0].Window || a[0].Every != b[0].Every || a[0].Day != b[0].Day || a[0].At != b[0].At {
		t.Errorf("page saved %+v, API saved %+v", a, b)
	}
	// A lock from above refuses both.
	pv, av := page.version(), api.version()
	for _, e := range []budgetEnv{page, api} {
		e.fl.set(&e.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: weekly(9_000_000), Lock: levels.Locked})
	}
	_, card := page.postHX(budgetForm("1M", "week", pv))
	code, out = put(api, weekly(1_000_000), av)
	if code != http.StatusConflict || !strings.Contains(card, "locked by the workspace") || !strings.Contains(fmt.Sprint(out["detail"]), "locked by the workspace") {
		t.Errorf("under a lock: API %d %v\n%s", code, out, card)
	}
}

// "When it's reached" starts on Hold new starts; Only tell me asks with the
// "Looser:" lines first, saves reached: notify only on the yes button, and a fixed
// one is shown as the choice.
func TestBudgetFormReachedChoice(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	body := budgetSection(t, e.page())
	if !strings.Contains(body, "When it&#39;s reached") && !strings.Contains(body, "When it's reached") {
		t.Fatalf("no choice on the form:\n%s", body)
	}
	if !regexp.MustCompile(`value="hold" checked`).MatchString(body) || regexp.MustCompile(`value="notify" checked`).MatchString(body) {
		t.Errorf("Hold new starts isn't the default:\n%s", body)
	}
	e.fl.set(&e.fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	saves := len(e.fl.savesMade())
	v := budgetForm("5M", "week", e.version())
	v.Set("reached", "notify")
	_, ask := e.postHX(v)
	if !strings.Contains(ask, "Looser:") || !strings.Contains(ask, ">Allow more</button>") || len(e.fl.savesMade()) != saves {
		t.Fatalf("Only tell me didn't ask first:\n%s", ask)
	}
	if got, _ := savedBudgets(e.fl); got[0].Notifies() {
		t.Fatal("saved before the yes button")
	}
	key := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(ask)
	v.Set("confirm", key[1])
	if _, done := e.postHX(v); !strings.Contains(done, "Saved:") {
		t.Errorf("after the yes button:\n%s", done)
	}
	got, _ := savedBudgets(e.fl)
	if got[0].Reached != settings.ReachedNotify || got[0].Amount != 5_000_000 {
		t.Fatalf("saved %+v", got)
	}
	if page := budgetSection(t, e.page()); !strings.Contains(page, "only tell me") || !regexp.MustCompile(`value="notify" checked`).MatchString(page) {
		t.Errorf("the saved choice isn't shown:\n%s", page)
	}
	// Back to Hold new starts is stricter: it saves at once.
	v = budgetForm("5M", "week", e.version())
	v.Set("reached", "hold")
	if _, done := e.postHX(v); !strings.Contains(done, "Saved:") {
		t.Errorf("hold again:\n%s", done)
	}
	if got, _ := savedBudgets(e.fl); got[0].Notifies() {
		t.Errorf("still notifies: %+v", got)
	}
}

// Under a lock from above the choice isn't a form: it shows as locked.
func TestBudgetFormReachedLocked(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	e.fl.set(&e.fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Amount: 9_000_000, Window: settings.WindowFixed, Every: settings.EveryWeek, Day: "mon", At: "00:00", Reached: settings.ReachedNotify}}, Lock: levels.Locked})
	body := budgetSection(t, e.page())
	if !strings.Contains(body, "Set by the workspace") || strings.Contains(body, `name="reached"`) {
		t.Errorf("a locked budget still offers the choice:\n%s", body)
	}
	v := budgetForm("1M", "week", "0")
	v.Set("reached", "notify")
	if _, card := e.postHX(v); len(e.fl.savesMade()) != 0 || !strings.Contains(card, "locked by the workspace") {
		t.Errorf("a post under a lock:\n%s", card)
	}
}

// A wrong amount keeps what was typed in the box, with the problem beside
// it, and the fold stays open (nothing is saved).
func TestBudgetFormKeepsAWrongAmount(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	_, card := e.postHX(budgetForm("lots of tokens", "week", e.version()))
	if !strings.Contains(card, `name="amount" inputmode="text" autocomplete="off" value="lots of tokens"`) || !strings.Contains(card, "Nothing was saved: type the usage budget") {
		t.Errorf("the typed amount or the problem is missing:\n%s", card)
	}
	if got, _ := savedBudgets(e.fl); len(got) != 0 {
		t.Errorf("saved %+v", got)
	}
}

// With the fold open the meter shows once (inside the fold), not also
// above it; closed, the one above it shows.
func TestBudgetMeterShowsOnceWithTheFoldOpen(t *testing.T) {
	t.Parallel()
	e := budgetEnvOf(t, "admin", &budgetDB{})
	_, card := e.postHX(budgetForm("2M", "week", e.version()))
	above := func(body string) string {
		_, after, _ := strings.Cut(body, `id="usage-budget-title"`)
		before, _, _ := strings.Cut(after, `<details id="budget"`)
		return before
	}
	if !strings.Contains(card, `<details id="budget" class="usage-budget" open>`) {
		t.Fatalf("the fold isn't open after a save:\n%s", card)
	}
	if got := above(card); strings.Contains(got, "mp-range") {
		t.Errorf("the meter shows above the open fold too:\n%s", got)
	}
}
