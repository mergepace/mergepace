package web

// Agents seen (#157): every agent name that calls in is kept per
// repository (agents.Book over agents.Store: in memory, or the database),
// with when it was first and last seen, the login behind it and how it
// connects. The repository page lists them folded under Working now, shows
// a new one under "New agents" on the Stuck now card for a day after its
// first call (an agent waiting to be accepted shows in Stuck now itself,
// since it really gets no work), and lets admins
// turn on "Only known agents" (settings.Settings.OnlyKnownAgents): then a
// new name gets no work from next_task or claim_task until an admin
// accepts it there. Turning it on accepts every agent already seen, so
// nothing working now is stopped.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// WhyAgentNotKnown is the Why code of next_task's and claim_task's answer
// to an agent not accepted yet while "Only known agents" is on.
const WhyAgentNotKnown = "agent_not_known"

// agentNotKnownMsg is that answer.
const agentNotKnownMsg = "This agent isn't known here yet. Ask an admin to accept it on the repository page."

// agentsUnreadMsg is the answer while "Only known agents" is on and the
// agents seen can't be read (fail closed).
const agentsUnreadMsg = "Mergepace couldn't read which agents are known here, so it hands out no work while \"Only known agents\" is on. Try again in 1 minute."

// agentsSeenWait bounds one read or write of the agents seen.
const agentsSeenWait = 5 * time.Second

