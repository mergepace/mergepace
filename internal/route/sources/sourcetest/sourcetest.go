// Package sourcetest is the conformance kit every task source passes. Run
// plays the tracker (the adapter's fake holds the items) and checks what
// the router relies on: tasks map to the fields it reads, a long list comes
// back whole, a source owns only its own form of ref, Done reaches only
// refs it owns, an item with no "Paths:" line is still a task, and no ref
// is handed out that another source would own. The checks that are the
// same for every integration (secrets kept out of errors, no private
// addresses, time limits) are integrationtest's: a source that calls a
// service passes its calls too (Fixture.Calls), so one Run covers both.
//
// An adapter's test calls it once:
//
//	sourcetest.Run(t, src.Spec, func(t *testing.T) sourcetest.Fixture {
//		f := newFakeTracker(t)
//		return sourcetest.Fixture{Source: f.source(), Repo: "acme/app",
//			Seed: f.seed, Closed: f.closed, DoneCloses: true,
//			Foreign: []string{"#12"}}
//	})
package sourcetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

// Item is a task in the tracker the fake plays. The adapter's Seed turns it
// into whatever the tracker holds (an issue, a row, a JSON object).
type Item struct {
	Title string
	// Paths are the files it names, written the way the tracker holds
	// them ("Paths:" line in an issue body, a field). Empty is an item with
	// no Paths line at all.
	Paths []string
	// Urgent is the tracker's own most urgent mark (a label, the top
	// priority); the kit checks it maps to a higher Priority than none.
	Urgent bool
	// DoneWhen, when set, is a "Done when" list the fake must add to the
	// item's text, written the way the tracker holds text (a line "Done
	// when:" and the list under it, after the description).
	DoneWhen string
	// After are the refs of an "After:" line the fake must add to the
	// item's text (AfterText).
	After []string
	// BlockedBy are the refs the fake must give the item as the tracker's
	// own "blocked by" links, beside its text (not in it).
	BlockedBy []string
	// Text, when set, is the item's whole text, written by taskform.Write:
	// the fake holds it as the item's description, in its tracker's own
	// markup, instead of what Paths, DoneWhen and After build.
	Text string
}

// Description is the plain text a fake holds as the item's description:
// Text when set, otherwise a sentence with the Paths line, the Done when
// list and the After line. A fake turns it into its tracker's markup.
func (it Item) Description() string {
	if it.Text != "" {
		return it.Text
	}
	body := "Some description."
	if len(it.Paths) > 0 {
		body += "\n\nPaths: " + strings.Join(it.Paths, ", ")
	}
	return body + it.DoneWhenText() + it.AfterText()
}

// AfterText is the text a fake adds to an item's description for
// Item.After: "" when the item has none.
func (it Item) AfterText() string {
	if len(it.After) == 0 {
		return ""
	}
	return "\n\nAfter: " + strings.Join(it.After, ", ")
}

// DoneWhenText is the text a fake adds to an item's description for
// Item.DoneWhen: "" when the item has none.
func (it Item) DoneWhenText() string {
	if it.DoneWhen == "" {
		return ""
	}
	return "\n\nDone when:\n" + it.DoneWhen
}

// Fixture is one fresh fake tracker and the source pointed at it.
type Fixture struct {
	// Source is the task source under test, reading the fake.
	Source route.TaskSource
	// Repo is the repository to ask for, as owner/name.
	Repo string
	// Seed makes the fake hold exactly items (replacing what it had) and
	// returns each one's ref, in order. A fake that pages must page.
	Seed func(items []Item) []string
	// Closed says whether the fake was told ref is done.
	Closed func(ref string) bool
	// DoneCloses is true when Done on an owned ref ends it in the tracker
	// (false for a tracker that closes its items itself, as GitHub does).
	DoneCloses bool
	// Foreign are refs of other sources' forms, which Source must not
	// own and must not act on.
	Foreign []string
	// Gone is a ref Source owns and has no task of, as after a person
	// deleted it ("" when that can't be tried): RefState must answer
	// route.ErrRefMissing for it.
	Gone string
	// ReadsAfter is true when the fake keeps Item.After in the task's text
	// (AfterText): the kit then checks the source reads the "After:" line
	// into the task, and says whether a task of its own is done (RefStater).
	ReadsAfter bool
	// ReadsLinks is true when the fake carries Item.BlockedBy in the list
	// it answers (no call for each task): the kit then checks the source
	// reads them into the task (Task.SetBlockedBy), beside the After line.
	ReadsLinks bool
	// Blockers are two refs in the tracker's own form for checkLinks; left
	// out, "ENG-4" and "ENG-5".
	Blockers []string
	// ReadsText is true when the fake keeps Item.Text, so the kit checks
	// that the source reads every field of the sample tasks back
	// (Samples). False for a source that holds fields, not text.
	ReadsText bool
	// Calls, when the source calls a service through integration.Client,
	// is how integrationtest reaches it: the same function integrationtest.Run
	// takes. nil for a source that calls nothing outside (the built-in list).
	Calls func(t *testing.T, f *integrationtest.Fake) integrationtest.Call
}

