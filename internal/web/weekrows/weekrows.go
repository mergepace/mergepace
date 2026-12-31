// Package weekrows works out what the Report's seven rows say, and which of
// their panels holds each part of the Report (docs/design/lean/README.md,
// "Pages"). It reads no store and knows no server: internal/web gives it the
// numbers the Report has already read (Facts).
package weekrows

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The Report's rows, by feature (internal/featurelist).
const (
	Merged     = "rp1"
	Time       = "rp2"
	Main       = "rp3"
	Agents     = "rp4"
	Tokens     = "rp5"
	Learned    = "rp6"
	Suggestion = "rp7"
)

// IDs are the rows in page order.
var IDs = []string{Merged, Time, Main, Agents, Tokens, Learned, Suggestion}

// parts are the element ids each panel holds. A link to one of them, an old
// one in a message too, opens its panel (Of).
var parts = map[string][]string{
	Merged:     {"chart-merged", "numbers", "would-have", "all", "download"},
	Time:       {"chart-time", "flow", "time", "time-fold", "trains", "trains-fold", "hot"},
	Main:       {"chart-main", "red-main", "mainred", "mainred-fold", "flaky", "flaky-fold", "quarantine", "quarantine-fold", "apperrors", "apperrors-fold"},
	Agents:     {"chart-agents", "agents", "firstcheck", "firstcheck-card"},
	Tokens:     {"usage", "usage-suggestions", "waste", "waste-fold"},
	Learned:    {"learned", "applied", "healed", "healed-fold"},
	Suggestion: {"change", "change-fold", "suggestion-card", "made", "not-here"},
}

// Parts are the element ids in row id's panel.
func Parts(id string) []string { return parts[id] }

// Of is the row whose panel holds the part, "" for one the Report hasn't.
func Of(part string) string {
	for _, id := range IDs {
		if slices.Contains(parts[id], part) {
			return id
		}
	}
	switch {
	case strings.HasPrefix(part, "suggestion-"): // one suggestion of the list
		return Suggestion
	case strings.HasSuffix(part, "-calls"): // the code host's calls; its name is the page's
		return Tokens
	}
	return ""
}

// At is the Report over days (0: as it was last looked at) with the panel
// that holds part open, after the repository's address base. A part no panel
// holds leads to the page itself.
func At(base string, days int, part string) string {
	var q []string
	if days > 0 {
		q = append(q, "days="+strconv.Itoa(days))
	}
	id, hash := Of(part), ""
	if id != "" {
		q, hash = append(q, "open="+id), "#"+part
	}
	if len(q) == 0 {
		return base + "/report"
	}
	return base + "/report?" + strings.Join(q, "&") + hash
}

// Facts are the numbers of one period, as the Report's panels show them.
type Facts struct {
	Days int
	// Waiting: the numbers are still being read from the code host. Counted:
	// Mergepace's own saved numbers were read; without them only Listed,
	// the code host's count of merged pull requests, is known (HasListed).
	Waiting, Counted bool
	Listed           int
	HasListed        bool

	Merged, LastWeek int
	HasLastWeek      bool

	// Ended is the agents' pull requests that ended in the period: with too
	// few (stats.EnoughData) the time and the wasted share say so. Usual is
	// the usual time to merge, for a period whose Steps aren't known.
	Ended int
	Usual time.Duration

	// Total is an average change's time, and Steps where it went.
	Total time.Duration
	Steps []ui.Segment
	Unit  string

	// Red is how long main's tests failed in Length, and Breaks how often.
	Red, Length time.Duration
	Breaks      int
	// Untested: no test run was seen on main, so nobody can say it worked.
	Untested bool
	// GreenText and Green are main's share of the period as the headline
	// numbers say it ("99.9%", 0.999), the same one Today shows: when set,
	// the line says it and not a share worked out again from Red and Length.
	GreenText string
	Green     float64

	Agents []Agent
	// Others are the merged pull requests of no known agent.
	Others int

	// Usage is the tokens used ("401.8M"), "" when it isn't known or the
	// person may not see it.
	Usage      string
	Runs, Idle int

	// Trial is the newest thing Mergepace tried, TrialState how it stands.
	// TrialsRead: they were read, so with no Trial there is none.
	Trial, TrialState string
	TrialsRead        bool

	// Advice is the first suggestion, of Advices.
	Advice  string
	Advices int
}

// Agent is what one agent merged.
type Agent struct {
	Name   string
	Merged int
}

// Say is what row id says of f: its line and its value with the value's
// tone. An empty line keeps the feature's own.
func Say(id string, f Facts) (line, value, tone string) {
	switch id {
	case Learned:
		switch {
		case f.TrialState != "":
		case f.TrialsRead && !f.Waiting:
			return "", "Nothing yet", ""
		default:
			return "", waiting(f), ""
		}
		return f.Trial, f.TrialState, toneIf(f.TrialState == "Trying" || f.TrialState == "Kept")
	case Suggestion:
		if f.Advice != "" {
			return f.Advice, wording.Count(f.Advices, "to look at", "to look at"), ""
		}
		if f.Counted {
			return "", "None now", ""
		}
		return "", waiting(f), ""
	}
	if !f.Counted {
		if id == Merged && f.HasListed {
			return wording.Count(f.Listed, "pull request", "pull requests") + " merged in " + strconv.Itoa(f.Days) + " days.", "", ""
		}
		return "", waiting(f), ""
	}
	switch id {
	case Merged:
		return f.merged()
	case Time:
		return f.time()
	case Main:
		return f.main()
	case Agents:
		return f.agents()
	case Tokens:
		return f.tokens()
	}
	return "", "", ""
}