// noteAgentSeen records a call from agent in repo (from seen, once the
// call's own checks passed): through the connector it is the signed-in
// login's; through the API, the access key's maker's, if it has one, with
// the key's ID (seenKeyID). A name ending in a start ID counts as started
// by Mergepace only when that start is real and the caller's (startKnown).
func (s *Server) noteAgentSeen(ctx context.Context, repo, agent string) {
	if s.SeenAgents == nil {
		return
	}
	sg := agents.Sighting{Name: agent}
	var claims agenttoken.Claims
	var caller usageFrom
	if u := mcpUser(ctx); u != nil {
		sg.Connector, sg.Login = true, u.Login
		caller = usageFrom{login: u.Login, id: u.ID, mcp: true}
	} else {
		if by, _ := ctx.Value(ownerKey{}).(string); by != "" {
			sg.Login = by
		}
		caller.login = sg.Login
		if c, ok := ctx.Value(keyClaimsKey{}).(agenttoken.Claims); ok {
			sg.KeyID, claims = seenKeyID(c), c
			caller.id = c.ID
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentsSeenWait)
	defer cancel()
	now := s.Now()
	sg.StartKnown = func(id string) bool { return s.startKnown(ctx, repo, id, caller, claims, now) }
	first, err := s.SeenAgents.Note(ctx, repo, sg, now)
	if err != nil {
		s.Log.Warn("saving an agent seen", "repo", repo, "err", err)
		return
	}
	if first {
		s.Log.Info("new agent", "repo", repo, "agent", agentname.Stable(agent), "login", sg.Login)
	}
}

// startKnown reports whether id is a start Mergepace made in repo for the
// caller, as startIsRuns decides it (startIsBinding decides the same for
// an approval): the call's own start key names it (nothing is read); or it
// is one of repo's starts, at any age (callInStart, #1841: a long run
// stays known), and is the caller's own: offered to the caller's worker
// key (launcher.Start.Holder), or owned by the caller's account
// (startOwner: the account its run called in as, else its launcher's
// runs_as). Start IDs show on the board, so a name ending in one proves
// nothing by itself: "evil-s-<a real ID>" isn't "started by Mergepace".
// Starts or owners that can't be read count as unknown, as does a caller
// with no account (the server-wide key), so the agent isn't called
// "started by Mergepace" on a guess. now is used only by a store that
// can't read one start (callInStart).
func (s *Server) startKnown(ctx context.Context, repo, id string, caller usageFrom, c agenttoken.Claims, now time.Time) bool {
	rc := runCaller{who: caller, holder: seenHolder(caller, c)}
	switch {
	case c.Kind == agenttoken.KindStart && c.Start != "":
		rc.start = c.Start
		ok, _ := s.startIsRuns(ctx, launcher.Start{ID: id}, rc)
		return ok
	case c.Kind == agenttoken.KindWorker && c.Nonce != "":
		rc.worker = c.Nonce
	}
	st, ok, err := s.callInStart(ctx, repo, id, now)
	if err != nil {
		s.Log.Warn("reading the starts for an agent seen", "repo", repo, "err", err)
		return false
	}
	if !ok {
		return false
	}
	ok, err = s.startIsRuns(ctx, st, rc)
	if err != nil {
		s.Log.Warn("reading whose start an agent seen names", "repo", repo, "start", st.ID, "err", err)
		return false
	}
	return ok
}

// seenHolder is the caller's holder as start_info binds a start to it
// (runCaller.holder, #2076): a connector session's account holder, else
// its key's ("token:<nonce>"); "" for the server-wide access key, which
// no bound start matches.
func seenHolder(caller usageFrom, c agenttoken.Claims) string {
	if caller.mcp {
		if caller.id <= 0 {
			return ""
		}
		return lease.AccountHolder(caller.id)
	}
	return keyHolder(c.Nonce)
}

// seenKeyID is the ID of the key an agent's call with c counts as using
// (#275), the one whose cancelling stops the agent: an access key's own
// nonce, a worker key's own nonce for a call made with it directly, a
// run's worker key for its start key (a start key ends with its run, so it
// isn't kept), and "" for a CI job's start key (it has no key of its own)
// a reviewer's approval key (it has no key on the Agents tab either), or a
// key without a nonce. Only the ID is kept, never the key.
func seenKeyID(c agenttoken.Claims) string {
	switch {
	case c.FromCI(), c.FromLauncher():
		return ""
	case c.Kind == agenttoken.KindStart:
		return c.Parent
	case c.Kind == "", c.Kind == agenttoken.KindWorker:
		return c.Nonce
	}
	return ""
}

// knownAgentHeld is the answer when st has "Only known agents" on and
// agent isn't accepted in repo (ok true). Agents that can't be read hold
// every agent (fail closed). The read outlives ctx's cancelling (a caller
// that went away still gets a full answer), not its values.
func (s *Server) knownAgentHeld(ctx context.Context, st settings.Settings, repo, agent string) (route.Result, bool) {
	if !st.OnlyKnownAgents {
		return route.Result{}, false
	}
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return route.Result{Status: route.Wait, Reason: agentsUnreadMsg}, true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentsSeenWait)
	defer cancel()
	a, ok, err := s.SeenAgents.Store.AgentSeen(ctx, repo, agentname.Stable(agent))
	if err != nil {
		s.Log.Warn("reading an agent seen", "repo", repo, "err", err)
		return route.Result{Status: route.Wait, Reason: agentsUnreadMsg}, true
	}
	if !ok || !a.Accepted() {
		return route.Result{Status: route.Wait, Why: WhyAgentNotKnown, Reason: agentNotKnownMsg}, true
	}
	return route.Result{}, false
}

// reviewerNotKnown reports whether can_merge must hand agent no head to
// review in repo because "Only known agents" holds it (knownAgentHeld),
// as next_task and claim_task hold it from tasks. Settings that can't be
// read hold it too (fail closed); a call with no agent name is handed
// nothing anyway.
func (s *Server) reviewerNotKnown(ctx context.Context, repo, agent string) bool {
	if strings.TrimSpace(agent) == "" || s.Settings == nil {
		return false
	}
	_, st, err := s.pauseChecked(repo)
	if err != nil {
		return true
	}
	_, held := s.knownAgentHeld(ctx, st, repo, agent)
	return held
}

// seenAgent is one agent on the repository page.
type seenAgent struct {
	agents.Agent
	// Line is the agent in words, with its first call ("builder-c (first
	// seen 1 Nov 01:12 UTC, via the connector, login octo)").
	Line string
	// Waiting: "Only known agents" is on and it isn't accepted yet.
	Waiting bool
	// Paused: it gets no new tasks because it, or the access key its
	// latest call used, is paused on the Agents page (agentPausedIn).
	Paused bool
}

