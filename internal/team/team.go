// Package team holds the answers of Agents › "Who works here" (ui design,
// "Presets (what each choice sets)"): Just me, Small team and Full team,
// the roles, planner and improver each sets, which one the settings in
// force match (else Custom), and what applying one changes, with its
// "Looser:" lines computed from that change. Give does the same for the
// planner or the improver alone (the first setup's "What else should your
// agents do?", internal/extrajobs).
//
// It sets roles only: who may merge has one home, Rules (#3066), so an
// answer never touches the merge rules. It changes the planner, the
// improver and the roles of launchers that can serve several roles. It
// never gives a worker or start event launcher (one role each) another
// role, never takes a role away, never turns the status issue on, and
// never sets anything hidden at launch (usage guard, ideas, digest,
// follow-ups collected, conflict fixes, docs tasks, release notes, QA
// tester, security reviewer, triage).
package team

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// Answer is one answer to "Your team".
type Answer string

// The answers.
const (
	// JustMe: builders only; planner and improver off.
	JustMe Answer = "just_me"
	// SmallTeam: builders, reviewers and a planner that answers questions.
	SmallTeam Answer = "small_team"
	// FullTeam: Small team, with a planner that writes tasks and an
	// improver every 6 hours.
	FullTeam Answer = "full_team"
	// Custom: the settings differ from every answer. It keeps the current
	// values and can't be applied.
	Custom Answer = "custom"
)

// Answers are the answers that can be applied, in the order the screen
// shows them.
var Answers = []Answer{JustMe, SmallTeam, FullTeam}

// Title is the answer's name on screen.
func (a Answer) Title() string {
	switch a {
	case JustMe:
		return "Just me"
	case SmallTeam:
		return "Small team"
	case FullTeam:
		return "Full team"
	}
	return "Custom"
}

// Known reports whether a is one of Answers.
func Known(a Answer) bool { return slices.Contains(Answers, a) }

// want is what an answer sets.
type want struct {
	planner  string
	improver string
	roles    []launcher.Role
}

// wants is what answer a sets: the design's table.
func wants(a Answer) (want, bool) {
	switch a {
	case JustMe:
		return want{planner: config.PlannerOff, improver: config.ImproverOff,
			roles: []launcher.Role{launcher.RoleBuilder}}, true
	case SmallTeam:
		return want{planner: config.PlannerQuestions, improver: config.ImproverOff,
			roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner}}, true
	case FullTeam:
		return want{planner: config.PlannerAll, improver: config.ImproverEvery6Hours,
			roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner, launcher.RoleImprover}}, true
	}
	return want{}, false
}

// Roles are the roles an answer needs agents for; nil for Custom.
func Roles(a Answer) []launcher.Role {
	w, _ := wants(a)
	return slices.Clone(w.roles)
}

// InForce is the answer c (the settings in force) matches: its planner and
// improver are the answer's. A value Mergepace can't read counts as the
// strictest (off), as config reads it. Custom when it matches none. The
// merge rules don't decide it, and launchers don't either: a role with no
// agent shows on the agent plan, the answer stays.
func InForce(c config.Config) Answer {
	for _, a := range Answers {
		w, _ := wants(a)
		if c.PlannerLevel() == w.planner && c.ImproverLevel() == w.improver {
			return a
		}
	}
	return Custom
}

// Change is one setting an answer changes, in words.
type Change struct {
	Setting string // "Planner agent", "Improver agent", or "Launcher <id>"
	Was     string
	Now     string
}

// Plan is what applying an answer does.
type Plan struct {
	Answer Answer
	// Config is the settings in force with the answer's applied: the
	// planner and improver; everything else as it was.
	Config config.Config
	// Launchers are the launchers whose roles change, with their new
	// roles; the others are left out.
	Launchers []launcher.Launcher
	// Changes are the settings that change, in order: planner, improver,
	// then each launcher.
	Changes []Change
	// Looser are the "Looser:" lines of the change, computed from it:
	// empty when nothing gets looser.
	Looser []string
}

// Apply is what applying answer a to c (the settings in force) and ls (the
// repository's launchers) changes. It errors for Custom or an answer it
// doesn't know. The merge rules are never changed.
//
// Each launcher that can serve several roles and already starts builders
// gains the roles the answer needs that it doesn't serve; no role is ever
// taken away, and a worker or start event launcher is never changed.
//
// The "Looser:" lines come from the change, never from the answer's size:
// the planner's and improver's (settings.PlannerLooser, ImproverLooser),
// and one per launcher gaining a role, naming whose approvals would start
// to count when the role is reviewer.
func Apply(c config.Config, ls []launcher.Launcher, a Answer) (Plan, error) {
	w, ok := wants(a)
	if !ok {
		return Plan{}, fmt.Errorf("pick Just me, Small team or Full team (not %q)", string(a))
	}
	return apply(c, ls, a, w), nil
}

