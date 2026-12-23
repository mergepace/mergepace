package levels

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
)

// The planner and the improver (launch design, "A ready-made team", part
// 1a): nearest wins; a "locked" level stops changes below; a "stricter"
// one lets lower levels move only towards off; a value Mergepace can't
// read counts as off, never as not set and never as the value from above.
func TestPlannerAndImprover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    Setting
		c    Chain
		want string
	}{
		{"server's planner", Planner, Chain{}, config.PlannerOff},
		{"repository's own planner", Planner, Chain{Repo: level(repoRef, one(Planner, set(config.PlannerAll)))}, config.PlannerAll},
		{"project's planner inherited", Planner, Chain{Project: level(projectRef, one(Planner, set(config.PlannerQuestions))), Repo: level(repoRef, nil)}, config.PlannerQuestions},
		{"locked planner", Planner, Chain{Org: level(orgRef, one(Planner, setLock(config.PlannerQuestions, Locked))),
			Repo: level(repoRef, one(Planner, set(config.PlannerOff)))}, config.PlannerQuestions},
		{"stricter floor holds a looser planner", Planner, Chain{Org: level(orgRef, one(Planner, setLock(config.PlannerQuestions, Stricter))),
			Repo: level(repoRef, one(Planner, set(config.PlannerAll)))}, config.PlannerQuestions},
		{"stricter floor lets a stricter planner be", Planner, Chain{Org: level(orgRef, one(Planner, setLock(config.PlannerQuestions, Stricter))),
			Repo: level(repoRef, one(Planner, set(config.PlannerOff)))}, config.PlannerOff},
		{"stricter floor of off", Planner, Chain{Org: level(orgRef, one(Planner, setLock(config.PlannerOff, Stricter))),
			Repo: level(repoRef, one(Planner, set(config.PlannerQuestionsAndPlans)))}, config.PlannerOff},
		{"unreadable planner is off", Planner, Chain{Org: level(orgRef, one(Planner, set(config.PlannerAll))),
			Repo: level(repoRef, one(Planner, set("everything")))}, config.PlannerOff},
		{"unreadable stricter planner floors with off", Planner, Chain{Org: level(orgRef, one(Planner, setLock("everything", Stricter))),
			Repo: level(repoRef, one(Planner, set(config.PlannerAll)))}, config.PlannerOff},
		{"unreadable locked planner is off", Planner, Chain{Org: level(orgRef, one(Planner, setLock("everything", Locked))),
			Repo: level(repoRef, one(Planner, set(config.PlannerAll)))}, config.PlannerOff},
		{"server's improver", Improver, Chain{}, config.ImproverOff},
		{"repository's own improver", Improver, Chain{Repo: level(repoRef, one(Improver, set(config.ImproverEvery6Hours)))}, config.ImproverEvery6Hours},
		{"locked improver", Improver, Chain{Org: level(orgRef, one(Improver, setLock(config.ImproverOff, Locked))),
			Repo: level(repoRef, one(Improver, set(config.ImproverEvery6Hours)))}, config.ImproverOff},
		{"stricter floor holds a looser improver", Improver, Chain{Org: level(orgRef, one(Improver, setLock(config.ImproverOnceADay, Stricter))),
			Repo: level(repoRef, one(Improver, set(config.ImproverEvery6Hours)))}, config.ImproverOnceADay},
		{"stricter floor lets the improver be off", Improver, Chain{Org: level(orgRef, one(Improver, setLock(config.ImproverOnceADay, Stricter))),
			Repo: level(repoRef, one(Improver, set(config.ImproverOff)))}, config.ImproverOff},
		{"unreadable improver is off", Improver, Chain{Org: level(orgRef, one(Improver, set(config.ImproverEvery6Hours))),
			Repo: level(repoRef, one(Improver, set("hourly")))}, config.ImproverOff},
		{"unreadable stricter improver floors with off", Improver, Chain{Org: level(orgRef, one(Improver, setLock("hourly", Stricter))),
			Repo: level(repoRef, one(Improver, set(config.ImproverEvery6Hours)))}, config.ImproverOff},
	} {
		if got := resolveOK(t, tc.c, server()).Get(tc.s).Value; got != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
	// A server that leaves them out sets nothing: config's defaults (off)
	// then apply, as today.
	if got := resolveOK(t, Chain{}, Level{Ref: serverRef}).Get(Planner); got.Set {
		t.Errorf("planner set nowhere: %+v", got)
	}
	for _, l := range []Level{
		{Ref: orgRef, Settings: one(Planner, set("everything"))},
		{Ref: orgRef, Settings: one(Planner, set(""))},
		{Ref: orgRef, Settings: one(Planner, set(1))},
		{Ref: orgRef, Settings: one(Improver, set("hourly"))},
		{Ref: orgRef, Settings: one(Improver, set(""))},
		{Ref: repoRef, Settings: one(Improver, setLock(config.ImproverOff, Stricter))},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("%s %+v: saved", l.Ref.Kind, l.Settings)
		}
	}
	for _, v := range config.PlannerLevels {
		if err := (Level{Ref: projectRef, Settings: one(Planner, setLock(v, Stricter))}).Validate(); err != nil {
			t.Errorf("planner %s: %v", v, err)
		}
	}
	for _, v := range config.ImproverLevels {
		if err := (Level{Ref: projectRef, Settings: one(Improver, setLock(v, Locked))}).Validate(); err != nil {
			t.Errorf("improver %s: %v", v, err)
		}
	}
}

