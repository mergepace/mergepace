package web

// Pausing and resuming agents and launchers on the Agents page (split from
// agents.go, #5878).

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// WhyAgentPaused is the Why code of next_task's and claim_task's answer to
// an agent paused on the Agents page.
const WhyAgentPaused = "agent_paused"

// agentPausedMsg is next_task's and claim_task's answer to a paused agent.
const agentPausedMsg = "Stop here: this agent is paused on Agents in Mergepace. Someone with write access resumes it there."

// keyPausedMsg is that answer to an agent whose access key is paused with
// another agent (%s: that agent's name).
const keyPausedMsg = "Stop here: this agent's access key is paused on Agents in Mergepace, with the agent %s. Someone with write access resumes it there."

// agentPausedIn is the answer to agent, calling with the access key whose
// ID is key ("" for none), when st, read without error, has it paused by
// name or by key (ok true).
func agentPausedIn(st settings.Settings, agent, key string) (route.Result, bool) {
	if st.AgentPaused(agent) != nil {
		return route.Result{Status: route.Wait, Why: WhyAgentPaused, Reason: agentPausedMsg}, true
	}
	if p := st.KeyPaused(key); p != nil {
		return route.Result{Status: route.Wait, Why: WhyAgentPaused, Reason: fmt.Sprintf(keyPausedMsg, p.Name)}, true
	}
	return route.Result{}, false
}

// callKeyID is the ID of the access key a call through the API counts as
// using (seenKeyID), the one a pause holds; "" through the connector or
// without a key of its own.
func callKeyID(ctx context.Context) string {
	if mcpUser(ctx) != nil {
		return ""
	}
	if c, ok := ctx.Value(keyClaimsKey{}).(agenttoken.Claims); ok {
		return seenKeyID(c)
	}
	return ""
}

// launcherPausedMsg is that answer to a run of a launcher a pause holds,
// calling under another name (%s: the paused agent's name).
const launcherPausedMsg = "Stop here: the connection that started this agent is paused on Agents in Mergepace, with the agent %s. Someone with write access resumes it there."

// launcherUnreadMsg is that answer while the launcher of a run's start
// can't be read and a pause holds a launcher (fail closed).
const launcherUnreadMsg = "Mergepace couldn't check whether this agent's connection is paused, so it hands out no work. Try again in 1 minute."

// handoutHeldBy is the answer when nothing may be handed out to agent in
// repo now, for a next_task or claim_task call with ctx: everything paused,
// or its pause can't be read (pausedResult's words), Watch only, the agent
// paused on the Agents page (agentHeldIn: by name, access key or launcher),
// then agent not accepted yet while "Only known agents" is on
// (knownAgentHeld, #157). The settings are read once, for all of these
// (pausedResultFrom). The launcher of its start is noted on the agent
// first (noteAgentLauncher), so pausing it later also pauses that
// launcher.
func (s *Server) handoutHeldBy(ctx context.Context, repo, agent string) (route.Result, bool) {
	s.noteAgentLauncher(ctx, repo, agent)
	p, st, err := s.pauseChecked(repo)
	if res, held := s.pausedResultFrom(repo, p, st, err); held {
		return res, true
	}
	if res, held := s.agentHeldIn(ctx, st, repo, agent); held {
		return res, true
	}
	return s.knownAgentHeld(ctx, st, repo, agent)
}

// agentHeldIn is the answer to agent calling with ctx when st, read without
// error, has it paused on the Agents page: by name, by the access key of
// the call (callKeyID), or because a pause holds the launcher of its start
// (callStartID), which a run of that launcher started before the pause
// can't get around by calling under another name with no key (#1493). A
// launcher that can't be looked up while a pause holds one holds the call
// (fail closed). A pause saved without a key gets this call's key
// (fillPauseKey).
func (s *Server) agentHeldIn(ctx context.Context, st settings.Settings, repo, agent string) (route.Result, bool) {
	key := callKeyID(ctx)
	if res, held := agentPausedIn(st, agent, key); held {
		s.fillPauseKey(st, repo, agent, key)
		return res, true
	}
	if !slices.ContainsFunc(st.PausedAgents, func(p settings.AgentPause) bool { return p.Launcher != "" }) {
		return route.Result{}, false
	}
	startID := callStartID(ctx, agent)
	if startID == "" {
		return route.Result{}, false
	}
	id, err := s.startLauncher(ctx, repo, startID)
	if err != nil {
		s.Log.Warn("reading the launcher of an agent's start", "repo", repo, "start", startID, "err", err)
		return route.Result{Status: route.Wait, Reason: launcherUnreadMsg}, true
	}
	if p := st.LauncherHolder(id); p != nil {
		return route.Result{Status: route.Wait, Why: WhyAgentPaused, Reason: fmt.Sprintf(launcherPausedMsg, p.Name)}, true
	}
	return route.Result{}, false
}

