package levels

import (
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/mergerule"
)

var (
	fabrikamRef = Ref{Kind: Org, ID: "github.com:100", Name: "fabrikam"}
	repoARef    = Ref{Kind: Repo, ID: "github.com:202", Name: "fabrikam/repo-a"}
	repoBRef    = Ref{Kind: Repo, ID: "github.com:201", Name: "fabrikam/repo-b"}
)

// designBelow is the design's example, with repositories as the only levels
// below an organization: repositories fabrikam/repo-a (1 to 3) and
// fabrikam/repo-b (2 to 4) set their own value.
func designBelow() []Held {
	return []Held{
		{Level: repoARef, Value: AgentRange{Fewest: 1, Most: 3}},
		{Level: repoBRef, Value: AgentRange{Fewest: 2, Most: 4}},
	}
}

func TestLockPreviewLock(t *testing.T) {
	t.Parallel()
	c := LockChange{Setting: Agents, At: fabrikamRef, Was: Open, Now: Locked, Value: AgentRange{Fewest: 1, Most: 2}, Below: designBelow()}
	p := LockPreview(c)
	linesEqual(t, p, "Locking stops 2 lower levels from using their own value: repository fabrikam/repo-a (1 to 3), repository fabrikam/repo-b (2 to 4).")
	if p.Looser {
		t.Error("a lock is never looser")
	}
	c.Below = c.Below[:1]
	linesEqual(t, LockPreview(c), "Locking stops 1 lower level from using its own value: repository fabrikam/repo-a (1 to 3).")
	c.Below, c.More = nil, 0
	linesEqual(t, LockPreview(c), "No lower level sets its own value, so locking stops none.")
	c.Below, c.More = designBelow(), 3
	linesEqual(t, LockPreview(c), "Locking stops 5 lower levels from using their own value: repository fabrikam/repo-a (1 to 3), repository fabrikam/repo-b (2 to 4), and 3 more.")
}

func TestLockPreviewUnlock(t *testing.T) {
	t.Parallel()
	// Locked at 1 to 3: repo-b's 2 to 4 is looser, repo-a's isn't.
	c := LockChange{Setting: Agents, At: fabrikamRef, Was: Locked, Now: Open, Value: AgentRange{Fewest: 1, Most: 3}, Below: designBelow()}
	p := LockPreview(c)
	linesEqual(t, p,
		"Looser: repository fabrikam/repo-b's own value of agents at the same time applies again (2 to 4); it is looser than the locked value (1 to 3).",
		"Unlocking lets 2 lower levels use their own value again: repository fabrikam/repo-a (1 to 3), repository fabrikam/repo-b (2 to 4).")
	if !p.Looser {
		t.Error("Looser = false with a Looser: line")
	}
	// Locked at 2 to 5: nothing kept is looser (a higher "at least" is
	// looser too, #4624).
	c.Value = AgentRange{Fewest: 2, Most: 5}
	p = LockPreview(c)
	linesEqual(t, p, "Nothing gets looser.",
		"Unlocking lets 2 lower levels use their own value again: repository fabrikam/repo-a (1 to 3), repository fabrikam/repo-b (2 to 4).")
	if p.Looser {
		t.Error("Looser = true with nothing looser")
	}
	// A value that can't be read, and levels not listed, count as looser.
	c.Below = []Held{{Level: repoBRef, Unusable: true}}
	c.More = 2
	p = LockPreview(c)
	linesEqual(t, p,
		"Looser: repository fabrikam/repo-b's own value of agents at the same time can't be read, so it counts as looser than the locked value.",
		"Looser: 2 more lower levels not listed here may be looser than the locked value.",
		"Unlocking lets 3 lower levels use their own value again: repository fabrikam/repo-b (can't be read), and 2 more.")
	if !p.Looser {
		t.Error("Looser = false for values that can't be compared")
	}
	c.Below, c.More = nil, 0
	linesEqual(t, LockPreview(c), "Nothing gets looser.", "No lower level sets its own value, so unlocking changes nothing below.")
}

