package agentplan

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func builder(tiers ...string) Agent  { return Agent{Role: RoleBuilder, Tiers: tiers} }
func reviewer(tiers ...string) Agent { return Agent{Role: RoleReviewer, Tiers: tiers} }

func TestBuilders(t *testing.T) {
	type tc struct {
		name   string
		f      Facts
		need   map[string]int
		text   string
		gap    bool
		lacked map[string]int
	}
	// none is a case with no builder that could do any of it: what is needed
	// is what is lacking.
	none := func(name string, f Facts, need map[string]int, text string) tc {
		return tc{name: name, f: f, need: need, text: text, gap: true, lacked: need}
	}
	cases := []tc{
		{name: "no free tasks", f: Facts{PaceTarget: 3}, text: "Builders: nothing to build right now"},
		{name: "no free tasks, one connected", f: Facts{PaceTarget: 3, Agents: []Agent{builder()}},
			text: "Builders: nothing to build right now · 1 launcher"},
		{name: "pace allows none", f: Facts{PaceTarget: 0, FreeTasks: 2, FreeTiers: []string{"standard", "standard"}},
			text: "Builders: the pace allows no agents right now"},
		none("capped by free tasks", Facts{PaceTarget: 5, FreeTasks: 2, FreeTiers: []string{"standard", "standard"}},
			map[string]int{"standard": 2}, "Builders: 0 working of 2 needed. No builder launcher: add one on the Agents tab"),
		{name: "capped by pace", f: Facts{PaceTarget: 2, FreeTasks: 4, FreeTiers: []string{"strong", "standard", "standard", "light"}, Agents: []Agent{builder("standard")}},
			need: map[string]int{"strong": 1, "standard": 1}, text: "Builders: 0 working of 2 needed (1 strong) · 1 launcher. No strong builder launcher: add one on the Agents tab", gap: true, lacked: map[string]int{"strong": 1}},
		none("strongest present asked for even past the pace", Facts{PaceTarget: 1, FreeTasks: 3, FreeTiers: []string{"light", "standard", "strong"}},
			map[string]int{"strong": 1}, "Builders: 0 working of 1 needed (1 strong). No strong builder launcher: add one on the Agents tab"),
		none("strongest replaces the weakest", Facts{PaceTarget: 2, FreeTasks: 3, FreeTiers: []string{"standard", "light", "strong"}},
			map[string]int{"standard": 1, "strong": 1}, "Builders: 0 working of 2 needed (1 strong). No strong builder launcher: add one on the Agents tab"),
		none("unlisted tasks take their tier from the counts", Facts{PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"light"}, FreeByTier: map[string]int{"light": 1, "strong": 2}},
			map[string]int{"light": 1, "strong": 2}, "Builders: 0 working of 3 needed (2 strong, 1 light). No strong builder launcher: add one on the Agents tab"),
		none("tasks not listed count as standard", Facts{PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"light"}},
			map[string]int{"light": 1, "standard": 2}, "Builders: 0 working of 3 needed (1 light). No builder launcher: add one on the Agents tab"),
		{name: "a strong worker covers weaker work", f: Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{"light"}, Agents: []Agent{builder("standard", "strong")}},
			need: map[string]int{"light": 1}, text: "Builders: 0 working of 1 needed (1 light) · 1 launcher"},
		none("a light worker doesn't cover standard work", Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{"standard"}, Agents: []Agent{builder("light")}},
			map[string]int{"standard": 1}, "Builders: 0 working of 1 needed · 1 launcher. No standard builder launcher: add one on the Agents tab"),
		{name: "the strong worker is kept for strong work", f: Facts{PaceTarget: 2, FreeTasks: 2, FreeTiers: []string{"standard", "strong"}, Agents: []Agent{builder("strong"), builder("standard")}},
			need: map[string]int{"standard": 1, "strong": 1}, text: "Builders: 0 working of 2 needed (1 strong) · 2 launchers"},
		none("reviewers don't count as builders", Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{"standard"}, Agents: []Agent{reviewer("strong")}},
			map[string]int{"standard": 1}, "Builders: 0 working of 1 needed. No builder launcher: add one on the Agents tab"),
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := Make(c.f).Builders
			if !maps.Equal(l.NeedTiers, c.need) {
				t.Errorf("need %v, want %v", l.NeedTiers, c.need)
			}
			if l.Text != c.text {
				t.Errorf("text %q, want %q", l.Text, c.text)
			}
			if (l.Missing > 0) != c.gap || !maps.Equal(l.MissingTiers, c.lacked) {
				t.Errorf("missing %d %v, want gap %v %v", l.Missing, l.MissingTiers, c.gap, c.lacked)
			}
		})
	}
}

