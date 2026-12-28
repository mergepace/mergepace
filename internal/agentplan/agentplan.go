// Package agentplan works out which agents a repository needs right now and
// compares that with what is connected (docs/design/launch/README.md, "The
// agents you need, set up in one step", part 1).
//
// A line counts the agents working now against those the work needs, and
// lists the launchers apart: one launcher starts as many runs as the limits
// allow, so fewer launchers than agents needed is no gap (#3364). A line
// misses something only when the work needs a tier that no launcher of the
// role can start (none of that tier or stronger, or all held): the one case
// where adding a launcher helps.
//
// Plan is a pure function of the Facts it is given: plain code, no AI calls
// and no reads. The caller gathers the facts from what Mergepace already
// keeps (the cached task list, open pull requests and merge decisions, the
// live waits and the launchers). Gaps are shown, never blocking: nothing
// here refuses work. Numbers only: no names of models or vendors.
//
// Tracker keeps, per repository, when each role's gap was first seen, so a
// Setup row shows only once a gap has lasted GapFor (no flapping).
package agentplan

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// Roles.
const (
	RoleBuilder  = "builder"
	RoleReviewer = "reviewer"
)

// Tiers, weakest first (the same names as route.TaskTier's).
const (
	TierLight    = "light"
	TierStandard = "standard"
	TierStrong   = "strong"
)

// tiers is every tier, strongest first, the order they are named in.
var tiers = []string{TierStrong, TierStandard, TierLight}

// rank orders tiers: work starts on an agent of its tier or a stronger one.
// An unknown or empty tier counts as standard.
func rank(t string) int {
	switch t {
	case TierLight:
		return 0
	case TierStrong:
		return 2
	}
	return 1
}

func norm(t string) string { return tiers[2-rank(t)] }

// MaxReviewers is the most reviewers a plan asks for.
const MaxReviewers = 2

// manyWaiting is how many pull requests may wait before a second reviewer
// is asked for.
const manyWaiting = 5

// Facts is what a plan is made from.
type Facts struct {
	// PaceTarget is how many agents may work now (pace.Decision.Agents).
	PaceTarget int
	// FreeTasks is how many tasks next_task could hand out now.
	FreeTasks int
	// FreeTiers are the tiers of free tasks (route.TaskTier), in the order
	// agents get them. It may list fewer than FreeTasks (the task list
	// shown is capped); the rest take their tiers from FreeByTier, else
	// count as standard.
	FreeTiers []string
	// FreeByTier counts all free tasks by tier. Optional: it fills the
	// tasks FreeTiers doesn't list, strongest first.
	FreeByTier map[string]int
	// RulesAskReviewer is true when any of the merge rules asks a reviewer
	// agent to approve. Without it, no reviewer is needed.
	RulesAskReviewer bool
	// Waiting are the pull requests waiting for a reviewer agent.
	Waiting []Review
	// SecondReviewer are the pull requests (their numbers) whose merge
	// rule asks for 2 or more reviewer agents, already approved by a
	// reviewer Mergepace started: another start would count as the same
	// reviewer (#1484), so Mergepace starts none for them and they aren't
	// in Waiting. They need a reviewer under another name, or a person
	// (#2881). They change no count: the plan only says so.
	SecondReviewer []int
	// AccountsShort is true when a merge rule needs 2 or more reviewer
	// agents while only Mergepace's own starts can approve (the same check
	// as Rules › What's on now, reviewersShort). It makes the reviewers'
	// line miss one before any pull request waits (#5511).
	AccountsShort bool
	// FileWaits are the tasks that wait for nothing but files a claim or
	// pull request holds, most tasks first (route.Queue.FileWaits). They
	// change no count: when no task is free, the builders' line says what
	// they wait for rather than "nothing to build".
	FileWaits []FileWait
	// Agents are what is connected: one per live wait (its key) or working
	// launcher. They say which tiers can be started, not how many runs.
	Agents []Agent
	// PullWork is how many agent pull requests wait for a builder that
	// isn't new work: tests pass and only the agent checks are missing
	// (#6458). Each needs one builder whatever the free tasks, so they
	// count apart from PaceTarget and FreeTasks.
	PullWork int
	// Running are the agents working now (claims and the runs Mergepace
	// started that still run), counted under Have. Only those whose launcher
	// can still start more (Running.Starts) cover their tier.
	Running []Running
}

