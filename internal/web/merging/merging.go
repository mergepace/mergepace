// Package merging works out what the Merging page shows from saved facts:
// what each row says beside its feature's name, which folders have a rule of
// their own, what one of its switches writes, and where an old link to Rules
// leads now (docs/design/lean/README.md, "Pages"). It holds no HTML and no
// server, and decides no merge: internal/mergerule does, and today's
// handlers save.
package merging

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Question is the page's one question.
const Question = "How careful is Mergepace before it merges, and what happens when something breaks?"

// Facts are what the rows say beside a feature's own value.
type Facts struct {
	// Policy are the merge rules in force; Known is false while they can't
	// be read, and the rows keep their features' own lines then.
	Policy mergerule.Policy
	Known  bool
	// LevelLine is the line of the picked answer of How careful, "" for
	// rules of the repository's own.
	LevelLine string
	// Merges is whether Mergepace presses the button itself: false when the
	// repository, or this server, has it off.
	Merges bool
	// Unused is how many folders of "Needs no tests" do nothing now.
	Unused int
	// Updates: Mergepace brings a change that fell behind up to date itself.
	Updates bool
	// Risky is how many files the risky list matches, AtLeast when not every
	// file was looked at; 0 while the files weren't read.
	Risky   int
	AtLeast bool
	// Train is how many changes are tested together at most, 0 for none.
	Train int
	// Enforce is what the code host says about the required check.
	Enforce Enforce
	// OnMain, OnPulls: tests that fail at random run again there.
	OnMain, OnPulls bool
	// RerunWaits: the code host refused the last run again on main.
	RerunWaits bool
	// TrainPause is why changes aren't tested together just now, "" when
	// they are.
	TrainPause string
	// Short says, for the row of a feature, why a rule of it can't be met or
	// read now (Lines).
	Short map[string]string
	// AskWho: a rule needs a person, and who can approve isn't kept yet.
	AskWho bool
	// OnTasks: each such test becomes a task.
	OnTasks bool
}

// Enforce is whether the code host refuses a merge the rules don't allow.
type Enforce struct {
	Value, Tone, Line string
	// Refused: the code host doesn't take the check at all, so requiring it
	// would hold every merge.
	Refused bool
}

// CheckRefused is Enforce while host refuses Mergepace's check.
func CheckRefused(host string) Enforce {
	return Enforce{Value: "Needs fixing", Tone: ui.ToneWarn, Refused: true,
		Line: host + " refuses Mergepace's check here. In the app's settings on " + host + ", give it Checks: Read and write, then accept the new permission on the installation."}
}

// Line is one rule in force, for Short.
type Line struct {
	Name string // its own name, "" for none
	// CantMeet: nobody here can give what it asks. Unreadable: it holds a
	// pattern that can't be read, so nothing it decides merges.
	CantMeet, Unreadable bool
}

// NeedsPeople reports whether rules p let nothing merge without a person's
// approval, whoever reads the risky files.
func NeedsPeople(p mergerule.Policy) bool {
	return p.Default.PeopleNeeded() > 0 && !slices.ContainsFunc(p.Rules, func(r mergerule.Rule) bool {
		return r.Then.Kind != mergerule.People && r.Then.Kind != mergerule.Never && r.Name != mergerule.LineRisky && r.Name != mergerule.LineAlerts
	})
}

// NobodyElse says what rules p (NeedsPeople) come to where nobody but whoever
// opens a pull request can approve one: here, or in a workspace's
// repositories repos.
func NobodyElse(p mergerule.Policy, repos ...string) string {
	who, there := "Nobody else here can approve", ""
	switch len(repos) {
	case 0:
	case 1:
		who, there = "Nobody else can approve in "+repos[0], " there"
	default:
		who, there = "Nobody else can approve in "+strconv.Itoa(len(repos))+" repositories ("+firstFew(repos)+")", " there"
	}
	if slices.ContainsFunc(p.Rules, func(r mergerule.Rule) bool { return r.Then.Kind == mergerule.ReviewerAgent }) {
		return who + ", so only risky files that a reviewer agent approves will merge" + there + "."
	}
	return who + ", so nothing will merge" + there + "."
}

