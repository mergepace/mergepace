package web

import (
	"context"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// asHX marks a post as an htmx press.
func asHX(r *http.Request) *http.Request {
	r.Header.Set("HX-Request", "true")
	return r
}

// An admin of acme sees How much: each limit that is a level setting
// today, with its value, its marker, "Below this level" and Change,
// Agent starts a day and Reviewers at once included.
func TestOrgHowMuchRows(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	code, page := o.get("/w/acme/team")
	if code != http.StatusOK {
		t.Fatalf("GET: %d\n%s", code, page)
	}
	wantIn(t, "how much", page, `href="/w/acme/team" aria-current="page"`, "How much agents may do, for every repository here",
		"1 repository you can see here gets these limits, unless it sets its own. Nothing is set here yet: every limit comes from this server.",
		"Agents at once", "Size: Normal.", "Most 8 · fewest 1", "Usage budget", "<strong>None</strong>", "More limits",
		"Merges an hour", "30 an hour", "Longest run", "180 minutes", "Review rounds", "3 rounds", "Quiet hours",
		"How long a task is held", "120 minutes without news",
		`href="?change=agents#row-agents"`, `href="?change=usage_budgets#row-usage_budgets"`, `href="?change=claim_minutes#row-claim_minutes"`,
		"Recent changes here")
	wantNotIn(t, "how much", page, "Rules for every repository here", "Coming soon")
	for _, id := range []string{"row-agents", "row-usage_budgets", "row-merge-max_per_hour", "row-run_minutes", "row-review_rounds", "row-quiet_hours", "row-claim_minutes"} {
		wantIn(t, id, rowOf(t, page, id), "From this server")
		wantNotIn(t, id, rowOf(t, page, id), "Below this level")
	}
	for _, id := range []string{"row-start_budget", "row-review_parallel"} {
		wantIn(t, id, rowOf(t, page, id), "From this server", "?change=")
		wantNotIn(t, id, rowOf(t, page, id), "Below this level")
	}
	wantNotIn(t, "none override", rowOf(t, page, "row-agents"), "override")
	// Said once, at the top.
	if n := strings.Count(page, "Below this level: Repositories may set anything"); n != 1 {
		t.Errorf("Below this level said %d times, want once", n)
	}
	wantIn(t, "starts", rowOf(t, page, "row-start_budget"), "Agent starts a day", "24 a day", "For each repository here")
	wantIn(t, "reviewers", rowOf(t, page, "row-review_parallel"), "Reviewers at once", "2 reviewers")
	wantNotIn(t, "how much", page, "Set on each repository's Agents page")
	// Change opens the sizes, the two steppers and the lock question.
	_, page = o.get("/w/acme/team?change=agents")
	wantIn(t, "change agents", page, `value="small"`, `value="medium" checked`, `value="large"`, "Most 20 agents at once.",
		`name="fewest"`, `name="most"`, howMuchSizeNote, "Below this level: can repositories in acme change this?", `value="stricter"`, "Save the lock")
	_, page = o.get("/w/acme/team?change=usage_budgets")
	wantIn(t, "change budget", page, "Save the budget", `name="amount"`, "Each week", "Only tell me")
	wantNotIn(t, "change budget", page, "Remove the budget")
	// How long a task is held has no stricter direction: open or locked.
	_, page = o.get("/w/acme/team?change=claim_minutes")
	wantIn(t, "change claim", page, `name="value" value="120"`, "Save the lock")
	wantNotIn(t, "change claim", page, `value="stricter"`)
}

// Agents at once: a lower Most saves at once with "Saved: X → Y" and Undo
// and shows in Recent changes; a size or a stepper that raises it asks
// "Looser:" first, as does an Undo that raises it; Fewest comes down with
// Most and can't be raised above it.
func TestOrgHowMuchAgents(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	code, page := o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "1", "most", "6", "v", "0"))
	if code != http.StatusOK {
		t.Fatalf("lower: %d\n%s", code, page)
	}
	wantIn(t, "lower", page, "Saved: Agents at once: Most 8 · fewest 1 → Most 6 · fewest 1", ">Undo<",
		"Agents at once: not set → Most 6 · fewest 1", "octo ·", "How much agents may do, for every repository here")
	wantIn(t, "lower row", rowOf(t, page, "row-agents"), "Set here", `name="most" value="6"`)
	saves := o.fl.savesMade()
	if len(saves) != 1 || saves[0].level != apiOrg || saves[0].who.Login != "octo" || saves[0].changes[0].Value != (levels.AgentRange{Fewest: 1, Most: 6}) {
		t.Fatalf("saves: %+v", saves)
	}

	// High is looser: asked first, nothing saved until "Use it".
	_, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "value", settings.UsageLarge, "v", "1"))
	wantIn(t, "high", page, "Looser:", "Looser: up to 20 agents at once, instead of 6.", "Keep Most 6 · fewest 1")
	if len(o.fl.savesMade()) != 1 {
		t.Fatalf("High saved before Use it")
	}
	key := confirmOf(t, page)
	_, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "value", settings.UsageLarge, "v", "1", "confirm", key))
	if s := o.fl.savesMade(); len(s) != 2 || s[1].changes[0].Value != (levels.AgentRange{Fewest: 1, Most: 20}) {
		t.Fatalf("Use it: %+v\n%s", s, page)
	}
	wantIn(t, "use it", page, "Saved: Agents at once: Most 6 · fewest 1 → Most 20 · fewest 1")

	// Undo of a raise is a lower Most: at once. Undoing that undo raises
	// it again: asked first.
	if _, page := o.post("/w/acme/rules", form("setting", "agents", "act", "restore", "v", "2")); len(o.fl.savesMade()) != 3 ||
		!strings.Contains(page, "Restored: Agents at once: Most 20 · fewest 1 → Most 6 · fewest 1") {
		t.Fatalf("undo the raise: %d saves\n%s", len(o.fl.savesMade()), page)
	}
	if _, page := o.post("/w/acme/rules", form("setting", "agents", "act", "restore", "v", "3")); len(o.fl.savesMade()) != 3 ||
		!strings.Contains(page, "Looser: up to 20 agents at once, instead of 6.") {
		t.Fatalf("undo that raises: %d saves\n%s", len(o.fl.savesMade()), page)
	}

	// Most below Fewest brings Fewest down; Fewest above Most is refused.
	o.fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 4, Most: 8}})
	_, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "4", "most", "3", "v", "4"))
	if s := o.fl.savesMade(); len(s) != 4 || s[3].changes[0].Value != (levels.AgentRange{Fewest: 3, Most: 3}) {
		t.Fatalf("most below fewest: %+v\n%s", s, page)
	}
	if code, page := o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "4", "most", "3", "v", "5")); code != http.StatusUnprocessableEntity ||
		len(o.fl.savesMade()) != 4 || !strings.Contains(page, "Fewest agents at once can't be above Most. Raise Most first.") {
		t.Errorf("fewest above most: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	// Raising Fewest is looser too: more agents kept working.
	_, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "3", "most", "5", "v", "5"))
	wantIn(t, "raise both", page, "Looser: up to 5 agents at once, instead of 3.")
	if n := strings.Count(page, "instead of 3."); n != 1 {
		t.Errorf("raise both says it %d times, want once:\n%s", n, page)
	}
	o.fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
	_, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "2", "most", "3", "v", "6"))
	wantIn(t, "raise fewest", page, "Looser: at least 2 agents kept working at once, instead of 1.")
	if len(o.fl.savesMade()) != 4 {
		t.Fatalf("a looser change saved without Use it")
	}
	// Out of range, or not a number: nothing saved.
	for _, f := range []string{"101", "x"} {
		if code, _ := o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "1", "most", f, "v", "6")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 4 {
			t.Errorf("most %s: %d", f, code)
		}
	}
	// An htmx press gets 200 whatever happened, the problem inside the card.
	code, page = o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "1", "most", "2", "v", "1"), asHX)
	if code != http.StatusOK || !strings.Contains(page, `id="how-much"`) || !strings.Contains(page, `ui-notice bad`) || len(o.fl.savesMade()) != 4 {
		t.Errorf("stale htmx press: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
}

// The usage budget's small form: a new budget saves at once; "only tell
// me" and removing it ask "Looser:" first.
func TestOrgHowMuchBudget(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "amount", "2M", "each", "week", "reached", "hold", "v", "0"))
	wantIn(t, "add", page, "Saved: Usage budget: none → 2M tokens a week · hold new starts")
	saves := o.fl.savesMade()
	if len(saves) != 1 {
		t.Fatalf("add: %+v\n%s", saves, page)
	}
	bs, _ := saves[0].changes[0].Value.(settings.Budgets)
	if len(bs) != 1 || bs[0].Amount != 2_000_000 || bs[0].Every != settings.EveryWeek || bs[0].Notifies() {
		t.Fatalf("saved budget: %+v", saves[0].changes[0].Value)
	}
	_, page = o.get("/w/acme/team?change=usage_budgets")
	wantIn(t, "form", page, `value="2000000"`, "Remove the budget")
	wantIn(t, "row", rowOf(t, page, "row-usage_budgets"), "2M tokens a week · hold new starts", "Set here")

	// Only tell me is looser.
	_, page = o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "amount", "2M", "each", "week", "reached", "notify", "v", "1"))
	wantIn(t, "notify", page, "Looser:", "Looser:")
	// So is removing it.
	_, page = o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "value", "none", "amount", "2M", "v", "1"))
	wantIn(t, "remove", page, "Looser:", "Keep 2M tokens a week · hold new starts")
	if len(o.fl.savesMade()) != 1 {
		t.Fatalf("a looser budget saved without Use it")
	}
	key := confirmOf(t, page)
	_, page = o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "value", "none", "v", "1", "confirm", key))
	if s := o.fl.savesMade(); len(s) != 2 {
		t.Fatalf("remove confirmed: %+v\n%s", s, page)
	} else if bs, ok := s[1].changes[0].Value.(settings.Budgets); !ok || len(bs) != 0 {
		t.Fatalf("removed: %+v", s[1].changes[0].Value)
	}
	wantIn(t, "removed", page, "Saved: Usage budget: 2M tokens a week · hold new starts → none")
	// An amount that isn't one saves nothing.
	if code, page := o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "amount", "lots", "v", "2")); code != http.StatusUnprocessableEntity ||
		len(o.fl.savesMade()) != 2 || !strings.Contains(page, "type the usage budget as a number of tokens") {
		t.Errorf("bad amount: %d\n%s", code, page)
	}
	// A budget the form can't show isn't changed here.
	o.fl.put(apiOrg, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Window: settings.WindowRolling, Hours: 5, Amount: 1_000_000}}})
	_, page = o.get("/w/acme/team?change=usage_budgets")
	wantIn(t, "rolling", page, howMuchBudgetOwn)
	wantNotIn(t, "rolling", page, "Save the budget")
	if code, _ := o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "amount", "2M", "v", "3")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 2 {
		t.Errorf("rolling budget changed: %d", code)
	}
}