func waiting(n int, r Review) []Review {
	out := make([]Review, n)
	for i := range out {
		out[i] = r
	}
	return out
}

func TestReviewers(t *testing.T) {
	cases := []struct {
		name string
		f    Facts
		need map[string]int
		text string
	}{
		{name: "rules never ask", f: Facts{Waiting: waiting(3, Review{Reviewers: 1})},
			text: "Reviewers: the merge rules never ask a reviewer agent"},
		{name: "nothing waits", f: Facts{RulesAskReviewer: true},
			text: "Reviewers: nothing waits for a review right now"},
		{name: "one waits", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 1})},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed. No reviewer launcher: add one on the Agents tab"},
		{name: "five wait", f: Facts{RulesAskReviewer: true, Waiting: waiting(5, Review{Reviewers: 1})},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed. No reviewer launcher: add one on the Agents tab"},
		{name: "more than five wait", f: Facts{RulesAskReviewer: true, Waiting: waiting(6, Review{Reviewers: 1})},
			need: map[string]int{"standard": 2}, text: "Reviewers: 0 working of 2 needed. No reviewer launcher: add one on the Agents tab"},
		{name: "a rule asks two", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 2})},
			need: map[string]int{"standard": 2}, text: "Reviewers: 0 working of 2 needed. No reviewer launcher: add one on the Agents tab"},
		{name: "rule asks five: still two", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 5})},
			need: map[string]int{"standard": 2}, text: "Reviewers: 0 working of 2 needed. No reviewer launcher: add one on the Agents tab"},
		{name: "strong review", f: Facts{RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1}, {Reviewers: 1, Strong: true}}, Agents: []Agent{reviewer()}},
			need: map[string]int{"strong": 1}, text: "Reviewers: 0 working of 1 needed (1 strong) · 1 launcher. No strong reviewer launcher: add one on the Agents tab"},
		{name: "strong among many", f: Facts{RulesAskReviewer: true, Waiting: append(waiting(6, Review{Reviewers: 1}), Review{Reviewers: 1, Strong: true})},
			need: map[string]int{"strong": 1, "standard": 1}, text: "Reviewers: 0 working of 2 needed (1 strong). No strong reviewer launcher: add one on the Agents tab"},
		{name: "strong with two reviewers", f: Facts{RulesAskReviewer: true, Waiting: []Review{{Reviewers: 2, Strong: true}}},
			need: map[string]int{"strong": 2}, text: "Reviewers: 0 working of 2 needed (2 strong). No strong reviewer launcher: add one on the Agents tab"},
		// A held reviewer launcher (its approvals can't count) starts no
		// reviewer, so it covers nothing (#2016): the gap shows, and says
		// which launcher helps.
		{name: "a held reviewer isn't counted", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 1}), Agents: []Agent{{Role: RoleReviewer, Tiers: []string{"strong"}, Held: true}}},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed. No standard reviewer launcher whose approvals count: add one on the Agents tab"},
		{name: "a held reviewer beside a working one", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 1}), Agents: []Agent{{Role: RoleReviewer, Held: true}, reviewer()}},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed · 1 launcher"},
		// A launcher held back for failing (#5001) covers nothing now, and
		// the gap says it is failing rather than that none is connected.
		{name: "a failing reviewer isn't counted", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 1}), Agents: []Agent{{Role: RoleReviewer, Failing: true}}},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed. No standard reviewer launcher is working: Mergepace tries the failing one again soon, or press Test on it on the Agents tab"},
		{name: "a failing reviewer beside a working one", f: Facts{RulesAskReviewer: true, Waiting: waiting(1, Review{Reviewers: 1}), Agents: []Agent{{Role: RoleReviewer, Failing: true}, reviewer()}},
			need: map[string]int{"standard": 1}, text: "Reviewers: 0 working of 1 needed · 1 launcher"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := Make(c.f).Reviewers
			if !maps.Equal(l.NeedTiers, c.need) {
				t.Errorf("need %v, want %v", l.NeedTiers, c.need)
			}
			if l.Text != c.text {
				t.Errorf("text %q, want %q", l.Text, c.text)
			}
		})
	}
}

