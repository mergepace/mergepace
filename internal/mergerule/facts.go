package mergerule

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/match"
)

// Facts are what is known about a pull request at its head commit.
type Facts struct {
	Number int
	Head   string
	Files  []string
	// Partial: GitHub listed fewer files than the pull request changes (it
	// stops at 3,000). Unknown files may touch anything, so "touches" and
	// "outside_paths" (for a pull request with a task) hold, and "only
	// touches" doesn't.
	Partial bool
	// Submodules are the submodule pointers (gitlinks) among Files: a
	// one-line pointer change can bring in any code. Each counts as also
	// touching .gitmodules, so a "touches" list naming it (the default
	// risky-files list does) holds, and "only touches" never holds.
	Submodules []string
	Lines      int // added + deleted
	Added      int // the added ones of Lines, for people to read; no rule does
	Labels     []string
	// RiskyFiles is the risky-files list in force for the set of rules
	// deciding (levels.MergeSet.RiskyFiles): what RiskyMarker matches.
	// Empty means Sensitive, never "no risky files".
	RiskyFiles []string
	CI         string // Passing, NotPassing; "" if there are no checks yet (counts as not passing)
	// CIState says more about CI for people: passing, failing, pending or
	// none (no checks yet). Rules only look at CI.
	CIState string
	// HeadAge is how long ago the head commit was pushed, at least (the
	// pull request's last change, which a push moves). Zero, or less,
	// when it can't be read. Only "Needs no tests" reads it: no check on
	// a head younger than NoTestsAfter, or of unknown age, may just be
	// checks that haven't started yet, so it never counts then.
	HeadAge time.Duration
	// Alerts is the number of open security alerts; -1 when they can't be
	// read: then "no alerts" doesn't hold and "an alert is open" does, so
	// rules fail closed.
	Alerts  int
	ByAgent bool
	Draft   bool
	// Approvals are people who approved this head commit (not its author).
	Approvals int
	// Reviewers are who approved this head commit as a reviewer agent: an
	// agent session through Mergepace, a trusted reviewer account, a writer
	// who commented "Review on <sha>: Approve", or a person. Each identity
	// counts once (case and spaces don't matter). ReviewerCount only drops
	// exact repeats: the caller must first group an account with its own
	// sessions ("rev" with "rev/reviewer") and list each group as many
	// times as it counts.
	Reviewers []string
	// ChangesAsked: a reviewer asked for changes on this head commit (a
	// review asking for changes, or a "Review on <head>: Request changes"
	// line). It is for the stats only (the "Changes asked" phase): Decide
	// never reads it.
	ChangesAsked bool
	// AgentChecks are the checks agents reported on Head (report_checks,
	// #154); reports on an earlier commit of the pull request aren't here.
	AgentChecks []AgentCheck
	// AgentChecksUnread: the reported checks couldn't be read (no
	// database, or it failed). With merge.agent_checks on nothing merges
	// then (fail closed).
	AgentChecksUnread bool
	// Task is the task the pull request is for ("#12", or the branch of a
	// "Part of" pull request), found as the usage numbers find it (U3);
	// "" when it names none: then "outside_paths" doesn't hold, as there
	// are no task Paths to be outside of.
	Task string
	// Outside are the changed files none of Task's Paths covers (the
	// Paths, plus the files its agents added to their claims).
	Outside []string
	// OutsideUnread: Task's Paths couldn't be read just now. Then
	// "outside_paths" holds (fail closed).
	OutsideUnread bool
	// FromError: the caller found that Task was made from an error in the
	// team's app (docs/design/errors, "An error message can be an
	// attack"). A Task whose ref is an error task's (apperrors.RefPrefix)
	// counts without it. Then, whatever the rules say, at least one
	// approval is needed (ErrorFixLine); stricter rules still win.
	FromError bool
	// FromErrorUnread: the caller couldn't tell whether Task came from an
	// error. It counts as one that did (fail closed).
	FromErrorUnread bool
	// Setup: the pull request is from a branch Mergepace keeps for the
	// setup changes it opens for a person to merge (SetupBranch, #2993).
	// It isn't an agent's: whatever the rules say, at least 1 person
	// approves it (the stricter of that and what the rules ask), so
	// Mergepace never merges it by itself.
	Setup bool
	// NeedsPerson: an agent's pull request for a task no person allowed
	// adds, changes or removes files that steer agents, Mergepace or CI
	// (route.NeedsPersonFiles), while agents may write tasks themselves
	// (ideas at decide), or not every changed file could be listed to tell.
	// Like Setup, whatever the rules say, at least 1 person approves it
	// (or a person allows its task, after which it is decided again
	// without this), so no agent merges it.
	NeedsPerson bool
	// NeedsPersonFiles are those changed files, for the reason (none when
	// NeedsPerson holds only because the list was cut).
	NeedsPersonFiles []string
	// NeedsPersonNoTask: NeedsPerson holds and the pull request names no
	// task Mergepace can find (no task, only "Part of #N", or a task that
	// isn't open), so there is no task to allow (#4823): a person approves
	// it on GitHub, and the check says so. An empty Task counts as this too.
	NeedsPersonNoTask bool
}

