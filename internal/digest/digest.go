// Package digest is the daily digest (#155): what happened in a
// repository since the last one (merged pull requests, Stuck now, what
// waits for people, tasks ready, agents seen, main and the running
// version), built from facts Mergepace already has, as JSON and as a short
// text chat tools can show. It is shown on a page, answered as JSON, and
// sent once a day by the digest webhook (Webhook, a notifier on the
// integrations base) at a time each repository picks, in its time zone.
//
// Nothing here reads the code host or decides anything: the web package
// gathers the facts, Build shapes them, and Quiet says when nothing is
// worth sending.
package digest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/todayline"
)

// Limits on what one digest holds, so it stays small however busy a
// repository is.
const (
	// MaxPulls is the most merged pull requests listed by number and title
	// (the count is always the whole).
	MaxPulls = 50
	// MaxLines is the most lines in Stuck now and in Needs you.
	MaxLines = 20
	// MaxAgents is the most agent names listed (the count is the whole).
	MaxAgents = 50
	// MaxTitle is the longest title or name kept, in characters.
	MaxTitle = 120
	// MaxLine is the longest line of Stuck now or Needs you kept: long
	// enough for a whole sentence, so the page never cuts one with "…".
	MaxLine = 600
	// textLines is the most lines of one list the text shows.
	textLines = 5
	// MaxWeekSuggestions is the most suggestions in "This week": the top 3,
	// as the Org page shows them.
	MaxWeekSuggestions = 3
)

// Week is the "This week" section (#2382): the week's numbers against the
// week before and the top suggestions. Everything in it is Mergepace's own
// words and numbers, the same the Report shows for the same 7 days.
type Week struct {
	Numbers     []stats.WeekRow  `json:"numbers"`
	Suggestions []WeekSuggestion `json:"suggestions"`
	// Note says why there are no suggestions ("Nothing to change this
	// week.", or that it needs at least 5 pull requests from agents).
	Note string `json:"note,omitempty"`
}

// WeekSuggestion is one of the top suggestions: its sentence, the numbers
// behind it and its one action as a link ("" when it has none).
type WeekSuggestion struct {
	Sentence string `json:"sentence"`
	Numbers  string `json:"numbers,omitempty"`
	Action   string `json:"action,omitempty"`
	Link     string `json:"link,omitempty"`
}

// Pull is a merged pull request. Its title is outside text: data only,
// cut to MaxTitle on one line, and never put in Text.
type Pull struct {
	Number   int       `json:"number"`
	Title    string    `json:"title"`
	MergedAt time.Time `json:"merged_at"`
}

// Line is one line of Stuck now or Needs you, in Mergepace's own words
// (pull requests by number), with where to open it ("" for none).
type Line struct {
	Text string `json:"text"`
	Link string `json:"link,omitempty"`
}

// Facts is what the digest of one repository is built from. The web
// package reads them; a read that failed is named in Unread instead of
// being taken as "nothing".
type Facts struct {
	Repo         string
	Since, Until time.Time
	Merged       []Pull
	Stuck        []Line
	NeedsYou     []Line
	// Applied are the changes Mergepace made on its own for suggestions
	// since Since ("Mergepace did"): its words, each with a link to Undo it
	// while that is possible.
	Applied    []Line
	TasksReady int
	Agents     []string // agent names seen since Since
	// NewAgents are the agent names first seen from Since to Until,
	// WaitingAgents how many agents wait to be accepted ("Only known
	// agents" on; 0 when it is off) and AgentsLink where to accept them
	// (the Agents tab; "" for none). All three come from the saved agents seen.
	NewAgents     []string
	WaitingAgents int
	AgentsLink    string
	MainRed       bool
	MainUntested  bool   // no test has run on main yet
	Running       string // the commit Mergepace runs; "" or "unknown" when not known
	Link          string // the digest page; "" when the server has no public address
	// Week is the "This week" section; nil when it is off or not due.
	Week *Week
	// Improvements is the planner's ideas in the digest's time; nil when
	// they weren't read (then "improvements" is in Unread) or the line
	// has nothing to say.
	Improvements *Improvements
	// Deploy is whether main is deployed; nil when Mergepace doesn't know
	// (no deploy fact, or the repository doesn't deploy): the line is left
	// out.
	Deploy *Deploy
	// QuestionsWaiting is the open items asking a person (the question
	// label).
	QuestionsWaiting int
	// NewFindings is the number of new security findings (never their
	// details); nil until findings are stored: the line is left out.
	NewFindings *int
	// UsageGuard is the usage guard's state in a few plain words; "" until
	// the usage guard is built: the line is left out.
	UsageGuard string
	// Unread names what couldn't be read ("merged", "stuck", "needs_you",
	// "tasks", "agents"), so the digest says so instead of zero.
	Unread []string
}