func TestPlanText(t *testing.T) {
	p := Make(Facts{PaceTarget: 2, FreeTasks: 1, FreeTiers: []string{"standard"}, Agents: []Agent{builder()}})
	if p.Gap || p.Text != "Everything it needs is connected." {
		t.Errorf("no gap: got %v %q", p.Gap, p.Text)
	}
	p = Make(Facts{PaceTarget: 2, FreeTasks: 1, FreeTiers: []string{"strong"}, RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1, Strong: true}}})
	want := "Builders: 0 working of 1 needed (1 strong). No strong builder launcher: add one on the Agents tab. Reviewers: 0 working of 1 needed (1 strong). No strong reviewer launcher: add one on the Agents tab."
	if !p.Gap || p.Text != want {
		t.Errorf("gap: got %v %q, want %q", p.Gap, p.Text, want)
	}
}

func TestSentence(t *testing.T) {
	strongReview := Facts{RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1, Strong: true}}}
	cases := []struct {
		name  string
		f     Facts
		roles []string
		want  string
	}{
		{"design's example", strongReview, []string{RoleReviewer}, "Agents: the repository needs a strong reviewer and none is connected"},
		{"role not lasting", strongReview, []string{RoleBuilder}, ""},
		// One launcher covers any number of agents of its tier: no gap.
		{"one launcher, two needed", Facts{PaceTarget: 2, FreeTasks: 2, FreeTiers: []string{"standard", "standard"}, Agents: []Agent{builder()}}, []string{RoleBuilder}, ""},
		{"several missing", Facts{PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"strong", "standard", "standard"}}, []string{RoleBuilder},
			"Agents: the repository needs a strong builder and none is connected"},
		{"a tier missing, others connected", Facts{PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"strong", "strong", "strong"}, Agents: []Agent{builder("standard"), builder("light")}}, []string{RoleBuilder},
			"Agents: the repository needs a strong builder launcher: 2 builder launchers are connected"},
		{"held reviewer", Facts{RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1}}, Agents: []Agent{{Role: RoleReviewer, Held: true}}}, []string{RoleReviewer},
			"Agents: the repository needs a standard reviewer launcher whose approvals count"},
		{"both roles", Facts{PaceTarget: 1, FreeTasks: 1, RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1, Strong: true}}}, []string{RoleBuilder, RoleReviewer},
			"Agents: the repository needs a builder and none is connected, and a strong reviewer and none is connected"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Make(c.f).Sentence(c.roles...); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestTrackerGapMustLast(t *testing.T) {
	var tr Tracker
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	gap := Make(Facts{RulesAskReviewer: true, Waiting: []Review{{Reviewers: 1}}})
	none := Make(Facts{})

	if _, _, ok := tr.Lasting("a/b", now); ok {
		t.Fatal("a plan before any was noted")
	}
	tr.Note("a/b", gap, now)
	if _, roles, ok := tr.Lasting("a/b", now.Add(29*time.Minute)); !ok || len(roles) != 0 {
		t.Fatalf("29 minutes: roles %v ok %v, want none", roles, ok)
	}
	tr.Note("A/B", gap, now.Add(20*time.Minute)) // still the same gap: since stays
	if _, roles, _ := tr.Lasting("a/b", now.Add(30*time.Minute)); fmt.Sprint(roles) != "[reviewer]" {
		t.Fatalf("30 minutes: roles %v, want [reviewer]", roles)
	}
	// The gap closes: it starts over the next time it opens.
	tr.Note("a/b", none, now.Add(31*time.Minute))
	if _, roles, _ := tr.Lasting("a/b", now.Add(31*time.Minute)); len(roles) != 0 {
		t.Fatalf("closed: roles %v", roles)
	}
	tr.Note("a/b", gap, now.Add(32*time.Minute))
	if _, roles, _ := tr.Lasting("a/b", now.Add(61*time.Minute)); len(roles) != 0 {
		t.Fatalf("reopened 29 minutes ago: roles %v, want none", roles)
	}
	tr.Note("a/b", gap, now.Add(50*time.Minute))
	if _, roles, _ := tr.Lasting("a/b", now.Add(62*time.Minute)); fmt.Sprint(roles) != "[reviewer]" {
		t.Fatalf("reopened 30 minutes ago: roles %v", roles)
	}
}

