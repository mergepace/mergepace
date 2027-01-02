package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// CheckSharedToken says whether the server may start with the shared
// MERGEPACE_API_TOKEN set. It works on every repository the server reads,
// so with the GitHub App (a server for many repositories, maybe many
// organizations) it is refused unless allowShared
// (MERGEPACE_ALLOW_SHARED_TOKEN=1) says the person running the server
// means it. Even then it can't approve pull requests, and listing claims
// through it needs a repository (see sharedOnApp). Without the App (local
// or one repository) it works as before.
func CheckSharedToken(token string, withApp, allowShared bool) error {
	if token == "" || !withApp || allowShared {
		return nil
	}
	return errors.New("MERGEPACE_API_TOKEN works on every repository the GitHub App is installed on, so Mergepace won't start with it. " +
		"Unset it and give each agent its own access key for one repository: set MERGEPACE_TOKEN_KEY and make access keys on each repository's Agents tab. " +
		"If you run this server for yourself only and mean to share one access key across all its repositories, also set MERGEPACE_ALLOW_SHARED_TOKEN=1.")
}

// sharedOnApp reports whether the request came with the shared
// MERGEPACE_API_TOKEN on a server running as the GitHub App, where it
// reaches every installed repository: it can't approve, and it must name
// the repository whose claims it lists.
func (s *Server) sharedOnApp(r *http.Request) bool {
	return s.App != nil && scope(r) == ""
}

// apiOn reports whether agents can use the API at all.
func (s *Server) apiOn() bool {
	return s.Router != nil && (s.APIToken != "" || s.Tokens != nil)
}

// msgOnlyComputerKey refuses a call only the key a computer saved with
// mergepace login or mergepace setup (a worker key) may make. Access keys
// from a repository's Agents tab and start keys share the name "access key"
// on screens, so the message says which one it means.
const msgOnlyComputerKey = "Only a computer's own key (from mergepace login or mergepace setup) can do this. Run mergepace login on that computer, then mergepace work."

type scopeKey struct{}

// scope is the repository the request's token is limited to ("" means the
// server-wide access key, which works on every repository).
func scope(r *http.Request) string {
	v, _ := r.Context().Value(scopeKey{}).(string)
	return v
}

type ownerKey struct{}

// keyOwner is the GitHub login of whoever made the request's access key
// ("" for the shared MERGEPACE_API_TOKEN, or a token made without
// sign-in). Agent names on the API may start with "<keyOwner>/" and with
// nothing else, and renew, release and the claims list act on that
// owner's claims (see ownsClaim).
func keyOwner(r *http.Request) string {
	v, _ := r.Context().Value(ownerKey{}).(string)
	return v
}

// apiAgentOwner refuses an agent name whose owner (the part before "/")
// isn't the access key's maker. The owner is who may take over a claim
// (lease.SameOwner), so it must come from the key, not from the typed
// name. A name without "/" has no owner and always passes.
func apiAgentOwner(w http.ResponseWriter, r *http.Request, agent string) bool {
	if agentOwnerOK(r, agent) {
		return true
	}
	by := keyOwner(r)
	_, name, _ := strings.Cut(agent, "/")
	if name == "" || strings.Contains(name, "/") {
		name = "builder-1"
	}
	if by == "" {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`"agent" can't contain "/" with this access key: the part before "/" names the key's maker, and this key has none. Drop the "/" part, e.g. %q.`, name))
		return false
	}
	writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`"agent" can start only with %q here: the part before "/" must be the login of whoever made this access key. Drop the "/" part (%q) or use the key's own login (%q).`, by+"/", name, by+"/"+name))
	return false
}

// agentOwnerOK is apiAgentOwner's check without an answer: whether the
// request's access key may use agent as a name.
func agentOwnerOK(r *http.Request, agent string) bool {
	if !strings.Contains(agent, "/") {
		return true
	}
	by := keyOwner(r)
	return by != "" && lease.OwnedBy(agent, by)
}

