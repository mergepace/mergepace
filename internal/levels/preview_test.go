package levels

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

var (
	clientXRef = Ref{Kind: Group, ID: "0192f0a0-0000-7000-8000-000000000002", Name: "Client X"}
	people1    = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
)

func linesEqual(t *testing.T, got Preview, want ...string) {
	t.Helper()
	if !slices.Equal(got.Lines, want) {
		t.Errorf("lines:\n%s\nwant:\n%s", strings.Join(got.Lines, "\n"), strings.Join(want, "\n"))
	}
}

// designMove is the design's example: fabrikam/app moves from project Client X
// to project Mobile app. A project holds no settings, so the values that
// differ are the ones the workspace set on the repository (copied from
// each project when projects became groups), in the place a project's sat.
func designMove() Move {
	before := withWS(Chain{
		Org:  level(orgRef, one(Merge, set(needsReviewer))),
		Repo: level(repoRef, map[Setting]Entry{ClaimMinutes: set(180), Instructions: set("Run make check.")}),
	}, clientXRef, map[Setting]Entry{
		Merge:      set(people1),
		RiskyFiles: set([]string{"**/billing/**", "**/payroll/**", "**/tax/**", "**/migrations/**"}),
		Agents:     set(AgentRange{Fewest: 1, Most: 2}),
	})
	after := withWS(before, projectRef, map[Setting]Entry{
		Agents:       set(AgentRange{Fewest: 1, Most: 3}),
		Instructions: setLock("Read AGENTS.md.", Locked),
	})
	return Move{Repo: "fabrikam/app", Before: before, After: after, FromProject: "Client X", ToProject: "Mobile app"}
}

// The design's example, in its order and words: looser lines first, then
// the other changes, then the kept values, then the last line.
func TestMovePreviewLooserFirst(t *testing.T) {
	t.Parallel()
	p, err := MovePreview(designMove(), server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		"Moving fabrikam/app from group Client X to group Mobile app changes:",
		`Looser: "Everything else" was 1 person (from workspace fabrikam), now a reviewer agent (from workspace fabrikam).`,
		"Looser: up to 3 agents at once, instead of 2.",
		"Looser: “Risky files”: 3 patterns are no longer on the list (from workspace fabrikam): `**/billing/**` and 2 more.",
		"Locked by workspace fabrikam: “What builders are told”. This repository's own value is kept but won't apply.",
		"Kept: this repository's own “Take a task back after”, 180 minutes.",
		"Nothing changes until you move it.",
	)
	if !p.Looser {
		t.Error("Looser is false")
	}
}

// Moving back the other way loosens nothing: "Nothing gets looser." and
// the other changes.
func TestMovePreviewNothingGetsLooser(t *testing.T) {
	t.Parallel()
	m := designMove()
	m.Before, m.After = m.After, m.Before
	m.FromProject, m.ToProject = m.ToProject, m.FromProject
	p, err := MovePreview(m, server())
	if err != nil {
		t.Fatal(err)
	}
	if p.Looser {
		t.Errorf("Looser is true: %q", p.Lines)
	}
	if len(p.Lines) < 2 || p.Lines[1] != "Nothing gets looser." {
		t.Fatalf("second line: %q", p.Lines)
	}
	for _, l := range p.Lines {
		if strings.HasPrefix(l, "Looser:") {
			t.Errorf("looser line %q", l)
		}
	}
	for _, want := range []string{
		"Agents at once: was 1 to 3 (from workspace fabrikam), now 1 to 2 (from workspace fabrikam).",
		"Kept: this repository's own “Take a task back after”, 180 minutes.",
		"Kept: this repository's own “What builders are told”.",
	} {
		if !slices.Contains(p.Lines, want) {
			t.Errorf("missing %q in %q", want, p.Lines)
		}
	}
	// Unlocked again, the repository's own value applies: not a lock line.
	for _, l := range p.Lines {
		if strings.HasPrefix(l, "Locked by") {
			t.Errorf("lock line %q", l)
		}
	}
}

// Moving into a project changes nothing (a project holds no settings) but
// the lines that say so.
func TestMovePreviewNoChange(t *testing.T) {
	t.Parallel()
	c := Chain{Org: level(orgRef, nil), Repo: level(repoRef, one(AimHours, set(4.0)))}
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: c, After: c, ToProject: "Mobile app"}, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		`Moving fabrikam/app from "Not in a group" to group Mobile app changes:`,
		"Nothing gets looser.",
		"Kept: this repository's own “Aim to merge within”, 4 hours.",
		"Nothing changes until you move it.",
	)
}

