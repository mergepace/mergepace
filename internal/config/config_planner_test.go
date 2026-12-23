package config

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// planner and planner_daily load from the file; the file refuses values
// Mergepace can't read, and a value that gets in anyway counts as off, or
// as the default number (never higher).
func TestPlannerSettings(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.PlannerLevel() != PlannerOff || c.PlannerDailyStarts() != DefaultPlannerDaily || DefaultPlannerDaily != 20 {
		t.Fatalf("defaults: %q, %d", c.PlannerLevel(), c.PlannerDailyStarts())
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("planner: Questions_And_Plans\nplanner_daily: 12\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.PlannerLevel() != PlannerQuestionsAndPlans || c.PlannerDailyStarts() != 12 {
		t.Fatalf("loaded: %q, %d", c.PlannerLevel(), c.PlannerDailyStarts())
	}
	for _, v := range []string{"maybe", "", "everything", "al l"} {
		bad := Default()
		bad.Planner = v
		if bad.PlannerLevel() != PlannerOff || PlannerRank(v) != 0 {
			t.Errorf("%q counts as %q, want off", v, bad.PlannerLevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "planner must be one of") {
			t.Errorf("%q: %v, want refused", v, err)
		}
	}
	for _, n := range []int{0, -1, 51, 1000} {
		bad := Default()
		bad.PlannerDaily = n
		if bad.PlannerDailyStarts() != DefaultPlannerDaily {
			t.Errorf("%d counts as %d, want the default", n, bad.PlannerDailyStarts())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "planner_daily") {
			t.Errorf("%d: %v, want refused", n, err)
		}
	}
	for _, n := range []int{1, 50} {
		ok := Default()
		ok.PlannerDaily = n
		if ok.PlannerDailyStarts() != n || ok.Validate() != nil {
			t.Errorf("%d: refused or changed", n)
		}
	}
	if PlannerRank(PlannerAll) <= PlannerRank(PlannerQuestionsAndPlans) || PlannerRank(PlannerQuestionsAndPlans) <= PlannerRank(PlannerQuestions) {
		t.Error("ranks out of order")
	}
}

// plan_label and planner_follow_up_tasks load from the file, with the
// defaults plan and false; the plan label has the question label's checks
// and must differ from it and from the other task labels.
func TestPlanLabelAndFollowUpTasks(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.Tasks.PlanLabel != "plan" || c.PlannerFollowUpTasks {
		t.Fatalf("defaults: %q, %v", c.Tasks.PlanLabel, c.PlannerFollowUpTasks)
	}
	p := filepath.Join(t.TempDir(), FileName)
	load := func(yml string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(p, []byte(yml), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	c, err := load("tasks:\n  plan_label: \" to-plan \"\nplanner_follow_up_tasks: true\n")
	if err != nil || c.Tasks.PlanLabel != "to-plan" || !c.PlannerFollowUpTasks {
		t.Fatalf("loaded %q, %v, err %v", c.Tasks.PlanLabel, c.PlannerFollowUpTasks, err)
	}
	for name, yml := range map[string]string{
		"empty":       "tasks:\n  plan_label: \"\"\n",
		"spaces":      "tasks:\n  plan_label: \"  \"\n",
		"too long":    "tasks:\n  plan_label: " + strings.Repeat("p", 51) + "\n",
		"comma":       "tasks:\n  plan_label: \"a,b\"\n",
		"hidden":      "tasks:\n  plan_label: \"pl\\u200ban\"\n",
		"task label":  "tasks:\n  plan_label: Agent-Ready\n",
		"urgent":      "tasks:\n  plan_label: agent-urgent\n",
		"strong":      "tasks:\n  plan_label: agent-strong\n",
		"light":       "tasks:\n  plan_label: agent-light\n",
		"question":    "tasks:\n  plan_label: Needs-Answer\n",
		"same as new": "tasks:\n  label: plan\n",
	} {
		if _, err := load(yml); err == nil || !strings.Contains(err.Error(), "plan_label") {
			t.Errorf("%s: err %v, want a plan_label error", name, err)
		}
	}
	// The question label must differ from the plan label too.
	if _, err := load("tasks:\n  question_label: plan\n"); err == nil || !strings.Contains(err.Error(), "plan_label") {
		t.Errorf("question label named like the plan label: %v", err)
	}
	if _, err := load("planner_follow_up_tasks: maybe\n"); err == nil {
		t.Error("planner_follow_up_tasks: maybe was read")
	}
	if _, err := load("tasks:\n  plan_label: " + strings.Repeat("é", 50) + "\n"); err != nil {
		t.Fatalf("50 characters refused: %v", err)
	}
}

// qa, qa_url and security load from the file (#5348): off by default,
// the file refuses values Mergepace can't read and a qa_url that isn't an
// https:// address (saying what to do next), and a value that gets in
// anyway counts as off, or as no address.
func TestQAAndSecuritySettings(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.QALevel() != QAOff || c.SecurityLevel() != SecurityOff || c.QAAddress() != "" {
		t.Fatalf("defaults: %q, %q, %q", c.QALevel(), c.SecurityLevel(), c.QAAddress())
	}
	if !slices.Equal(QALevels, []string{"off", "after_deploy", "daily"}) || !slices.Equal(SecurityLevels, []string{"off", "weekly", "risky_merges"}) {
		t.Fatalf("levels %v %v", QALevels, SecurityLevels)
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("qa: After_Deploy\nqa_url: https://staging.example.com/app\nsecurity: risky_merges\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.QALevel() != QAAfterDeploy || c.QAAddress() != "https://staging.example.com/app" || c.SecurityLevel() != SecurityRiskyMerges {
		t.Fatalf("loaded: %q, %q, %q", c.QALevel(), c.QAAddress(), c.SecurityLevel())
	}
	for _, v := range []string{"maybe", "", "on", "weekly", "after deploy"} {
		bad := Default()
		bad.QA = v
		if bad.QALevel() != QAOff || KnownQA(v) {
			t.Errorf("qa %q counts as %q, want off", v, bad.QALevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "qa must be one of off, after_deploy, daily") {
			t.Errorf("qa %q: %v, want refused", v, err)
		}
	}
	for _, v := range []string{"maybe", "", "on", "daily", "risky"} {
		bad := Default()
		bad.Security = v
		if bad.SecurityLevel() != SecurityOff || KnownSecurity(v) {
			t.Errorf("security %q counts as %q, want off", v, bad.SecurityLevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "security must be one of off, weekly, risky_merges") {
			t.Errorf("security %q: %v, want refused", v, err)
		}
	}
	const next = "leave qa_url out to use the address of your deploys"
	for v, want := range map[string]string{
		"http://staging.example.com/":                              "must be a full https:// address",
		"staging.example.com":                                      "must be a full https:// address",
		"https://":                                                 "must be a full https:// address",
		"javascript:alert(1)":                                      "must be a full https:// address",
		"https://bob:secret@app.example.com/":                      "can't hold a user name or password",
		"https://app.example.com/ x":                               "a space, line break or other invisible character",
		" https://app.example.com/":                                "a space, line break or other invisible character",
		"https://app.example.com/\u200b":                           "a space, line break or other invisible character",
		"https://app.example.com/" + strings.Repeat("a", MaxQAURL): "longer than 2000 characters",
	} {
		bad := Default()
		bad.QAURL = v
		if bad.QAAddress() != "" {
			t.Errorf("%q in force as %q, want none", v, bad.QAAddress())
		}
		err := bad.Validate()
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), next) {
			t.Errorf("%q: %v, want %q and what to do next", v, err, want)
		}
		if err != nil && strings.Contains(v, "secret") && strings.Contains(err.Error(), "secret") {
			t.Errorf("the error repeats the address: %v", err)
		}
	}
	for _, v := range []string{"", "https://app.example.com", "https://10.0.0.5:8443/login?x=1", "HTTPS://App.Example.com/"} {
		ok := Default()
		ok.QAURL = v
		if err := ok.Validate(); err != nil || ok.QAAddress() != v {
			t.Errorf("%q: %v, in force %q", v, err, ok.QAAddress())
		}
	}
}

// improver and improver_daily load from the file (#2407); the file refuses
// values Mergepace can't read, and a value that gets in anyway counts as
// off, or as the default number (never higher).
func TestImproverSettings(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.ImproverLevel() != ImproverOff || c.ImproverDailyStarts() != DefaultImproverDaily || DefaultImproverDaily != 4 {
		t.Fatalf("defaults: %q, %d", c.ImproverLevel(), c.ImproverDailyStarts())
	}
	if !slices.Equal(ImproverLevels, []string{"off", "daily", "every_6h"}) {
		t.Fatalf("levels %v", ImproverLevels)
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("improver: Every_6h\nimprover_daily: 12\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.ImproverLevel() != ImproverEvery6Hours || c.ImproverDailyStarts() != 12 {
		t.Fatalf("loaded: %q, %d", c.ImproverLevel(), c.ImproverDailyStarts())
	}
	for _, v := range []string{"maybe", "", "hourly", "every 6h", "on"} {
		bad := Default()
		bad.Improver = v
		if bad.ImproverLevel() != ImproverOff || KnownImprover(v) {
			t.Errorf("%q counts as %q, want off", v, bad.ImproverLevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "improver must be one of") {
			t.Errorf("%q: %v, want refused", v, err)
		}
	}
	for _, n := range []int{0, -1, 51, 1000} {
		bad := Default()
		bad.ImproverDaily = n
		if bad.ImproverDailyStarts() != DefaultImproverDaily {
			t.Errorf("%d counts as %d, want the default", n, bad.ImproverDailyStarts())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "improver_daily") {
			t.Errorf("%d: %v, want refused", n, err)
		}
	}
	for _, n := range []int{1, 50} {
		ok := Default()
		ok.ImproverDaily = n
		if ok.ImproverDailyStarts() != n || ok.Validate() != nil {
			t.Errorf("%d: refused or changed", n)
		}
	}
}

// ideas: ask by default, ask or decide in the file, anything else counts
// as ask (fail closed) and is refused when loaded (#2648).
func TestIdeasSetting(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.IdeasLevel() != IdeasAsk || c.Ideas != IdeasAsk {
		t.Fatalf("default: %q", c.IdeasLevel())
	}
	if !slices.Equal(IdeasLevels, []string{"ask", "decide"}) {
		t.Fatalf("levels %v", IdeasLevels)
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("ideas: Decide \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.IdeasLevel() != IdeasDecide {
		t.Fatalf("loaded: %q", c.IdeasLevel())
	}
	empty := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(empty, []byte("planner: all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(empty); err != nil || c.IdeasLevel() != IdeasAsk {
		t.Fatalf("left out: %v, %q; want ask", err, c.IdeasLevel())
	}
	for _, v := range []string{"maybe", "", "yes", "decides", "agents"} {
		bad := Default()
		bad.Ideas = v
		if bad.IdeasLevel() != IdeasAsk || KnownIdeas(v) {
			t.Errorf("%q counts as %q, want ask", v, bad.IdeasLevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "ideas must be one of") {
			t.Errorf("%q: %v, want refused", v, err)
		}
	}
}

// suggestions.apply is auto by default, loads from the file (try too),
// refuses a value it doesn't know (naming the key), counts one it can't
// read as ask, and lock: takes it as open, locked or stricter (ask, then
// auto, then try).
func TestSuggestionsApply(t *testing.T) {
	t.Parallel()

	if c := Default(); c.SuggestionsApply() != SuggestionsAuto || c.Validate() != nil {
		t.Fatalf("default: %q, err %v", c.SuggestionsApply(), c.Validate())
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("suggestions:\n  apply: ask\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.SuggestionsApply(); got != SuggestionsAsk {
		t.Fatalf("loaded %q, want ask", got)
	}
	for _, v := range []string{"", "always", "on", "yes"} {
		c := Default()
		c.Suggestions.Apply = v
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "suggestions.apply") {
			t.Errorf("%q: err %v, want a suggestions.apply error", v, err)
		}
		if got := c.SuggestionsApply(); got != SuggestionsAsk {
			t.Errorf("%q counts as %q, want ask", v, got)
		}
	}
	if got := CleanSuggestions(" AUTO "); got != SuggestionsAuto {
		t.Errorf("written with capitals and spaces: %q", got)
	}
	if err := os.WriteFile(p, []byte("suggestions:\n  apply: sometimes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "suggestions.apply") {
		t.Errorf("file with an unknown value: %v", err)
	}

	var l struct {
		Lock Lock `yaml:"lock"`
	}
	if err := yaml.Unmarshal([]byte("lock:\n  suggestions.apply: {mode: locked}\n"), &l); err != nil {
		t.Fatal(err)
	}
	if got := l.Lock.Mode("suggestions.apply"); got != LockLocked {
		t.Fatalf("lock mode %q, want locked", got)
	}
	for _, name := range []string{"suggestions.apply", "suggestions.ranges"} {
		if err := yaml.Unmarshal([]byte("lock:\n  "+name+": {mode: stricter}\n"), &l); err != nil || l.Lock.Mode(name) != LockStricter {
			t.Errorf("lock.%s stricter: %v, mode %q", name, err, l.Lock.Mode(name))
		}
	}
	if err := os.WriteFile(p, []byte("suggestions:\n  apply: try\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err := Load(p); err != nil || c.SuggestionsApply() != SuggestionsTry {
		t.Errorf("file with try: %q, %v", c.SuggestionsApply(), err)
	}
	if !slices.Equal(SuggestionsLevels, []string{SuggestionsAsk, SuggestionsAuto, SuggestionsTry}) {
		t.Errorf("order %v, want ask, auto, try (strictest first)", SuggestionsLevels)
	}
	for v, want := range map[string]bool{"ask": false, "auto": true, "try": true, " Try ": true, "always": false, "": false} {
		if got := SuggestionsAct(v); got != want {
			t.Errorf("SuggestionsAct(%q) = %v, want %v", v, got, want)
		}
	}
}

// pace.daily_starts goes up to 100,000; one more is refused and the message
// names the limit.
func TestDailyStartsLimit(t *testing.T) {
	t.Parallel()
	c := Default()
	c.Pace.DailyStarts = 100000
	if err := c.Validate(); err != nil {
		t.Fatalf("100,000: %v", err)
	}
	c.Pace.DailyStarts = 100001
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "100,000") {
		t.Fatalf("100,001: %v", err)
	}
	if Default().Pace.DailyStarts != 24 {
		t.Fatalf("default changed: %d", Default().Pace.DailyStarts)
	}
}
func TestDesignPaths(t *testing.T) {
	t.Parallel()
	def := []string{"docs/design/**"}
	if got := Default().DesignPaths(); !slices.Equal(got, def) {
		t.Fatalf("default: %v", got)
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("design:\n  paths: [\"specs/**\", \" rfcs/*.md \"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.DesignPaths(); !slices.Equal(got, []string{"specs/**", "rfcs/*.md"}) {
		t.Fatalf("loaded: %v", got)
	}
	var many []string
	for i := range 15 {
		many = append(many, "d"+strconv.Itoa(i)+"/**")
	}
	cases := map[string]struct {
		in   []string
		want []string
	}{
		"left out":    {nil, def},
		"blank":       {[]string{"", "  "}, def},
		"all invalid": {[]string{"/abs/**", "../up/**", "a[b", "x, y", strings.Repeat("a", 201)}, def},
		"drops bad":   {[]string{"/abs", "specs/**", "a[b"}, []string{"specs/**"}},
		"cut at 10":   {many, many[:10]},
	}
	for name, tc := range cases {
		var c Config
		c.Design.Paths = tc.in
		if got := c.DesignPaths(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

// triage and triage_daily load from the file (#5594): off and 4 by
// default; the file refuses values Mergepace can't read, saying what's
// allowed, and a value that gets in anyway counts as off, or as the
// default number (never higher).
func TestTriageSettings(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.TriageLevel() != TriageOff || c.TriageDailyStarts() != 4 || DefaultTriageDaily != 4 || MinTriageDaily != 1 || MaxTriageDaily != 50 {
		t.Fatalf("defaults: %q, %d", c.TriageLevel(), c.TriageDailyStarts())
	}
	if !slices.Equal(TriageLevels, []string{"off", "on"}) {
		t.Fatalf("levels %v", TriageLevels)
	}
	p := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(p, []byte("triage: On\ntriage_daily: 12\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.TriageLevel() != TriageOn || c.TriageDailyStarts() != 12 {
		t.Fatalf("loaded: %q, %d", c.TriageLevel(), c.TriageDailyStarts())
	}
	for _, v := range []string{"x", "", "yes", "true", "daily"} {
		bad := Default()
		bad.Triage = v
		if bad.TriageLevel() != TriageOff || KnownTriage(v) {
			t.Errorf("triage %q counts as %q, want off", v, bad.TriageLevel())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), `triage must be one of off, on, not "`+v+`"`) {
			t.Errorf("triage %q: %v, want refused", v, err)
		}
	}
	for _, n := range []int{-1, 0, 51, 1000} {
		bad := Default()
		bad.TriageDaily = n
		if bad.TriageDailyStarts() != DefaultTriageDaily {
			t.Errorf("%d counts as %d, want the default", n, bad.TriageDailyStarts())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "triage_daily must be from 1 to 50 (the default is 4)") {
			t.Errorf("%d: %v, want refused", n, err)
		}
	}
	if err := os.WriteFile(p, []byte("triage: maybe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "triage must be one of off, on") {
		t.Errorf("a server file with triage: maybe: %v, want refused", err)
	}
	for _, n := range []int{1, 50} {
		ok := Default()
		ok.TriageDaily = n
		if ok.TriageDailyStarts() != n || ok.Validate() != nil {
			t.Errorf("%d: %d, %v", n, ok.TriageDailyStarts(), ok.Validate())
		}
	}
}

// planner_skip_limit loads from the file, defaults to 5, 0 turns it off, and
// the file refuses a number outside 0 to 50 (a value in memory outside it
// counts as the default, never as off).
func TestPlannerSkipLimit(t *testing.T) {
	t.Parallel()
	c := Default()
	if c.PlannerSkipLimitValue() != 5 || DefaultPlannerSkipLimit != 5 {
		t.Fatalf("default %d", c.PlannerSkipLimitValue())
	}
	p := filepath.Join(t.TempDir(), ".mergepace.yml")
	if err := os.WriteFile(p, []byte("planner_skip_limit: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil || c.PlannerSkipLimitValue() != 0 {
		t.Fatalf("off: %d, %v", c.PlannerSkipLimitValue(), err)
	}
	for _, n := range []int{-1, MaxPlannerSkipLimit + 1} {
		bad := Default()
		bad.PlannerSkipLimit = n
		if bad.PlannerSkipLimitValue() != DefaultPlannerSkipLimit {
			t.Errorf("%d counts as %d, want the default", n, bad.PlannerSkipLimitValue())
		}
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "planner_skip_limit") {
			t.Errorf("%d: %v", n, err)
		}
	}
}
