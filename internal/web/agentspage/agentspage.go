// Package agentspage works out what the Agents page shows (docs/design/lean,
// "Pages": who works here, and how much may they do?) from facts already
// read: which agent does which job, which connection may take one, and what
// each row says. It holds no HTML and no server; internal/web reads the facts,
// checks who may change what, and saves.
package agentspage

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The panels of the page that aren't a job's, by the feature's ID.
const (
	Connections = "connections"
	Add         = "addagent"
	Keys        = "keys"
	Known       = "z_known"
	ReadyMade   = "z_team"
	Builders    = "builders"
	Sorter      = "sorter"
)

// jobs are the features that are an agent's job, with the role that does it.
var jobs = map[string]launcher.Role{
	Builders:    launcher.RoleBuilder,
	"reviewers": launcher.RoleReviewer,
	"planner":   launcher.RolePlanner,
	"security":  launcher.RoleSecurity,
	"qa":        launcher.RoleQA,
	Sorter:      launcher.RoleTriage,
	"improver":  launcher.RoleImprover,
}

// Job is the role that does feature id's job; ok is false for any other
// feature.
func Job(id string) (role launcher.Role, ok bool) {
	role, ok = jobs[id]
	return role, ok
}

// Gives reports whether turning feature id on also gives an agent the job
// ("Who runs it"). The issue sorter's never goes to an agent that is already
// here: it needs one of its own.
func Gives(id string) bool { return id == "qa" || id == "security" }

// Starts reports whether the dispatcher starts role through l. A paused
// connection starts nothing, and an issue sorter runs alone.
func Starts(l launcher.Launcher, role launcher.Role) bool {
	if l.Paused || !l.ServesRole(role) {
		return false
	}
	return role != launcher.RoleTriage || l.TriageOnly()
}

// MayTake are the connections of ls set at repo that have role's job or may
// be given it, those that have it first: not a computer's (its key says what
// it does), not one that starts a single role, not a paused or stopped one,
// not one without an account (its runs couldn't be held to their role), and
// never the issue sorter's, which reads strangers' text and works alone.
func MayTake(ls []launcher.Launcher, repo string, role launcher.Role) []launcher.Launcher {
	var out []launcher.Launcher
	for _, l := range ls {
		if l.Kind == launcher.KindWorker || l.Shared() || !strings.EqualFold(l.Repo, repo) || l.Paused || l.Broken != "" {
			continue
		}
		if !l.ServesRole(role) && (launcher.SingleRoleKind(l.Kind) || strings.TrimSpace(l.RunsAs) == "" || l.ServesRole(launcher.RoleTriage)) {
			continue
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b launcher.Launcher) int {
		switch x, y := a.ServesRole(role), b.ServesRole(role); {
		case x == y:
			return strings.Compare(a.ID, b.ID)
		case x:
			return -1
		}
		return 1
	})
	return out
}

// Give is l with role's job as well.
func Give(l launcher.Launcher, role launcher.Role) launcher.Launcher {
	if !l.ServesRole(role) {
		l.Roles = append(slices.Clone(l.Serves()), role)
	}
	return l
}

// OwnAgent is why an issue sorter must be an agent of its own.
const OwnAgent = "The issue sorter reads text from strangers, so it needs an agent of its own that can only read. Add one under Connections, and leave this one as it is."

// Alone says why a connection that starts had can't start next, "" when it
// can: the issue sorter's job goes only to a connection that has no other,
// and was never given one that writes code or approves it.
func Alone(had, next []launcher.Role) string {
	if slices.Contains(next, launcher.RoleTriage) && (len(next) > 1 || len(had) != 1 || had[0] != launcher.RoleTriage) {
		return OwnAgent
	}
	return ""
}