func TestTrackerStale(t *testing.T) {
	var tr Tracker
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	gap := Make(Facts{PaceTarget: 1, FreeTasks: 1})
	tr.Note("a/b", gap, now)
	if _, _, ok := tr.Lasting("a/b", now.Add(staleAfter+time.Second)); ok {
		t.Fatal("a stale plan is still shown")
	}
	// Noted again after a long silence: the gap counts from now.
	tr.Note("a/b", gap, now.Add(2*time.Hour))
	if _, roles, _ := tr.Lasting("a/b", now.Add(2*time.Hour+time.Minute)); len(roles) != 0 {
		t.Fatalf("after a silence: roles %v, want none", roles)
	}
}

func TestTrackerBounded(t *testing.T) {
	tr := Tracker{Max: 2}
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	p := Make(Facts{})
	tr.Note("a/1", p, now)
	tr.Note("a/2", p, now.Add(time.Second))
	tr.Note("a/3", p, now.Add(2*time.Second))
	if _, _, ok := tr.Lasting("a/1", now.Add(3*time.Second)); ok {
		t.Error("the oldest repository was kept past Max")
	}
	for _, r := range []string{"a/2", "a/3"} {
		if _, _, ok := tr.Lasting(r, now.Add(3*time.Second)); !ok {
			t.Errorf("%s was dropped", r)
		}
	}
}

// A pull request waiting for a second reviewer Mergepace can't start is
// never "nothing waits" (#2881): the reviewers' line and the plan's text
// name it with what to do, while the counts stay as they were.
func TestSecondReviewer(t *testing.T) {
	t.Parallel()
	const one = "PR #12 needs a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent"
	cases := []struct {
		name       string
		f          Facts
		line, text string
		need, miss int
	}{
		{name: "nothing else waits", f: Facts{RulesAskReviewer: true, SecondReviewer: []int{12}},
			line: "Reviewers: " + one, text: "Reviewers: " + one + ".", miss: 1},
		{name: "a reviewer is connected", f: Facts{RulesAskReviewer: true, SecondReviewer: []int{12}, Agents: []Agent{reviewer("strong")}},
			line: "Reviewers: " + one + " · 1 launcher", text: "Reviewers: " + one + " · 1 launcher.", miss: 1},
		{name: "another pull request waits for a review", f: Facts{RulesAskReviewer: true, SecondReviewer: []int{12}, Waiting: []Review{{Reviewers: 1}}},
			line: "Reviewers: 0 working of 1 needed · " + one + ". No reviewer launcher: add one on the Agents tab", text: "Reviewers: 0 working of 1 needed · " + one + ". No reviewer launcher: add one on the Agents tab.", need: 1, miss: 1},
		{name: "with a builders' gap", f: Facts{RulesAskReviewer: true, SecondReviewer: []int{12}, PaceTarget: 1, FreeTasks: 1},
			line: "Reviewers: " + one, text: "Builders: 0 working of 1 needed. No builder launcher: add one on the Agents tab. Reviewers: " + one + ".", miss: 1},
		{name: "rules that never ask a reviewer agent", f: Facts{SecondReviewer: []int{12}},
			line: "Reviewers: the merge rules never ask a reviewer agent", text: "Everything it needs is connected."},
		{name: "a rule needs more accounts than can approve", f: Facts{RulesAskReviewer: true, AccountsShort: true},
			line: "Reviewers: " + AccountsShortText, text: "Reviewers: " + AccountsShortText + ".", miss: 1},
		{name: "none", f: Facts{RulesAskReviewer: true},
			line: "Reviewers: nothing waits for a review right now", text: "Everything it needs is connected."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Make(c.f)
			if p.Reviewers.Text != c.line || p.Text != c.text {
				t.Errorf("line %q, text %q; want %q, %q", p.Reviewers.Text, p.Text, c.line, c.text)
			}
			if p.Reviewers.Need != c.need || p.Reviewers.Missing != c.miss || p.Gap != (c.miss > 0 || p.Builders.Missing > 0) {
				t.Errorf("need %d missing %d gap %v; want need %d missing %d", p.Reviewers.Need, p.Reviewers.Missing, p.Gap, c.need, c.miss)
			}
		})
	}
}

