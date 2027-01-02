package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/settings"
)

// pickDefault answers the question about key in panel id of the workspace at
// base with value, as the panel does, for a value shown at version v; more are
// further fields.
func (o *levelPageSite) pickDefault(base, id, key, value, v string, more ...string) string {
	o.t.Helper()
	code, body := o.post(base+"/panel/"+id, form(append([]string{key, value, "v." + key, v}, more...)...), asPanel)
	if code != http.StatusOK {
		o.t.Fatalf("%s %s=%s: %d\n%s", id, key, value, code, body)
	}
	return body
}

// Every value a workspace's old Rules and Team saved is saved in its panel,
// at the workspace: at once when nothing gets looser, after "Looser:" when
// something does, and never when it isn't a value.
func TestWorkspaceDefaultsSave(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id, key, value string
		setting        levels.Setting
		want           any
		asks           bool
		bad            string
	}{
		{"who", "mode", settings.ModeWatch, levels.Mode, settings.ModeWatch, false, "everything"},
		{"level", "merge", "people_approve", levels.Merge, nil, false, "sometimes"},
		{"level", "merge", "tests_pass", levels.Merge, nil, true, ""},
		{"risky", "risky_files", "only/this/**", levels.RiskyFiles, []string{mergerule.RiskyMarker, "only/this/**"}, false, ""},
		{"broken", "merge.stop_after_break", "until_person", levels.StopAfterBreak, "until_person", false, "never"},
		{"broken", "merge.stop_after_break", "off", levels.StopAfterBreak, "off", true, ""},
		{"broken", "merge.auto_revert", "on", levels.AutoRevert, true, true, "maybe"},
		{"flaky", "ci.rerun_failed_on_main", "on", levels.RerunFailedOnMain, true, true, "sometimes"},
		{"z_fresh", "merge.fresh_base", "off", levels.FreshBase, false, true, "maybe"},
		{"z_carry", "merge.approval_carries_over", "on", levels.ApprovalCarriesOver, true, true, "maybe"},
		{"z_trusted", "reviewers", "rev-bot", levels.Reviewers, []string{"rev-bot"}, true, ""},
		{"z_train", "merge.train", config.TrainOff, levels.Train, config.TrainOff, false, "sometimes"},
		{"z_size", "merge.train_size", "4", levels.TrainSize, 4, false, "99"},
		{"z_trains", "merge.trains_at_once", "1", levels.TrainsAtOnce, "1", false, "9"},
		{"stuck", "recovery.mode", "off", levels.RecoveryMode, "off", false, "sometimes"},
		{"stuck", "recovery.mode", "fix", levels.RecoveryMode, "fix", true, ""},
		{"z_after", "recovery.after_minutes", "45", levels.RecoveryAfter, 45, false, "5"},
		{"z_acts", "recovery.actions_a_day", "5", levels.RecoveryActions, 5, false, "99"},
		{"z_checks", "recovery.checks_a_month", "100", levels.RecoveryChecks, 100, false, "0"},
		{"z_checks", "recovery.checks_a_month", "1000", levels.RecoveryChecks, 1000, true, ""},
		{"helper", "suggestions.apply", "ask", levels.SuggestionsApply, "ask", false, "try"},
		{"atonce", "agents", "2", levels.Agents, levels.AgentRange{Fewest: 1, Most: 2}, false, "101"},
		{"atonce", "agents", "20", levels.Agents, levels.AgentRange{Fewest: 1, Most: 20}, true, "x"},
		{"z_fewest", "agents.fewest", "2", levels.Agents, levels.AgentRange{Fewest: 2, Most: 8}, true, "9"},
		{"z_starts", "start_budget", "10", levels.StartBudget, 10, false, "0"},
		{"z_starts", "start_budget", "50", levels.StartBudget, 50, true, "x"},
		{"reviewers", "review_parallel", "1", levels.ReviewParallel, 1, false, "51"},
		{"reviewers", "review_parallel", "4", levels.ReviewParallel, 4, true, ""},
		{"hours", "quiet_hours", "workdays", levels.QuietHours, nil, false, "sometimes"},
		{"budget", "usage_budgets", "2M", levels.UsageBudgets, nil, false, "lots"},
		{"speed", "merge.max_per_hour", "10", levels.MaxPerHour, 10, false, "x"},
		{"speed", "merge.max_per_hour", "40", levels.MaxPerHour, 40, true, ""},
		{"limits", "claim_minutes", "60", levels.ClaimMinutes, 60, false, ""},
		{"limits", "claim_minutes", "200", levels.ClaimMinutes, 200, true, ""},
		{"limits", "run_minutes", "60", levels.RunMinutes, 60, false, "x"},
		{"limits", "review_rounds", "5", levels.ReviewRounds, 5, true, "0"},
		{"z_big", "biggest_task", "900k", levels.BiggestTask, nil, false, "lots"},
		{"z_plim", "plan_limit", "80", levels.PlanLimit, nil, false, "101"},
		{"z_left", "use_leftover", "on", levels.UseLeftover, true, true, ""},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			t.Parallel()
			o := newLevelPageSite(t)
			if tc.bad != "" {
				if body := o.pickDefault("/w/acme", tc.id, tc.key, tc.bad, "0"); len(o.fl.savesMade()) != 0 || !strings.Contains(body, "Nothing was saved. What to fix is marked below.") || !strings.Contains(body, `<span class="error" id="why-`) {
					t.Errorf("%q: %d saves\n%s", tc.bad, len(o.fl.savesMade()), body)
				}
			}
			body := o.pickDefault("/w/acme", tc.id, tc.key, tc.value, "0")
			if asked := strings.Contains(body, `class="ui-looser"`); asked != tc.asks || tc.asks && len(o.fl.savesMade()) != 0 {
				t.Fatalf("asked %v, %d saves; want asked %v\n%s", asked, len(o.fl.savesMade()), tc.asks, body)
			}
			if tc.asks {
				wantIn(t, "question", body, "Looser:", "<summary>Details</summary>", "Keep it as it is")
				if strings.Contains(body, ">Use it<") {
					t.Error("the button says the yes button")
				}
				body = o.pickDefault("/w/acme", tc.id, tc.key, tc.value, "0", "confirm", confirmOf(t, body))
			}
			saves := o.fl.savesMade()
			if len(saves) != 1 || saves[0].level != apiOrg || saves[0].who.Login != "octo" || saves[0].changes[0].Setting != tc.setting {
				t.Fatalf("saves %+v\n%s", saves, body)
			}
			if got := saves[0].changes[0].Value; tc.want != nil && !sameJSON(got, tc.want) || mergeCarriesOwn(got) {
				t.Errorf("saved %+v, want %+v", got, tc.want)
			}
			wantIn(t, "saved", body, "Saved: ", ">Undo<")
		})
	}
}