// The ideas setting (#2648) is inherited like the planner's: the nearest
// level that sets it wins, a lock holds it, a "stricter" one lets lower
// levels move only towards ask, and a value Mergepace can't read counts as
// ask, never as not set and never as the value from above.
func TestIdeas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"server's", Chain{}, config.IdeasAsk},
		{"repository's own", Chain{Repo: level(repoRef, one(Ideas, set(config.IdeasDecide)))}, config.IdeasDecide},
		{"organization's inherited", Chain{Org: level(orgRef, one(Ideas, set(config.IdeasDecide))), Repo: level(repoRef, nil)}, config.IdeasDecide},
		{"project's over the organization's", Chain{Org: level(orgRef, one(Ideas, set(config.IdeasDecide))),
			Project: level(projectRef, one(Ideas, set(config.IdeasAsk))), Repo: level(repoRef, nil)}, config.IdeasAsk},
		{"locked ask", Chain{Org: level(orgRef, one(Ideas, setLock(config.IdeasAsk, Locked))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasDecide)))}, config.IdeasAsk},
		{"locked decide", Chain{Org: level(orgRef, one(Ideas, setLock(config.IdeasDecide, Locked))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasAsk)))}, config.IdeasDecide},
		{"stricter floor of ask holds decide", Chain{Project: level(projectRef, one(Ideas, setLock(config.IdeasAsk, Stricter))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasDecide)))}, config.IdeasAsk},
		{"stricter floor of decide lets ask be", Chain{Org: level(orgRef, one(Ideas, setLock(config.IdeasDecide, Stricter))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasAsk)))}, config.IdeasAsk},
		{"unreadable is ask", Chain{Org: level(orgRef, one(Ideas, set(config.IdeasDecide))),
			Repo: level(repoRef, one(Ideas, set("always")))}, config.IdeasAsk},
		{"unreadable stricter floors with ask", Chain{Org: level(orgRef, one(Ideas, setLock("always", Stricter))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasDecide)))}, config.IdeasAsk},
		{"unreadable locked is ask", Chain{Org: level(orgRef, one(Ideas, setLock("always", Locked))),
			Repo: level(repoRef, one(Ideas, set(config.IdeasDecide)))}, config.IdeasAsk},
	} {
		if got := resolveOK(t, tc.c, server()).Get(Ideas).Value; got != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
	// A server whose own level sets decide with a stricter lock: lower
	// levels may only move towards ask.
	srv := server()
	srv.Settings[Ideas] = setLock(config.IdeasDecide, Stricter)
	if got := resolveOK(t, Chain{Repo: level(repoRef, one(Ideas, set(config.IdeasAsk)))}, srv).Get(Ideas).Value; got != config.IdeasAsk {
		t.Errorf("server's stricter decide: %v, want ask", got)
	}
	if got := resolveOK(t, Chain{}, Level{Ref: serverRef}).Get(Ideas); got.Set {
		t.Errorf("ideas set nowhere: %+v", got)
	}
	for _, l := range []Level{
		{Ref: orgRef, Settings: one(Ideas, set("always"))},
		{Ref: orgRef, Settings: one(Ideas, set(""))},
		{Ref: orgRef, Settings: one(Ideas, set(true))},
		{Ref: repoRef, Settings: one(Ideas, setLock(config.IdeasAsk, Stricter))},
	} {
		if err := l.Validate(); err == nil {
			t.Errorf("%s %+v: saved", l.Ref.Kind, l.Settings)
		}
	}
	for _, v := range config.IdeasLevels {
		for _, k := range []Lock{Locked, Stricter} {
			if err := (Level{Ref: projectRef, Settings: one(Ideas, setLock(v, k))}).Validate(); err != nil {
				t.Errorf("ideas %s %s: %v", v, k, err)
			}
		}
	}
}

