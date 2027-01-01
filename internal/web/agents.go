package web

// Pause and Resume per agent (UI design, "Decided": "Agents: Pause and
// Resume only. A paused agent gets no new tasks."; #273). The Agents page
// posts to /r/{owner}/{name}/agents/pause and /resume; the paused names are
// a repository setting (settings.Settings.PausedAgents), compared by stable
// name (agentname.Stable), so pausing "octo/builder" also pauses
// "octo/builder-s-7f3c" (#68). A paused agent gets nothing from next_task
// and can't claim a new task, but it can still renew, release, ask
// can_merge and approve, so it finishes or gives back what it holds.
//
// An agent is also its access key and its launcher (UI design, Agents,
// "Pause by a fixed identity"; #1335). Pausing an agent keeps the ID of the
// key its latest call used (the agents seen keep it, #275), so every name
// calling with that key is paused too, and pauses the launcher that started
// it (the agents seen keep which one, noteAgentLauncher), so it starts no
// more runs here. Resume undoes all three. All of it is saved in the
// database (the settings, merged the stricter way, and the launcher's own
// Pause), so a restart or a second server copy never loosens it.

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// callStartID is the start a call with ctx by agent comes from: the start
// key's own start (c.Start, as approve does), else the start ID its name
// ends with ("" when none).
func callStartID(ctx context.Context, agent string) string {
	if c, ok := ctx.Value(keyClaimsKey{}).(agenttoken.Claims); ok && c.Kind == agenttoken.KindStart && c.Start != "" {
		return c.Start
	}
	if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent)); ok {
		return id
	}
	return ""
}

// startLauncherMax bounds the starts whose launcher is kept in memory;
// when full, the busiest organization's least recently used one goes
// (#3508).
const startLauncherMax = 10000

// startLaunchers keeps each start's launcher ID ("" for a start Mergepace
// doesn't know or no longer runs), read once per start: a start's
// launcher never changes. Safe for concurrent use.
type startLaunchers struct {
	mu sync.Mutex
	m  *listcache.LRU[string, string] // made on first use
}

// lru is the cache, made on first use.
func (c *startLaunchers) lru() *listcache.LRU[string, string] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = listcache.NewLRU[string, string](startLauncherMax, startLauncherMax, ownerOf)
	}
	return c.m
}

// startLauncher is the ID of the launcher that made start startID in repo,
// "" when it isn't a start of the last startRunLimit (its run is over, or
// it was never made). Read from the starts once per start (cached, as
// withAgentTier keeps tiers).
func (s *Server) startLauncher(ctx context.Context, repo, startID string) (string, error) {
	if s.Launch.Store == nil || startID == "" {
		return "", nil
	}
	k, c := callInKey(repo, startID), &s.Launch.startLaunchers
	id, ok := c.lru().Get(k)
	if ok {
		return id, nil
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-startRunLimit))
	if err != nil {
		return "", err
	}
	for _, st := range starts {
		if strings.EqualFold(st.ID, startID) {
			id = st.LauncherID
			break
		}
	}
	c.lru().Put(k, id)
	return id, nil
}

// AgentLauncherStore is a LauncherStore that also keeps, on each agent
// seen, the launcher its latest start came from (#1335). *store.DB is one.
type AgentLauncherStore interface {
	// NoteAgentLauncher records on agent name's row (stable) the launcher
	// that made start startID. ok is true when the row records it (changed
	// now or already); an unknown start or name changes nothing (ok
	// false).
	NoteAgentLauncher(ctx context.Context, repo, name, startID string) (bool, error)
	// AgentLaunchers is each agent's launcher ID by stable name.
	AgentLaunchers(ctx context.Context, repo string) (map[string]string, error)
	// AgentStarts is the start ID each agent last called in with
	// (NoteAgentLauncher saves it with the launcher, #1966), by stable
	// name.
	AgentStarts(ctx context.Context, repo string) (map[string]string, error)
}

// agentLaunchers is the store of agents' launchers, or nil when this
// server keeps none.
func (s *Server) agentLaunchers() AgentLauncherStore {
	if s.Launch.Store == nil {
		return nil
	}
	st, _ := s.Launch.Store.(AgentLauncherStore)
	return st
}

