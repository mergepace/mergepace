package web

import (
	"time"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/httpjson"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// apiMethods is each API address and the one method it takes. The routes
// are registered from it, and an address used with another method answers
// 405 with this method in Allow (see notFound).
var apiMethods = map[string]string{
	"/api/v1/next":    http.MethodPost,
	"/api/v1/claim":   http.MethodPost,
	"/api/v1/renew":   http.MethodPost,
	"/api/v1/release": http.MethodPost,
	// Files a claim needs beyond its paths (add_files, #2976).
	"/api/v1/add-files": http.MethodPost,
	"/api/v1/leases":    http.MethodGet,
	"/api/v1/tasks":     http.MethodGet,
	"/api/v1/status":    http.MethodGet,
	"/api/v1/can-merge": http.MethodPost,
	"/api/v1/approve":   http.MethodPost,
	// A kind of reviewer asks for changes (request_changes, #1514).
	"/api/v1/request-changes": http.MethodPost,
	// An agent reports the checks it ran on a pull request's head (#154).
	"/api/v1/checks": http.MethodPost,
	"/api/v1/usage":  http.MethodPost,
	// A fix-main builder reports main's failure is flaky (api_flakymain.go, #35).
	"/api/v1/flaky-main": http.MethodPost,
	"/api/v1/export":     http.MethodGet,
	// The stats of one repository and period (stats.go).
	"/api/v1/stats": http.MethodGet,
	// A repository's alerts, for a daily summary (alerts.go).
	"/api/v1/alerts": http.MethodGet,
	// A worker key asks for a start key for one start (#465).
	"/api/v1/work/start-key": http.MethodPost,
	"/api/v1/work/logout":    http.MethodPost,
	"/api/v1/work/peek":      http.MethodPost,
	"/api/v1/work/end":       http.MethodPost,
	"/api/v1/work/wait":      http.MethodGet,
	"/api/v1/work/ack":       http.MethodPost,
	// A machine builder's git access for one repository (api_gitaccess.go, #6510).
	"/api/v1/work/git": http.MethodPost,
	// A start's worker reports the skills it put in place, before its
	// agent starts (api_work.go, #1365).
	"/api/v1/work/skills": http.MethodPost,
	// A run's sign of life, once a minute from its worker (api_work.go, #1861).
	"/api/v1/work/alive": http.MethodPost,
	// Pause everything, and resume (pause.go).
	"/api/v1/pause":  http.MethodPost,
	"/api/v1/resume": http.MethodPost,
	// What happened in a repository over a period, for the improver
	// (teamreport.go).
	"/api/v1/repos/{owner}/{name}/team-report": http.MethodGet,
	// An improver run sends a proposal (proposals.go, #3408); GET on the
	// same path, beside it in apiRoutes, lists the new ones.
	"/api/v1/repos/{owner}/{name}/proposals": http.MethodPost,
	// A security reviewer run sends a finding (securityfindings.go, #5351).
	"/api/v1/security-findings": http.MethodPost,
}

// API routes, used by `mergepace next`, `claim`, `renew` and `release` and by
// any agent that speaks HTTP.
func (s *Server) apiRoutes(mux *http.ServeMux) {
	workSkillsH := workSkills(skillsNote(s))
	handlers := map[string]http.HandlerFunc{
		"/api/v1/next":                             s.apiNext,
		"/api/v1/claim":                            s.apiClaim,
		"/api/v1/renew":                            s.apiRenew,
		"/api/v1/release":                          s.apiRelease,
		"/api/v1/add-files":                        s.apiAddFiles,
		"/api/v1/leases":                           s.apiLeases,
		"/api/v1/tasks":                            s.apiTasks,
		"/api/v1/status":                           s.apiStatus,
		"/api/v1/can-merge":                        s.apiCanMerge,
		"/api/v1/approve":                          s.apiApprove,
		"/api/v1/request-changes":                  s.apiRequestChanges,
		"/api/v1/checks":                           s.apiChecks,
		"/api/v1/usage":                            s.apiUsage,
		"/api/v1/export":                           s.apiExport,
		"/api/v1/stats":                            s.apiStats,
		"/api/v1/alerts":                           s.apiAlerts,
		"/api/v1/work/start-key":                   s.apiStartKey,
		"/api/v1/work/logout":                      s.apiWorkLogout,
		"/api/v1/work/peek":                        s.apiWorkPeek,
		"/api/v1/work/end":                         s.apiWorkEnd,
		"/api/v1/work/wait":                        s.apiWorkWait,
		"/api/v1/work/ack":                         s.apiWorkAck,
		"/api/v1/work/git":                         s.apiWorkGit,
		"/api/v1/work/alive":                       workAlive(s),
		"/api/v1/pause":                            s.apiPause,
		"/api/v1/resume":                           s.apiResume,
		"/api/v1/repos/{owner}/{name}/team-report": s.apiTeamReport,
		"/api/v1/repos/{owner}/{name}/proposals":   s.apiPropose,
		"/api/v1/security-findings":                s.apiSecurityFinding,
		"/api/v1/flaky-main":                       s.apiFlakyMain,
		"/api/v1/work/skills":                      workSkillsH,
	}
	for path, h := range handlers {
		method, ok := apiMethods[path]
		if !ok {
			panic("web: API path without a method in apiMethods: " + path)
		}
		var hh http.Handler = s.auth(apiCaller(h))
		if path == "/api/v1/export" {
			// An organization's or a project's download is for people on
			// the pages too (export.go, exportRoute).
			hh = s.exportRoute(hh)
		}
		mux.Handle(method+" "+path, hh)
	}
	if len(handlers) != len(apiMethods) {
		panic("web: apiMethods lists a path with no handler")
	}
	s.launcherRoutes(mux)  // several methods per address, so not in apiMethods
	s.taskWriteRoutes(mux) // POST, PATCH and DELETE beside GET /api/v1/tasks (tasks.go)
	s.taskHookRoutes(mux)  // the signed task webhook, without an access key (taskhook.go)
	s.integrationRoutes(mux)
	s.levelsRoutes(mux) // settings at levels (levels.go)
	// A run Mergepace started asks what it was started for (start_info).
	mux.Handle("GET /api/v1/starts/{start_id}", s.auth(apiCaller(s.apiStartInfo)))
	mux.Handle("POST /api/v1/starts/{start_id}/end", s.auth(apiCaller(s.apiEndStart)))
	// One reference's pinned text, framed as data (references.go).
	mux.Handle("GET /api/v1/references/{id}", s.auth(apiCaller(s.apiReference)))
	// The new improvement proposals, for any key for the repository
	// (proposals.go, #3408); POST is in apiMethods.
	mux.Handle("GET /api/v1/repos/{owner}/{name}/proposals", s.auth(apiCaller(s.apiProposals)))
	// The agents a repository needs against what is connected (agentplan.go).
	mux.Handle("GET /api/v1/repos/{owner}/{name}/agent-plan", s.auth(apiCaller(s.apiAgentPlan)))
	// The key maker's own notifications (notify.go).
	mux.Handle("GET /api/v1/notifications", s.auth(apiCaller(s.apiNotifications)))
	// The "CI is fixed" button on Stuck now's ci_not_started item: a page
	// form, for people only.
	mux.Handle("POST /r/{owner}/{name}/ci-fixed", s.ui(s.ciFixed))
	// The "Remove needs-answer" button on a question_settled item: a page
	// form, for people only (#3365).
	mux.Handle("POST /r/{owner}/{name}/remove-question-label", s.ui(s.removeQuestionLabel))
	// Add the task label and Dismiss on a triage note in Today › Needs
	// you: page forms, for people only (triageneeds.go, #5833).
	mux.Handle("POST /r/{owner}/{name}"+triageLabelPath, s.ui(s.triageLabel))
	mux.Handle("POST /r/{owner}/{name}"+triageDismissPath, s.ui(s.triageDismiss))
	// A question's option buttons in Today › Needs you: a page form, for
	// people with write access only (decisionanswer.go, #5269).
	mux.Handle("POST /r/{owner}/{name}"+answerPath, s.ui(s.answerQuestion))
	// "Close it" on a "Looks fixed: close?" item in Today › Needs you: a
	// page form, for people with write access only (flakyclose_item.go, #332).
	mux.Handle("POST /r/{owner}/{name}"+flakyClosePath, s.ui(s.flakyClosePress))
	mux.Handle("POST /r/{owner}/{name}"+doneClosePath, s.ui(doneClosePress(s)))
	mux.Handle("POST /r/{owner}/{name}"+newDefaultsPath, s.ui(newDefaultsPress(s)))
	// "Pause everything" and "Resume" on the pages (pause.go).
	mux.Handle("POST /r/{owner}/{name}/pause", s.ui(s.pausePage))
	mux.Handle("POST /r/{owner}/{name}/resume", s.ui(s.resumePage))
	// Pause and Resume per agent on the Agents page (agents.go).
	s.agentPauseRoutes(mux)
	// "Stop this run" on the Agents page (stoprun.go).
	s.stopRunRoutes(mux)
	// "How much can agents use?" on the Agents tab (agents.go).
	s.agentUsageRoutes(mux)
	// Accept and "Only known agents" on the repository page (agentsseen.go).
	s.agentsSeenRoutes(mux)
}

// ciFixed is POST /r/{owner}/{name}/ci-fixed (launch design, "CI not
// moving"): a person says CI runs again, which ends ci_not_started's hold
// on new work. With sign-in it needs write access to the repository (asked
// fresh from GitHub); without sign-in, whoever may open the pages may
// press it. It is recorded in the event log (ci_fixed), and the dispatcher
// runs again at once. If CI still doesn't start, the item comes back after
// 30 minutes.
func (s *Server) ciFixed(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can press “CI is fixed”: access keys, the server-wide access key and the connector can't. Open Today and press it under Needs you.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	who := ""
	if s.Auth != nil {
		u := s.Auth.Current(r)
		if u == nil || s.App == nil {
			s.liveFail(w, r, repo, "Pressing “CI is fixed” needs GitHub sign-in and the GitHub App on this server, so Mergepace can check you have write access to "+repo+". Whoever runs this server sets them up.", http.StatusForbidden)
			return
		}
		perm, err := s.permission(r.Context(), u.Login, u.ID, repo, true)
		if err != nil {
			s.Log.Warn("CI is fixed: access check", "repo", repo, "err", err)
			s.liveFail(w, r, repo, accessProblem(err), http.StatusServiceUnavailable)
			return
		}
		if perm != "admin" && perm != "maintain" && perm != "write" {
			s.liveFail(w, r, repo, "Only people with write access to "+repo+" can say its CI is fixed. Ask someone who has it.", http.StatusForbidden)
			return
		}
		who = u.Login
	}
	s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.CIFixed, Agent: who})
	s.Launch.kick(repo)
	if s.liveApply(w, r, repo, ciFixedCards) {
		return
	}
	http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
}