// Digest is one repository's digest, as the page, the JSON answer and the
// webhook show it.
type Digest struct {
	Repo     string    `json:"repo"`
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
	Merged   Merged    `json:"merged"`
	Stuck    []Line    `json:"stuck"`
	NeedsYou []Line    `json:"needs_you"`
	// StuckCount and NeedsYouCount are the whole counts: the lists stop at
	// MaxLines, the numbers never do.
	StuckCount    int `json:"stuck_count"`
	NeedsYouCount int `json:"needs_you_count"`
	// Applied is what Mergepace changed on its own in the time, with Undo;
	// left out when nothing.
	Applied []Line `json:"applied,omitempty"`
	// TasksReady is the number of tasks ready for an agent.
	TasksReady int    `json:"tasks_ready"`
	Agents     Agents `json:"agents_seen"`
	// NewAgents is the "New agents" line; left out when no agent was first
	// seen in the time and none waits to be accepted.
	NewAgents *NewAgents `json:"new_agents,omitempty"`
	Main      Main       `json:"main"`
	Version   string     `json:"version"` // the commit Mergepace runs, "unknown" when not known
	Unread    []string   `json:"unread,omitempty"`
	Link      string     `json:"link,omitempty"`
	// Week is "This week", on the weekly digest; left out otherwise.
	Week *Week `json:"week,omitempty"`
	// Improvements, Deploy, NewFindings and UsageGuard are left out when
	// not known.
	Improvements     *Improvements `json:"improvements,omitempty"`
	Deploy           *Deploy       `json:"deploy,omitempty"`
	QuestionsWaiting int           `json:"questions_waiting"`
	NewFindings      *int          `json:"new_findings,omitempty"`
	UsageGuard       string        `json:"usage_guard,omitempty"`
	// TokensPerMerged is the usage line: "This week" row of the same name
	// ("about 210k (from 52 of 60 runs)"); left out when the week has no
	// such row (usage not shown or not read).
	TokensPerMerged string `json:"tokens_per_merged,omitempty"`
}

// MaxBest is the most ideas "Improvements" names: the best two.
const MaxBest = 2

// Improvements counts the planner's ideas in the digest's time: ideas
// opened, and the ones the planner accepted ("Accepted:") or didn't take
// ("Not taken:") in a comment written in that time.
type Improvements struct {
	Ideas    int `json:"ideas"`
	Accepted int `json:"accepted"`
	NotTaken int `json:"not_taken"`
	// Best is the newest accepted ideas (at most MaxBest). Titles are
	// outside text: data only, never in Text.
	Best []Idea `json:"best"`
}

// Words is im as the digest says it: "1 idea, 2 accepted, 0 not taken".
func (im Improvements) Words() string {
	ideas := strconv.Itoa(im.Ideas) + " idea"
	if im.Ideas != 1 {
		ideas += "s"
	}
	return fmt.Sprintf("%s, %d accepted, %d not taken", ideas, im.Accepted, im.NotTaken)
}

// Idea is an accepted idea: its issue and title.
type Idea struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// Deploy is whether the default branch's newest commit is deployed.
type Deploy struct {
	Live bool `json:"live"`
	// Minutes is how long it has not been deployed (0 when Live).
	Minutes int `json:"minutes,omitempty"`
}