// WhoUnread says that who can approve can't be read just now, here or in a
// workspace's repositories repos.
func WhoUnread(host string, repos ...string) string {
	where := "here"
	if len(repos) > 0 {
		where = "in " + firstFew(repos)
	}
	return "Mergepace can't read on " + host + " who can approve " + where + " just now. If nobody else can, nothing will merge."
}

// firstFew names the first three of repos and counts the rest.
func firstFew(repos []string) string {
	if more := len(repos) - 3; more > 0 {
		return strings.Join(repos[:3], ", ") + " and " + strconv.Itoa(more) + " more"
	}
	return wording.AndList(repos)
}

// ShortOf says on which row each rule that can't be met or read shows: risky
// files on their own, a ready-made answer's (ready) on How careful, and the
// repository's own on Folders with their own rule.
func ShortOf(lines []Line, ready bool) map[string]string {
	out := map[string]string{}
	for _, l := range lines {
		row := "folders"
		switch {
		case l.Name == mergerule.LineRisky || l.Name == mergerule.LineAlerts:
			row = "risky"
		case ready:
			row = "level"
		}
		if l.Unreadable {
			out[row] = "A rule can't be read, so nothing it decides merges. Open it to fix it."
		} else if l.CantMeet && out[row] == "" {
			out[row] = "Can't be met now: nobody here can give the approval it asks for. Open it to fix it."
		}
	}
	return out
}

// EnforceOf says state (Server.requireState's answers) in words. checks is
// false on a server that posts no check.
func EnforceOf(state string, checks bool, host string) Enforce {
	switch {
	case !checks:
		return Enforce{Value: "Not offered", Line: "This server isn't connected as an app on " + host + ", so " + host + " can't ask it."}
	case state == "yes":
		return Enforce{Value: "On", Tone: ui.ToneOK}
	case state == "no":
		return Enforce{Value: "Off", Line: "A merge these rules don't allow is still possible on " + host + "."}
	case state == "plan":
		return Enforce{Value: "Not offered", Line: host + " offers this only for a public repository, or on a paid plan."}
	case state == "":
		return Enforce{Value: "Not known yet", Line: "Mergepace hasn't heard from " + host + " yet."}
	case state == "other_app":
		return Enforce{Value: "Needs fixing", Tone: ui.ToneWarn, Line: host + " wants this check from another app, so nothing can merge. Require it from Mergepace, then remove the other rule on " + host + "."}
	}
	return Enforce{Value: "Needs fixing", Tone: ui.ToneWarn, Line: "The check is not tied to the Mergepace app, so another app can answer for it. Require it from Mergepace, then remove the old rule on " + host + "."}
}

// EnforceAway is the same for a repository on a host Mergepace can't ask, so
// whether its check is required there isn't known.
func EnforceAway(host string) Enforce {
	return Enforce{Value: "Can't tell", Line: "Mergepace can't see whether " + host + " waits for its check. Open this for how to set it there."}
}

// BypassNarrows is what letting admins merge by hand does to a wider way
// around the rule that they already have.
const BypassNarrows = "If admins can already get around the rule for any change, this keeps them to merging pull requests: they can't push to the default branch directly any more."

// EnforceSteps is how a person requires the check called check on host by
// hand, for when Mergepace can't.
func EnforceSteps(host, check string) string {
	return "1. On " + host + ", open the repository's Settings → Rules → Rulesets, then New ruleset → New branch ruleset.\n" +
		"2. Name it \"" + check + "\", set Enforcement to Active, and under Target branches add Include default branch.\n" +
		"3. Tick Require status checks to pass, add the check \"" + check + "\", choose the Mergepace app as its source, then press Create."
}