// Merge rules kept below are compared by the Rules design's comparison: a
// looser set gets a line without values (they don't fit on one).
func TestLockPreviewUnlockMergeRules(t *testing.T) {
	t.Parallel()
	agent := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	never := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.Never}}
	c := LockChange{Setting: Merge, At: fabrikamRef, Was: Locked, Now: Open, Value: people1,
		Below: []Held{{Level: repoBRef, Value: agent}, {Level: Ref{Kind: Repo, ID: "github.com:9"}, Value: never}}}
	linesEqual(t, LockPreview(c),
		"Looser: repository fabrikam/repo-b's own value of merge rules applies again; it is looser than the locked value.",
		"Unlocking lets 2 lower levels use their own value again: repository fabrikam/repo-b, a repository Mergepace knows only by its ID (github.com:9).")
}

func TestLockPreviewStricterAndSame(t *testing.T) {
	t.Parallel()
	c := LockChange{Setting: Agents, At: fabrikamRef, Was: Open, Now: Stricter, Value: AgentRange{Fewest: 1, Most: 3}, Below: designBelow()}
	linesEqual(t, LockPreview(c),
		"Lower levels can then change agents at the same time only to make it stricter (the most can only go down).",
		"2 lower levels set their own value: repository fabrikam/repo-a (1 to 3), repository fabrikam/repo-b (2 to 4). Where one is looser, organization fabrikam's value decides.")
	c.Was = Stricter
	linesEqual(t, LockPreview(c), "Nothing changes: the lock is already only to make it stricter.")
	// Locked to "only stricter" is an unlock: the kept values apply again,
	// within the floor.
	c.Was = Locked
	if p := LockPreview(c); !p.Looser || len(p.Lines) != 2 {
		t.Errorf("locked to only stricter: %q", p.Lines)
	}
	// A lock Mergepace doesn't know counts as locked.
	c.Was, c.Now = Lock("frozen"), Locked
	linesEqual(t, LockPreview(c), "Nothing changes: the lock is already locked.")
}

// Each setting's stricter direction decides what is looser; a setting
// without one is never looser.
func TestLooserThan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		s            Setting
		locked, kept any
		looser       bool
	}{
		{Agents, AgentRange{1, 3}, AgentRange{1, 2}, false},
		{Agents, AgentRange{1, 3}, AgentRange{1, 4}, true},
		{RiskyFiles, []string{"**/auth/**"}, []string{"**/auth/**", "**/x/**"}, false},
		{RiskyFiles, []string{"**/auth/**"}, []string{"**/x/**"}, true},
		{Reviewers, []string{"alice", "bob"}, []string{"alice"}, false},
		{Reviewers, []string{"alice"}, []string{"alice", "eve"}, true},
		{Mode, "watch", "full", true},
		{Mode, "full", "watch", false},
		{MaxPerHour, 2, 5, true},
		{Label, "a", "b", false},
		{Agents, nil, AgentRange{1, 1}, true},
	} {
		d := mustDef(tc.s)
		if got := looserThan(d, tc.locked, tc.kept); got != tc.looser {
			t.Errorf("%s: %v below %v: looser %v, want %v", tc.s, tc.kept, tc.locked, got, tc.looser)
		}
	}
}

// An undo back to "not set" puts nil back (#3330): LooserThan never panics,
// whatever comes on either side, for any setting.
func TestLooserThanNilNeverPanics(t *testing.T) {
	t.Parallel()
	for _, d := range defs {
		values := []any{nil, d.zero, emptyIfNil(d, nil), struct{}{}}
		for _, from := range values {
			for _, to := range values {
				func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("%s: LooserThan(%#v, %#v) panics: %v", d.Setting, from, to, r)
						}
					}()
					LooserThan(d.Setting, from, to)
				}()
			}
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s: looserThan(%#v, nil) panics: %v", d.Setting, from, r)
					}
				}()
				if !looserThan(d, from, nil) {
					t.Errorf("%s: looserThan(%#v, nil) = false, want true (a kept value that can't be used is looser)", d.Setting, from)
				}
			}()
		}
	}
}