// Nobody but an admin of the account changes a default: not a member, a
// token, somebody signed out or somebody the code host can't tell about.
func TestWorkspaceDefaultsRefused(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	posts := map[string]url.Values{
		"who":    form("mode", settings.ModeWatch, "v.mode", "0"),
		"atonce": form("lock_of", "agents", "lock", "locked", "v", "0"),
		"limits": form("claim_minutes", "60", "v.claim_minutes", "0"),
	}
	refused := func(name string, want int, prep ...func(*http.Request) *http.Request) {
		t.Helper()
		for id, f := range posts {
			if code, _ := o.post("/w/acme/panel/"+id, f, prep...); code != want || len(o.fl.savesMade()) != 0 {
				t.Errorf("%s, %s: %d, %d saves; want %d", name, id, code, len(o.fl.savesMade()), want)
			}
		}
	}
	refused("a token", http.StatusForbidden, bearer("shared-token"))
	o.role(acmeMember, http.StatusOK)
	refused("a member", http.StatusForbidden)
	page := mustGet(t, o, "/w/acme/defaults?open=who")
	wantIn(t, "a member", page, "Only the admins of acme on GitHub can change them.")
	wantNotIn(t, "a member", page, `name="lock"`, `class="primary">Save</button>`)
	o.role(`{"message":"boom"}`, http.StatusInternalServerError)
	refused("the code host is down", http.StatusServiceUnavailable)
	if code, _ := o.post("/w/other/panel/who", posts["who"]); code != http.StatusNotFound || len(o.fl.savesMade()) != 0 {
		t.Errorf("another workspace: %d", code)
	}
	o = newLevelPageSite(t)
	o.app.Auth = nil
	refused("no sign-in", http.StatusForbidden)
}