// seenView is the repository page's part about the agents seen.
type seenView struct {
	Repo string
	List []seenAgent
	// Waiting are the agents waiting to be accepted (shown in Stuck now:
	// they get no work), at most stuck.MaxItems; WaitingMore is how many
	// more there are.
	Waiting     []seenAgent
	WaitingMore int
	// New are the other agents whose first call was in the last day
	// (agents.NewFor), shown under their own heading on the Stuck now
	// card, not as stuck; at most stuck.MaxItems, NewMore more.
	New     []seenAgent
	NewMore int
	// OnlyKnown is "Only known agents"; Admin may accept and switch it;
	// Switchable: this server keeps repository settings.
	OnlyKnown, Admin, Switchable bool
	// Open: the list shows unfolded, for the "see Agents seen here" links
	// (seenOpenQuery).
	Open bool
	Err  string
	// Ask is the "Looser:" question before "Only known agents" goes off
	// (onlyKnownAsk); the switch waits under it.
	Ask *uiLooser
	// OOB: the card is sent out of band (an Overview action's answer, see
	// liveHX), replacing the one on the page.
	OOB bool
}

// seenOpenKey and seenOpenValue make the repository page's query that
// shows Agents seen here unfolded (seenOpenQuery): the "see Agents seen
// here" links of Stuck now go to it (seenView.OpenLink).
const (
	seenOpenKey   = "agents"
	seenOpenValue = "open"
	seenOpenQuery = seenOpenKey + "=" + seenOpenValue
)

// OpenLink is the address of the repository page with Agents seen here
// unfolded, for the "see Agents seen here" links.
func (v seenView) OpenLink() string {
	return "/r/" + v.Repo + "?" + seenOpenQuery + "#agents-seen"
}

// seenLine is a in words for the page.
func seenLine(a agents.Agent) string {
	var b strings.Builder
	b.WriteString(a.Name)
	b.WriteString(" (first seen ")
	b.WriteString(a.FirstSeen.UTC().Format("2 Jan 15:04"))
	b.WriteString(" UTC, ")
	b.WriteString(a.ViaText())
	if a.Login != "" {
		b.WriteString(", login ")
		b.WriteString(a.Login)
	}
	b.WriteString(")")
	return b.String()
}

// seenFor is repo's agents seen for the page, with st the settings in
// force and admin whether the viewer may change them.
func (s *Server) seenFor(ctx context.Context, repo string, st settings.Settings, admin bool) seenView {
	v := seenView{Repo: repo, OnlyKnown: st.OnlyKnownAgents, Admin: admin, Switchable: s.Settings != nil}
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		return v
	}
	ctx, cancel := context.WithTimeout(ctx, agentsSeenWait)
	defer cancel()
	list, err := s.SeenAgents.Listed(ctx, repo, s.Now)
	if err != nil {
		if !errors.Is(err, agents.ErrLoading) {
			s.Log.Warn("reading the agents seen", "repo", repo, "err", err)
		}
		v.Err = "Couldn't read the agents seen here. Mergepace tries again in a few seconds."
		return v
	}
	keyOf := s.seenKeys(ctx, repo, st)
	now := s.Now()
	for _, a := range list {
		sa := seenAgent{Agent: a, Line: seenLine(a), Waiting: st.OnlyKnownAgents && !a.Accepted()}
		_, sa.Paused = agentPausedIn(st, a.Name, keyOf[a.Name])
		v.List = append(v.List, sa)
		switch {
		case sa.Waiting && len(v.Waiting) < stuck.MaxItems:
			v.Waiting = append(v.Waiting, sa)
		case sa.Waiting:
			v.WaitingMore++
		case a.New(now) && len(v.New) < stuck.MaxItems:
			v.New = append(v.New, sa)
		case a.New(now):
			v.NewMore++
		}
	}
	return v
}