// For a list setting nil is "not set", the empty list; for any other
// setting a nil, and a value of the wrong type, count as looser.
func TestLooserThanNil(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		s        Setting
		from, to any
		looser   bool
	}{
		// Turning off fewer found files is stricter: none is the strictest.
		{RiskyFoundOff, []string{"**/x/**"}, nil, false},
		{RiskyFoundOff, nil, []string{"**/x/**"}, true},
		{RiskyFoundOff, nil, nil, false},
		{RiskyFoundOff, []string{}, nil, false},
		// More risky files is stricter: none is the loosest.
		{RiskyFiles, []string{"**/auth/**"}, nil, true},
		{RiskyFiles, nil, []string{"**/auth/**"}, false},
		{RiskyFiles, nil, nil, false},
		// Fewer trusted reviewers is stricter.
		{Reviewers, []string{"alice"}, nil, false},
		{Reviewers, nil, []string{"alice"}, true},
		{AgentDetection, Detection{Authors: []string{"bot"}}, nil, true},
		{AgentDetection, nil, Detection{Authors: []string{"bot"}}, false},
		// Not a list: nil can't be compared (fail closed).
		{Agents, AgentRange{1, 3}, nil, true},
		{Agents, nil, AgentRange{1, 1}, true},
		{MaxPerHour, 5, nil, true},
		{Mode, "full", nil, true},
		{Merge, people1, nil, true},
		// The wrong type can't be used.
		{RiskyFoundOff, []string{"**/x/**"}, "**/x/**", true},
		{RiskyFiles, 3, []string{"**/auth/**"}, true},
	} {
		if got := LooserThan(tc.s, tc.from, tc.to); got != tc.looser {
			t.Errorf("%s: LooserThan(%#v, %#v) = %v, want %v", tc.s, tc.from, tc.to, got, tc.looser)
		}
	}
}

func TestKeptPartialRepoFilesNotLooser(t *testing.T) {
	t.Parallel()
	d, _ := Lookup(RepoFiles)
	locked := map[string]string{"agents": "required"}
	cases := []struct {
		name   string
		kept   map[string]string
		looser bool
	}{
		{"a kind the lock doesn't set", map[string]string{"readme": "required"}, false},
		{"the locked kind at the same value", map[string]string{"agents": "required"}, false},
		{"the locked kind looser", map[string]string{"agents": "off"}, true},
		{"one kind looser among others", map[string]string{"agents": "recommended", "readme": "required"}, true},
	}
	for _, tc := range cases {
		if got := looserThan(d, locked, tc.kept); got != tc.looser {
			t.Errorf("%s: looserThan = %v, want %v", tc.name, got, tc.looser)
		}
	}
}

// looserThan and capLooser agree on every cap case: a bigger number of most
// agents, fewest agents or minutes a task is held is looser (#4624).
func TestLooserThanAgreesWithCapLooser(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		s        Setting
		from, to any
		looser   bool
	}{
		{ClaimMinutes, 30, 60, true},
		{ClaimMinutes, 60, 30, false},
		{ClaimMinutes, 30, 30, false},
		{Agents, AgentRange{1, 4}, AgentRange{2, 4}, true},
		{Agents, AgentRange{2, 4}, AgentRange{1, 4}, false},
		{Agents, AgentRange{1, 4}, AgentRange{1, 5}, true},
		{Agents, AgentRange{1, 5}, AgentRange{1, 4}, false},
		{Agents, AgentRange{1, 4}, AgentRange{1, 4}, false},
	} {
		if got := LooserThan(tc.s, tc.from, tc.to); got != tc.looser {
			t.Errorf("LooserThan(%s, %v, %v) = %v, want %v", tc.s, tc.from, tc.to, got, tc.looser)
		}
		lines, _ := capLooser(tc.s, Resolved{Set: true, Value: tc.from}, Resolved{Set: true, Value: tc.to})
		if (len(lines) > 0) != tc.looser {
			t.Errorf("capLooser(%s, %v, %v) = %q, want looser %v", tc.s, tc.from, tc.to, lines, tc.looser)
		}
	}
	// A value that can't be read stays looser (fail closed).
	if !LooserThan(ClaimMinutes, 30, "soon") || !LooserThan(Agents, AgentRange{1, 4}, 3) {
		t.Error("an unreadable value should count as looser")
	}
}