func TestSecondReviewerText(t *testing.T) {
	t.Parallel()
	cases := map[string][]int{
		"": nil,
		"PR #3 needs a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent":                    {3},
		"PRs #3 and #7 need a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent":             {3, 7},
		"PRs #1, #2 and #3 need a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent":         {1, 2, 3},
		"PRs #1, #2, #3 and 2 more need a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent": {1, 2, 3, 4, 5},
	}
	for want, prs := range cases {
		if got := SecondReviewerText(prs); got != want {
			t.Errorf("%v: %q, want %q", prs, got, want)
		}
	}
	// Make sorts them and names each once.
	if p := Make(Facts{RulesAskReviewer: true, SecondReviewer: []int{7, 3, 7}}); fmt.Sprint(p.SecondReviewer) != "[3 7]" {
		t.Errorf("plan's pull requests %v", p.SecondReviewer)
	}
}

func TestTasksWaitingOnlyForFiles(t *testing.T) {
	t.Parallel()
	one := []FileWait{{Holder: "#319", Entry: "docs/guide/whats-new/*-319-*.md", Tasks: 8}}
	p := Make(Facts{PaceTarget: 3, Agents: []Agent{builder()}, FileWaits: one})
	want := "Builders: 8 tasks wait for files held by #319 (docs/guide/whats-new/*-319-*.md) · 1 launcher"
	if p.Builders.Text != want {
		t.Errorf("builders: %q, want %q", p.Builders.Text, want)
	}
	// No gap, yet the plan text says why nothing starts.
	if p.Gap || p.Text != want+"." {
		t.Errorf("gap %v, text %q", p.Gap, p.Text)
	}
	two := append(slices.Clone(one), FileWait{Holder: "#5", Entry: "a.go", Tasks: 2})
	if got := Make(Facts{PaceTarget: 3, FileWaits: two}).Builders.Text; got != "Builders: 10 tasks wait for files; most (8) for files held by #319 (docs/guide/whats-new/*-319-*.md)" {
		t.Errorf("two holders: %q", got)
	}
	if got := Make(Facts{PaceTarget: 3, FileWaits: []FileWait{{Holder: "#5", Entry: "a.go", Tasks: 1}}}).Builders.Text; got != "Builders: 1 task waits for files held by #5 (a.go)" {
		t.Errorf("one task: %q", got)
	}
	// A free task: the need is worked out as before, nothing says "wait".
	p = Make(Facts{PaceTarget: 3, FreeTasks: 1, FileWaits: one})
	if p.Builders.Text != "Builders: 0 working of 1 needed. No builder launcher: add one on the Agents tab" || p.fileWait != "" {
		t.Errorf("with a free task: %q", p.Builders.Text)
	}
	// Nothing waits for files: as before.
	if p := Make(Facts{PaceTarget: 3}); p.Builders.Text != "Builders: nothing to build right now" || p.Text != "Everything it needs is connected." {
		t.Errorf("nothing waits: %q / %q", p.Builders.Text, p.Text)
	}
}

func running(role, tier string, n int) []Running {
	out := make([]Running, n)
	for i := range out {
		out[i] = Running{Role: role, Tier: tier}
	}
	return out
}