// Words is d in plain words: "main is live" or "not deployed for 2 h".
func (d Deploy) Words() string {
	if d.Live {
		return "main is live"
	}
	if d.Minutes < 60 {
		return "not deployed for " + strconv.Itoa(max(d.Minutes, 1)) + " min"
	}
	return "not deployed for " + strconv.Itoa(d.Minutes/60) + " h"
}

// Merged is the pull requests merged in the digest's time.
type Merged struct {
	Count int    `json:"count"`
	Pulls []Pull `json:"pulls"`
}

// Agents is the agents seen in the digest's time.
type Agents struct {
	Count int      `json:"count"`
	Names []string `json:"names"`
}

// MaxNewAgents is the most new agent names listed (the count is the whole).
const MaxNewAgents = 3

// NewAgents is the agents first seen in the digest's time and the ones
// waiting to be accepted. Names are outside text: data only.
type NewAgents struct {
	// Count is how many agents were first seen in the time.
	Count int `json:"count"`
	// Names are the first MaxNewAgents of them; More is how many are left.
	Names []string `json:"names"`
	More  int      `json:"more,omitempty"`
	// Waiting is how many agents wait to be accepted, and Link is where to
	// accept them (the Agents tab).
	Waiting int    `json:"waiting,omitempty"`
	Link    string `json:"link,omitempty"`
}

// Words is n as the page says it: "2 new agents: a, b and 1 more; 1 waits
// to be accepted".
func (n NewAgents) Words() string {
	var parts []string
	if n.Count > 0 {
		s := strconv.Itoa(n.Count) + " new agent"
		if n.Count != 1 {
			s += "s"
		}
		if len(n.Names) > 0 {
			s += ": " + strings.Join(n.Names, ", ")
			if n.More > 0 {
				s += " and " + strconv.Itoa(n.More) + " more"
			}
		}
		parts = append(parts, s)
	}
	if n.Waiting > 0 {
		s := strconv.Itoa(n.Waiting) + " wait"
		if n.Waiting == 1 {
			s = "1 waits"
		}
		parts = append(parts, s+" to be accepted")
	}
	return strings.Join(parts, "; ")
}

// Main is the state of the default branch.
type Main struct {
	TestsFailing bool `json:"tests_failing"`
	// Untested: no test has run on main yet, so nobody can say they pass.
	Untested bool `json:"untested,omitempty"`
}