// SetupBranchPrefix starts the name of every branch Mergepace opens a
// setup change on ("mergepace/usage-report"): a person merges those.
const SetupBranchPrefix = "mergepace/"

// SetupBranch reports whether ref is the name of such a branch.
func SetupBranch(ref string) bool {
	return strings.HasPrefix(ref, SetupBranchPrefix) && len(ref) > len(SetupBranchPrefix)
}

// NeedsPersonLine is the name of the decision a pull request with
// Facts.NeedsPerson gets when the rules asked for less than a person.
const NeedsPersonLine = "Needs a person"

// NeedsPersonNeeds is a decision's Needs for such a pull request.
const NeedsPersonNeeds = "A person with write access allows its task on the repository's Today page, or approves it on GitHub. An agent must not merge it."

// NeedsPersonNoTaskNeeds is a decision's Needs for such a pull request
// that names no task to allow (Facts.NeedsPersonNoTask).
const NeedsPersonNoTaskNeeds = "A person with write access approves it on GitHub: it names no task to allow. An agent must not merge it."

// needsPersonNoTask reports whether f needs a person with no task to
// allow (Facts.NeedsPersonNoTask, or no task at all).
func (f Facts) needsPersonNoTask() bool {
	return f.NeedsPersonNoTask || f.Task == ""
}

// needsPersonText says why f needs a person (Facts.NeedsPerson), the
// whole reason.
func (f Facts) needsPersonText() string {
	if f.needsPersonNoTask() {
		if len(f.NeedsPersonFiles) == 0 {
			return "Not every changed file could be listed (it may change agent rules, .mergepace.yml or CI) and it names no task Mergepace can find to allow, so a person approves it, whatever the rules say for agents"
		}
		return fmt.Sprintf("It changes agent rules, .mergepace.yml or CI (%s) and names no task Mergepace can find to allow, so a person approves it, whatever the rules say for agents", f.needsPersonShown())
	}
	if len(f.NeedsPersonFiles) == 0 {
		return "Not every changed file could be listed, and no person allowed " + f.Task + ", so it may change agent rules, .mergepace.yml or CI, so a person allows it, whatever the rules say for agents"
	}
	return fmt.Sprintf("It changes agent rules, .mergepace.yml or CI (%s), and no person allowed %s, so a person allows it, whatever the rules say for agents", f.needsPersonShown(), f.Task)
}

// needsPersonShown lists Facts.NeedsPersonFiles for the reason, cut at
// maxOutsideShown.
func (f Facts) needsPersonShown() string {
	shown := f.NeedsPersonFiles
	more := ""
	if len(shown) > maxOutsideShown {
		more = fmt.Sprintf(" and %d more", len(shown)-maxOutsideShown)
		shown = shown[:maxOutsideShown]
	}
	return strings.Join(shown, ", ") + more
}