// Running is one agent working now.
type Running struct {
	Role string
	// Tier is the tier of the launcher that started it; empty or unknown
	// counts as standard.
	Tier string
	// Starts is true when the launcher that started it can start more of
	// its tier now though it isn't under Agents: a waiting worker busy
	// with this run (so not waiting), neither paused nor broken. A run of
	// a paused or broken launcher, or of an agent connected by hand,
	// covers no tier: once it ends, nothing starts another.
	Starts bool
}

// FileWait is some tasks that wait only for files held by one claim or pull
// request.
type FileWait struct {
	// Holder is what holds the files ("#319").
	Holder string
	// Entry is the holder's Paths entry that clashes.
	Entry string
	// Tasks is how many tasks wait only for it.
	Tasks int
}

// Text is "8 tasks wait for files held by #319 (docs/x/*-319-*.md)".
func (w FileWait) Text() string {
	what := "tasks wait"
	if w.Tasks == 1 {
		what = "task waits"
	}
	return fmt.Sprintf("%d %s for files held by %s (%s)", w.Tasks, what, w.Holder, w.Entry)
}

// fileWaitText is the builders' line for tasks that all wait for files:
// the most-waiting holder's text, with how many tasks wait in all when
// other holders hold some too. "" for none.
func fileWaitText(ws []FileWait) string {
	if len(ws) == 0 {
		return ""
	}
	total := 0
	for _, w := range ws {
		total += w.Tasks
	}
	if total == ws[0].Tasks {
		return ws[0].Text()
	}
	return fmt.Sprintf("%d tasks wait for files; most (%d) for files held by %s (%s)", total, ws[0].Tasks, ws[0].Holder, ws[0].Entry)
}

// Review is a pull request waiting for a reviewer agent.
type Review struct {
	// Reviewers is how many reviewer agents its merge rule asks for.
	Reviewers int
	// Strong is true when its review needs a strong agent (risky files or
	// security alerts).
	Strong bool
}

// Agent is one connected agent: a waiting key or a working launcher. It
// counts once, whatever number of tiers it serves.
type Agent struct {
	Role string
	// Tiers are the tiers it serves; empty means standard.
	Tiers []string
	// Held is true when Mergepace starts no agent of Role through it now,
	// though it is neither paused nor broken: a reviewer launcher whose
	// runs sign in as the builders' account, so their approvals can't
	// count (dispatch.Runner.ReviewersCantApprove, #2016). It starts
	// nothing, so it is no launcher under Launchers and covers no tier:
	// the gap shows next to the hold.
	Held bool
	// Failing is true when Mergepace holds the launcher back for a failed
	// start or a 429 and tries it again when its wait ends
	// (dispatch.BackoffOf, #5001). Like Held it starts nothing now and
	// covers no tier, but the gap says it is failing, not that none is
	// connected.
	Failing bool
	// Paused is true for a launcher someone paused: like Held it starts
	// nothing and covers no tier, but the gap says that it is paused and to
	// press Resume, never that none is connected.
	Paused bool
}

// top is the strongest tier a serves.
func (a Agent) top() int {
	r := -1
	for _, t := range a.Tiers {
		r = max(r, rank(t))
	}
	if r < 0 {
		return rank(TierStandard)
	}
	return r
}