// AgentTierStore is a LauncherStore that also keeps, on each agent seen,
// the task size its access key last waited with (#1585), so a machine's
// slot no launcher started shows its tier on every server copy and after
// a restart. *store.DB is one.
type AgentTierStore interface {
	// NoteKeyTier records tier, for access key keyID, on every agent seen
	// in repos whose latest calls used that key; one already recorded
	// changes nothing. found is how many of repos have such an agent.
	NoteKeyTier(ctx context.Context, repos []string, keyID, tier string) (found int, err error)
	// AgentTiers is each agent's tier by stable name: only a tier saved
	// for the key the agent uses now.
	AgentTiers(ctx context.Context, repo string) (map[string]string, error)
}

// agentTiers is the store of agents' tiers, or nil when this server keeps
// none.
func (s *Server) agentTiers() AgentTierStore {
	if s.Launch.Store == nil {
		return nil
	}
	st, _ := s.Launch.Store.(AgentTierStore)
	return st
}

// noted is a bounded set of marks, safe for concurrent use: a mark is
// first once until it is the least recently used of the busiest
// organization's when the set is full (notedMax, #3508).
type noted struct {
	once sync.Once
	set  *listcache.LRU[string, struct{}]
}

// notedMax bounds a noted set.
const notedMax = 10000

// notedGroup is the organization of a mark: the repository's owner (the
// part of the mark before its first NUL, then before "/"), or one group
// for a mark with no repository.
func notedGroup(mark string) string {
	repo, _, _ := strings.Cut(mark, "\x00")
	return ownerOf(repo)
}

// first reports whether mark is new, and keeps it.
func (n *noted) first(mark string) bool {
	n.once.Do(func() {
		n.set = listcache.NewLRU[string, struct{}](notedMax, notedMax, notedGroup)
	})
	// The check and the note are not one step, so two calls for a new mark
	// at once may both say first; the work it guards is safe twice.
	if _, ok := n.set.Get(mark); ok {
		return false
	}
	n.set.Put(mark, struct{}{})
	return true
}

// forget drops mark, so it is first again.
func (n *noted) forget(mark string) {
	n.once.Do(func() {
		n.set = listcache.NewLRU[string, struct{}](notedMax, notedMax, notedGroup)
	})
	n.set.Delete(mark)
}

// noteAgentLauncher records which launcher started agent, for a call from a
// start Mergepace made (callStartID: a start key's own start, else the
// start ID its name ends with): once per start in this server copy (the
// database keeps it for every copy). The agents seen must already have the
// name (seen comes first). A failed write, or one that found no row to
// write (the agents seen didn't have the name yet, or the start isn't
// known), is tried again on the next call.
func (s *Server) noteAgentLauncher(ctx context.Context, repo, agent string) {
	st := s.agentLaunchers()
	if st == nil {
		return
	}
	id := callStartID(ctx, agent)
	name := agentname.Stable(agent)
	if id == "" || name == "" {
		return
	}
	mark := strings.ToLower(repo) + "\x00" + name + "\x00" + id
	if !s.Launch.agentLaunchers.first(mark) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentsSeenWait)
	defer cancel()
	ok, err := st.NoteAgentLauncher(ctx, repo, name, id)
	if err != nil {
		s.Log.Warn("saving an agent's launcher", "repo", repo, "err", err)
	}
	if err != nil || !ok {
		s.Launch.agentLaunchers.forget(mark)
	}
}

// agentIdentity is what else pausing agent in repo holds: the ID of the
// access key its latest call used (not through the connector, which has no
// key) and, for a run Mergepace started, the ID of its launcher ("" when
// none). err is set when the agents seen can't be read: then nothing is
// paused, so a pause never holds less than it says.
func (s *Server) agentIdentity(ctx context.Context, repo, agent string) (key, launcherID string, err error) {
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return "", "", nil
	}
	name := agentname.Stable(agent)
	a, ok, err := s.SeenAgents.Store.AgentSeen(ctx, repo, name)
	if err != nil || !ok {
		return "", "", err
	}
	if a.Via != agents.ViaConnector {
		key = a.KeyID
	}
	if st := s.agentLaunchers(); st != nil && a.Via == agents.ViaStart {
		m, err := st.AgentLaunchers(ctx, repo)
		if err != nil {
			return "", "", err
		}
		launcherID = m[name]
	}
	return key, launcherID, nil
}

