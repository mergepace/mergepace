package web

import (
	"html"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// Planner values Mergepace can't read are refused and save nothing,
// whatever else the Save carries.
func TestRulesPlannerRefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	for _, tc := range []struct{ field, value, want string }{
		{"planner", "everything", "Pick one of the planner choices."},
		{"planner", "", "Pick one of the planner choices."},
		{"planner_daily", "51", "Planner starts a day must be a whole number from 1 to 50."},
		{"planner_daily", "0", "Planner starts a day must be a whole number from 1 to 50."},
		{"planner_daily", "six", "Planner starts a day must be a whole number from 1 to 50."},
	} {
		v := openRules(t, c, site.URL)
		v.Set("label", "ready")
		v.Set(tc.field, tc.value)
		resp, body := sendForm(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was saved. In “How work is handed out”: "+tc.want) {
			t.Errorf("%s=%q: %d, want %q\n%s", tc.field, tc.value, resp.StatusCode, tc.want, body)
		}
		if _, ok := app.Settings.Get("acme/app"); ok {
			t.Fatalf("%s=%q: saved", tc.field, tc.value)
		}
	}
}

// Only admins change the planner setting.
func TestRulesPlannerOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")

	v := url.Values{"repo": {"acme/app"}, "action": {saveAllAction}, "label": {"agent-ready"}, "min_agents": {"1"},
		"target_merge_hours": {"2"}, "claim_minutes": {"120"}, "handout": {"1"}, "planner": {config.PlannerAll}}
	if resp, _ := sendForm(t, browser, site.URL, v); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved without admin access")
	}
}

// "Use the defaults" back to a server planner setting that allows more
// lists the planner's "Looser:" lines first, and "Use it" clears it; back
// to a stricter one needs no confirmation.
func TestRulesPlannerDefaultsLooser(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Settings.Base.Planner = config.PlannerAll
	c := noFollow()
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerOff }); err != nil {
		t.Fatal(err)
	}
	v := openRules(t, c, site.URL)
	v.Set("action", "reset")
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusOK || !ok || action != "reset" ||
		!strings.Contains(confirm, "Looser: Agents may answer builders' questions.") ||
		!strings.Contains(confirm, "Looser: Agents may write task issues, make existing issues ready and set tier labels, so builders take work you didn't approve one by one.") {
		t.Fatalf("no planner Looser: lines: %d %q\n%s", resp.StatusCode, confirm, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerLevel(); got != config.PlannerOff {
		t.Fatalf("cleared before Use it: %q", got)
	}
	w := pageForm(t, body)
	w.Set("repo", "acme/app")
	w.Set("action", action)
	if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerLevel(); got != config.PlannerAll {
		t.Fatalf("after Use it: %q, want the server's", got)
	}

	// Stricter on the server: cleared at once.
	site2, app2 := settingsSite(t)
	if _, _, err := app2.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerAll }); err != nil {
		t.Fatal(err)
	}
	v = openRules(t, c, site2.URL)
	v.Set("action", "reset")
	if resp, body := sendForm(t, c, site2.URL, v); resp.StatusCode != http.StatusSeeOther || strings.Contains(body, "Looser:") {
		t.Fatalf("lower: %d\n%s", resp.StatusCode, body)
	}
	if got := app2.Settings.For("acme/app").Apply(app2.Settings.Base).PlannerLevel(); got != config.PlannerOff {
		t.Fatalf("lower: %q", got)
	}
}

// A plan label that clashes with another label, or a follow-up value
// Mergepace can't read, is refused and saves nothing; nothing is asked
// first.
func TestRulesPlanLabelRefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerAll }); err != nil {
		t.Fatal(err)
	}
	before, _ := app.Settings.Get("acme/app")
	c := noFollow()
	for _, tc := range []struct{ field, value, want string }{
		{"plan_label", "Agent-Ready", "The plan label must differ from the task, urgent, strong and light labels."},
		{"plan_label", "needs-answer", "The question and plan labels must differ"},
		{"plan_label", "a,b", "The plan label must be 1 to 50 characters, without commas."},
		{"plan_label", "pl​an", "The plan label has an invisible or control character in it."},
		{"planner_follow_up_tasks", "1", "Tick or clear “File follow-ups as tasks”, then save."},
	} {
		v := openRules(t, c, site.URL)
		v.Set(tc.field, tc.value)
		resp, body := sendForm(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(html.UnescapeString(body), tc.want) {
			t.Errorf("%s=%q: %d, want %q\n%s", tc.field, tc.value, resp.StatusCode, tc.want, body)
		}
		if _, _, ok := confirmIn(body); ok {
			t.Errorf("%s=%q: asked Looser: for a value that won't save", tc.field, tc.value)
		}
		if st, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(st, before) {
			t.Fatalf("%s=%q: saved %+v", tc.field, tc.value, st)
		}
	}
}

