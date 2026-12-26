package web

import (
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every one-of-N choice on Rules marks its chosen option the same way:
// "✓", the shared chip.on style and aria-pressed (#2769).
func TestRulesChoicesShowTheChosenOne(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/rules")
	on := regexp.MustCompile(`<button[^>]*class="chip on"[^>]*aria-pressed="true"[^>]*>✓ `)
	for _, group := range []struct{ name, section string }{
		{"mode", `id="mode"`},
	} {
		i := strings.Index(body, group.section)
		if i < 0 {
			t.Fatalf("%s: group missing\n%s", group.name, body)
		}
		if !on.MatchString(body[i:]) {
			t.Errorf("%s: chosen option lacks ✓, chip on or aria-pressed", group.name)
		}
	}
	if strings.Contains(body, `aria-pressed="false"`) && strings.Contains(body, `class="chip" aria-pressed="false">✓`) {
		t.Error("an option that is off shows ✓")
	}
}

// A post with rule lines reads outside_paths ticked (#1026): parsePolicy
// reads the box.
func TestAdvancedShowsOutsidePaths(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("n=1&r1_outside=1&r1_then=reviewer_agent&default_then=agent_merges"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	p, problem := parsePolicy(r)
	if problem != "" || len(p.Rules) != 1 || !p.Rules[0].When.OutsidePaths {
		t.Fatalf("parsed %+v %q", p, problem)
	}
}

// Rules lists one plain sentence per rule line, in order, under "When
// tests pass:": the tests line is the "Always" line, not among them (#3036).
func TestRuleSentencesOnePerLine(t *testing.T) {
	t.Parallel()

	p, ok := mergerule.Preset("only_docs")
	if !ok {
		t.Fatal("no only_docs preset")
	}
	got := ruleSentences(p, false)
	if len(got) < 3 {
		t.Fatalf("too few sentences: %+v", got)
	}
	for _, s := range got {
		if s.CantMeet {
			t.Errorf("%q can't be met with approvers around", s.Text)
		}
		if strings.Contains(s.Text, "CI isn't green") {
			t.Errorf("the tests line is listed among the rest: %q", s.Text)
		}
	}
	if last := got[len(got)-1].Text; !strings.HasPrefix(last, "Everything else: ") {
		t.Errorf("last sentence = %q, want Everything else", last)
	}
	var merges bool
	for _, s := range got {
		merges = merges || strings.HasSuffix(s.Text, ": the builder merges it")
	}
	if !merges {
		t.Errorf("no line says the builder merges it: %+v", got)
	}
}

// Rules of the team's own (no preset) get a sentence each too, named by
// their name or what they check, and a line that needs a person when
// nobody else can approve says it can't be met.
func TestRuleSentencesOwnRulesAndCantMeet(t *testing.T) {
	t.Parallel()

	p := mergerule.Policy{
		Rules: []mergerule.Rule{
			{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
			{Name: "Risky files", When: mergerule.Cond{Touches: []string{"auth/**"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}},
			{When: mergerule.Cond{MaxLines: 50}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}},
			{Name: "Payments", When: mergerule.Cond{Touches: []string{"pay/**"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 2}},
		},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
	}
	got := ruleSentences(p, true)
	for i := range got {
		got[i].then, got[i].name, got[i].rule = mergerule.Outcome{}, "", 0
	}
	want := []ruleSentence{
		{Text: "Risky files: 2 reviewer agents", Title: "Risky files", Pill: "2 reviewer agents"},
		{Text: "Up to 50 lines: the builder merges it", Title: "Up to 50 lines", Pill: "The builder merges it"},
		{Text: "Payments: 2 people approve", Title: "Payments", Pill: "2 people approve", CantMeet: true},
		{Text: "Everything else: 1 reviewer agent", Title: "Everything else", Pill: "1 reviewer agent"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sentences = %+v, want %+v", got, want)
	}
	if again := ruleSentences(p, false); again[2].CantMeet {
		t.Errorf("a line is flagged as unmeetable with approvers around: %+v", again[2])
	}
}

// The page shows the sentences above the answer cards, and the old "don't
// match any of the answers above" text is gone.
func TestRulesPageListsEachLine(t *testing.T) {
	t.Parallel()

	srv, _, _ := mergeSite(t)
	page := getPage(t, srv.URL)
	i, j := strings.Index(page, `id="rule-lines"`), strings.Index(page, `id="merge-actions"`)
	if i < 0 || j < 0 || i > j {
		t.Fatalf("the lines aren't above the answer cards (%d, %d)", i, j)
	}
	for _, want := range []string{"When tests pass:", "Everything else"} {
		if !strings.Contains(page[i:j], want) {
			t.Errorf("lines block lacks %q", want)
		}
	}
	if strings.Contains(page, "don't match any of the answers above") {
		t.Error("the old own-rules text is still there")
	}
}

// Only the built-in rules' risky-files and security-alert lines change, and
// only when both ask 1 person; settings at levels that set, lock or keep a
// floor over the merge rules keep them as they are (#391).
func TestSoloRulesOnlyChangeTheBuiltInLines(t *testing.T) {
	t.Parallel()

	p, ok := riskyByReviewerAgent(mergerule.Default())
	if !ok {
		t.Fatal("the built-in rules weren't changed")
	}
	for i, r := range p.Rules {
		want := mergerule.Default().Rules[i].Then
		if r.Name == mergerule.LineRisky || r.Name == mergerule.LineAlerts {
			want = mergerule.Outcome{Kind: mergerule.ReviewerAgent}
		}
		if r.Then != want {
			t.Errorf("line %d (%s): %v, want %v", i+1, r.Name, r.Then, want)
		}
	}
	if d := mergerule.Default(); d.Rules[1].Then.Kind != mergerule.People {
		t.Error("the built-in rules were changed in place")
	}
	two, _ := mergerule.Preset("people_approve")
	two.Rules[1].Then.People = 2
	if _, ok := riskyByReviewerAgent(two); ok {
		t.Error("a risky-files line asking 2 people was changed")
	}

	_, app, _ := mergeSite(t)
	cfg := config.Default()
	server := serverLevelOf(cfg)
	if !app.serverDefaultRules("acme/app", repoIDRead{}, nil) {
		t.Fatal("nothing saved, levels off: not the built-in rules")
	}
	eff, err := levels.Resolve(levels.Chain{}, server)
	if err != nil {
		t.Fatal(err)
	}
	if !app.serverDefaultRules("acme/app", repoIDRead{}, &levelsRead{eff: eff}) {
		t.Error("nothing set at levels: not the built-in rules")
	}
	org := mergerule.Default()
	eff, err = levels.Resolve(levels.Chain{Org: &levels.Level{Ref: levels.Ref{Kind: levels.Org, ID: "1", Name: "acme"}, Settings: map[levels.Setting]levels.Entry{levels.Merge: {Value: org}}}}, server)
	if err != nil {
		t.Fatal(err)
	}
	if app.serverDefaultRules("acme/app", repoIDRead{}, &levelsRead{eff: eff}) {
		t.Error("rules saved for the organization counted as the built-in ones")
	}
	// A repository ID that can't be read: counts as saved (fail closed).
	if app.serverDefaultRules("acme/app", repoIDRead{byID: true}, nil) {
		t.Error("an unreadable repository ID counted as nothing saved")
	}
}

// #1769: on Rules › What's on now, a rule holding a file pattern Mergepace
// can't read (an unclosed "[", a trailing "\\") is marked "This pattern
// can't be read: fix it" with the pattern and the link to that rule on
// Customize; a readable rule shows none, and the rule still lets nothing
// merge. A "Needs no tests" pattern that can't be read is marked too.
func TestRulesMarksUnreadablePattern(t *testing.T) {
	t.Parallel()
	site, app := connectorApp(t, "admin")
	app.Settings.Base.Merge = mergerule.Policy{
		Rules: []mergerule.Rule{
			{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
			{Name: "Docs", When: mergerule.Cond{Touches: []string{"docs/**", "docs/[x"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}},
			{Name: "Web", When: mergerule.Cond{Touches: []string{"web/[a-z]*.ts"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}},
			{Name: "Keys", When: mergerule.Cond{OnlyIn: []string{`keys\`}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}},
		},
		Default:      mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		NeedsNoTests: []string{"assets/**", "notes/[b"},
	}
	browser, _ := signIn(t, site, "good")
	_, rules := get(t, browser, site.URL+"/r/acme/app/rules")
	for _, want := range []string{
		`<span class="ui-row-title">Docs</span><span class="ui-row-line">This pattern can&#39;t be read: a file pattern in this rule has a typo.</span></div><div class="ui-row-side"><span class="ui-pill warn">1 reviewer agent</span><a class="button ui-act" href="/r/acme/app/rules/customize#line-2">Fix it</a>`,
		`<span class="ui-row-title">Keys</span><span class="ui-row-line">This pattern can&#39;t be read: a file pattern in this rule has a typo.</span></div><div class="ui-row-side"><span class="ui-pill warn">The builder merges it</span><a class="button ui-act" href="/r/acme/app/rules/customize#line-4">Fix it</a>`,
		`Needs no tests: <code>notes/[b</code> <span class="warn">This pattern can't be read: <a href="/docs/reference/settings-file">fix it</a>`,
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("Rules lacks %q\n%s", want, rules)
		}
	}
	if n := strings.Count(rules, "This pattern can"); n != 3 {
		t.Errorf("%d marks, want 3 (the readable rule, pattern and Everything else show none)", n)
	}
	for _, bad := range []string{`line-3"`, "<code>assets/**</code>", "<code>web/[a-z]*.ts</code>"} {
		if strings.Contains(rules, bad) {
			t.Errorf("a readable pattern is marked: %q", bad)
		}
	}
	// The link opens that rule on Customize.
	_, custom := get(t, browser, site.URL+"/r/acme/app/rules/customize")
	for n, name := range map[int]string{2: "Docs", 4: "Keys"} {
		i := strings.Index(custom, fmt.Sprintf(`id="line-%d"`, n))
		j := strings.Index(custom[max(i, 0):], "</li>")
		if i < 0 || j < 0 || !strings.Contains(custom[i:i+j], name+":") {
			t.Errorf("Customize's #line-%d isn't the %s rule", n, name)
		}
	}
	// Fail closed: the rule still lets nothing merge.
	d := app.Settings.Base.Merge.Decide(mergerule.Facts{Files: []string{"docs/a.md"}, CI: mergerule.Passing, Approvals: 3})
	if d.Allowed || d.Rule != 2 || d.Outcome.Kind != mergerule.Never {
		t.Errorf("the unreadable rule decided %+v", d)
	}
}

// #1769: the "fix it" number follows Customize's lines, which for an admin
// put the tests line first (customizeStart): a rule above a tests line
// lower down, or in rules without one, moves down by one; for others, and
// for rules below the tests line, the number is the rule's own.
func TestMarkUnreadableFollowsCustomize(t *testing.T) {
	t.Parallel()
	tests := mergerule.Rule{When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}
	bad := mergerule.Rule{Name: "Bad", When: mergerule.Cond{Touches: []string{"a/["}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	ok := mergerule.Rule{Name: "Fine", When: mergerule.Cond{Touches: []string{"b/**"}}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	for _, c := range []struct {
		name  string
		rules []mergerule.Rule
		moved bool
		want  int
	}{
		{"tests first", []mergerule.Rule{tests, ok, bad}, false, 3},
		{"above the tests line, admin", []mergerule.Rule{bad, tests}, true, 2},
		{"above the tests line, not admin", []mergerule.Rule{bad, tests}, false, 1},
		{"below the tests line, admin", []mergerule.Rule{ok, tests, bad}, true, 3},
		{"no tests line, admin", []mergerule.Rule{ok, bad}, true, 3},
	} {
		p := mergerule.Policy{Rules: c.rules, Default: mergerule.Outcome{Kind: mergerule.Never}}
		lines := ruleSentences(p, false)
		markUnreadable(lines, p, c.moved)
		marked := 0
		for _, l := range lines {
			if l.Unreadable == "" {
				continue
			}
			marked++
			if l.Unreadable != "a/[" || l.Line != c.want {
				t.Errorf("%s: marked %q at line %d, want a/[ at %d", c.name, l.Unreadable, l.Line, c.want)
			}
		}
		if marked != 1 {
			t.Errorf("%s: %d lines marked, want 1", c.name, marked)
		}
	}
}

// #2999: one check, three places that agree. A rule needing 2 reviewer
// agents while only Mergepace's own starts can approve is a problem on
// Setup, flagged "Can't be met now · Fix it" on Rules › What's on now (its
// Fix it opening Setup's fix, the Agents tab's keys) and hinted under the
// count on Customize. A reviewer key or a trusted reviewer account makes
// all three quiet; a builder's key doesn't; rules needing 1 show nothing.
func TestReviewersShortSameOnSetupRulesAndCustomize(t *testing.T) {
	t.Parallel()
	const setupTitle = "A merge rule needs 2 reviewer agents, but Mergepace&#39;s own starts count as one"
	const flag = `Can&#39;t be met now.</span></div><div class="ui-row-side"><span class="ui-pill warn">2 reviewer agents</span><a class="button ui-act" href="/r/acme/app/agents?open=addagent">Fix it</a>`
	const hint = `Your agents can give 1 review that counts here. With 2, these pull requests wait for a person. <a href="/r/acme/app/agents?open=addagent">Fix it</a>`
	for _, c := range []struct {
		name    string
		most    int
		key     string // "", "reviewer", "builder"
		trusted bool
		short   bool
	}{
		{"one reviewer agent", 1, "", false, false},
		{"two, no other reviewer", 2, "", false, true},
		{"two, a builder's key", 2, "builder", false, true},
		{"two, a reviewer key", 2, "reviewer", false, false},
		{"two, a trusted reviewer account", 2, "", true, false},
	} {
		site, app := connectorApp(t, "admin")
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
		app.Settings.Base.Merge = mergerule.Policy{
			Rules: []mergerule.Rule{
				{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
				{Name: "Risky files", When: mergerule.Cond{Touches: []string{"auth/**"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: c.most}},
			},
			Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1},
		}
		if c.trusted {
			app.Settings.Base.Merge.Reviewers = []string{"review-bot[bot]"}
		}
		now := time.Now()
		app.Tokens, _ = agenttoken.NewSigner(testKey)
		if c.key != "" {
			_, k, _ := app.Tokens.Make("acme/app", "octo", now)
			if c.key == "builder" {
				k.Role = agenttoken.RoleBuilder
			}
			app.Issued.Add(k, now)
		}
		browser, _ := signIn(t, site, "good")
		_, setup := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup")
		_, rules := get(t, browser, site.URL+"/r/acme/app/rules")
		_, custom := get(t, browser, site.URL+"/r/acme/app/rules/customize")
		got := []bool{strings.Contains(setup, setupTitle), strings.Contains(rules, flag), strings.Contains(custom, hint)}
		for i, where := range []string{"Setup", "What's on now", "Customize"} {
			if got[i] != c.short {
				t.Errorf("%s: %s flags it %v, want %v", c.name, where, got[i], c.short)
			}
		}
		if n := strings.Count(rules, "Can&#39;t be met now"); c.short && n != 1 {
			t.Errorf("%s: %d lines flagged on What's on now, want only the 2-reviewer line\n%s", c.name, n, rules)
		}
		if n := strings.Count(custom, "review that counts here"); c.short && n != 1 {
			t.Errorf("%s: %d hints on Customize, want only under the 2-reviewer line\n%s", c.name, n, custom)
		}
	}
}

// #2999: while a line is being edited to ask for 2 reviewer agents (the
// rules in force ask for 1), Customize hints under the count, and a save
// is still allowed (the hint only informs); back to 1, the hint goes. A
// reviewer key keeps it quiet.
func TestCustomizeReviewersHintWhileEditing(t *testing.T) {
	t.Parallel()
	const hint = "Your agents can give 1 review that counts here. With 2, these pull requests wait for a person."
	for _, withKey := range []bool{false, true} {
		site, app := connectorApp(t, "admin")
		app.Settings.Base.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}}
		if withKey {
			now := time.Now()
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			_, k, _ := app.Tokens.Make("acme/app", "octo", now)
			app.Issued.Add(k, now)
		}
		browser, _ := signIn(t, site, "good")
		page := customizePage(t, browser, site.URL)
		if strings.Contains(page, hint) {
			t.Fatalf("key %v: hint for 1 reviewer agent\n%s", withKey, page)
		}
		v := customizeFields(t, page)
		v.Set("default_then", "reviewer")
		v.Set("default_then_reviewer", "2")
		_, b := postCustomize(t, browser, site.URL, v, "preview")
		if got := strings.Contains(b, `id="short-else"`) && strings.Contains(b, hint); got == withKey {
			t.Errorf("key %v: hint shown %v while editing to 2\n%s", withKey, got, b)
		}
		if withKey {
			continue
		}
		resp, b := postCustomize(t, browser, site.URL, v, "save")
		if resp.StatusCode >= 400 {
			t.Fatalf("save refused: %d\n%s", resp.StatusCode, b)
		}
		if got := savedMerge(app); got == nil || got.Default.ReviewersNeeded() != 2 {
			t.Errorf("not saved: %+v", got)
		}
		v.Set("default_then_reviewer", "1")
		if _, b := postCustomize(t, browser, site.URL, v, "preview"); strings.Contains(b, hint) {
			t.Errorf("hint for 1 reviewer agent after editing back\n%s", b)
		}
	}
}

// The "Always" line is there, "Fixed on this server" with it, only while a
// tests line really is in force: not when lock.merge is open or the floor
// has no such line. Its own-rules CI-not-green line that doesn't say never
// is listed next to it, not under "When tests pass:". The block has its
// heading (#3196).
func TestRulesWhatsOnNowAlwaysLine(t *testing.T) {
	t.Parallel()

	testsLine := mergerule.Rule{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}
	noTests := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Risky files", When: mergerule.Cond{Touches: []string{"auth/**"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}}, Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	withTests := mergerule.Policy{Rules: append([]mergerule.Rule{testsLine}, noTests.Rules...), Default: noTests.Default}
	softCI := mergerule.Policy{Rules: []mergerule.Rule{{When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}}, Default: noTests.Default}

	for _, c := range []struct {
		name         string
		lock         config.Lock
		rules        mergerule.Policy
		guard, byLck bool
	}{
		{name: "default floor", lock: config.DefaultLock(), rules: noTests, guard: true, byLck: true},
		{name: "floor without the tests line", lock: config.Lock{Merge: config.MergeLock{Mode: config.LockStricter, Floor: noTests}}, rules: noTests},
		{name: "open, rules without it", lock: config.Lock{Merge: config.MergeLock{Mode: config.LockOpen}}, rules: noTests},
		{name: "open, own tests line", lock: config.Lock{Merge: config.MergeLock{Mode: config.LockOpen}}, rules: withTests, guard: true},
	} {
		srv, app, _ := mergeSite(t)
		app.Config.Lock = c.lock
		v := app.answersViewFor(context.Background(), "acme/app", c.rules, true, false, false)
		if v.Guard != c.guard || v.GuardServer != c.byLck {
			t.Errorf("%s: guard %v, server %v; want %v, %v", c.name, v.Guard, v.GuardServer, c.guard, c.byLck)
		}
		app.Settings.Base.Merge = c.rules
		page := getPage(t, srv.URL)
		i := strings.Index(page, `id="rule-lines"`)
		j := strings.Index(page, `id="merge-actions"`)
		if i < 0 || j < i {
			t.Fatalf("%s: no lines block", c.name)
		}
		block := page[i:j]
		if !strings.Contains(block, "What's on now") && !strings.Contains(block, "What&#39;s on now") {
			t.Errorf("%s: no heading", c.name)
		}
		if got := strings.Contains(block, "Always:"); got != c.guard {
			t.Errorf("%s: Always shown %v, want %v", c.name, got, c.guard)
		}
		if got := strings.Contains(block, "Fixed on this server"); got != c.byLck {
			t.Errorf("%s: From server shown %v, want %v", c.name, got, c.byLck)
		}
	}

	got := ruleSentences(softCI, false)
	if len(got) != 2 || !got[0].Before || !strings.HasPrefix(got[0].Text, "CI isn't green: 1 reviewer agent") || got[1].Before {
		t.Fatalf("sentences = %+v", got)
	}
	srv, app, _ := mergeSite(t)
	app.Settings.Base.Merge = softCI
	page := getPage(t, srv.URL)
	i := strings.Index(page, `ui-row-title">CI isn&#39;t green`)
	if w := strings.Index(page, "When tests pass:"); i < 0 || w < i {
		t.Errorf("the CI-not-green line (%d) isn't above \"When tests pass:\" (%d)", i, w)
	}
}

// ---- Rule lines are edited only in Customize (#3225) ----

// ownLines saves rule lines of the repository's own (a preset changed by
// hand, with a line added and a stricter last line), so a grid would have
// shown fields for each, and returns them as saved.
func ownLines(t *testing.T, app *Server) mergerule.Policy {
	t.Helper()
	p, _ := mergerule.Preset("people_approve")
	p.Rules = append(p.Rules, mergerule.Rule{Name: "Migrations", When: mergerule.Cond{Touches: []string{"migrations/**"}, MaxLines: 40},
		Then: mergerule.Outcome{Kind: mergerule.People, People: 2}})
	p.Default = mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}
	p.Preset = ""
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
	st, _ := app.Settings.Get("acme/app")
	return *st.Merge
}

// rulesFormFields are the names of the fields a person can change in
// #rules-form (every fold open: folds hide nothing from the markup).
func rulesFormFields(t *testing.T, body string) []string {
	t.Helper()
	i := strings.Index(body, `id="rules-form"`)
	if i < 0 {
		t.Fatalf("no rules form:\n%s", body)
	}
	form := body[i:]
	form = form[:strings.Index(form, "</form>")]
	var names []string
	for _, f := range regexp.MustCompile(`<(?:input|select|textarea)\b[^>]*>`).FindAllString(form, -1) {
		if strings.Contains(f, `type="hidden"`) {
			continue
		}
		if m := regexp.MustCompile(`name="([^"]*)"`).FindStringSubmatch(f); m != nil {
			names = append(names, m[1])
		}
	}
	return names
}

// Rules shows no rule-line fields: What's on now has "Change who may merge",
// and the rules form keeps only trusted reviewers, "Only another person's
// approval counts", agent checks and the brake.
func TestRulesShowsNoLineFields(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	p := ownLines(t, app)
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	if !strings.Contains(body, `<a class="button primary" id="change-merge" href="/r/acme/app/rules/merge">Change who may merge</a>`) || strings.Contains(body, "Change in Customize") {
		t.Errorf("What's on now has no filled Change who may merge, or still says Change in Customize:\n%s", body)
	}
	got := rulesFormFields(t, body)
	want := []string{"review_other_person", "reviewers", "approval_carries_over", "agent_checks", "max_per_hour", "stop_after_break", "auto_revert", "fresh_base", "standalone_folders", "linked_folders"}
	if !slices.Equal(got, want) {
		t.Errorf("fields on Rules %q, want %q", got, want)
	}
	// The grid had 13 fields a line (name, two pattern boxes, labels, two
	// sizes, CI, security, author, outside, then, people, reviewer
	// agents) and 3 for the last line: 10 fields are left of them all.
	if grid := len(p.Rules)*13 + 3; len(got) != len(want) || grid < 13 {
		t.Errorf("%d fields left, want %d (the grid's %d gone)", len(got), len(want), grid)
	}
	for _, re := range []string{`name="r\d+_`, `name="default_`, `name="n"`, `name="preset"`, `value="preset:`, `value="add"`, `value="delete:`} {
		if regexp.MustCompile(re).MatchString(body) {
			t.Errorf("Rules still has %s", re)
		}
	}
}

// On the built-in rules where nobody else can approve, What's on now says
// risky files need a reviewer agent, as every decision does, and no longer
// "1 person · Can't be met now" (#3271). Saved rules keep their words.
func TestRulesWhatsOnNowSoloRisky(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	b := getPage(t, srv.URL)
	i := strings.Index(b, `id="rule-lines"`)
	j := strings.Index(b, `id="merge-actions"`)
	if i < 0 || j < i {
		t.Fatalf("no rule lines:\n%s", b)
	}
	lines := b[i:j]
	if !strings.Contains(lines, "Risky files need a reviewer agent here, because nobody else can approve.") || strings.Contains(lines, "Risky files: 1 person approves") {
		t.Errorf("What's on now doesn't ask a reviewer agent for risky files:\n%s", lines)
	}
	// Somebody else can approve: the line says 1 person again.
	srv, app, _ = mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo", "dana"}, nil }
	b = getPage(t, srv.URL)
	if i = strings.Index(b, `id="rule-lines"`); strings.Contains(b[i:], "Risky files need a reviewer agent here") {
		t.Errorf("with another approver the line must not change")
	}
}

// Rules names an unnamed line in plain words: no glob shows on What's on
// now (#4137).
func TestRuleSentencesUsePlainNames(t *testing.T) {
	t.Parallel()
	p := mergerule.Policy{
		Rules: []mergerule.Rule{
			{When: mergerule.Cond{Touches: []string{"deploy/**", "internal/access/**", "**/*.sql", "a/**", "b/**", "c/**"}}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}},
			{When: mergerule.Cond{OnlyIn: []string{"docs/**"}, MaxLines: 300}, Then: mergerule.Outcome{Kind: mergerule.AgentMerges}},
			{When: mergerule.Cond{Alerts: mergerule.HasAlerts}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}},
		},
		Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
	}
	var titles []string
	for _, l := range ruleSentences(p, false) {
		titles = append(titles, l.Title)
		if strings.Contains(l.Text, "*") {
			t.Errorf("a glob shows: %q", l.Text)
		}
	}
	want := []string{"Changes to deploy/, internal/access/ and 4 more", "Only changes in docs/, up to 300 lines", "A security alert is open", "Everything else"}
	if !slices.Equal(titles, want) {
		t.Errorf("titles = %q, want %q", titles, want)
	}
}

// A pattern that isn't a plain folder or file is never guessed at.
func TestPlainGlobDoesNotGuess(t *testing.T) {
	t.Parallel()
	for g, want := range map[string]string{
		"deploy/**": "deploy/", "**/*.sql": ".sql files", "web/[a-z]*.ts": "files matching a pattern",
		"src/?x/**": "files matching a pattern", "a/*/b": "files matching a pattern",
	} {
		if got := plainGlob(g); got != want {
			t.Errorf("plainGlob(%q) = %q, want %q", g, got, want)
		}
	}
}

// Tool names show to server admins only (#3246): everyone else reads
// "Reviewer agents can also approve through Mergepace".
func TestRulesHidesToolNamesFromOthers(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	_, admin := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	if !strings.Contains(admin, "Reviewer agents can also approve through Mergepace (<code>approve_pr</code>") {
		t.Errorf("a server admin doesn't see the tool name")
	}
	app.Hosted = true // nobody is listed as a server admin
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules")
	if !strings.Contains(body, "Reviewer agents can also approve through Mergepace:") {
		t.Errorf("Rules lacks the plain sentence")
	}
	if strings.Contains(body, "approve_pr") || strings.Contains(body, "mergepace approve") {
		t.Errorf("Rules names a tool to someone who doesn't run the server")
	}
}
