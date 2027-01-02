package mergerule

import (
	"strings"
	"testing"
	"time"
)

// noChecks are the facts of a pull request no check ran on, as the code
// host's facts write them (CI not passing, CIState none), NoTestsAfter
// after its last push.
func noChecks(files ...string) Facts {
	return Facts{Number: 9, Head: "abc", Files: files, Lines: 10, CI: NotPassing, CIState: ciStateNone, HeadAge: NoTestsAfter, ByAgent: true}
}

func withNoTests(p Policy, pats ...string) Policy {
	p.NeedsNoTests = pats
	return p
}

// A pull request no check ran on merges under "Needs no tests" only when
// every changed file is covered, none is risky, all could be listed, and
// no check at all was reported; otherwise today's behaviour (the tests
// line: nothing merges).
func TestNeedsNoTestsDecide(t *testing.T) {
	t.Parallel()
	p := withNoTests(mustPreset("tests_pass"), "assets/**", "docs/**")
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		f       func() Facts
		allowed bool
	}{
		{"covered", func() Facts { return noChecks("assets/logo.png", "docs/guide/a.md") }, true},
		{"covered, ignoring case", func() Facts { return noChecks("Assets/Logo.png") }, true},
		{"covered, CI left empty", func() Facts { f := noChecks("assets/a.png"); f.CI = ""; return f }, true},
		{"one file not covered", func() Facts { return noChecks("assets/a.png", "web/app.ts") }, false},
		{"a risky file inside a covered folder", func() Facts { return noChecks("docs/AGENTS.md") }, false},
		{"docs code inside a covered folder", func() Facts { return noChecks("docs/conf.py") }, false},
		{"a pending check", func() Facts { f := noChecks("assets/a.png"); f.CIState = ciStatePending; return f }, false},
		{"a failing check", func() Facts { f := noChecks("assets/a.png"); f.CIState = "failing"; return f }, false},
		{"a stopped check", func() Facts { f := noChecks("assets/a.png"); f.CIState = "stopped"; return f }, false},
		{"facts without a CI state", func() Facts { f := noChecks("assets/a.png"); f.CIState = ""; return f }, false},
		{"pushed long ago", func() Facts { f := noChecks("assets/a.png"); f.HeadAge = 30 * 24 * time.Hour; return f }, true},
		// #3435: right after a push no check has registered yet.
		{"pushed under 15 minutes ago", func() Facts { f := noChecks("assets/a.png"); f.HeadAge = NoTestsAfter - time.Second; return f }, false},
		{"pushed just now", func() Facts { f := noChecks("assets/a.png"); f.HeadAge = time.Second; return f }, false},
		{"head age unread", func() Facts { f := noChecks("assets/a.png"); f.HeadAge = 0; return f }, false},
		{"head age in the future", func() Facts { f := noChecks("assets/a.png"); f.HeadAge = -time.Minute; return f }, false},
		{"not every file listed", func() Facts { f := noChecks("assets/a.png"); f.Partial = true; return f }, false},
		{"no files", func() Facts { return noChecks() }, false},
		{"a submodule", func() Facts { f := noChecks("assets/lib"); f.Submodules = []string{"assets/lib"}; return f }, false},
		{"a file on the repository's own risky list", func() Facts {
			f := noChecks("assets/keys/a.pem")
			f.RiskyFiles = append(append([]string{}, Sensitive...), "assets/keys/**")
			return f
		}, false},
	}
	for _, c := range cases {
		d := p.Decide(c.f())
		if d.Allowed != c.allowed {
			t.Errorf("%s: allowed=%v (%s)", c.name, d.Allowed, d.Why)
		}
		if c.allowed && !strings.Contains(d.Why, `every changed file is in "Needs no tests"`) {
			t.Errorf("%s: the reason doesn't say why tests count as passing: %s", c.name, d.Why)
		}
		if !c.allowed && d.Outcome.Kind != Never && c.name != "a file on the repository's own risky list" {
			t.Errorf("%s: outcome %s, want the tests line", c.name, d.Outcome.Kind)
		}
	}
	// Without the setting (the default), nothing changes: no checks, no merge.
	if d := mustPreset("tests_pass").Decide(noChecks("assets/a.png")); d.Allowed || d.Outcome.Kind != Never {
		t.Errorf("default: %+v", d)
	}
}