// setupOutcome is what a setup change needs at least: a person approves it.
var setupOutcome = Outcome{Kind: People, People: 1}

// outsidePaths reports whether f changes files outside its task's Paths
// ("outside_paths"), and why not when it doesn't.
func (f Facts) outsidePaths() (bool, string) {
	switch {
	case f.Task == "":
		return false, "it names no task"
	case f.OutsideUnread || f.Partial:
		return true, ""
	case len(f.Outside) == 0:
		return false, "every changed file is inside " + f.Task + "'s Paths"
	}
	return true, ""
}

// maxOutsideShown is how many files outside the task's Paths a decision
// names; the rest are counted.
const maxOutsideShown = 10

// outsideText names the files outside f's task's Paths, for a decision a
// line with "outside_paths" made.
func (f Facts) outsideText() string {
	switch {
	case f.Task == "":
		return ""
	case f.OutsideUnread:
		return "Can't tell which files are outside " + f.Task + "'s Paths just now"
	case f.Partial:
		return "Not every changed file could be listed, so some may be outside " + f.Task + "'s Paths"
	case len(f.Outside) == 0:
		return ""
	}
	shown := f.Outside
	more := ""
	if len(shown) > maxOutsideShown {
		more = fmt.Sprintf(" and %d more", len(shown)-maxOutsideShown)
		shown = shown[:maxOutsideShown]
	}
	return fmt.Sprintf("Outside %s's Paths: %s%s", f.Task, strings.Join(shown, ", "), more)
}

// AgentCheck is one check an agent reported on a pull request's head
// commit: its name, whether it passed, and the agent that reported it.
// Skipped is a check the agent couldn't run where it works ("not run
// here", #6096): it isn't Passed, and it counts only while CI passes on
// the same commit.
type AgentCheck struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Skipped bool   `json:"skipped,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

// agentChecksNeed says what merge.agent_checks still waits for on f's head
// commit, or "" when every check reported there passed (at least one). A
// check not run here (Skipped, #6096) counts only while CI passes on the
// commit (CI is Passing, trusted statuses included): CI ran what the
// agent couldn't. Otherwise it holds the merge, waiting for CI, since no
// push fixes it.
func (f Facts) agentChecksNeed() string {
	return f.agentChecksNeedCI(f.CI == Passing)
}

// agentChecksNeedCI is agentChecksNeed with ciPassed saying whether CI
// really passed on the commit. Decide passes the CI from before
// merge.needs_no_tests counts tests as passing: there no CI ran, so a
// check not run here was run nowhere and still holds the merge (#6109).
func (f Facts) agentChecksNeedCI(ciPassed bool) string {
	if f.AgentChecksUnread {
		return "Mergepace can't read the checks agents reported on this commit just now, and these rules need them to pass. Try again in a minute."
	}
	if len(f.AgentChecks) == 0 {
		return "Waiting for the agent to report the checks it ran on this commit (report_checks, or mergepace report-checks): these rules need agent checks to pass."
	}
	var failed, skipped []string
	for _, c := range f.AgentChecks {
		switch {
		case c.Skipped:
			if !ciPassed {
				skipped = append(skipped, CodeSpan(c.Name))
			}
		case !c.Passed:
			failed = append(failed, CodeSpan(c.Name))
		}
	}
	var need []string
	if len(failed) > 0 {
		need = append(need, "Agent checks failed on this commit: "+strings.Join(distinct(failed), ", ")+". Fix them, push, and report the checks again.")
	}
	if len(skipped) > 0 {
		need = append(need, "Agent checks not run here, and CI hasn't passed on this commit: "+strings.Join(distinct(skipped), ", ")+". They count once CI passes on it.")
	}
	return strings.Join(need, " ")
}

// CodeSpan is name as a markdown code span, e.g. `go vet`, as a check's or
// an agent's name is shown in words the code host renders as markdown (the
// merge check's summary): inside one, nothing becomes a link or other
// markup (#154). A backtick, which would end the span, becomes '.
func CodeSpan(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "'") + "`"
}

