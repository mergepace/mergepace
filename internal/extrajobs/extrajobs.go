// Package extrajobs works out the first setup's "What else should your
// agents do?" (docs/design/defaults/README.md, section 4): which of the
// eight extra jobs (the planner, the AI helper, fixing stuck work, the
// security check, the QA tester, the docs writer, release notes and the
// improver) a repository can be offered, which are on already, what each
// costs and still needs, which are picked in advance, and the one save that
// turns on every picked one.
//
// It reads saved facts only (Facts), holds no server and no HTML, and
// names, lines and costs come from internal/featurelist. What it saves goes
// through a Saver, all of it or none.
package extrajobs

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// Facts are what the rows are worked out from, all of them saved already:
// nothing here is read from the code host.
type Facts struct {
	// Repo is the repository, as owner/name.
	Repo string
	// Config is the repository's settings in force.
	Config config.Config
	// Chain and Server are the levels as saved, for the locks, the
	// "stricter" levels and the "Looser:" lines.
	Chain  levels.Chain
	Server levels.Level
	// Launchers are the repository's connections.
	Launchers []launcher.Launcher
	// TasksGiven: agents are given tasks here. Without it (agents that
	// already open pull requests) only the AI helper's two rows are offered.
	TasksGiven bool
	// HelperChoices are the recovery.helper values this server offers, as
	// the AI helper's panel offers them (rules, hosted, model:<id>).
	HelperChoices []string
	// Deploy is the address of the newest deploy, "" when there is none.
	Deploy string
	// Folders are the folders that hold most of the code, most first.
	Folders []string
}

// Row is one row of the list.
type Row struct {
	featurelist.Offer
	// On: the job is on already, so the row saves nothing.
	On bool
	// Offered: it can be ticked. When it can't, Needs or Locked says why.
	Offered bool
	// Picked: ticked in advance.
	Picked bool
	// Needs is what it still needs before it can be ticked, or, for the QA
	// tester and the docs writer, what has to be given with the tick.
	Needs string
	// Locked says who locked it, or allows only stricter, from above.
	Locked string
	// Agent is the connection that gets the job with the save, "" when one
	// does it already or it needs none.
	Agent string
	// Address is the QA tester's address, filled in from the newest deploy;
	// Folders are the docs writer's, filled in from where the code is.
	Address string
	Folders []string
	// Looser are the "Looser:" lines of ticking it.
	Looser []string
}

// mostFolders is how many folders the docs writer's row fills in.
const mostFolders = 3

// Rows are the rows for a repository, in the design's order. A row that
// can't be offered still says why; with no tasks given out, only the AI
// helper's two rows are listed.
func Rows(f Facts) []Row {
	var out []Row
	for _, o := range featurelist.Offers() {
		if !f.TasksGiven && o.ID != featurelist.OfferHelper && o.Of != featurelist.OfferHelper {
			continue
		}
		out = append(out, f.row(o))
	}
	return out
}

// row is one offer's row.
func (f Facts) row(o featurelist.Offer) Row {
	r := Row{Offer: o, On: f.on(o.ID)}
	if r.On {
		return r
	}
	switch o.ID {
	case featurelist.OfferQA:
		r.Address = strings.TrimSpace(f.Deploy)
		if r.Address == "" {
			r.Needs = "Your app's address: your deploys don't say where it is."
		}
	case featurelist.OfferDocs:
		r.Folders = f.folders()
		if len(r.Folders) == 0 {
			r.Needs = "The folders whose changes need docs."
		}
	}
	pick := Pick{ID: o.ID, Address: r.Address, Folders: r.Folders}
	p, err := f.prepare([]Pick{pick}, false)
	if err != nil {
		if e, ok := err.(*RowError); ok {
			if e.locked {
				r.Locked = e.Why
			} else {
				r.Needs = e.Why
			}
		}
		return r
	}
	r.Offered, r.Looser = true, p.Looser
	for _, j := range p.Jobs {
		r.Agent = j.Was.ID
	}
	r.Picked = f.pickedFirst(o.ID, p)
	return r
}

// pickedFirst is the design's rule for ticking in advance: it runs only when
// something already waits for it, and it never changes code. The planner
// answers questions when a connected agent can do it; the AI helper is
// ticked where the server offers its own model.
func (f Facts) pickedFirst(id string, p Plan) bool {
	switch id {
	case featurelist.OfferPlanner:
		return true // prepare refused it when no connected agent can
	case featurelist.OfferHelper:
		return slices.ContainsFunc(p.Changes, func(c Change) bool { return c.Value == string(recovery.HelperHosted) })
	}
	return false
}

// on reports whether row id's job is on already, as the settings in force
// say. A value Mergepace can't read counts as off, as config reads it.
func (f Facts) on(id string) bool {
	c := f.Config
	switch id {
	case featurelist.OfferPlanner:
		return c.PlannerLevel() != config.PlannerOff
	case featurelist.OfferHelper:
		h, _ := c.RecoveryHelper()
		return h != string(recovery.HelperRules)
	case featurelist.OfferFix:
		return c.RecoveryMode() == string(recovery.ModeFix)
	case featurelist.OfferSecurity:
		return c.SecurityLevel() != config.SecurityOff
	case featurelist.OfferQA:
		return c.QALevel() != config.QAOff
	case featurelist.OfferDocs:
		return c.DocsTasksOn()
	case featurelist.OfferReleaseNotes:
		_, _, on := c.ReleaseNotesEvery()
		return on
	case featurelist.OfferImprover:
		return c.ImproverLevel() != config.ImproverOff
	}
	return false
}

// folders are the docs writer's folders Mergepace found: the first few
// that hold most of the code, each as a folder ("src/").
func (f Facts) folders() []string {
	var out []string
	for _, d := range f.Folders {
		d = strings.Trim(strings.TrimSpace(d), "/")
		if d == "" || d == "." || slices.Contains(out, d+"/") {
			continue
		}
		if out = append(out, d+"/"); len(out) == mostFolders {
			break
		}
	}
	return out
}

// jobRole is the role that does row id's job, for the rows that give an
// agent the job as their panel's own "Turn on" does.
func jobRole(id string) (launcher.Role, bool) {
	switch id {
	case featurelist.OfferSecurity, featurelist.OfferQA:
		if !agentspage.Gives(id) {
			return "", false
		}
		return agentspage.Job(id)
	}
	return "", false
}

// needs is what row id needs from Connections, in the feature's words.
func needs(id string) string {
	o := offerOf(id)
	if f, ok := featurelist.ByID(o.Feature); ok && f.Needs != "" {
		return f.Needs
	}
	return "An agent with this job, under Connections."
}

// offerOf is the row id.
func offerOf(id string) featurelist.Offer {
	offers := featurelist.Offers()
	if i := slices.IndexFunc(offers, func(o featurelist.Offer) bool { return o.ID == id }); i >= 0 {
		return offers[i]
	}
	return featurelist.Offer{}
}