// A repository's own branch pattern and types win over the server's, a
// bad one resolves as the default (never none), and Validate refuses it
// with the reason.
func TestBranchNaming(t *testing.T) {
	t.Parallel()
	srv := server()
	repo := level(repoRef, map[Setting]Entry{
		BranchName:  set("{issue}-{slug}"),
		BranchTypes: set(map[string]string{"enhancement": "feat"}),
	})
	eff := resolveOK(t, Chain{Repo: repo}, srv)
	if got := eff.Get(BranchName).Value; got != "{issue}-{slug}" {
		t.Errorf("branch_name = %v", got)
	}
	if got := eff.Get(BranchTypes).Value; !reflect.DeepEqual(got, map[string]string{"enhancement": "feat"}) {
		t.Errorf("branch_types = %v", got)
	}
	bad := level(repoRef, map[Setting]Entry{
		BranchName:  set("{type}/{slug}"),
		BranchTypes: set(map[string]string{"enhancement": "Feat!", "docs": "docs"}),
	})
	eff = resolveOK(t, Chain{Repo: bad}, srv)
	if got := eff.Get(BranchName).Value; got != config.DefaultBranchName {
		t.Errorf("a bad pattern gave %v, want the default", got)
	}
	if got := eff.Get(BranchTypes).Value; !reflect.DeepEqual(got, map[string]string{"docs": "docs"}) {
		t.Errorf("a bad type entry gave %v, want only the good one", got)
	}
	err := bad.Validate()
	if err == nil || !strings.Contains(err.Error(), "{issue} or {task}") {
		t.Errorf("Validate = %v, want the reason", err)
	}
	// Open or locked, never stricter.
	l := level(orgRef, map[Setting]Entry{BranchName: {Value: "{issue}", Lock: Stricter}})
	if err := l.Validate(); err == nil {
		t.Error("stricter on branch_name is allowed")
	}
	locked := level(orgRef, map[Setting]Entry{BranchName: {Value: "{type}/{issue}", Lock: Locked}})
	if err := locked.Validate(); err != nil {
		t.Errorf("a locked pattern: %v", err)
	}
	eff = resolveOK(t, Chain{Org: locked, Repo: repo}, srv)
	if got := eff.Get(BranchName).Value; got != "{type}/{issue}" {
		t.Errorf("locked pattern lost: %v", got)
	}
}