// Plan is what a repository needs, what is connected, and the gap.
type Plan struct {
	Builders  Line `json:"builders"`
	Reviewers Line `json:"reviewers"`
	// Gap is true when either line misses an agent.
	Gap bool `json:"gap"`
	// Text is "Everything it needs is connected." without a gap or a pull
	// request waiting for a second reviewer, else the lines that miss
	// something or name such a pull request, joined (SetText).
	Text string `json:"text"`
	// SecondReviewer is Facts.SecondReviewer, sorted: the pull requests
	// the reviewers' line says need a second reviewer.
	SecondReviewer []int `json:"-"`
	// fileWait is the builders' line's reason while no task is free but
	// some wait for files (fileWaitText); "" otherwise.
	fileWait string
}

// Line is one role's need, the agents working now, the launchers and what
// is missing. Tier counts name only the tiers that occur.
type Line struct {
	Role      string         `json:"role"`
	Need      int            `json:"need"`
	NeedTiers map[string]int `json:"need_tiers,omitempty"`
	// Have is how many agents of the role work now, HaveTiers by the tier
	// of the launcher that started each.
	Have      int            `json:"have"`
	HaveTiers map[string]int `json:"have_tiers,omitempty"`
	// Launchers is how many launchers (and waiting workers) can start the
	// role now, LauncherTiers by the strongest tier each serves.
	Launchers     int            `json:"launchers"`
	LauncherTiers map[string]int `json:"launcher_tiers,omitempty"`
	// Missing is how many of the agents needed no launcher can start (none
	// of their tier or stronger), MissingTiers by tier.
	Missing      int            `json:"missing"`
	MissingTiers map[string]int `json:"missing_tiers,omitempty"`
	// Text is the line people read, e.g.
	// "Builders: 6 working (5 strong) of 7 needed (3 strong) · 3 launchers".
	Text string `json:"text"`
	// heldCover is true when a held launcher would start what is missing.
	heldCover bool
	// failCover is true when a launcher held for failing would start what
	// is missing.
	failCover bool
	// pausedCover is how many paused launchers would start what is missing,
	// pausedMissing how much of it: with nothing else missing, a Resume is
	// all it takes.
	pausedCover, pausedMissing int
	// advice is what Text ends with while the line misses something
	// (addText, after ". "); Add puts more before it.
	advice string
}

// Add adds part to l's Text, before what it says to add, if anything:
// "Builders: 1 working of 2 needed · 1 held for the code host's limits: … . No
// strong builder launcher: add one on the Agents tab".
func (l *Line) Add(part string) {
	base := strings.TrimSuffix(l.Text, l.advice)
	l.Text = base + " · " + part + l.advice
}

// Lines is the plan's lines, builders first.
func (p Plan) Lines() []Line { return []Line{p.Builders, p.Reviewers} }

// Make works out the plan from f.
func Make(f Facts) Plan {
	var p Plan
	p.Builders = line(RoleBuilder, builderNeed(f), f.Agents, f.Running)
	p.Reviewers = line(RoleReviewer, reviewerNeed(f), f.Agents, f.Running)
	p.Builders.setText("Builders", builderIdle(f))
	if f.PullWork > 0 {
		// Not "nothing to build": a green pull request waits for a
		// builder to report its checks (#6458).
		p.Builders.Add(PullWorkText(f.PullWork))
	}
	if f.FreeTasks <= 0 {
		p.fileWait = fileWaitText(f.FileWaits)
	}
	if f.RulesAskReviewer && len(f.SecondReviewer) > 0 {
		p.SecondReviewer = slices.Sorted(slices.Values(f.SecondReviewer))
		p.SecondReviewer = slices.Compact(p.SecondReviewer)
	}
	second := SecondReviewerText(p.SecondReviewer)
	if second == "" && f.RulesAskReviewer && f.AccountsShort {
		second = AccountsShortText
	}
	idle := reviewerIdle(f)
	if second != "" && p.Reviewers.Need == 0 {
		// Nothing waits that a start can review, but a pull request
		// still waits for a reviewer: never "nothing waits".
		idle = second
	}
	p.Reviewers.setText("Reviewers", idle)
	if second != "" && p.Reviewers.Need > 0 {
		p.Reviewers.Add(second)
	}
	if second != "" && p.Reviewers.Missing == 0 {
		// A pull request waits for a reviewer no launcher here can be: the
		// gap is one reviewer, even when nothing else waits (#3070). The
		// text is already set and says what to do.
		p.Reviewers.Missing, p.Reviewers.MissingTiers = 1, map[string]int{"standard": 1}
	}
	p.Gap = p.Builders.Missing > 0 || p.Reviewers.Missing > 0
	p.SetText()
	return p
}

