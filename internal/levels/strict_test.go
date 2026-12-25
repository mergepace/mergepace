package levels

import (
	"reflect"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/mergerule"
)

var (
	needsReviewer = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	agentMerges   = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	// agentsNeedReviewer: agents' pull requests need a reviewer agent, others
	// the agent may merge.
	agentsNeedReviewer = mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Agents' work", When: mergerule.Cond{OpenedBy: mergerule.ByAgent}, Then: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}},
		Default: mergerule.Outcome{Kind: mergerule.AgentMerges},
	}
	green = mergerule.Facts{Number: 7, Head: "abc", Files: []string{"app/main.go"}, CI: mergerule.Passing}
)

func byBranch(branch string) func(Detection) bool {
	return func(d Detection) bool { return d.Lists(branch, "someone") }
}

func decide(eff Effective, approvedBy []string, branch string) mergerule.ChainDecision {
	return mergerule.DecideChain(eff.MergeChain(green, approvedBy, byBranch(branch)))
}

// A repository that trusts its own reviewer account doesn't meet an
// organization floor that needs a reviewer agent with that account's
// approval alone.
func TestFloorDoesntTrustTheRepositorysReviewer(t *testing.T) {
	c := Chain{
		Org: level(orgRef, one(Merge, setLock(needsReviewer, Stricter))),
		Repo: level(repoRef, map[Setting]Entry{
			Merge:     set(needsReviewer),
			Reviewers: set([]string{"rev-bot"}),
		}),
	}
	eff := resolveOK(t, c, server())
	if len(eff.MergeSets) != 2 || eff.MergeSets[0].Level != orgRef || eff.MergeSets[1].Level != repoRef {
		t.Fatalf("sets %+v", eff.MergeSets)
	}
	if got := eff.MergeSets[0].Reviewers; len(got) != 0 {
		t.Errorf("floor trusts %v, want nobody", got)
	}
	if got := eff.MergeSets[1].Policy.Reviewers; !reflect.DeepEqual(got, []string{"rev-bot"}) {
		t.Errorf("set in force trusts %v", got)
	}
	d := decide(eff, []string{"Rev-Bot"}, "fix/x")
	if d.Allowed || d.Set != 0 || d.Level != "organization fabrikam" {
		t.Errorf("rev-bot alone: %+v", d)
	}
	// The repository's own set alone would allow it.
	if d := mergerule.DecideChain(eff.MergeChain(green, []string{"Rev-Bot"}, nil)[1:]); !d.Allowed {
		t.Errorf("repository set: %+v", d)
	}
	// An approval that counts for every set (through Mergepace) meets both.
	base := green
	base.Reviewers = []string{"octo/reviewer-1"}
	if d := mergerule.DecideChain(eff.MergeChain(base, []string{"rev-bot"}, nil)); !d.Allowed {
		t.Errorf("through Mergepace: %+v", d)
	}
	// Once the organization trusts it too, its approval meets the floor.
	c.Org.Settings[Reviewers] = set([]string{"rev-bot"})
	eff = resolveOK(t, c, server())
	if d := decide(eff, []string{"rev-bot"}, "fix/x"); !d.Allowed {
		t.Errorf("trusted at the organization: %+v", d)
	}
}