// pageSize is more items than any tracker's page, so a source that reads
// only the first page fails. The kit asks for this many.
const pageSize = 230

// problems collects what a check found wrong, in plain words.
type problems []string

func (p *problems) addf(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

// check is one thing the kit verifies of a source.
type check struct {
	name string
	run  func(ctx context.Context, spec integration.Spec, fx Fixture) problems
}

var checks = []check{
	{"spec", checkSpec}, {"mapping", checkMapping}, {"paging", checkPaging}, {"owns", checkOwns},
	{"done", checkDone}, {"no Paths line", checkNoPaths}, {"conflicting ref", checkConflict},
	{"task text", checkText}, {"after", checkAfter}, {"blocked by links", checkLinks}, {"task format", checkFormat},
}

// Checks are the names of the source checks, in the order Run makes them.
func Checks() []string {
	out := make([]string, len(checks))
	for i, c := range checks {
		out[i] = c.name
	}
	return out
}

// Check makes one check (a name from Checks) on a fixture and says what is
// wrong, one sentence each; nothing when the source passes. Run is Check on
// every name, one subtest each; a test of the kit itself calls it to see a
// broken source caught.
func Check(ctx context.Context, name string, spec integration.Spec, fx Fixture) []string {
	for _, c := range checks {
		if c.name == name {
			return c.run(ctx, spec, fx)
		}
	}
	return []string{"the kit has no check called " + name}
}

// Run checks the task source described by spec. newFixture is called once
// per check with a fresh fake.
func Run(t *testing.T, spec integration.Spec, newFixture func(t *testing.T) Fixture) {
	t.Helper()
	ctx := context.Background()
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			for _, p := range c.run(ctx, spec, newFixture(t)) {
				t.Error(p)
			}
		})
	}
	if fx := newFixture(t); fx.Calls != nil {
		integrationtest.Run(t, spec, fx.Calls)
	}
}

func checkSpec(_ context.Context, spec integration.Spec, fx Fixture) (p problems) {
	if err := spec.Check(); err != nil {
		p.addf("%v", err)
	}
	if spec.Area != integration.AreaTaskSource {
		p.addf("the area is %q, want %q", spec.Area, integration.AreaTaskSource)
	}
	if fx.Source.Name() != spec.Name {
		p.addf("the source calls itself %q, its Spec %q: they must be the same name", fx.Source.Name(), spec.Name)
	}
	return p
}

func checkMapping(ctx context.Context, spec integration.Spec, fx Fixture) (p problems) {
	refs := fx.Seed([]Item{
		{Title: "First task", Paths: []string{"api/users.go", "web/**"}},
		{Title: "Urgent task", Paths: []string{"docs/a.md"}, Urgent: true},
	})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	first, urgent := find(tasks, refs[0]), find(tasks, refs[1])
	if len(tasks) != 2 || first == nil || urgent == nil {
		return problems{fmt.Sprintf("got tasks %v, want the 2 that were seeded, %v", refsOf(tasks), refs)}
	}
	if first.Title != "First task" || urgent.Title != "Urgent task" {
		p.addf("titles are %q and %q, want the titles seeded", first.Title, urgent.Title)
	}
	if !slices.Equal(first.Paths, []string{"api/users.go", "web/**"}) {
		p.addf("paths are %q, want the ones seeded", first.Paths)
	}
	for _, tk := range tasks {
		if tk.SourceName != spec.Name {
			p.addf("%s: SourceName is %q, want %q", tk.Ref, tk.SourceName, spec.Name)
		}
		if tk.Priority < 0 || tk.Priority > route.UrgentPriority {
			p.addf("%s: Priority is %d, want 0 to %d", tk.Ref, tk.Priority, route.UrgentPriority)
		}
	}
	if urgent.Priority <= first.Priority {
		p.addf("the urgent task's Priority %d isn't above the other's %d", urgent.Priority, first.Priority)
	}
	return p
}