// One strong launcher already running 5 strong builders, 7 needed: a
// launcher starts as many runs as the limits allow, so nothing is missing
// and nobody is asked to add a launcher (#3364).
func TestLauncherIsNotOneAgent(t *testing.T) {
	t.Parallel()
	f := Facts{
		PaceTarget: 7, FreeTasks: 7,
		FreeTiers: []string{"strong", "strong", "strong", "standard", "standard", "standard", "light"},
		Agents:    []Agent{builder("strong"), builder("standard"), builder("light")},
		Running:   append(append(running(RoleBuilder, "strong", 5), running(RoleBuilder, "", 1)...), running(RoleReviewer, "strong", 1)...),
	}
	p := Make(f)
	l := p.Builders
	want := "Builders: 6 working (5 strong) of 7 needed (3 strong, 1 light) · 3 launchers"
	if l.Text != want {
		t.Errorf("text %q, want %q", l.Text, want)
	}
	if l.Have != 6 || !maps.Equal(l.HaveTiers, map[string]int{"strong": 5, "standard": 1}) {
		t.Errorf("have %d %v, want 6 working (5 strong, 1 standard)", l.Have, l.HaveTiers)
	}
	if l.Launchers != 3 || !maps.Equal(l.LauncherTiers, map[string]int{"strong": 1, "standard": 1, "light": 1}) {
		t.Errorf("launchers %d %v", l.Launchers, l.LauncherTiers)
	}
	if l.Missing != 0 || l.MissingTiers != nil || p.Gap || p.Text != "Everything it needs is connected." {
		t.Errorf("missing %d %v, gap %v, text %q: want none", l.Missing, l.MissingTiers, p.Gap, p.Text)
	}
	if s := p.Sentence(RoleBuilder, RoleReviewer); s != "" {
		t.Errorf("Setup row %q, want none", s)
	}
	// The reviewer working counts under reviewers, not builders.
	if p.Reviewers.Have != 1 {
		t.Errorf("reviewers working %d, want 1", p.Reviewers.Have)
	}
}

// No strong launcher, strong work waiting: the gap shows and says to add
// one, however many weaker launchers and agents there are.
func TestNoLauncherOfTheTier(t *testing.T) {
	t.Parallel()
	f := Facts{
		PaceTarget: 4, FreeTasks: 4,
		FreeTiers: []string{"strong", "standard", "standard", "standard"},
		Agents:    []Agent{builder("standard"), builder("light")},
		Running:   running(RoleBuilder, "standard", 3),
	}
	p := Make(f)
	l := p.Builders
	want := "Builders: 3 working of 4 needed (1 strong) · 2 launchers. No strong builder launcher: add one on the Agents tab"
	if l.Text != want {
		t.Errorf("text %q, want %q", l.Text, want)
	}
	if !p.Gap || l.Missing != 1 || !maps.Equal(l.MissingTiers, map[string]int{"strong": 1}) {
		t.Errorf("gap %v missing %d %v, want 1 strong", p.Gap, l.Missing, l.MissingTiers)
	}
	if p.Text != want+"." {
		t.Errorf("plan text %q", p.Text)
	}
	if s := p.Sentence(RoleBuilder); s != "Agents: the repository needs a strong builder launcher: 2 builder launchers are connected" {
		t.Errorf("Setup row %q", s)
	}
}

// A strong run of a busy waiting worker shows a strong launcher can start
// runs, though none waits: no gap for strong work. A run whose launcher
// can't start more (paused, broken, or connected by hand) covers nothing.
func TestRunningCoversItsTier(t *testing.T) {
	t.Parallel()
	busy := Running{Role: RoleBuilder, Tier: "strong", Starts: true}
	p := Make(Facts{PaceTarget: 2, FreeTasks: 2, FreeTiers: []string{"strong", "strong"}, Running: []Running{busy}})
	if p.Gap || p.Builders.Text != "Builders: 1 working (1 strong) of 2 needed (2 strong)" {
		t.Errorf("gap %v, text %q", p.Gap, p.Builders.Text)
	}
	// A standard run doesn't cover strong work.
	p = Make(Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{"strong"}, Running: []Running{{Role: RoleBuilder, Starts: true}}})
	if !p.Gap || p.Builders.Missing != 1 {
		t.Errorf("standard run, strong work: gap %v missing %d", p.Gap, p.Builders.Missing)
	}
	// A strong run whose launcher can't start more: the gap shows.
	p = Make(Facts{PaceTarget: 2, FreeTasks: 2, FreeTiers: []string{"strong", "strong"}, Running: running(RoleBuilder, "strong", 1)})
	if !p.Gap || p.Builders.Missing != 2 || !strings.Contains(p.Builders.Text, "No strong builder launcher") {
		t.Errorf("run that starts nothing: gap %v missing %d, text %q", p.Gap, p.Builders.Missing, p.Builders.Text)
	}
	// Nothing to build, agents still working: they're said.
	p = Make(Facts{PaceTarget: 3, Running: running(RoleBuilder, "", 2), Agents: []Agent{builder()}})
	if p.Builders.Text != "Builders: nothing to build right now · 2 working · 1 launcher" {
		t.Errorf("idle: %q", p.Builders.Text)
	}
}

