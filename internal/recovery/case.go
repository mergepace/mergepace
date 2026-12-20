package recovery

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Instructions is the fixed text a helper gets with every case. It is the
// same for every helper and every repository.
const Instructions = `You help a team of coding agents that has stopped moving.
Read the case: what is stuck, the repository's state, its connections and recent starts.
Work out the most likely cause, then pick the one action from the list that fixes it first.
Pick ask_person when no action fits, when you are unsure, or when a person must decide.
Answer with one JSON object and nothing else:
{"cause": "plain words, at most 2 sentences", "action": "<an action from the list>", "target": "<its target, as listed>", "sure": "high|medium|low"}`

// Case is what a helper reads: only Mergepace's own facts, in its own
// words.
type Case struct {
	At          time.Time   `json:"at"`
	Stuck       []CaseLine  `json:"stuck"`
	Repository  []string    `json:"repository"`
	Connections []string    `json:"connections,omitempty"`
	Starts      []string    `json:"starts,omitempty"`
	Actions     []Candidate `json:"actions"`
	// Cut is how many older lines were left out to keep the case small.
	Cut int `json:"cut,omitempty"`
}

// CaseLine is one stuck thing.
type CaseLine struct {
	What string `json:"what"`
	Ref  string `json:"ref,omitempty"`
	For  string `json:"for"`
}

// kindWords are the fixed words for each stuck kind and watchdog
// invariant. A kind not listed reads "stuck (<kind>)" when it is a plain
// token.
var kindWords = func() map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(kindTable), "\n") {
		k, v, _ := strings.Cut(l, "|")
		m[k] = v
	}
	return m
}()

// kindTable is one "kind|words" line per stuck kind.
const kindTable = `
review_waiting|waits for a review
review_not_started|no reviewer started
changes_not_fixed|requested changes not made
changes_unchecked|a change request couldn't be checked
failing_not_fixed|tests fail and nobody fixes them
approved_not_merged|approved but not merged
merge_failed|merge failed
start_blocked|agents can't be started
merge_conflict|has a merge conflict
claim_quiet|the agent holding the task went quiet
no_agent|work waits and no agent works
waiting_done|waits for something already done
main_red|tests fail on main
no_merges|nothing merged for a long time
held|new work is held back
ci_not_started|CI doesn't start
ci_stopped|CI stopped before finishing
flaky_test|a test fails at random
review_not_counted|a review doesn't count
no_changes|a fix pushed nothing
send_back_rounds|sent back many times
pull_blocks_tasks|blocks other tasks
checks_missing|required checks are missing
behind_main|behind main
handoff_pending|a hand-off is waiting
idle_team|ready tasks wait and no agent works
unnamed_hold|starts are held with no reason
merge_stop_stale|merges stay stopped after main turned green
starts_found_nothing|starts find no task
failing_no_fixer|tests fail and no fixer is coming
needs_answer|a question waits for a person's answer
question_settled|a question was answered but its label stays
paths_unread|a task's Paths line can't be read
waiting_not_task|a task waits for issues that aren't tasks
task_done_elsewhere|its task was already done by another pull request
issue_done_elsewhere|already fixed by a merged pull request but still open
abandoned_draft|an agent's draft nobody works on
ci_not_its_own|fails only in tests that aren't its own
no_ci|no CI runs
`

// personOnly are the stuck kinds no safe action can clear: only a person
// can (answer a question, remove a label, fix a Paths line, close an
// issue or pull request). Their Why and Fix already say what to do, so a
// helper adds nothing.
var personOnly = map[string]bool{
	"needs_answer":         true,
	"question_settled":     true,
	"paths_unread":         true,
	"waiting_not_task":     true,
	"issue_done_elsewhere": true,
	"task_done_elsewhere":  true,
}

// PersonOnly reports whether only a person can clear a stuck thing of
// this kind.
func PersonOnly(kind string) bool { return personOnly[kind] }

// AllPersonOnly reports whether f has stuck things and every one is a
// person's alone: then no helper is asked (the rules tell), and no
// model check is counted. A watchdog finding is never a person's alone.
func AllPersonOnly(f Facts) bool {
	if len(f.Items) == 0 || len(f.Findings) > 0 {
		return false
	}
	for _, it := range f.Items {
		if !PersonOnly(it.Kind) {
			return false
		}
	}
	return true
}

func kindText(k string) string {
	if w, ok := kindWords[k]; ok {
		return w
	}
	if k = cleanToken(k); k != "" {
		return "stuck (" + k + ")"
	}
	return "stuck"
}

func ago(now, t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	d := max(now.Sub(t), 0)
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%d h %d min", int(d/time.Hour), int(d/time.Minute)%60)
	}
	return fmt.Sprintf("%d min", int(d/time.Minute))
}

