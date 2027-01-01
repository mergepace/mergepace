package settings

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/config"
)

// The modes (trust design, section 1), stricter first.
const (
	// ModeWatch: Mergepace reads and decides everything and acts on
	// nothing: no merges, no agent starts, no work handed out. Its check
	// is neutral, and it records what it would have done.
	ModeWatch = "watch_only"
	// ModeHandOut: work is handed out and agents start; nothing merges by
	// Mergepace or by agents (people merge).
	ModeHandOut = "hand_out_work"
	// ModeFull: everything, as before modes existed.
	ModeFull = "full"
)

// Modes lists the modes, stricter first.
var Modes = []string{ModeWatch, ModeHandOut, ModeFull}

// The planner setting's "Looser:" lines (launch design, "The planner
// role").
const (
	plannerAnswers   = "Looser: Agents may answer builders' questions."
	plannerTasks     = "Looser: Agents may write task issues, make existing issues ready and set tier labels, so builders take work you didn't approve one by one."
	plannerFollowUps = "Looser: follow-up issues from reviews go to builders without a person."
)

// PlannerLooser are the "Looser:" lines for the planner setting in force
// going from was to now: raising it lists what agents may do at the new
// setting ("questions": answer builders' questions; "questions_and_plans"
// and "all": also create task issues that builders take). Lowering it, or
// leaving it, is never looser. A value Mergepace can't read counts as off.
// Renaming the plan label is looser while the planner turns plan-labelled
// issues into tasks before and after (issues with the new label would
// start it; when it only now may, plannerTasks already says so). Turning
// on follow-up tasks is looser whatever the planner setting. Nil when
// nothing gets looser.
func PlannerLooser(was, now config.Config) []string {
	from, to := config.PlannerRank(was.PlannerLevel()), config.PlannerRank(now.PlannerLevel())
	plans := config.PlannerRank(config.PlannerQuestionsAndPlans)
	var out []string
	if to > from {
		out = append(out, plannerAnswers)
		if to >= plans {
			out = append(out, plannerTasks)
		}
	}
	if from >= plans && to >= plans && !strings.EqualFold(was.Tasks.PlanLabel, now.Tasks.PlanLabel) {
		out = append(out, fmt.Sprintf("Looser: the plan label was %q, now %q; issues with the %q label would start a planner agent.",
			was.Tasks.PlanLabel, now.Tasks.PlanLabel, now.Tasks.PlanLabel))
	}
	if !was.PlannerFollowUpTasks && now.PlannerFollowUpTasks {
		out = append(out, plannerFollowUps)
	}
	return out
}

// ideasDecide is the ideas setting's "Looser:" line (launch design, "A
// ready-made team" part 4).
const ideasDecide = "Looser: agents decide which improvements get built"

// IdeasLooser is the "Looser:" line for the ideas setting in force going
// from was to now: turning it to decide (from ask, or from a value
// Mergepace can't read, which counts as ask). Back to ask is never looser.
// Nil when nothing gets looser.
func IdeasLooser(was, now config.Config) []string {
	if was.IdeasLevel() != config.IdeasDecide && now.IdeasLevel() == config.IdeasDecide {
		return []string{ideasDecide}
	}
	return nil
}

// improverOn is the improver setting's "Looser:" line (#2407).
const improverOn = "Looser: An agent may open bug and idea issues about how the team works."

// ImproverLooser is the "Looser:" line for the improver setting in force
// going from was to now: turning it on (from off, or from a value
// Mergepace can't read, which counts as off). Changing how often it runs,
// or turning it off, is never looser: the agent may already open those
// issues, and improver_daily still caps its starts. Nil when nothing gets
// looser.
func ImproverLooser(was, now config.Config) []string {
	if was.ImproverLevel() == config.ImproverOff && now.ImproverLevel() != config.ImproverOff {
		return []string{improverOn}
	}
	return nil
}

// qaOn is the QA tester setting's "Looser:" line.
const qaOn = "Looser: An agent may use your app and open bug issues about it."