// SetText sets p.Text from its lines: the lines that miss an agent, and the
// reviewers' line while it names a pull request waiting for a second
// reviewer, and the builders' line while tasks wait only for files, joined; "Everything it needs is connected." when there are
// none. Call it again after changing a line's Text.
func (p *Plan) SetText() {
	var lines []string
	for _, l := range p.Lines() {
		if l.Missing > 0 || (l.Role == RoleReviewer && len(p.SecondReviewer) > 0) || (l.Role == RoleBuilder && p.fileWait != "") {
			lines = append(lines, l.Text)
		}
	}
	if len(lines) == 0 {
		p.Text = "Everything it needs is connected."
		return
	}
	p.Text = strings.Join(lines, ". ") + "."
}

// PullWorkText is the builders' line's part for n pull requests that wait
// only for a builder to report their checks (Facts.PullWork).
func PullWorkText(n int) string {
	if n == 1 {
		return "1 pull request waits for a builder to report its checks"
	}
	return fmt.Sprintf("%d pull requests wait for a builder to report their checks", n)
}

// AccountsShortText is the reviewers' line's reason while a rule needs 2
// reviewer agents and only one account can approve, with no pull request
// waiting yet (Facts.AccountsShort).
const AccountsShortText = "a rule needs 2 reviewer agents · 1 account can approve. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent"

// maxNamed is the most pull requests SecondReviewerText names; the rest
// are counted.
const maxNamed = 3

// SecondReviewerText is what to do about prs, pull requests waiting for a
// second reviewer Mergepace can't start (Facts.SecondReviewer), in one
// line: "PR #12 needs a second reviewer: need 2 for risky files · have 1
// account. Pick another account for a reviewer on the Agents tab, or lower the
// rule to 1 reviewer agent". "" when prs is empty.
func SecondReviewerText(prs []int) string {
	switch len(prs) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("PR #%d needs a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent", prs[0])
	}
	var names []string
	for _, n := range prs[:min(len(prs), maxNamed)] {
		names = append(names, fmt.Sprintf("#%d", n))
	}
	return "PRs " + wording.AndMore(names, len(prs)-len(names)) + " need a second reviewer: need 2 for risky files · have 1 account. Pick another account for a reviewer on the Agents tab, or lower the rule to 1 reviewer agent"
}

// builderNeed is the tier of each builder needed: the pace target capped by
// the free tasks, of the tiers of the tasks agents get first, with at
// least one serving the strongest tier present (work only starts upward).
func builderNeed(f Facts) []string {
	need := newWorkNeed(f)
	for range max(f.PullWork, 0) {
		need = append(need, TierStandard) // a checks builder: the task's tier isn't known here
	}
	return need
}

// newWorkNeed is builderNeed for the free tasks alone.
func newWorkNeed(f Facts) []string {
	n := min(f.PaceTarget, f.FreeTasks)
	if n <= 0 {
		return nil
	}
	need := make([]string, n)
	top := -1
	freeTiers := slices.Clone(f.FreeTiers)
	if len(freeTiers) < n {
		left := maps.Clone(f.FreeByTier)
		for _, t := range freeTiers {
			if left[norm(t)] > 0 {
				left[norm(t)]--
			}
		}
		for _, t := range tiers {
			for ; left[t] > 0 && len(freeTiers) < n; left[t]-- {
				freeTiers = append(freeTiers, t)
			}
		}
	}
	for i, t := range freeTiers {
		if i < n {
			need[i] = norm(t)
		}
		top = max(top, rank(t))
	}
	for i := len(freeTiers); i < n; i++ {
		need[i] = TierStandard
	}
	if top >= 0 && !slices.ContainsFunc(need, func(t string) bool { return rank(t) == top }) {
		// Replace the weakest with the strongest present.
		weakest := 0
		for i, t := range need {
			if rank(t) < rank(need[weakest]) {
				weakest = i
			}
		}
		need[weakest] = tiers[2-top]
	}
	return need
}