// A move's first line names the projects by the Move's FromProject and
// ToProject ("" is "Not in a project"), whatever the chains are.
func TestMovePreviewNamesTheProjects(t *testing.T) {
	t.Parallel()
	c := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	for _, tc := range []struct {
		from, to, want string
	}{
		{"", "Mobile app", `Moving fabrikam/app from "Not in a group" to group Mobile app changes:`},
		{"Client X", "Mobile app", "Moving fabrikam/app from group Client X to group Mobile app changes:"},
		{"Mobile app", "", `Moving fabrikam/app from group Mobile app to "Not in a group" changes:`},
	} {
		p, err := MovePreview(Move{Repo: "fabrikam/app", Before: c, After: c, FromProject: tc.from, ToProject: tc.to}, server())
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Lines) == 0 || p.Lines[0] != tc.want {
			t.Errorf("from %q to %q: first line %q, want %q", tc.from, tc.to, p.Lines, tc.want)
		}
	}
}

// Removing a repository from a project is a move to "Not in a project":
// when the workspace's stricter values go with it, they no longer apply.
func TestRemovePreview(t *testing.T) {
	t.Parallel()
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, projectRef, map[Setting]Entry{
		Mode:       set(settings.ModeHandOut),
		Reviewers:  set([]string{}),
		MaxPerHour: set(2),
		Planner:    set(config.PlannerOff),
	})
	srv := server()
	srv.Settings[Reviewers] = set([]string{"rev-bot"})
	srv.Settings[Planner] = set(config.PlannerQuestions)
	after := withWS(before, Ref{}, nil)
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after, FromProject: "Mobile app"}, srv)
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		`Moving fabrikam/app from group Mobile app to "Not in a group" changes:`,
		`Looser: an approval from rev-bot now counts as a reviewer agent's (from this server's settings).`,
		`Looser: “Who merges” was "Hand out work" (from workspace fabrikam), now "Full" (from this server's settings).`,
		`Looser: “Merges an hour” was 2 an hour (from workspace fabrikam), now 30 an hour (from this server's settings).`,
		`Looser: “Planner” was "off" (from workspace fabrikam), now "questions" (from this server's settings).`,
		"Nothing changes until you move it.",
	)
}

// Deleting a project: one line for the project, then each repository's
// lines, then the last line.
func TestDeletePreview(t *testing.T) {
	t.Parallel()
	proj := map[Setting]Entry{Merge: set(people1)}
	other := Ref{Kind: Repo, ID: "host:201", Name: "fabrikam/web"}
	moves := []Move{
		{Repo: "fabrikam/app", Before: withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, proj)},
		{Repo: "fabrikam/web", Before: withWS(Chain{Org: level(orgRef, nil), Repo: level(other, one(Merge, set(people1)))}, clientXRef, proj)},
	}
	for i := range moves {
		moves[i].After = withWS(moves[i].Before, Ref{}, nil)
		moves[i].FromProject = "Client X"
	}
	p, err := DeletePreview("Client X", moves, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		`Deleting group Client X moves its 2 repositories to "Not in a group".`,
		"fabrikam/app changes:",
		`Looser: new line "Outside its task's Paths" (changes files outside its task's Paths: a reviewer agent approves first) (from this server's settings); those pull requests got 1 person (from workspace fabrikam) before.`,
		`Looser: new line "Docs" (only changes docs/** or **/*.md, at most 300 lines: the agent merges it) (from this server's settings); those pull requests got 1 person (from workspace fabrikam) before.`,
		`Looser: "Everything else" was 1 person (from workspace fabrikam), now a reviewer agent (from this server's settings).`,
		"fabrikam/web changes:",
		"Nothing gets looser.",
		"Kept: this repository's own “How careful”.",
		"Nothing changes until you delete it.",
	)
	if !p.Looser {
		t.Error("Looser is false")
	}
	p, err = DeletePreview("Empty", nil, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p, "Deleting group Empty moves no repositories: it has none.", "Nothing changes until you delete it.")
	p, _ = DeletePreview("Client X", moves[1:], server())
	if p.Lines[0] != `Deleting group Client X moves its 1 repository to "Not in a group".` || p.Looser {
		t.Errorf("one repository: %q", p.Lines)
	}
}