// fillPauseKey saves key on agent's own pause in repo when it keeps none
// yet (a pause saved before pauses kept keys, #1335): from then on every
// name on that key is paused too. st is the settings as read; nothing is
// written when they already have it. Best effort: a failed save is tried
// again on the agent's next call.
func (s *Server) fillPauseKey(st settings.Settings, repo, agent, key string) {
	if key == "" || s.Settings == nil {
		return
	}
	if p := st.AgentPaused(agent); p == nil || p.Key != "" {
		return
	}
	if _, _, err := s.Settings.Update(repo, func(st *settings.Settings) { st.FillPauseKey(agent, key) }); err != nil {
		s.Log.Warn("saving a paused agent's access key", "repo", repo, "err", err)
	}
}

// setLauncherPausedBy pauses (paused true) or resumes launcher l, by who,
// saving only that field (SetLauncherPaused), and records it as the
// launcher API does. A resumed launcher asks the dispatcher to run.
func (s *Server) setLauncherPausedBy(ctx context.Context, l launcher.Launcher, paused bool, who string) error {
	_, err := s.setLauncherPausedFound(ctx, l, paused, who)
	return err
}

// setLauncherPausedFound is setLauncherPausedBy that also says whether the
// connection was still there (false: it was removed, nothing changed).
func (s *Server) setLauncherPausedFound(ctx context.Context, l launcher.Launcher, paused bool, who string) (bool, error) {
	found, err := s.Launch.Store.SetLauncherPaused(ctx, l.Repo, l.ID, paused)
	if err != nil || !found {
		return false, err
	}
	kind := events.LauncherResumed
	if paused {
		kind = events.LauncherPaused
	}
	s.Events.Add(events.Event{Repo: l.Repo, Kind: kind, Agent: who, Launcher: l.ID, Detail: describe(l)})
	s.Log.Info("launcher pause", "repo", l.Repo, "by", who, "launcher", l.ID, "paused", paused)
	if !paused {
		s.forgetSameAccount(l.Repo) // a resume can clear a reviewer hold
		s.Launch.kick(l.Repo)
		queueLauncherChecks(s, l, false) // "no reviewer can start" is no longer so
	}
	return true, nil
}

// agentPauseRoutes adds the Agents page's Pause and Resume.
func (s *Server) agentPauseRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/agents/pause", s.ui(s.agentPausePage(true)))
	mux.Handle("POST /r/{owner}/{name}/agents/resume", s.ui(s.agentPausePage(false)))
	mux.Handle("POST /r/{owner}/{name}/agents/test", s.ui(s.launcherTestPage))        // launchertrial.go
	mux.Handle("POST /r/{owner}/{name}/agents/routine", s.ui(s.addRoutinePage))       // agentsadd.go
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-new", s.ui(s.addLauncherPage)) // agentsadd.go
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-pause", s.ui(s.launcherPausePage(true)))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-resume", s.ui(s.launcherPausePage(false)))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-pause-here", s.ui(s.launcherPauseHerePage(true)))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-resume-here", s.ui(s.launcherPauseHerePage(false)))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-remove", s.ui(s.launcherRemovePage))
	// A connection's Change form (#3310, launchers.go): asked for by its
	// row's Change fold, and its Save.
	mux.Handle("GET /r/{owner}/{name}/agents/launcher-more", s.ui(s.launcherMorePart)) // launchers_more.go
	mux.Handle("GET /r/{owner}/{name}/agents/launcher-change", s.ui(s.launcherChangeForm))
	mux.Handle("POST /r/{owner}/{name}/agents/launcher-change", s.ui(s.launcherChangePage))
	// "Use for this repository" on a launcher from the replaced repository
	// (#56, launchers_rebind.go): its confirm step and its Save.
	s.rebindRoutes(mux)
	// The Agents page's parts (#3173): "Your agents" while a test runs,
	// and "What this repository needs" once a slow read finishes.
	mux.Handle("GET /r/{owner}/{name}/agents/list", s.ui(s.agentsListPart))
	mux.Handle("GET /r/{owner}/{name}/agents/needs", s.ui(s.agentsNeedsPart))
	// The last step of Add an agent: whether it has connected (agentsadd.go).
	mux.Handle("GET /r/{owner}/{name}/agents/seen", s.ui(s.agentsSeenPart))
}