// ciFixedCards is the change "CI is fixed" makes to the cards: the
// ci_not_started item is no longer in Stuck now.
func ciFixedCards(d *liveData) {
	d.afterChange(func(d *liveData) {
		d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool { return l.Kind == stuck.CINotStarted })
	})
}

// removeQuestionLabel is POST /r/{owner}/{name}/remove-question-label
// (launch design, "Questions waiting for a person"): the button on a
// question_settled item, which removes the question label from the task
// named in "ref" once its questions are all answered. It writes to the
// repository only when a person presses it, and only for an item that is
// settled now (checked again here). With sign-in it needs write access to
// the repository, as "CI is fixed" does. When the code host refuses (Mergepace
// has no Issues: write), the answer says to remove the label on the issue.
func (s *Server) removeQuestionLabel(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can press this button: access keys, the server-wide access key and the connector can't. Open Today and press it under Needs you.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if s.Router == nil {
		s.liveFail(w, r, repo, "This server isn't handing out tasks, so it has no question label to remove.", http.StatusServiceUnavailable)
		return
	}
	if s.Auth != nil {
		u := s.Auth.Current(r)
		if u == nil || s.App == nil {
			s.liveFail(w, r, repo, "Removing the label needs GitHub sign-in and the GitHub App on this server, so Mergepace can check you have write access to "+repo+". Whoever runs this server sets them up.", http.StatusForbidden)
			return
		}
		perm, err := s.permission(r.Context(), u.Login, u.ID, repo, true)
		if err != nil {
			s.Log.Warn("remove question label: access check", "repo", repo, "err", err)
			s.liveFail(w, r, repo, accessProblem(err), http.StatusServiceUnavailable)
			return
		}
		if perm != "admin" && perm != "maintain" && perm != "write" {
			s.liveFail(w, r, repo, "Only people with write access to "+repo+" can remove its question label. Ask someone who has it.", http.StatusForbidden)
			return
		}
	}
	ref := strings.TrimSpace(r.PostFormValue("ref"))
	// Only a question nobody is left to answer: read fresh, not from a
	// page that may be old.
	questionsOf(s).q.Forget(repo)
	asked, _ := questionsOf(s).Asked(r.Context(), repo)
	settled := false
	for _, a := range asked {
		if a.Ref == ref && a.Settled {
			settled = true
		}
	}
	if !settled {
		s.liveFail(w, r, repo, ref+" has a question waiting again, or no longer has the label. Nothing was changed.", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.Router.RemoveQuestionLabel(ctx, repo, ref); err != nil {
		var ge *github.Error
		if errors.Is(err, route.ErrNoLabelRemoval) || (errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound)) {
			s.liveFail(w, r, repo, "Mergepace may not change labels here (it needs Issues: write). Open "+ref+" on the code host and remove the label yourself.", http.StatusForbidden)
			return
		}
		s.Log.Warn("remove question label", "repo", repo, "ref", ref, "err", err)
		s.liveFail(w, r, repo, "Couldn't reach the code host just now. Try again in a minute.", http.StatusBadGateway)
		return
	}
	questionsOf(s).q.Forget(repo)
	s.Log.Info("question label removed", "repo", repo, "ref", ref)
	s.Launch.kick(repo)
	if s.liveApply(w, r, repo, labelRemovedCards(ref)) {
		return
	}
	http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
}