// AgentChecksChanges says what changes in merge.agent_checks from saved to
// now: turning it off is looser, turning it on stricter.
func AgentChecksChanges(saved, now Policy) []Change {
	switch {
	case saved.AgentChecks && !now.AgentChecks:
		return []Change{{ChangeLooser, "Looser: a pull request no longer needs the checks agents report on it to pass."}}
	case !saved.AgentChecks && now.AgentChecks:
		return []Change{{ChangeStricter, "Stricter: a pull request merges only once the checks agents report on its latest commit have passed."}}
	}
	return nil
}

// gitmodules is the file a changed submodule pointer counts as touching.
const gitmodules = ".gitmodules"

// touched is the paths f changes for "touches": its files, plus
// .gitmodules when a submodule pointer changed.
func (f Facts) touched() []string {
	if len(f.Submodules) == 0 {
		return f.Files
	}
	return append(slices.Clone(f.Files), gitmodules)
}

// ReviewerCount is how many different identities in f.Reviewers approved.
func (f Facts) ReviewerCount() int {
	return len(distinct(f.Reviewers))
}

// distinct drops repeats and blanks from names, keeping the first spelling.
func distinct(names []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range names {
		k := fold(strings.TrimSpace(n))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(n))
	}
	return out
}

// Decision is the result of applying a policy to a pull request.
type Decision struct {
	Rule    int     `json:"rule"`            // 1-based; 0 is the default outcome
	Name    string  `json:"rule_name"`       // the rule's name, or "Everything else"
	Outcome Outcome `json:"outcome"`         // what the rule requires
	Allowed bool    `json:"allowed"`         // the pull request may be merged now
	Why     string  `json:"why"`             // in plain words
	Needs   string  `json:"needs,omitempty"` // what is missing, when not allowed
	// ChecksOnly: what the line asks (a reviewer agent's or people's
	// approval) is in, and only merge.agent_checks holds it back (#154).
	// Such a head waits for its agent's checks, not for a review.
	ChecksOnly bool `json:"checks_only,omitempty"`
	// Approved is the sentence of Why that names who approved ("Approved
	// by …. "), "" when none does. The merge rules check, which is public,
	// leaves it out (docs/design/messages, "Safety"); can_merge and the
	// pages keep Why whole. Never sent.
	Approved string `json:"-"`
	// Held is HeldWhy: why it waits for a review, naming the file or the
	// rule, saved with the decision so a page shows it without working it
	// out again (#1807). "" when it waits for none, or its line names no
	// file. Never sent.
	Held string `json:"-"`
}

// Match reports whether c holds for f, and why not when it doesn't. Its file
// patterns are read as written; matchFolders reads more into "touches".
func (c Cond) Match(f Facts) (bool, string) { return c.match(f, anyFold) }

// matchFolders is Match with a folder's name in "touches" read as the folder
// and everything in it, however it is typed (coversFold). A rule that holds
// only so may decide only where that is stricter (Decide).
func (c Cond) matchFolders(f Facts) bool {
	if len(c.Touches) == 0 {
		return false // nothing more to read into it
	}
	ok, _ := c.match(f, coversFold)
	return ok
}

