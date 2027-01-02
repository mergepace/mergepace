package dispatch

import (
	"testing"
	"time"
)

// #1986: a pull request whose task says "For: a person" gets no builder for
// changes, failing tests, a conflict or missing checks, and one row says it
// is the person's to fix. Reviewers still start; a red main is still fixed;
// without the line a fixer starts as usual; an unreadable task holds all.
func TestForPersonGetsNoFixer(t *testing.T) {
	t.Parallel()
	person := func(f *Facts) { f.TaskForPerson = map[string]bool{"#3": true} }
	with := func(set func(*Facts), more ...func(*Facts)) func(*Facts) {
		return func(f *Facts) {
			set(f)
			for _, m := range more {
				m(f)
			}
		}
	}
	changes := func(f *Facts) {
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
	}
	ci := func(f *Facts) { f.CIFailing = []CIFailure{{PR: 9, Head: "ccc", Task: "#3"}} }
	conflict := func(f *Facts) { f.Conflicts = []Conflict{{PR: 9, Head: "ddd", Task: "#3"}} }
	checks := func(f *Facts) { f.ChecksMissing = []ChecksMissing{{PR: 9, Head: "eee", Task: "#3"}} }
	runDecideCases(t, []decideCase{
		{name: "changes asked", edit: with(changes, person), want: want{held: []string{"Changes asked on #9. It is yours to fix."}, notHeld: []string{"waiting"}}},
		{name: "failing tests", edit: with(ci, person), want: want{held: []string{"Tests failing on #9. It is yours to fix."}}},
		{name: "conflict", edit: with(conflict, person), want: want{held: []string{"A conflict with the base branch on #9. It is yours to fix."}}},
		{name: "missing checks", edit: with(checks, person), want: want{held: []string{"Checks missing on #9. It is yours to fix."}}},
		{name: "changes asked, line in lower case", edit: with(changes, func(f *Facts) { f.Asked = nil; f.TaskForPerson = map[string]bool{"#3": true} }), want: want{held: []string{"yours to fix"}}},
		{name: "line taken out: a fixer starts", edit: with(changes, func(f *Facts) { f.TaskForPerson = map[string]bool{} }), want: want{rules: []Rule{RuleChanges}}},
		{name: "another task is for a person: a fixer starts", edit: with(ci, func(f *Facts) { f.TaskForPerson = map[string]bool{"#4": true} }), want: want{rules: []Rule{RuleCIFailing}}},
		{name: "tasks unread: no builder", edit: with(conflict, func(f *Facts) { f.TaskForPersonUnread = true }), want: want{held: []string{"Couldn't read whether #3 is for a person"}}},
		{
			name: "a fix for a red main is still fixed",
			edit: with(changes, person, func(f *Facts) {
				f.MainRed = true
				f.ChangesRequested[0].FixMain = true
			}),
			want: want{rules: []Rule{RuleFixMain, RuleChanges}, notHeld: []string{"yours to fix"}},
		},
		{
			name: "a reviewer still starts",
			edit: with(person, func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", WaitingSince: ago(time.Hour)}}
			}),
			want: want{rules: []Rule{RuleReview}},
		},
	})
}

// A recovery-asked start (askedStart) never starts a fixer for it either.
func TestForPersonAskedStart(t *testing.T) {
	t.Parallel()
	f := base()
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3"}}
	d := &decider{f: f, askedHeld: map[int]bool{}, personHeld: map[int]bool{}, filesHeld: map[int]bool{}, emptyHeld: map[int]bool{}}
	if _, ok := d.askedStart(9); !ok {
		t.Fatal("no start for a pull request whose task is not for a person")
	}
	d.f.TaskForPerson = map[string]bool{"#3": true}
	if _, ok := d.askedStart(9); ok {
		t.Fatal("a start for a pull request whose task is for a person")
	}
}