// Facts are what the rows say beside their setting.
type Facts struct {
	// Read: the agents and connections could be read.
	Read bool
	// Working is how many runs of each job are at work now, Has the jobs
	// some agent or connection does, Off those turned off.
	Working map[launcher.Role]int
	// NoNews is how many more have a task but haven't called for a while.
	NoNews map[launcher.Role]int
	Has    map[launcher.Role]bool
	// Seen: an agent has asked for work here.
	Seen bool
	// Ready is whether an agent can start here, Starts the jobs one can
	// start for now, and Waits those only a paused connection does.
	Ready         Ready
	Starts, Waits map[launcher.Role]bool
	// NoReview is why no code change can merge, "" while a reviewer can
	// approve one or none is asked for (Ready.Reviews).
	NoReview string
	// Now is how many agents may work at once now, and Fewer why that is
	// less than the setting, "" when it isn't.
	Now   int
	Fewer string
	// Connected is how many connections there are, computers included, Paused
	// how many of them are paused, and Stopped how many need a person.
	Connected, Paused, Stopped int
	// Keys is how many access keys work here.
	Keys int
	// Used is what was used in the last 7 days ("401.8M"), "" when it isn't
	// known or not the person's to see.
	Used string
}

// idle are the values of a job or connection that does nothing now.
var idle = []string{"", "Off", "None", waits, paused, "None, only the rules"}

// What a job that is on says while no agent can start for it.
const (
	waits  = "Waits for an agent"
	paused = "Paused"
)

// waiting is which of the two role's job says.
func (f Facts) waiting(role launcher.Role) string {
	if f.Waits[role] {
		return paused
	}
	return waits
}

// Say puts on row, feature id's, what only the page knows: who is at work,
// how many are connected, and that a job is on with nobody to do it.
func (f Facts) Say(id string, row *ui.Row) {
	role, job := Job(id)
	defer func() {
		if works := job || id == "docs" || id == "helper" || id == Connections; works && row.Pill == nil && !slices.Contains(idle, row.Value) {
			row.Tone = ui.ToneOK
		}
	}()
	switch {
	case id == "budget" && f.Used != "":
		row.Line = f.Used + " tokens used in the last 7 days."
	case id == "atonce" && f.Fewer != "":
		row.Line = "Now " + strconv.Itoa(f.Now) + ": " + f.Fewer + "."
	case id == Connections && f.Read:
		row.Value = "None"
		if f.Connected > 0 {
			row.Value = wording.Count(f.Connected, "connection", "connections")
			if f.Paused > 0 {
				row.Value += ", " + strconv.Itoa(f.Paused) + " paused"
			}
		}
		if f.Stopped > 0 {
			row.Pill = &ui.Pill{Text: wording.Count(f.Stopped, "needs you", "need you"), Tone: ui.ToneWarn}
		}
	case id == Keys:
		row.Value = "None"
		if f.Keys > 0 {
			row.Value = wording.Count(f.Keys, "key", "keys")
		}
	case !job || !f.Read:
	case id == Builders || id == "reviewers":
		switch n, silent := f.Working[role], f.NoNews[role]; {
		case n > 0 && silent > 0:
			row.Value = strconv.Itoa(n) + " working, " + strconv.Itoa(silent) + " with no news"
		case silent > 0:
			row.Value = strconv.Itoa(silent) + " with no news"
		case n > 0:
			row.Value = strconv.Itoa(n) + " working"
		case f.Starts[role]:
			row.Value = "On"
		default:
			row.Value = f.waiting(role)
		}
		if f.NoReview != "" && id != Builders {
			row.Line, row.Tone = strings.TrimSpace(row.Line+" "+f.NoReview), ui.ToneWarn
		}
	case row.Value != "Off" && !f.Has[role]:
		row.Pill = &ui.Pill{Text: f.waiting(role), Tone: ui.ToneWarn}
	}
}

// parts are the #parts of the page as it was before, with the panel each is
// in now.
var parts = map[string]string{
	"yours": Builders, "how-much": "atonce", "how-agents-start": Connections, "team": ReadyMade, "add": Add, "keys": Keys,
}

// PartLinks is where each old #part of the page leads now, as JSON, for the
// page at address page: only the browser knows a link's #part. A connection's
// own, "launcher-" and its ID, leads to Connections.
func PartLinks(page string, ls []launcher.Launcher) string {
	to := map[string]string{}
	for part, panel := range parts {
		to[part] = page + "?open=" + panel
	}
	for _, l := range ls {
		to["launcher-"+l.ID] = page + "?open=" + Connections + "#launcher-" + l.ID
	}
	b, _ := json.Marshal(to) // a map of strings always can
	return string(b)
}

// Nobody reports whether no agent is connected here yet.
func (f Facts) Nobody() bool { return f.Read && f.Connected == 0 && len(f.Has) == 0 && !f.Seen }