// A shorter repository risky-files list doesn't shorten the floor's list.
func TestShorterRiskyFilesDontShortenTheFloor(t *testing.T) {
	floor := []string{"**/migrations/**", "**/billing/**"}
	c := Chain{
		Org: level(orgRef, map[Setting]Entry{
			Merge:      setLock(needsReviewer, Stricter),
			RiskyFiles: setLock(floor, Stricter),
		}),
		Repo: level(repoRef, map[Setting]Entry{
			Merge:      set(agentMerges),
			RiskyFiles: set([]string{"**/MIGRATIONS/**", "docs/secret/**"}),
		}),
	}
	eff := resolveOK(t, c, server())
	want := []string{"**/migrations/**", "**/billing/**", "docs/secret/**"}
	if got := eff.Get(RiskyFiles).Value; !reflect.DeepEqual(got, want) {
		t.Errorf("in force %v, want %v", got, want)
	}
	for _, s := range eff.MergeSets {
		if !reflect.DeepEqual(s.RiskyFiles, want) {
			t.Errorf("set %s: %v, want %v", s.Level.Name, s.RiskyFiles, want)
		}
	}
	// Without a lock on the list, the floor still sees its own level's list,
	// added to the repository's.
	c.Org.Settings[RiskyFiles] = set(floor)
	eff = resolveOK(t, c, server())
	if got := eff.Get(RiskyFiles).Value; !reflect.DeepEqual(got, []string{"**/MIGRATIONS/**", "docs/secret/**"}) {
		t.Errorf("open list in force: %v", got)
	}
	if got := eff.MergeSets[0].RiskyFiles; !reflect.DeepEqual(got, want) {
		t.Errorf("floor's list %v, want %v", got, want)
	}
	if got := eff.MergeSets[1].RiskyFiles; !reflect.DeepEqual(got, []string{"**/MIGRATIONS/**", "docs/secret/**"}) {
		t.Errorf("repository's list %v", got)
	}
	// The floor's own value isn't changed.
	if !reflect.DeepEqual(floor, []string{"**/migrations/**", "**/billing/**"}) {
		t.Errorf("floor changed: %v", floor)
	}
}

// A repository that removes a branch prefix still has those pull requests
// treated as agents' by the floor.
func TestRemovedBranchPrefixStillAnAgentForTheFloor(t *testing.T) {
	srv := server() // claude/
	c := Chain{
		Org: level(orgRef, map[Setting]Entry{
			Merge:          setLock(agentsNeedReviewer, Stricter),
			AgentDetection: set(Detection{BranchPrefixes: []string{"claude/", "codex/"}}),
		}),
		Repo: level(repoRef, map[Setting]Entry{
			Merge:          set(agentsNeedReviewer),
			AgentDetection: set(Detection{BranchPrefixes: []string{"claude/"}}),
		}),
	}
	eff := resolveOK(t, c, srv)
	if got := eff.Get(AgentDetection).Value.(Detection).BranchPrefixes; !reflect.DeepEqual(got, []string{"claude/"}) {
		t.Errorf("open detection in force: %v", got)
	}
	if !eff.MergeSets[0].Agents.Lists("codex/fix", "") || eff.MergeSets[1].Agents.Lists("codex/fix", "") {
		t.Errorf("detection per set: %+v", eff.MergeSets)
	}
	d := decide(eff, nil, "codex/fix")
	if d.Allowed || d.Level != "organization fabrikam" || d.Rule != 1 {
		t.Errorf("codex/ branch: %+v", d)
	}
	if d := decide(eff, nil, "people/fix"); !d.Allowed {
		t.Errorf("a person's branch: %+v", d)
	}
	// Locked "only stricter", the prefixes are added for the repository too.
	c.Org.Settings[AgentDetection] = setLock(Detection{BranchPrefixes: []string{"codex/"}, Authors: []string{"Bot-A"}}, Stricter)
	c.Repo.Settings[AgentDetection] = set(Detection{BranchPrefixes: []string{"claude/"}, Authors: []string{"bot-a", "bot-b"}})
	want := Detection{BranchPrefixes: []string{"codex/", "claude/"}, Authors: []string{"Bot-A", "bot-b"}}
	if got := resolveOK(t, c, srv).Get(AgentDetection).Value; !reflect.DeepEqual(got, want) {
		t.Errorf("stricter detection: %+v, want %+v", got, want)
	}
}