// match is Match, reading "touches" with touches.
func (c Cond) match(f Facts, touches func(patterns []string, p string) bool) (bool, string) {
	c.Touches = withRisky(c.Touches, f.RiskyFiles)
	if len(c.Touches) > 0 && !f.Partial {
		hit := false
		for _, p := range f.touched() {
			if touches(c.Touches, p) {
				hit = true
				break
			}
		}
		if !hit {
			return false, "touches none of " + list(c.Touches)
		}
	}
	if len(c.OnlyIn) > 0 {
		if len(f.Files) == 0 || f.Partial {
			return false, "not every changed file could be listed"
		}
		if len(f.Submodules) > 0 {
			return false, "the submodule " + f.Submodules[0] + " changed"
		}
		for _, p := range f.Files {
			if !anyFold(c.OnlyIn, p) {
				return false, p + " is outside " + list(c.OnlyIn)
			}
		}
	}
	if c.MaxLines > 0 && f.Lines > c.MaxLines {
		return false, fmt.Sprintf("%s changed, more than %d", count(f.Lines, "line"), c.MaxLines)
	}
	if c.MaxFiles > 0 && f.Partial {
		// GitHub stops listing at 3,000 files, so the count is too low:
		// fail closed.
		return false, "changes too many files to list"
	}
	if c.MaxFiles > 0 && len(f.Files) > c.MaxFiles {
		return false, fmt.Sprintf("%s changed, more than %d", count(len(f.Files), "file"), c.MaxFiles)
	}
	if len(c.Labels) > 0 {
		hit := false
		for _, l := range f.Labels {
			for _, want := range c.Labels {
				if fold(l) == fold(want) {
					hit = true
				}
			}
		}
		if !hit {
			// Labels match ignoring case, so each is named once.
			if want := missing(c.Labels, nil); len(want) == 1 {
				return false, "doesn't have the label " + want[0]
			}
			return false, "has none of the labels " + list(missing(c.Labels, nil))
		}
	}
	switch c.CI {
	case Passing:
		if f.CI != Passing {
			return false, "CI isn't green yet"
		}
	case NotPassing:
		if f.CI == Passing {
			return false, "CI is green"
		}
	}
	switch c.Alerts {
	case NoAlerts:
		if f.Alerts != 0 {
			return false, "security alerts are open or couldn't be read"
		}
	case HasAlerts:
		if f.Alerts == 0 {
			return false, "no open security alerts"
		}
	}
	switch c.OpenedBy {
	case ByAgent:
		if !f.ByAgent {
			return false, "opened by a person"
		}
	case ByPerson:
		if f.ByAgent {
			return false, "opened by an agent"
		}
	}
	if c.OutsidePaths {
		if ok, why := f.outsidePaths(); !ok {
			return false, why
		}
	}
	return true, ""
}

// RiskyPaths is the risky-files list in force: the presets' Sensitive
// paths, every path a rule of p names in "touches" (RiskyMarker stands for
// Sensitive here, which is already listed), and the patterns found in the
// repository's own files (Found, WithFound).
func (p Policy) RiskyPaths() []string {
	pats := slices.Clone(Sensitive)
	for _, r := range p.Rules {
		for _, g := range r.When.Touches {
			if g != RiskyMarker {
				pats = append(pats, g)
			}
		}
	}
	return append(pats, p.Found...)
}

// Risky reports whether a pull request's files f touch a path of
// RiskyPaths or of the risky-files list given with f (Facts.RiskyFiles)
// (#82). When not every file could be listed, it is risky: the safe answer.
// Security alerts are apart (Facts.Alerts): they make a review strong, not
// the work.
func (p Policy) Risky(f Facts) bool {
	if f.Partial {
		return true
	}
	return touchesAny(append(p.RiskyPaths(), f.RiskyFiles...), f)
}

// RiskyFiles counts the files of files that are risky on their own: the
// ones for which Risky(Facts{Files: []string{file}}) is true. The patterns
// are read once for all files, so it is for long lists (a repository's
// tree).
func (p Policy) RiskyFiles(files []string) int {
	pats := p.RiskyPaths()
	for _, pat := range pats {
		if !readablePattern(pat) {
			return len(files) // touchesAny: the strictest
		}
	}
	set := make(match.Set, len(pats))
	for i, pat := range pats {
		set[i] = match.CompileFolder(fold(pat))
	}
	n := 0
	for _, f := range files {
		if set.Any(fold(f)) {
			n++
		}
	}
	return n
}

// WithRiskyFiles is p with RiskyMarker in every rule's "touches" list
// replaced by inForce, the risky-files list in force for p (Sensitive when
// inForce is empty). Rules without the marker keep their own patterns. p is
// not changed.
func (p Policy) WithRiskyFiles(inForce []string) Policy {
	if !p.hasMarker() {
		return p
	}
	rules := slices.Clone(p.Rules)
	for i := range rules {
		rules[i].When.Touches = withRisky(rules[i].When.Touches, inForce)
	}
	p.Rules = rules
	return p
}