// QALooser is the "Looser:" line for the QA tester setting in force going
// from was to now: turning it on (from off, or from a value Mergepace
// can't read, which counts as off). Changing when it runs, or turning it
// off, is never looser. Nil when nothing gets looser.
func QALooser(was, now config.Config) []string {
	if was.QALevel() == config.QAOff && now.QALevel() != config.QAOff {
		return []string{qaOn}
	}
	return nil
}

// ModeName is a mode's name on screen.
func ModeName(mode string) string {
	switch CleanMode(mode) {
	case ModeHandOut:
		return "Hand out work"
	case ModeFull:
		return "Full"
	}
	return "Watch only"
}

// CleanMode is mode as Mergepace uses it: empty is ModeFull, a known
// mode is itself, anything else counts as ModeWatch (fail closed).
func CleanMode(mode string) string {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "":
		return ModeFull
	case ModeWatch, ModeHandOut, ModeFull:
		return m
	}
	return ModeWatch
}

// ModeRank is a mode's place, stricter first: 0 for ModeWatch, 1 for
// ModeHandOut, 2 for ModeFull.
func ModeRank(mode string) int {
	switch CleanMode(mode) {
	case ModeHandOut:
		return 1
	case ModeFull:
		return 2
	}
	return 0
}

// StricterMode is the stricter of a and b.
func StricterMode(a, b string) string {
	if ModeRank(a) <= ModeRank(b) {
		return CleanMode(a)
	}
	return CleanMode(b)
}

// ModeNow is the repository's mode in force (CleanMode of Mode).
func (st Settings) ModeNow() string { return CleanMode(st.Mode) }

// ModeLooser is the "Looser:" lines of a change of mode from from to to:
// what Mergepace will now do that it didn't. None when to is the same or
// stricter.
func ModeLooser(from, to string) []string {
	a, b := ModeRank(from), ModeRank(to)
	var out []string
	if a < 1 && b >= 1 {
		out = append(out, "Looser: Mergepace gives agents tasks and starts them.")
	}
	if a < 2 && b >= 2 {
		out = append(out, "Looser: Mergepace merges the pull requests your rules allow, without asking you.",
			"Looser: Mergepace may, without asking you: give a task to another agent, pause a connection, update a branch, run tests again, or start one more agent for a fix.")
	}
	return out
}

// MaxPauseBy is the longest "paused by" name kept (a login, or who on
// the server).
const MaxPauseBy = 100

// MaxPauseFor is how far ahead a pause's "until" may be.
const MaxPauseFor = 90 * 24 * time.Hour

// Pause is one "Pause everything": who paused, since when and, when they
// picked one, until when (it ends by itself then).
type Pause struct {
	By    string    `json:"by"`
	Since time.Time `json:"since"`
	// Until is when the pause ends by itself; zero: until a person
	// resumes.
	Until time.Time `json:"until,omitempty"`
}

// On reports whether the pause is in force at now: set, and its "until"
// not reached. A nil pause is never on.
func (p *Pause) On(now time.Time) bool {
	return p != nil && (p.Until.IsZero() || now.Before(p.Until))
}

// Ended reports whether the pause was set with an "until" that now has
// reached: it ended by itself.
func (p *Pause) Ended(now time.Time) bool {
	return p != nil && !p.Until.IsZero() && !now.Before(p.Until)
}

// StricterPause is the stricter of two pauses at now (#919): a pause
// that has ended counts as none, a pause with no "until" beats one with
// an "until", and otherwise the later "until" wins. b wins a tie, so a
// is returned only when it is strictly stricter; with neither on, b is
// returned as it is.
func StricterPause(a, b *Pause, now time.Time) *Pause {
	switch {
	case !a.On(now):
		return b
	case !b.On(now):
		return a
	case b.Until.IsZero():
		return b
	case a.Until.IsZero() || a.Until.After(b.Until):
		return a
	}
	return b
}