// A repository (or organization) that adds a branch prefix of its own
// keeps the server's prefixes and accounts in every merge set: a level keeps
// only its additions to the server's lists (Copy), so leaving them out would
// stop counting claude/ as agents' work.
func TestMergeSetsKeepTheServersAgentLists(t *testing.T) {
	t.Parallel()
	srv := server()
	srv.Settings[AgentDetection] = set(Detection{BranchPrefixes: []string{"claude/", "codex/"}, Authors: []string{"Server-Bot"}})
	c := Chain{
		Org: level(orgRef, map[Setting]Entry{
			Merge:          setLock(agentsNeedReviewer, Stricter),
			AgentDetection: set(Detection{BranchPrefixes: []string{"org/"}}),
		}),
		Repo: level(repoRef, map[Setting]Entry{
			Merge:          set(agentsNeedReviewer),
			AgentDetection: set(Detection{BranchPrefixes: []string{"mine/"}, Authors: []string{"server-bot", "repo-bot"}}),
		}),
	}
	eff := resolveOK(t, c, srv)
	if len(eff.MergeSets) != 2 {
		t.Fatalf("sets %+v", eff.MergeSets)
	}
	want := []Detection{
		{BranchPrefixes: []string{"org/", "mine/", "claude/", "codex/"}, Authors: []string{"server-bot", "repo-bot"}},
		{BranchPrefixes: []string{"mine/", "claude/", "codex/"}, Authors: []string{"server-bot", "repo-bot"}},
	}
	for i, s := range eff.MergeSets {
		if !reflect.DeepEqual(s.Agents, want[i]) {
			t.Errorf("set %s: %+v, want %+v", s.Level.Name, s.Agents, want[i])
		}
	}
	// A server branch is an agent's for every set, so a reviewer agent is
	// needed; a person's branch isn't.
	for _, branch := range []string{"claude/fix", "codex/fix", "mine/fix"} {
		if d := decide(eff, nil, branch); d.Allowed {
			t.Errorf("%s: allowed without a reviewer agent: %+v", branch, d)
		}
	}
	if d := decide(eff, nil, "people/fix"); !d.Allowed {
		t.Errorf("a person's branch: %+v", d)
	}
	if !eff.MergeSets[1].Agents.Lists("main", "SERVER-BOT") {
		t.Errorf("server's account not an agent's: %+v", eff.MergeSets[1].Agents)
	}
	// The server's own value isn't changed.
	if got := srv.Settings[AgentDetection].Value.(Detection).BranchPrefixes; !reflect.DeepEqual(got, []string{"claude/", "codex/"}) {
		t.Errorf("server's list changed: %v", got)
	}
	// With nothing of its own below, a set has the server's lists alone.
	delete(c.Org.Settings, AgentDetection)
	delete(c.Repo.Settings, AgentDetection)
	for _, s := range resolveOK(t, c, srv).MergeSets {
		if !reflect.DeepEqual(s.Agents, Detection{BranchPrefixes: []string{"claude/", "codex/"}, Authors: []string{"Server-Bot"}}) {
			t.Errorf("set %s without additions: %+v", s.Level.Name, s.Agents)
		}
	}
}

func TestReviewersIntersectedListsAdded(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Reviewers, setLock([]string{"a", "B", "c"}, Stricter))),
		Repo: onRepo(one(Reviewers, setLock([]string{"b", "c", "d"}, Stricter)), one(Reviewers, set([]string{" b ", "c", "e"}))),
	}
	got := resolveOK(t, c, server()).Get(Reviewers)
	if !reflect.DeepEqual(got.Value, []string{"b", "c"}) || len(got.Floors) != 2 {
		t.Errorf("reviewers %+v", got)
	}
	// Without the repository's own list, the workspace's is in force, still
	// intersected with the organization's.
	c.Repo = onRepo(one(Reviewers, setLock([]string{"b", "c", "d"}, Stricter)), nil)
	if got := resolveOK(t, c, server()).Get(Reviewers).Value; !reflect.DeepEqual(got, []string{"b", "c"}) {
		t.Errorf("workspace's own: %v", got)
	}
	// A floor that nobody at or above sets trusts nobody (fail closed).
	srv := server()
	delete(srv.Settings, Reviewers)
	c = Chain{
		Org:  level(orgRef, one(Reviewers, Entry{Lock: Stricter})),
		Repo: level(repoRef, one(Reviewers, set([]string{"rev-bot"}))),
	}
	got = resolveOK(t, c, srv).Get(Reviewers)
	if v := got.Value.([]string); len(v) != 0 || len(got.Floors) != 1 {
		t.Errorf("unset floor: %+v", got)
	}
	// Risky files: added, repeats (any case) and blanks dropped.
	c = Chain{
		Org:  level(orgRef, one(RiskyFiles, setLock([]string{"a/**", "B/**"}, Stricter))),
		Repo: level(repoRef, one(RiskyFiles, set([]string{"b/**", "", "c/**"}))),
	}
	if got := resolveOK(t, c, server()).Get(RiskyFiles).Value; !reflect.DeepEqual(got, []string{"a/**", "B/**", "c/**"}) {
		t.Errorf("risky files %v", got)
	}
}