func waiting(f Facts) string {
	if f.Waiting {
		return "Reading"
	}
	return ""
}

func toneIf(ok bool) string {
	if ok {
		return ui.ToneOK
	}
	return ""
}

func (f Facts) merged() (line, value, tone string) {
	switch {
	case f.Days == 7 && f.HasLastWeek:
		line = fmt.Sprintf("%d this week, from %d last week.", f.Merged, f.LastWeek)
	case f.Days == 7:
		line = fmt.Sprintf("%d this week.", f.Merged)
	default:
		line = fmt.Sprintf("%d in %d days.", f.Merged, f.Days)
	}
	if f.Merged == 0 || f.Days <= 0 {
		return line, "None yet", ""
	}
	return line, stats.PerDayWords(stats.PerDay(f.Merged, float64(f.Days))), ui.ToneOK
}

// notYet is a row's value while too few pull requests ended to count; its
// line says how many it takes (stats.TooFewYet).
const notYet = "Not yet"

func (f Facts) time() (line, value, tone string) {
	if !stats.EnoughData(f.Ended) {
		return stats.TooFewYet(f.Ended) + ".", notYet, ""
	}
	if len(f.Steps) == 0 || f.Total <= 0 { // or no step was timed
		if f.Usual <= 0 {
			return "", "Not known", ""
		}
		return "Where the time went isn't known.", stats.Duration(f.Usual) + " usual", ""
	}
	most := slices.MaxFunc(f.Steps, func(a, b ui.Segment) int {
		switch {
		case a.Value < b.Value:
			return -1
		case a.Value > b.Value:
			return 1
		}
		return 0
	})
	unit := time.Minute
	if f.Unit == "h" {
		unit = time.Hour
	}
	of := time.Duration(most.Value * float64(unit)).Round(time.Minute)
	// The chart's parts are rounded, so the whole is never less than one.
	total := max(f.Total.Round(time.Minute), of)
	return "Average change: " + stats.Duration(total) + ", closed ones included. " + stats.Duration(of) + " of it: " + lower(most.Label) + ".", most.Label, ""
}

// MainShare is main's share of h's period for Facts' GreenText and Green,
// as the headline's "Main was working" row says it (the one Today shows).
// While too few pull requests have ended that row says so instead, which is
// no share: then it is empty, and the row works out the share itself.
func MainShare(h stats.HeadlineNumbers) (text string, green float64) {
	if h.This.Few {
		return "", 0
	}
	for _, r := range digest.HeadlineRows(h) {
		if r.Key == digest.HeadlineMain {
			return r.Value, h.This.MainGreen
		}
	}
	return "", 0
}

func (f Facts) main() (line, value, tone string) {
	if f.Untested && f.Red == 0 && f.Breaks == 0 {
		return "Mergepace has seen no test run on main in this period.", "Not known", ""
	}
	pct := 100
	if f.Length > 0 {
		pct = max(0, 100-int((100*f.Red+f.Length-1)/f.Length)) // any break shows: never rounded up to 100%
	}
	value = strconv.Itoa(pct) + "%"
	if f.GreenText != "" {
		value, pct = f.GreenText, int(f.Green*100)
	}
	tone = ui.ToneOK
	if pct < 90 {
		tone = ui.ToneWarn
	}
	line = value + " of the time."
	switch {
	case f.Breaks == 1:
		line += " It broke once."
	case f.Breaks > 1:
		line += fmt.Sprintf(" It broke %d times.", f.Breaks)
	case f.Red == 0:
		line += " It didn't break."
	}
	return line, value, tone
}

func (f Facts) agents() (line, value, tone string) {
	list := slices.Clone(f.Agents)
	slices.SortStableFunc(list, func(a, b Agent) int { return b.Merged - a.Merged })
	var said []string
	for _, a := range list {
		if a.Merged > 0 && len(said) < 2 {
			said = append(said, fmt.Sprintf("%s merged %d.", a.Name, a.Merged))
		}
	}
	if f.Others > 0 && len(said) < 2 {
		said = append(said, fmt.Sprintf("%d more came from no known agent.", f.Others))
	}
	if len(list) == 0 {
		return strings.Join(said, " "), "None yet", ""
	}
	return strings.Join(said, " "), strconv.Itoa(len(list)) + " worked", ""
}

func (f Facts) tokens() (line, value, tone string) {
	var said []string
	if f.Usage != "" {
		said = append(said, fmt.Sprintf("%s in %d days.", capital(f.Usage), f.Days))
	}
	if f.Runs == 0 {
		return strings.Join(said, " "), "No runs yet", ""
	}
	said = append(said, fmt.Sprintf("%d of %s did nothing.", f.Idle, wording.Count(f.Runs, "run", "runs")))
	if !stats.EnoughData(f.Ended) {
		return strings.Join(append(said, stats.TooFewYet(f.Ended)+"."), " "), notYet, ""
	}
	return strings.Join(said, " "), stats.WastedShare(f.Idle, f.Runs) + " of runs did nothing", ""
}

func lower(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func capital(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