// A transfer leaves the old organization's floor: the floor's rules no
// longer decide, and that is looser. The audit entry has no last line.
func TestTransferPreviewLeavesAFloor(t *testing.T) {
	t.Parallel()
	acme := Ref{Kind: Org, ID: "host:300", Name: "acme"}
	before := Chain{
		Org:  level(orgRef, map[Setting]Entry{Merge: setLock(needsReviewer, Stricter)}),
		Repo: level(repoRef, one(Merge, set(agentMerges))),
	}
	after := Chain{Org: level(acme, nil), Repo: before.Repo}
	p, err := TransferPreview(Move{Repo: "acme/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		"Transferring acme/app from fabrikam to acme changes:",
		`Looser: "Everything else" was a reviewer agent (from workspace fabrikam), now the agent merges it (from this repository).`,
		"Kept: this repository's own “How careful”.",
	)
	// Into an organization with the same floor, nothing gets looser.
	after.Org = level(acme, map[Setting]Entry{Merge: setLock(needsReviewer, Stricter)})
	p, err = TransferPreview(Move{Repo: "acme/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	if p.Looser || p.Lines[1] != "Nothing gets looser." {
		t.Errorf("same floor: %q", p.Lines)
	}
}

// A floor the move keeps still matches: the set in force alone getting
// looser behind it is checked against every set after.
func TestMovePreviewFloorStillDecides(t *testing.T) {
	t.Parallel()
	srv := server()
	srv.Settings[Merge] = setLock(needsReviewer, Stricter)
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, one(Merge, set(people1)))
	after := withWS(before, projectRef, one(Merge, set(agentMerges)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, srv)
	if err != nil {
		t.Fatal(err)
	}
	// The workspace's 1 person no longer decides: looser, even though the
	// server's floor still needs a reviewer agent.
	if !p.Looser || p.Lines[1] != `Looser: "Everything else" was 1 person (from workspace fabrikam), now the agent merges it (from workspace fabrikam).` {
		t.Errorf("lines %q", p.Lines)
	}
	for _, l := range p.Lines {
		if strings.Contains(l, "(from this server's settings), now") {
			t.Errorf("the floor kept is named looser: %q", l)
		}
	}
}

// What each set decides with counts too: a shorter agent detection or a
// trusted reviewer only at the new level is looser.
func TestMovePreviewSetFacts(t *testing.T) {
	t.Parallel()
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef,
		map[Setting]Entry{AgentDetection: set(Detection{BranchPrefixes: []string{"bot/"}, Authors: []string{"Agent-1"}})})
	after := withWS(before, projectRef, map[Setting]Entry{Reviewers: set([]string{"rev-bot"})})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Looser: “Which changes come from agents”: 2 entries are no longer on the list, so their pull requests no longer count as agents' (from workspace fabrikam): `bot/` and 1 more.",
		"Looser: an approval from rev-bot now counts as a reviewer agent's (from workspace fabrikam).",
	} {
		if !slices.Contains(p.Lines, want) {
			t.Errorf("missing %q in\n%s", want, strings.Join(p.Lines, "\n"))
		}
	}
	// Each said once.
	seen := map[string]bool{}
	for _, l := range p.Lines {
		if seen[l] {
			t.Errorf("said twice: %q", l)
		}
		seen[l] = true
	}
}

// Found files turned off, and a lock that keeps the repository's own value
// from applying but brings a looser one, are looser.
func TestMovePreviewFoundOffAndLockedLooser(t *testing.T) {
	t.Parallel()
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, one(StopAfterBreak, set(mergerule.StopUntilPerson)))}
	after := withWS(before, projectRef, map[Setting]Entry{
		RiskyFoundOff:  set([]string{"deploy/**"}),
		StopAfterBreak: setLock(mergerule.StopOff, Locked),
	})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after, ToProject: "Mobile app"}, server())
	if err != nil {
		t.Fatal(err)
	}
	stop := `Looser: “A merge breaks main” was "` + mergerule.StopTitle(mergerule.StopUntilPerson) + `" (from this repository), now "` + mergerule.StopTitle(mergerule.StopOff) + `" (from workspace fabrikam).`
	linesEqual(t, p,
		`Moving fabrikam/app from "Not in a group" to group Mobile app changes:`,
		"Looser: 1 found file is no longer treated as risky (from workspace fabrikam): `deploy/**`.",
		stop,
		"Locked by workspace fabrikam: “A merge breaks main”. This repository's own value is kept but won't apply.",
		"Nothing changes until you move it.",
	)
}

// A setting set on one side only can't be ordered: it counts as looser.
func TestMovePreviewUnsetCountsAsLooser(t *testing.T) {
	t.Parallel()
	srv := server()
	delete(srv.Settings, Ideas)
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, one(Ideas, set(config.IdeasAsk)))
	after := withWS(before, Ref{}, nil)
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, srv)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Lines, `Looser: “Who accepts ideas” was "ask" (from workspace fabrikam), now not set.`) {
		t.Errorf("lines %q", p.Lines)
	}
}