// apiHolder is who the request's token is, as claims record it
// (lease.Lease.Holder): "token:<nonce>" for an access key, "shared" for the
// shared MERGEPACE_API_TOKEN, so everyone using the server-wide access key is one
// holder. An access key without a nonce has holder "": it is treated like a
// caller from before claims recorded who made them.
func apiHolder(r *http.Request) string {
	return route.HolderFrom(r.Context())
}

// ownsClaim says whether the request's token may renew or release l, or
// see its ID: only the token that made the claim. A claim made before
// claims recorded who made them (no holder) keeps the old rule until it
// expires: claims of the key's owner, and claims whose agent name has no
// owner (made through the API without "/"). Other claims look the same as
// missing ones.
func ownsClaim(r *http.Request, l lease.Lease) bool {
	if l.Holder != "" {
		h := apiHolder(r)
		return h != "" && l.Holder == h
	}
	return lease.Owner(l.Agent) == "" || lease.OwnedBy(l.Agent, keyOwner(r))
}

func (s *Server) auth(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.apiOn() {
			writeErr(w, http.StatusServiceUnavailable, "The API is off. Start the server with MERGEPACE_TOKEN_KEY (access keys per repository) or MERGEPACE_API_TOKEN set to turn it on.")
			return
		}
		// An address with too many failed sign-ins isn't checked at all, so
		// guessing keys stops (ratelimit.go).
		if s.failsBlocked(w, r) {
			return
		}
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if s.APIToken != "" && subtle.ConstantTimeCompare([]byte(got), []byte(s.APIToken)) == 1 {
			if ok, wait := s.limits().calls.allow("shared", s.Now()); !ok {
				tooMany(w, wait, msgTooManyCalls)
				return
			}
			ctx := context.WithValue(r.Context(), callInServer{}, s)
			h(w, r.WithContext(route.WithHolder(ctx, "shared")))
			return
		}
		if s.Tokens != nil && strings.HasPrefix(got, agenttoken.Prefix) {
			c, err := s.Issued.CheckContext(r.Context(), s.Tokens, got, s.Now())
			if errors.Is(err, agenttoken.ErrExpired) {
				s.apiFailed(w, r, http.StatusUnauthorized, "This access key has expired. Make a new one on the repository's Agents tab.")
				return
			}
			// ErrNotListed also matches ErrCancelled: it is checked first, so a
			// key Mergepace has no record of isn't called cancelled.
			if errors.Is(err, agenttoken.ErrNotListed) {
				s.apiFailed(w, r, http.StatusUnauthorized, "Mergepace has no record of this access key. Make a new one on the repository's Agents tab.")
				return
			}
			if errors.Is(err, agenttoken.ErrCancelled) {
				s.apiFailed(w, r, http.StatusUnauthorized, "This access key was cancelled. Make a new one on the repository's Agents tab.")
				return
			}
			if errors.Is(err, agenttoken.ErrReplaced) {
				s.apiFailed(w, r, http.StatusUnauthorized, err.Error()+" Make a new access key for it on the repository's Agents tab.")
				return
			}
			if errors.Is(err, agenttoken.ErrRepoIDUnknown) || errors.Is(err, agenttoken.ErrNoRepoID) {
				// Refused until the ID is known: not for good, and not a
				// failed sign-in.
				w.Header().Set("Retry-After", "60")
				writeErr(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			if errors.Is(err, agenttoken.ErrNotRead) {
				w.Header().Set("Retry-After", "60")
				writeErr(w, http.StatusServiceUnavailable, "Mergepace can't read its saved access keys yet, so it can't tell whether this one was cancelled. Try again in a minute.")
				return
			}
			if err != nil {
				s.apiFailed(w, r, http.StatusUnauthorized, "This access key isn't valid. Make a new one on the repository's Agents tab.")
				return
			}
			// With sign-in on, a key nobody made (from before sign-in was
			// turned on) has nobody's access behind it: refused (#1630). Not
			// counted as a failed sign-in: the key itself is genuine.
			if s.madeBeforeSignIn(c) {
				writeErr(w, http.StatusUnauthorized, msgMadeBeforeSignIn)
				return
			}
			// A reviewer start's approval key (#2375) is bound to the
			// connector account its run runs as, which a bare key can't
			// show: it works only through the connector.
			if c.FromLauncher() {
				writeErr(w, http.StatusForbidden, msgApprovalKeyConnectorOnly)
				return
			}
			// A recovery start's key reads its start and answers, nothing
			// else (#139).
			if !recoveryKeyAllows(w, r, c) {
				return
			}
			// Counted before the handler reads anything from GitHub for
			// it (Check above may have read the repository's ID).
			if ok, wait := s.limits().calls.allow(apiKeyID(got), s.Now()); !ok {
				tooMany(w, wait, msgTooManyCalls)
				return
			}
			// And against its organizations' cap of calls a minute
			// (org_limits calls_per_minute), before anything else is read.
			// Pausing isn't (#1602): the safety stop gets through a runaway,
			// and it only stops work. On /mcp the tool isn't known yet:
			// each tool call is counted there instead, pause_everything
			// not (wrapLimits, #2976).
			if r.URL.Path != "/api/v1/pause" && !orgCapPerTool(r.Context()) {
				if org, wait, ok := s.orgCallsAllow(claimOrgs(c), s.Now()); !ok {
					tooMany(w, wait, msgTooManyOrgCalls(org))
					return
				}
			}
			// A worker key only waits for work and gets start keys; the agent
			// works with its start key (docs/design/launch). It is also the
			// key mergepace login makes, so its maker reads their own
			// notifications with it (notify.go).
			if c.Kind == agenttoken.KindWorker {
				if !strings.HasPrefix(r.URL.Path, "/api/v1/work/") && !strings.HasPrefix(r.URL.Path, "/api/v1/starts/") && r.URL.Path != "/api/v1/notifications" {
					writeErr(w, http.StatusForbidden, "This is a computer's own key (from mergepace login or mergepace setup): it only waits for work and gets a start key for each run. Run your agent through mergepace work, which gives it its start key (MERGEPACE_TOKEN).")
					return
				}
				ctx := context.WithValue(r.Context(), keyClaimsKey{}, c)
				h(w, r.WithContext(context.WithValue(ctx, ownerKey{}, c.By)))
				return
			}
			// Its organization's cap of repositories before anything is
			// read from the code host for it.
			if code, msg := s.checkOrgRepo(r.Context(), c.Repo); !apiOrgRefuse(w, code, msg) {
				return
			}
			// The app is installed on the main host only: elsewhere the maker's
			// access, read below with the group's connection, says it all.
			if s.App != nil && sourceElsewhere(s.Router, c.Repo) == nil {
				owner, name, _ := strings.Cut(c.Repo, "/")
				if _, err := s.App.Installation(r.Context(), owner, name); err != nil {
					if errors.Is(err, ghapp.ErrNotInstalled) {
						s.markRemoved(c.Repo)
						writeErr(w, http.StatusForbidden, removedKeyText(r, c.Repo))
						return
					}
					s.Log.Warn("access key check", "repo", c.Repo, "err", err)
					writeErr(w, http.StatusBadGateway, "Couldn't check the repository with GitHub. Try again in a minute.")
					return
				}
				if s.stillRemoved(r.Context(), c.Repo) {
					writeErr(w, http.StatusForbidden, removedKeyText(r, c.Repo))
					return
				}
			}
			if code, msg := s.takeOnRepo(r.Context(), c.Repo); !apiOrgRefuse(w, code, msg) {
				return
			}
			// A call that changes anything (any method but GET and HEAD,
			// and POST /api/v1/can-merge, which only reads) never counts on
			// a kept answer about the maker's access once the cached one
			// has expired (#1677).
			writes := apiWrites(r)
			if c.Owned && s.makerChecked(c.By, c.ID) {
				if msg, code := s.ownedKeyCheck(r.Context(), c, writes); code != 0 {
					if code == http.StatusServiceUnavailable {
						w.Header().Set("Retry-After", "60")
					}
					writeErr(w, code, msg)
					return
				}
			} else if s.makerChecked(c.By, c.ID) {
				ok, err := s.makerCheck(r.Context(), c.By, c.ID, c.Repo, writes)
				if err != nil {
					s.Log.Warn("access key maker check", "repo", c.Repo, "err", err)
					w.Header().Set("Retry-After", "60")
					writeErr(w, http.StatusServiceUnavailable, "Couldn't check with GitHub whether the person who made this access key still has write access to "+c.Repo+". Try again in a minute.")
					return
				}
				if !ok {
					writeErr(w, http.StatusForbidden, "Stopped: "+c.By+" made this access key and no longer has write access to "+c.Repo+", so it doesn't work. Ask someone with write access to make a new one.")
					return
				}
			}
			// A start key may only end itself there (apiWorkEnd), ask for
			// its run's git access (apiWorkGit, #6510), or report the
			// skills its worker put in place (workSkills, #1365).
			if strings.HasPrefix(r.URL.Path, "/api/v1/work/") && (c.Kind != agenttoken.KindStart || !startKeyWorkPath(r.URL.Path)) {
				writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
				return
			}
			// A start key of a run a person stopped (#1020) is refused on
			// every call, whatever agent name it gives: it is cancelled.
			if c.Kind == agenttoken.KindStart && !s.writeStopped(w, r, c.Repo, "", c.Start) {
				return
			}
			ctx := context.WithValue(r.Context(), scopeKey{}, c.Repo)
			ctx = context.WithValue(ctx, callInServer{}, s)
			ctx = context.WithValue(ctx, keyClaimsKey{}, c)
			// Each key, start keys included, holds only its own claims: one
			// start can't renew or release another's.
			if c.Nonce != "" {
				ctx = route.WithHolder(ctx, "token:"+c.Nonce)
			}
			// A start's claims keep the program its worker said it runs
			// and its machine, else the agent its connection always
			// starts (#1800), read only when a claim is made.
			if c.Kind == agenttoken.KindStart {
				starts, kindProgram := s.Launch.Store, func(kind string) string { return agentTitle(kindAgent(s, kind)) }
				ctx = route.WithProgramOf(ctx, sync.OnceValues(func() (string, string) { return startProgram(ctx, starts, kindProgram, c.Repo, c.Start) }))
			}
			// A worker's run gets only tasks of its tier or below.
			if c.Kind == agenttoken.KindStart && c.Tier != "" {
				ctx = route.WithMaxTier(ctx, c.Tier)
			}
			if c.Kind == agenttoken.KindStart {
				s.hub.calledIn(c.Repo, c.Start) // the run calls Mergepace: not silent
			}
			h(w, r.WithContext(context.WithValue(ctx, ownerKey{}, c.By)))
			return
		}
		s.apiFailed(w, r, http.StatusUnauthorized, "Missing or wrong token. Send it as: Authorization: Bearer <MERGEPACE_TOKEN>.")
	})
}

