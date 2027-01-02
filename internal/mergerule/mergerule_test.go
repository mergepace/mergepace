package mergerule

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func facts() Facts {
	return Facts{Number: 7, Head: "abc", Files: []string{"web/app.ts"}, Lines: 40, CI: Passing, Alerts: 0, ByAgent: true}
}

// The older low_risk name still resolves, with the tests line moved first
// (#137): its rule numbers moved by one, and failing tests win over risky
// files.
func TestLowRiskPreset(t *testing.T) {
	p := mustPreset("low_risk")
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		change  func(*Facts)
		rule    int
		kind    string
		allowed bool
	}{
		{"small change waits for a reviewer agent", func(f *Facts) {}, 5, ReviewerAgent, false},
		{"reviewer agent approved", func(f *Facts) { f.Reviewers = []string{"reviewer-1"} }, 5, ReviewerAgent, true},
		{"docs only", func(f *Facts) { f.Files = []string{"docs/a.md", "README.md"} }, 4, AgentMerges, true},
		{"migration", func(f *Facts) { f.Files = append(f.Files, "db/migrations/0002.sql") }, 2, People, false},
		{"migration with two approvals", func(f *Facts) { f.Files = []string{"db/migrations/1.sql"}; f.Approvals = 2 }, 2, People, true},
		{"migration, CI red", func(f *Facts) { f.Files = []string{"db/migrations/1.sql"}; f.Approvals = 2; f.CI = NotPassing }, 1, Never, false},
		{"new risky file", func(f *Facts) { f.Files = []string{".gitlab-ci.yml"} }, 2, People, false},
		{"alerts open", func(f *Facts) { f.Alerts = 2 }, 3, People, false},
		{"CI red", func(f *Facts) { f.CI = NotPassing }, 1, Never, false},
		{"CI not finished", func(f *Facts) { f.CI = "" }, 1, Never, false},
		{"big", func(f *Facts) { f.Lines = 900 }, 0, People, false},
		{"draft", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Draft = true }, 4, AgentMerges, false},
	}
	for _, c := range cases {
		f := facts()
		c.change(&f)
		d := p.Decide(f)
		if d.Rule != c.rule || d.Outcome.Kind != c.kind || d.Allowed != c.allowed || d.Why == "" {
			t.Errorf("%s: got rule %d %s allowed=%v (%s)", c.name, d.Rule, d.Outcome.Kind, d.Allowed, d.Why)
		}
		if !d.Allowed && d.Needs == "" {
			t.Errorf("%s: no next step", c.name)
		}
	}
}