// labelRemovedCards is the change removing the question label from task ref
// makes to the cards: its question_settled item is gone from Stuck now.
func labelRemovedCards(ref string) func(*liveData) {
	return func(d *liveData) {
		d.afterChange(func(d *liveData) {
			d.Stuck = slices.DeleteFunc(slices.Clone(d.Stuck), func(l stuckLine) bool {
				return l.Kind == stuck.QuestionSettled && l.Ref == ref
			})
		})
	}
}

// claimsUnreadMsg answers a call when the claims can't be read just now.
const claimsUnreadMsg = "Couldn't read the claims just now, so nothing changed. Keep working and try again in a minute."

type apiRequest struct {
	Repo    string   `json:"repo"`
	Agent   string   `json:"agent"`
	Task    string   `json:"task"`
	Paths   []string `json:"paths"`
	LeaseID string   `json:"lease_id"`
	PR      int      `json:"pr"`
	Head    string   `json:"head"`
	// RulesVersion is the rules_version the caller last saw, for the calls
	// whose answers carry the rules (next, claim, can_merge, approve): when it
	// is still in force the rules are left out (rulesPart.unlessSent).
	RulesVersion string `json:"rules_version"`
	// Reason and Why are for release only: reason no_docs_needed and a
	// one-line why close a docs task, as the connector's release_claim.
	Reason string `json:"reason"`
	Why    string `json:"why"`
	// Proof is for release with reason already_done only (#64): the
	// tests, files or pull requests that show the task's Done when
	// already holds.
	Proof []string `json:"proof"`
	// PushedBranch is for release only: the branch the work was pushed
	// to when its pull request couldn't be opened (#6256).
	PushedBranch string `json:"pushed_branch"`
	// Question and After are for release only, from a run that can't
	// write to the code host itself (#6510): Mergepace asks the question
	// on the task's issue, or adds its "After: #N" line (releaseAsks).
	Question string `json:"question"`
	After    string `json:"after"`
	// EndedFast is for release only, from a worker whose agent ended within
	// two minutes of its start with the claim still held (#6509): the
	// give-back doesn't count toward setting the task aside (agent_failfast.go).
	EndedFast bool `json:"ended_fast"`
	// Checks are for checks only: the checks an agent ran on Head (#154).
	Checks []checkReport `json:"checks"`
	// Test is for flaky-main only: the flaky test's name, kept as data
	// (#35, as report_flaky_main's).
	Test string `json:"test"`
	// Principles are for approve only: the reviewer's answer to each
	// principle it checked (#3723), as approve_pr's (#4555).
	Principles []approvals.Answer `json:"principles"`
	// Findings are for request-changes only: what a kind of reviewer asks
	// to change (#1514), kept as outside text. Kind is never taken: a
	// request that sends one is refused, as the kind is the start's.
	Findings string `json:"findings"`
	Kind     string `json:"kind"`
	// CouldntTry is for request-changes only: the Try the app reviewer
	// couldn't start the app, and Findings says why (#1524).
	CouldntTry bool `json:"couldnt_try"`
}

