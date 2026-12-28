package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// "How much can agents use?" (launch design, #708): one choice on Setup and
// on the Agents tab that sets the most agents at once, the agent starts a
// day and the reviewers at once together (settings.UsagePresets). It is
// posted to /r/{owner}/{name}/agents/usage with the preset, the version the
// page showed (usageVersion) and where to go back to. A looser preset lists
// what gets looser first ("Looser:") and saves only once the yes button sends the
// same version back with confirm; a stricter one saves at once. Only admins
// (asked fresh) change it.

// startedNow is the runs Mergepace started in a repository that still
// run (route.RunningAgents, as the Overview counts them, #1879), read once
// per Agents page, with each start as saved by its lowercased ID.
type startedNow struct {
	runs []route.RunningAgent
	byID map[string]launcher.Start
}

// runningStarts reads repo's started runs that still run, against the
// claims held now. Nothing while the starts can't be read.
func (s *Server) runningStarts(ctx context.Context, repo string, now time.Time) startedNow {
	ctx, cancel := context.WithTimeout(ctx, agentsSeenWait)
	defer cancel()
	recent, starts, ok := s.recentStarts(ctx, repo)
	if !ok {
		return startedNow{}
	}
	var leases []lease.Lease
	if s.Router != nil && s.Router.Leases != nil {
		leases = s.Router.Leases.Active(repo, now)
	}
	byID := make(map[string]launcher.Start, len(recent))
	for _, r := range recent {
		byID[strings.ToLower(r.ID)] = r
	}
	return startedNow{runs: route.RunningAgents(leases, starts, now), byID: byID}
}

// runStartID is the start ID of a run Mergepace started that still runs:
// its StartID, or its name for a run that holds no claim; "" when neither
// is one.
func runStartID(r route.RunningAgent) string {
	for _, id := range []string{r.StartID, r.Name} {
		if id = strings.ToLower(strings.TrimSpace(id)); validStartID(id) {
			return id
		}
	}
	return ""
}

// startedRuns is, by the name of the agent seen each is, the runs in
// running that called in and hold no claim, oldest first.
// A run is the agent seen whose name ends in its start ID ("reviewer-s-…",
// launcher.StartIDFromAgent), else the agent seen that last called in with
// it (starts, by name: AgentStarts, #1966). Only for a run neither names,
// and only among agents whose name carries no start ID and whose saved
// start isn't another run still running, it is the agent seen that last
// came from its launcher (launchers, NoteAgentLauncher) and called since
// the run first did, the latest such; a run that matches none counts on
// the Overview only. An agent already holding a claim shows that instead.
func startedRuns(running startedNow, seen []agents.Agent, launchers, starts map[string]string, held map[string][]lease.Lease) map[string][]route.RunningAgent {
	if len(running.runs) == 0 {
		return nil
	}
	byID := running.byID
	byStart := map[string]string{} // start ID → the agent named with it, or that saved it
	saved := map[string]string{}   // agent → the start ID it saved (lower case)
	for _, a := range seen {
		if id := strings.ToLower(strings.TrimSpace(starts[a.Name])); id != "" {
			saved[a.Name] = id
			byStart[id] = a.Name
		}
	}
	for _, a := range seen {
		if _, id, ok := launcher.StartIDFromAgent(a.Name); ok {
			byStart[id] = a.Name // the name wins over a saved start
		}
	}
	// The runs still running that called in: an agent whose saved start
	// is one of them is that run, not another's guess.
	live := map[string]bool{}
	for _, r := range running.runs {
		if _, ok := byID[strings.ToLower(r.Name)]; ok && r.State == route.AgentWorking {
			live[strings.ToLower(r.Name)] = true
		}
	}
	out := map[string][]route.RunningAgent{}
	for _, r := range running.runs {
		id := strings.ToLower(r.Name)
		st, ok := byID[id]
		if r.State != route.AgentWorking || !ok {
			continue // a claim (its own row), or a run not called in yet
		}
		if name, ok := byStart[id]; ok {
			if len(held[name]) == 0 {
				out[name] = append(out[name], r)
			}
			continue
		}
		if st.LauncherID == "" {
			continue
		}
		var who *agents.Agent
		for i, a := range seen {
			if a.Via != agents.ViaStart || launchers[a.Name] != st.LauncherID || len(held[a.Name]) > 0 {
				continue
			}
			if _, _, named := launcher.StartIDFromAgent(a.Name); named {
				continue // named for another run (or matched above)
			}
			if live[saved[a.Name]] {
				continue // it is another run, matched above
			}
			if a.LastSeen.Before(st.CalledIn.Add(-agents.NoteEvery)) {
				continue // its last call was before this run's first
			}
			if who == nil || a.LastSeen.After(who.LastSeen) {
				who = &seen[i]
			}
		}
		if who != nil {
			out[who.Name] = append(out[who.Name], r)
		}
	}
	return out
}

// UsageRuns is the Setup checker's view of repo's stored usage reports
// (setupcheck.UsageRuns), read as the Setup page reads them (usageFacts),
// so the saved Setup rows and the Overview's Setup count include "Agents
// report their usage" as the page does. Not Read when they can't be read.
func (s *Server) UsageRuns(repo string) setupcheck.UsageFacts {
	ctx, cancel := context.WithTimeout(context.Background(), usageRunsWait)
	defer cancel()
	u, ok := s.usageFacts(ctx, repo)
	if !ok {
		return setupcheck.UsageFacts{}
	}
	return u
}

// usageRunsWait bounds one read of a repository's usage reports for the
// Setup checker.
const usageRunsWait = 10 * time.Second