// seenKeys is the access key ID each of repo's agents seen counts as
// using (agentKey), as the Agents page reads it, for the key pauses in st:
// the cached list (agents.Book.Listed) doesn't keep key IDs. Nothing is
// read when no pause keeps a key. A read that fails leaves the agents
// paused only by name tagged (the tag only shows; it holds nothing).
func (s *Server) seenKeys(ctx context.Context, repo string, st settings.Settings) map[string]string {
	if !slices.ContainsFunc(st.PausedAgents, func(p settings.AgentPause) bool { return p.Key != "" }) {
		return nil
	}
	list, err := s.SeenAgents.Store.AgentsSeen(ctx, repo)
	if err != nil {
		s.Log.Warn("reading the agents seen's keys", "repo", repo, "err", err)
		return nil
	}
	keys := make(map[string]string, len(list))
	for _, a := range list {
		keys[a.Name] = agentKey(a)
	}
	return keys
}

// seenOn is seenFor for the page r asks for: the settings in force for
// repo, and whether the viewer is its admin.
func (s *Server) seenOn(r *http.Request, repo string) *seenView {
	var st settings.Settings
	if s.Settings != nil {
		st = s.Settings.For(repo)
	}
	v := s.seenFor(r.Context(), repo, st, s.canEdit(r.Context(), r, repo))
	v.Ask, _ = r.Context().Value(seenAskKey{}).(*uiLooser)
	v.Open = v.Ask != nil || r.URL.Query().Get(seenOpenKey) == seenOpenValue
	return &v
}

// agentsSeenRoutes adds the repository page's Accept and "Only known
// agents".
func (s *Server) agentsSeenRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/agents/accept", s.ui(s.acceptAgentPage))
	mux.Handle("POST /r/{owner}/{name}/agents/only-known", s.ui(s.onlyKnownPage))
	mux.Handle("POST /r/{owner}/{name}/agents/forget", s.ui(s.forgetAgentPage))
}

// agentForgotten is the answer to Forget on an Older row.
const agentForgotten = "Forgotten. If it calls in again, it shows up as new."

// forgetAgentPage is POST /r/{owner}/{name}/agents/forget with the form
// field "agent" (a name listed under "Past sessions" or "Not seen for a while"): a repository admin (asked
// fresh from GitHub) removes it from the agents seen. Keys, claims and
// history stay; a later call by that name shows as new. Over htmx the row's
// place says what happened (block "agentgone"). With "Only known agents"
// on, a forgotten agent has to be accepted again, which is stricter, never
// looser.
func (s *Server) forgetAgentPage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Forget an agent on Agents.", http.StatusForbidden)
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
	name := agentname.Stable(r.PostFormValue("agent"))
	if name == "" || len(name) > agents.MaxName || notPlain(name) {
		http.Error(w, "Pick the agent to forget under Past sessions or Not seen for a while on Agents, then try again.", http.StatusUnprocessableEntity)
		return
	}
	match := func(a agentRow) bool { return a.Name == name && !a.IsLauncher }
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		s.rowFail(w, r, repo, match, problem, http.StatusServiceUnavailable)
		return
	case !may:
		s.rowFail(w, r, repo, match, "Only the admins of "+repo+" can forget an agent. Ask one of them.", http.StatusForbidden)
		return
	}
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		s.rowFail(w, r, repo, match, "This server keeps no list of agents. Whoever runs it sets it up again.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), agentsSeenWait)
	defer cancel()
	if _, err := s.SeenAgents.ForgetAgent(ctx, repo, name); err != nil {
		s.Log.Warn("forgetting an agent", "repo", repo, "err", err)
		s.rowFail(w, r, repo, match, tryAgainText("Couldn't forget the agent", "Nothing changed"), http.StatusServiceUnavailable)
		return
	}
	who, _ := s.userID(r)
	s.Log.Info("agent forgotten", "repo", repo, "by", who, "agent", name)
	s.addAudit(repo, events.AgentForgotten, pagePauseBy(who), name)
	if isHX(r) {
		s.renderHX(w, r, "agents", "agentgone", agentForgotten)
		return
	}
	http.Redirect(w, r, repoPath(repo)+"/agents", http.StatusSeeOther)
}