// Give is what turning the planner to planner and the improver to improver
// does, one of them alone or both, as Apply does for an answer: the
// launchers that can serve several roles and already start builders gain
// the planner's role, the improver's, or both, when the value turns it on.
// An empty value leaves that one as it is. Plan.Answer is what c matches
// afterwards. Nothing is ever taken away, and the merge rules aren't
// touched. It errors for a value config doesn't know.
func Give(c config.Config, ls []launcher.Launcher, planner, improver string) (Plan, error) {
	w := want{planner: c.Planner, improver: c.Improver}
	for _, r := range []struct {
		v, what, off string
		known        func(string) bool
		clean        func(string) string
		into         *string
		role         launcher.Role
	}{
		{planner, "planner", config.PlannerOff, config.KnownPlanner, config.CleanPlanner, &w.planner, launcher.RolePlanner},
		{improver, "improver", config.ImproverOff, config.KnownImprover, config.CleanImprover, &w.improver, launcher.RoleImprover},
	} {
		if r.v == "" {
			continue
		}
		if !r.known(r.v) {
			return Plan{}, fmt.Errorf("the %s can't be %q", r.what, r.v)
		}
		if *r.into = r.clean(r.v); *r.into != r.off {
			w.roles = append(w.roles, r.role)
		}
	}
	p := apply(c, ls, Custom, w)
	p.Answer = InForce(p.Config)
	return p, nil
}

// apply is Apply's plan for w, the values answer a sets.
func apply(c config.Config, ls []launcher.Launcher, a Answer, w want) Plan {
	p := Plan{Answer: a, Config: c}

	// Planner and improver.
	p.Config.Planner, p.Config.Improver = w.planner, w.improver
	if was := plannerShown(c.Planner); was != plannerLabel(w.planner) {
		p.Changes = append(p.Changes, Change{"Planner agent", was, plannerLabel(w.planner)})
	}
	if was := improverShown(c.Improver); was != improverLabel(w.improver) {
		p.Changes = append(p.Changes, Change{"Improver agent", was, improverLabel(w.improver)})
	}
	p.Looser = append(p.Looser, settings.PlannerLooser(c, p.Config)...)
	p.Looser = append(p.Looser, settings.ImproverLooser(c, p.Config)...)

	// Launchers' roles.
	for _, l := range ls {
		if launcher.SingleRoleKind(l.Kind) || !l.ServesRole(launcher.RoleBuilder) {
			continue
		}
		var add []launcher.Role
		for _, r := range w.roles {
			if !l.ServesRole(r) {
				add = append(add, r)
			}
		}
		if len(add) == 0 {
			continue
		}
		was := l.Serves()
		l.Roles = append(slices.Clone(was), add...)
		p.Launchers = append(p.Launchers, l)
		p.Changes = append(p.Changes, Change{"Launcher " + l.ID, roleNames(was), roleNames(l.Roles)})
		for _, r := range add {
			p.Looser = append(p.Looser, RoleLooser(l, r))
		}
	}
	return p
}

// RoleLooser is the "Looser:" line of launcher l gaining role r.
func RoleLooser(l launcher.Launcher, r launcher.Role) string {
	if r != launcher.RoleReviewer {
		return fmt.Sprintf("Looser: launcher %s also starts the %s agent.", l.ID, r)
	}
	who := l.RunsAs
	if who == "" {
		who = l.CreatedBy
	}
	if who == "" {
		return fmt.Sprintf("Looser: launcher %s also starts reviewer agents, and their approvals would start to count for the merge rules.", l.ID)
	}
	return fmt.Sprintf("Looser: launcher %s also starts reviewer agents, and their approvals, as %s, would start to count for the merge rules.", l.ID, who)
}

// unreadable is how a saved value Mergepace can't read shows.
const unreadable = "a value Mergepace can't read (counts as Off)"

// plannerShown is the planner value v as it shows in a Change: its name,
// or unreadable for a value Mergepace can't read. Empty is off.
func plannerShown(v string) string {
	if strings.TrimSpace(v) != "" && !config.KnownPlanner(v) {
		return unreadable
	}
	return plannerLabel(config.CleanPlanner(v))
}

func plannerLabel(v string) string {
	switch v {
	case config.PlannerQuestions:
		return "Answer questions"
	case config.PlannerQuestionsAndPlans:
		return "Questions and plans"
	case config.PlannerAll:
		return "Everything"
	}
	return "Off"
}

// improverShown is plannerShown for the improver.
func improverShown(v string) string {
	if strings.TrimSpace(v) != "" && !config.KnownImprover(v) {
		return unreadable
	}
	return improverLabel(config.CleanImprover(v))
}

func improverLabel(v string) string {
	switch v {
	case config.ImproverOnceADay:
		return "Once a day"
	case config.ImproverEvery6Hours:
		return "Every 6 hours"
	}
	return "Off"
}

func roleNames(rs []launcher.Role) string {
	s := make([]string, len(rs))
	for i, r := range rs {
		s[i] = string(r)
	}
	return strings.Join(s, ", ")
}