// checkText: the task's text reaches route.Task.CheckText, so the task check
// sees its "Done when" list (#594). Sources that read a "Paths:" line
// also give it the text that holds the "(new)" marks.
func checkText(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	refs := fx.Seed([]Item{{Title: "With text", Paths: []string{"a/new.go"}, DoneWhen: "- [ ] it works"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	tk := find(tasks, refs[0])
	if tk == nil {
		return problems{fmt.Sprintf("got tasks %v, want %v", refsOf(tasks), refs)}
	}
	for _, pr := range taskcheck.Check(route.CheckTask(*tk), func(int) bool { return true }, nil) {
		if pr.Kind == taskcheck.NoDoneWhen {
			p.addf("%s: the task check finds no Done when in what the source gave (CheckText %q, DoneWhen %q): set Task.CheckText to route.CutCheckText of the task's text", tk.Ref, tk.CheckText, tk.DoneWhen)
		}
	}
	return p
}

func checkPaging(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	items := make([]Item, pageSize)
	for i := range items {
		items[i] = Item{Title: fmt.Sprintf("Task %d", i), Paths: []string{fmt.Sprintf("pkg%d/**", i)}}
	}
	want := fx.Seed(items)
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	got := refsOf(tasks)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		p.addf("read %d tasks of the %d seeded, with none missing and none twice expected: a source must read every page", len(got), len(want))
	}
	return p
}

func checkOwns(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	refs := fx.Seed([]Item{{Title: "One"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	for _, tk := range tasks {
		if !fx.Source.Owns(tk.Ref) {
			p.addf("a task it hands out, %q, isn't a ref it owns: another source could hand out the same ref", tk.Ref)
		}
	}
	if !fx.Source.Owns(refs[0]) {
		p.addf("Owns(%q) is false for a ref it made", refs[0])
	}
	for _, ref := range append([]string{"", " ", "#", "no ref", "../x", "a\x00b"}, fx.Foreign...) {
		if fx.Source.Owns(ref) {
			p.addf("Owns(%q) is true: a source owns only its own form of ref", ref)
		}
	}
	if len(fx.Foreign) == 0 {
		p.addf("the fixture names no Foreign refs, so a source that owns everything would pass")
	}
	return p
}

func checkDone(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	refs := fx.Seed([]Item{{Title: "Keep"}, {Title: "Finish"}})
	for _, ref := range fx.Foreign {
		// A ref it doesn't own is not its to end. The router never asks,
		// so an error or nothing are both fine; a change isn't.
		_ = fx.Source.Done(ctx, fx.Repo, ref)
		if fx.Closed(ref) {
			p.addf("Done(%q) ended a ref of another source's form", ref)
		}
	}
	if err := fx.Source.Done(ctx, fx.Repo, refs[1]); err != nil {
		p.addf("Done(%q) on an owned ref failed: %v", refs[1], err)
		return p
	}
	if fx.DoneCloses && !fx.Closed(refs[1]) {
		p.addf("Done(%q) didn't end it in the tracker", refs[1])
	}
	if fx.Closed(refs[0]) {
		p.addf("Done(%q) also ended %q", refs[1], refs[0])
	}
	if err := fx.Source.Done(ctx, fx.Repo, refs[1]); err != nil {
		p.addf("Done a second time on %q failed: %v; it should find nothing to do, as a pull request can merge twice", refs[1], err)
	}
	return p
}

func checkNoPaths(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	refs := fx.Seed([]Item{{Title: "No files named"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	tk := find(tasks, refs[0])
	if tk == nil {
		return problems{fmt.Sprintf("an item with no Paths line isn't a task: got %v, want %v (the router warns about it, it doesn't hide it)", refsOf(tasks), refs)}
	}
	if len(tk.Paths) != 0 {
		p.addf("paths are %q, want none", tk.Paths)
	}
	return p
}

func checkConflict(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	fx.Seed([]Item{{Title: "One"}, {Title: "Two"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	for _, tk := range tasks {
		if strings.TrimSpace(tk.Ref) == "" {
			p.addf("a task with no ref: %+v", tk)
		}
		for _, ref := range fx.Foreign {
			if tk.Ref == ref {
				p.addf("it hands out %q, a ref of another source's form: refs never overlap across sources", ref)
			}
		}
	}
	return p
}

func find(tasks []route.Task, ref string) *route.Task {
	for i := range tasks {
		if tasks[i].Ref == ref {
			return &tasks[i]
		}
	}
	return nil
}

func refsOf(tasks []route.Task) []string {
	out := make([]string, len(tasks))
	for i, tk := range tasks {
		out[i] = tk.Ref
	}
	return out
}

// checkAfter: the "After:" line of a task's text reaches the task, in any
// ref form but only with the colon for a ref outside GitHub's, and the
// source says whether a task it owns is done, and nothing of the others'.
func checkAfter(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	if !fx.ReadsAfter {
		return nil
	}
	want := []string{"#12", "ENG-4", "grp/app#9"}
	refs := fx.Seed([]Item{{Title: "Waits", After: want}, {Title: "Done one"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	tk := find(tasks, refs[0])
	if tk == nil {
		return problems{fmt.Sprintf("got tasks %v, want %v", refsOf(tasks), refs)}
	}
	if got := tk.AfterRefs(); !slices.Equal(got, want) {
		p.addf("%s: After refs are %q, want %q: call Task.SetAfter with the task's text", tk.Ref, got, want)
	}
	rs, ok := fx.Source.(route.RefStater)
	if !ok {
		return p
	}
	if st, err := rs.RefState(ctx, fx.Repo, refs[0]); err != nil || st != "open" {
		p.addf("RefState(%q) is %q, %v, want open", refs[0], st, err)
	}
	if err := fx.Source.Done(ctx, fx.Repo, refs[1]); err != nil {
		return append(p, "Done: "+err.Error())
	}
	if st, err := rs.RefState(ctx, fx.Repo, refs[1]); err != nil || (fx.DoneCloses && st == route.RefOpen) {
		p.addf("RefState(%q) after Done is %q, %v, want closed", refs[1], st, err)
	}
	if st, err := rs.RefState(ctx, fx.Repo, fx.Gone); fx.Gone != "" && !errors.Is(err, route.ErrRefMissing) {
		p.addf("RefState(%q), a task that isn't there, answered %q, %v, want route.ErrRefMissing", fx.Gone, st, err)
	}
	for _, ref := range fx.Foreign {
		if _, err := rs.RefState(ctx, fx.Repo, ref); !errors.Is(err, route.ErrRefNotHere) {
			p.addf("RefState(%q), a ref of another source's form, answered %v, want route.ErrRefNotHere", ref, err)
		}
	}
	return p
}

// checkLinks: the platform's own "blocked by" links reach the task beside
// the After: line, which keeps its refs; a ref in both is an After ref.
func checkLinks(ctx context.Context, _ integration.Spec, fx Fixture) (p problems) {
	if !fx.ReadsLinks {
		return nil
	}
	one, two := "ENG-4", "ENG-5"
	if len(fx.Blockers) == 2 {
		one, two = fx.Blockers[0], fx.Blockers[1]
	}
	refs := fx.Seed([]Item{{Title: "Waits", After: []string{two}, BlockedBy: []string{one, two}}, {Title: "Free"}})
	tasks, err := fx.Source.Tasks(ctx, fx.Repo)
	if err != nil {
		return problems{"Tasks: " + err.Error()}
	}
	tk, free := find(tasks, refs[0]), find(tasks, refs[1])
	if tk == nil || free == nil {
		return problems{fmt.Sprintf("got tasks %v, want %v", refsOf(tasks), refs)}
	}
	if got, want := tk.AfterRefs(), []string{two, one}; !slices.Equal(got, want) {
		p.addf("%s: waits for %q, want %q: call Task.SetBlockedBy with the links the list carries", tk.Ref, got, want)
	}
	if got, want := tk.BlockedByRefs(), []string{one}; !slices.Equal(got, want) {
		p.addf("%s: blocked-by link refs are %q, want %q", tk.Ref, got, want)
	}
	if got := free.AfterRefs(); len(got) != 0 {
		p.addf("%s has no links but waits for %q", free.Ref, got)
	}
	return p
}