// readPosts are the API addresses that take POST but change nothing, so
// the access key maker check treats them as reads (#1677): during a GitHub
// outage they keep working on the kept answer, as GET calls do.
var readPosts = map[string]bool{
	"/api/v1/can-merge": true,
}

// apiWrites reports whether an API call may change anything: any method
// but GET and HEAD, except the addresses in readPosts.
func apiWrites(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	return !readPosts[r.URL.Path]
}

// inScope refuses a repository outside the token's scope.
func inScope(w http.ResponseWriter, r *http.Request, repo string) bool {
	if sc := scope(r); sc != "" && !strings.EqualFold(sc, repo) {
		writeErr(w, http.StatusForbidden, "This access key works only on "+sc+".")
		return false
	}
	return true
}

// leaseInScope finds a lease the token may touch: in its repository, and
// its owner's (ownsClaim). Leases of other repositories or other owners
// look the same as missing ones. err is lease.ErrUnread when the claims
// can't be read: the claim may still be there, so it isn't "missing".
func (s *Server) leaseInScope(r *http.Request, id string) (lease.Lease, bool, error) {
	l, ok, err := s.Router.Leases.Lookup(id, s.Now())
	if err != nil || !ok || !ownsClaim(r, l) {
		return lease.Lease{}, false, err
	}
	if sc := scope(r); sc != "" && !strings.EqualFold(l.Repo, sc) {
		return lease.Lease{}, false, nil
	}
	return l, true, nil
}

