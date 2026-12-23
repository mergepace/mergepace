package setupcheck

import (
	"strings"
	"testing"
)

// Each condition keeps the train off with its own line, the rule first; a
// fact that wasn't read is unknown and never done.
func TestTrainRow(t *testing.T) {
	t.Parallel()
	base := Train{Host: "GitHub", Branch: "main", Example: "on: push: branches: ['mergepace/train/**']"}
	for _, c := range []struct {
		name         string
		ci, up       Check
		state        State
		problem      string
		mustContain  []string
		mustNotMatch string
	}{
		{"all good", Yes, No, Done, "", []string{"mergepace/train/**"}, ""},
		{"CI doesn't run", No, No, Problem, ProblemTrainCI, []string{"mergepace/train/<number>", "mergepace/train/**", "for example on: push"}, ""},
		{"up to date on", Yes, Yes, Problem, ProblemTrainUpToDate, []string{"up to date", "Require branches to be up to date", "main", "GitHub"}, ""},
		{"both wrong, the rule first", No, Yes, Problem, ProblemTrainUpToDate, nil, ""},
		{"CI unread", NotRead, No, Unknown, "", nil, ""},
		{"rule unread", Yes, NotRead, Unknown, "", nil, ""},
		{"nothing read", NotRead, NotRead, Unknown, "", nil, ""},
	} {
		f := base
		f.CI, f.UpToDate = c.ci, c.up
		r := TrainRow(f)
		if r.Key != KeyTrain || r.State != c.state || r.Problem != c.problem {
			t.Errorf("%s: %+v, want state %v problem %q", c.name, r, c.state, c.problem)
		}
		for _, w := range c.mustContain {
			if !strings.Contains(r.Title+" "+r.Detail, w) {
				t.Errorf("%s: row %q / %q lacks %q", c.name, r.Title, r.Detail, w)
			}
		}
		if strings.Contains(r.Title+r.Detail, "{") {
			t.Errorf("%s: a placeholder is left in %q / %q", c.name, r.Title, r.Detail)
		}
	}
}

// A pause (#469) shows only where a train could run otherwise: its words
// are the row's detail, as given.
func TestTrainRowPaused(t *testing.T) {
	t.Parallel()
	const why = "The required check “{cla}” never ran on merge train #7."
	r := TrainRow(Train{CI: Yes, UpToDate: No, Paused: why})
	if r.State != Problem || r.Problem != ProblemTrainPaused || r.Detail != why || !strings.Contains(r.Title, "paused") {
		t.Errorf("paused: %+v", r)
	}
	for name, f := range map[string]Train{
		"CI doesn't run": {CI: No, UpToDate: No, Paused: why},
		"up to date on":  {CI: Yes, UpToDate: Yes, Paused: why},
		"CI unread":      {UpToDate: No, Paused: why},
	} {
		if r := TrainRow(f); r.Problem == ProblemTrainPaused {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