// Merge rules on one side only: none before means nothing merged, so any
// rules after are looser; none after is stricter.
func TestMovePreviewMergeRulesOnOneSide(t *testing.T) {
	t.Parallel()
	srv := server()
	delete(srv.Settings, Merge)
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := withWS(before, projectRef, one(Merge, set(people1)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, srv)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser || p.Lines[1] != "Looser: “How careful”: none applied before, so nothing merged; now the rules from workspace fabrikam decide." {
		t.Errorf("into rules: %q", p.Lines)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, srv)
	if err != nil {
		t.Fatal(err)
	}
	if p.Looser || !slices.Contains(p.Lines, "How careful: no rules apply any more, so nothing merges.") {
		t.Errorf("out of rules: %q", p.Lines)
	}
}

// Merge rules the comparison can't read count as looser (fail closed).
func TestMovePreviewUnreadableRulesAreLooser(t *testing.T) {
	t.Parallel()
	bad := mergerule.Policy{Default: mergerule.Outcome{Kind: "someday"}}
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, one(Merge, set(people1)))
	after := withWS(before, projectRef, one(Merge, set(bad)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser || !strings.HasPrefix(p.Lines[1], "Looser: “How careful”: the rules from workspace fabrikam can't be compared") {
		t.Errorf("lines %q", p.Lines)
	}
}

// A chain Resolve refuses gives no preview: a move is never shown as safe
// when Mergepace can't tell.
func TestPreviewRefusesWhatResolveRefuses(t *testing.T) {
	t.Parallel()
	bad := Chain{Org: level(orgRef, one(Agents, setLock("many", Locked))), Repo: level(repoRef, nil)}
	good := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	for _, m := range []Move{{Repo: "fabrikam/app", Before: bad, After: good}, {Repo: "fabrikam/app", Before: good, After: bad}} {
		if p, err := MovePreview(m, server()); err == nil {
			t.Errorf("move: no error, %q", p.Lines)
		}
		if p, err := TransferPreview(m, server()); err == nil {
			t.Errorf("transfer: no error, %q", p.Lines)
		}
		if p, err := DeletePreview("Client X", []Move{m}, server()); err == nil {
			t.Errorf("delete: no error, %q", p.Lines)
		}
	}
}

// Every "Looser:" line of a move names the level each side comes from, not
// only "was …, now …" ones: a new line, and a line that goes (#2707).
func TestMovePreviewLooserLinesNameTheirLevels(t *testing.T) {
	t.Parallel()
	repoChain := func(ws map[Setting]Entry) Chain {
		return withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, ws)
	}
	// A new line: the workspace's one-person rule becomes the server's rules.
	p, err := MovePreview(Move{Repo: "fabrikam/app",
		Before: repoChain(map[Setting]Entry{Merge: set(people1)}),
		After:  repoChain(nil)}, server())
	if err != nil {
		t.Fatal(err)
	}
	var newLine string
	for _, l := range p.Lines {
		if strings.HasPrefix(l, "Looser: new line") {
			newLine = l
		}
	}
	if !strings.Contains(newLine, "(from this server's settings); those pull requests got 1 person (from workspace fabrikam) before.") {
		t.Errorf("new line: %q in\n%s", newLine, strings.Join(p.Lines, "\n"))
	}
	// A line that goes: the workspace's rules lack the server's "Risky files"
	// line, so its pull requests can now get a looser outcome.
	noRisky := mergerule.Default()
	noRisky.Rules = slices.Delete(slices.Clone(noRisky.Rules), 1, 2)
	p, err = MovePreview(Move{Repo: "fabrikam/app",
		Before: repoChain(nil),
		After:  repoChain(map[Setting]Entry{Merge: set(noRisky)})}, server())
	if err != nil {
		t.Fatal(err)
	}
	var gone string
	for _, l := range p.Lines {
		if strings.Contains(l, " goes;") {
			gone = l
		}
	}
	if !strings.Contains(gone, `"Risky files" (`) || !strings.Contains(gone, ") (from this server's settings) goes; those pull requests can now get: ") || !strings.HasSuffix(gone, " (from workspace fabrikam).") {
		t.Errorf("line that goes: %q in\n%s", gone, strings.Join(p.Lines, "\n"))
	}
}

// A trusted reviewer the workspace now sets is said once, with its
// name, even when the merge rules in force come from another level.
func TestMovePreviewReviewerLineOnce(t *testing.T) {
	t.Parallel()
	before := Chain{
		Org:  level(orgRef, nil),
		Repo: level(repoRef, map[Setting]Entry{Merge: set(people1)}),
	}
	after := withWS(before, projectRef, map[Setting]Entry{Reviewers: set([]string{"rev-bot"})})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range p.Lines {
		if strings.Contains(l, "rev-bot") {
			got = append(got, l)
		}
	}
	if want := []string{"Looser: an approval from rev-bot now counts as a reviewer agent's (from workspace fabrikam)."}; !slices.Equal(got, want) {
		t.Errorf("reviewer lines: %q, want %q in\n%s", got, want, strings.Join(p.Lines, "\n"))
	}
}

// A reviewer the new merge rules trust through a list set above them names
// the level that set the list, not the level of the merge rules; and a
// reviewer that no longer counts names the level of the list it now comes
// from (#2707).
func TestMovePreviewReviewerListLevel(t *testing.T) {
	t.Parallel()
	before := withWS(Chain{
		Org:  level(orgRef, map[Setting]Entry{Reviewers: set([]string{"rev-bot"})}),
		Repo: level(repoRef, map[Setting]Entry{Reviewers: set([]string{"mine"})}),
	}, clientXRef, map[Setting]Entry{Merge: set(people1), Reviewers: set([]string{"other"})})
	after := withWS(before, projectRef, map[Setting]Entry{Merge: set(people1)})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range p.Lines {
		if strings.Contains(l, "rev-bot") {
			got = append(got, l)
		}
	}
	if want := []string{"Looser: an approval from rev-bot now counts as a reviewer agent's (from workspace fabrikam)."}; !slices.Equal(got, want) {
		t.Errorf("reviewer lines: %q, want %q in\n%s", got, want, strings.Join(p.Lines, "\n"))
	}

	// The repository's own list goes: its reviewer no longer counts, and the
	// list now comes from the organization.
	gone := withWS(Chain{Org: before.Org}, Ref{}, nil)
	before = withWS(before, Ref{}, nil)
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: before, After: gone}, server())
	if err != nil {
		t.Fatal(err)
	}
	if want := "Stricter: an approval from mine no longer counts as a reviewer agent's (from workspace fabrikam)."; !slices.Contains(p.Lines, want) {
		t.Errorf("no %q in\n%s", want, strings.Join(p.Lines, "\n"))
	}
}

