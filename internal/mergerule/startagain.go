package mergerule

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// "Start again from the 3 questions" (docs/design/ui/README.md, "Reading
// back"): StartAgain fills in answers from lines that don't fit the
// questions, and Changes says, before anything is saved, what those answers
// change compared with the saved lines.

// Kinds of Change, in the order Changes lists them.
const (
	ChangeFilled        = "filled"         // "Filled in from your lines: …"
	ChangeLooser        = "looser"         // "Looser: …"
	ChangeNothingLooser = "nothing_looser" // "Nothing gets looser."
	ChangeRemoved       = "removed"        // "Removed: …"
	ChangeMoved         = "moved"          // "Moved: …"
	ChangeAdded         = "added"          // "Added: …"
	ChangeStricter      = "stricter"       // "Stricter: …"
	ChangeChanged       = "changed"        // "Changed: …" (ChangesLines only: a line's conditions changed without anything getting looser)
	ChangeRiskyFiles    = "risky_files"    // "Which files? …"
)

// Change is one sentence of the "Start again" confirmation.
type Change struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// maxListed is how many patterns a "Which files?" change names before "and
// N more".
const maxListed = 5

// StartAgain fills in the answers from p's lines:
//   - answer 1: "Everything" if "Anything else" is "Agent merges it"; else
//     "Small changes" if some line is exactly the Small change line with
//     "Agent merges it"; else "Only docs" if some line is exactly the Docs
//     line with "Agent merges it"; else "Nothing";
//   - answer 2: "Anything else", if it's a reviewer agent or people; else 1
//     person;
//   - answer 3: the outcome of the first line that is exactly "changes these
//     files", if it's a reviewer agent or people (its list becomes "Which
//     files?", if the questions can save it); else 1 person with the list in
//     force.
//
// So the answers always pass Validate whenever they are filled in: a saved
// list the questions can't save (a pattern path.Match can't read, which also
// never matches in Decide) gives the list in force instead.
//
// StartAgain is StartAgainWith with no list given: the list in force is then
// Sensitive.
func StartAgain(p Policy) Answers { return StartAgainWith(p, nil) }

// StartAgainWith is StartAgain with inForce, the risky-files list in force
// for p (Sensitive when empty). "Which files?" is RiskyMarker when the saved
// list is exactly the list in force (compared as sets, ignoring case), or
// when there is none to keep, so the answers follow that list; a list of the
// repository's own is kept as it is.
func StartAgainWith(p Policy, inForce []string) Answers {
	one := Outcome{Kind: People, People: 1}
	def := p.Default.normalize()
	var a Answers
	switch {
	case def == (Outcome{Kind: AgentMerges}):
		a.AgentsMerge = MergeEverything
	case hasMergeLine(p, smallCond()):
		a.AgentsMerge = MergeSmall
	case hasMergeLine(p, docsCond()) || hasMergeLine(p, oldDocsCond()):
		a.AgentsMerge = MergeOnlyDocs
	default:
		a.AgentsMerge = MergeNothing
	}
	a.Rest = one
	if answerable(def) {
		a.Rest = def
	}
	marker := []string{RiskyMarker}
	a.Risky, a.RiskyFiles = one, marker
	if i := riskyLine(p); i >= 0 && answerable(p.Rules[i].Then) {
		a.Risky = p.Rules[i].Then.normalize()
		list := p.Rules[i].When.Touches
		if riskyFilesProblem(list) == "" && !slices.Equal(asSet(withRisky(list, inForce)), asSet(withRisky(marker, inForce))) {
			a.RiskyFiles = slices.Clone(list)
		}
	}
	return a
}

// hasMergeLine reports whether some line of p is exactly c with "Agent
// merges it".
func hasMergeLine(p Policy, c Cond) bool {
	for _, r := range p.Rules {
		if sameCond(r.When, c) && r.Then.normalize() == (Outcome{Kind: AgentMerges}) {
			return true
		}
	}
	return false
}

// riskyLine is the index of p's first line that is exactly "changes these
// files" (a non-empty list and no other condition), or -1.
func riskyLine(p Policy) int {
	for i, r := range p.Rules {
		if isTouchesOnly(r.When) {
			return i
		}
	}
	return -1
}