// Each set's facts come from its own level: the set in force from the level
// in force (a lock without its own value counts as that level), every floor
// from its own, the server's included.
func TestMergeSetsTopFirstEachAtItsLevel(t *testing.T) {
	srv := server()
	srv.Settings[Merge] = setLock(needsReviewer, Stricter)
	srv.Settings[Reviewers] = set([]string{"server-bot"})
	c := Chain{
		Org: level(orgRef, map[Setting]Entry{Merge: set(agentMerges), Reviewers: set([]string{"server-bot", "org-bot"})}),
		Repo: onRepo(map[Setting]Entry{
			Merge:     {Lock: Locked},
			Reviewers: set([]string{"project-bot"}),
		}, map[Setting]Entry{Merge: set(needsReviewer), Reviewers: set([]string{"repo-bot"})}),
	}
	eff := resolveOK(t, c, srv)
	var levels []Ref
	var trusted [][]string
	for _, s := range eff.MergeSets {
		levels = append(levels, s.Level)
		trusted = append(trusted, s.Reviewers)
	}
	if !reflect.DeepEqual(levels, []Ref{serverRef, orgRef}) {
		t.Fatalf("levels %v", levels)
	}
	if !reflect.DeepEqual(trusted, [][]string{{"server-bot"}, {"project-bot"}}) {
		t.Errorf("trusted %v", trusted)
	}
	if !reflect.DeepEqual(eff.MergeSets[1].Policy.Rules, agentMerges.Rules) || eff.MergeSets[1].Policy.Default != agentMerges.Default {
		t.Errorf("set in force %+v", eff.MergeSets[1].Policy)
	}
	chain := eff.MergeChain(green, []string{"project-bot", "repo-bot"}, nil)
	if chain[0].Level != "this server's minimum" || chain[1].Level != "organization fabrikam" {
		t.Errorf("names %q, %q", chain[0].Level, chain[1].Level)
	}
	if !slices.Equal(chain[0].Facts.Reviewers, nil) || !slices.Equal(chain[1].Facts.Reviewers, []string{"project-bot"}) {
		t.Errorf("facts %v / %v", chain[0].Facts.Reviewers, chain[1].Facts.Reviewers)
	}
	if d := mergerule.DecideChain(chain); d.Allowed || d.Level != "this server's minimum" {
		t.Errorf("decision %+v", d)
	}
}

func TestNoMergeRulesNoSets(t *testing.T) {
	srv := server()
	delete(srv.Settings, Merge)
	eff := resolveOK(t, Chain{}, srv)
	if eff.MergeSets != nil || len(eff.MergeChain(green, nil, nil)) != 0 {
		t.Errorf("sets %+v", eff.MergeSets)
	}
	if d := mergerule.DecideChain(eff.MergeChain(green, nil, nil)); d.Allowed {
		t.Errorf("empty chain allowed: %+v", d)
	}
	// Merge rules only at the server: one set, the server's.
	eff = resolveOK(t, Chain{}, server())
	if len(eff.MergeSets) != 1 || eff.MergeSets[0].Level != serverRef {
		t.Errorf("server only: %+v", eff.MergeSets)
	}
}