// endedInScope is the end record (lease.End, #2752) of the claim with id,
// when the caller owns that claim as leaseInScope would have found it:
// made by this key, in its repository. Anyone else gets none, so claim
// IDs can't be probed. ErrUnread when the records can't be read.
func (s *Server) endedInScope(r *http.Request, id string) (lease.End, bool, error) {
	if id == "" {
		return lease.End{}, false, nil
	}
	e, ok, err := s.Router.Leases.Ended(id, s.Now())
	if err != nil || !ok || !ownsEnd(r, e) {
		return lease.End{}, false, err
	}
	return e, true, nil
}

// ownsEnd is ownsClaim and the key's scope for the claim e is about.
func ownsEnd(r *http.Request, e lease.End) bool {
	if !ownsClaim(r, lease.Lease{Agent: e.Agent, Holder: e.Holder}) {
		return false
	}
	sc := scope(r)
	return sc == "" || strings.EqualFold(e.Repo, sc)
}

type keyClaimsKey struct{}

// startKeyWorkPath is whether a start key may call path, one of the
// /api/v1/work/ routes: only those about its own run.
func startKeyWorkPath(path string) bool {
	switch path {
	case "/api/v1/work/end", "/api/v1/work/git", "/api/v1/work/skills":
		return true
	}
	return false
}