// A value fixed on this server says so, asks nothing and takes no change.
func TestWorkspaceDefaultHeldByServer(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	cfg := config.Default()
	cfg.Lock.Modes = map[string]string{"mode": config.LockLocked}
	o.app.Config = cfg // before the first page reads the server's level
	page := mustGet(t, o, "/w/acme/defaults?open=who")
	wantIn(t, "panel", page, "locked by this server", `value="full" checked disabled`)
	wantNotIn(t, "panel", page, `name="lock"`)
	for _, f := range []url.Values{form("mode", settings.ModeWatch, "v.mode", "0"), form("lock_of", "mode", "lock", "stricter", "v", "0")} {
		if _, body := o.post("/w/acme/panel/who", f, asPanel); len(o.fl.savesMade()) != 0 || !strings.Contains(body, "Nothing was ") {
			t.Errorf("%v: %d saves\n%s", f, len(o.fl.savesMade()), body)
		}
	}
}

// Unlocking lists what gets looser below, asks again when that changed
// meanwhile, and an answer that doesn't exist changes nothing.
func TestWorkspaceUnlock(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeWatch, Lock: levels.Locked})
	o.fl.put(apiRepo, levels.Mode, levels.Entry{Value: settings.ModeFull})
	press := func(kv ...string) string {
		_, body := o.post("/w/acme/panel/who", form(append([]string{"lock_of", "mode", "v", "1"}, kv...)...), asPanel)
		return body
	}
	body := press("lock", "open")
	wantIn(t, "unlock", body, "acme/app", "Looser")
	o.fl.put(apiRepo, levels.Mode, levels.Entry{Value: settings.ModeHandOut})
	if body = press("lock", "open", "confirm", confirmOf(t, body)); len(o.fl.savesMade()) != 0 || !strings.Contains(body, `name="confirm"`) {
		t.Fatalf("moved below: %d saves\n%s", len(o.fl.savesMade()), body)
	}
	if body = press("lock", "sideways"); len(o.fl.savesMade()) != 0 || !strings.Contains(body, "Nothing was changed") {
		t.Errorf("no such answer: %d saves\n%s", len(o.fl.savesMade()), body)
	}
	press("lock", "open", "confirm", confirmOf(t, press("lock", "open")))
	if saves := o.fl.savesMade(); len(saves) != 1 || saves[0].changes[0].Lock != levels.Open {
		t.Errorf("saves %+v", saves)
	}
}

// The AI helper offers the hosted model only where there is one with checks
// left, a workspace's own key only when it is its own, and trying changes only
// where the server does.
func TestWorkspaceHelperChoices(t *testing.T) {
	t.Parallel()
	const panel = "/w/acme/defaults?open=helper"
	o := newLevelPageSite(t)
	page := mustGet(t, o, panel)
	wantIn(t, "helper", page, "None, only the rules", "Add a model key", `href="/w/acme/model-key"`, learnNeverText)
	wantNotIn(t, "helper", page, `value="hosted"`, `value="try"`)
	for _, v := range []string{"model:someone-elses", "hosted"} {
		if body := o.pickDefault("/w/acme", "helper", "recovery.helper", v, "0"); len(o.fl.savesMade()) != 0 || !strings.Contains(body, "Nothing was saved") {
			t.Errorf("%s: %d saves\n%s", v, len(o.fl.savesMade()), body)
		}
	}
	o.app.Recovery.Hosted = &askwho.ServerModel{PerMonth: 50}
	wantIn(t, "offered", mustGet(t, o, panel), `value="hosted"`, "Up to 50 checks a month on your plan.")
	if body := o.pickDefault("/w/acme", "helper", "recovery.helper", "hosted", "0"); len(o.fl.savesMade()) != 1 {
		t.Errorf("pick it: %d saves\n%s", len(o.fl.savesMade()), body)
	}
	o = newLevelPageSite(t)
	o.app.Recovery.Hosted = &askwho.ServerModel{PerMonth: 0}
	wantNotIn(t, "no checks", mustGet(t, o, panel), "checks a month on your plan")

	// Trying changes saves how far each number may move, in the same save.
	o = newLevelPageSite(t)
	o.app.Config.Suggestions.TryOrgs = []string{"Acme"}
	body := o.pickDefault("/w/acme", "helper", "suggestions.apply", "try", "0")
	wantIn(t, "question", body, "Looser:", "open pull requests per folder may be tried from 1 to 4")
	body = o.pickDefault("/w/acme", "helper", "suggestions.apply", "try", "0", "confirm", confirmOf(t, body))
	saves := o.fl.savesMade()
	if len(saves) != 1 || len(saves[0].changes) != 2 || saves[0].changes[0].Value != "try" || saves[0].changes[1].Setting != levels.SuggestionsRanges {
		t.Fatalf("saves %+v\n%s", saves, body)
	}
}