func TestFactsLeaveTheReadAlone(t *testing.T) {
	s := MergeSet{Reviewers: []string{"Rev-Bot"}, Agents: Detection{Authors: []string{"agent-1"}}}
	base := green
	base.Reviewers = make([]string, 1, 4)
	base.Reviewers[0] = "octo/reviewer"
	base.ByAgent = true
	f := s.Facts(base, []string{"other", " rev-bot "}, func(d Detection) bool { return d.Lists("main", "AGENT-1") })
	if !reflect.DeepEqual(f.Reviewers, []string{"octo/reviewer", "rev-bot"}) || !f.ByAgent {
		t.Errorf("facts %+v", f)
	}
	if !reflect.DeepEqual(base.Reviewers, []string{"octo/reviewer"}) || base.Reviewers[:2][1] != "" {
		t.Errorf("base changed: %v", base.Reviewers[:2])
	}
	if f := s.Facts(base, nil, nil); f.ByAgent {
		t.Error("ByAgent without a check")
	}
	if (Detection{BranchPrefixes: []string{""}}).Lists("x", "") {
		t.Error("a blank prefix lists everything")
	}
}

// A "stricter" level without its own value, below the level the rules come
// from and above a lock without its own value, still floors with its own
// facts: the lock's level can't trust its own reviewer past it.
func TestStricterLevelAboveAValuelessLockKeepsItsFacts(t *testing.T) {
	c := Chain{
		Org:  level(orgRef, one(Merge, Entry{Lock: Stricter})),
		Repo: onRepo(map[Setting]Entry{Merge: {Lock: Locked}, Reviewers: set([]string{"project-bot"})}, nil),
	}
	eff := resolveOK(t, c, server()) // the server sets the rules
	if got := eff.Get(Merge); got.From != serverRef || got.Floors != nil {
		t.Fatalf("merge %+v", got)
	}
	if len(eff.MergeSets) != 2 || eff.MergeSets[0].Level != orgRef || eff.MergeSets[1].Level != orgRef {
		t.Fatalf("sets %+v", eff.MergeSets)
	}
	if len(eff.MergeSets[0].Reviewers) != 0 || !reflect.DeepEqual(eff.MergeSets[1].Reviewers, []string{"project-bot"}) {
		t.Errorf("trusted %v / %v", eff.MergeSets[0].Reviewers, eff.MergeSets[1].Reviewers)
	}
}

// #1418 item 7: found entries join every set's risky-files list and rules,
// once (case ignored), without changing the sets they came from.
func TestWithFoundJoinsEverySet(t *testing.T) {
	c := Chain{
		Org: level(orgRef, map[Setting]Entry{
			Merge:      setLock(needsReviewer, Stricter),
			RiskyFiles: setLock([]string{"**/billing/**"}, Stricter),
		}),
		Repo: level(repoRef, map[Setting]Entry{Merge: set(agentMerges)}),
	}
	eff := resolveOK(t, c, server())
	before := slices.Clone(eff.MergeSets[0].RiskyFiles)
	got := eff.WithFound([]string{"ledger/**", "**/BILLING/**"})
	if len(got.MergeSets) != len(eff.MergeSets) || len(got.MergeSets) < 2 {
		t.Fatalf("sets %d, want %d (at least 2)", len(got.MergeSets), len(eff.MergeSets))
	}
	for _, s := range got.MergeSets {
		if !slices.Contains(s.RiskyFiles, "ledger/**") || slices.Contains(s.RiskyFiles, "**/BILLING/**") {
			t.Errorf("set %s: %v", s.Level.Name, s.RiskyFiles)
		}
		if !slices.Contains(s.Policy.RiskyPaths(), "ledger/**") {
			t.Errorf("set %s rules: %v", s.Level.Name, s.Policy.RiskyPaths())
		}
	}
	if !reflect.DeepEqual(eff.MergeSets[0].RiskyFiles, before) {
		t.Errorf("the sets it came from changed: %v", eff.MergeSets[0].RiskyFiles)
	}
	if e := eff.WithFound(nil); !reflect.DeepEqual(e, eff) {
		t.Error("nothing found changed the sets")
	}
}