// A move after which the workspace sets more agent starts a day, more
// reviewers at once and no pause says each as looser, in words, naming
// the levels: no setting's internal name on screen.
func TestMovePreviewStartLimitsAndPause(t *testing.T) {
	t.Parallel()
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef,
		map[Setting]Entry{StartBudget: set(10), ReviewParallel: set(1), StartsPaused: set(true)})
	after := withWS(before, projectRef, map[Setting]Entry{StartBudget: set(50), ReviewParallel: set(3)})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Looser: “Reviewers at once” was 1 reviewer (from workspace fabrikam), now 3 reviewers (from workspace fabrikam).",
		"Looser: “Agent starts a day” was 10 agent starts (from workspace fabrikam), now 50 agent starts (from workspace fabrikam).",
		"Looser: “Pause new starts only” was paused (from workspace fabrikam), now not paused (from this server's settings).",
	} {
		if !slices.Contains(p.Lines, want) {
			t.Errorf("missing %q in:\n%s", want, strings.Join(p.Lines, "\n"))
		}
	}
	for _, l := range p.Lines {
		if strings.Contains(l, "_") {
			t.Errorf("an internal name on screen: %q", l)
		}
	}
	// Back the other way, nothing gets looser.
	back, err := MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if back.Looser {
		t.Errorf("lowering and pausing counted as looser: %q", back.Lines)
	}
}

// Raising most or fewest agents at once, or holding a task longer, is
// looser and the preview says so; the opposite changes say nothing.
func TestSettingLooserAgentsAndClaimMinutes(t *testing.T) {
	t.Parallel()
	chain := func(s Setting, v any) Chain {
		return Chain{Org: level(orgRef, map[Setting]Entry{s: set(v)}), Repo: level(repoRef, nil)}
	}
	cases := []struct {
		name   string
		s      Setting
		b, a   any
		looser []string
	}{
		{"most up", Agents, AgentRange{Fewest: 1, Most: 3}, AgentRange{Fewest: 1, Most: 5}, []string{"Looser: up to 5 agents at once, instead of 3."}},
		{"most down", Agents, AgentRange{Fewest: 1, Most: 5}, AgentRange{Fewest: 1, Most: 3}, nil},
		{"fewest up", Agents, AgentRange{Fewest: 1, Most: 5}, AgentRange{Fewest: 2, Most: 5}, []string{"Looser: at least 2 agents kept working at once, instead of 1."}},
		{"fewest down", Agents, AgentRange{Fewest: 2, Most: 5}, AgentRange{Fewest: 1, Most: 5}, nil},
		{"hold longer", ClaimMinutes, 60, 120, []string{"Looser: a quiet agent keeps its task 120 minutes, instead of 60."}},
		{"hold shorter", ClaimMinutes, 120, 60, nil},
	}
	for _, tc := range cases {
		got, err := SettingLooser(tc.s, chain(tc.s, tc.b), chain(tc.s, tc.a), server())
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(got, tc.looser) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.looser)
		}
	}
}