// clean makes a saved pause readable without ever dropping it: a pause
// is never lost to a value Mergepace can't read (fail closed). A "by"
// that is too long or has control characters is cut or cleared; an
// "until" that isn't after "since" counts as none (until a person
// resumes, the stricter reading).
func (p *Pause) clean() *Pause {
	if p == nil {
		return nil
	}
	c := *p
	c.By = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, c.By))
	for len(c.By) > MaxPauseBy {
		_, n := utf8.DecodeLastRuneInString(c.By)
		c.By = c.By[:len(c.By)-n]
	}
	if !c.Until.IsZero() && !c.Until.After(c.Since) {
		c.Until = time.Time{}
	}
	return &c
}

// MaxStopCommit is the longest commit kept in a MergeStop.
const MaxStopCommit = 40

// MergeStop is one "Stop after a bad merge": the merge that was followed
// by red main, since when, and how it ended.
type MergeStop struct {
	// PR is the pull request whose merge was followed by red main.
	PR int `json:"pr"`
	// Commit is the commit tests failed on (as main_red recorded it).
	Commit string `json:"commit,omitempty"`
	// Since is when main went red after that merge.
	Since time.Time `json:"since"`
	// GreenSince is since when main has been green again; zero while it
	// is red (or not seen green yet).
	GreenSince time.Time `json:"green_since,omitzero"`
	// Ended is when merging went on again; zero while the stop is on.
	// EndedBy is who resumed it (a login), or "" when main stayed green
	// long enough.
	Ended   time.Time `json:"ended,omitzero"`
	EndedBy string    `json:"ended_by,omitempty"`
	// Checked is the newest main_red looked at that wasn't a bad merge,
	// and CheckedPR the pull request it names, so a restart or another
	// server copy doesn't decide it again (by then the merge's event may
	// be gone from the log). Only a red that names a pull request is
	// kept. With no stop before, it is kept on an ended record with no
	// Since, which holds nothing.
	Checked   time.Time `json:"checked,omitzero"`
	CheckedPR int       `json:"checked_pr,omitempty"`
}

// On reports whether the stop holds merges: set and not ended.
func (m *MergeStop) On() bool { return m != nil && m.Ended.IsZero() }

// real reports whether m is a stop after a bad merge, on or ended, not
// only a record of a red that wasn't one (Checked, with no Since), which
// holds nothing. Reset keeps a real one, so a stop a person resumed
// doesn't start again for the same red; a record that holds nothing goes
// with the row, so the repository follows the server's settings again
// (deciding again fails closed).
func (m *MergeStop) real() bool { return m != nil && (m.On() || !m.Since.IsZero()) }

// CheckedNotBad reports whether the main_red at at, naming pull request
// pr, was already looked at and wasn't a bad merge (Checked).
func (m *MergeStop) CheckedNotBad(at time.Time, pr int) bool {
	return m != nil && pr > 0 && !m.Checked.IsZero() && m.Checked.Equal(at) && m.CheckedPR == pr
}

// clean makes a saved stop readable without ever dropping it (fail
// closed): text that is too long or has control characters is cut or
// cleared, and an end before its start counts as not ended.
func (m *MergeStop) clean() *MergeStop {
	if m == nil {
		return nil
	}
	c := *m
	c.Commit = cleanText(c.Commit, MaxStopCommit)
	c.EndedBy = cleanText(c.EndedBy, MaxPauseBy)
	if !c.Ended.IsZero() && c.Ended.Before(c.Since) {
		c.Ended, c.EndedBy = time.Time{}, ""
	}
	return &c
}

// cleanText is s without control or format characters, trimmed and cut
// to at most n bytes on a character boundary.
func cleanText(s string, n int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s))
	for len(s) > n {
		_, k := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-k]
	}
	return s
}

// PausedAt is the repository's pause when it is in force at now, else nil.
func (st Settings) PausedAt(now time.Time) *Pause {
	if st.Paused.On(now) {
		return st.Paused
	}
	return nil
}