// Show puts on row, of feature id, what the feature's own value doesn't say.
func (f Facts) Show(id string, row *ui.Row) {
	if id == "enforce" {
		row.Value, row.Tone = f.Enforce.Value, f.Enforce.Tone
		if f.Enforce.Line != "" {
			row.Line = f.Enforce.Line
		}
		return
	}
	if !f.Known {
		return
	}
	switch id {
	case "level":
		if row.Tone = ui.ToneOK; f.LevelLine != "" {
			row.Line = f.LevelLine
		} else {
			row.Line, row.Tone = "Rules of this repository's own, one by one.", ""
		}
	case "who":
		switch row.Value {
		case "Mergepace":
			if row.Tone = ui.ToneOK; !f.Merges {
				row.Value, row.Line = "Agents", "Agents merge what the rules allow."
			}
		case "People":
			row.Line = "Agents take tasks. A person merges."
		default:
			row.Line = "Mergepace only watches. No agent gets a task."
		}
	case "risky":
		if n := f.RiskyCount(); n != "" {
			row.Line = n + ": sign-in, keys, database changes."
		}
	case "folders":
		folders := Folders(f.Policy)
		if row.Value = "None"; len(folders) > 0 {
			row.Value = wording.Count(len(folders), "folder", "folders")
			row.Line = wording.AndMore(folders[:min(2, len(folders))], len(folders)-min(2, len(folders)))
		}
	case "notests":
		if n := len(f.Policy.NeedsNoTests); n > 0 {
			if row.Value = wording.Count(n-f.Unused, "folder", "folders"); f.Unused > 0 {
				row.Line, row.Tone = wording.Count(f.Unused, "folder isn't", "folders aren't")+" used. Open it to see why.", ui.ToneWarn
			}
		}
	case "approval":
		if f.Policy.CarryOn() {
			row.Line = "An approval still counts after main is merged into the pull request."
		} else {
			row.Line = "A new push needs a new approval."
		}
	case "speed":
		row.Value = strconv.Itoa(f.Policy.MergesPerHour()) + " an hour"
		if row.Line = "Each change is tested and merged on its own."; f.Train > 1 {
			row.Line = "Up to " + strconv.Itoa(f.Train) + " changes are tested together."
			if f.TrainPause != "" {
				row.Line, row.Tone = "Testing changes together is paused. Open it to see why.", ui.ToneWarn
			}
		}
	case "broken":
		row.Value = "Stop merging"
		switch f.Policy.StopAfter() {
		case mergerule.StopUntilGreen:
			row.Line = "Until main's tests have passed for 30 minutes."
		case mergerule.StopOff:
			row.Value, row.Line = "Keep going", "Only the fix merges while main's tests fail. Merging goes on as soon as they pass."
		default:
			row.Line = "Until a person resumes."
		}
	case "flaky":
		switch {
		case f.OnMain && f.OnPulls:
			row.Value, row.Line = "Everywhere", "Run them again on main and on pull requests."
		case f.OnMain:
			row.Value, row.Line = "Main only", "Run them again on main."
		case f.OnPulls:
			row.Value, row.Line = "Pull requests only", "Run them again on pull requests."
		case f.OnTasks:
			row.Value, row.Line = "A task for each", "They aren't run again."
		default:
			row.Value = "Off"
		}
		if f.RerunWaits {
			row.Line, row.Tone = "It waits for a permission. Open it to see which.", ui.ToneWarn
		}
		if f.OnTasks && row.Value != "A task for each" {
			row.Line += " You get a task for each one."
		}
	case "conflict":
		if row.Line = "Someone brings it up to date, so it can merge."; row.Value == "Yes" {
			row.Value, row.Tone = "A builder", ui.ToneOK
			if f.Updates {
				row.Value, row.Line = "Mergepace, then a builder", "Mergepace updates it first. If that fails, a builder does."
			}
		} else if row.Value = "You"; f.Updates {
			row.Value, row.Line = "Mergepace, then you", "Mergepace updates it when it can. You fix a conflict."
		}
	case "cantopen":
		if row.Value == "Yes" {
			row.Value = "On"
		} else {
			row.Value = "Off"
		}
	case "eng":
		row.Value = "All values"
	}
	if why := f.Short[id]; why != "" {
		row.Line, row.Tone = why, ui.ToneWarn
	}
}