// Agent statuses (UI design, new work item 13; #275): the Agents page lists
// each agent seen in a repository (agents seen, #157) with one status and
// one detail line, worked out from what Mergepace already keeps: the agents
// seen, the claims, the events, the paused names and the access keys. No
// code-host reads.

// The statuses, most urgent first (agentStatus.Status).
const (
	statusKeyCancelled = "Key cancelled"
	statusKeyEnded     = "Key ended"
	statusQuiet        = "Idle"    // nothing asked for or started lately
	statusNoNews       = "No news" // has a task, but hasn't called for a while
	statusWorking      = "Working"
	statusWaiting      = "Waiting for work"
	statusPaused       = "Paused"
)

// statusOrder sorts the statuses, most urgent first; one that isn't here (it
// stopped, failed or lost its key) comes before them all.
var statusOrder = map[string]int{statusLimited: 1, statusKeyEnds: 1, statusNoNews: 2, statusQuiet: 2, statusWorking: 3, statusWaiting: 4, statusStartedAgain: 4, statusConnected: 4, statusTesting: 4, statusNotTested: 4, statusPaused: 5}

// statusKeyEnds is the order key of "Key ends in N days" (its text carries
// the number), keyEndsWarn how long before its end the key's agent shows it.
const (
	statusKeyEnds = "Key ends in"
	keyEndsWarn   = 14 * 24 * time.Hour
)

// rowRank is a row's sort position: a launcher's Quiet (it started agents,
// none lately: #3049) isn't a problem, so it sorts with Connected, not with
// an agent's Quiet.
func rowRank(a agentStatus) int {
	if a.IsLauncher && a.Status == statusQuiet {
		return statusOrder[statusConnected]
	}
	return statusRank(a.Status)
}

// StatusClass is the row's colour class on the Agents page: its Class, and a
// Quiet row, launcher or agent, is neutral ("idle"), as the design draws it
// (#3049, #3271).
func (r agentRow) StatusClass() string {
	if r.IsLauncher && r.Status == statusQuiet {
		return "idle"
	}
	return r.Class
}

// statusRank is the sort position of a status text.
func statusRank(status string) int {
	if strings.HasPrefix(status, statusKeyEnds) {
		return statusOrder[statusKeyEnds]
	}
	return statusOrder[status]
}

// KeyGone: the agent's access key was cancelled or ended, so its row
// offers a link to make a new one instead of Pause (#3245).
func (r agentRow) KeyGone() bool {
	return r.Status == statusKeyCancelled || r.Status == statusKeyEnded
}

// statusClass is the colour class of a status text on the Agents page:
// "bad" (needs you), "warn", "ok" or "idle". The words carry the meaning;
// colour only backs them up.
func statusClass(status string) string {
	switch {
	case status == statusKeyCancelled || status == statusKeyEnded || status == statusStopped || status == statusReplaced || status == statusTestFailed || status == statusNoCallBack || status == statusFailing:
		return "bad"
	case status == statusLimited:
		return "warn"
	case strings.HasPrefix(status, statusKeyEnds):
		return "warn"
	case status == statusWorking || status == statusStartedAgain || status == statusConnected:
		return "ok"
	}
	return "idle"
}