func builderIdle(f Facts) string {
	if f.FreeTasks <= 0 {
		if w := fileWaitText(f.FileWaits); w != "" {
			return w
		}
		return "nothing to build right now"
	}
	return "the pace allows no agents right now"
}

// reviewerNeed is the tier of each reviewer needed: none when the merge
// rules never ask a reviewer agent or nothing waits; one while anything
// waits; two when more than five wait or a waiting pull request's rule asks
// two. Strong when any waiting pull request needs a strong review (all of
// them when that pull request needs two).
func reviewerNeed(f Facts) []string {
	if !f.RulesAskReviewer || len(f.Waiting) == 0 {
		return nil
	}
	n, strong := 1, 0
	if len(f.Waiting) > manyWaiting {
		n = MaxReviewers
	}
	for _, w := range f.Waiting {
		if w.Reviewers >= 2 {
			n = MaxReviewers
		}
	}
	for _, w := range f.Waiting {
		if w.Strong {
			strong = max(strong, 1)
			if w.Reviewers >= 2 {
				strong = n
			}
		}
	}
	need := make([]string, n)
	for i := range need {
		need[i] = TierStandard
		if i < strong {
			need[i] = TierStrong
		}
	}
	return need
}

func reviewerIdle(f Facts) string {
	if !f.RulesAskReviewer {
		return "the merge rules never ask a reviewer agent"
	}
	return "nothing waits for a review right now"
}

// line counts role's agents working now and its launchers, and finds the
// needed agents that no launcher can start: a launcher serving a tier (or
// a stronger one) starts as many runs as the limits allow, so it covers
// every need of that tier or weaker. A role's running agent whose launcher
// can still start more (Running.Starts) covers its tier too: a waiting
// worker busy with a run isn't waiting, yet its tier can be started.
func line(role string, need []string, agents []Agent, running []Running) Line {
	l := Line{Role: role, Need: len(need), NeedTiers: counts(need)}
	top, heldTop, failTop := -1, -1, -1
	var launchers []string
	var pausedTops []int
	for _, a := range agents {
		if a.Role != role {
			continue
		}
		if a.Paused {
			pausedTops = append(pausedTops, a.top())
			continue
		}
		if a.Failing {
			failTop = max(failTop, a.top())
			continue
		}
		if a.Held {
			heldTop = max(heldTop, a.top())
			continue
		}
		top = max(top, a.top())
		launchers = append(launchers, tiers[2-a.top()])
	}
	l.Launchers, l.LauncherTiers = len(launchers), counts(launchers)
	var have []string
	for _, r := range running {
		if r.Role != role {
			continue
		}
		if r.Starts {
			top = max(top, rank(r.Tier))
		}
		have = append(have, norm(r.Tier))
	}
	l.Have, l.HaveTiers = len(have), counts(have)
	var missing []string
	weakest := rank(TierStrong)
	for _, t := range need {
		if rank(t) > top {
			missing = append(missing, norm(t))
			l.heldCover = l.heldCover || heldTop >= rank(t)
			l.failCover = l.failCover || failTop >= rank(t)
			weakest = min(weakest, rank(t))
			if slices.ContainsFunc(pausedTops, func(p int) bool { return p >= rank(t) }) {
				l.pausedMissing++
			}
		}
	}
	l.Missing, l.MissingTiers = len(missing), counts(missing)
	for _, p := range pausedTops {
		if p >= weakest {
			l.pausedCover++
		}
	}
	return l
}