// keyClaims is the request's access key, worker key or start key, when it
// came with one.
func keyClaims(r *http.Request) (agenttoken.Claims, bool) {
	c, ok := r.Context().Value(keyClaimsKey{}).(agenttoken.Claims)
	return c, ok
}

// roleAllows answers 403 when the request's start key serves another role
// than need: only a builder's start key takes tasks and only a reviewer's
// approves; the planner's, improver's, QA tester's, security
// reviewer's and triage agent's do neither (docs/design/launch, "Keys and
// roles", "Each start is held to its role"). Other keys have no role.
func roleAllows(w http.ResponseWriter, r *http.Request, need string) bool {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindStart || c.Role == need {
		return true
	}
	switch {
	case c.Role == agenttoken.RoleImprover:
		writeErr(w, http.StatusForbidden, "This is an improver's start key: it files issues from the team report, it can't take tasks or approve pull requests.")
	case c.Role == agenttoken.RoleQA:
		writeErr(w, http.StatusForbidden, "This is a QA tester's start key: it tries the app and files bug issues, it can't take tasks or approve pull requests.")
	case c.Role == agenttoken.RoleSecurity:
		writeErr(w, http.StatusForbidden, "This is a security reviewer's start key: it sends its findings to Mergepace, it can't take tasks or approve pull requests.")
	case c.Role == agenttoken.RoleTriage:
		writeErr(w, http.StatusForbidden, "This is a triage agent's start key: it sorts outside issues, it can't take tasks or approve pull requests.")
	case c.Role == agenttoken.RolePlanner && need == agenttoken.RoleBuilder:
		writeErr(w, http.StatusForbidden, "This is a planner's start key: it answers questions and plans, it can't take tasks.")
	case c.Role == agenttoken.RolePlanner:
		writeErr(w, http.StatusForbidden, "This is a planner's start key: it can't approve pull requests.")
	case need == agenttoken.RoleBuilder:
		writeErr(w, http.StatusForbidden, "This is a reviewer's start key: it reviews and merges, it can't take tasks.")
	default:
		writeErr(w, http.StatusForbidden, "This is a builder's start key: it can't approve pull requests.")
	}
	return false
}