func isTouchesOnly(c Cond) bool {
	if len(c.Touches) == 0 {
		return false
	}
	c.Touches = nil
	return sameCond(c, Cond{})
}

// firstLine is the index of p's first line whose condition is exactly c, or
// -1.
func firstLine(p Policy, c Cond) int {
	for i, r := range p.Rules {
		if sameCond(r.When, c) {
			return i
		}
	}
	return -1
}

// Changes compares the saved lines with the lines a makes, and lists in plain
// words, in this order: the filled-in answers; everything that gets looser
// (strictest first), or "Nothing gets looser."; removed lines; the tests line
// moved or a line added; what gets stricter; and changes to the risky-files
// list.
//
// The first sentence, "Filled in from your lines: …", assumes a is
// StartAgain(saved); a page that lets the person change the answers first
// says so in its own words.
//
// a can be any valid answers, not only StartAgain(saved): every line they
// add, and every pattern added to or removed from the risky-files list, is
// checked for loosening as well as the lines that change or go. When unsure,
// it leans towards "Looser", so "Nothing gets looser." is only said when
// nothing can.
//
// When a.Validate() fails, Changes returns nil and says nothing, not even
// "Nothing gets looser.": answers such as "People, 0" or an empty
// risky-files list don't make lines that can be compared safely, so the page
// shows the answers' problems instead.
//
// Changes is ChangesWith with no list given: RiskyMarker then stands for
// Sensitive.
func Changes(saved Policy, a Answers) []Change { return ChangesWith(saved, a, nil) }

// ChangesWith is Changes with inForce, the risky-files list in force
// (Sensitive when empty): RiskyMarker, in the saved lines or the answers',
// stands for it, so a line that changes only from that list to the marker
// changes nothing.
func ChangesWith(saved Policy, a Answers, inForce []string) []Change {
	if a.Validate() != nil {
		return nil
	}
	// The Docs line saved before #1997 compares as today's (newDocsLine).
	return changes(newDocsLine(saved.WithRiskyFiles(inForce)), a.Lines().WithRiskyFiles(inForce), filledText(a))
}

// The new lines' indexes in Answers.Lines: the tests, risky-files and
// security-alert lines, then the Docs or Small change line if there is one.
const (
	newTests = iota
	newRisky
	newAlerts
)