// Folders are the folders and files the lines of p name themselves, in the
// order of the lines: not the risky files, which have a row of their own, nor
// the lines of a ready-made answer (a line beside them counts).
func Folders(p mergerule.Policy) []string {
	_, beside, ready := mergerule.ReadBack(p)
	var out []string
	for i, r := range p.Rules {
		if r.Name == mergerule.LineRisky || ready && !slices.Contains(beside, i) {
			continue
		}
		for _, g := range slices.Concat(r.When.Touches, r.When.OnlyIn) {
			if strings.HasPrefix(g, "@") || slices.Contains(mergerule.Sensitive, g) {
				continue
			}
			if name := strings.TrimSuffix(g, "**"); !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// Switches are the choices that let Mergepace write to the repository, each
// off unless somebody turned it on.
type Switches struct{ RerunStopped, RerunFlaky, FlakyTasks, OpenPulls bool }

// Writes are the "Looser:" lines of turning any of them on: what Mergepace
// then writes, and where.
func Writes(was, now Switches, host string) (lines []string) {
	add := func(was, now bool, text string) {
		if now && !was {
			lines = append(lines, "Looser: "+text)
		}
	}
	add(was.RerunStopped, now.RerunStopped, "Mergepace runs the tests of a pull request again on "+host+" when they stopped by themselves, once for each run.")
	add(was.RerunFlaky, now.RerunFlaky, "Mergepace runs the failed tests of a pull request again on "+host+" when its agent says they fail at random, once for each push.")
	add(was.FlakyTasks, now.FlakyTasks, "Mergepace opens an issue on "+host+" for each test that fails at random, and adds at most one comment a day to it. Agents take it as a task.")
	add(was.OpenPulls, now.OpenPulls, "Mergepace opens a pull request on "+host+" from the work an agent pushed, when the agent can't open it itself.")
	return lines
}

// FileText is the line at the top while the rules are kept in a file: they
// show, and nothing saves here.
const FileText = "These rules are kept in .mergepace.yml, the settings file of this server. They show here as they are in force, and are changed there."

// To is where an old link to Rules leads: a page after the repository's
// address, with the query to send.
type To struct {
	Path  string
	Query url.Values
}

// The pages an old link may lead to, after the repository's address.
const (
	Page   = "/merging"
	Editor = "/merging/rules"
	work   = "/tasks"
	house  = "/knowledge"
	team   = "/agents"
)

// parts are the parts of Rules a link names (?open=, or #part, which only
// the page sees), with the page and the panel each is on now.
var parts = map[string]struct{ page, panel string }{
	"mode": {Page, "who"}, "answers": {Page, "level"}, "merge-choices": {Page, "level"}, "rule-lines": {Page, "folders"}, "set-for-you": {Page, "risky"}, "found-risky": {Page, "z_found"},
	"agents": {Page, "z_det"}, "agent-prs": {Page, "z_det"}, "branch-names": {Page, "z_bn"}, "more-branch-names": {Page, "z_bn"}, "ci-statuses": {Page, "z_ts"},
	"no-tests": {Page, "notests"}, "more-no-tests": {Page, "notests"}, "no-tests-list": {Page, "notests"}, "approvers": {Page, "z_trusted"}, "other-person": {Page, "approval"},
	"agent-checks": {Page, "z_reported"}, "approval-carry": {Page, "z_carry"}, "merge-brake-choices": {Page, "speed"}, "safety": {Page, "approval"}, "enforce": {Page, "enforce"},
	"train": {Page, "speed"}, "more-train": {Page, "speed"}, "conflicts": {Page, "conflict"}, "more-conflicts": {Page, "conflict"}, "customize": {Page, "folders"}, "more": {Page, "eng"},
	"loaded": {Page, "eng"}, "tasks": {work, ""}, "more-tasks": {work, ""}, "planner-tasks": {team, "z_ptasks"}, "errors-question": {work, "errors"}, "more-one-at-a-time": {work, "z_one"},
	"focus": {work, "order"}, "pace": {team, "atonce"}, "handout": {team, "atonce"}, "limits": {team, "limits"}, "planner": {team, "planner"}, "more-planner": {team, "planner"},
	"instructions": {team, "z_prompt"}, "open-prs": {Editor, ""}, "try-it": {Editor, ""}, "stuck-work": {Page, "stuck"}, "row-merge-brake": {Page, "speed"},
	"principles": {house, ""}, "agent-rules": {house, "addrule"}, "checklist": {house, "r2"},
}

// Part is where part of Rules is now: the page after the repository's
// address, and its panel ("" for none). ok is false for a name Rules never
// had.
func Part(part string) (page, panel string, ok bool) {
	to, ok := parts[part]
	return to.page, to.panel, ok
}

// Parts are the names Part knows, sorted.
func Parts() []string {
	out := make([]string, 0, len(parts))
	for p := range parts {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// PartLinks is where each #part of Rules is now, for the repository at base,
// as JSON, with the parts that are elsewhere now: only the browser knows a
// #part.
func PartLinks(base string, elsewhere map[string]string) string {
	to := maps.Clone(elsewhere)
	for name, p := range parts {
		if to[name] = base + p.page; p.panel != "" {
			to[name] += "?open=" + p.panel
		} else if p.page == Editor {
			to[name] += "#" + name // the part is there under its old name
		}
	}
	b, _ := json.Marshal(to) // a map of strings always can
	return string(b)
}

// Moved is where Rules with query q leads. panels says which panels Merging
// has. What the page says after a save or an undo stays in the query.
func Moved(q url.Values, panels func(id string) bool) To {
	out := url.Values{}
	for k, v := range q {
		if k != "open" && k != "refreshed" && k != "all" {
			out[k] = v
		}
	}
	if pr, err := strconv.Atoi(q.Get("pr")); err == nil && pr > 0 {
		return To{Path: "/pr/" + strconv.Itoa(pr)} // what "Try it" answered is on the pull request's page
	}
	page, panel := Page, ""
	switch open := q.Get("open"); {
	case panels(open):
		panel = open
	case parts[open].page != "":
		page, panel = parts[open].page, parts[open].panel
	case q.Get("required") != "":
		panel = "enforce"
	case q.Has(StatusName):
		panel = "z_ts"
	case q.Get("mode") != "":
		panel = "who"
	}
	if q.Get("undo") != "" || q.Get("saved") != "" && q.Get("changed") != "" {
		page, panel = Page, "" // the question, or Saved with Undo, is on the page itself
	}
	if panel != "" {
		out.Set("open", panel)
	}
	return To{Path: page, Query: out}
}

// StatusName and StatusBy fill in a test status to trust, in its panel's
// address.
const (
	StatusName = "ci_name"
	StatusBy   = "ci_by"
)

// WithStatus is list, one "name: account" a line, with the pair q names at
// its end; list alone when it names none, or one that is there.
func WithStatus(list string, q url.Values) string {
	name, by := strings.TrimSpace(q.Get(StatusName)), strings.TrimSpace(q.Get(StatusBy))
	line := name + ": " + by
	if name == "" || by == "" || strings.ContainsAny(line, "\r\n") || slices.Contains(strings.Split(list, "\n"), line) {
		return list
	}
	return strings.TrimPrefix(list+"\n"+line, "\n")
}