// More limits: lower saves at once, higher asks "Looser:" first (a task
// held longer too, which the levels' preview doesn't order); quiet hours
// are shown only.
func TestOrgHowMuchLimits(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.post("/w/acme/rules", form("setting", "merge.max_per_hour", "act", "set", "value", "10", "v", "0"))
	wantIn(t, "lower merges", page, "Saved: Merges an hour: 30 an hour → 10 an hour")
	_, page = o.post("/w/acme/rules", form("setting", "merge.max_per_hour", "act", "set", "value", "40", "v", "1"))
	wantIn(t, "raise merges", page, "Looser:", "Looser:")
	_, page = o.post("/w/acme/rules", form("setting", "claim_minutes", "act", "set", "value", "200", "v", "0"))
	wantIn(t, "raise claim", page, "Looser: a quiet agent keeps its task 200 minutes, instead of 120.")
	if n := strings.Count(page, `class="ui-looser-title"`); n != 1 {
		t.Errorf("raise claim shows %d Looser lines for one change, want 1 (the preview's):\n%s", n, page)
	}
	if len(o.fl.savesMade()) != 1 {
		t.Fatalf("a looser limit saved without Use it: %+v", o.fl.savesMade())
	}
	_, page = o.post("/w/acme/rules", form("setting", "claim_minutes", "act", "set", "value", "60", "v", "0"))
	wantIn(t, "lower claim", page, "Saved: How long a task is held: 120 minutes without news → 60 minutes without news")
	for _, f := range [][]string{
		{"review_rounds", "0", "Review rounds must be a whole number from 1 to 20."},
		{"run_minutes", "x", "Longest run must be a whole number from 10 to 1440."},
		{"quiet_hours", "1", howMuchQuietSave},
	} {
		if code, page := o.post("/w/acme/rules", form("setting", f[0], "act", "set", "value", f[1], "v", "0")); code != http.StatusUnprocessableEntity ||
			len(o.fl.savesMade()) != 2 || !strings.Contains(page, f[2]) {
			t.Errorf("%s %s: %d, %d saves\n%s", f[0], f[1], code, len(o.fl.savesMade()), page)
		}
	}
	_, page = o.get("/w/acme/team?change=quiet_hours")
	wantIn(t, "quiet", page, howMuchQuietNote, "Save the lock")
}