// agentStatus is one agent on the Agents page.
type agentStatus struct {
	// Name is its stable name: every run of it counts once (#68).
	Name string
	// Status is one of the statuses above; Detail the line under it, its
	// times as UTC text for localTimes ("working on #12, 20 min in").
	Status, Detail string
	LastSeen       time.Time
	// Now is what it works on, for its card on Agents: "#12, 20 min in" ("" when
	// it isn't working).
	Now string
	// Paused: its name is paused (the page offers Resume, not Pause).
	Paused bool
	// Also says, before it is paused, which other agents pausing it holds:
	// "This also pauses: …" (the same access key) and "Also stops new runs
	// of: …" (only the same launcher), each its own line.
	Also []string
	// StillRuns is what still runs once its pause paused its launcher (the
	// launcher kind's words, launcher.StillRunner), "" when nothing.
	StillRuns string
	// Group says where the agent runs, for the page's rows: a machine (keys
	// set up together, Machine) or a launcher (Launcher), both "" for an
	// agent on its own. Role is its key's role ("" when unknown), Tier the
	// task size its launcher serves ("" when unknown).
	Machine, MachineName, Launcher, LauncherName string
	Role, Tier                                   string
	// Title is a launcher row's name: its kind's title and where it runs
	// ("Webhook at ci.example.com"), "" for an agent. Same says it matches
	// an earlier launcher of the same kind, role and task size (sameLaunchers).
	Title, Same string
	// SkillsTold is set on a launcher that only tells agents their skills
	// (Spec.PutsSkills is false): the row says so (#180).
	SkillsTold bool
	// Runs is how many tasks or runs it is working on now (0 when it isn't
	// working): Team counts these, not accounts.
	Runs int
	// IsLauncher says the row is a launcher's (launcherStatuses), not an
	// agent's: it has no Pause or Resume.
	IsLauncher bool
	// KeyUnread: its access key couldn't be read just now (#1750). The
	// page says so once, above the list (keysUnreadText), not on the row.
	KeyUnread bool
	// RunStart is the start ID of the run Mergepace started that it is
	// working as now, the one its Detail names: the row offers "Stop this
	// run" for it (#1020). "" when it isn't working, or as no run
	// Mergepace started.
	RunStart string
	// MoreStarts are the start IDs of its other runs Mergepace started
	// (RunStart is the first): each gets its own "Stop this run" (#61).
	MoreStarts []string
	// Inherited is set on a launcher's row for one set at the repository's
	// organization or project (launcherStatuses), nil on any other row.
	Inherited *inheritedLauncher
	// SetUpAgain is where a launcher's row's Set up again goes
	// (setUpAgainHref, #5314): the repository's own launcher that starts
	// nothing because its adder no longer has write access. "" for none.
	SetUpAgain string
	// RunsAsFix: a launcher's row whose reviewer runs get no approval key
	// only because it runs as no one (runsAsFixes), so the row offers
	// "Use my account for the reviewer connections" (#2911).
	RunsAsFix bool
	// Connector: its latest call came through the connector, so it has no
	// machine or launcher; the page lists it under "Your scheduled tasks
	// and sessions" (#3149).
	Connector bool
	// RanAs is the other names its launcher's runs used, folded into this
	// row (foldLauncherRuns, #3149): "Also ran as: …".
	RanAs []string
	// idle: it holds nothing and runs nothing now (Waiting for work, or
	// Quiet without a claim), so foldLauncherRuns may fold it.
	idle bool
	// sameLauncher is the other agents only its launcher starts, for the
	// "Also stops new runs of" line (launcherLines).
	sameLauncher []string
	// pauses is the other agents on its access key that pausing it pauses
	// too, for the "This also pauses" line (launcherLines), which
	// foldLauncherRuns adds the folded names' own to.
	pauses []string
	// launcherPaused: its own pause stops its launcher's new runs here, so
	// every idle name of that launcher counts as stopped (foldLauncherRuns).
	launcherPaused bool
}