func counts(ts []string) map[string]int {
	if len(ts) == 0 {
		return nil
	}
	m := map[string]int{}
	for _, t := range ts {
		m[norm(t)]++
	}
	return m
}

// setText sets l's Text: text, and, while l misses something, what to add
// (". No strong builder launcher: add one on the Agents tab").
func (l *Line) setText(title, idle string) {
	l.advice = ""
	if l.Missing > 0 {
		l.advice = ". " + l.addText()
	}
	l.Text = text(title, *l, idle) + l.advice
}

// text is "Builders: 6 working (5 strong) of 7 needed (3 strong) · 3
// launchers", or, needing none, "Builders: nothing to build right now" (with
// who works and the launchers, if any).
func text(title string, l Line, idle string) string {
	var parts []string
	if l.Need == 0 {
		parts = append(parts, idle)
		if l.Have > 0 {
			parts = append(parts, withTiers(l.Have, "working", l.HaveTiers))
		}
	} else {
		parts = append(parts, withTiers(l.Have, "working", l.HaveTiers)+" of "+withTiers(l.Need, "needed", l.NeedTiers))
	}
	if l.Launchers > 0 {
		parts = append(parts, wording.Count(l.Launchers, "launcher", "launchers"))
	}
	return title + ": " + strings.Join(parts, " · ")
}

