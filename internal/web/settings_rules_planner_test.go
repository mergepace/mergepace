package web

import (
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// The planner setting on the Merging page (#2385): one choice, shown as in
// force (off by default); raising it lists its "Looser:" lines first and
// is logged; lowering it needs no confirmation; planner starts a day sits
// folded under it.
func TestRulesPlannerSetting(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<input type="radio" name="planner" value="off" checked form="rules-form">`,
		`<input type="number" name="planner_daily" value="20" id="planner_daily" min="1" max="50" step="1"`,
		`<details id="planner-more">`, "Only planner runs that wrote no task count here (20 unless you change it)"} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
	if config.MinPlannerDaily != 1 || config.MaxPlannerDaily != 50 || config.DefaultPlannerDaily != 20 {
		t.Error("the page's limits differ from config's")
	}
	if v := openRules(t, c, site.URL); v.Get("planner") != "off" || len(v["planner"]) != 1 {
		t.Fatalf("the page sends planner %q", v["planner"])
	}

	raise := func(to string, want []string, notWant string) {
		t.Helper()
		v := openRules(t, c, site.URL)
		v.Set("planner", to)
		resp, body := sendForm(t, c, site.URL, v)
		confirm, action, ok := confirmIn(body)
		if resp.StatusCode != http.StatusConflict || !ok || action != saveAllAction {
			t.Fatalf("to %s: no Looser: %d\n%s", to, resp.StatusCode, body)
		}
		for _, l := range want {
			if !strings.Contains(confirm, l) {
				t.Errorf("to %s: Looser: lines %q lack %q", to, confirm, l)
			}
		}
		if notWant != "" && strings.Contains(confirm, notWant) {
			t.Errorf("to %s: Looser: lines %q say %q", to, confirm, notWant)
		}
		was := app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerLevel()
		if was == to {
			t.Fatalf("to %s: saved before Use it", to)
		}
		// The confirmation keeps the choice; "Use it" saves it.
		w := pageForm(t, body)
		if w.Get("planner") != to {
			t.Fatalf("to %s: the confirmation shows %q", to, w.Get("planner"))
		}
		w.Set("repo", "acme/app")
		w.Set("action", action)
		if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("to %s: Use it: %d\n%s", to, resp.StatusCode, body)
		}
		if got := app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerLevel(); got != to {
			t.Fatalf("to %s: saved %q", to, got)
		}
	}
	raise(config.PlannerQuestions, []string{"Looser: Agents may answer builders' questions."}, "write task issues")
	if !strings.Contains(logs.String(), "Agents may answer builders") || !strings.Contains(logs.String(), "msg=\"planner change\"") {
		t.Errorf("raising the planner isn't logged:\n%s", logs.String())
	}
	raise(config.PlannerAll, []string{"Looser: Agents may write task issues, make existing issues ready and set tier labels, so builders take work you didn't approve one by one."}, "")
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `value="all" checked`) {
		t.Error("the page doesn't show the saved choice")
	}

	// Lower, and planner starts a day: saved at once.
	v := openRules(t, c, site.URL)
	v.Set("planner", config.PlannerOff)
	v.Set("planner_daily", "10")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("lower: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Planner != config.PlannerOff || st.PlannerDaily != 10 {
		t.Fatalf("lower: %q, %d", st.Planner, st.PlannerDaily)
	}
	if !strings.Contains(logs.String(), "to=off") {
		t.Errorf("lowering the planner isn't logged:\n%s", logs.String())
	}
}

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

// A repository following the server's planner setting keeps following it
// when only another field changes, and the hand-out form's own Save
// (action save, which doesn't send the planner) never changes it.
func TestRulesPlannerFollowsServer(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Settings.Base.Planner, app.Settings.Base.PlannerDaily = config.PlannerQuestions, 9
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `value="questions" checked`) || !strings.Contains(body, `name="planner_daily" value="9" id="planner_daily" min="1" max="50"`) {
		t.Fatalf("the server's planner isn't shown:\n%s", body)
	}
	v := openRules(t, c, site.URL)
	v.Set("label", "ready")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	st, _ := app.Settings.Get("acme/app")
	if st.Label != "ready" || st.Planner != "" || st.PlannerDaily != 0 {
		t.Fatalf("saved %q, planner %q %d, want the server's kept unsaved", st.Label, st.Planner, st.PlannerDaily)
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerOff }); err != nil {
		t.Fatal(err)
	}
	v = openRules(t, c, site.URL)
	v.Set("action", "save")
	v.Set("planner", config.PlannerAll)
	v.Set("label", "go")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("own save: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Label != "go" || st.Planner != config.PlannerOff {
		t.Fatalf("own save: %q, planner %q, want off kept", st.Label, st.Planner)
	}
}

// Only admins change the planner setting.
func TestRulesPlannerOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(body, `name="planner"`) || !strings.Contains(body, `id="planner-ro-title">Planner agent`) {
		t.Errorf("the planner choice isn't text for someone who can't save:\n%s", body)
	}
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

// The hand-out form's own save, redrawn with a problem, still shows the
// planner in force: one choice checked and its starts a day filled (a
// required field, folded away, that would otherwise block the next Save).
func TestRulesPlannerOwnSaveRedraw(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Settings.Base.Planner, app.Settings.Base.PlannerDaily = config.PlannerQuestions, 9
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("action", "save")
	v.Set("claim_minutes", "x") // a problem: the form comes back
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `value="questions" checked`) || !strings.Contains(body, `name="planner_daily" value="9" id="planner_daily" min="1" max="50"`) {
		t.Fatalf("the redraw doesn't show the planner in force:\n%s", body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved despite the problem")
	}
}

// The plan label and follow-up tasks on the Merging page (#2390): shown
// under the planner only for the choices that use them; renaming the plan
// label while the planner makes plans, and turning follow-up tasks on,
// list their "Looser:" lines first; turning follow-up tasks off needs no
// confirmation.
func TestRulesPlanLabelAndFollowUps(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<div class="planner-plans" hidden>`, `<div class="planner-all" hidden>`,
		`<select id="plan_label" name="plan_label" form="rules-form"><option value="" selected>Use the server&#39;s label</option>`,
		`<input type="hidden" name="planner_follow_up_tasks" value="no" form="rules-form">`,
		`<input type="checkbox" name="planner_follow_up_tasks" value="yes" form="rules-form">`} {
		if !strings.Contains(body, want) {
			t.Errorf("planner off: no %s", want)
		}
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestionsAndPlans }); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<div class="planner-plans">`) || !strings.Contains(body, `<div class="planner-all" hidden>`) {
		t.Error("questions and plans: the plan label isn't shown alone")
	}

	confirmed := func(name string, v url.Values, want string) {
		t.Helper()
		resp, body := sendForm(t, c, site.URL, v)
		confirm, action, ok := confirmIn(body)
		if resp.StatusCode != http.StatusConflict || !ok || confirm != want {
			t.Fatalf("%s: %d, Looser: %q, want %q\n%s", name, resp.StatusCode, confirm, want, body)
		}
		w := pageForm(t, body)
		w.Set("repo", "acme/app")
		w.Set("action", action)
		if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s: Use it: %d\n%s", name, resp.StatusCode, body)
		}
	}

	// Renaming the plan label while the planner makes plans.
	v := openRules(t, c, site.URL)
	v.Set("plan_label", "todo")
	resp, body := sendForm(t, c, site.URL, v)
	if _, _, ok := confirmIn(body); !ok || resp.StatusCode != http.StatusConflict {
		t.Fatalf("rename: no Looser: %d\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).Tasks.PlanLabel; got != "plan" {
		t.Fatalf("rename saved before Use it: %q", got)
	}
	confirmed("rename", v, `Looser: the plan label was "plan", now "todo"; issues with the "todo" label would start a planner agent.`)
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).Tasks.PlanLabel; got != "todo" {
		t.Fatalf("rename: %q", got)
	}

	// Follow-up tasks on: its Looser: line first, then saved and logged.
	v = openRules(t, c, site.URL)
	if v.Get("planner_follow_up_tasks") != "no" || len(v["planner_follow_up_tasks"]) != 1 {
		t.Fatalf("the page sends follow-up tasks %q", v["planner_follow_up_tasks"])
	}
	v.Add("planner_follow_up_tasks", "yes")
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerFollowUpTasks; got {
		t.Fatal("on before anything was sent")
	}
	confirmed("follow-ups", v, "Looser: follow-up issues from reviews go to builders without a person.")
	if !app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerFollowUpTasks {
		t.Fatal("follow-up tasks not saved")
	}
	if !strings.Contains(logs.String(), "follow-up issues from reviews") {
		t.Errorf("turning follow-up tasks on isn't logged:\n%s", logs.String())
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `<input type="checkbox" name="planner_follow_up_tasks" value="yes" checked form="rules-form">`) {
		t.Error("the page doesn't show follow-up tasks on")
	}

	// Off again: saved at once.
	v = openRules(t, c, site.URL)
	v["planner_follow_up_tasks"] = []string{"no"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerFollowUpTasks {
		t.Fatal("follow-up tasks still on")
	}

	// The hand-out form's own save (which doesn't send them) keeps both.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.PlannerFollowUpTasks = true }); err != nil {
		t.Fatal(err)
	}
	v = openRules(t, c, site.URL)
	v.Set("action", "save")
	v.Del("plan_label")
	v.Del("planner_follow_up_tasks")
	v.Set("label", "go")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("own save: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Label != "go" || st.PlanLabel != "todo" || !bool(st.PlannerFollowUpTasks) {
		t.Fatalf("own save: %q, plan label %q, follow-ups %v", st.Label, st.PlanLabel, st.PlannerFollowUpTasks)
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
	if !strings.Contains(body, `<div class="planner-plans keep">`) {
		t.Fatal("the plan label's field stays hidden while it is the problem")
	}
}

// A saved plan label Mergepace can't read shows as the label in force
// (#2407, from #2423), so the page's next Save isn't refused over it.
func TestRulesUnreadablePlanLabelShowsInForce(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	long := strings.Repeat("p", config.MaxQuestionLabel+1)
	if n, _ := app.Settings.Restore([]settings.Settings{{Repo: "acme/app", Label: "agent-ready", MinAgents: 1, MaxAgents: 3,
		TargetMergeHours: 2, ClaimMinutes: 120, Planner: config.PlannerQuestionsAndPlans, PlanLabel: long}}); n != 1 {
		t.Fatal("the saved row wasn't kept")
	}
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(body, long) || !strings.Contains(body, `<option value="plan" selected>plan (not on the repository yet)</option>`) {
		t.Fatalf("the plan label in force isn't shown:\n%s", body)
	}
	v := openRules(t, c, site.URL)
	v.Set("claim_minutes", "90")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("unrelated change: %d\n%s", resp.StatusCode, body)
	}
	if c := app.Settings.Config("acme/app"); c.Leases.TTLMinutes != 90 || c.Tasks.PlanLabel != "plan" {
		t.Fatalf("saved claim %d, plan label %q", c.Leases.TTLMinutes, c.Tasks.PlanLabel)
	}
}
