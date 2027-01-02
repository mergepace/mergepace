package mergerule

import (
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"
)

// The three questions of the Rules screen (docs/design/ui/README.md, "Rules:
// three questions") and the lines they stand for. Answers and lines are the
// same rules: Lines turns answers into lines, ReadBack reads lines back into
// answers when they fit the questions.

// Answers to question 1: what agents may merge on their own once tests pass.
const (
	MergeNothing    = "nothing"
	MergeOnlyDocs   = "only_docs"  // only docs/** and well-known project files (DocsUnread), up to 300 lines
	MergeSmall      = "small"      // up to 300 lines and 15 files
	MergeEverything = "everything" // except risky files or open security alerts
)

// Line names the answers make. They are labels only: reading back ignores
// them.
const (
	LineTests  = "Tests not passing"
	LineRisky  = "Risky files"
	LineAlerts = "Security alert open"
	LineDocs   = "Docs"
	LineSmall  = "Small change"
	// LineOutside is the line the answers that let agents merge add right
	// after the risky-files and alert lines (docs/design/trust, section 3).
	LineOutside = "Outside its task's Paths"
)

// Answers are the answers to the three questions.
type Answers struct {
	// AgentsMerge is answer 1: MergeNothing, MergeOnlyDocs, MergeSmall or
	// MergeEverything.
	AgentsMerge string
	// Rest is answer 2, who approves everything else: a ReviewerAgent or a
	// People outcome (1 to 10). It isn't asked, and is ignored, when
	// AgentsMerge is MergeEverything; ReadBack leaves it empty then.
	Rest Outcome
	// Risky is answer 3, what changes to risky files (and pull requests with
	// a security alert open) need: a ReviewerAgent or a People outcome.
	Risky Outcome
	// RiskyFiles is the risky-files list ("Which files?"). The page checks
	// it isn't empty before saving; Lines uses it as it is. []string{
	// RiskyMarker} means the risky-files list in force (the presets write
	// it, and ReadBack reads it so); patterns of the repository's own are
	// kept as they are.
	RiskyFiles []string
}

// AnswerProblems says what is wrong with each answer, in the page's words
// (docs/design/ui/README.md, "Errors"). An empty field has no problem.
type AnswerProblems struct {
	AgentsMerge string // question 1
	Rest        string // question 2
	Risky       string // question 3
	RiskyFiles  string // "Which files?"
}