// Build shapes f into a digest: lists capped, titles and names cleaned
// (one line, no control or invisible characters, at most MaxTitle).
func Build(f Facts) Digest {
	d := Digest{Repo: f.Repo, Since: f.Since.UTC(), Until: f.Until.UTC(), TasksReady: max(f.TasksReady, 0),
		Main: Main{TestsFailing: f.MainRed, Untested: f.MainUntested}, Version: version(f.Running), Link: f.Link,
		Merged: Merged{Count: len(f.Merged), Pulls: []Pull{}}, Stuck: []Line{}, NeedsYou: []Line{},
		Agents: Agents{Count: len(f.Agents), Names: []string{}}}
	for _, p := range f.Merged {
		if len(d.Merged.Pulls) == MaxPulls {
			break
		}
		d.Merged.Pulls = append(d.Merged.Pulls, Pull{Number: p.Number, Title: Clean(todayline.Plain(p.Title)), MergedAt: p.MergedAt.UTC()})
	}
	lines := func(in []Line) []Line {
		out := []Line{}
		for _, l := range in {
			if len(out) == MaxLines {
				break
			}
			out = append(out, Line{Text: cleanTo(l.Text, MaxLine), Link: l.Link})
		}
		return out
	}
	d.Stuck, d.NeedsYou = lines(f.Stuck), lines(f.NeedsYou)
	d.StuckCount, d.NeedsYouCount = len(f.Stuck), len(f.NeedsYou)
	if len(f.Applied) > 0 {
		d.Applied = lines(f.Applied)
	}
	for _, a := range f.Agents {
		if len(d.Agents.Names) == MaxAgents {
			break
		}
		d.Agents.Names = append(d.Agents.Names, Clean(a))
	}
	if n, w := len(f.NewAgents), max(f.WaitingAgents, 0); n+w > 0 {
		na := NewAgents{Count: n, Names: []string{}, Waiting: w}
		for _, a := range f.NewAgents {
			if len(na.Names) == MaxNewAgents {
				break
			}
			na.Names = append(na.Names, Clean(a))
		}
		na.More = n - len(na.Names)
		if w > 0 {
			na.Link = f.AgentsLink
		}
		d.NewAgents = &na
	}
	if len(f.Unread) > 0 {
		d.Unread = append([]string(nil), f.Unread...)
	}
	d.QuestionsWaiting = max(f.QuestionsWaiting, 0)
	if f.Improvements != nil {
		im := Improvements{Ideas: max(f.Improvements.Ideas, 0), Accepted: max(f.Improvements.Accepted, 0),
			NotTaken: max(f.Improvements.NotTaken, 0), Best: []Idea{}}
		for _, b := range f.Improvements.Best {
			if len(im.Best) == MaxBest {
				break
			}
			im.Best = append(im.Best, Idea{Number: b.Number, Title: Clean(b.Title)})
		}
		d.Improvements = &im
	}
	if f.Deploy != nil {
		dp := Deploy{Live: f.Deploy.Live}
		if !dp.Live {
			dp.Minutes = max(f.Deploy.Minutes, 0)
		}
		d.Deploy = &dp
	}
	if f.NewFindings != nil {
		n := max(*f.NewFindings, 0)
		d.NewFindings = &n
	}
	d.UsageGuard = Clean(f.UsageGuard)
	if f.Week != nil {
		w := Week{Numbers: append([]stats.WeekRow{}, f.Week.Numbers...), Suggestions: []WeekSuggestion{}, Note: Clean(f.Week.Note)}
		for _, sg := range f.Week.Suggestions {
			if len(w.Suggestions) == MaxWeekSuggestions {
				break
			}
			ws := WeekSuggestion{Sentence: Clean(sg.Sentence), Numbers: Clean(sg.Numbers)}
			if sg.Link != "" { // an action with nowhere to go isn't said at all
				ws.Action, ws.Link = Clean(sg.Action), sg.Link
			}
			w.Suggestions = append(w.Suggestions, ws)
		}
		d.Week = &w
		for _, r := range w.Numbers {
			if r.Label == stats.WeekTokensLabel {
				d.TokensPerMerged = Clean(r.This)
			}
		}
	}
	return d
}

func version(commit string) string {
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return "unknown"
	}
	return Clean(commit)
}

// Quiet reports whether the digest has nothing worth sending: nothing
// merged, no agent seen, nothing stuck, nothing waiting for people, tests
// passing on main, no "This week" numbers, and every fact read (one that
// couldn't be read is never taken as "nothing happened").
func (d Digest) Quiet() bool {
	if d.Week != nil && len(d.Week.Numbers) > 0 {
		return false
	}
	if len(d.Applied) > 0 || d.QuestionsWaiting > 0 || (d.NewAgents != nil && d.NewAgents.Waiting > 0) || (d.Deploy != nil && !d.Deploy.Live) ||
		(d.Improvements != nil && d.Improvements.Accepted+d.Improvements.NotTaken > 0) ||
		(d.NewFindings != nil && *d.NewFindings > 0) {
		return false
	}
	return d.Merged.Count == 0 && d.Agents.Count == 0 && len(d.Stuck) == 0 && len(d.NeedsYou) == 0 &&
		!d.Main.TestsFailing && len(d.Unread) == 0
}

// MainUnread says whether main couldn't be read.
func (d Digest) MainUnread() bool { return slices.Contains(d.Unread, "main") }

