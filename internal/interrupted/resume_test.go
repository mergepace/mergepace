package interrupted

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

var made = time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)

// resumeFake is a Host with the branches, commits and differences a test
// gives it. A difference it doesn't have, or anything in fail, is an error.
type resumeFake struct {
	branches map[string]string
	messages map[string]string
	diffs    map[string]Diff // "base..head"
	checks   map[string][]Check
	findings []string
	fail     map[string]bool // a branch, "checks" or "findings"
}

func (f resumeFake) Branch(_ context.Context, b string) (string, bool, error) {
	if f.fail[b] {
		return "", false, errors.New("down")
	}
	sha, ok := f.branches[b]
	return sha, ok, nil
}

func (f resumeFake) Commit(_ context.Context, sha string) (time.Time, string, error) {
	return made, f.messages[sha], nil
}

func (f resumeFake) Compare(_ context.Context, base, head string) (Diff, error) {
	d, ok := f.diffs[base+".."+head]
	if !ok {
		return Diff{}, errors.New("not found")
	}
	return d, nil
}

func (f resumeFake) Checks(_ context.Context, sha string, _ int) ([]Check, error) {
	if f.fail["checks"] {
		return nil, errors.New("down")
	}
	return f.checks[sha], nil
}

func (f resumeFake) Findings(context.Context, int) ([]string, error) {
	if f.fail["findings"] {
		return nil, errors.New("down")
	}
	return f.findings, nil
}

// The note names where the last run's work is and what it left: the saved
// branch when it has edits the pushed one doesn't, the pushed one otherwise,
// and says what couldn't be read instead of guessing (#1473).
func TestResume(t *testing.T) {
	t.Parallel()
	stop := &Stop{Task: "#5", Why: WhyQuiet, At: made.Add(time.Hour)}
	files := []string{"a.go", "b.go"}
	host := func(change func(*resumeFake)) resumeFake {
		f := resumeFake{
			branches: map[string]string{"feat/5": "p1", "save/2": "s2", "save/1": "s1"},
			messages: map[string]string{"s2": "Save\n\nMergepace-Left-Out: .env (may hold a secret)\n"},
			diffs: map[string]Diff{
				"p1..s2": {Ahead: true, Files: []string{"b.go"}}, "main..s2": {Ahead: true, Files: files}, "main..p1": {Ahead: true, Files: files[:1]},
				"main..s1": {Ahead: true, Files: files[:1]},
			},
			checks: map[string][]Check{"p1": {{"CI", "passed"}, {"lint", "failed"}}},
			fail:   map[string]bool{},
		}
		if change != nil {
			change(&f)
		}
		return f
	}
	past := Past{Stop: stop, Pushed: "feat/5", Main: "main", Saved: []string{"save/2", "save/1"}, Line: "the page is left"}
	fromSaved := Note{StoppedAt: stop.At, Why: WhyQuiet, From: "save/2", IsSaved: true, Commit: "s2", At: made, Files: files,
		LeftOut: []string{".env (may hold a secret)"}, Checks: []Check{{"CI", "passed"}, {"lint", "failed"}}, ChecksOn: "p1", Line: "the page is left"}
	fromPushed := fromSaved
	fromPushed.From, fromPushed.IsSaved, fromPushed.Commit, fromPushed.Files, fromPushed.LeftOut = "feat/5", false, "p1", files[:1], nil
	with := func(n Note, change func(*Note)) *Note { change(&n); return &n }
	nothing := Note{StoppedAt: stop.At, Why: WhyQuiet, Line: "the page is left"}

	for name, tc := range map[string]struct {
		host resumeFake
		past Past
		want *Note
	}{
		"saved after the last push": {host(nil), past, &fromSaved},
		"pushed after the last save": {host(func(f *resumeFake) { f.diffs["p1..s2"] = Diff{Files: []string{"b.go"}} }), past,
			&fromPushed},
		"the save has nothing more": {host(func(f *resumeFake) { f.diffs["p1..s2"] = Diff{Ahead: true} }), past, &fromPushed},
		"the two can't be compared": {host(func(f *resumeFake) { delete(f.diffs, "p1..s2") }), past, &fromPushed},
		"the newest was never pushed to": {host(func(f *resumeFake) { delete(f.branches, "save/2"); delete(f.branches, "feat/5") }), past,
			with(fromSaved, func(n *Note) {
				n.From, n.Commit, n.Files, n.LeftOut, n.Checks, n.ChecksOn = "save/1", "s1", files[:1], nil, nil, ""
			})},
		"nothing saved": {host(nil), Past{Stop: stop, Pushed: "feat/5", Main: "main", Line: past.Line}, &fromPushed},
		"nothing on the host": {host(func(f *resumeFake) { f.branches = nil }), past,
			&nothing},
		"the host is down": {host(func(f *resumeFake) { f.fail["feat/5"], f.fail["save/2"] = true, true }), past, &nothing},
		"checks and files unread": {host(func(f *resumeFake) { f.fail["checks"] = true; delete(f.diffs, "main..s2") }), past,
			with(fromSaved, func(n *Note) { n.Files, n.FilesUnread, n.Checks, n.ChecksUnread = nil, true, nil, true })},
		"the default branch isn't known": {host(nil), Past{Stop: stop, Pushed: "feat/5", Saved: past.Saved, Line: past.Line},
			with(fromSaved, func(n *Note) { n.Files, n.FilesUnread = nil, true })},
		"a pull request with newer saves": {host(func(f *resumeFake) { f.findings = []string{"lead: rename it"} }),
			Past{Stop: stop, Pushed: "feat/5", PR: 7, Main: "main", Saved: past.Saved, Line: past.Line},
			with(fromSaved, func(n *Note) { n.PR, n.Findings = 7, []string{"lead: rename it"} })},
		"its findings unread": {host(func(f *resumeFake) { f.fail["findings"] = true }),
			Past{Stop: stop, Pushed: "feat/5", PR: 7, Main: "main", Saved: past.Saved, Line: past.Line},
			with(fromSaved, func(n *Note) { n.PR, n.FindingsUnread = 7, true })},
		"a pull request and nothing newer": {host(nil), Past{Stop: stop, Pushed: "feat/5", PR: 7, Main: "main"}, nil},
		"only its own line":                {host(nil), Past{Line: "I read the design"}, &Note{Line: "I read the design"}},
		"nothing known":                    {host(nil), Past{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := Resume(context.Background(), tc.host, tc.past); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