// BuildCase builds the case for f. It carries only kinds, numbered refs,
// counts, durations and fixed words, and the safe actions that apply. It
// is cut to MaxCaseBytes, oldest starts first, then the least urgent
// stuck lines.
func BuildCase(f Facts) Case {
	c := Case{At: f.Now.UTC()}
	for _, it := range f.Items {
		c.Stuck = append(c.Stuck, CaseLine{What: kindText(it.Kind), Ref: cleanRef(it.Ref), For: ago(f.Now, it.Since)})
	}
	for _, x := range f.Findings {
		what := kindText(x.Invariant)
		if x.Tried {
			what += "; the usual fix was tried and didn't help"
		}
		c.Stuck = append(c.Stuck, CaseLine{What: what, Ref: cleanRef(x.Ref), For: ago(f.Now, x.Since)})
	}
	if f.MainRed {
		c.Repository = append(c.Repository, "main: tests failing for "+ago(f.Now, f.MainRedSince))
	} else {
		c.Repository = append(c.Repository, "main: tests passing")
	}
	if f.MergeStop {
		c.Repository = append(c.Repository, "merges: stopped after a bad merge")
	}
	c.Repository = append(c.Repository,
		fmt.Sprintf("agents: %d working, pace wants %d", f.Working, f.Target),
		fmt.Sprintf("starts today: %d of %d", f.StartsToday, f.StartBudget))
	for _, h := range f.Holds {
		if r, why := cleanRef(h.Ref), cleanToken(h.Reason); r != "" && why != "" {
			c.Repository = append(c.Repository, fmt.Sprintf("hold: %s (%s)", r, why))
		}
	}
	for _, cl := range f.Claims {
		if r := cleanRef(cl.Ref); r != "" {
			s := fmt.Sprintf("claim: %s by connection %d, last heard %s ago", r, cl.Conn, ago(f.Now, cl.LastCall))
			if cl.Quiet {
				s += " (quiet)"
			}
			c.Repository = append(c.Repository, s)
		}
	}
	for _, cn := range f.Connections {
		s := fmt.Sprintf("connection %d", cn.Num)
		if k := cleanToken(cn.Kind); k != "" {
			s += " (" + k + ")"
		}
		switch {
		case cn.Paused:
			s += ": paused"
		case cn.Silent:
			s += ": silent"
		default:
			s += ": on"
		}
		var ends []string
		for _, e := range cn.LastEnds {
			if e = cleanEnd(e); e != "" {
				ends = append(ends, string(e))
			}
		}
		if len(ends) > 0 {
			s += "; last starts: " + strings.Join(ends, ", ")
		}
		c.Connections = append(c.Connections, s)
	}
	for _, st := range f.Starts {
		s := cleanToken(st.Role)
		if s == "" {
			s = "agent"
		}
		if r := cleanRef(st.Ref); r != "" {
			s += " on " + r
		}
		s += fmt.Sprintf(" by connection %d, %s ago", st.Conn, ago(f.Now, st.At))
		if e := cleanEnd(st.End); e != "" {
			s += fmt.Sprintf(": %s after %d min", e, int(st.Ran/time.Minute))
		}
		c.Starts = append(c.Starts, s)
	}
	c.Actions = SafeActions(f)
	for len(c.Render()) > MaxCaseBytes {
		switch {
		case len(c.Starts) > 0:
			c.Starts = c.Starts[:len(c.Starts)-1]
		case len(c.Connections) > 1:
			c.Connections = c.Connections[:len(c.Connections)-1]
		case len(c.Stuck) > 1:
			c.Stuck = c.Stuck[:len(c.Stuck)-1]
		case len(c.Repository) > 2:
			c.Repository = c.Repository[:len(c.Repository)-1]
		default:
			return c
		}
		c.Cut++
	}
	return c
}

// Render is the case as plain text for a model helper.
func (c Case) Render() string {
	var b strings.Builder
	b.WriteString("Stuck now (most urgent first):\n")
	if len(c.Stuck) == 0 {
		b.WriteString("- nothing\n")
	}
	for _, l := range c.Stuck {
		ref := ""
		if l.Ref != "" {
			ref = " · " + l.Ref
		}
		fmt.Fprintf(&b, "- %s%s · for %s\n", l.What, ref, l.For)
	}
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		b.WriteString("\n" + title + ":\n")
		for _, l := range lines {
			b.WriteString("- " + l + "\n")
		}
	}
	section("Repository", c.Repository)
	section("Connections", c.Connections)
	section("Recent starts (newest first)", c.Starts)
	b.WriteString("\nActions you may pick (exactly as written):\n")
	for _, a := range c.Actions {
		if a.Target == "" {
			fmt.Fprintf(&b, "- action %s\n", a.Action)
			continue
		}
		fmt.Fprintf(&b, "- action %s, target %s (for %s)\n", a.Action, a.Target, a.For)
	}
	if c.Cut > 0 {
		fmt.Fprintf(&b, "\n(%d older lines were left out.)\n", c.Cut)
	}
	return b.String()
}

// JSON is the case as one JSON object. start_info gives an agent helper
// the case as Render's text (SaveRecoveryCase keeps that), not this.
func (c Case) JSON() []byte {
	b, _ := json.Marshal(c) // only strings, numbers and times: never fails
	return b
}