// suggestions.apply is read at each level (the nearest wins), a value that
// isn't ask, auto or try is refused when set and counts as ask when it is
// already saved (fail closed), a lock above wins, and a "stricter" lock
// lets lower levels move only towards ask (ask, then auto, then try).
func TestSuggestionsApply(t *testing.T) {
	t.Parallel()
	ask, auto, try := config.SuggestionsAsk, config.SuggestionsAuto, config.SuggestionsTry
	get := func(c Chain) Resolved { return resolveOK(t, c, server()).Get(SuggestionsApply) }

	if got := get(Chain{Repo: level(repoRef, nil)}); got.Value != auto || got.From != serverRef {
		t.Errorf("not set below the server: %+v, want the server's auto", got)
	}
	for _, tc := range []struct {
		name string
		c    Chain
		want string
		from Ref
	}{
		{"org", Chain{Org: level(orgRef, one(SuggestionsApply, set(ask))), Repo: level(repoRef, nil)}, ask, orgRef},
		{"project", Chain{Org: level(orgRef, one(SuggestionsApply, set(ask))), Project: level(projectRef, one(SuggestionsApply, set(auto))), Repo: level(repoRef, nil)}, auto, projectRef},
		{"repo", Chain{Org: level(orgRef, one(SuggestionsApply, set(auto))), Repo: level(repoRef, one(SuggestionsApply, set(ask)))}, ask, repoRef},
		{"repo try", Chain{Org: level(orgRef, one(SuggestionsApply, set(auto))), Repo: level(repoRef, one(SuggestionsApply, set(try)))}, try, repoRef},
	} {
		if got := get(tc.c); got.Value != tc.want || got.From != tc.from {
			t.Errorf("%s: %+v, want %s from %v", tc.name, got, tc.want, tc.from)
		}
	}

	// Locked above wins over the repository's own.
	c := Chain{Org: level(orgRef, one(SuggestionsApply, setLock(ask, Locked))), Repo: level(repoRef, one(SuggestionsApply, set(auto)))}
	if got := get(c); got.Value != ask || got.LockedBy == nil || *got.LockedBy != orgRef {
		t.Errorf("locked above: %+v, want the org's ask", got)
	}
	c = Chain{Org: level(orgRef, one(SuggestionsApply, setLock(auto, Locked))), Repo: level(repoRef, one(SuggestionsApply, set(ask)))}
	if got := get(c); got.Value != auto || got.LockedBy == nil {
		t.Errorf("auto locked above: %+v, want the org's auto", got)
	}

	// Only stricter above: lower levels move only towards ask.
	for _, tc := range []struct{ floor, own, want string }{
		{auto, try, auto}, {auto, ask, ask}, {auto, auto, auto},
		{ask, try, ask}, {ask, auto, ask},
		{try, try, try}, {try, ask, ask},
	} {
		c := Chain{Org: level(orgRef, one(SuggestionsApply, setLock(tc.floor, Stricter))), Repo: level(repoRef, one(SuggestionsApply, set(tc.own)))}
		if got := get(c); got.Value != tc.want {
			t.Errorf("stricter %s above, %s below: %v, want %s", tc.floor, tc.own, got.Value, tc.want)
		}
	}

	// A value it doesn't know is refused when set, and counts as ask, never
	// as auto from above.
	for _, v := range []string{"always", "", "AUTO "} {
		if err := (Level{Ref: repoRef, Settings: one(SuggestionsApply, set(v))}).Validate(); err == nil || !strings.Contains(err.Error(), "ask, auto or try") {
			t.Errorf("Validate(%q): %v, want a refusal naming ask, auto or try", v, err)
		}
	}
	c = Chain{Org: level(orgRef, one(SuggestionsApply, set(try))), Repo: level(repoRef, one(SuggestionsApply, set("always")))}
	if got := get(c); got.Value != ask {
		t.Errorf("unreadable: %+v, want ask", got)
	}
	for _, l := range []Lock{Stricter, Locked} {
		if err := (Level{Ref: orgRef, Settings: one(SuggestionsApply, setLock(try, l))}).Validate(); err != nil {
			t.Errorf("%s lock: %v", l, err)
		}
	}
}