// Every other condition of the rules still applies: a covered pull
// request still needs what its line asks.
func TestNeedsNoTestsKeepsOtherConditions(t *testing.T) {
	t.Parallel()
	p := withNoTests(Default(), "assets/**")
	d := p.Decide(noChecks("assets/a.png"))
	if d.Allowed || d.Outcome.Kind != ReviewerAgent {
		t.Fatalf("got %+v", d)
	}
	f := noChecks("assets/a.png")
	f.Reviewers = []string{"rev"}
	if d := p.Decide(f); !d.Allowed {
		t.Fatalf("approved: %+v", d)
	}
	f.Draft = true
	if d := p.Decide(f); d.Allowed {
		t.Fatalf("draft: %+v", d)
	}
	if e := p.Expect(noChecks("assets/a.png")); e.Text == "Waits for tests to pass" || e.Text == "Merges once tests pass" {
		t.Fatalf("expect: %q", e.Text)
	}
	if e := mustPreset("tests_pass").Expect(noChecks("assets/a.png")); e.Text != "Waits for tests to pass" {
		t.Fatalf("expect without the setting: %q", e.Text)
	}
}

// Broad patterns, ones starting with a wildcard and ones reaching into a
// fixed risky place are refused with the reason; a folder picked from the
// tree passes.
func TestNeedsNoTestsRefusesBroadPatterns(t *testing.T) {
	t.Parallel()
	refused := map[string]string{
		"**":             ".mergepace.yml",
		"*.md":           "AGENTS.md",
		"*/x":            "risky files in any folder",
		"**/docs/**":     "",
		"?ocs/**":        "",
		".github/**":     ".github/**",
		".github/x.md":   ".github/**",
		".GitHub/a.yml":  ".github/**",
		".mergepace.yml": ".mergepace.yml",
		".circleci/a":    ".circleci/**",
	}
	for g, example := range refused {
		err := withNoTests(Default(), g).Validate()
		if err == nil || !strings.Contains(err.Error(), "also matches files that need a review") || !strings.Contains(err.Error(), "Pick a narrower folder") {
			t.Errorf("%q: %v", g, err)
			continue
		}
		if example != "" && !strings.Contains(err.Error(), "("+example+")") {
			t.Errorf("%q: no example %q: %v", g, example, err)
		}
	}
	for _, g := range []string{"docs/**", "assets/**/*.png", "docs/guide/*.md", "README.md", ".gitignore"} {
		if err := withNoTests(Default(), g).Validate(); err != nil {
			t.Errorf("%q refused: %v", g, err)
		}
	}
	// The repository's own risky files (a line's "touches") refuse too.
	own := Policy{Rules: []Rule{{When: Cond{Touches: []string{"internal/auth/**"}}, Then: Outcome{Kind: People, People: 1}}}, Default: Outcome{Kind: AgentMerges}}
	for _, g := range []string{"internal/**", "internal/auth/x.go", "internal/*/x.go"} {
		if err := withNoTests(own, g).Validate(); err == nil || !strings.Contains(err.Error(), "internal/auth/**") {
			t.Errorf("%q: %v", g, err)
		}
	}
	if err := withNoTests(own, "internal/web/**").Validate(); err != nil {
		t.Errorf("internal/web/**: %v", err)
	}
	for _, g := range []string{"@risky", "a/** b", "", "docs/[x"} {
		if err := withNoTests(Default(), g).Validate(); err == nil {
			t.Errorf("%q accepted", g)
		}
	}
}

// A saved pattern the risky files now refuse is kept on reading
// (ValidateSaved) but never used in deciding (fail closed).
func TestNeedsNoTestsSavedPatternNowRiskyIsLeftOut(t *testing.T) {
	t.Parallel()
	p := withNoTests(mustPreset("tests_pass"), "assets/**")
	f := noChecks("assets/a.png")
	f.RiskyFiles = append(append([]string{}, Sensitive...), "assets/secret.txt")
	if d := p.Decide(f); d.Allowed {
		t.Fatalf("a pattern the risky list refuses counted: %+v", d)
	}
	p.Found = []string{"assets/x/**"}
	if err := p.ValidateSaved(); err != nil {
		t.Fatalf("saved: %v", err)
	}
	if err := p.Validate(); err == nil {
		t.Fatal("new: accepted")
	}
}