// Rules for agents add up: locking stops new blocks only, so the blocks
// lower levels set keep being sent, and unlocking loosens nothing.
func TestLockPreviewAgentRules(t *testing.T) {
	t.Parallel()
	below := []Held{{Level: repoARef, Value: blocks("Repo A rule")}, {Level: repoBRef, Value: blocks("Repo rule")}}
	c := LockChange{Setting: AgentRules, At: fabrikamRef, Was: Open, Now: Locked, Value: blocks("Org rule"), Below: below}
	p := LockPreview(c)
	linesEqual(t, p, "Lower levels can then only remove their own rules for agents, not add any.",
		"2 lower levels set their own, and they keep being sent: repository fabrikam/repo-a, repository fabrikam/repo-b.")
	if p.Looser {
		t.Error("a lock is never looser")
	}
	c.Below = nil
	linesEqual(t, LockPreview(c), "Lower levels can then only remove their own rules for agents, not add any.")
	c.Was, c.Now, c.Below = Locked, Open, below
	p = LockPreview(c)
	linesEqual(t, p, "Nothing gets looser.", "Lower levels can then add rules for agents again.")
	if p.Looser {
		t.Error("unlocking rules sent all along is not looser")
	}
	c.Setting, c.Value, c.Below = References, nil, nil
	linesEqual(t, LockPreview(c), "Nothing gets looser.", "Lower levels can then add references again.")
}

func TestLooserThanAgentRules(t *testing.T) {
	t.Parallel()
	two := blocks("A", "B")
	edited := blocks("A", "B")
	edited[1].Text = "Changed."
	ref := func(addr string) agentrules.Reference {
		return agentrules.Reference{Source: "web", Address: "https://example.com/" + addr, Title: addr}
	}
	for _, tc := range []struct {
		name     string
		s        Setting
		from, to any
		looser   bool
	}{
		{"one removed", AgentRules, two, two[:1], true},
		{"all removed", AgentRules, two, nil, true},
		{"one edited", AgentRules, two, edited, true},
		{"one added", AgentRules, two[:1], two, false},
		{"from none", AgentRules, nil, two, false},
		{"reordered", AgentRules, two, []agentrules.Block{two[1], two[0]}, false},
		{"can't be read", AgentRules, two, "rules", true},
		{"reference removed", References, []agentrules.Reference{ref("a"), ref("b")}, []agentrules.Reference{ref("b")}, true},
		{"reference added", References, []agentrules.Reference{ref("a")}, []agentrules.Reference{ref("a"), ref("b")}, false},
	} {
		if got := LooserThan(tc.s, tc.from, tc.to); got != tc.looser {
			t.Errorf("%s: looser %v, want %v", tc.name, got, tc.looser)
		}
	}
}

// A workspace's shared budget below an organization's lock of usage
// budgets is named as one (#805), as a project's budget was.
func TestLockPreviewShared(t *testing.T) {
	t.Parallel()
	shared := Ref{Kind: Shared, ID: "0192f0a0-0000-7000-8000-000000000001", Name: "Mobile app"}
	c := LockChange{Setting: UsageBudgets, At: fabrikamRef, Was: Open, Now: Locked, Below: []Held{{Level: shared}}}
	linesEqual(t, LockPreview(c), "Locking stops 1 lower level from using its own value: shared budget Mobile app.")
}
