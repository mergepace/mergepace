package dispatch

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/config"
)

// RuleDesign is the rule of the planner start a person's press of "Write a
// design first" makes (#1975, docs/design/designdrafts/README.md, "Who can
// start one, and what is read"): one planner run for one issue that writes
// a design and sends it with propose_change, kind design. Mergepace never
// makes this start on its own: no Decide rule, no timer. It is the same word
// as designdraft.StartRule, which propose_change checks, and as
// prompts.DesignRule, which picks the run's text (TestRuleDesignIsThePromptsRule, and TestDesignRuleIsOneWord in internal/web).
// Its Task is the issue ("#12").
const RuleDesign Rule = "design"

// Limits of what a person's words put in a design start's reason.
const (
	// MaxDesignAsked bounds what the person asked for and answered, in
	// characters.
	MaxDesignAsked = 2000
	// MaxDesignPath bounds a design file's path.
	MaxDesignPath = 200
)

// DesignRequest is a press of "Write a design first".
type DesignRequest struct {
	// Issue is the issue the design is for.
	Issue int
	// Path is, for a next version, the design file's path on the design's
	// branch ("" for the first version).
	Path string
	// Asked is, for a next version, what the person asked for and their
	// answers: text from a person with write access, kept as data.
	Asked string
}

// DesignTask is the task ref of the start for issue: "#12".
func DesignTask(issue int) string { return fmt.Sprintf("#%d", issue) }

const (
	designPathLabel  = "\nPath: "
	designAskedLabel = "\nAsked: "
)

// DesignReason is the reason a design start is told: a fixed sentence, then
// the file's path and the person's words on lines of their own, each on one
// line so what follows a label is exactly that field (ParseDesignReason).
func DesignReason(repo string, req DesignRequest) string {
	b := fmt.Sprintf("Mergepace started you: a person asked for a design for %s in %s.", DesignTask(req.Issue), repo)
	if req.Path != "" {
		b += designPathLabel + req.Path
	}
	if req.Asked != "" {
		b += designAskedLabel + req.Asked
	}
	return b
}

// ParseDesignReason is the path and the words of the person in the reason
// of a design start, as StartDesign wrote them. Anything else reads empty.
func ParseDesignReason(reason string) (path, asked string) {
	i := strings.Index(reason, designAskedLabel)
	head := reason
	if i >= 0 {
		asked = reason[i+len(designAskedLabel):]
		head = reason[:i]
	}
	if j := strings.Index(head, designPathLabel); j >= 0 {
		path = head[j+len(designPathLabel):]
	}
	return oneLine(path, MaxDesignPath), oneLine(asked, MaxDesignAsked)
}

// oneLine is s on one line, at most n characters, with control characters
// dropped.
func oneLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n])
	}
	return s
}

// DesignWorking reports whether one of starts is a design run for issue
// that is still working at now, as SetupWorking says for setup runs.
func DesignWorking(starts []Start, now time.Time, issue int) bool {
	return oneWorking(starts, now, RolePlanner, RuleDesign, DesignTask(issue))
}

// plannerLimit is the planner's daily limit for a planner press: the
// planner runs of the last day that wrote no task (plannerCounts) against
// planner_daily. It stops with SetupBudget when they reach it, and with
// SetupPaused while the planner is off; a press for another role never
// stops here.
func plannerLimit(role Role, f RepoFacts, starts []Start, now time.Time) (SetupResult, bool) {
	if role != RolePlanner {
		return SetupResult{}, false
	}
	if config.PlannerRank(f.PlannerLevel) < config.PlannerRank(config.PlannerQuestions) {
		return SetupResult{Status: SetupPaused, Detail: "The planner is off for this repository, so it writes no design. Turn the planner on in Setup, then press the button again."}, true
	}
	daily := f.PlannerDaily
	if daily < config.MinPlannerDaily || daily > config.MaxPlannerDaily {
		daily = config.DefaultPlannerDaily
	}
	d := &decider{f: Facts{Now: now, RepoFacts: f}}
	used := 0
	for _, s := range starts {
		if isPlannerRule(s) && now.Sub(s.At) < BudgetWindow && d.plannerCounts(s) {
			used++
		}
	}
	if used >= daily {
		return SetupResult{Status: SetupBudget}, true
	}
	return SetupResult{}, false
}

// StartDesign is a person's press of "Write a design first" for one issue:
// one planner run with rule design and the issue as its task, through the
// same start path as the dispatcher's own starts (a connection that serves
// the planner role, the day's budget, planner_daily, usage limits, the
// hourly limit, one record per start). It starts nothing while a design run
// for that issue works, when the day's starts or the planner's are used up,
// when starts are paused, when the planner is off or when no connection can
// take the role: each answer says which, as for StartSetup.
func (r *Runner) StartDesign(ctx context.Context, repo string, req DesignRequest) (SetupResult, error) {
	if req.Issue <= 0 {
		return SetupResult{}, fmt.Errorf("a design start needs the issue's number")
	}
	req.Path, req.Asked = oneLine(req.Path, MaxDesignPath), oneLine(req.Asked, MaxDesignAsked)
	return r.startOne(ctx, repo, oneStart{Role: RolePlanner, Rule: RuleDesign, Task: DesignTask(req.Issue), Reason: DesignReason(repo, req)})
}