// Adding patterns is looser and named first; removing is stricter.
func TestNeedsNoTestsChanges(t *testing.T) {
	t.Parallel()
	saved := withNoTests(Default(), "docs/**")
	now := withNoTests(Default(), "docs/**", "assets/**")
	got := ChangesLines(saved, now)
	if len(got) == 0 || got[0].Kind != ChangeLooser || got[0].Text != "Looser: changes in these paths may merge with no tests: assets/**." {
		t.Fatalf("added: %+v", got)
	}
	got = ChangesLines(now, saved)
	if len(got) < 2 || got[0].Kind != ChangeNothingLooser || got[len(got)-1].Text != "Stricter: changes in these paths need tests again: assets/**." {
		t.Fatalf("removed: %+v", got)
	}
	if c := NeedsNoTestsChanges(saved, withNoTests(Default(), "DOCS/**")); len(c) != 0 {
		t.Fatalf("case only: %+v", c)
	}
}

// A preset keeps its name with "Needs no tests" set: it isn't part of one.
func TestNeedsNoTestsNotPartOfPreset(t *testing.T) {
	t.Parallel()
	p := withNoTests(mustPreset("small_changes"), "docs/**").Normalize()
	if p.Preset != "small_changes" || len(p.NeedsNoTests) != 1 {
		t.Fatalf("%+v", p)
	}
}

// A lock floor's list caps the levels below: a pull request passes the
// floor only when the floor's own list covers it, so a level below may
// only use fewer patterns. The default floor lists none.
func TestNeedsNoTestsUnderFloor(t *testing.T) {
	t.Parallel()
	floor := Policy{
		Rules:   []Rule{{Name: "Tests not passing", When: Cond{CI: NotPassing}, Then: Outcome{Kind: Never}}},
		Default: Outcome{Kind: AgentMerges},
	}
	repo := withNoTests(mustPreset("tests_pass"), "docs/**", "assets/**")
	set := func(fl Policy, f Facts) []Set { return []Set{{"server", fl, f}, {"repository", repo, f}} }

	if d := DecideChain(set(floor, noChecks("docs/a.md"))); d.Allowed {
		t.Fatalf("a floor with no list allowed it: %+v", d)
	}
	withList := withNoTests(floor, "docs/**")
	if err := withList.Validate(); err != nil {
		t.Fatal(err)
	}
	if d := DecideChain(set(withList, noChecks("docs/a.md"))); !d.Allowed {
		t.Fatalf("covered by both: %+v", d)
	}
	if d := DecideChain(set(withList, noChecks("assets/a.png"))); d.Allowed || d.Set != 0 {
		t.Fatalf("a pattern the floor doesn't list: %+v", d)
	}
	// A level below that removes the pattern needs tests again.
	if d := DecideChain([]Set{{"server", withList, noChecks("docs/a.md")}, {"repository", mustPreset("tests_pass"), noChecks("docs/a.md")}}); d.Allowed {
		t.Fatalf("removed below: %+v", d)
	}
}

// Right after a push, before any check registered, a covered pull request
// waits for its tests as one not covered does (#3435); 15 minutes later
// with still no check, "Needs no tests" counts.
func TestNeedsNoTestsExpectWaitsAfterPush(t *testing.T) {
	t.Parallel()
	p := withNoTests(mustPreset("tests_pass"), "docs/**")
	young := noChecks("docs/a.md")
	young.HeadAge = time.Minute
	if e := p.Expect(young); e.Allowed || e.Text != "Waits for tests to pass" {
		t.Fatalf("a minute after the push: %+v", e)
	}
	if e := p.Expect(noChecks("docs/a.md")); !e.Allowed {
		t.Fatalf("15 minutes after the push: %+v", e)
	}
}