// Restore puts back what a recent change replaced, through the same checks:
// at once when stricter, after "Looser:" when not, and never over a change
// made meanwhile.
func TestWorkspaceRestore(t *testing.T) {
	t.Parallel()
	o, _ := twoRepoWorkspace(t)
	o.pickDefault("/w/fabrikam", "limits", "claim_minutes", "60", "0")
	page := mustGet(t, o, "/w/fabrikam/settings?open=ws4")
	wantIn(t, "recent", page, "Take a task back after: not set → 60 minutes without news", "octo · ", `action="/w/fabrikam/rules"`)
	back := form("setting", "claim_minutes", "act", "restore", "v", "1")
	_, page = o.post("/w/fabrikam/rules", back)
	wantIn(t, "looser", page, `data-panel="ws4"`, "Looser: a quiet agent keeps its task 120 minutes, instead of 60.", ">Undo it<", "Keep 60 minutes without news")
	if len(o.fl.savesMade()) != 1 {
		t.Fatal("restored before the yes button")
	}
	back.Set("confirm", "x")
	if _, page = o.post("/w/fabrikam/rules", back); len(o.fl.savesMade()) != 1 || !strings.Contains(page, "Something changed since this question was shown") {
		t.Fatalf("a wrong key: %d saves\n%s", len(o.fl.savesMade()), page)
	}
	back.Set("confirm", confirmOf(t, page))
	_, page = o.post("/w/fabrikam/rules", back)
	if len(o.fl.savesMade()) != 2 {
		t.Fatalf("restore: %d saves\n%s", len(o.fl.savesMade()), page)
	}
	wantIn(t, "restored", page, "Restored: Take a task back after: 60 minutes without news → 120 minutes without news", ">Undo<")
	code, page := o.post("/w/fabrikam/rules", form("setting", "claim_minutes", "act", "restore", "v", "1"))
	if code != http.StatusConflict || len(o.fl.savesMade()) != 2 || !strings.Contains(page, "Someone else changed this at 14:02. Reload to see their change, then make yours again.") {
		t.Errorf("stale: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	// A value is no longer set at this address.
	if code, _ := o.post("/w/fabrikam/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 2 {
		t.Errorf("an old form: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// How careful also shows the values of one repository, each with where it
// comes from; one that isn't here is refused, never read.
func TestWorkspaceValuesOfOneRepository(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut, Lock: levels.Locked})
	o.fl.put(apiRepo, levels.Reviewers, levels.Entry{Value: []string{"rev-bot"}})
	page := mustGet(t, o, "/w/acme/defaults?open=defaults")
	wantIn(t, "question", page, "See the values for one repository", `<option value="acme/app" selected>acme/app</option>`, `action="/w/acme/defaults"`, "Nothing merges while tests fail")
	wantNotIn(t, "question", page, "these rules apply:")
	wantIn(t, "one", mustGet(t, o, "/w/acme/defaults?open=defaults&try=ACME/app"), "For acme/app, these rules apply:", "Set by the workspace", "Changed here", "rev-bot")
	page = mustGet(t, o, "/w/acme/defaults?open=defaults&try=other/app")
	wantIn(t, "not here", page, "Pick one of the repositories here.")
	wantNotIn(t, "not here", page, "these rules apply:")
}

// The pages' states, each in plain words.
func TestWorkspacePageStates(t *testing.T) {
	t.Parallel()
	t.Run("no members permission", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.role(`{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		wantIn(t, "defaults", mustGet(t, o, "/w/acme/defaults"), `Mergepace can't tell who administers acme yet.`, `"Members: read"`, "How careful")
	})
	t.Run("no database", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.app.UseLevels(func(context.Context) bool { return true }, nil)
		o.app.LevelsDB = nil
		for _, tab := range []string{"", "/defaults", "/people", "/settings"} {
			page := mustGet(t, o, "/w/acme"+tab)
			wantIn(t, tab, page, levelsNoDBText)
			wantNotIn(t, tab, page, "mp-features")
		}
	})
	t.Run("no sign-in", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.app.Auth = nil
		page := mustGet(t, o, "/w/acme/defaults?open=who")
		wantIn(t, "defaults", page, levelsNeedSignInText, "How careful")
		wantNotIn(t, "defaults", page, `name="lock"`)
	})
	t.Run("personal account", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.fl.ownerID = "1" // acme is octo's own account
		page := mustGet(t, o, "/w/acme/defaults?open=who")
		wantIn(t, "account", page, "Your account: acme", `name="lock"`)
		wantNotIn(t, "account", page, "Workspace: acme")
	})
	t.Run("not one of theirs", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		for _, target := range []string{"/w/other", "/w/other/defaults", "/w/other/rules", "/w/other/projects", "/w/other/panel/who", "/w/..%2f"} {
			if code, _ := o.get(target); code != http.StatusNotFound {
				t.Errorf("GET %s: %d, want 404", target, code)
			}
		}
	})
}