func readReq(w http.ResponseWriter, r *http.Request) (apiRequest, bool) {
	var req apiRequest
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if msg := wrongFieldMsg(err); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return req, false
		}
		writeErr(w, http.StatusBadRequest, "The request body must be JSON.")
		return req, false
	}
	req.Agent = strings.TrimSpace(req.Agent)
	// A run a person stopped (#1020) gets no answer (stoprun.go). A call
	// the key may not make isn't checked here: its handler refuses it as
	// for any other run, so the answer doesn't tell whether that run was
	// stopped (mayAskStop).
	if s, ok := r.Context().Value(callInServer{}).(*Server); ok {
		repo, agent, err := s.apiCallRun(r, req)
		if err != nil {
			// The claim can't be read, so whose run this is can't be
			// told: refuse rather than check the body's name instead.
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, msgStopUnread)
			return req, false
		}
		if repo == "" {
			repo = scope(r) // a key's own repository
		}
		if mayAskStop(r, repo, agent) && !s.apiStopped(w, r, repo, agent) {
			return req, false
		}
	}
	noteAPICallIn(r, req) // a run started by Mergepace calls in (callin.go)
	return req, true
}

// seen records a call from agent in repo as news for its claims
// (lease.Store.Seen): each claim the agent holds there, made by the same
// holder (route.HolderFrom(ctx)), then lasts the repository's claim length
// from now. Callers run it only after all their own checks have passed (a
// refused call isn't news); every agent call, through the API or the
// connector, comes through here that way, so a claim ends only once its
// agent has gone quiet. The agent's name is kept as seen in repo too
// (noteAgentSeen, #157); a read-only call (the status) uses seenNews, so
// a name that only reads isn't listed and doesn't push out names still
// waiting to be accepted.
func (s *Server) seen(ctx context.Context, repo, agent string) {
	if s.Router == nil || !validRepo(repo) || agent == "" || len(agent) > 2*maxAgentName || notPlain(agent) {
		return
	}
	s.noteRepoActive(repo) // the merge check sweep's pace (#3628)
	// Before anything is recorded for it: a token-only server's first
	// sight of a repository may be an agent's call (#1465).
	s.startNewSeen(ctx, repo)
	s.noteAgentSeen(ctx, repo, agent)
	s.seenNews(ctx, repo, agent)
}