// Headline is the digest's first line, the answer: "2 merged, 1 needs you,
// tests pass on main." It says only what the facts read: a fact that couldn't be
// read (Unread) leaves its part out, never "nothing".
func (d Digest) Headline() string {
	unread := func(name string) bool { return slices.Contains(d.Unread, name) }
	var parts []string
	if !unread("merged") {
		if d.Merged.Count == 0 {
			parts = append(parts, "nothing merged")
		} else {
			parts = append(parts, strconv.Itoa(d.Merged.Count)+" merged")
		}
	}
	if !unread("needs_you") {
		switch n := max(d.NeedsYouCount, len(d.NeedsYou)); n {
		case 0:
			parts = append(parts, "nothing needs you")
		case 1:
			parts = append(parts, "1 needs you")
		default:
			parts = append(parts, strconv.Itoa(n)+" need you")
		}
	}
	if n := max(d.StuckCount, len(d.Stuck)); n > 0 {
		parts = append(parts, strconv.Itoa(n)+" stuck")
	}
	switch {
	case d.Main.TestsFailing:
		parts = append(parts, "tests are failing on main")
	case d.MainUnread():
		parts = append(parts, "couldn't check main")
	case d.Main.Untested:
		parts = append(parts, "no tests have run on main yet")
	default:
		parts = append(parts, "tests pass on main")
	}
	h := strings.Join(parts, ", ")
	return strings.ToUpper(h[:1]) + h[1:] + "."
}

// Text is the digest as a few lines of plain text, for chat tools: the
// answer first, then what needs you, what merged and the numbers, with a
// line left out when it has nothing to say. Counts, pull request numbers and
// Mergepace's own words only. Titles and agent names stay out (they are
// outside text, which could mention people or look like links in a chat
// tool); they are in the JSON.
func (d Digest) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", d.Repo, d.Headline())
	fmt.Fprintf(&b, "Since %s.\n", d.Since.UTC().Format("Mon 2 Jan, 15:04")+" UTC")
	list := func(title string, lines []Line) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "- %s: %d\n", title, len(lines))
		for i, l := range lines {
			if i == textLines {
				fmt.Fprintf(&b, "  - and %d more\n", len(lines)-textLines)
				break
			}
			b.WriteString("  - " + l.Text + "\n")
		}
	}
	list("Needs you", d.NeedsYou)
	list("Stuck now", d.Stuck)
	list("Mergepace did", d.Applied)
	if d.Merged.Count > 0 {
		var nums []string
		for i, p := range d.Merged.Pulls {
			if i == textLines {
				nums = append(nums, "…")
				break
			}
			nums = append(nums, "#"+strconv.Itoa(p.Number))
		}
		b.WriteString("- Merged: " + strings.Join(nums, ", ") + "\n")
	}
	if d.TasksReady > 0 {
		fmt.Fprintf(&b, "- Tasks ready: %d\n", d.TasksReady)
	}
	if d.Agents.Count > 0 {
		fmt.Fprintf(&b, "- Agents seen: %d\n", d.Agents.Count)
	}
	if n := d.NewAgents; n != nil && n.Count+n.Waiting > 0 {
		b.WriteString("- New agents: " + strconv.Itoa(n.Count))
		if n.Waiting > 0 {
			fmt.Fprintf(&b, ", %d waiting to be accepted", n.Waiting)
			if n.Link != "" {
				b.WriteString(" (accept them: " + n.Link + ")")
			}
		}
		b.WriteString("\n")
	}
	if d.QuestionsWaiting > 0 {
		fmt.Fprintf(&b, "- Questions waiting: %d\n", d.QuestionsWaiting)
	}
	if d.Deploy != nil {
		b.WriteString("- Deploy: " + d.Deploy.Words() + "\n")
	}
	if im := d.Improvements; im != nil && im.Ideas+im.Accepted+im.NotTaken > 0 {
		b.WriteString("- Improvements: " + im.Words())
		if len(im.Best) > 0 {
			var nums []string
			for _, i := range im.Best {
				nums = append(nums, "#"+strconv.Itoa(i.Number))
			}
			b.WriteString(" (last accepted: " + strings.Join(nums, ", ") + ")")
		}
		b.WriteString("\n")
	}
	if d.NewFindings != nil && *d.NewFindings > 0 {
		fmt.Fprintf(&b, "- New security findings: %d\n", *d.NewFindings)
	}
	if d.UsageGuard != "" {
		b.WriteString("- Usage guard: " + d.UsageGuard + "\n")
	}
	// The usage line is the week's row of the same name, with its last
	// week: the row isn't said again under "This week" (once is enough).
	usageRow := false
	if d.TokensPerMerged != "" {
		b.WriteString("- Usage: " + stats.WeekTokensLabel + " " + d.TokensPerMerged)
		if d.Week != nil {
			for _, r := range d.Week.Numbers {
				if r.Label == stats.WeekTokensLabel {
					b.WriteString(lastWeek(r))
					usageRow = true
					break
				}
			}
		}
		b.WriteString("\n")
	}
	if w := d.Week; w != nil {
		b.WriteString("This week, against last week:\n")
		for _, r := range w.Numbers {
			if usageRow && r.Label == stats.WeekTokensLabel {
				continue
			}
			b.WriteString("- " + r.Label + ": " + r.This + lastWeek(r) + "\n")
		}
		for _, sg := range w.Suggestions {
			b.WriteString("- To change: " + sg.Sentence)
			if sg.Link != "" {
				b.WriteString(" " + sg.Action + ": " + sg.Link)
			}
			b.WriteString("\n")
		}
		if w.Note != "" {
			b.WriteString("- " + w.Note + "\n")
		}
	}
	if len(d.Unread) > 0 {
		b.WriteString("- Couldn't read: " + UnreadWords(d.Unread) + ". Open the digest page to see them.\n")
	}
	if d.Link != "" {
		b.WriteString("Open: " + d.Link + "\n")
	}
	// The server's version goes last (design, "Digest").
	b.WriteString("Mergepace version: " + d.VersionShort() + "\n")
	return b.String()
}

