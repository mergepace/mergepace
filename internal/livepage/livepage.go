// Package livepage builds the public view behind the live page
// (docs/design/visitors/README.md, "The live page"): what someone sees before
// they sign in. It takes plain facts and gives back View, a struct of its own
// with only the fields the design allows. It never reads Today's data
// directly and never imports internal/web, so a field added elsewhere can't
// appear on the public page by itself.
package livepage

import (
	"cmp"
	"strings"
	"time"
)

// Limits from the design.
const (
	MaxChanges  = 6
	MaxMerges   = 3
	MaxSteps    = 5
	BehindAfter = time.Hour
)

// The design's words.
const (
	WaitsForPerson = "Waits for a person"
	QuietWords     = "Nothing is moving right now"
	BehindWords    = "This page is behind"
	FailingWords   = "Tests are failing on main"
	PassingWords   = "Tests pass on main"
)

// Change is one pull request on the way to main, as the caller knows it. Only
// Title, Place and Words reach the view; the rest is what the caller has at
// hand and the view must never show.
type Change struct {
	Title string
	Place string // Building, Tests, Review or Merging
	Words string

	Account    string
	Agent      string
	Connection string
	StartID    string
	Machine    string
}

// Merge is one merged change. URL points at the code host.
type Merge struct {
	Title string
	URL   string
	At    time.Time

	Account string
}

// Step is one stage of the followed change.
type Step struct {
	Words string
	At    time.Time

	Account string
	Agent   string
}

// Wait counts tasks that haven't started, by what they wait for.
type Wait struct {
	For   string
	Count int
}

// Facts is everything the caller hands over.
type Facts struct {
	Changes        []Change
	TestsPass      bool      // no failing test on main is known
	TestsWords     string    // said in place of "Tests pass on main" when nobody can say that; "" otherwise
	TestsFailSince time.Time // zero when unknown; used only when TestsPass is false
	Merges         []Merge   // newest first
	MergesLast7    int
	Waiting        []Wait
	Followed       []Step // the last merged change, opened to merged
	FollowedTitle  string
	Updated        time.Time // when the saved cards were made
}

// View is the public view. Its fields are the whole list the design allows.
type View struct {
	Changes     []ChangeView `json:"changes"`
	MoreChanges int          `json:"more_changes"`
	Main        MainView     `json:"main"`
	Merges      []MergeView  `json:"merges"`
	Waiting     []WaitView   `json:"waiting"`
	Followed    FollowedView `json:"followed"`
	Quiet       string       `json:"quiet,omitempty"`
	Updated     time.Time    `json:"updated"`
	Behind      string       `json:"behind,omitempty"`
}

// ChangeView is one row of "On the way to main".
type ChangeView struct {
	Title string `json:"title"`
	Place string `json:"place"`
	Words string `json:"words"`
}

// MainView says whether tests pass on main.
type MainView struct {
	Passing      bool      `json:"passing"`
	Words        string    `json:"words"`
	FailingSince time.Time `json:"failing_since,omitempty"`
	Merges7Days  int       `json:"merges_7_days"`
}

// MergeView is one of the last merges.
type MergeView struct {
	Title string    `json:"title"`
	URL   string    `json:"url"`
	At    time.Time `json:"at"`
}

// WaitView is a count of tasks that haven't started.
type WaitView struct {
	For   string `json:"for"`
	Count int    `json:"count"`
}

// FollowedView is the one change to follow.
type FollowedView struct {
	Title string     `json:"title"`
	Steps []StepView `json:"steps"`
}

// StepView is one step of the followed change.
type StepView struct {
	Words string    `json:"words"`
	At    time.Time `json:"at"`
}

// Build makes the public view from facts, at time now.
func Build(f Facts, now time.Time) View {
	v := View{
		Changes:  []ChangeView{},
		Merges:   []MergeView{},
		Waiting:  []WaitView{},
		Updated:  f.Updated,
		Followed: FollowedView{Steps: []StepView{}},
	}
	for i, c := range f.Changes {
		if i >= MaxChanges {
			v.MoreChanges = len(f.Changes) - MaxChanges
			break
		}
		v.Changes = append(v.Changes, ChangeView{Title: c.Title, Place: c.Place, Words: publicWords(c.Words)})
	}
	v.Main = MainView{Passing: f.TestsPass, Words: cmp.Or(f.TestsWords, PassingWords), Merges7Days: f.MergesLast7}
	if !f.TestsPass {
		// Never hidden: a failing main says so, with since when when known.
		v.Main.Words = FailingWords
		v.Main.FailingSince = f.TestsFailSince
	}
	for i, m := range f.Merges {
		if i >= MaxMerges {
			break
		}
		v.Merges = append(v.Merges, MergeView{Title: m.Title, URL: m.URL, At: m.At})
	}
	for _, w := range f.Waiting {
		if w.Count > 0 {
			v.Waiting = append(v.Waiting, WaitView{For: publicWords(w.For), Count: w.Count})
		}
	}
	if len(f.Followed) > 0 {
		v.Followed.Title = f.FollowedTitle
		for i, s := range f.Followed {
			if i >= MaxSteps {
				break
			}
			v.Followed.Steps = append(v.Followed.Steps, StepView{Words: publicWords(s.Words), At: s.At})
		}
	}
	if len(f.Changes) == 0 {
		v.Quiet = QuietWords
	}
	if f.Updated.IsZero() || now.Sub(f.Updated) > BehindAfter {
		// No age to show counts as the oldest: fail closed.
		v.Behind = BehindWords
	}
	return v
}

// publicWords turns the app's words into the public ones: "Needs you" is
// "Waits for a person", and "Mergepace is on it" is not shown.
func publicWords(s string) string {
	s = replaceFold(s, "Needs you", WaitsForPerson)
	s = replaceFold(s, "Mergepace is on it", "")
	return strings.TrimSpace(s)
}

func replaceFold(s, old, repl string) string {
	for {
		i := strings.Index(strings.ToLower(s), strings.ToLower(old))
		if i < 0 {
			return s
		}
		s = s[:i] + repl + s[i+len(old):]
	}
}