// seenNews is seen for a read-only call: news for agent's claims only,
// without keeping its name as seen.
func (s *Server) seenNews(ctx context.Context, repo, agent string) {
	if s.Router == nil || !validRepo(repo) || agent == "" || len(agent) > 2*maxAgentName || notPlain(agent) {
		return
	}
	s.noteRepoActive(repo) // the merge check sweep's pace (#3628)
	// While the settings in force can't be read (TTLFor) news is still
	// noted, each claim lasting the length it was last given
	// (Router.NewsTTL): no claim's length changes on settings that aren't
	// the repository's, and a working agent's claim doesn't run out
	// meanwhile.
	if _, err := s.Router.Leases.SeenEach(repo, agent, route.HolderFrom(ctx), s.Router.NewsTTL(repo), s.Now()); err != nil {
		s.Log.Warn("saving a claim's news", "repo", repo, "err", err)
	}
}

func validRepoAgent(w http.ResponseWriter, req apiRequest) bool {
	if !validRepo(req.Repo) {
		writeErr(w, http.StatusUnprocessableEntity, `"repo" must be owner/name, for example acme/app.`)
		return false
	}
	if req.Agent == "" || len(req.Agent) > maxAgentName || notPlain(req.Agent) {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`"agent" must be a name of 1 to %d characters, for example builder-1.`, maxAgentName))
		return false
	}
	return true
}