// agentsListPart is GET /r/{owner}/{name}/agents/list?of=<feature>: the
// agents and connections a panel lists, which the list asks for every 8 s
// while a connection is tested, instead of the whole panel. Whoever may open the page
// may open it (pathRepo); without htmx it goes to the page.
func (s *Server) agentsListPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
		return
	}
	of := r.URL.Query().Get("of")
	if _, job := agentspage.Job(of); !job {
		of = agentspage.Connections
	}
	r, updated := withSavedTeam(s, r, repo)
	d := agentsLook(s, r, repo, of)
	if of == agentspage.Builders {
		d.TeamUpdated = updated
		buildersList(r.Context(), s, r, &d)
	}
	d.RepoPage.Budget = s.agentsBudget(r, repo, d.CanWrite)
	if of == agentspage.Connections && d.CanAdmin {
		d.Workers = s.waitingWorkers(repo)
	}
	s.renderHX(w, r, "agents", "yours", d)
}

// agentsNeedsPart is GET /r/{owner}/{name}/agents/needs: the Agents
// page's "What this repository needs" card, asked for once when the page
// showed it from the last read known (addAgentsData.PlanLoading). It waits
// up to agentsNeedsWait for the fresh read and doesn't ask again: if that
// read is still under way it shows the last one known. Whoever may open
// the page may open it (pathRepo); without htmx it goes to the page.
func (s *Server) agentsNeedsPart(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
		return
	}
	d := pageData{Repo: repo, Tab: tabAgents}
	d.Add.planWait = agentsNeedsWait
	s.agentsAdd(r, &d)
	addMissingJobs(s, r, &d)
	s.renderHX(w, r, "agents", "needs", d)
}

// agentPausePage is POST /r/{owner}/{name}/agents/pause (pause true) or
// /resume, with the form field "agent": people with write access to the
// repository (asked fresh from GitHub, as making keys is) pause or resume
// one agent, then go back to the Agents page. Read-only people get 403 and
// nothing changes. Keys can't: this is a page form.
func (s *Server) agentPausePage(pause bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Pause or resume an agent on Agents.", http.StatusForbidden)
			return
		}
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		agent := strings.TrimSpace(r.PostFormValue("agent"))
		if agent == "" || len(agent) > settings.MaxPausedAgentName || notPlain(agent) {
			http.Error(w, "Pick the agent to pause or resume from the list on Agents, then try again.", http.StatusUnprocessableEntity)
			return
		}
		// A name folded into another's row (RanAs) answers with that row.
		match := func(a agentRow) bool { return (a.Name == agent || slices.Contains(a.RanAs, agent)) && !a.IsLauncher }
		may, login, problem := s.pageAccess(r.Context(), r, repo, true)
		switch {
		case problem != "":
			s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
			return
		case !may:
			s.rowFail(w, r, repo, match, "Only people with write access to "+repo+" can pause or resume its agents. Ask someone who has it.", http.StatusForbidden)
			return
		}
		if err := s.setAgentPause(repo, agent, pagePauseBy(login), pause); err != nil {
			s.rowPauseErr(w, r, repo, match, err)
			return
		}
		if s.rowDone(w, r, repo, match, "", "") {
			return
		}
		http.Redirect(w, r, agentsPath(repo), http.StatusSeeOther)
	}
}