// Several repositories into one project: grouped by repository, each with
// its own "Looser:" lines first, named after the project it is in now.
func TestMovesPreview(t *testing.T) {
	t.Parallel()
	other := Ref{Kind: Repo, ID: "host:201", Name: "fabrikam/web"}
	app := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, map[Setting]Entry{Merge: set(people1)})
	moves := []Move{
		{Repo: "fabrikam/app", Before: app, After: withWS(app, Ref{}, nil), FromProject: "Client X"},
		{Repo: "fabrikam/web", Before: Chain{Org: level(orgRef, nil), Repo: level(other, one(Merge, set(people1)))}},
	}
	moves[1].After = moves[1].Before
	for i := range moves {
		moves[i].ToProject = "Mobile app"
	}
	p, err := MovesPreview("Mobile app", true, moves, server())
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.Lines, "\n")
	for _, want := range []string{
		"Making group Mobile app with 2 repositories changes:",
		`fabrikam/app (now in group Client X) changes:`,
		`fabrikam/web (now in "Not in a group") changes:`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if !p.Looser || !strings.Contains(got, "Looser:") {
		t.Errorf("leaving Client X's one-person rule should be looser:\n%s", got)
	}
	if i, j := strings.Index(got, "fabrikam/app (now"), strings.Index(got, "Looser:"); j < i {
		t.Errorf("Looser lines come under their repository:\n%s", got)
	}
	if last := p.Lines[len(p.Lines)-1]; last != "Nothing changes until you make it." {
		t.Errorf("last line %q", last)
	}
	p, err = MovesPreview("Mobile app", false, moves[1:], server())
	if err != nil {
		t.Fatal(err)
	}
	if p.Lines[0] != "Moving 1 repository into group Mobile app changes:" || p.Lines[len(p.Lines)-1] != "Nothing changes until you move them." {
		t.Errorf("existing project: %q", p.Lines)
	}
}

// One change at a time: a file taken off the list is looser, and its
// "Looser:" line comes before the other lines of a move; a file added is
// stricter, listed with the other changes.
func TestOneAtATimePreview(t *testing.T) {
	t.Parallel()
	chain := func(v []string) Chain {
		return Chain{Org: level(orgRef, one(OneAtATime, set(v))), Repo: level(repoRef, nil)}
	}
	removed := []string{"Looser: “One change at a time”: 1 file is no longer on the list, so several pull requests may change it at once (from workspace fabrikam): `go.sum`."}
	for _, tc := range []struct {
		name   string
		b, a   []string
		looser []string
	}{
		{"removed", []string{"go.sum", "api/*.yaml"}, []string{"api/*.yaml"}, removed},
		{"added", []string{"api/*.yaml"}, []string{"api/*.yaml", "go.sum"}, nil},
		{"same", []string{"go.sum"}, []string{"go.sum"}, nil},
		{"case counts", []string{"go.sum"}, []string{"GO.SUM"}, []string{"Looser: “One change at a time”: 1 file is no longer on the list, so several pull requests may change it at once (from workspace fabrikam): `go.sum`."}},
	} {
		got, err := SettingLooser(OneAtATime, chain(tc.b), chain(tc.a), server())
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(got, tc.looser) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.looser)
		}
	}
	// Leaving the organization's list: it goes, and the line comes first.
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: chain([]string{"go.sum"}),
		After: Chain{Repo: level(repoRef, one(OneAtATime, set([]string{"docs/index.md"})))}}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Looser || len(p.Lines) < 3 || p.Lines[1] != "Looser: “One change at a time”: 1 file is no longer on the list, so several pull requests may change it at once (from workspace fabrikam): `go.sum`." {
		t.Fatalf("lines %q", p.Lines)
	}
	if !slices.Contains(p.Lines, "One change at a time: 1 file added (from this repository): `docs/index.md`.") {
		t.Errorf("no added line: %q", p.Lines)
	}
}