// agentsView is repo's agents with their status at now (#275), one per
// agent name seen there, most urgent first (Key cancelled, Quiet, Working,
// Waiting for work, Paused), then the one seen most lately first.
//
//   - Paused: its name, or the access key it uses, is paused on the Agents
//     page (#273). It replaces every other status (UI mockup, Agents).
//   - Key cancelled: the access key its last calls used (agents.Agent.KeyID)
//     is cancelled now and it hasn't called since (another way). Not for
//     an agent whose latest call came through the connector: it no longer
//     works with a key. Key ended likewise.
//   - Working: it holds a claim now, or a run Mergepace started that still
//     runs is it (startedRuns), as the Overview counts them (#1879).
//   - Waiting for work: it called within the repository's claim length and
//     holds nothing; an agent that approved and takes no tasks says so
//     ("approved #27 at 15:31 UTC · never takes tasks", neverTakesTasks).
//   - Quiet: no call for the claim length or more, with the last task given
//     back without news since, if any.
//   - Stopped starting and Started again: rows for launchers, not agents
//     (launcherStatuses), under their launcher's heading.
//
// It is for display: claims or events that can't be read show as none.
// err is set only when the agents seen can't be read.
//
// It also says, from the same reading of the starts, how many runs
// Mergepace started in repo haven't called in yet (route.AgentStarting, as
// the Overview counts them, #1879): the Agents page has no row for them
// until they do, so it says how many above the list. starting is 0 while
// the starts can't be read. The reads stop when ctx ends (the page's
// request was cancelled), each within agentsSeenWait.
func (s *Server) agentsView(ctx context.Context, repo string, now time.Time) (out []agentStatus, starting int, err error) {
	runs := s.runningStarts(ctx, repo, now)
	for _, r := range runs.runs {
		if r.State == route.AgentStarting {
			starting++
		}
	}
	out, err = s.seenStatuses(ctx, repo, now, runs)
	if ls := s.launcherStatuses(ctx, repo, now); len(ls) > 0 {
		out = append(out, ls...)
		sortStatuses(out)
	}
	return out, starting, err
}

// sortStatuses sorts rows most urgent first, then the one seen most lately
// first.
func sortStatuses(out []agentStatus) {
	sort.SliceStable(out, func(i, j int) bool {
		if oi, oj := rowRank(out[i]), rowRank(out[j]); oi != oj {
			return oi < oj
		}
		if !out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].LastSeen.After(out[j].LastSeen)
		}
		return out[i].Name < out[j].Name
	})
}