// qa, qa_url and security (launch design, "QA tester" and "Security
// reviewer", #5348) come from the server, are inherited and locked like
// the improver: off is the strictest, a value Mergepace can't read counts
// as off; qa_url has no stricter way, and one that isn't an https://
// address is refused when set, with what to do next.
func TestQAAndSecurity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    Setting
		c    Chain
		want string
	}{
		{"server's qa", QA, Chain{}, config.QAOff},
		{"repository's own qa", QA, Chain{Repo: level(repoRef, one(QA, set(config.QADaily)))}, config.QADaily},
		{"project's qa inherited", QA, Chain{Project: level(projectRef, one(QA, set(config.QAAfterDeploy))), Repo: level(repoRef, nil)}, config.QAAfterDeploy},
		{"locked qa", QA, Chain{Org: level(orgRef, one(QA, setLock(config.QAOff, Locked))),
			Repo: level(repoRef, one(QA, set(config.QADaily)))}, config.QAOff},
		{"stricter floor holds a looser qa", QA, Chain{Org: level(orgRef, one(QA, setLock(config.QAAfterDeploy, Stricter))),
			Repo: level(repoRef, one(QA, set(config.QADaily)))}, config.QAAfterDeploy},
		{"stricter floor lets qa be off", QA, Chain{Org: level(orgRef, one(QA, setLock(config.QADaily, Stricter))),
			Repo: level(repoRef, one(QA, set(config.QAOff)))}, config.QAOff},
		{"unreadable qa is off", QA, Chain{Org: level(orgRef, one(QA, set(config.QADaily))),
			Repo: level(repoRef, one(QA, set("hourly")))}, config.QAOff},
		{"server's security", Security, Chain{}, config.SecurityOff},
		{"repository's own security", Security, Chain{Repo: level(repoRef, one(Security, set(config.SecurityRiskyMerges)))}, config.SecurityRiskyMerges},
		{"locked security", Security, Chain{Org: level(orgRef, one(Security, setLock(config.SecurityOff, Locked))),
			Repo: level(repoRef, one(Security, set(config.SecurityWeekly)))}, config.SecurityOff},
		{"stricter floor holds a looser security", Security, Chain{Org: level(orgRef, one(Security, setLock(config.SecurityWeekly, Stricter))),
			Repo: level(repoRef, one(Security, set(config.SecurityRiskyMerges)))}, config.SecurityWeekly},
		{"unreadable security is off", Security, Chain{Org: level(orgRef, one(Security, set(config.SecurityWeekly))),
			Repo: level(repoRef, one(Security, set("always")))}, config.SecurityOff},
		{"unreadable stricter security floors with off", Security, Chain{Org: level(orgRef, one(Security, setLock("always", Stricter))),
			Repo: level(repoRef, one(Security, set(config.SecurityRiskyMerges)))}, config.SecurityOff},
		{"server's qa_url", QAURL, Chain{}, ""},
		{"project's qa_url inherited", QAURL, Chain{Project: level(projectRef, one(QAURL, set("https://staging.example.com/"))), Repo: level(repoRef, nil)}, "https://staging.example.com/"},
		{"locked qa_url", QAURL, Chain{Org: level(orgRef, one(QAURL, setLock("https://org.example.com/", Locked))),
			Repo: level(repoRef, one(QAURL, set("https://repo.example.com/")))}, "https://org.example.com/"},
		{"unusable qa_url follows the level above", QAURL, Chain{Org: level(orgRef, one(QAURL, set("https://org.example.com/"))),
			Repo: level(repoRef, one(QAURL, set("http://repo.example.com/")))}, "https://org.example.com/"},
	} {
		if got := resolveOK(t, tc.c, server()).Get(tc.s).Value; got != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		l    Level
		want string
	}{
		{Level{Ref: orgRef, Settings: one(QA, set("hourly"))}, "must be off, after_deploy or daily"},
		{Level{Ref: orgRef, Settings: one(Security, set("always"))}, "must be off, weekly or risky_merges"},
		{Level{Ref: repoRef, Settings: one(QAURL, set("http://staging.example.com/"))}, "must be a full https:// address. Give the app's https:// address"},
		{Level{Ref: repoRef, Settings: one(QAURL, set("https://user:pw@staging.example.com/"))}, "can't hold a user name or password"},
		{Level{Ref: projectRef, Settings: one(QAURL, setLock("https://staging.example.com/", Stricter))}, "can be open or locked"},
	} {
		if err := tc.l.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.l.Settings, err, tc.want)
		}
	}
	for _, l := range []Level{
		{Ref: repoRef, Settings: one(QAURL, set("https://staging.example.com/app"))},
		{Ref: repoRef, Settings: one(QAURL, set("https://10.0.0.5/"))}, // Mergepace never opens it
		{Ref: repoRef, Settings: one(QAURL, set(""))},
		{Ref: projectRef, Settings: one(QA, setLock(config.QADaily, Stricter))},
		{Ref: projectRef, Settings: one(Security, setLock(config.SecurityRiskyMerges, Stricter))},
	} {
		if err := l.Validate(); err != nil {
			t.Errorf("%+v: %v", l.Settings, err)
		}
	}
	for _, s := range []Setting{QA, QAURL, Security} {
		if ChangesDecisions(s) {
			t.Errorf("%s changes merge decisions", s)
		}
	}
}