// Turning off the wait for a fresh base (#3764) is looser; on is stricter.
func TestMovePreviewFreshBase(t *testing.T) {
	t.Parallel()
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := withWS(before, projectRef, one(FreshBase, set(false)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	want := `Looser: “Test again after main moved” was on (from this server's settings), now off (from workspace fabrikam).`
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q, want %q", p.Lines, want)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before, FromProject: "Mobile app"}, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		`Moving fabrikam/app from group Mobile app to "Not in a group" changes:`,
		"Nothing gets looser.",
		"Test again after main moved: was off (from workspace fabrikam), now on (from this server's settings).",
		"Nothing changes until you move it.",
	)
}

// Turning approval carry-over on (#5062) is looser; off is stricter.
func TestMovePreviewApprovalCarriesOver(t *testing.T) {
	t.Parallel()
	testMovePreviewOnIsLooser(t, ApprovalCarriesOver, "carry-over",
		`Looser: “After main is merged in” was off (from this server's settings), now on (from workspace fabrikam).`)
}

// Turning auto-revert on (#5306) is looser; off is stricter.
func TestMovePreviewAutoRevert(t *testing.T) {
	t.Parallel()
	testMovePreviewOnIsLooser(t, AutoRevert, "auto-revert",
		`Looser: “Undo the merge by itself” was off (from this server's settings), now on (from workspace fabrikam).`)
}

// testMovePreviewOnIsLooser moves the repository so the workspace turns
// the setting on (want is the Looser line), then back (no Looser line).
func testMovePreviewOnIsLooser(t *testing.T, setting Setting, name, want string) {
	t.Helper()
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := withWS(before, projectRef, one(setting, set(true)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q, want %q", p.Lines, want)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.Lines, func(l string) bool { return strings.HasPrefix(l, "Looser:") }) {
		t.Errorf("turning %s off listed as looser: %q", name, p.Lines)
	}
}

// A sentence about "Apply suggestions" names it so, never suggestions.apply
// (#4962's follow-up).
func TestNounSuggestionsApply(t *testing.T) {
	t.Parallel()
	if got := noun(SuggestionsApply); got != "“Apply suggestions”" {
		t.Errorf("noun = %q, want %q", got, "apply suggestions")
	}
}

// A move away from a project's rules for agents and references gives agents
// fewer of them: "Looser:" lines first, by the level they came from; the
// new project's are other lines, and a rule both projects have isn't named.
func TestMovePreviewDroppedRulesAreLooser(t *testing.T) {
	t.Parallel()
	shared := agentrules.Block{Title: "Run the tests", Text: "Run go test before every push."}
	before := withWS(Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}, clientXRef, map[Setting]Entry{
		AgentRules: set([]agentrules.Block{{Title: "No secrets", Text: "Never log tokens."}, {Title: "Small PRs", Text: "One change per pull request."}, shared}),
		References: set([]agentrules.Reference{{Source: "web", Address: "https://example.com/style", Title: "Style guide"}}),
	})
	after := withWS(before, projectRef, map[Setting]Entry{
		AgentRules: set([]agentrules.Block{shared, {Title: "Ask first", Text: "Ask before adding a dependency."}}),
	})
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after, FromProject: "Client X", ToProject: "Mobile app"}, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		"Moving fabrikam/app from group Client X to group Mobile app changes:",
		`Looser: house rules: 2 rules are no longer sent to agents as they were (from group Client X): "No secrets" and 1 more.`,
		`Looser: documents and skills: 1 reference is no longer sent to agents (from group Client X): "Style guide".`,
		`House rules: 1 rule added (from group Mobile app): "Ask first".`,
		"Nothing changes until you move it.",
	)
	if !p.Looser {
		t.Error("Looser is false")
	}
	// Moving back drops the new project's rule: looser that way too.
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Lines) < 2 || p.Lines[1] != `Looser: house rules: 1 rule is no longer sent to agents as it was (from group Mobile app): "Ask first".` {
		t.Errorf("moving back: %q", p.Lines)
	}
}

// Rules in force that can't be read count as fewer rules sent (fail closed).
func TestRulesLinesUnreadableIsLooser(t *testing.T) {
	t.Parallel()
	var c change
	rulesLines(&c, Resolved{Set: true, Value: "not rules", From: orgRef}, Resolved{})
	referencesLines(&c, Resolved{}, Resolved{Set: true, Value: 3, From: orgRef})
	if len(c.looser) != 2 || !strings.HasPrefix(c.looser[0], "Looser: house rules:") || !strings.HasPrefix(c.looser[1], "Looser: documents and skills:") {
		t.Errorf("looser: %q", c.looser)
	}
}

// Adding a code account to a workspace previews what each of its
// repositories gets from the organization, "Looser:" lines first: an
// organization that merges more freely than the code account's old one
// is looser there.
func TestLinkPreview(t *testing.T) {
	t.Parallel()
	fabrikamOrg := Ref{Kind: Org, ID: "0192f0a0-0000-7000-8000-00000000000a", Name: "FABRIKAM"}
	before := Chain{
		Org:  level(orgRef, map[Setting]Entry{Merge: setLock(needsReviewer, Stricter)}),
		Repo: level(repoRef, nil),
	}
	after := Chain{Org: level(fabrikamOrg, one(Merge, set(agentMerges))), Repo: before.Repo}
	p, err := LinkPreview("GitLab group fabrikam", "FABRIKAM", []Move{{Repo: "fabrikam/app", Before: before, After: after}}, server())
	if err != nil {
		t.Fatal(err)
	}
	linesEqual(t, p,
		"Adding GitLab group fabrikam to workspace FABRIKAM changes 1 repository:",
		"fabrikam/app changes:",
		`Looser: "Everything else" was a reviewer agent (from workspace fabrikam), now the agent merges it (from workspace FABRIKAM).`,
		"Nothing changes until you add it.",
	)
	if !p.Looser {
		t.Error("Looser is false")
	}
	// Into an organization with the same floor, nothing gets looser.
	after.Org = level(fabrikamOrg, map[Setting]Entry{Merge: setLock(needsReviewer, Stricter)})
	p, err = LinkPreview("GitLab group fabrikam", "FABRIKAM", []Move{{Repo: "fabrikam/app", Before: before, After: after}}, server())
	if err != nil {
		t.Fatal(err)
	}
	if p.Looser || p.Lines[2] != "Nothing gets looser." {
		t.Errorf("same floor: %q", p.Lines)
	}
	p, _ = LinkPreview("GitLab group fabrikam", "FABRIKAM", nil, server())
	linesEqual(t, p, "Adding GitLab group fabrikam to workspace FABRIKAM changes no repositories: Mergepace serves none of its repositories yet.",
		"Nothing changes until you add it.")
}