// seenStatuses is agentsView's rows for the agents seen, sorted. runs
// are the started runs that still run (runningStarts).
func (s *Server) seenStatuses(ctx context.Context, repo string, now time.Time, runs startedNow) ([]agentStatus, error) {
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, agentsSeenWait)
	defer cancel()
	seen, err := s.SeenAgents.Store.AgentsSeen(ctx, repo)
	if err != nil || len(seen) == 0 {
		return nil, err
	}
	var st settings.Settings
	if s.Settings != nil {
		st = s.Settings.For(repo)
	}
	quietAfter := time.Duration(st.ClaimMinutes) * time.Minute
	if quietAfter <= 0 {
		quietAfter = 2 * time.Hour
	}
	// Each agent's claims, oldest first, by stable name.
	held := map[string][]lease.Lease{}
	if s.Router != nil && s.Router.Leases != nil {
		for _, l := range s.Router.Leases.Active(repo, now) {
			k := agentname.Stable(l.Agent)
			held[k] = append(held[k], l)
		}
	}
	// From the events kept, newest first: each agent's last approval and
	// last claim given back without news, and whether it ever claimed.
	lastApproved, lastGivenBack := map[string]events.Event{}, map[string]events.Event{}
	claimed := map[string]bool{}
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) {
		k := agentname.Stable(e.Agent)
		if k == "" {
			continue
		}
		switch e.Kind {
		case events.Approved:
			if _, ok := lastApproved[k]; !ok {
				lastApproved[k] = e
			}
		case events.ClaimExpired:
			if _, ok := lastGivenBack[k]; !ok {
				lastGivenBack[k] = e
			}
			claimed[k] = true
		case events.ClaimGranted, events.ClaimReleased, events.ClaimDone:
			claimed[k] = true
		}
	}
	// The keys the agents' last calls used.
	var nonces []string
	for _, a := range seen {
		if a.KeyID != "" && a.Via != agents.ViaConnector {
			nonces = append(nonces, a.KeyID)
		}
	}
	// A key that couldn't be read (as opposed to not found, #1750) says
	// so on its agent's row, instead of the row silently losing what the
	// key tells (its machine, role, or that it was cancelled or ended).
	keys, unread := s.readKeysInChunks(ctx, nonces)
	// What pausing each agent also holds (#1335): the other agents on its
	// key or its launcher.
	// And the start each agent last called in with (#1966), so a run
	// Mergepace started shows on the agent that is it.
	var launchers, savedStarts map[string]string
	if ls := s.agentLaunchers(); ls != nil {
		launchers, _ = ls.AgentLaunchers(ctx, repo)
		savedStarts, _ = ls.AgentStarts(ctx, repo)
	}
	// The tier each agent's key last waited with, saved (#1585): for a
	// machine's slot no launcher started, when this copy saw no wait.
	var savedTiers map[string]string
	if ts := s.agentTiers(); ts != nil {
		savedTiers, _ = ts.AgentTiers(ctx, repo)
	}
	// The runs Mergepace started that still run without a claim, by the
	// agent each is (#1879), so a reviewer or fixer counts as working here
	// as on the Overview.
	byAgent := startedRuns(runs, seen, launchers, savedStarts, held)
	share := shareOf(seen, launchers)
	launcherByID := s.launchersFor(ctx, repo)
	stillRuns := func(id string) string {
		if l, ok := launcherByID(id); ok {
			return s.stillRuns(l)
		}
		return ""
	}

	out := make([]agentStatus, 0, len(seen))
	for _, a := range seen {
		own, byKey := st.AgentPaused(a.Name), st.KeyPaused(agentKey(a))
		as := agentStatus{Name: a.Name, LastSeen: a.LastSeen, Paused: own != nil || byKey != nil, Connector: a.Via == agents.ViaConnector}
		if ik, ok := keys[a.KeyID]; ok && a.Via != agents.ViaConnector {
			as.Role = ik.Role
			if ik.Group != "" {
				as.Machine = ik.Group
				if ik.Name != agenttoken.DefaultName {
					as.MachineName = ik.Name
				}
			}
		}
		// The launcher that started it, when known: its kind says how it
		// runs, its roles whether it takes tasks.
		var from *launcher.Launcher
		if id := agentLauncher(a, launchers); id != "" {
			if l, ok := launcherByID(id); ok {
				from = &l
			}
		}
		via := s.viaWords(a, from)
		if from != nil {
			as.Launcher, as.LauncherName, as.Tier = from.ID, s.kindWords(string(from.Kind)), launcher.TierOf(*from)
			if as.Role == "" {
				as.Role = string(from.Role)
			}
		} else if as.Machine != "" {
			// A machine's slot whose latest call came with its key, not a
			// start: the task size of the worker launcher that last started
			// it, when known (design line 337).
			if l, ok := launcherByID(launchers[a.Name]); ok {
				as.Tier = launcher.TierOf(l)
			} else {
				// No launcher started it: the task size saved with the agent
				// from its key's latest wait on any copy (saveWaitTier),
				// else the one its key's last wait on this copy served.
				if as.Tier = savedTiers[a.Name]; as.Tier == "" {
					as.Tier = s.hub.keyTier(a.KeyID)
				}
			}
		}
		k, found := keys[a.KeyID]
		// A key's news is about the agent only while it still calls with
		// that key: a call after the key was cancelled or ended (with
		// agents.NoteEvery's slack, as calls are written at most that
		// often) came another way (another key, a CI start key), which
		// keeps the key's ID as it was.
		onKey := found && a.Via != agents.ViaConnector
		switch {
		// Paused replaces every other status (UI mockup, Agents): it is
		// what the agent gets now, whatever else is true.
		case own != nil:
			as.Status, as.Detail = statusPaused, "Paused · gets no new tasks"
			if own.Launcher != "" {
				as.Detail = joinDetail(as.Detail, "its connection starts no new runs here")
				as.launcherPaused = true
				as.StillRuns = stillRuns(own.Launcher)
			}
		case byKey != nil:
			as.Status = statusPaused
			as.Detail = "Paused with " + byKey.Name + ": they use the same access key · gets no new tasks · Resume resumes both"
		case onKey && !k.Cancelled.IsZero() && !a.LastSeen.After(k.Cancelled.Add(agents.NoteEvery)):
			as.Status = statusKeyCancelled
			as.Detail = "Its access key was cancelled at " + pastClock(k.Cancelled, now) + " · make a new one on Agents, under Access keys"
		case onKey && k.Cancelled.IsZero() && !k.Expires.After(now) && !a.LastSeen.After(k.Expires.Add(agents.NoteEvery)):
			as.Status = statusKeyEnded
			as.Detail = "Its access key ended at " + pastClock(k.Expires, now) + " · make a new one on Agents, under Access keys"
		case onKey && k.Cancelled.IsZero() && k.Expires.After(now) && k.Expires.Sub(now) <= keyEndsWarn:
			as.Status = keyEndsText(k.Expires.Sub(now))
			as.Detail = "Make a new key on Agents, under Access keys, before it ends, then give it to the agent"
		case len(held[a.Name]) > 0:
			l := held[a.Name][0]
			as.Status = statusWorking
			if _, id, ok := launcher.StartIDFromAgent(l.Agent); ok {
				as.RunStart = id
			}
			as.Now = l.Task + ", " + minutesIn(now.Sub(l.Granted)) + " in"
			as.Detail = joinDetail(via, "working on "+as.Now)
			if stuck.Quiet(l.LastNews(), now) {
				// The same words and limit as Working now and Stuck now.
				as.Status = statusNoNews
				as.Detail = joinDetail(via, "holds "+l.Task+", "+stuck.QuietFor(now.Sub(l.LastNews())))
			}
			as.Runs = max(1, len(held[a.Name]))
			for _, o := range held[a.Name][1:] {
				if _, id, ok := launcher.StartIDFromAgent(o.Agent); ok && id != as.RunStart && !slices.Contains(as.MoreStarts, id) {
					as.MoreStarts = append(as.MoreStarts, id)
				}
			}
			if n := len(held[a.Name]) - 1; n > 0 {
				as.Detail += fmt.Sprintf(" (and %d more)", n)
			}
		case len(byAgent[a.Name]) > 0:
			r := byAgent[a.Name][0]
			as.Status = statusWorking
			as.RunStart = runStartID(r)
			as.Now = runningWhat(r) + ", " + minutesIn(now.Sub(r.Since)) + " in"
			as.Detail = joinDetail(via, as.Now)
			as.Runs = len(byAgent[a.Name])
			for _, o := range byAgent[a.Name][1:] {
				if id := runStartID(o); id != "" && id != as.RunStart && !slices.Contains(as.MoreStarts, id) {
					as.MoreStarts = append(as.MoreStarts, id)
				}
			}
			if n := len(byAgent[a.Name]) - 1; n > 0 {
				as.Detail += fmt.Sprintf(" (and %d more)", n)
			}
		case now.Sub(a.LastSeen) < quietAfter:
			as.Status, as.idle = statusWaiting, true
			if e, ok := lastApproved[a.Name]; ok {
				what := fmt.Sprintf("approved #%d at %s", e.PR, pastClock(e.At, now))
				if neverTakesTasks(claimed[a.Name], from) {
					what += " · never takes tasks"
				}
				as.Detail = joinDetail(via, what)
			} else {
				as.Detail = joinDetail(via, "last asked at "+pastClock(a.LastSeen, now))
			}
		default:
			as.Status, as.idle = statusQuiet, true
			as.Detail = joinDetail(via, "quiet since "+sinceText(a.LastSeen, now))
			// Only a task given back since it went quiet (its claim ran
			// out after its last call; agents.NoteEvery: the last call is
			// written at most that often).
			if e, ok := lastGivenBack[a.Name]; ok && !e.At.Before(a.LastSeen.Add(-agents.NoteEvery)) {
				as.Detail = joinDetail(as.Detail, givenBackText(e, now))
			}
		}
		_, approved := lastApproved[a.Name]
		if as.Role == "" && ((approved && neverTakesTasks(claimed[a.Name], from)) || (len(byAgent[a.Name]) > 0 && byAgent[a.Name][0].Role == string(route.RoleReviewer))) {
			// A reviewer that came in through the connector has no key or
			// launcher to say its role: its run, or its approval, does.
			as.Role = string(route.RoleReviewer)
		}
		as.KeyUnread = !found && unread[a.KeyID] && a.Via != agents.ViaConnector
		if !as.Paused {
			byKey, byLauncher := share.others(a)
			as.pauses = byKey
			as.sameLauncher = byLauncher
		}
		out = append(out, as)
	}
	sortStatuses(out)
	out = foldLauncherRuns(out)
	launcherLines(out)
	return out, nil
}