// seenAdmin checks a page form for the agents seen: the repository named
// in the path, the form read, and its admin asked fresh from GitHub (it
// changes who may take work). It answers and reports false otherwise.
// With live set (accept), a refusal for an htmx post is said above the live
// cards (liveFail), as for the other actions of the cards.
func (s *Server) seenAdmin(w http.ResponseWriter, r *http.Request, live bool) (repo, who string, ok bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Accept agents on the repository page.", http.StatusForbidden)
		return "", "", false
	}
	repo, ok = s.pathRepo(w, r)
	if !ok {
		return "", "", false
	}
	fail := func(w http.ResponseWriter, r *http.Request, repo, msg string, code int) {
		if live {
			s.liveFail(w, r, repo, msg, code)
			return
		}
		http.Error(w, msg, code)
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		fail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return "", "", false
	}
	may, problem := s.mayEdit(r.Context(), r, repo)
	switch {
	case problem != "":
		fail(w, r, repo, problem, http.StatusServiceUnavailable)
		return "", "", false
	case !may:
		fail(w, r, repo, "Only the admins of "+repo+" can accept agents or change \"Only known agents\". Ask one of them.", http.StatusForbidden)
		return "", "", false
	}
	if s.SeenAgents == nil || s.SeenAgents.Store == nil {
		fail(w, r, repo, "This server keeps no list of agents. Whoever runs it sets it up again.", http.StatusServiceUnavailable)
		return "", "", false
	}
	if s.Auth != nil {
		if u := s.Auth.Current(r); u != nil {
			who = u.Login
		}
	}
	return repo, pagePauseBy(who), true
}

// acceptAgentPage is POST /r/{owner}/{name}/agents/accept with the form
// field "agent" (a name from the page): an admin accepts it, so it gets
// work while "Only known agents" is on, then goes back to the repository
// page.
func (s *Server) acceptAgentPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.seenAdmin(w, r, true)
	if !ok {
		return
	}
	name := agentname.Stable(r.PostFormValue("agent"))
	if name == "" || len(name) > agents.MaxName || notPlain(name) {
		s.liveFail(w, r, repo, "Pick the agent to accept from the repository page, then try again.", http.StatusUnprocessableEntity)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), agentsSeenWait)
	defer cancel()
	if _, known, err := s.SeenAgents.Store.AgentSeen(ctx, repo, name); err != nil {
		s.liveFail(w, r, repo, tryAgainText("Couldn't read the agents seen here", "Nothing was accepted"), http.StatusServiceUnavailable)
		return
	} else if !known {
		s.liveFail(w, r, repo, "Mergepace hasn't seen an agent named "+name+" here. Pick one from the repository page.", http.StatusUnprocessableEntity)
		return
	}
	if _, err := s.SeenAgents.Store.AcceptAgents(ctx, repo, name, who, s.Now()); err != nil {
		s.Log.Warn("accepting an agent", "repo", repo, "err", err)
		s.liveFail(w, r, repo, message.CouldntSave("the accepted agent").Text(), http.StatusServiceUnavailable)
		return
	}
	s.SeenAgents.Forget(repo)
	s.Log.Info("agent accepted", "repo", repo, "by", who, "agent", name)
	s.addAgentAccepted(repo, who, events.AgentAcceptedDetail(name))
	if s.liveApply(w, r, repo, acceptedCards) {
		return
	}
	http.Redirect(w, r, repoPath(repo), http.StatusSeeOther)
}

// acceptedCards is the change accepting an agent makes to the kept cards:
// none. The agents-seen card is built again for each viewer from the saved
// list (the cache was forgotten above), so the answer already shows it; the
// rest of the cards only age, and the read behind the answer renews them.
func acceptedCards(*liveData) {}