// Turning the triage agent on (#5594) is looser, off is stricter, and a
// level's "stricter" lock at off allows only off below it: a repository's
// "on" stays off, and the preview names nothing looser.
func TestMovePreviewTriage(t *testing.T) {
	t.Parallel()
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := withWS(before, projectRef, one(Triage, set(config.TriageOn)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	want := `Looser: “Issue sorter” was "off" (from this server's settings), now "on" (from workspace fabrikam).`
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q, want %q", p.Lines, want)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(p.Lines, func(l string) bool { return strings.HasPrefix(l, "Looser:") }) {
		t.Errorf("turning triage off listed as looser: %q", p.Lines)
	}

	locked := Chain{Org: level(orgRef, one(Triage, setLock(config.TriageOff, Stricter))), Repo: level(repoRef, nil)}
	moved := withWS(Chain{Org: locked.Org, Repo: level(repoRef, one(Triage, set(config.TriageOn)))}, projectRef, one(Triage, set(config.TriageOn)))
	if got := resolveOK(t, moved, server()).Get(Triage).Value; got != config.TriageOff {
		t.Errorf("under a stricter off: %v, want off", got)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: locked, After: moved}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Lines, "Nothing gets looser.") || slices.ContainsFunc(p.Lines, func(l string) bool { return strings.HasPrefix(l, "Looser:") }) {
		t.Errorf("a stricter off above: lines %q, want nothing looser", p.Lines)
	}
	off, _ := rank(Triage, config.TriageOff)
	if on, _ := rank(Triage, config.TriageOn); on >= off {
		t.Errorf("rank: on %d, off %d, want off the strictest", on, off)
	}
}

// Turning off folders with nothing open first (#6680) is looser; on is
// stricter.
func TestMovePreviewFoldersFirst(t *testing.T) {
	t.Parallel()
	before := Chain{Org: level(orgRef, nil), Repo: level(repoRef, nil)}
	after := withWS(before, projectRef, one(FoldersFirst, set(false)))
	p, err := MovePreview(Move{Repo: "fabrikam/app", Before: before, After: after}, server())
	if err != nil {
		t.Fatal(err)
	}
	want := `Looser: “Quiet folders first” was on (from this server's settings), now off (from workspace fabrikam).`
	if !slices.Contains(p.Lines, want) {
		t.Errorf("lines %q, want %q", p.Lines, want)
	}
	p, err = MovePreview(Move{Repo: "fabrikam/app", Before: after, After: before}, server())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Lines, "Nothing gets looser.") {
		t.Errorf("lines %q, want nothing looser", p.Lines)
	}
}

// A range whose two ends are the same reads as one number: "3", so a change
// shows "3 → 3 to 6", never "3 to 3 → 3 to 6".
func TestValueTextAgentRangeSameEnds(t *testing.T) {
	t.Parallel()
	if got := valueText(Agents, AgentRange{Fewest: 3, Most: 3}); got != "3" {
		t.Errorf("same ends = %q, want 3", got)
	}
	if got := valueText(Agents, AgentRange{Fewest: 3, Most: 6}); got != "3 to 6" {
		t.Errorf("range = %q, want 3 to 6", got)
	}
}

func TestValueTextRecovery(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		s    Setting
		v    string
		want string
	}{
		{RecoveryMode, "fix", `"fix"`},
		{RecoveryMode, "junk", `"tell"`},
		{RecoveryHelper, "hosted", `"hosted"`},
		{RecoveryHelper, "model:c1", `"model c1"`},
		{RecoveryHelper, "model:", `"rules"`},
	} {
		if got := valueText(c.s, c.v); got != c.want {
			t.Errorf("valueText(%s, %q) = %s, want %s", c.s, c.v, got, c.want)
		}
	}
}
