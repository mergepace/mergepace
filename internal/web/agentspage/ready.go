package agentspage

import (
	"github.com/mergepace/mergepace/internal/usage"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Ready is whether Mergepace can start an agent in a repository, from its
// connections: the one answer Today, Work, Agents and Merging give.
type Ready struct {
	// Known: the connections could be read. Else nothing is said about them.
	Known bool
	// Can: a connection that isn't paused starts agents.
	Can bool
	// Paused are the connections that start agents once resumed.
	Paused []launcher.Launcher
	// ByHand: an agent someone started has asked for work here lately, so
	// the work goes on though nothing starts one.
	ByHand bool
	// Since is since when no agent has asked for work while tasks wait
	// (AskedSince); "" while one asked lately or no task waits.
	Since string
}

// AskedFor is how long tasks may wait with no agent asking for work before
// the pages say that none has.
const AskedFor = 24 * time.Hour

// AskedSince is the day an agent last asked for work, at, once that is
// AskedFor ago: "Thursday" within the last week, else "12 December". "" before
// that, and when none is known to have asked.
func AskedSince(at, now time.Time) string {
	switch ago := now.Sub(at); {
	case at.IsZero() || ago < AskedFor:
		return ""
	case ago < 7*24*time.Hour:
		return at.UTC().Format("Monday")
	}
	return at.UTC().Format("2 January")
}

// ReadyOf is Ready for the connections ls; read is whether they could be read.
func ReadyOf(ls []launcher.Launcher, read bool) Ready {
	r := Ready{Known: read}
	for _, l := range ls {
		if l.Paused {
			r.Paused = append(r.Paused, l)
		} else {
			r.Can = true
		}
	}
	return r
}

// Stuck reports whether work waits for that: no agent comes by itself either,
// or someone paused what starts them.
func (r Ready) Stuck() bool { return r.Nobody() && (r.Held() || !r.ByHand) }

// Nobody reports whether nothing here can start an agent now.
func (r Ready) Nobody() bool { return r.Known && !r.Can }

// Held reports whether that is only because the connections are paused.
func (r Ready) Held() bool { return r.Nobody() && len(r.Paused) > 0 }

// Fewer is why now agents may work at once and not the most that is set, ""
// when no less than that may: the same words on Today and Agents. why is the
// pace's own reason, most 0 while it isn't known.
func Fewer(now, most int, why string) string {
	why = strings.TrimSuffix(why, ".")
	switch {
	case now <= 0 || why == "":
		return ""
	case !pace.Raises(why):
		return why
	case now >= most:
		return ""
	}
	return "Mergepace adds one at a time while changes merge on time, up to " + strconv.Itoa(most) + " for now"
}

// Title says so, "" while an agent can start or it isn't known.
func (r Ready) Title() string { title, _ := r.words(); return title }

// Line is the sentence after Title.
func (r Ready) Line() string { _, line := r.words(); return line }

// ConnectLine is what connecting an agent gives. Not every agent can be
// started: one in a chat app is told to take a task.
const ConnectLine = "Connect a routine, a computer or your CI, and Mergepace starts it when there is work. In a chat app, you tell it to take a task."

func (r Ready) words() (title, line string) {
	switch {
	case !r.Nobody():
		return "", ""
	case len(r.Paused) == 1:
		return "The connection that starts agents is paused", "No agent starts until it is resumed."
	case r.Held():
		return "All connections are paused", "Every connection that starts agents is paused, so no agent starts until one is resumed."
	case r.Since != "":
		return "No agent has asked for work since " + r.Since, "Tasks wait, and nothing here starts an agent by itself. " + ConnectLine
	case r.ByHand:
		return "Nothing here starts an agent by itself", "An agent you start still gets its next task. " + ConnectLine
	}
	return "No agent is connected", ConnectLine
}

// Action is the one press that helps on the page of the repository at base
// ("/r/acme/app"), nil while an agent can start: Connect an agent, or Resume.
// admin may resume the repository's own connection right away; any other
// press opens Connections, where each one says who paused it and who can
// resume it.
func (r Ready) Action(base string, admin bool) *ui.Action {
	open := func(label, id string) *ui.Action {
		return &ui.Action{Label: label, Href: base + "/agents?open=" + id, Primary: true}
	}
	switch {
	case !r.Nobody():
		return nil
	case !r.Held():
		return open("Connect an agent", Add)
	case admin && len(r.Paused) == 1 && !r.Paused[0].Shared():
		return &ui.Action{Label: "Resume", Post: base + "/agents/launcher-resume", Fields: []ui.Field{{Name: "launcher", Value: r.Paused[0].ID}},
			Plain: true, Primary: true, Aria: "Resume the connection that starts agents"}
	}
	return open("Resume", Connections)
}

// Reviews is who approves code changes while no reviewer agent can, "" when a reviewer can start or
// none is asked for (asked: the merge rules want an agent's review): the
// same words on Agents and Merging. ls are the connections, and here whether
// a reviewer comes by itself.
func (r Ready) Reviews(asked bool, ls []launcher.Launcher, here bool) string {
	if !asked || !r.Known || here || slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return Starts(l, launcher.RoleReviewer) }) {
		return ""
	}
	if slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return l.ServesRole(launcher.RoleReviewer) }) {
		return "The reviewer agent is paused. Until you resume it, a person approves each change your rules want reviewed."
	}
	return "No reviewer agent is connected. Until there is one, a person approves each change your rules want reviewed."
}

// BudgetNote goes under the budget's box: what the last 7 days came to and how
// each kind of text is counted, with the weights the code really uses. "" when
// used isn't known.
func BudgetNote(used string) string {
	if used == "" {
		return ""
	}
	w := usage.DefaultWeights()
	return "You used " + used + " in the last 7 days. Text an agent writes counts " + weightWords(w.Written) +
		", text it reads again counts " + weightWords(w.CacheRead) + "."
}

// weightWords says a weight in words: 5 as "5 times", 0.1 as "a tenth".
func weightWords(w float64) string {
	if w > 0 && w < 1 && 1/w == float64(int(1/w+0.5)) {
		if n := int(1/w + 0.5); n == 10 {
			return "a tenth"
		}
	}
	return strconv.FormatFloat(w, 'f', -1, 64) + " times"
}