// Only repositories the person can see are counted and named as different,
// and a budget of a repository's own is no difference: budgets add up.
func TestDefaultsDifferOnlyWhereSeen(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiRepo, levels.UsageBudgets, levels.Entry{Value: weekly(5_000_000)})
	wantIn(t, "a budget", featureRow(t, mustGet(t, o, "/w/acme/defaults"), "d4"), "Same everywhere")
	o.fl.put(apiRepo, levels.ReviewRounds, levels.Entry{Value: 2})
	page := mustGet(t, o, "/w/acme/defaults?open=limits")
	wantIn(t, "a limit", page, "1 of 1 changed something here", `<a href="/r/acme/app/panel/limits">acme/app</a>`)
	c := &levelCall{db: o.fl, ref: apiOrg}
	if got := o.app.changedIn(context.Background(), c, []string{"acme/other"}); len(got[levels.ReviewRounds]) != 0 {
		t.Errorf("a repository out of sight: %+v", got)
	}
	if got := o.app.changedIn(context.Background(), c, []string{"ACME/app"}); !slices.Equal(got[levels.ReviewRounds], []changedRepo{{Name: "ACME/app", Href: controlLink("ACME/app", levels.ReviewRounds)}}) {
		t.Errorf("one in sight: %+v", got)
	}
}

// blindBelow is a level store that can't say what the repositories changed.
type blindBelow struct{ *orgPageLevels }

func (blindBelow) ChangedBelow(context.Context, levels.Ref) (map[levels.Setting][]string, error) {
	return nil, errors.New("down")
}

// While who differs can't be read, a default says nothing about it.
func TestDefaultsSayNothingUnread(t *testing.T) {
	t.Parallel()
	o, f := twoRepoWorkspace(t)
	db := blindBelow{&orgPageLevels{pageLevels: o.fl, orgPageStore: f}}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return db })
	page := mustGet(t, o, "/w/fabrikam/defaults?open=limits")
	wantIn(t, "the page", page, `id="feature-d4"`, `data-panel="limits"`)
	wantNotIn(t, "the page", page, "Same everywhere", "Same in every repository")
}

// A budget the questions can't hold can still be locked, unlocked and given
// up; one held from above can't.
func TestWorkspaceOwnBudgetKeepsItsButtons(t *testing.T) {
	t.Parallel()
	own := settings.Budgets{{Amount: 7_000_000, Window: settings.WindowRolling, Hours: 5}}
	const panel = "/w/fabrikam/defaults?open=budget"
	o, _ := twoRepoWorkspace(t)
	o.fl.put(apiOrg, levels.UsageBudgets, levels.Entry{Value: own})
	page := mustGet(t, o, panel)
	wantIn(t, "a rolling budget", page, "Can repositories change it?", `name="lock"`, "Back to the default")
	up := form("turn", "follow", "v.usage_budgets", "1")
	_, body := o.post("/w/fabrikam/panel/budget", up, asPanel)
	wantIn(t, "it asks first", body, "Looser: the usage budget of 7,000,000 tokens over the last 5 hours (from workspace acme) is removed.")
	up.Set("confirm", confirmOf(t, body))
	_, body = o.post("/w/fabrikam/panel/budget", up, asPanel)
	if saves := o.fl.savesMade(); len(saves) != 1 || saves[0].changes[0].Setting != levels.UsageBudgets || saves[0].changes[0].Value != nil {
		t.Errorf("give it up: %+v\n%s", saves, body)
	}
	o, _ = twoRepoWorkspace(t)
	o.fl.put(apiOrg, levels.UsageBudgets, levels.Entry{Value: own, Lock: levels.Locked})
	wantIn(t, "a locked one", mustGet(t, o, panel), `name="lock"`, "Save who may change it")
}