// withTiers is "6 working (5 strong)": n and word, with the tiers other than
// standard, if any.
func withTiers(n int, word string, by map[string]int) string {
	var parts []string
	for _, t := range tiers {
		if t != TierStandard && by[t] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", by[t], t))
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %s (%s)", n, word, strings.Join(parts, ", "))
}

// missingLauncher is "strong builder launcher": the launcher that would
// start every agent l misses, of the strongest tier missing (a launcher
// starts its tier and weaker).
func (l Line) missingLauncher() string {
	top := -1
	for t := range l.MissingTiers {
		top = max(top, rank(t))
	}
	what := l.Role + " launcher"
	// Standard is named only beside a weaker launcher ("No standard
	// builder launcher" next to a light one); alone, any launcher does.
	if top >= 0 && (top != rank(TierStandard) || l.Launchers > 0 || l.heldCover || l.failCover) {
		what = tiers[2-top] + " " + what
	}
	return what
}

// addText is what to do about l's gap: "No strong builder launcher: add one
// on the Agents tab", or, when only a held launcher (its approvals can't
// count) would start it, "No strong reviewer launcher whose approvals count:
// add one on the Agents tab".
func (l Line) addText() string {
	what := l.missingLauncher()
	if l.failCover && !l.heldCover {
		return "No " + what + " is working: Mergepace tries the failing one again soon, or press Test on it on the Agents tab"
	}
	if l.onlyPaused() {
		return "No " + what + " is running: " + l.pausedText() + ". Press Resume on the Agents tab"
	}
	if l.heldCover {
		what += " whose approvals count"
	}
	return "No " + what + ": add one on the Agents tab"
}

// onlyPaused reports whether a Resume is all l's gap takes.
func (l Line) onlyPaused() bool {
	return l.Missing > 0 && l.pausedMissing == l.Missing && !l.heldCover && !l.failCover
}

func (l Line) pausedText() string {
	if l.pausedCover == 1 {
		return "the one connected is paused"
	}
	return "the " + strconv.Itoa(l.pausedCover) + " connected are paused"
}

// OnlyPaused reports whether everything the gaps of roles miss is there, but
// paused.
func (p Plan) OnlyPaused(roles ...string) bool {
	gap := false
	for _, l := range p.Lines() {
		if l.Missing == 0 || !slices.Contains(roles, l.Role) {
			continue
		}
		if !l.onlyPaused() {
			return false
		}
		gap = true
	}
	return gap
}

// Sentence says what the roles' gaps miss, for the Setup row: "Agents: the
// repository needs a strong reviewer and none is connected". Roles not
// missing anything are left out; "" when none is.
func (p Plan) Sentence(roles ...string) string {
	var parts []string
	for _, l := range p.Lines() {
		if l.Missing == 0 || !slices.Contains(roles, l.Role) {
			continue
		}
		parts = append(parts, l.missingText())
	}
	if len(parts) == 0 {
		return ""
	}
	return "Agents: the repository needs " + strings.Join(parts, ", and ")
}

// missingText is "a strong reviewer and none is connected" (no launcher of
// the role at all), or "a strong builder launcher: 2 builder launchers are
// connected".
func (l Line) missingText() string {
	what := "a " + l.missingLauncher()
	if l.onlyPaused() {
		return strings.TrimSuffix(what, " launcher") + ", and " + l.pausedText()
	}
	if l.heldCover {
		what += " whose approvals count"
	}
	if l.failCover && !l.heldCover && l.Launchers == 0 {
		return what + " that works: the one connected is failing"
	}
	if l.Launchers == 0 {
		if l.heldCover {
			return what
		}
		return "a " + strings.TrimSuffix(l.missingLauncher(), " launcher") + " and none is connected"
	}
	verb := "is"
	if l.Launchers > 1 {
		verb = "are"
	}
	return fmt.Sprintf("%s: %d %s %s %s connected", what, l.Launchers, l.Role, wording.Plural(l.Launchers, "launcher", "launchers"), verb)
}

// GapFor is how long a role's gap must last before the Setup row shows it.
const GapFor = 30 * time.Minute

// staleAfter is how long a repository's last plan is trusted without a new
// one: older, it shows nothing, and the next plan counts its gaps from then.
const staleAfter = time.Hour

// DefaultMaxRepos is how many repositories a Tracker keeps by default.
const DefaultMaxRepos = 10000

// Tracker remembers, per repository, the last plan and since when each
// role's gap has been seen in every plan noted since. It is safe for
// concurrent use. It lives in memory: after a restart, a gap counts from
// the first plan noted then, so the Setup row may show later, never sooner.
type Tracker struct {
	// Max is how many repositories are kept; 0 means DefaultMaxRepos. When
	// full, the repository noted longest ago is dropped.
	Max int

	mu    sync.Mutex
	repos map[string]*seen
}

type seen struct {
	plan  Plan
	at    time.Time            // when plan was noted
	since map[string]time.Time // role → since when its gap is seen
}

// Note records repo's plan made at now.
func (t *Tracker) Note(repo string, p Plan, now time.Time) {
	key := strings.ToLower(repo)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.repos == nil {
		t.repos = map[string]*seen{}
	}
	s := t.repos[key]
	if s == nil {
		if len(t.repos) >= cmp.Or(t.Max, DefaultMaxRepos) {
			t.evictLocked()
		}
		s = &seen{since: map[string]time.Time{}}
		t.repos[key] = s
	} else if now.Sub(s.at) > staleAfter {
		clear(s.since)
	}
	s.plan, s.at = p, now
	for _, l := range p.Lines() {
		if l.Missing == 0 {
			delete(s.since, l.Role)
		} else if _, ok := s.since[l.Role]; !ok {
			s.since[l.Role] = now
		}
	}
}

// evictLocked drops the repository noted longest ago (t.mu held).
func (t *Tracker) evictLocked() {
	var oldest string
	var at time.Time
	for k, s := range t.repos {
		if oldest == "" || s.at.Before(at) {
			oldest, at = k, s.at
		}
	}
	delete(t.repos, oldest)
}

// Lasting is repo's last plan and the roles whose gap has lasted GapFor by
// now, strongest need first (builders, then reviewers). ok is false when no
// fresh plan is known.
func (t *Tracker) Lasting(repo string, now time.Time) (p Plan, roles []string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.repos[strings.ToLower(repo)]
	if s == nil || now.Sub(s.at) > staleAfter {
		return Plan{}, nil, false
	}
	for _, l := range s.plan.Lines() {
		if since, gap := s.since[l.Role]; gap && now.Sub(since) >= GapFor {
			roles = append(roles, l.Role)
		}
	}
	return s.plan, roles, true
}