// triage (launch design, "Triage", #5594) comes from the server, is
// inherited and locked like qa: off is the strictest, a value Mergepace
// can't read counts as off, and setting one is refused with what's allowed.
func TestTriage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    Chain
		want string
	}{
		{"server's", Chain{}, config.TriageOff},
		{"repository's own", Chain{Repo: level(repoRef, one(Triage, set(config.TriageOn)))}, config.TriageOn},
		{"project's inherited", Chain{Project: level(projectRef, one(Triage, set(config.TriageOn))), Repo: level(repoRef, nil)}, config.TriageOn},
		{"locked", Chain{Org: level(orgRef, one(Triage, setLock(config.TriageOff, Locked))),
			Repo: level(repoRef, one(Triage, set(config.TriageOn)))}, config.TriageOff},
		{"stricter off holds on", Chain{Org: level(orgRef, one(Triage, setLock(config.TriageOff, Stricter))),
			Repo: level(repoRef, one(Triage, set(config.TriageOn)))}, config.TriageOff},
		{"stricter on lets it be off", Chain{Org: level(orgRef, one(Triage, setLock(config.TriageOn, Stricter))),
			Repo: level(repoRef, one(Triage, set(config.TriageOff)))}, config.TriageOff},
		{"unreadable is off", Chain{Org: level(orgRef, one(Triage, set(config.TriageOn))),
			Repo: level(repoRef, one(Triage, set("yes")))}, config.TriageOff},
		{"unreadable stricter floors with off", Chain{Org: level(orgRef, one(Triage, setLock("always", Stricter))),
			Repo: level(repoRef, one(Triage, set(config.TriageOn)))}, config.TriageOff},
	} {
		if got := resolveOK(t, tc.c, server()).Get(Triage).Value; got != tc.want {
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
	if err := (Level{Ref: orgRef, Settings: one(Triage, set("yes"))}).Validate(); err == nil || !strings.Contains(err.Error(), "must be off or on") {
		t.Errorf("unreadable: %v, want refused", err)
	}
	if err := (Level{Ref: projectRef, Settings: one(Triage, setLock(config.TriageOn, Stricter))}).Validate(); err != nil {
		t.Errorf("stricter lock: %v", err)
	}
}

// The pull request checklist (#6108): each field from the nearest level
// that sets it, a locked level can't be changed below it (so not
// loosened), "stricter" counts as locked (it has no stricter direction),
// and a list Mergepace can't read counts as the default, not as matching
// nothing.
func TestPRChecklist(t *testing.T) {
	t.Parallel()
	off := false
	get := func(c Chain) prchecks.Settings {
		t.Helper()
		v, _ := resolveOK(t, c, server()).Get(PRChecklist).Value.(prchecks.Settings)
		return v
	}
	if o := get(Chain{}).InForce(); !o.Tests || !o.Docs {
		t.Fatalf("nothing set: %+v", o)
	}
	org := prchecks.Settings{Tests: &off, CodeFiles: []string{"src/**"}}
	repo := prchecks.Settings{TestFiles: []string{"spec/**"}}
	got := get(Chain{Org: level(orgRef, one(PRChecklist, set(org))), Repo: level(repoRef, one(PRChecklist, set(repo)))}).InForce()
	if got.Tests || !got.Docs || !reflect.DeepEqual(got.CodeFiles, []string{"src/**"}) || !reflect.DeepEqual(got.TestFiles, []string{"spec/**"}) {
		t.Errorf("inherited field by field: %+v", got)
	}
	// A repository can't turn a line back off under a locked organization.
	on := prchecks.Settings{Tests: new(bool)}
	*on.Tests = true
	looser := prchecks.Settings{Tests: &off, Docs: &off}
	for _, lock := range []Lock{Locked, Stricter} {
		c := Chain{Org: level(orgRef, one(PRChecklist, setLock(on, lock))), Repo: level(repoRef, one(PRChecklist, set(looser)))}
		if o := get(c).InForce(); !o.Tests || !o.Docs {
			t.Errorf("%s: a repository loosened it: %+v", lock, o)
		}
	}
	bad := prchecks.Settings{TestFiles: []string{""}, Docs: &off}
	if err := (Level{Ref: repoRef, Settings: one(PRChecklist, set(bad))}).Validate(); err == nil {
		t.Error("Validate took an empty pattern")
	}
	c := Chain{Org: level(orgRef, one(PRChecklist, set(prchecks.Settings{TestFiles: []string{"t/**"}}))), Repo: level(repoRef, one(PRChecklist, set(bad)))}
	if o := get(c).InForce(); !reflect.DeepEqual(o.TestFiles, []string{"t/**"}) || o.Docs {
		t.Errorf("unreadable list: %+v, want the level above's and the rest kept", o)
	}
	// The value in force reaches the repository's settings and its config.
	st := Overlay(settings.Settings{}, Level{Ref: repoRef, Settings: one(PRChecklist, set(looser))}, config.Default())
	if st.PRChecklist == nil || st.Apply(config.Default()).PRChecklistInForce().Docs {
		t.Errorf("Overlay: %+v", st.PRChecklist)
	}
	if kept := KeepHeld(settings.Settings{}, st); kept.PRChecklist != st.PRChecklist {
		t.Error("KeepHeld dropped it")
	}
	if got := valueText(PRChecklist, prchecks.Settings{Tests: &off, DocsFiles: []string{}}); got != "tests off, docs files none" {
		t.Errorf("in words: %q", got)
	}
	if got := valueText(PRChecklist, prchecks.Settings{}); got != "the defaults" {
		t.Errorf("in words: %q", got)
	}
}