// hasMarker reports whether a rule of p has RiskyMarker in "touches".
func (p Policy) hasMarker() bool {
	for _, r := range p.Rules {
		if slices.Contains(r.When.Touches, RiskyMarker) {
			return true
		}
	}
	return false
}

// RiskyList is a saved risky-files list as it is in force: Sensitive when it
// is empty, and Sensitive in place of a RiskyMarker in it, which a list that
// adds to Mergepace's own holds (#1770). Each pattern once (ignoring case).
func RiskyList(saved []string) []string {
	if len(saved) == 0 {
		return slices.Clone(Sensitive)
	}
	if !slices.Contains(saved, RiskyMarker) {
		return saved
	}
	own := slices.DeleteFunc(slices.Clone(saved), func(g string) bool { return g == RiskyMarker })
	return lacking(nil, append(slices.Clone(Sensitive), own...))
}

// withRisky is list with RiskyMarker replaced by inForce (RiskyList), each
// pattern once (ignoring case). A list without the marker is returned as it
// is.
func withRisky(list, inForce []string) []string {
	if !slices.Contains(list, RiskyMarker) {
		return list
	}
	inForce = RiskyList(inForce)
	var all []string
	for _, g := range list {
		if g == RiskyMarker {
			all = append(all, inForce...)
			continue
		}
		all = append(all, g)
	}
	return lacking(nil, all)
}

// WithReviewers is p with the trusted reviewer accounts in force (the
// "Trusted reviewer accounts" setting, docs/design/projects, "The
// settings") in Reviewers, when set says that setting has a value; an empty
// list then trusts no account. When it isn't set, the accounts saved with p
// keep working. p is not changed.
func (p Policy) WithReviewers(inForce []string, set bool) Policy {
	if set {
		p.Reviewers = slices.Clone(inForce)
	}
	return p
}

// touchesNames is a "touches" list as people read it: RiskyMarker is "a
// risky file".
func touchesNames(list []string) []string {
	if !slices.Contains(list, RiskyMarker) {
		return list
	}
	out := []string{"a risky file"}
	for _, g := range list {
		if g != RiskyMarker {
			out = append(out, g)
		}
	}
	return out
}

// anyFold matches paths without regard to case (Migrations/ is migrations/).
func anyFold(patterns []string, p string) bool {
	p = fold(p)
	for _, pat := range patterns {
		if match.Glob(fold(pat), p) {
			return true
		}
	}
	return false
}

// coversFold is anyFold with each folder's name read as the folder and
// everything in it, however it is typed (match.Covers). It matches more, so
// it is only for lists where more files is stricter.
func coversFold(patterns []string, p string) bool {
	p = fold(p)
	for _, pat := range patterns {
		if match.Covers(fold(pat), p) {
			return true
		}
	}
	return false
}

// fold is the one way the merge rules ignore case (paths, patterns, labels
// and reviewer names): each letter becomes one fixed letter of its case
// family, so fold(a) == fold(b) exactly when strings.EqualFold(a, b). "Σ",
// "σ" and "ς" fold alike; "İ" and "i" don't (folding no more than EqualFold
// does keeps matching from getting looser).
func fold(s string) string {
	// Plain ASCII, as nearly every path and pattern is, folds as
	// strings.ToLower does, which copies nothing when s is lower case.
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return strings.Map(foldRune, s)
		}
	}
	return strings.ToLower(s)
}

// foldRune is r's case family's lower-case letter when it has one (so ASCII
// folds as strings.ToLower does), else the family's smallest letter.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	l := unicode.ToLower(least)
	for f := unicode.SimpleFold(r); ; f = unicode.SimpleFold(f) {
		if f == l {
			return l
		}
		if f == r {
			return least
		}
	}
}