// lastWeek is a week row's " (last week …, change)", as Text says it.
func lastWeek(r stats.WeekRow) string {
	if r.Last == "" { // a number with nothing to compare (the biggest wait)
		return ""
	}
	s := " (last week " + r.Last
	if r.Change != "" {
		s += ", " + r.Change
	}
	return s + ")"
}

// unreadWords are what each Unread name means.
var unreadWords = map[string]string{
	"merged":       "the merged pull requests",
	"stuck":        "Stuck now",
	"needs_you":    "what needs you",
	"tasks":        "the tasks ready",
	"agents":       "the agents seen",
	"week":         "this week's numbers",
	"main":         "whether tests pass on main",
	"deploy":       "the deploy state",
	"questions":    "the questions waiting",
	"improvements": "the improvements",
}

// UnreadWords says what couldn't be read, in plain words.
func UnreadWords(unread []string) string {
	var out []string
	for _, u := range unread {
		if w, ok := unreadWords[u]; ok {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return "some of the facts"
	}
	return strings.Join(out, ", ")
}

// VersionShort is the version as the page footer shows it: the commit's
// first 7 characters ("unknown" as it is).
func (d Digest) VersionShort() string { return short(d.Version) }

// short is a commit's first 7 characters.
func short(commit string) string {
	if len(commit) > 7 && commit != "unknown" {
		return commit[:7]
	}
	return commit
}

// Clean keeps outside text as data: valid UTF-8 on one line, without
// control or invisible characters, and at most MaxTitle characters.
func Clean(s string) string { return cleanTo(s, MaxTitle) }

// cleanTo is Clean with its own longest length.
func cleanTo(s string, most int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return ' '
		}
		if unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > most {
		r := []rune(s)
		s = strings.TrimRightFunc(string(r[:most-1]), unicode.IsSpace) + "…"
	}
	return s
}

// Account is a person's digest across the repositories they can see.
type Account struct {
	Until   time.Time `json:"until"`
	Repos   []Digest  `json:"repos"`
	Skipped int       `json:"skipped,omitempty"` // repositories left out over MaxAccountRepos
}

// MaxAccountRepos is the most repositories an account digest covers.
const MaxAccountRepos = 20
