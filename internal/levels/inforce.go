package levels

import (
	"cmp"
	"reflect"

	"github.com/mergepace/mergepace/internal/config"
)

// Two looks at the settings in force for weak spots
// (docs/design/weakspots): both name settings, never a value.

// Moves says which way each number or yes-or-no in force in eff was moved
// from the server's base: "up", "down", "on" or "off" by setting. A
// setting of another sort has no direction, and one equal to the server's
// isn't moved.
func Moves(base config.Config, eff Effective) map[Setting]string {
	server := values(base, nil)
	out := map[Setting]string{}
	for _, d := range defs {
		r := eff.Get(d.Setting)
		from, ok := server[d.Setting]
		if !r.Set || !ok || d.Setting == StartsPaused { // a pause isn't a default
			continue
		}
		switch to := r.Value.(type) {
		case int:
			if f, ok := from.(int); ok && f != to {
				out[d.Setting] = way(cmp.Compare(to, f), "up", "down")
			}
		case float64:
			if f, ok := from.(float64); ok && f != to {
				out[d.Setting] = way(cmp.Compare(to, f), "up", "down")
			}
		case bool:
			if f, ok := from.(bool); ok && f != to {
				out[d.Setting] = either(to, "on", "off")
			}
		}
	}
	return out
}

func way(c int, up, down string) string { return either(c > 0, up, down) }

func either(yes bool, a, b string) string {
	if yes {
		return a
	}
	return b
}

// readAtLevels are the settings whose readers ask the levels themselves, or
// join them with something on the way, so the config the rest of the engine
// reads doesn't hold them as they are: NoEffect leaves them out. A setting
// in neither is found by TestEveryLevelSettingIsCompared.
var readAtLevels = map[Setting]bool{Instructions: true, RepoFiles: true, ReviewParallel: true, MaxOpenTasks: true, MaxWaiting: true,
	SkillsOnly: true, StartsPaused: true, Reviewers: true, RiskyFiles: true, RiskyFoundOff: true, Merge: true, AgentDetection: true,
	BranchTypes: true, PRChecklist: true, Mode: true, PlannerSkipLimit: true, OneAtATime: true, Security: true, Triage: true,
	AboutCode: true, SaveWork: true, LeftoverBranches: true, SuggestionsApply: true, SuggestionsRanges: true, RecoveryMode: true, RecoveryHelper: true, RecoveryAfter: true,
	RecoveryActions: true, RecoveryChecks: true, AppErrorsAct: true, AppErrorsTasksIn: true, AppErrorsHelperSees: true,
	PlannerTasks: true, MustReadNotReceived: true, UsageBudgets: true, RunMinutes: true, RunUsage: true, RunReviews: true,
	RunTasks: true, ReviewRounds: true, QuietHours: true, BiggestTask: true, PlanLimit: true, UseLeftover: true, // Effective.Limits
	AgentRules: true, References: true, Kinds: true} // Kinds: levels add up, and its reader comes later (#1232)

// ReadAtLevels says whether s is one of them.
func ReadAtLevels(s Setting) bool { return readAtLevels[s] }

// NoEffect lists the settings in force in eff that cfg, the config the
// engine reads, doesn't hold as they are, and those it compared.
func NoEffect(eff Effective, cfg config.Config) (differ, compared []Setting) {
	read := values(cfg, nil)
	for _, d := range defs {
		r := eff.Get(d.Setting)
		if !r.Set || readAtLevels[d.Setting] {
			continue
		}
		compared = append(compared, d.Setting)
		v, ok := read[d.Setting]
		if ok && !sameValue(r.Value, true, v, true) || !ok && !reflect.ValueOf(r.Value).IsZero() {
			differ = append(differ, d.Setting)
		}
	}
	return differ, compared
}