// The default for repositories that never chose rules is the only_docs set
// (#137): tests not passing, risky files, security alert open, docs, then a
// reviewer agent.
func TestDefaultIsOnlyDocs(t *testing.T) {
	p := Default()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.Preset != "only_docs" {
		t.Fatalf("default preset %q", p.Preset)
	}
	a, same, ok := ReadBack(p)
	want := Answers{MergeOnlyDocs, Outcome{Kind: ReviewerAgent}, Outcome{Kind: People, People: 1}, []string{RiskyMarker}}
	if !ok || len(same) != 0 || !reflect.DeepEqual(a, want) {
		t.Fatalf("read back: %+v %v %v", a, same, ok)
	}
	cases := []struct {
		name    string
		change  func(*Facts)
		rule    int
		kind    string
		allowed bool
	}{
		{"small change waits for a reviewer agent", func(f *Facts) {}, 0, ReviewerAgent, false},
		{"reviewer agent approved", func(f *Facts) { f.Reviewers = []string{"reviewer-1"} }, 0, ReviewerAgent, true},
		{"docs only", func(f *Facts) { f.Files = []string{"docs/a.md", "README.md"} }, 5, AgentMerges, true},
		{"docs for its task", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Task = "#7" }, 5, AgentMerges, true},
		{"docs outside its task's Paths", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Task = "#7"; f.Outside = []string{"docs/a.md"} }, 4, ReviewerAgent, false},
		{"docs, task's Paths unread", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Task = "#7"; f.OutsideUnread = true }, 4, ReviewerAgent, false},
		{"outside, approved", func(f *Facts) { f.Task = "#7"; f.Outside = []string{"web/a.go"}; f.Reviewers = []string{"rev"} }, 4, ReviewerAgent, true},
		{"big docs", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Lines = 301 }, 0, ReviewerAgent, false},
		{"tests only aren't docs", func(f *Facts) { f.Files = []string{"web/app_test.go"} }, 0, ReviewerAgent, false},
		{"migration", func(f *Facts) { f.Files = append(f.Files, "db/migrations/0002.sql") }, 2, People, false},
		{"migration approved", func(f *Facts) { f.Files = []string{"db/migrations/1.sql"}; f.Approvals = 1 }, 2, People, true},
		{"risky, CI red", func(f *Facts) { f.Files = []string{"db/migrations/1.sql"}; f.Approvals = 1; f.CI = NotPassing }, 1, Never, false},
		{"alerts open", func(f *Facts) { f.Alerts = 2 }, 3, People, false},
		{"alerts unreadable", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Alerts = -1 }, 3, People, false},
		{"CI red", func(f *Facts) { f.CI = NotPassing }, 1, Never, false},
		{"CI not finished", func(f *Facts) { f.CI = "" }, 1, Never, false},
		{"draft", func(f *Facts) { f.Files = []string{"docs/a.md"}; f.Draft = true }, 5, AgentMerges, false},
	}
	for _, c := range cases {
		f := facts()
		c.change(&f)
		d := p.Decide(f)
		if d.Rule != c.rule || d.Outcome.Kind != c.kind || d.Allowed != c.allowed || d.Why == "" {
			t.Errorf("%s: got rule %d %s allowed=%v (%s)", c.name, d.Rule, d.Outcome.Kind, d.Allowed, d.Why)
		}
		if !d.Allowed && d.Needs == "" {
			t.Errorf("%s: no next step", c.name)
		}
	}
}

func TestPresetsAreValid(t *testing.T) {
	if want := []string{"people_approve", "small_changes", "tests_pass", "only_docs"}; !reflect.DeepEqual(PresetNames, want) {
		t.Fatalf("preset names %v", PresetNames)
	}
	for _, n := range append(slices.Clone(PresetNames), olderNames...) {
		p, ok := Preset(n)
		if !ok || p.Validate() != nil || PresetTitles[n] == "" {
			t.Errorf("preset %s", n)
		}
	}
	if _, ok := Preset("nope"); ok {
		t.Fatal("unknown preset")
	}
	if d := mustPreset("people_only").Decide(facts()); d.Allowed || d.Outcome.People != 1 {
		t.Fatalf("people only: %+v", d)
	}
	if d := mustPreset("agents_green").Decide(facts()); !d.Allowed {
		t.Fatalf("agents when green: %+v", d)
	}
}

func mustPreset(n string) Policy { p, _ := Preset(n); return p }

