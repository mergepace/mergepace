package learn

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A Check line is the one line an improver's issue may carry
// (docs/design/learning/README.md, "The product being built"):
//
//	Check: <number> should go down
//
// (or "up"). Fourteen days after the issue's pull request is live, the 14
// days after are compared with the 14 before, once. This is before and
// after, the weakest proof there is: the answer says "looks better", "no
// clear change" or "looks worse" and never that the pull request caused it.
// Nothing here changes a label, an approval or a merge rule.

// CheckLabel is the only label whose issues' Check lines are read.
const CheckLabel = "agent-found"

// CheckDays is how long each side of a check is, and how long after the
// pull request is live the answer is given.
const CheckDays = 14

// MinCheckDays is how many days of each side need a value; with fewer the
// answer is "no clear change" (and says how many days it had).
const MinCheckDays = 7

// The numbers a Check line may name: the ones the Report already has. The
// value of each is its average over the days that have one.
const (
	NumberReviewerWait = "reviewer wait" // seconds a pull request waited for the reviewer agent
	NumberTaskTime     = "task time"     // seconds from a task's start to merged
	NumberMerged       = "merged"        // pull requests merged a day
	NumberRefused      = "refused"       // merges the code host refused a day
)

var checkNumbers = map[string]bool{NumberReviewerWait: true, NumberTaskTime: true, NumberMerged: true, NumberRefused: true}

// Check is a parsed Check line.
type Check struct {
	Number string // one of the Number… names
	Down   bool   // should go down (false: up)
}

var checkLine = regexp.MustCompile(`(?mi)^[ \t]*Check:[ \t]+([a-z][a-z _-]{0,30}?)[ \t]+should[ \t]+go[ \t]+(down|up)[ \t]*\.?[ \t]*\r?$`)

// ParseCheck reads a Check line from an issue's body. It reads only issues
// with the agent-found label, only a number from the list above and only
// "down" or "up"; anything else, and any text round the line, is ignored.
// The first valid line counts.
func ParseCheck(labels []string, body string) (Check, bool) {
	found := false
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), CheckLabel) {
			found = true
		}
	}
	if !found {
		return Check{}, false
	}
	for _, m := range checkLine.FindAllStringSubmatch(body, -1) {
		name := strings.Join(strings.FieldsFunc(strings.ToLower(m[1]), func(r rune) bool { return r == ' ' || r == '_' || r == '-' }), " ")
		if checkNumbers[name] {
			return Check{Number: name, Down: strings.EqualFold(m[2], "down")}, true
		}
	}
	return Check{}, false
}

// CheckDue is when the answer for a pull request live at live is given.
func CheckDue(live time.Time) time.Time {
	return live.UTC().Truncate(24 * time.Hour).Add((CheckDays + 1) * 24 * time.Hour)
}

// CheckDueIn says whether the answer is due in (since, now]: the improver
// start after the one at since gets it, and the next one doesn't. This is
// what makes it once, with nothing more to save.
func CheckDueIn(live, since, now time.Time) bool {
	if live.IsZero() {
		return false
	}
	due := CheckDue(live)
	return due.After(since) && !due.After(now)
}

// CheckDay is one day's value of a number, and whether the day had one.
type CheckDay struct {
	Day   time.Time
	Value float64
	Has   bool
}

// The three answers.
const (
	CheckBetter   = "looks_better"
	CheckNoChange = "no_clear_change"
	CheckWorse    = "looks_worse"
)

// CheckResult is the answer for one Check line: facts only.
type CheckResult struct {
	Ref        string  // the issue, "#N"
	Number     string  // the number named
	Down       bool    // the direction asked for
	Answer     string  // Check…
	Before     float64 // average of the 14 days before
	After      float64 // average of the 14 days after
	BeforeDays int     // days with a value, before
	AfterDays  int
	ChangePct  float64 // after against before, in percent (negative: down)
}

// EvaluateCheck compares the 14 UTC days after live with the 14 before. The
// day live is on is in neither. It is "better" or "worse" only when the
// number moved 20% or more (the Report's own limit) and each side has at
// least MinCheckDays days with a value; anything it can't read counts as "no
// clear change", never as better.
func EvaluateCheck(c Check, live time.Time, days []CheckDay) CheckResult {
	r := CheckResult{Number: c.Number, Down: c.Down, Answer: CheckNoChange}
	d0 := live.UTC().Truncate(24 * time.Hour)
	var sb, sa float64
	for _, d := range days {
		if !d.Has || math.IsNaN(d.Value) || math.IsInf(d.Value, 0) || d.Value < 0 {
			continue
		}
		at := d.Day.UTC().Truncate(24 * time.Hour)
		switch {
		case !at.Before(d0.Add(-CheckDays*24*time.Hour)) && at.Before(d0):
			sb += d.Value
			r.BeforeDays++
		case at.After(d0) && !at.After(d0.Add(CheckDays*24*time.Hour)):
			sa += d.Value
			r.AfterDays++
		}
	}
	if r.BeforeDays > 0 {
		r.Before = sb / float64(r.BeforeDays)
	}
	if r.AfterDays > 0 {
		r.After = sa / float64(r.AfterDays)
	}
	if r.BeforeDays < MinCheckDays || r.AfterDays < MinCheckDays || !(r.Before > 0) {
		return r
	}
	r.ChangePct = 100 * (r.After - r.Before) / r.Before
	if math.Abs(r.ChangePct) < 100*MinImprove {
		return r
	}
	if (r.ChangePct < 0) == c.Down {
		r.Answer = CheckBetter
	} else {
		r.Answer = CheckWorse
	}
	return r
}

// CheckWords is the answer as one plain sentence with its numbers. It never
// says the pull request caused it.
func CheckWords(r CheckResult) string {
	head := strings.ToUpper(r.Number[:1]) + r.Number[1:]
	nums := "averaged " + trim(r.Before) + " in the 14 days before and " + trim(r.After) + " in the 14 days after"
	switch r.Answer {
	case CheckBetter:
		return head + " looks better: " + nums + ". This is before and after, so it is not proof the change caused it."
	case CheckWorse:
		return head + " looks worse: " + nums + ". This is before and after, so it is not proof the change caused it."
	}
	if r.BeforeDays < MinCheckDays || r.AfterDays < MinCheckDays {
		return head + ": no clear change. Only " + strconv.Itoa(r.BeforeDays) + " days before and " + strconv.Itoa(r.AfterDays) + " days after had a value, and " + strconv.Itoa(MinCheckDays) + " of each are needed."
	}
	return head + ": no clear change, " + nums + "."
}

func trim(f float64) string { return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64) }