// Markers: set here with only stricter or locked below, locked by this
// server (text, no Change, a post refused), and on a project's page from
// the organization, linking to its How much. The lock question confirms
// first.
func TestOrgHowMuchMarkers(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}, Lock: levels.Stricter})
	o.fl.put(apiOrg, levels.ClaimMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	_, page := o.get("/w/acme/team")
	wantIn(t, "stricter", rowOf(t, page, "row-agents"), "Set here", "Below this level: Only stricter", "Size: Custom.")
	wantIn(t, "locked", rowOf(t, page, "row-claim_minutes"), "Set here", "Below this level: Locked")
	wantIn(t, "answer", page, "2 limits are set here, 2 are locked or only stricter for repositories below.")

	_, page = o.post("/w/acme/rules", form("setting", "merge.max_per_hour", "act", "lock", "lock", "locked", "v", "0"))
	wantIn(t, "lock asks", page, ">Lock it<", "Keep it as it is")
	if len(o.fl.savesMade()) != 0 {
		t.Fatalf("the lock saved before it was confirmed")
	}

	t.Run("locked by this server", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		cfg := config.Default()
		cfg.Lock.Modes = map[string]string{"agents": config.LockLocked}
		o.app.Config = cfg
		_, page := o.get("/w/acme/team")
		row := rowOf(t, page, "row-agents")
		wantIn(t, "server", row, "🔒 Locked by this server", "(by this server)")
		wantNotIn(t, "server", row, "?change=")
		if code, _ := o.post("/w/acme/rules", form("setting", "agents", "act", "set", "fewest", "1", "most", "2", "v", "0")); code != http.StatusConflict || len(o.fl.savesMade()) != 0 {
			t.Errorf("post under the server's lock: %d, %d saves", code, len(o.fl.savesMade()))
		}
	})
	t.Run("project", func(t *testing.T) {
		t.Parallel()
		o, _ := newProjectPageSite(t)
		o.fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 4}})
		_, page := o.get(projectPage + "/team")
		wantIn(t, "project", rowOf(t, page, "row-agents"), `<a class="ui-pill" href="/w/acme/team#row-agents">From organization acme</a>`, "Most 4 · fewest 1")
		_, page = o.get(projectPage + "/team?change=agents")
		wantIn(t, "project change", page, "Can repositories in Mobile app change this?", `action="`+projectPage+`/rules"`)
	})
}