// Error lists the problems, in the order of the questions.
func (p *AnswerProblems) Error() string {
	var out []string
	for _, s := range []string{p.AgentsMerge, p.Rest, p.Risky, p.RiskyFiles} {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// Count is how many answers need fixing.
func (p *AnswerProblems) Count() int {
	n := 0
	for _, s := range []string{p.AgentsMerge, p.Rest, p.Risky, p.RiskyFiles} {
		if s != "" {
			n++
		}
	}
	return n
}

// Validate checks a before it is saved, so Lines only ever makes lines the
// questions can give: answer 1 is one of the four, answers 2 and 3 are a
// reviewer agent or 1 to 10 people (answer 2 isn't checked after
// "Everything", where it isn't asked), and the risky-files list isn't empty
// and has only patterns that can be saved and read. An empty list would make
// a "Risky files" line that matches every pull request. It returns nil or an
// *AnswerProblems.
func (a Answers) Validate() error {
	var p AnswerProblems
	if !oneOf(a.AgentsMerge, MergeNothing, MergeOnlyDocs, MergeSmall, MergeEverything) {
		p.AgentsMerge = "Choose what agents may merge on their own: Nothing, Only docs, Small changes or Everything."
	}
	if a.AgentsMerge != MergeEverything {
		p.Rest = answerProblem(a.Rest)
	}
	p.Risky = answerProblem(a.Risky)
	p.RiskyFiles = riskyFilesProblem(a.RiskyFiles)
	if p.Count() > 0 {
		return &p
	}
	return nil
}

// answerProblem says what is wrong with answer 2 or 3, if anything.
func answerProblem(o Outcome) string {
	switch {
	case answerable(o):
		return ""
	case o.Kind == People:
		return fmt.Sprintf("Choose a number from 1 to %d.", MaxPeople)
	}
	return "Choose \"A reviewer agent\" or \"People\"."
}

// riskyFilesProblem says what is wrong with the risky-files list, if
// anything.
func riskyFilesProblem(list []string) string {
	if len(list) == 0 {
		return "Add at least one file pattern, or choose \"Back to the default list\"."
	}
	if len(list) > MaxPatterns {
		return fmt.Sprintf("Keep to %d patterns or fewer (this list has %d). Remove some, or choose \"Back to the default list\".", MaxPatterns, len(list))
	}
	for _, g := range list {
		switch {
		case g == RiskyMarker:
			continue
		case strings.HasPrefix(g, "@"):
			return fmt.Sprintf("Patterns can't start with @: remove the @ from %q.", start(g))
		case g == "":
			return "Write a file pattern on each line, or remove the empty one."
		case patternList(g) != "":
			why := patternList(g)
			return strings.ToUpper(why[:1]) + why[1:]
		case len(g) > MaxPattern:
			return fmt.Sprintf("A pattern can be at most %d characters. Shorten the one starting %q.", MaxPattern, start(g))
		case badText(g):
			return fmt.Sprintf("Remove the hidden characters from the pattern starting %q.", start(g))
		}
		if !readablePattern(g) {
			return fmt.Sprintf("This pattern can't be read: %q. Check its [ ] brackets and \\ characters, or remove it.", g)
		}
	}
	return ""
}

// readablePattern reports whether Mergepace can read the file pattern g:
// each of its segments is a pattern path.Match accepts (no unclosed "[",
// no trailing "\\"). A pattern it can't read never matches, so it must be
// refused when rules are saved, never quietly skipped.
func readablePattern(g string) bool {
	for _, seg := range strings.Split(g, "/") {
		if _, err := path.Match(seg, ""); err != nil {
			return false
		}
	}
	return true
}

// start is the first 20 characters of s, then "…".
func start(s string) string {
	r := []rune(s)
	if len(r) > 20 {
		return string(r[:20]) + "…"
	}
	return s
}

// The fixed lines of the table.
func testsLine() Rule {
	return Rule{Name: LineTests, When: Cond{CI: NotPassing}, Then: Outcome{Kind: Never}}
}

func alertsCond() Cond { return Cond{Alerts: HasAlerts} }

// docsCond is the Docs line of "Only docs" (Careful): changes only under
// docs/** or to a well-known project file in any folder, 300 lines or
// fewer (#1997). Other Markdown (a policy, a prompt, a runbook) gets what
// "Anything else" asks.
func docsCond() Cond {
	return Cond{OnlyIn: append([]string{"docs/**"}, wellKnownDocs...), MaxLines: 300}
}

// wellKnownDocs are the project files that merge unread as docs in any
// folder, letter case aside (Match folds it).
var wellKnownDocs = []string{"**/README.md", "**/CHANGELOG.md", "**/CONTRIBUTING.md"}

// oldDocsCond is the Docs line as "Only docs" wrote it before #1997: every
// Markdown file anywhere. Saved rules may still hold it; it reads back as
// "Only docs" (isDocsCond), and Decide holds it to what docsCond lets
// through (notUnread), so such a repository gets the stricter line without
// doing anything.
func oldDocsCond() Cond { return Cond{OnlyIn: []string{"docs/**", "**/*.md"}, MaxLines: 300} }

// isDocsCond reports whether c is the Docs line of "Only docs", as written
// now or before #1997.
func isDocsCond(c Cond) bool { return sameCond(c, docsCond()) || sameCond(c, oldDocsCond()) }

// newDocsLine is p with each line saved before #1997 as the Docs line of
// "Only docs" (oldDocsCond, the agent merges it) written as it is now
// (docsCond); other lines are kept as they are. Only for comparing saved
// lines with new ones: a line the agent merges by that covers fewer files
// is never looser, as every other outcome is at least as strict.
func newDocsLine(p Policy) Policy {
	var rules []Rule
	for i, r := range p.Rules {
		if sameCond(r.When, oldDocsCond()) && r.Then.normalize() == (Outcome{Kind: AgentMerges}) {
			if rules == nil {
				rules = slices.Clone(p.Rules)
			}
			rules[i].When = docsCond()
		}
	}
	if rules != nil {
		p.Rules = rules
	}
	return p
}

// steersAgents are the files that steer agents wherever they are, under
// docs/ too: they never merge unread as docs (#1997). The agents'
// instruction files Mergepace knows by name are on the risky-files list
// (Sensitive); these are the folders and skills of a team's own agents.
var steersAgents = []string{"**/SKILL.md", "**/prompts/**", "**/skills/**", "**/agents/**"}

// DocsUnread says in one sentence what the Docs line of "Only docs" lets
// an agent merge unread, for pages and docs that describe it.
const DocsUnread = "Small changes under docs/ and to README, CHANGELOG and CONTRIBUTING files merge unread; prompts, skills and other agent files always get a look."

// notUnread is the first changed file of f that the Docs line must not let
// an agent merge unread, and why, in words ("" when there is none): a file
// that steers agents (steersAgents), or one that is neither under docs/**
// nor a well-known project file (what the line saved before #1997 let
// through).
func notUnread(f Facts) (file, why string) {
	for _, p := range f.touched() {
		switch {
		case coversFold(steersAgents, p):
			return p, p + " steers agents"
		case !anyFold(docsCond().OnlyIn, p):
			return p, p + " isn't under docs/ or a README, CHANGELOG or CONTRIBUTING file"
		}
	}
	return "", ""
}

func smallCond() Cond { return Cond{MaxLines: 300, MaxFiles: 15} }

func outsideCond() Cond { return Cond{OutsidePaths: true} }

// outsideThen is what the "Outside its task's Paths" line asks under
// "Anything else" def: never "agent merges", at least a reviewer agent
// (docs/design/trust, section 3), and never looser than def, so a pull
// request it catches gets no less than it would without the line.
func outsideThen(def Outcome) Outcome {
	if def.normalize() == (Outcome{Kind: AgentMerges}) {
		return Outcome{Kind: ReviewerAgent}
	}
	return def.normalize()
}

// Lines makes the rule lines for a, in the table's order: tests not
// passing, risky files, security alert open, then, when agents may merge
// something, "Outside its task's Paths" (what "Anything else" asks, or a
// reviewer agent after "Everything") and the Docs or Small change line for
// those answers, and "Anything else". The "Risky files" line
// touches a.RiskyFiles: RiskyMarker for the list in force, as the presets
// write it. The Reviewers list is left empty.
func (a Answers) Lines() Policy {
	risky := a.Risky.normalize()
	rules := []Rule{
		testsLine(),
		{Name: LineRisky, When: Cond{Touches: slices.Clone(a.RiskyFiles)}, Then: risky},
		{Name: LineAlerts, When: alertsCond(), Then: risky},
	}
	def := a.Rest.normalize()
	if a.AgentsMerge == MergeEverything {
		def = Outcome{Kind: AgentMerges}
	}
	if a.AgentsMerge != MergeNothing {
		rules = append(rules, Rule{Name: LineOutside, When: outsideCond(), Then: outsideThen(def)})
	}
	switch a.AgentsMerge {
	case MergeOnlyDocs:
		rules = append(rules, Rule{Name: LineDocs, When: docsCond(), Then: Outcome{Kind: AgentMerges}})
	case MergeSmall:
		rules = append(rules, Rule{Name: LineSmall, When: smallCond(), Then: Outcome{Kind: AgentMerges}})
	}
	return Policy{Rules: rules, Default: def}
}

// ReadBack reads p's lines back into answers ("Reading back", steps 1 to
// 4). It returns the answers, the indexes in p.Rules of the lines that
// change nothing (their outcome is the same as "Anything else"), and
// whether the lines fit the questions at all; false means "your own
// rules", and the answers are then empty. A "Risky files" line touching
// RiskyMarker reads back as RiskyFiles []string{RiskyMarker}: the list in
// force. The "Outside its task's Paths" line (Lines) may be there or not:
// lines saved before it was added read back as the same answers.
func ReadBack(p Policy) (Answers, []int, bool) {
	a, same, _, ok := readBack(p)
	return a, same, ok
}

// readBack is ReadBack, also giving the index in p.Rules of the Docs or
// Small change line (-1 when there is none).
func readBack(p Policy) (Answers, []int, int, bool) {
	// Step 1: names and the Reviewers list are ignored (never read here).
	// Step 2: lines 1 to 3 are exactly the table's.
	r := p.Rules
	if len(r) < 3 {
		return Answers{}, nil, -1, false
	}
	if !sameCond(r[0].When, testsLine().When) || r[0].Then.normalize() != (Outcome{Kind: Never}) {
		return Answers{}, nil, -1, false
	}
	touches := r[1].When
	touches.Touches = nil
	if len(r[1].When.Touches) == 0 || !sameCond(touches, Cond{}) || !answerable(r[1].Then) {
		return Answers{}, nil, -1, false
	}
	risky := r[1].Then.normalize()
	if !sameCond(r[2].When, alertsCond()) || r[2].Then.normalize() != risky {
		return Answers{}, nil, -1, false
	}
	a := Answers{Risky: risky, RiskyFiles: slices.Clone(r[1].When.Touches)}
	// Step 3: "Anything else", with the "Outside its task's Paths" line
	// (when there) and the Docs or Small change line.
	def := p.Default.normalize()
	outside := len(r) > 3 && sameCond(r[3].When, outsideCond()) && r[3].Then.normalize() == outsideThen(def)
	rest, agentLine := 3, -1
	switch {
	case def == (Outcome{Kind: AgentMerges}):
		a.AgentsMerge = MergeEverything
		if outside {
			rest = 4
		}
	case answerable(def):
		a.Rest = def
		a.AgentsMerge = MergeNothing
		at := 3
		if outside {
			at = 4
		}
		if len(r) > at && r[at].Then.normalize() == (Outcome{Kind: AgentMerges}) {
			switch {
			case isDocsCond(r[at].When):
				a.AgentsMerge, rest, agentLine = MergeOnlyDocs, at+1, at
			case sameCond(r[at].When, smallCond()):
				a.AgentsMerge, rest, agentLine = MergeSmall, at+1, at
			}
		}
	default:
		return Answers{}, nil, -1, false // "Nobody merges it", or an outcome the questions can't give
	}
	// Step 4: every other line gives the same as "Anything else", so it
	// changes no decision.
	var same []int
	for i := rest; i < len(r); i++ {
		if r[i].Then.normalize() != def {
			return Answers{}, nil, -1, false
		}
		same = append(same, i)
	}
	return a, same, agentLine, true
}

// answerable reports whether o is an answer questions 2 and 3 can give: a
// reviewer agent, or 1 to 10 people. A reviewer-agent outcome asking for
// more than 1 reviewer agent doesn't fit: the questions only offer "A
// reviewer agent", so such lines are "your own rules".
//
// It reads o.People, not PeopleNeeded, on purpose: a People outcome with
// no number isn't an answer the questions give, so it must not count as one.
func answerable(o Outcome) bool {
	o = o.normalize()
	switch o.Kind {
	case ReviewerAgent:
		return o.People == 0 && o.Reviewers == 0
	case People:
		return o.People >= 1 && o.People <= MaxPeople && o.Reviewers == 0
	}
	return false
}

// sameCond reports whether a and b are exactly the same condition: every
// field equal, with pattern and label lists compared as sets ignoring case
// and order. Fields are compared generically, so a field added to Cond later
// counts too.
func sameCond(a, b Cond) bool {
	return reflect.DeepEqual(setsOf(a), setsOf(b))
}

// setsOf writes c's lists as sorted sets, case folded as Match folds them
// (nil when empty).
func setsOf(c Cond) Cond {
	c.Touches, c.OnlyIn, c.Labels = asSet(c.Touches), asSet(c.OnlyIn), asSet(c.Labels)
	return c
}

func asSet(list []string) []string {
	var out []string
	for _, s := range list {
		out = append(out, fold(s))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// minCopied is how many patterns of the default risky-files list
// (Sensitive) a "touches" list must name to read as a copy of that list:
// as many as the first default list had (oldSensitive), far more than a
// line written by hand names.
var minCopied = len(oldSensitive)

// RiskyCopy reports whether a "touches" list is a copy of the default
// risky-files list (Sensitive), saved before Customize kept RiskyMarker,
// rather than the list itself, and which of today's default patterns it
// lacks: those added to the list since it was copied, or removed from the
// copy by hand (nothing tells them apart). ok is false for a list with
// RiskyMarker, for one naming fewer than minCopied default patterns (not a
// copy) and for a copy that lacks none.
func RiskyCopy(list []string) (missing []string, ok bool) {
	if slices.Contains(list, RiskyMarker) {
		return nil, false
	}
	if named := len(Sensitive) - len(lacking(list, Sensitive)); named < minCopied {
		return nil, false
	}
	missing = lacking(list, Sensitive)
	return missing, len(missing) > 0
}

// FollowRisky is a "touches" list switched to follow the risky-files list
// in force as it grows: RiskyMarker first, then every pattern the list
// already had, each once. Keeping them means the switch only ever adds
// patterns, even where the list in force isn't the default one. A list
// with the marker is returned as it is.
func FollowRisky(list []string) []string {
	if slices.Contains(list, RiskyMarker) {
		return list
	}
	return append([]string{RiskyMarker}, lacking(nil, list)...)
}