// changes is Changes with the new lines given (they must start with the
// table's lines 1 to 3, as Answers.Lines makes them).
func changes(saved, nw Policy, filled string) []Change {
	out := []Change{{ChangeFilled, filled}}

	// Which saved line each of the new lines 1 to 3 stands for: the first
	// saved line with the same condition (for the risky-files line, the first
	// "changes these files" line, whatever its list).
	pair := []int{firstLine(saved, testsLine().When), riskyLine(saved), firstLine(saved, alertsCond())}
	paired := map[int]bool{}
	for _, i := range pair {
		if i >= 0 {
			paired[i] = true
		}
	}

	type looser struct {
		rank int
		text string
	}
	var loose []looser
	var removed, moved, added, stricter, risky []Change

	// Lines whose outcome changes, and "Everything else".
	compare := func(name string, old, now Outcome, suffix string) {
		switch {
		case looserThan(now, old):
			loose = append(loose, looser{strictness(old), fmt.Sprintf("Looser: %s was %s, now %s%s.", quoted(name), outcomeNoun(old), outcomeNoun(now), suffix)})
		case stricterThan(now, old):
			stricter = append(stricter, Change{ChangeStricter, fmt.Sprintf("Stricter: %s was %s, now %s%s.", quoted(name), outcomeNoun(old), outcomeNoun(now), suffix)})
		}
	}
	for k, i := range pair {
		if i < 0 {
			continue
		}
		suffix := ""
		if k == newAlerts {
			suffix = " (the same as risky files)"
		}
		compare(nw.Rules[k].Name, saved.Rules[i].Then.normalize(), nw.Rules[k].Then.normalize(), suffix)
	}
	compare("Everything else", saved.Default.normalize(), nw.Default.normalize(), "")

	// The risky-files list: patterns that leave it, and patterns that join it.
	if i := pair[newRisky]; i >= 0 {
		name := nw.Rules[newRisky].Name
		oldList, newList := saved.Rules[i].When.Touches, nw.Rules[newRisky].When.Touches
		old, now := saved.Rules[i].Then.normalize(), nw.Rules[newRisky].Then.normalize()
		// A pull request that only touches patterns that left the list now
		// gets whatever else it can reach.
		if gone := missing(oldList, newList); len(gone) > 0 {
			if reach := loosestReach(Cond{Touches: gone}, nw, newRisky, old); looserThan(reach, old) {
				loose = append(loose, looser{strictness(old), fmt.Sprintf("Looser: %s no longer lists %s (%s); those pull requests can now get: %s.",
					quoted(name), firstFew(gone), outcomeShort(old), outcomeShort(reach))})
			}
		}
		// A pull request that only touches patterns that joined the list was
		// decided by the other saved lines.
		if add := missing(newList, oldList); len(add) > 0 {
			// The saved risky-files line itself is left out: what it gave
			// is compared above.
			others := saved
			others.Rules = slices.Delete(slices.Clone(saved.Rules), i, i+1)
			if was, _, ok := strictestSaved(others, nw, newRisky, Cond{Touches: add}, now); ok && looserThan(now, was) {
				loose = append(loose, looser{strictness(was), fmt.Sprintf("Looser: %s now also lists %s; for those pull requests it was %s, now %s.",
					quoted(name), firstFew(add), outcomeNoun(was), outcomeNoun(now))})
			}
		}
	}

	// Saved lines that go.
	for i, r := range saved.Rules {
		if paired[i] || hasLine(nw, r) {
			continue
		}
		what := fmt.Sprintf("line %d", i+1)
		if r.Name != "" {
			what += " " + quoted(r.Name)
		}
		what += fmt.Sprintf(" (%s: %s)", condText(r.When), outcomeShort(r.Then))
		switch reach := loosestReach(r.When, nw, -1, r.Then); {
		case changesNothing(saved, i):
			removed = append(removed, Change{ChangeRemoved, "Removed: " + what + `. It changed nothing: "Everything else" gives the same.`})
		case looserThan(reach, r.Then):
			loose = append(loose, looser{strictness(r.Then), "Looser: " + what + " goes; those pull requests can now get: " + outcomeShort(reach) + "."})
		default:
			removed = append(removed, Change{ChangeRemoved, "Removed: " + what + ". Those pull requests are decided by the questions instead."})
		}
	}

	// The tests line moved to the top, and new lines.
	switch i := pair[newTests]; {
	case i > 0:
		moved = append(moved, Change{ChangeMoved, `Moved: "Tests not passing" goes to the top, so failing tests block every pull request.`})
	case i < 0:
		added = append(added, Change{ChangeAdded, `Added: "Tests not passing" goes at the top, so failing tests block every pull request.`})
	}
	// A new line is looser when the pull requests reaching it could get
	// something stricter from the saved lines; it isn't repeated as added.
	for k, r := range nw.Rules {
		if k == newTests || (k < len(pair) && pair[k] >= 0) || hasLine(saved, r) {
			continue
		}
		now := r.Then.normalize()
		if was, _, ok := strictestSaved(saved, nw, k, r.When, now); ok && looserThan(now, was) {
			loose = append(loose, looser{strictness(was), fmt.Sprintf("Looser: %s was %s, now %s.", quoted(r.Name), outcomeNoun(was), outcomeNoun(now))})
			continue
		}
		added = append(added, Change{ChangeAdded, fmt.Sprintf("Added: %s (%s: %s).", quoted(r.Name), condText(r.When), outcomeShort(r.Then))})
	}

	// The risky-files list.
	if i := pair[newRisky]; i >= 0 {
		if c, ok := riskyFilesChange(saved.Rules[i].When.Touches, nw.Rules[newRisky].When.Touches); ok {
			risky = append(risky, Change{ChangeRiskyFiles, c})
		}
	}

	slices.SortStableFunc(loose, func(x, y looser) int { return y.rank - x.rank })
	for _, l := range loose {
		out = append(out, Change{ChangeLooser, l.text})
	}
	if len(loose) == 0 {
		out = append(out, Change{ChangeNothingLooser, "Nothing gets looser."})
	}
	for _, list := range [][]Change{removed, moved, added, stricter, risky} {
		out = append(out, list...)
	}
	return out
}