// Others see each value as a sentence: no Change, no editor, and a post is
// refused whatever the page showed.
func TestOrgHowMuchReadOnly(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.role(acmeMember, http.StatusOK)
	_, page := o.get("/w/acme/team?change=agents")
	wantIn(t, "member", page, "Most 8 · fewest 1", "Below this level: Repositories may set anything", "Only the admins of acme on GitHub can change them.")
	wantNotIn(t, "member", page, "?change=", "Save the lock", `name="most"`, "Save the budget")
	for _, f := range []map[string]string{
		{"setting": "agents", "act": "set", "fewest": "1", "most": "2", "v": "0"},
		{"setting": "usage_budgets", "act": "set", "amount": "2M", "v": "0"},
		{"setting": "claim_minutes", "act": "lock", "lock": "locked", "v": "0"},
	} {
		vals := form()
		for k, v := range f {
			vals.Set(k, v)
		}
		if code, _ := o.post("/w/acme/rules", vals); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
			t.Errorf("member's %s: %d, %d saves", f["setting"], code, len(o.fl.savesMade()))
		}
	}
}

// Agent starts a day and Reviewers at once: lower saves at once and shows in
// Recent changes, higher asks "Looser:" first, a bad number is refused, and
// each shows its marker (set here, only stricter, locked).
func TestOrgHowMuchStartsAndReviewers(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.post("/w/acme/rules", form("setting", "start_budget", "act", "set", "value", "10", "v", "0"))
	wantIn(t, "lower starts", page, "Saved: Agent starts a day: 24 a day → 10 a day", ">Undo<", "Agent starts a day:", "octo ·")
	wantIn(t, "starts row", rowOf(t, page, "row-start_budget"), "Set here", "10 a day")
	_, page = o.post("/w/acme/rules", form("setting", "start_budget", "act", "set", "value", "50", "v", "1"))
	wantIn(t, "raise starts", page, "Looser:", "Looser:")
	_, page = o.post("/w/acme/rules", form("setting", "review_parallel", "act", "set", "value", "1", "v", "0"))
	wantIn(t, "lower reviewers", page, "Saved: Reviewers at once: 2 reviewers → 1 reviewer")
	_, page = o.post("/w/acme/rules", form("setting", "review_parallel", "act", "set", "value", "4", "v", "1"))
	wantIn(t, "raise reviewers", page, "Looser:", "Looser:")
	if n := len(o.fl.savesMade()); n != 2 {
		t.Fatalf("a looser limit saved without Use it: %d saves", n)
	}
	for _, f := range [][]string{{"start_budget", "0"}, {"start_budget", "x"}, {"review_parallel", "51"}} {
		if code, _ := o.post("/w/acme/rules", form("setting", f[0], "act", "set", "value", f[1], "v", "1")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 2 {
			t.Errorf("%s %s: %d, %d saves", f[0], f[1], code, len(o.fl.savesMade()))
		}
	}
	_, page = o.get("/w/acme/team?change=start_budget")
	wantIn(t, "change starts", page, `name="value" value="10"`, "Save the lock", `value="stricter"`)

	o = newLevelPageSite(t)
	o.fl.put(apiOrg, levels.StartBudget, levels.Entry{Value: 12, Lock: levels.Stricter})
	o.fl.put(apiOrg, levels.ReviewParallel, levels.Entry{Value: 1, Lock: levels.Locked})
	_, page = o.get("/w/acme/team")
	wantIn(t, "stricter", rowOf(t, page, "row-start_budget"), "Set here", "12 a day", "Below this level: Only stricter")
	wantIn(t, "locked", rowOf(t, page, "row-review_parallel"), "Set here", "1 reviewer", "Below this level: Locked")

	// Others see sentences and can't post.
	o = newLevelPageSite(t)
	o.fl.put(apiOrg, levels.StartBudget, levels.Entry{Value: 12})
	o.fl.put(apiOrg, levels.ReviewParallel, levels.Entry{Value: 1})
	o.role(acmeMember, http.StatusOK)
	_, page = o.get("/w/acme/team?change=start_budget")
	wantIn(t, "member", page, "12 a day", "1 reviewer")
	wantNotIn(t, "member", page, "?change=", "Save the lock")
	if code, _ := o.post("/w/acme/rules", form("setting", "start_budget", "act", "set", "value", "3", "v", "0")); code != http.StatusForbidden {
		t.Errorf("member's post: %d", code)
	}
}

// One change shows one "Looser:" line set, in the levels preview's words:
// howMuchLooser's lines are the fallback when the preview has none (#3783).
func TestLooserOnce(t *testing.T) {
	t.Parallel()
	preview := []string{"Looser: Agents at the same time was not set, now Most 20 · fewest 1."}
	card := []string{"Looser: up to 20 agents at once, instead of 6."}
	if got := looserOnce(preview, card); !slices.Equal(got, preview) {
		t.Errorf("both: %q, want only the preview's", got)
	}
	if got := looserOnce(nil, card); !slices.Equal(got, card) {
		t.Errorf("preview empty: %q, want the card's", got)
	}
	if got := looserOnce(nil, nil); len(got) != 0 {
		t.Errorf("nothing looser: %q", got)
	}
}

// Biggest task, Plan limits and Use what's left before the reset on the
// organization's How much tab: the same form as the repository's card, saved
// through the same path, with "Looser:" first, Undo, and refusals in words.
func TestOrgHowMuchFormLimits(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/team")
	wantIn(t, "rows", page, "Biggest task", "Plan limits", "95%", "Use what's left before the reset", "off")
	_, page = o.get("/w/acme/team?change=plan_limit")
	wantIn(t, "plan form", page, `name="percent"`, `name="all"`, "holds all of this organization", "Below this level: can repositories in acme change this?")
	_, page = o.get("/w/acme/team?change=biggest_task")
	wantIn(t, "biggest form", page, `name="amount"`, "Also hold big tasks")
	_, page = o.get("/w/acme/team?change=use_leftover")
	wantIn(t, "leftover form", page, `name="leftover"`)

	// A first biggest task is stricter: saved at once, with Undo.
	_, page = o.post("/w/acme/rules", form("setting", "biggest_task", "act", "set", "amount", "900k", "hold", "1", "v", "0"))
	wantIn(t, "biggest", page, "Saved: Biggest task: none → 900k tokens, big tasks held")
	saves := o.fl.savesMade()
	if got, _ := saves[len(saves)-1].changes[0].Value.(settings.BiggestTask); got != (settings.BiggestTask{Amount: 900_000, HoldBig: true}) {
		t.Fatalf("stored %+v", saves)
	}
	// A bigger one is looser: asked first.
	_, page = o.post("/w/acme/rules", form("setting", "biggest_task", "act", "set", "amount", "2M", "hold", "1", "v", "1"))
	wantIn(t, "bigger", page, "Looser:", "Keep 900k tokens, big tasks held")
	if len(o.fl.savesMade()) != 1 {
		t.Fatalf("a looser limit saved without Use it")
	}
	// Plan limits with "holds all of acme".
	_, page = o.post("/w/acme/rules", form("setting", "plan_limit", "act", "set", "percent", "80", "all", "1", "v", "0"))
	wantIn(t, "plan", page, "Saved: Plan limits: 95% → 80%, holds all repositories at its level")
	// Use what's left: on is looser, off is not.
	_, page = o.post("/w/acme/rules", form("setting", "use_leftover", "act", "set", "leftover", "1", "v", "0"))
	wantIn(t, "leftover", page, "Looser:")
	key := confirmOf(t, page)
	n := len(o.fl.savesMade())
	_, page = o.post("/w/acme/rules", form("setting", "use_leftover", "act", "set", "value", "leftover=1", "v", "0", "confirm", key))
	wantIn(t, "leftover on", page, "Saved: Use what's left before the reset: off → on")
	if len(o.fl.savesMade()) != n+1 {
		t.Fatalf("Use it didn't save")
	}
	// Refusals say what to change and save nothing.
	n = len(o.fl.savesMade())
	for _, f := range [][]string{
		{"biggest_task", "amount", "lots", "type the biggest task as a number of tokens"},
		{"plan_limit", "percent", "101", "the plan limit must be a whole number from 1 to 100"},
		{"plan_limit", "percent", "", "the plan limit must be a whole number from 1 to 100"},
	} {
		if code, page := o.post("/w/acme/rules", form("setting", f[0], "act", "set", f[1], f[2], "v", "9")); code != http.StatusUnprocessableEntity && code != http.StatusConflict ||
			len(o.fl.savesMade()) != n || (code == http.StatusUnprocessableEntity && !strings.Contains(page, f[3])) {
			t.Errorf("%v: %d\n%s", f, code, page)
		}
	}
}

// A stepper row keeps its label a readable width and lets the controls wrap
// under it, at phone, tablet and desktop widths (#5632): the shared row
// classes carry that, so Team › How much and the organization's Rules agree.
func TestStepperRowKeepsLabelWidth(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/team?change=agents")
	wantIn(t, "stepper rows", page, `class="ui-row-main"`, `class="ui-row-side"`, `class="stepper"`)
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rule := func(sel string) string {
		i := strings.Index(string(css), "\n"+sel+" {")
		if i < 0 {
			t.Fatalf("app.css has no %s rule", sel)
		}
		j := strings.Index(string(css)[i:], "}")
		return string(css)[i : i+j]
	}
	wantIn(t, ".ui-row", rule(".ui-row"), "flex-wrap: wrap")
	wantIn(t, ".ui-row-main", rule(".ui-row-main"), "min-width: min(14rem, 100%)")
	wantIn(t, ".ui-row-side", rule(".ui-row-side"), "flex-wrap: wrap", "max-width: 100%")
}

// An exception still shows on its row while an open row leaves it to the
// top of the page, and the Agents row says how many repositories set
// their own size (none, one, several).
func TestOrgHowMuchBelowOnceAndSizeOverrides(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiOrg, levels.ClaimMinutes, levels.Entry{Value: 60, Lock: levels.Locked})
	o.fl.put(apiRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
	_, page := o.get("/w/acme/team")
	wantIn(t, "one override", rowOf(t, page, "row-agents"), "1 repository overrides this.")
	wantIn(t, "locked row", rowOf(t, page, "row-claim_minutes"), "Below this level: Locked")
	wantNotIn(t, "open row", rowOf(t, page, "row-agents"), "Below this level")
	if n := strings.Count(page, "Below this level: Repositories may set anything"); n != 1 {
		t.Errorf("said %d times, want once", n)
	}
}

// How much starts with what was used: the amount, "from N of M runs" and
// how many repositories reported, over two repositories where one has no
// usage reported; and the saying how to fix it with none at all.
func TestLevelUsageText(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	by, ok := (&Server{Now: func() time.Time { return now }, Log: slog.Default()}).orgUsageOf(context.Background(),
		&fakeOrgUsage{days: []store.UsageDay{
			{Repo: "acme/app", Day: now, Usage: ptr(2_000_000.0), RunsReported: 5, RunsNotKnown: 1},
			{Repo: "acme/web", Day: now, RunsNotKnown: 2},
		}}, []string{"acme/app", "acme/web"})
	text, reported := levelUsageText([]string{"acme/app", "acme/web"}, by, ok)
	if !reported || text != "About 2M tokens from 5 of 8 runs, in 1 of 2 repositories." {
		t.Errorf("text = %q, reported %v", text, reported)
	}
	text, reported = levelUsageText([]string{"acme/web"}, by, ok)
	if reported || text != "No agent has reported usage in the last 7 days." {
		t.Errorf("none reported: %q, %v", text, reported)
	}
	if text, _ = levelUsageText([]string{"acme/app"}, nil, false); !strings.Contains(text, "Reload in a minute") {
		t.Errorf("unreadable: %q", text)
	}
}

// The organization's How much shows the usage part from the saved usage,
// with Setup's link when none is reported.
func TestOrgHowMuchUsage(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.app.Usage = struct {
		*fakeUsage
		*fakeOrgUsage
	}{&fakeUsage{}, &fakeOrgUsage{}}
	_, page := o.get("/w/acme/team")
	wantIn(t, "no usage", page, "Used, last 7 days", "No agent has reported usage in the last 7 days.", "/r/acme/app/setup#setup-usage_report")

	day := o.app.Now().UTC().Truncate(24 * time.Hour)
	o.app.Usage = struct {
		*fakeUsage
		*fakeOrgUsage
	}{&fakeUsage{}, &fakeOrgUsage{days: []store.UsageDay{{Repo: "acme/app", Day: day, Usage: ptr(1_500_000.0), RunsReported: 3, RunsNotKnown: 1}}}}
	_, page = o.get("/w/acme/team")
	wantIn(t, "usage", page, "About 1.5M tokens from 3 of 4 runs, in 1 of 1 repository.")
	wantNotIn(t, "usage", page, "Set up usage reports")
}