// setAgentPause pauses (pause true) or resumes agent in repo, by who, and
// records the change (agent_paused, agent_resumed). Pausing a paused agent
// or resuming one that isn't paused changes nothing.
//
// Pausing also holds the agent's access key and pauses its launcher
// (agentIdentity). The pause is checked first (the limit, already paused),
// so a pause that would be refused touches no launcher; then the launcher
// is paused, so a pause that stops half way holds more, never less. A
// launcher paused already is kept in the pause when another pause holds
// it, so resuming that other agent doesn't restart it. If the pause is
// then refused, the launcher this call paused is resumed again, unless a
// saved pause holds it; if the agent was paused meanwhile with no launcher
// (a second press, or another copy), that pause keeps the launcher.
//
// Resuming an agent held only through its key resumes the pause that
// holds the key (the Agents page says which). Resume undoes the pause's
// key and launcher too (resumeAgent).
func (s *Server) setAgentPause(repo, agent, who string, pause bool) error {
	if s.Settings == nil {
		return &pauseErr{http.StatusServiceUnavailable, "This server keeps no repository settings, so it can't pause an agent. Whoever runs it sets up the database."}
	}
	if !s.settingsReady() {
		return &pauseErr{http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute."}
	}
	what := "Nothing was paused: "
	if !pause {
		what = "Nothing was resumed: "
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*agentsSeenWait)
	defer cancel()
	key, launcherID, err := s.agentIdentity(ctx, repo, agent)
	if err != nil {
		s.Log.Warn("reading an agent's key and launcher", "repo", repo, "err", err)
		return &pauseErr{http.StatusServiceUnavailable, tryAgainText("Couldn't read this agent's access key and connection", what)}
	}
	// Read the settings fresh, so a pause another server copy saved
	// seconds ago counts.
	if s.Settings.Fresh != nil {
		s.Settings.Fresh(repo)
	}
	cur := s.Settings.For(repo)
	if !pause {
		return s.resumeAgent(ctx, repo, agent, key, who, cur)
	}
	now := s.Now().UTC()
	if cur.AgentPaused(agent) != nil {
		return nil
	}
	// Check the pause on a copy before pausing a launcher for it.
	probe := cur
	if _, refused := probe.PauseAgentWith(agent, who, now, key, launcherID); refused != nil {
		return &pauseErr{http.StatusUnprocessableEntity, refused.Error()}
	}
	// changedLauncher is the launcher this call paused, nil when none.
	changedLauncher, err := s.pauseAgentLauncher(ctx, repo, launcherID, who)
	if err != nil {
		s.Log.Warn("pausing an agent's launcher", "repo", repo, "err", err)
		return &pauseErr{http.StatusServiceUnavailable, tryAgainText("Couldn't pause this agent's connection", what)}
	}
	var refused error
	changed, held := false, false
	// name is the pause as saved, so the event names the agent whose
	// pause changed, not the posted text.
	name := ""
	_, after, err := s.Settings.Update(repo, func(st *settings.Settings) {
		refused, changed, held, name = nil, false, false, ""
		// The pause keeps the launcher when this call paused it, or when
		// another pause already holds it (it was paused for that agent):
		// then resuming either one keeps it paused until both are
		// resumed. A launcher paused on its own isn't kept, so it stays
		// paused when the agent resumes.
		keep := ""
		if launcherID != "" && (changedLauncher != nil || st.LauncherHeld(launcherID)) {
			keep = launcherID
		}
		changed, refused = st.PauseAgentWith(agent, who, now, key, keep)
		if changed {
			name = st.PausedAgents[len(st.PausedAgents)-1].Name
		} else if refused == nil {
			// The agent was paused meanwhile (a second press, or
			// another copy), maybe with no launcher or key: that pause
			// keeps them, so the launcher isn't resumed under a paused
			// agent.
			l := keep != "" && st.HoldLauncher(agent, keep)
			k := st.FillPauseKey(agent, key)
			held = l || k
		}
		if changed || held {
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if changedLauncher != nil {
		if err != nil {
			after = s.Settings.For(repo)
		}
		// A pause that wasn't saved, and no saved pause holds the
		// launcher this call paused: put it back. Best effort: a
		// launcher left paused is stricter, never looser.
		if (err != nil || refused != nil || !changed) && !after.LauncherHeld(changedLauncher.ID) {
			if err := s.setLauncherPausedBy(ctx, *changedLauncher, false, who); err != nil {
				s.Log.Warn("putting an agent's launcher back", "repo", repo, "launcher", changedLauncher.ID, "err", err)
			}
		}
	}
	if refused != nil {
		return &pauseErr{http.StatusUnprocessableEntity, refused.Error()}
	}
	if err != nil {
		return s.pauseSaveErr(repo, what, err)
	}
	if !changed {
		if held {
			s.afterSettings(repo)
		}
		return nil
	}
	s.Events.Add(events.Event{Repo: repo, Kind: events.AgentPaused, Agent: who, Detail: name})
	s.Log.Info("agent pause", "repo", repo, "by", who, "agent", name, "change", "paused")
	s.afterSettings(repo)
	return nil
}

// resumeAgent is setAgentPause's Resume of agent (calling with the access
// key whose ID is key) in repo, by who, from cur, the settings read fresh.
// It takes off the agent's own pause, else the one holding its key.
//
// The resume is saved first, then the launcher the pause held is resumed,
// so a resume that isn't saved leaves the launcher paused (stricter). The
// launcher is resumed only once no saved pause holds it. A launcher another
// paused agent ran from (the agents' launchers, read before saving) isn't
// resumed either: that agent's pause holds it from then on (HoldLauncher;
// two Pause presses at once can save the second agent's pause without its
// launcher). A launcher someone paused on its own is never held by a pause,
// so Resume never resumes it. If the launcher can't be resumed, the pause
// is put back (RestorePause), so Resume can be pressed again; when the
// agent was paused again meanwhile, that pause stands and there is nothing
// to do (no error: the agent is paused).
func (s *Server) resumeAgent(ctx context.Context, repo, agent, key, who string, cur settings.Settings) error {
	const what = "Nothing was resumed: "
	// The pause ResumeAgent finds (the name as listed first), on a copy:
	// cur stays as read.
	look, target := cur, ""
	if p := look.ResumeAgent(agent); p != nil {
		target = p.Name
	} else if p := cur.KeyPaused(key); p != nil {
		target = p.Name
	} else {
		return nil
	}
	// Which agents each launcher ran, so a launcher another paused agent
	// ran from stays paused.
	var launchers map[string]string
	if ls := s.agentLaunchers(); ls != nil {
		var err error
		if launchers, err = ls.AgentLaunchers(ctx, repo); err != nil {
			s.Log.Warn("reading the agents' launchers", "repo", repo, "err", err)
			return &pauseErr{http.StatusServiceUnavailable, tryAgainText("Couldn't read this agent's connection", what)}
		}
	}
	now := s.Now().UTC()
	var was *settings.AgentPause
	lift := "" // the launcher to resume once saved
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		lift = ""
		if was = st.ResumeAgent(target); was == nil {
			return
		}
		st.UpdatedBy, st.UpdatedAt = who, now
		if l := was.Launcher; l != "" && !st.LauncherHeld(l) && !holdForOther(st, launchers, l) {
			lift = l
		}
	})
	if err != nil {
		return s.pauseSaveErr(repo, what, err)
	}
	if was == nil {
		return nil
	}
	if lift != "" {
		if err := s.resumeAgentLauncher(ctx, repo, lift, who); err != nil {
			s.Log.Warn("resuming an agent's launcher", "repo", repo, "launcher", lift, "err", err)
			restored := false
			if _, _, rerr := s.Settings.Update(repo, func(st *settings.Settings) { restored = st.RestorePause(*was) }); rerr != nil {
				// The agent is resumed and its launcher stays paused:
				// stricter, and pausing it again holds the launcher.
				s.Log.Warn("putting an agent's pause back", "repo", repo, "err", rerr)
				s.Events.Add(events.Event{Repo: repo, Kind: events.AgentResumed, Agent: who, Detail: was.Name})
				s.afterSettings(repo)
				return &pauseErr{http.StatusServiceUnavailable, "Couldn't resume this agent's connection. The agent is resumed and its connection stays paused. Pause the agent, then resume it again in 1 minute."}
			}
			s.afterSettings(repo)
			if !restored {
				// Someone paused the agent again meanwhile: it is paused,
				// as that pause wants, so there is nothing left to do. The
				// Agents page shows it paused.
				s.Log.Info("agent pause", "repo", repo, "by", who, "agent", was.Name, "change", "paused again before the resume finished")
				return nil
			}
			return &pauseErr{http.StatusServiceUnavailable, tryAgainText("Couldn't resume this agent's connection", what)}
		}
	}
	s.Events.Add(events.Event{Repo: repo, Kind: events.AgentResumed, Agent: who, Detail: was.Name})
	s.Log.Info("agent pause", "repo", repo, "by", who, "agent", was.Name, "change", "resumed")
	s.afterSettings(repo)
	return nil
}

// holdForOther keeps launcher id paused for another agent paused in st
// that ran from it (launchers: each agent's launcher by stable name), and
// reports whether there is one. The first such pause without a launcher
// holds it from then on (HoldLauncher), so its row says so and its Resume
// resumes the launcher. When each of them holds another launcher already,
// id stays paused all the same (fail closed).
func holdForOther(st *settings.Settings, launchers map[string]string, id string) bool {
	found := false
	for _, p := range st.PausedAgents {
		if launchers[p.Name] != id {
			continue
		}
		found = true
		if st.HoldLauncher(p.Name, id) {
			return true
		}
	}
	return found
}

// pauseAgentLauncher pauses repo's launcher id for a pause by who, and is
// that launcher when this call paused it: nil when there is none, it is
// gone, or it was paused already.
func (s *Server) pauseAgentLauncher(ctx context.Context, repo, id, who string) (*launcher.Launcher, error) {
	if id == "" || s.Launch.Store == nil {
		return nil, nil
	}
	l, found, err := s.findLauncher(ctx, repo, id)
	if err != nil || !found || l.Paused {
		return nil, err
	}
	if err := s.setLauncherPausedBy(ctx, l, true, who); err != nil {
		return nil, err
	}
	return &l, nil
}

// resumeAgentLauncher resumes repo's launcher id, paused for a pause Resume
// took off. A launcher that is gone or no longer paused is left as it is.
func (s *Server) resumeAgentLauncher(ctx context.Context, repo, id, who string) error {
	if s.Launch.Store == nil {
		return nil
	}
	l, found, err := s.findLauncher(ctx, repo, id)
	if err != nil || !found || !l.Paused {
		return err
	}
	return s.setLauncherPausedBy(ctx, l, false, who)
}

// Answers of a launcher row's Pause and Resume (#2911).
const (
	launcherPausedNotice  = "Paused. Mergepace starts no agents with this connection until you resume it. Runs already going finish."
	launcherResumedNotice = "Resumed. Mergepace starts agents with this connection again."
)

// launcherPausePage is POST /r/{owner}/{name}/agents/launcher-pause
// (paused true) or /launcher-resume with the form field "launcher" (a
// launcher's ID from the page): a repository admin (asked fresh, as Test
// is) pauses or resumes one launcher, as the launcher API does, then goes
// back to the Agents page. A launcher held by a paused agent isn't resumed
// here: resuming the agent does that (launcherHeldRefusal). A resume
// clears the launcher's kept reviewer hold (setLauncherPausedBy), so a
// launcher held for the same account is started again (#2911). Keys
// can't: this is a page form.
func (s *Server) launcherPausePage(paused bool) http.HandlerFunc {
	verb := "resume"
	if paused {
		verb = "pause"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Use POST /api/v1/launchers/{id}/"+verb+" instead.", http.StatusForbidden)
			return
		}
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		id := strings.TrimSpace(r.PostFormValue("launcher"))
		if id == "" || len(id) > 64 || notPlain(id) {
			http.Error(w, "Pick the connection to "+verb+" from the list on Agents, then try again.", http.StatusUnprocessableEntity)
			return
		}
		ctx := r.Context()
		match := func(a agentRow) bool { return a.Name == id && a.IsLauncher }
		may, problem := s.mayEdit(ctx, r, repo)
		switch {
		case problem != "":
			s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
			return
		case !may:
			s.rowFail(w, r, repo, match, "Only the admins of "+repo+" can "+verb+" its connections. Ask one of them.", http.StatusForbidden)
			return
		}
		if s.Launch.Store == nil {
			s.rowFail(w, r, repo, match, launchersNoDBNow, http.StatusServiceUnavailable)
			return
		}
		l, found, err := s.findLauncher(ctx, repo, id)
		switch {
		case err != nil:
			s.Log.Warn("launchers: reading a launcher to "+verb, "repo", repo, "err", err)
			s.rowFail(w, r, repo, match, tryAgainText("Couldn't read this connection", "Nothing changed"), http.StatusServiceUnavailable)
			return
		case !found:
			s.rowFail(w, r, repo, match, launcherGone(repo), http.StatusNotFound)
			return
		}
		if l.Paused != paused {
			if !paused {
				if code, msg := s.launcherHeldRefusal(repo, id); msg != "" {
					s.rowFail(w, r, repo, match, msg, code)
					return
				}
			}
			login, _ := s.userID(r)
			if err := s.setLauncherPausedBy(ctx, l, paused, pagePauseBy(login)); err != nil {
				s.Log.Warn("launchers: page "+verb, "repo", repo, "launcher", id, "err", err)
				s.rowFail(w, r, repo, match, tryAgainText("Couldn't "+verb+" this connection", "Nothing changed"), http.StatusServiceUnavailable)
				return
			}
		}
		done := "resumed"
		if paused {
			done = "paused"
		}
		note := launcherResumedNotice
		if paused {
			note = launcherPausedNotice
		}
		if s.rowDone(w, r, repo, match, note, "launcher="+done) {
			return
		}
		http.Redirect(w, r, agentsPath(repo)+"?launcher="+done, http.StatusSeeOther)
	}
}

// launcherRemovedNotice is the answer to a launcher row's Remove (#3050):
// role is the launcher's role ("" when it has none).
func launcherRemovedNotice(role string) string {
	if role == "" {
		return "Removed. Mergepace stops starting agents through this connection."
	}
	return "Removed. Mergepace stops starting " + role + " agents through this connection."
}

// connRolesAnd is every role l starts in words for a sentence: "builder",
// "builder and reviewer", "builder, reviewer and improver".
func connRolesAnd(l launcher.Launcher) string {
	roles := roleNames(l)
	if len(roles) < 2 {
		return strings.Join(roles, "")
	}
	return strings.Join(roles[:len(roles)-1], ", ") + " and " + roles[len(roles)-1]
}

// launcherRemoveLooser is the answer to a Remove that wasn't removed
// because removing it lets more through than the form said (#4924).
func launcherRemoveLooser(looser []string) string {
	return "Nothing was removed: removing it now lets more through. Looser: " + strings.Join(looser, " ") +
		" Open Change again to see it, then press Remove."
}

// launcherRemovePage is POST /r/{owner}/{name}/agents/launcher-remove with
// the form field "launcher": a repository admin (asked fresh, as Pause and
// Test are) removes one launcher, the same removal as DELETE
// /api/v1/launchers/{id} (removeLauncherNow, asking first with the
// "Looser:" lines the Change form shows, sent back as "confirm", when
// removing it makes reviewer approvals count), then the row goes: over htmx
// its place says what happened (block "agentgone"), otherwise the Agents
// page does. Keys can't use this page address.
func (s *Server) launcherRemovePage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Use DELETE /api/v1/launchers/{id} instead.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	id := strings.TrimSpace(r.PostFormValue("launcher"))
	if id == "" || len(id) > launcher.MaxID || notPlain(id) {
		http.Error(w, "Pick the connection to remove from the list on Agents, then try again.", http.StatusUnprocessableEntity)
		return
	}
	ctx := r.Context()
	match := func(a agentRow) bool { return a.Name == id && a.IsLauncher }
	may, problem := s.mayEdit(ctx, r, repo)
	switch {
	case problem != "":
		s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.rowFail(w, r, repo, match, "Only the admins of "+repo+" can remove its connections. Ask one of them.", http.StatusForbidden)
		return
	}
	if s.Launch.Store == nil {
		s.rowFail(w, r, repo, match, launchersNoDBNow, http.StatusServiceUnavailable)
		return
	}
	login, _ := s.userID(r)
	l, looser, found, err := s.removeLauncherNow(ctx, repo, id, pagePauseBy(login), true, r.PostFormValue("confirm"))
	switch {
	case err != nil:
		f := s.storeFail(err, "remove", launchersCantSave)
		s.rowFail(w, r, repo, match, f.msg, f.status)
		return
	case !found:
		s.rowFail(w, r, repo, match, launcherGone(repo), http.StatusNotFound)
		return
	case len(looser) > 0:
		// The Change form showed other "Looser:" lines, or none: the
		// connections changed since it was opened (#4924).
		s.rowFail(w, r, repo, match, launcherRemoveLooser(looser), http.StatusConflict)
		return
	}
	if isHX(r) {
		s.renderHX(w, r, "agents", "agentgone", launcherRemovedNotice(connRolesAnd(l)))
		return
	}
	http.Redirect(w, r, agentsPath(repo)+"?launcher=removed", http.StatusSeeOther)
}

// agentPauseText is an agent_paused or agent_resumed event in words, for
// the activity list.
func agentPauseText(e events.Event) string {
	who := e.Agent
	if who == "" {
		who = "Someone"
	}
	if e.Kind == events.AgentResumed {
		return fmt.Sprintf("%s resumed the agent %s: it gets new tasks again", who, e.Detail)
	}
	return fmt.Sprintf("%s paused the agent %s: it gets no new tasks", who, e.Detail)
}