// A saved row holding a value saving still keeps but Validate refuses
// (planner starts a day out of range, counted as the default) never hides
// the planner's "Looser:" lines: raising the planner and turning
// follow-up tasks on asks first, and saves only after "Use it".
func TestRulesPlannerLooserWithSavedOutOfRange(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if n, _ := app.Settings.Restore([]settings.Settings{{Repo: "acme/app", Label: "agent-ready", MinAgents: 1, MaxAgents: 3,
		TargetMergeHours: 2, ClaimMinutes: 120, PlannerDaily: 99}}); n != 1 {
		t.Fatal("the saved row wasn't kept")
	}
	before, _ := app.Settings.Get("acme/app")
	if before.Validate() == nil {
		t.Fatal("the saved row should fail Validate")
	}
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("planner", config.PlannerAll)
	v.Add("planner_follow_up_tasks", "yes")
	resp, body := sendForm(t, c, site.URL, v)
	confirm, _, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok {
		t.Fatalf("raised without Looser: %d\n%s", resp.StatusCode, body)
	}
	for _, want := range []string{"Looser: Agents may answer builders' questions.", "Looser: Agents may write task issues, make existing issues ready and set tier labels, so builders take work you didn't approve one by one.",
		"Looser: follow-up issues from reviews go to builders without a person."} {
		if !strings.Contains(confirm, want) {
			t.Errorf("Looser: %q, missing %q", confirm, want)
		}
	}
	if st, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(st, before) {
		t.Fatalf("saved before Use it: %+v", st)
	}
}

// Only admins change the plan label and follow-up tasks.
func TestRulesFollowUpsOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	v := url.Values{"repo": {"acme/app"}, "action": {saveAllAction}, "label": {"agent-ready"}, "min_agents": {"1"},
		"target_merge_hours": {"2"}, "claim_minutes": {"120"}, "handout": {"1"},
		"planner_follow_up_tasks": {"no", "yes"}, "plan_label": {"todo"}}
	if resp, _ := sendForm(t, browser, site.URL, v); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved without admin access")
	}
}

// Renaming the question label to the server's plan label, in a repository
// with its own plan label, is checked against the row that is saved (no
// clash there) and asks "Looser:" first: from the Rules page's Save and
// from the hand-out form's own save.
func TestRulesQuestionRenameWithOwnPlanLabel(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.PlanLabel = "todo" }); err != nil {
		t.Fatal(err)
	}
	before, _ := app.Settings.Get("acme/app")
	want := `Looser: the question label was "needs-answer", now "plan"; issues with the "needs-answer" label would be handed out to agents.`
	c := noFollow()

	v := openRules(t, c, site.URL)
	v.Set("question_label", config.DefaultPlanLabel)
	resp, body := sendForm(t, c, site.URL, v)
	if confirm, _, ok := confirmIn(body); resp.StatusCode != http.StatusConflict || !ok || !strings.Contains(confirm, want) {
		t.Fatalf("Save: %d, want 409 with %q\n%s", resp.StatusCode, want, body)
	}
	if st, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(st, before) {
		t.Fatalf("Save: saved before Use it: %+v", st)
	}

	f := goodForm()
	f.Set("question_label", config.DefaultPlanLabel)
	resp, body = sendForm(t, c, site.URL, f)
	if resp.StatusCode != http.StatusOK || !strings.Contains(html.UnescapeString(body), want) {
		t.Fatalf("hand-out save: %d, want %q\n%s", resp.StatusCode, want, body)
	}
	if st, _ := app.Settings.Get("acme/app"); !reflect.DeepEqual(st, before) {
		t.Fatalf("hand-out save: saved before Use it: %+v", st)
	}
	f.Set("confirm", want)
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d", resp.StatusCode)
	}
	if got := app.Settings.Config("acme/app").Tasks; got.QuestionLabel != "plan" || got.PlanLabel != "todo" {
		t.Fatalf("after Use it: question %q, plan %q", got.QuestionLabel, got.PlanLabel)
	}
}

// A row saved before the plan label existed, with its task label named
// like the server's plan label, still saves an unrelated change with the
// planner off; naming another label like the plan label is refused, and
// the refusal shows the plan label's field.
func TestRulesOldPlanClashStillSaves(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	if n, _ := app.Settings.Restore([]settings.Settings{{Repo: "acme/app", Label: "plan", MinAgents: 1, MaxAgents: 3,
		TargetMergeHours: 2, ClaimMinutes: 120}}); n != 1 {
		t.Fatal("the saved row wasn't kept")
	}
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("claim_minutes", "90")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("unrelated change: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.ClaimMinutes != 90 || st.Label != "plan" {
		t.Fatalf("saved %+v", st)
	}

	v = openRules(t, c, site.URL)
	v.Set("urgent_label", "Plan")
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "The plan label must differ") {
		t.Fatalf("urgent label named like the plan label: %d\n%s", resp.StatusCode, body)
	}

}