// hasLine reports whether p has a line exactly equal to r: the same
// condition and the same outcome.
func hasLine(p Policy, r Rule) bool {
	for _, x := range p.Rules {
		if sameCond(x.When, r.When) && x.Then.normalize() == r.Then.normalize() {
			return true
		}
	}
	return false
}

// changesNothing reports whether saved line i, and every line after it, give
// the same as "Anything else".
func changesNothing(p Policy, i int) bool {
	def := p.Default.normalize()
	for _, r := range p.Rules[i:] {
		if r.Then.normalize() != def {
			return false
		}
	}
	return true
}

// loosestReach is the loosest outcome a pull request meeting c could still
// get from p: "Anything else", and every line except skip (-1 for none)
// whose condition doesn't contradict c. It leans towards looser when unsure:
// conditions are only taken as contradicting when they can never both hold.
// Outcomes are only partly ordered (looserThan), so it picks, among those
// reachable outcomes, the loosest one that is looser than than when there is
// one.
func loosestReach(c Cond, p Policy, skip int, than Outcome) Outcome {
	best := p.Default.normalize()
	pick := func(o Outcome) {
		o = o.normalize()
		switch lb, lo := looserThan(best, than), looserThan(o, than); {
		case lo && !lb, lo == lb && strictness(o) < strictness(best):
			best = o
		}
	}
	for i, r := range p.Rules {
		if i != skip && !contradicts(c, r.When) {
			pick(r.Then)
		}
	}
	return best
}

// contradicts reports whether no pull request can meet both a and b: one
// needs tests passing and the other not, alerts open and none, or opened by
// an agent and by a person. Values Match doesn't know hold for every pull
// request, so they contradict nothing.
func contradicts(a, b Cond) bool {
	opposite := func(x, y, p, q string) bool { return (x == p && y == q) || (x == q && y == p) }
	return opposite(a.CI, b.CI, Passing, NotPassing) ||
		opposite(a.Alerts, b.Alerts, NoAlerts, HasAlerts) ||
		opposite(a.OpenedBy, b.OpenedBy, ByAgent, ByPerson)
}

// implies reports whether every pull request meeting a also meets b. It
// only says yes when sure: each condition b sets, a sets the same or
// narrower (a smaller list of patterns or labels, a lower limit, the same
// value), and b sets nothing implies doesn't know.
func implies(a, b Cond) bool {
	rest := b
	rest.Touches, rest.OnlyIn, rest.MaxLines, rest.MaxFiles, rest.Labels, rest.CI, rest.Alerts, rest.OpenedBy = nil, nil, 0, 0, nil, "", "", ""
	rest.OutsidePaths = false
	if !reflect.DeepEqual(rest, Cond{}) {
		return false
	}
	within := func(x, y []string) bool { // x is non-empty and inside y
		ys := asSet(y)
		xs := asSet(x)
		return len(xs) > 0 && !slices.ContainsFunc(xs, func(s string) bool { return !slices.Contains(ys, s) })
	}
	atMost := func(x, y int) bool { return x > 0 && x <= y }
	same := func(x, y string) bool { return x == y }
	switch {
	case len(b.Touches) > 0 && !within(a.Touches, b.Touches),
		len(b.OnlyIn) > 0 && !within(a.OnlyIn, b.OnlyIn),
		b.MaxLines > 0 && !atMost(a.MaxLines, b.MaxLines),
		b.MaxFiles > 0 && !atMost(a.MaxFiles, b.MaxFiles),
		len(b.Labels) > 0 && !within(a.Labels, b.Labels),
		b.CI != "" && !same(a.CI, b.CI),
		b.Alerts != "" && !same(a.Alerts, b.Alerts),
		b.OpenedBy != "" && !same(a.OpenedBy, b.OpenedBy),
		b.OutsidePaths && !a.OutsidePaths:
		return false
	}
	return true
}