// Add puts its part before the advice, so the line still ends with what
// to do.
func TestLineAdd(t *testing.T) {
	t.Parallel()
	l := Make(Facts{PaceTarget: 1, FreeTasks: 1}).Builders
	l.Add("1 held")
	if want := "Builders: 0 working of 1 needed · 1 held. No builder launcher: add one on the Agents tab"; l.Text != want {
		t.Errorf("with advice: %q, want %q", l.Text, want)
	}
	l = Make(Facts{PaceTarget: 1, FreeTasks: 1, Agents: []Agent{builder()}}).Builders
	l.Add("1 held")
	if want := "Builders: 0 working of 1 needed · 1 launcher · 1 held"; l.Text != want {
		t.Errorf("without advice: %q, want %q", l.Text, want)
	}
}

// A green pull request that waits only for its checks needs a builder even
// with no free task and a pace target of 0 (#6458): the builders' line
// counts it and never says "nothing to build".
func TestBuildersCountPullWork(t *testing.T) {
	t.Parallel()
	p := Make(Facts{PaceTarget: 0, PullWork: 2, Agents: []Agent{builder()}})
	if p.Builders.Need != 2 || p.Builders.Missing != 0 {
		t.Fatalf("builders %+v, want 2 needed and none missing", p.Builders)
	}
	if want := "Builders: 0 working of 2 needed · 1 launcher · 2 pull requests wait for a builder to report their checks"; p.Builders.Text != want {
		t.Fatalf("text %q, want %q", p.Builders.Text, want)
	}
	p = Make(Facts{PaceTarget: 3, FreeTasks: 1, PullWork: 1})
	if p.Builders.Need != 2 || !strings.Contains(p.Builders.Text, "1 pull request waits for a builder to report its checks") {
		t.Fatalf("builders %+v, want the free task and the pull request", p.Builders)
	}
}

// #1577: paused launchers cover nothing, and the gap says that they are
// paused, never that none is connected; one that wouldn't start what is
// missing changes nothing.
func TestPlanPausedIsSaid(t *testing.T) {
	t.Parallel()
	paused := func(tier string) Agent {
		return Agent{Role: RoleBuilder, Tiers: []string{tier}, Paused: true}
	}
	for name, c := range map[string]struct {
		agents         []Agent
		sentence, text string
		only           bool
	}{
		"one": {[]Agent{paused(TierStrong)}, "Agents: the repository needs a strong builder, and the one connected is paused",
			"No strong builder launcher is running: the one connected is paused. Press Resume on the Agents tab", true},
		"two": {[]Agent{paused(TierStrong), paused(TierStrong)}, "Agents: the repository needs a strong builder, and the 2 connected are paused",
			"the 2 connected are paused", true},
		"too weak": {[]Agent{paused(TierLight)}, "Agents: the repository needs a strong builder and none is connected",
			"add one on the Agents tab", false},
		"none": {nil, "Agents: the repository needs a strong builder and none is connected", "add one on the Agents tab", false},
	} {
		p := Make(Facts{PaceTarget: 1, FreeTasks: 1, FreeTiers: []string{TierStrong}, Agents: c.agents})
		if got := p.Sentence(RoleBuilder); got != c.sentence {
			t.Errorf("%s: %q, want %q", name, got, c.sentence)
		}
		if !strings.Contains(p.Builders.Text, c.text) || p.Builders.Launchers != 0 || !p.Gap {
			t.Errorf("%s: %+v", name, p.Builders)
		}
		if p.OnlyPaused(RoleBuilder) != c.only {
			t.Errorf("%s: only paused %v", name, !c.only)
		}
	}
}