// roleReports answers 403 when the request's start key serves a role that
// doesn't run checks: only builder and reviewer starts report them, so an
// improver's or planner's start key (or one whose role isn't known: fail
// closed) can't meet merge.agent_checks (#154). Other keys have no role.
func roleReports(w http.ResponseWriter, r *http.Request) bool {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindStart || c.Role == agenttoken.RoleBuilder || c.Role == agenttoken.RoleReviewer {
		return true
	}
	switch c.Role {
	case agenttoken.RoleImprover:
		writeErr(w, http.StatusForbidden, "This is an improver's start key: it files issues from the team report, it can't report checks. Only builder and reviewer runs do.")
	case agenttoken.RolePlanner:
		writeErr(w, http.StatusForbidden, "This is a planner's start key: it answers questions and plans, it can't report checks. Only builder and reviewer runs do.")
	case agenttoken.RoleQA:
		writeErr(w, http.StatusForbidden, "This is a QA tester's start key: it tries the app and files bug issues, it can't report checks. Only builder and reviewer runs do.")
	case agenttoken.RoleSecurity:
		writeErr(w, http.StatusForbidden, "This is a security reviewer's start key: it sends its findings to Mergepace, it can't report checks. Only builder and reviewer runs do.")
	case agenttoken.RoleTriage:
		writeErr(w, http.StatusForbidden, "This is a triage agent's start key: it sorts outside issues, it can't report checks. Only builder and reviewer runs do.")
	default:
		writeErr(w, http.StatusForbidden, "This start key isn't a builder's or a reviewer's, so it can't report checks. Only builder and reviewer runs do.")
	}
	return false
}

// startProgram is the program repo's start startID runs and the machine
// it runs on (launcher.Start.Program and Machine, #1800), read from starts:
// what its waiting worker said when it confirmed the start. When no worker
// named a program, it is kindProgram of the kind of the connection that
// made the start (the agent that kind always starts: a Claude Code routine
// runs Claude Code), read only then. "" when neither is known, or when the
// start can't be read (a store that reads no single start included): the
// name is only shown, so a read that fails never stops the claim.
func startProgram(ctx context.Context, starts LauncherStore, kindProgram func(kind string) string, repo, startID string) (program, machine string) {
	r, ok := starts.(interface {
		Start(ctx context.Context, repo, startID string) (launcher.Start, bool, error)
	})
	if !ok || startID == "" {
		return "", ""
	}
	st, ok, err := r.Start(ctx, repo, startID)
	if err != nil || !ok {
		return "", ""
	}
	if st.Program != "" {
		return st.Program, st.Machine
	}
	kr, ok := starts.(StartKindReader)
	if !ok {
		return "", st.Machine
	}
	kind, ok, err := kr.StartLauncherKind(ctx, repo, startID)
	if err != nil || !ok {
		return "", st.Machine
	}
	return kindProgram(kind), st.Machine
}

// StartKindReader is a start store that reads the kind of the connection
// that made a start (store.DB.StartLauncherKind, #1800).
type StartKindReader interface {
	StartLauncherKind(ctx context.Context, repo, startID string) (kind string, ok bool, err error)
}

// agentTitle is the agent adapter name's name for people ("Claude Code"
// for "claude"), "" when no adapter has it.
func agentTitle(name string) string {
	if a, ok := agentpkg.For(name); ok && name != "" {
		return a.Spec().Title
	}
	return ""
}