// looserThan reports whether now lets some pull request merge that was
// wouldn't. Outcomes are only partly ordered: a person with write access who
// approves also counts as a reviewer agent (Facts.Reviewers), but a
// reviewer session doesn't count as a person. So "N people approve" is
// looser than "M reviewer agents approve" when N < M (one person's approval
// merges under "1 person approves" and not under "2 reviewer agents
// approve", planner on #283), and reviewer agents are always looser than
// people. Otherwise it follows strictness.
func looserThan(now, was Outcome) bool {
	if needsPeople(now) && needsReviewers(was) {
		return now.PeopleNeeded() < was.ReviewersNeeded()
	}
	return strictness(now) < strictness(was)
}

// stricterThan reports whether now is stricter than was: more strict, and
// not looser in any way (looserThan).
func stricterThan(now, was Outcome) bool {
	return strictness(now) > strictness(was) && !looserThan(now, was)
}

// needsReviewers and needsPeople report which kind of approval o waits for.
func needsReviewers(o Outcome) bool { return o.Kind == ReviewerAgent }
func needsPeople(o Outcome) bool    { return o.Kind == People }

// strictness orders outcomes, higher is stricter: nobody merges it, then
// more people before fewer, then more reviewer agents before fewer, then the
// agent merges it. A kind it doesn't know counts as "nobody merges it", as
// Decide treats it. Reviewer agents and people aren't fully ordered by it:
// compare with looserThan and stricterThan, not with strictness alone.
func strictness(o Outcome) int {
	switch o.Kind {
	case AgentMerges:
		return 0
	case ReviewerAgent:
		return 1_000 + o.ReviewersNeeded()
	case People:
		return 2_000 + o.PeopleNeeded()
	}
	return 3_000
}

// riskyFilesChange says how the risky-files list changes from old to now, if
// it does: back to the default list, or the patterns added and removed.
// Lists are compared as sets, ignoring case and order.
func riskyFilesChange(old, now []string) (string, bool) {
	if slices.Equal(asSet(old), asSet(now)) {
		return "", false
	}
	if slices.Equal(asSet(now), asSet(Sensitive)) {
		return "Which files? goes back to the default list.", true
	}
	var parts []string
	if add := missing(now, old); len(add) > 0 {
		parts = append(parts, "Added: "+firstFew(add)+".")
	}
	if gone := missing(old, now); len(gone) > 0 {
		parts = append(parts, "Removed: "+firstFew(gone)+".")
	}
	return "Which files? " + strings.Join(parts, " "), true
}

// missing lists the patterns (or labels) of from that aren't in in
// (ignoring case), each once, in from's order.
func missing(from, in []string) []string {
	have := map[string]bool{}
	for _, s := range in {
		have[fold(s)] = true
	}
	var out []string
	for _, s := range from {
		k := fold(s)
		if !have[k] {
			have[k] = true
			out = append(out, s)
		}
	}
	return out
}

// firstFew is "a, b, c, d, e and 3 more".
func firstFew(s []string) string {
	if len(s) > maxListed {
		return strings.Join(s[:maxListed], ", ") + fmt.Sprintf(" and %d more", len(s)-maxListed)
	}
	return strings.Join(s, ", ")
}

// filledText is "Filled in from your lines: "Only docs", "A reviewer agent",
// "A reviewer agent".". Answer 2 is left out after "Everything", where
// question 2 isn't asked.
func filledText(a Answers) string {
	parts := []string{answer1Text(a.AgentsMerge)}
	if a.AgentsMerge != MergeEverything {
		parts = append(parts, answerText(a.Rest))
	}
	parts = append(parts, answerText(a.Risky))
	for i, p := range parts {
		parts[i] = quoted(p)
	}
	return "Filled in from your lines: " + strings.Join(parts, ", ") + "."
}