// handoutOK answers 503 with Retry-After, and reports false, when no task
// may be handed out in repo now (handoutRefusal: its ID isn't known yet).
func (s *Server) handoutOK(w http.ResponseWriter, r *http.Request, repo string) bool {
	if err := s.handoutRefusal(r.Context(), repo); err != nil {
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	return true
}

// removedKeyText refuses a key for repo once the app was removed from it.
// next_task starts with the same words as everywhere else; every answer
// names the repository: a key's caller may not have named it.
func removedKeyText(r *http.Request, repo string) string {
	if r != nil && r.URL.Path == "/api/v1/next" {
		return removedText + " (Its app is no longer installed on " + repo + ".)"
	}
	return "Mergepace was removed from " + repo + " on GitHub (its app is no longer installed there), so this key doesn't work. Ask an admin to add it back."
}

func writeJSON(w http.ResponseWriter, code int, v any) { httpjson.WriteIndented(w, code, v) }

// apiCaller names the API as the caller of the git host reads it makes.
func apiCaller(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r.WithContext(integration.WithCaller(r.Context(), "api")))
	}
}

// limitText is the answer for a call that failed because the git host's
// (or another service's) API limit is used up: the limit in one sentence,
// with the reset time, and what to do. ok is false for any other error.
func limitText(err error, now time.Time) (msg string, until time.Time, ok bool) {
	l, ok := integration.AsLimit(err)
	if !ok {
		return "", time.Time{}, false
	}
	return l.LimitText(now) + " Try again after that.", l.LimitedUntil(), true
}

// writeLimit answers 503 with Retry-After when err is a used-up API limit.
func writeLimit(w http.ResponseWriter, err error) bool {
	now := time.Now()
	msg, until, ok := limitText(err, now)
	if !ok {
		return false
	}
	secs := int(until.Sub(now)/time.Second) + 1
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	writeErr(w, http.StatusServiceUnavailable, msg)
	return true
}

// routeErr answers a routing failure: the git host's API limit is used up,
// the git host couldn't be read, the claims couldn't be read, or the claim
// couldn't be saved.
func routeErr(w http.ResponseWriter, err error) {
	if writeLimit(w, err) {
		return
	}
	if settingsUnknown(err) {
		// The settings in force can't be told just now: nothing is handed
		// out or claimed until they can (route.Router.ConfigFor).
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	var he *route.HostError
	if errors.As(err, &he) {
		writeErr(w, http.StatusBadGateway, "Couldn't read the repository. Check that Mergepace has access to it.")
		return
	}
	if errors.Is(err, lease.ErrUnread) {
		writeErr(w, http.StatusServiceUnavailable, claimsUnreadMsg)
		return
	}
	writeErr(w, http.StatusInternalServerError, "Couldn't save the claim. Try again.")
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	body := map[string]string{"error": msg}
	if help := troubleshootingFor(msg); help != "" {
		body["help"] = help // the guide's entry for it, on this server
	}
	writeJSON(w, code, body)
}