// onlyKnownPage is POST /r/{owner}/{name}/agents/only-known with the form
// field "on" ("1" or "0"): an admin turns "Only known agents" on or off.
// Turning it on first accepts every agent already seen, so nothing working
// now is stopped; asking to turn it on while it is already on accepts
// nobody (nothing gets looser silently).
func (s *Server) onlyKnownPage(w http.ResponseWriter, r *http.Request) {
	repo, who, ok := s.seenAdmin(w, r, false)
	if !ok {
		return
	}
	if s.Settings == nil {
		http.Error(w, "This server keeps no repository settings, so \"Only known agents\" can't be turned on. Whoever runs it sets up the database.", http.StatusServiceUnavailable)
		return
	}
	if !s.settingsReady() {
		http.Error(w, "Saved settings are still loading. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	var on bool
	switch r.PostFormValue("on") {
	case "1":
		on = true
	case "0":
	default:
		http.Error(w, "Use the switch on the repository page, then try again.", http.StatusUnprocessableEntity)
		return
	}
	if on && s.Settings.Fresh != nil {
		// Read the saved row first, so "already on" counts when another
		// server copy turned it on seconds ago.
		s.Settings.Fresh(repo)
	}
	if !on && s.Settings.For(repo).OnlyKnownAgents {
		ctx, cancel := context.WithTimeout(r.Context(), agentsSeenWait)
		list, err := s.SeenAgents.Store.AgentsSeen(ctx, repo)
		cancel()
		if err != nil {
			s.Log.Warn("reading the agents seen", "repo", repo, "err", err)
			http.Error(w, tryAgainText("Couldn't read the agents waiting to be accepted", "\"Only known agents\" stays on"), http.StatusServiceUnavailable)
			return
		}
		if ask := onlyKnownAsk(list, repo, postedConfirm(r)); ask != nil {
			if r.PostForm.Has(panelField) { // its panel asked already, about other agents
				http.Error(w, panelStale, http.StatusConflict)
				return
			}
			s.repoPage(w, r.WithContext(context.WithValue(r.Context(), seenAskKey{}, ask)))
			return
		}
	}
	if on && s.Settings.For(repo).OnlyKnownAgents {
		// Already on (a stale page, a second submit, or another copy):
		// accept nobody, as accepting every agent waiting would let them
		// all work with no "Looser:" list. Waiting agents are accepted
		// one by one.
		http.Redirect(w, r, seenView{Repo: repo}.OpenLink(), http.StatusSeeOther)
		return
	}
	now := s.Now().UTC()
	accepted := 0
	if on {
		ctx, cancel := context.WithTimeout(r.Context(), agentsSeenWait)
		n, err := s.SeenAgents.Store.AcceptAgents(ctx, repo, "", who, now)
		cancel()
		if err != nil {
			s.Log.Warn("accepting the agents seen", "repo", repo, "err", err)
			http.Error(w, tryAgainText("Couldn't accept the agents already working here", "\"Only known agents\" stays off"), http.StatusServiceUnavailable)
			return
		}
		accepted = n
	}
	// The cutoff for agents first seen meanwhile is taken before the save:
	// one first seen after it must wait (acceptSeenBefore).
	cutoff := s.Now()
	changed := false
	_, _, err := s.Settings.Update(repo, func(st *settings.Settings) {
		changed = st.OnlyKnownAgents != on
		if changed {
			st.OnlyKnownAgents = on
			st.UpdatedBy, st.UpdatedAt = who, now
		}
	})
	if err != nil {
		what := "\"Only known agents\" wasn't turned on: "
		if !on {
			what = "\"Only known agents\" wasn't turned off: "
		}
		writePagePauseErr(w, s.pauseSaveErr(repo, what, err))
		return
	}
	if on && changed {
		// An agent first seen between accepting and the save got no hold
		// (the setting was still off) but isn't accepted: accept it too,
		// as working before the switch. One first seen after the cutoff
		// waits, as it should. When another copy or request turned it on
		// meanwhile, nothing more is accepted here.
		accepted += s.acceptSeenBefore(r.Context(), repo, who, cutoff)
	}
	if on && changed && accepted > 0 {
		s.addAgentAccepted(repo, who, events.AgentsAcceptedDetail(accepted))
	}
	s.SeenAgents.Forget(repo)
	s.Log.Info("only known agents", "repo", repo, "by", who, "on", on)
	if changed {
		// Turning it off lets unknown agents work again: looser, so it
		// also gets "Change back" and the Needs-you notice.
		s.addSettingChanged(repo, who, []settingMove{{name: "Only known agents", was: onOffWords(!on), now: onOffWords(on), looser: !on}}, !on)
	}
	s.afterSettings(repo)
	// Back to the switch, unfolded: it says whether it is on.
	http.Redirect(w, r, seenView{Repo: repo}.OpenLink(), http.StatusSeeOther)
}

// seenAskKey carries onlyKnownAsk's question to the repository page.
type seenAskKey struct{}

// onlyKnownLooser is the "Looser:" lines of turning "Only known agents"
// off now: a new agent gets work unaccepted, and the agents waiting (how
// many, up to three names) get it too. They are read fresh, so a page made
// before another agent started to wait sends a key that no longer matches.
func onlyKnownLooser(list []agents.Agent) []string {
	lines := []string{"Looser: a new agent gets work without being accepted."}
	var names []string
	for _, a := range list {
		if !a.Accepted() {
			names = append(names, a.Name)
		}
	}
	if len(names) == 0 {
		return lines
	}
	slices.Sort(names)
	word, shown := "agents", strings.Join(names[:min(3, len(names))], ", ")
	if len(names) == 1 {
		word = "agent"
	}
	if len(names) > 3 {
		shown += " and " + strconv.Itoa(len(names)-3) + " more"
	}
	return append(lines, "Looser: "+strconv.Itoa(len(names))+" "+word+" waiting to be accepted get work at once ("+shown+").")
}

// onlyKnownAsk is the question before "Only known agents" goes off, from
// the agents list as it is now; nil when posted is already the key of its
// lines (the yes button). A list that can't be read gives an error.
func onlyKnownAsk(list []agents.Agent, repo, posted string) *uiLooser {
	lines := onlyKnownLooser(list)
	key := looserKey(lines)
	if posted == key {
		return nil
	}
	use := uiPostAction("", repoPath(repo)+"/agents/only-known", "on", "0", "confirm", key)
	use.Plain, use.Primary = true, true
	return uiLooserAsk("only-known-ask", use, &uiAction{Href: seenView{Repo: repo}.OpenLink()}, lines...).In(looser.Of(looser.OnlyKnown))
}

// acceptSeenBefore accepts, by who, each of repo's agents not accepted yet
// whose first call was before cutoff, re-reading the list, and returns how
// many it accepted. A read or save that fails leaves them waiting
// (stricter), for an admin to accept.
func (s *Server) acceptSeenBefore(ctx context.Context, repo, who string, cutoff time.Time) (n int) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentsSeenWait)
	defer cancel()
	list, err := s.SeenAgents.Store.AgentsSeen(ctx, repo)
	if err != nil {
		s.Log.Warn("re-reading the agents seen", "repo", repo, "err", err)
		return 0
	}
	for _, a := range list {
		if a.Accepted() || !a.FirstSeen.Before(cutoff) {
			continue
		}
		if _, err := s.SeenAgents.Store.AcceptAgents(ctx, repo, a.Name, who, s.Now()); err != nil {
			s.Log.Warn("accepting an agent seen", "repo", repo, "err", err)
			return n
		}
		n++
	}
	return n
}

// addAgentAccepted records that who accepted agents in repo (detail is
// events.AgentAcceptedDetail's or AgentsAcceptedDetail's), after the save
// succeeded; a refused accept records nothing.
func (s *Server) addAgentAccepted(repo, who, detail string) {
	if s.Events == nil {
		return
	}
	s.Events.Add(events.Event{At: s.now(), Repo: repo, Kind: events.AgentAccepted, Agent: who, Detail: detail})
}