// answer1Text is answer 1 as the page shows it.
func answer1Text(s string) string {
	switch s {
	case MergeOnlyDocs:
		return "Only docs"
	case MergeSmall:
		return "Small changes"
	case MergeEverything:
		return "Everything"
	}
	return "Nothing"
}

// answerText is answer 2 or 3 as the page shows it: "A reviewer agent", "1
// person" or "N people".
func answerText(o Outcome) string {
	if o.Kind == People {
		return peopleText(o.PeopleNeeded())
	}
	return capital(outcomeNoun(o))
}

// outcomeNoun is o after "was" or "now": "a reviewer agent", "2 people",
// "the agent merges it", "nobody merges it".
func outcomeNoun(o Outcome) string {
	switch o.Kind {
	case AgentMerges:
		return "the agent merges it"
	case ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents", n)
		}
		return "a reviewer agent"
	case People:
		return peopleText(o.PeopleNeeded())
	}
	return "nobody merges it"
}

// outcomeShort is what o requires, in a sentence: "a reviewer agent
// approves first", "1 person approves", "the agent merges it".
func outcomeShort(o Outcome) string {
	switch o.Kind {
	case AgentMerges:
		return "the agent merges it"
	case ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents approve first", n)
		}
		return "a reviewer agent approves first"
	case People:
		if n := o.PeopleNeeded(); n > 1 {
			return fmt.Sprintf("%d people approve", n)
		}
		return "1 person approves"
	}
	return "nobody merges it"
}

// quoted is s in double quotes, as the page shows it: unlike %q, a quote or
// backslash in a line's name stays as it is.
func quoted(s string) string {
	return `"` + s + `"`
}

func peopleText(n int) string {
	if n == 1 {
		return "1 person"
	}
	return fmt.Sprintf("%d people", n)
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// condText says what c checks, for the confirmation: "has the label
// do-not-merge", "at most 300 lines and 15 files", "at most 300 lines and 1
// file" (count writes "1 file", not "1 files").
func condText(c Cond) string {
	var parts []string
	if len(c.Touches) > 0 {
		parts = append(parts, "changes "+orList(touchesNames(c.Touches)))
	}
	if len(c.OnlyIn) > 0 {
		parts = append(parts, "only changes "+orList(c.OnlyIn))
	}
	switch {
	case c.MaxLines > 0 && c.MaxFiles > 0:
		parts = append(parts, "at most "+count(c.MaxLines, "line")+" and "+count(c.MaxFiles, "file"))
	case c.MaxLines > 0:
		parts = append(parts, "at most "+count(c.MaxLines, "line"))
	case c.MaxFiles > 0:
		parts = append(parts, "at most "+count(c.MaxFiles, "file"))
	}
	// Labels match ignoring case, so they are shown as a set: "hold", not
	// "hold or HOLD".
	switch labels := missing(c.Labels, nil); len(labels) {
	case 0:
	case 1:
		parts = append(parts, "has the label "+labels[0])
	default:
		parts = append(parts, "has one of the labels "+orList(labels))
	}
	switch c.CI {
	case Passing:
		parts = append(parts, "has tests passing")
	case NotPassing:
		parts = append(parts, "has tests not passing")
	}
	switch c.Alerts {
	case NoAlerts:
		parts = append(parts, "has no security alert open")
	case HasAlerts:
		parts = append(parts, "has a security alert open")
	}
	switch c.OpenedBy {
	case ByAgent:
		parts = append(parts, "opened by an agent")
	case ByPerson:
		parts = append(parts, "opened by a person")
	}
	if c.OutsidePaths {
		parts = append(parts, "changes files outside its task's Paths")
	}
	if len(parts) == 0 {
		return "any pull request"
	}
	return strings.Join(parts, ", ")
}

// count is "1 file" or "300 files".
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// orList is "a", "a or b", "a, b or c", and after 5 "a, b, c, d, e or 3
// more".
func orList(s []string) string {
	switch {
	case len(s) == 1:
		return s[0]
	case len(s) > maxListed:
		return strings.Join(s[:maxListed], ", ") + fmt.Sprintf(" or %d more", len(s)-maxListed)
	}
	return strings.Join(s[:len(s)-1], ", ") + " or " + s[len(s)-1]
}