func TestConditions(t *testing.T) {
	f := facts()
	f.Labels = []string{"Docs"}
	f.Alerts = -1 // unknown
	for name, c := range map[string]struct {
		cond Cond
		want bool
	}{
		"label any case":               {Cond{Labels: []string{"docs", "tests"}}, true},
		"label missing":                {Cond{Labels: []string{"tests"}}, false},
		"touches glob":                 {Cond{Touches: []string{"web/**"}}, true},
		"only in fails":                {Cond{OnlyIn: []string{"docs/**"}}, false},
		"max files":                    {Cond{MaxFiles: 1}, true},
		"unknown alerts aren't none":   {Cond{Alerts: NoAlerts}, false},
		"unknown alerts count as some": {Cond{Alerts: HasAlerts}, true},
		"opened by person":             {Cond{OpenedBy: ByPerson}, false},
		"empty matches all":            {Cond{}, true},
	} {
		if got, _ := c.cond.Match(f); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := Policy{Default: Outcome{Kind: Never}}
	bad := map[string]Policy{
		"no default":          {},
		"zero people":         {Default: Outcome{Kind: People}},
		"too many":            {Default: Outcome{Kind: People, People: MaxPeople + 1}},
		"people on merge":     {Default: Outcome{Kind: AgentMerges, People: 2}},
		"reviewers on people": {Default: Outcome{Kind: People, People: 1, Reviewers: 2}},
		"too many reviewers":  {Default: Outcome{Kind: ReviewerAgent, Reviewers: MaxReviewers + 1}},
		"negative reviewers":  {Default: Outcome{Kind: ReviewerAgent, Reviewers: -1}},
		"people on reviewer":  {Default: Outcome{Kind: ReviewerAgent, People: 1}},
		"two in one glob":     {Rules: []Rule{{When: Cond{Touches: []string{"a/** b"}}, Then: Outcome{Kind: Never}}}, Default: ok.Default},
		"comma label":         {Rules: []Rule{{When: Cond{Labels: []string{"a,b"}}, Then: Outcome{Kind: Never}}}, Default: ok.Default},
		"bad ci":              {Rules: []Rule{{When: Cond{CI: "maybe"}, Then: Outcome{Kind: Never}}}, Default: ok.Default},
		"hidden char":         {Rules: []Rule{{Name: "a‮b", Then: Outcome{Kind: Never}}}, Default: ok.Default},
		"negative lines":      {Rules: []Rule{{When: Cond{MaxLines: -1}, Then: Outcome{Kind: Never}}}, Default: ok.Default},
	}
	for name, p := range bad {
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	many := ok
	for i := 0; i <= MaxRules; i++ {
		many.Rules = append(many.Rules, Rule{Then: Outcome{Kind: Never}})
	}
	if many.Validate() == nil {
		t.Error("too many rules accepted")
	}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDescribe(t *testing.T) {
	r := Default().Rules[1] // risky files: line 1 is tests not passing since #137

	if s := r.When.Describe(); s != "If it touches a risky file" {
		t.Fatalf("describe: %q", s)
	}
	if s := (Cond{Touches: Sensitive}).Describe(); !strings.HasPrefix(s, "If it touches ") || !strings.Contains(s, "more)") {
		t.Fatalf("describe: %q", s)
	}
	if s := (Cond{Touches: []string{RiskyMarker, "ledger/**"}}).Describe(); s != "If it touches a risky file, ledger/**" {
		t.Fatalf("describe: %q", s)
	}
	if (Cond{}).Describe() != "Any pull request" || (Outcome{Kind: People, People: 2}).Describe() != "2 people approve" {
		t.Fatal("describe")
	}
}

func TestReviewerCount(t *testing.T) {
	two := Policy{Default: Outcome{Kind: ReviewerAgent, Reviewers: 2}}
	one := Policy{Default: Outcome{Kind: ReviewerAgent}}
	for _, p := range []Policy{two, one, {Default: Outcome{Kind: ReviewerAgent, Reviewers: MaxReviewers}}} {
		if err := p.Validate(); err != nil {
			t.Fatalf("%+v: %v", p.Default, err)
		}
	}
	cases := []struct {
		name      string
		p         Policy
		reviewers []string
		allowed   bool
		why       string
	}{
		{"count 1, none", one, nil, false, "Reviewer agent approves. It can't be merged yet."},
		{"count 1, one", one, []string{"rev-1 (through Mergepace)"}, true, "Approved by rev-1 (through Mergepace). It can be merged now."},
		{"count 2, none", two, nil, false, "2 reviewer agents approve (0 so far). It can't be merged yet."},
		{"count 2, one", two, []string{"rev-1 (through Mergepace)"}, false, "2 reviewer agents approve (1 so far). Approved by rev-1 (through Mergepace). It can't be merged yet."},
		{"count 2, same twice", two, []string{"rev-1 (through Mergepace)", "REV-1 (through Mergepace) "}, false, "(1 so far)"},
		{"count 2, two", two, []string{"rev-1 (through Mergepace)", "alice"}, true, "2 reviewer agents approve. Approved by rev-1 (through Mergepace), alice. It can be merged now."},
	}
	for _, c := range cases {
		f := facts()
		f.Reviewers = c.reviewers
		d := c.p.Decide(f)
		if d.Allowed != c.allowed || !strings.Contains(d.Why, c.why) {
			t.Errorf("%s: allowed=%v why=%q", c.name, d.Allowed, d.Why)
		}
		if !d.Allowed && d.Needs == "" {
			t.Errorf("%s: no next step", c.name)
		}
		// Who approved is one sentence of Why the public check can leave
		// out: without it, no reviewer's name is left.
		if len(c.reviewers) > 0 && (d.Approved == "" || !strings.Contains(d.Why, d.Approved) || strings.Contains(strings.Replace(d.Why, d.Approved, "", 1), "rev-1")) {
			t.Errorf("%s: approved %q, why %q", c.name, d.Approved, d.Why)
		}
		if len(c.reviewers) == 0 && d.Approved != "" {
			t.Errorf("%s: approved %q with no approval", c.name, d.Approved)
		}
	}
	d := two.Decide(func() Facts { f := facts(); f.Reviewers = []string{"rev-1"}; return f }())
	if !strings.Contains(d.Needs, "Waiting for 2 reviewer agents to approve (1 so far)") {
		t.Errorf("needs: %q", d.Needs)
	}
	if d := one.Decide(facts()); !strings.HasPrefix(d.Needs, "Waiting for a review of this commit") {
		t.Errorf("count 1 needs changed: %q", d.Needs)
	}
	if two.MostReviewers() != 2 || one.MostReviewers() != 1 || (Policy{Default: Outcome{Kind: Never}}).MostReviewers() != 1 {
		t.Error("most reviewers")
	}
}

func TestNormalizeReviewers(t *testing.T) {
	// "1 reviewer agent" typed on the form keeps the preset's name. (The
	// default's reviewer agent is "Anything else" since #137; low_risk's
	// small change line is now line 5, index 4.)
	p := Default()
	p.Default.Reviewers = 1
	if n := p.Normalize(); n.Preset != "only_docs" || n.Default.Reviewers != 0 {
		t.Fatalf("normalize: %+v", n)
	}
	if Default().Default.Reviewers != 0 {
		t.Fatal("normalize changed the preset")
	}
	low := mustPreset("low_risk")
	low.Rules = append([]Rule(nil), low.Rules...)
	low.Rules[4].Then.Reviewers = 1
	if n := low.Normalize(); n.Preset != "low_risk" || n.Rules[4].Then.Reviewers != 0 {
		t.Fatalf("normalize low_risk: %+v", n)
	}
	// Trusted reviewer accounts aren't part of a preset, like review.*.
	p.Reviewers, p.Review = []string{"coderabbitai[bot]"}, Review{OtherPerson: true}
	if n := p.Normalize(); n.Preset != "only_docs" || len(n.Reviewers) != 1 || !n.Review.OtherPerson {
		t.Fatalf("normalize with trusted accounts: %+v", n)
	}
	p.Default.Reviewers = 2
	if n := p.Normalize(); n.Preset != "" || n.Default.Reviewers != 2 {
		t.Fatalf("normalize 2: %+v", n)
	}
	if (Outcome{Kind: ReviewerAgent, Reviewers: 3}).Describe() != "3 reviewer agents approve" || (Outcome{Kind: ReviewerAgent}).Describe() != "Reviewer agent approves" {
		t.Fatal("describe reviewers")
	}
}

// ChangesAsked is for the stats only: Decide gives the same answer either
// way, under every preset and the default.
func TestDecideIgnoresChangesAsked(t *testing.T) {
	policies := []Policy{Default()}
	for _, name := range append(slices.Clone(PresetNames), olderNames...) {
		p, _ := Preset(name)
		policies = append(policies, p)
	}
	facts := []Facts{
		{Number: 1, Head: "abc", Files: []string{"docs/a.md"}, Lines: 10, CI: Passing, CIState: "passing"},
		{Number: 2, Head: "abc", Files: []string{".github/workflows/ci.yml"}, Lines: 10, CI: Passing, Approvals: 1, Reviewers: []string{"rev"}},
		{Number: 3, Head: "abc", Files: []string{"web/app.ts"}, Lines: 40, CI: NotPassing, ByAgent: true, Reviewers: []string{"rev"}},
		{Number: 4, Head: "abc", Files: []string{"web/app.ts"}, Lines: 40, CI: Passing, Alerts: -1},
	}
	for _, p := range policies {
		for _, f := range facts {
			f.ChangesAsked = false
			no := p.Decide(f)
			f.ChangesAsked = true
			if yes := p.Decide(f); !reflect.DeepEqual(no, yes) {
				t.Errorf("%s, pull request %d: the decision changes with ChangesAsked:\n false %+v\n true  %+v", p.Preset, f.Number, no, yes)
			}
		}
	}
}

func TestPolicyRisky(t *testing.T) {
	p := Policy{Rules: []Rule{{When: Cond{Touches: []string{"internal/web/**"}}}}}
	for _, c := range []struct {
		f    Facts
		want bool
	}{
		{Facts{Files: []string{"README.md"}}, false},
		{Facts{Files: []string{"internal/store/migrations/0013_x.sql"}}, true},
		{Facts{Files: []string{"Internal/Web/api.go"}}, true}, // the repository's own rule, any case
		{Facts{Files: []string{"README.md"}, Partial: true}, true},
		{Facts{Files: []string{"README.md"}, Alerts: 2}, false}, // alerts are apart
	} {
		if got := p.Risky(c.f); got != c.want {
			t.Errorf("%+v: %v, want %v", c.f, got, c.want)
		}
	}
}

func TestReviewOtherPersonKeepsThePreset(t *testing.T) {
	p, _ := Preset("low_risk")
	p.Review.OtherPerson = true
	if got := p.Normalize(); got.Preset != "low_risk" || !got.Review.OtherPerson {
		t.Fatalf("normalized: preset %q, other person %v", got.Preset, got.Review.OtherPerson)
	}
	on := Policy{Review: Review{OtherPerson: true}}
	if c := ReviewChanges(on, Policy{}); len(c) != 1 || c[0].Kind != ChangeLooser {
		t.Fatalf("turning it off: %+v", c)
	}
	if c := ReviewChanges(Policy{}, on); len(c) != 1 || c[0].Kind != ChangeStricter {
		t.Fatalf("turning it on: %+v", c)
	}
	if c := ReviewChanges(on, on); c != nil {
		t.Fatalf("unchanged: %+v", c)
	}
}

func TestFoldIsEqualFold(t *testing.T) {
	words := []string{"σ", "ς", "Σ", "İ", "i", "I", "ı", "k", "K", "K", "ß", "ẞ", "Docs/README.md", "docs/readme.MD", "[a-z]*.go", "ΟΔΟΣ", "οδος", "οδοσ", ""}
	for _, a := range words {
		for _, b := range words {
			if got, want := fold(a) == fold(b), strings.EqualFold(a, b); got != want {
				t.Errorf("fold(%q) == fold(%q) is %v, strings.EqualFold says %v", a, b, got, want)
			}
		}
	}
	if got := fold("Docs/README.md"); got != "docs/readme.md" {
		t.Errorf("fold folds ASCII to %q, want lower case as strings.ToLower", got)
	}
}

// "σ" and "ς" are the same letter ignoring case: everything that ignores case
// treats them alike.
func TestSigmaFoldsAlike(t *testing.T) {
	f := facts()
	f.Files, f.Labels = []string{"docs/σ/a.md"}, []string{"ς"}
	if ok, why := (Cond{Labels: []string{"σ"}}).Match(f); !ok {
		t.Errorf("label ς doesn't match σ: %s", why)
	}
	if ok, why := (Cond{Touches: []string{"docs/ς/**"}}).Match(f); !ok {
		t.Errorf("path docs/σ/a.md isn't in docs/ς/**: %s", why)
	}
	if !(Policy{Rules: []Rule{{When: Cond{Touches: []string{"**/ς/**"}}}}}).Risky(f) {
		t.Error("docs/σ/a.md isn't risky under **/ς/**")
	}
	p := Policy{Rules: []Rule{{Name: "Hold", When: Cond{Labels: []string{"σ"}}, Then: Outcome{Kind: Never}}}, Default: Outcome{Kind: AgentMerges}}
	if d := p.Decide(f); d.Rule != 1 {
		t.Errorf("Decide picked rule %d, want 1 (label ς is σ)", d.Rule)
	}
	f.Reviewers = []string{"σam", "ςam"}
	if n := f.ReviewerCount(); n != 1 {
		t.Errorf("σam and ςam count as %d reviewers, want 1", n)
	}
	if got := missing([]string{"σ", "Σ", "a"}, []string{"ς"}); !reflect.DeepEqual(got, []string{"a"}) {
		t.Errorf("missing = %q, want [a]", got)
	}
	if got := asSet([]string{"σ", "ς", "Σ"}); len(got) != 1 {
		t.Errorf("asSet = %q, want one entry", got)
	}
	if !sameCond(Cond{Labels: []string{"σ"}}, Cond{Labels: []string{"ς"}}) {
		t.Error("labels σ and ς aren't the same condition")
	}
	if _, ok := riskyFilesChange([]string{"**/σ/**"}, []string{"**/ς/**"}); ok {
		t.Error("**/σ/** to **/ς/** reported as a change to the risky files")
	}
}

func TestDescribeCountsAndLabels(t *testing.T) {
	cases := []struct {
		c    Cond
		want string
	}{
		{Cond{MaxLines: 1, MaxFiles: 1}, "If 1 line or fewer, and 1 file or fewer"},
		{Cond{MaxLines: 300, MaxFiles: 15}, "If 300 lines or fewer, and 15 files or fewer"},
		{Cond{Labels: []string{"hold", "HOLD"}}, "If labelled hold"},
		{Cond{Labels: []string{"hold", "ok", "Hold", "OK"}}, "If labelled hold, ok"},
	}
	for _, c := range cases {
		if got := c.c.Describe(); got != c.want {
			t.Errorf("Describe(%+v) = %q, want %q", c.c, got, c.want)
		}
	}
}

func TestMatchReasons(t *testing.T) {
	f := facts()
	f.Files, f.Lines = []string{"a.go", "b.go"}, 2
	cases := []struct {
		c    Cond
		want string
	}{
		{Cond{MaxLines: 1}, "2 lines changed, more than 1"},
		{Cond{MaxFiles: 1}, "2 files changed, more than 1"},
		{Cond{Labels: []string{"hold", "HOLD"}}, "doesn't have the label hold"},
		{Cond{Labels: []string{"hold", "ok", "Hold"}}, "has none of the labels hold, ok"},
	}
	for _, c := range cases {
		if ok, got := c.c.Match(f); ok || got != c.want {
			t.Errorf("Match(%+v) = %v, %q, want false, %q", c.c, ok, got, c.want)
		}
	}
	f.Files, f.Lines = []string{"a.go"}, 1
	if ok, why := (Cond{MaxLines: 1, MaxFiles: 1}).Match(f); !ok {
		t.Errorf("1 line and 1 file don't meet at most 1 of each: %s", why)
	}
}

// A partial file list undercounts, so max_files never holds for it (#1673).
func TestMaxFilesPartialList(t *testing.T) {
	t.Parallel()
	f := facts()
	f.Files = []string{"a.go", "b.go"}
	c := Cond{MaxFiles: 5000}
	if ok, why := c.Match(f); !ok {
		t.Errorf("full list under the limit: not held: %s", why)
	}
	f.Partial = true
	if ok, why := c.Match(f); ok || why != "changes too many files to list" {
		t.Errorf("partial list under the limit: %v, %q, want false, %q", ok, why, "changes too many files to list")
	}
}

// #849: when only failed tests keep a pull request from merging, the next
// step is the agent's own (fix them), not a person changing the rules; a
// rule that never merges it still says the rules are the way. Only the
// wording changes: the rest of the decision is what it is with no tests.
func TestDecideTestsFailed(t *testing.T) {
	t.Parallel()

	p := Default()
	f := facts()
	f.Files, f.Lines = []string{"docs/a.md"}, 10
	f.CI, f.CIState = NotPassing, "failing"
	d := p.Decide(f)
	if d.Needs != "Its tests fail. Fix them on its branch, then ask again when they have finished." {
		t.Fatalf("failing: needs %q", d.Needs)
	}
	if d.Allowed || d.Outcome.Kind != Never || d.ChecksOnly {
		t.Fatalf("failing: %+v", d)
	}
	// The same facts with no tests yet say to start them (#1805);
	// everything but Needs is the same decision.
	f.CIState = "none"
	before := p.Decide(f)
	if before.Needs != NeedsNoTests {
		t.Errorf("none: needs %q", before.Needs)
	}
	before.Needs, d.Needs = "", ""
	if !reflect.DeepEqual(before, d) {
		t.Errorf("more than the wording changed:\n failing %+v\n none    %+v", d, before)
	}
	// Rules that never merge it, tests or not: changing the rules is
	// still the way.
	never := Policy{Rules: []Rule{testsLine()}, Default: Outcome{Kind: Never}}
	f.CIState = "failing"
	if d := never.Decide(f); d.Needs != NeedsRuleChange || d.Allowed || d.Outcome.Kind != Never {
		t.Errorf("never: %+v", d)
	}
	// Tests that pass leave nothing for the tests line to say.
	f.CI, f.CIState = Passing, "passing"
	if d := p.Decide(f); d.Needs == NeedsFailedTests {
		t.Errorf("passing: %+v", d)
	}
}

// #1997: on "Only docs" (Careful), a small change merges unread only under
// docs/** or to a well-known project file in any folder; other Markdown and
// the files that steer agents, under docs/ too, get what "Anything else"
// asks. The other answers stay as they were. The Docs line saved before
// #1997 decides the same, and still reads back as "Only docs".
func TestCarefulDocsUnread(t *testing.T) {
	t.Parallel()
	unread := []string{"docs/guide.md", "docs/img/a.png", "README.md", "web/readme.md", "CHANGELOG.md", "sub/Contributing.md"}
	looked := []string{"privacy-policy.md", "legal/terms.md", "runbooks/restore.md", "skills/refund/SKILL.md",
		"tools/skill.md", "prompts/triage.md", "docs/prompts/triage.md", "docs/skills/refund/SKILL.md",
		"skills/README.md", "agents/builder.md", "docs/agents/builder.md", "src/agents/README.md"}
	type want struct{ unread, looked string } // the line deciding each group
	answers := map[string]want{
		MergeNothing:    {"Everything else", "Everything else"},
		MergeOnlyDocs:   {LineDocs, "Everything else"},
		MergeSmall:      {LineSmall, LineSmall},
		MergeEverything: {"Everything else", "Everything else"},
	}
	for answer, w := range answers {
		p := Answers{AgentsMerge: answer, Rest: agent, Risky: person1, RiskyFiles: []string{RiskyMarker}}.Lines()
		policies := map[string]Policy{"now": p}
		if answer == MergeOnlyDocs {
			old := p
			old.Rules = slices.Clone(p.Rules)
			old.Rules[len(old.Rules)-1].When = oldDocsRule.When
			policies["saved before #1997"] = old
		}
		for saved, p := range policies {
			for _, group := range []struct {
				files []string
				line  string
			}{{unread, w.unread}, {looked, w.looked}} {
				for _, file := range group.files {
					d := p.Decide(Facts{Files: []string{file}, Lines: 10, CI: Passing})
					merges := answer == MergeEverything || group.line == LineDocs || group.line == LineSmall
					if d.Name != group.line || d.Allowed != merges {
						t.Errorf("%s (%s), %s: decided by %q (allowed %v), want %q", answer, saved, file, d.Name, d.Allowed, group.line)
					}
				}
			}
			if a, _, ok := ReadBack(p); !ok || a.AgentsMerge != answer {
				t.Errorf("%s (%s) reads back as %q (%v)", answer, saved, a.AgentsMerge, ok)
			}
		}
	}
	// A whole pull request: one prompt among docs is enough to need a look.
	p, _ := Preset("only_docs")
	d := p.Decide(Facts{Files: []string{"docs/a.md", "docs/prompts/b.md"}, Lines: 10, CI: Passing})
	if d.Allowed || d.Name != "Everything else" || !strings.Contains(d.Why, "docs/prompts/b.md steers agents") {
		t.Errorf("docs with a prompt: %q allowed %v, reason %q", d.Name, d.Allowed, d.Why)
	}
	// The older saved line matches any Markdown, and says why it doesn't
	// apply.
	old := p
	old.Rules = slices.Clone(p.Rules)
	old.Rules[len(old.Rules)-1].When = oldDocsRule.When
	d = old.Decide(Facts{Files: []string{"README.md", "policy/terms.md"}, Lines: 10, CI: Passing})
	if d.Allowed || !strings.Contains(d.Why, "policy/terms.md isn't under docs/") {
		t.Errorf("a README with a policy: %q allowed %v, reason %q", d.Name, d.Allowed, d.Why)
	}
}

// #1997: Careful saved with the Docs line from before #1997 is still
// Careful: the preset name is kept, start again reads it as "Only docs",
// and choosing Careful again says nothing gets looser or changes.
func TestCarefulOldDocsLineStaysCareful(t *testing.T) {
	t.Parallel()
	p, _ := Preset("only_docs")
	old := p
	old.Rules = slices.Clone(p.Rules)
	old.Rules[len(old.Rules)-1].When = oldDocsRule.When
	if got := old.Normalize().Preset; got != "only_docs" {
		t.Errorf("Normalize keeps preset %q, want only_docs", got)
	}
	a := StartAgain(old)
	if a.AgentsMerge != MergeOnlyDocs {
		t.Errorf("start again: %q, want %q", a.AgentsMerge, MergeOnlyDocs)
	}
	want, _ := presetAnswers("only_docs")
	want.RiskyFiles = []string{RiskyMarker}
	for _, c := range Changes(old, want) {
		if c.Kind != ChangeFilled && c.Text != "Nothing gets looser." {
			t.Errorf("choosing Careful again: %v", c)
		}
	}
	// Own rules keep the older line as written: only Careful's is held to it.
	own := old
	own.Rules = append(slices.Clone(old.Rules), Rule{Name: "Hold", When: Cond{Labels: []string{"hold"}}, Then: never})
	if d := own.Decide(Facts{Files: []string{"legal/terms.md"}, Lines: 10, CI: Passing}); !d.Allowed {
		t.Errorf("own rules with the older Docs line: %q not allowed (%s)", d.Name, d.Why)
	}
}
