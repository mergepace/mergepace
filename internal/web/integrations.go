package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	tasksources "github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/web/trackers"
)

// The integrations API (#346; docs/integrations.md, "Options and
// credentials"): a repository's admin, signed in on the pages, connects
// the repository to an integration (a task source, a notifier …) with its
// options and scope, sets its secrets, tests it and removes it. Every
// integration is described by its Spec, so nothing here names one.
//
// Secrets are sealed with the launchers' Sealer, bound to the connection,
// and never answered, logged or put in an error or the event log: answers
// say only when and by whom each was set. A secret Mergepace makes is
// answered once, when it is made.

// ConnectionStore keeps connections (*store.DB is one, through the
// launcher store: cmd/mergepace/kinds.go).
type ConnectionStore interface {
	LevelConnection(ctx context.Context, level, levelID, integ string) (store.Connection, bool, error)
	LevelConnections(ctx context.Context, level, levelID string) ([]store.Connection, error)
	AddConnection(ctx context.Context, c store.Connection) error
	UpdateConnection(ctx context.Context, c store.Connection) (bool, error)
	SetConnectionSecret(ctx context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time) (bool, error)
	// DeleteConnection with onlyUnused removes only a connection not in
	// use, checked with the delete, and gives store.ErrConnectionInUse
	// when it is there but in use.
	DeleteConnection(ctx context.Context, level, levelID, integ string, onlyUnused bool) (store.Connection, bool, error)
}

// ConnectionUseStore keeps what a connection's use needs (#980): its
// secrets revoked with whether it was in use, secrets set only while it
// is as in use as decided, calls that worked (so it is in use), and the
// read and write log. *store.DB is one. Without it (a store that doesn't
// keep these yet), revoking only removes the secrets, no connection
// comes into use and nothing is logged; nothing gets looser.
type ConnectionUseStore interface {
	SetConnectionSecretWhile(ctx context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time, inUse bool, revokedAt *time.Time) (bool, error)
	RevokeConnectionSecret(ctx context.Context, id string, before []byte, by string, at time.Time) (store.Connection, bool, error)
	MarkConnectionUsed(ctx context.Context, id, caller string, at time.Time) error
	AddConnectionUse(ctx context.Context, u store.ConnectionUse) error
}

var _ ConnectionUseStore = (*store.DB)(nil)

// What the event log records (never a secret or a value).
const (
	eventIntegrationAdded         = "integration_added"
	eventIntegrationChanged       = "integration_changed"
	eventIntegrationRemoved       = "integration_removed"
	eventIntegrationSecretSet     = "integration_secret_set"
	eventIntegrationSecretRemoved = "integration_secret_removed" // "Revoke the secret"
	eventIntegrationTested        = "integration_tested"
)

// Messages and limits.
const (
	integrationsWebOnly   = "Integrations are changed by an admin of the repository, signed in on Mergepace's pages: access keys, the server-wide access key and the connector can't. Open its Work or Knowledge page."
	integrationsNoDB      = "Integrations are kept in the database. Set DATABASE_URL and restart Mergepace."
	integrationsNoDBNow   = "The database can't be reached right now, and integrations are kept there. Try again in a minute."
	integrationsNoKey     = "Integration secrets are sealed with MERGEPACE_TOKEN_KEY. Set it and restart Mergepace."
	integrationsDeleting  = "This account's data is being deleted, so no secret can be saved for it now. Save it again once that has finished."
	integrationsOtherKey  = "Integration secrets can't be saved for this workspace now: this server's MERGEPACE_TOKEN_KEY isn't the one its secrets' key was made with. Whoever runs the server: put the previous MERGEPACE_TOKEN_KEY back until the organization keys are re-wrapped with the new one."
	integrationsNoSign    = "Integrations are added and changed by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server, so here they can only be removed. Whoever runs the server can turn it on."
	integrationsCantDo    = "Couldn't save the change. Try again in a minute."
	integrationsMoved     = "It changed meanwhile, maybe in another tab. Reload and try again."
	integrationsMadeMoved = "Saved the options, but the secrets changed meanwhile, maybe in another tab, so Mergepace made none. Reload and save again."
	integrationsTooLong   = "The secrets are too long together; Mergepace keeps at most 4 KB of them. Paste shorter ones."
	// integrationsCantServe is "may serve" naming another repository: a
	// connection made for a repository serves only that one.
	integrationsCantServe = "A connection made here can serve only %s. Send \"may_serve\" as [\"%s\"], or [] to serve none."
	integrationsNoPublic  = "Mergepace can't check on this server whether %s is public, and never serves a public repository, so it can't serve it. Send \"may_serve\" as [] for now; whoever runs the server can turn the check on."
	integrationsPublicNow = "Couldn't check with GitHub whether %s is public. Try again in a minute."
	integrationsPublic    = "%s is public, and a connection never serves a public repository: what it reads would be shown to everyone. Send \"may_serve\" as []."
	// trackerPublic and trackerUnchecked: a tracker's tasks are never handed
	// out for a public repository, where anyone could read them.
	trackerPublic      = "%s is public, so Mergepace doesn't hand out its %s tasks: anyone could read them. Make the repository private, or remove the connection."
	trackerUnchecked   = "Mergepace can't check on this server whether %s is public, so it doesn't hand out its connected tasks. Whoever runs the server can turn the check on."
	integrationBodyMax = 64 << 10
	// madeSecretBytes is the size of a secret Mergepace makes, before hex.
	madeSecretBytes = 32
	// integrationTestWait bounds a Test call.
	integrationTestWait = 30 * time.Second
	// maxTestMessage caps what a Test answers, in characters.
	maxTestMessage = 300
)

// integrationRoutes registers the integrations API (called by apiRoutes).
// The routes are page routes (ui): a signed-in session and a same-origin
// request, never a key.
func (s *Server) integrationRoutes(mux *http.ServeMux) {
	base := "/api/v1/repos/{owner}/{name}/integrations"
	mux.Handle("GET "+base, s.ui(s.integrationAPI(false, access.Connect, s.listIntegrations)))
	mux.Handle("PUT "+base+"/{integration}", s.ui(s.integrationAPI(true, access.Connect, s.putIntegration)))
	mux.Handle("DELETE "+base+"/{integration}", s.ui(s.integrationAPI(false, access.Connect, s.deleteIntegration)))
	mux.Handle("PUT "+base+"/{integration}/secret", s.ui(s.integrationAPI(true, access.Connect, s.putIntegrationSecret)))
	// "Revoke the secret": an emergency stop, so it needs no more than
	// revoking (docs/design/access), also without sign-in.
	mux.Handle("DELETE "+base+"/{integration}/secret", s.ui(s.integrationAPI(false, access.RevokeSecret, s.deleteIntegrationSecret)))
	mux.Handle("POST "+base+"/{integration}/test", s.ui(s.integrationAPI(true, access.Connect, s.testIntegration)))
	// A workspace's connections (#1015): the same calls and answers, for
	// the integrations a workspace connects once for its repositories.
	ws := workspacesAPI + "/{slug}/integrations"
	mux.Handle("GET "+ws, s.ui(workspaceIntegrationAPI(s, access.Connect, s.listIntegrations)))
	mux.Handle("PUT "+ws+"/{integration}", s.ui(workspaceIntegrationAPI(s, access.Connect, s.putIntegration)))
	mux.Handle("DELETE "+ws+"/{integration}", s.ui(workspaceIntegrationAPI(s, access.Connect, s.deleteIntegration)))
	mux.Handle("PUT "+ws+"/{integration}/secret", s.ui(workspaceIntegrationAPI(s, access.Connect, s.putIntegrationSecret)))
	mux.Handle("DELETE "+ws+"/{integration}/secret", s.ui(workspaceIntegrationAPI(s, access.RevokeSecret, s.deleteIntegrationSecret)))
	mux.Handle("POST "+ws+"/{integration}/test", s.ui(workspaceIntegrationAPI(s, access.Connect, s.testIntegration)))
	webhookCardRoutes(s, mux)
}

// workspaceIntegrationsWebOnly and workspaceIntegrationsNoSign refuse a
// workspace's integrations call that no admin of it can be behind.
const (
	workspaceIntegrationsWebOnly = "A workspace's integrations are changed by its admins, signed in on Mergepace's pages: access keys, the server-wide access key and the connector can't. Open the workspace's Defaults."
	workspaceIntegrationsNoSign  = "A workspace's integrations are changed by its admins, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs it can turn it on."
)

// workspaceIntegrationAPI is integrationAPI for a workspace's connections,
// at the level ID its settings use (store.OrgKey of its code account): a
// person signed in on the pages (no key), who may change the workspace's
// settings, asked fresh from the code host as for a change of them
// (mayEditLevel). Anyone else gets no role, so every call is refused (fail
// closed). Only the integrations a workspace connects are offered.
func workspaceIntegrationAPI(s *Server, base access.Action, h func(http.ResponseWriter, *http.Request, integrationCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(integration.WithCaller(r.Context(), "page"))
		if r.Header.Get("Authorization") != "" || agentCall(r) {
			writeErr(w, http.StatusForbidden, workspaceIntegrationsWebOnly)
			return
		}
		if s.Auth == nil {
			writeErr(w, http.StatusForbidden, workspaceIntegrationsNoSign)
			return
		}
		r2, ok := s.workspaceBySlug(w, r)
		if !ok {
			return
		}
		lc, ok := s.readLevelCall(w, r2)
		if !ok {
			return
		}
		o, _ := orgAt(r2)
		c := integrationCall{level: string(levels.Org), levelID: lc.ref.ID, where: "workspace " + o.Name,
			api: workspacesAPI + "/" + o.Slug + "/integrations", org: lc.target.Owner, owner: lc.target.Owner, workspace: o.Slug}
		edit := s.mayEditLevel(r2.Context(), r2, lc.target)
		if edit.Failed {
			writeErr(w, http.StatusServiceUnavailable, edit.Why)
			return
		}
		if edit.OK {
			c.role = access.Owner
		}
		if c.levelID == "" || !readyIntegrationCall(s, w, r2, &c, base) {
			if c.levelID == "" {
				writeErr(w, http.StatusServiceUnavailable, levelReadFailedText)
			}
			return
		}
		if u := s.Auth.Current(r2); u != nil {
			c.who, c.whoID = u.Login, u.ID
		}
		c.who = pagePauseBy(c.who)
		h(w, r2, c)
	}
}

// connectables is the registry of integrations a repository can connect.
func (s *Server) connectables() *integration.Registry[integration.Connectable] {
	if s.Connectables != nil {
		return s.Connectables
	}
	return integration.Connectables()
}

// connectionStore is where connections are kept, or nil without one.
func (s *Server) connectionStore() ConnectionStore {
	if s.Connections != nil {
		return s.Connections
	}
	if s.Launch.Store != nil {
		if c, ok := s.Launch.Store.(ConnectionStore); ok {
			return c
		}
	}
	return nil
}

// connectionUses is where connections' use is kept, or nil without it.
func (s *Server) connectionUses() ConnectionUseStore {
	if u, ok := s.connectionStore().(ConnectionUseStore); ok {
		return u
	}
	return nil
}

// integrationCall is one checked call: the repository, its level key, who
// asks, and the integration named in the path (nil for the list).
type integrationCall struct {
	repo, levelID, who string
	// level is the connection's level: levels.Repo, or levels.Org for a
	// workspace's (#1015). where names it in answers (the repository, or
	// "workspace Acme"), api is the address of its integrations, and org
	// is whose key seals its secrets and whose read and write log it goes
	// to. owner is the workspace's code account at a workspace's level (""
	// for a repository): its "may serve" names only that account's
	// repositories, and workspace its slug. repo is "" at a workspace's
	// level.
	level, where, api, org, owner, workspace string
	// whoID is the signed-in person's code host account ID (0 without
	// sign-in), kept on what they add so deleting their account removes it.
	whoID int64
	db    ConnectionStore
	uses  ConnectionUseStore // nil when the store doesn't keep it
	// role is the person's role on the repository, read fresh from the
	// code host (access.Owner without sign-in, where the pages refuse
	// adding and changing and allow removing: integrationAPI).
	role   access.Role
	sealer *secret.Sealer
	conn   integration.Connectable
	spec   integration.Spec
}

// integrationAPI checks a call before h: a person on the pages (no key),
// an admin of the repository asked fresh from the code host, the store,
// and the integration named. adds marks the calls that add, change or use
// a connection: refused without sign-in with GitHub, where only removing
// works (docs/design/access, "Password mode").
//
// base is the action every call of the route needs at least; a handler
// asks for more (access.ChangeConnection) once it knows the connection is
// in use.
func (s *Server) integrationAPI(adds bool, base access.Action, h func(http.ResponseWriter, *http.Request, integrationCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(integration.WithCaller(r.Context(), "page"))
		if r.Header.Get("Authorization") != "" {
			writeErr(w, http.StatusForbidden, integrationsWebOnly)
			return
		}
		repo := r.PathValue("owner") + "/" + r.PathValue("name")
		if !validRepo(repo) {
			s.notFound(w, r)
			return
		}
		if s.Auth == nil && adds {
			writeErr(w, http.StatusForbidden, integrationsNoSign)
			return
		}
		if s.Auth != nil && !s.canSee(r, repo) {
			s.notFound(w, r)
			return
		}
		role, err := s.integrationRole(r, repo)
		if err != nil {
			s.Log.Warn("integrations: access check", "repo", repo, "err", err)
			writeErr(w, http.StatusServiceUnavailable, accessProblem(err))
			return
		}
		c := integrationCall{repo: repo, role: role}
		if !readyIntegrationCall(s, w, r, &c, base) {
			return
		}
		ref, ok := s.repoRef(r.Context(), repo)
		if !ok {
			writeErr(w, http.StatusServiceUnavailable, errRepoIDNow)
			return
		}
		c.levelID = repoLevelID(ref.Name, ref.Host, ref.ID)
		if s.Auth != nil {
			if u := s.Auth.Current(r); u != nil {
				c.who, c.whoID = u.Login, u.ID
			}
		}
		c.who = pagePauseBy(c.who)
		h(w, r, c)
	}
}

// levelKind is c's level: a repository's unless set.
func (c integrationCall) levelKind() string {
	if c.level == "" {
		return string(levels.Repo)
	}
	return c.level
}

// place names c's level in answers: the repository unless set.
func (c integrationCall) place() string {
	if c.where == "" {
		return c.repo
	}
	return c.where
}

// orgKey is whose key seals c's secrets: the repository's owner unless set.
func (c integrationCall) orgKey() string {
	if c.org == "" {
		return orglimits.OrgOf(c.repo)
	}
	return c.org
}

// apiBase is the address of c's level's integrations.
func (c integrationCall) apiBase() string {
	if c.api == "" {
		return "/api/v1/repos/" + c.repo + "/integrations"
	}
	return c.api
}

// readyIntegrationCall finishes c for the call r after its level's own
// checks: the base action, the store, the key, and the integration named
// in the path, which must be one c's level connects (offers). It answers
// the call itself (false) when one refuses.
func readyIntegrationCall(s *Server, w http.ResponseWriter, r *http.Request, c *integrationCall, base access.Action) bool {
	c.db, c.uses, c.sealer = s.connectionStore(), s.connectionUses(), s.Launch.Sealer
	if !c.may(w, base) {
		return false
	}
	if c.db == nil {
		writeErr(w, http.StatusServiceUnavailable, integrationsNoDB)
		return false
	}
	if c.sealer == nil && r.Method != http.MethodDelete {
		writeErr(w, http.StatusServiceUnavailable, integrationsNoKey)
		return false
	}
	if name := r.PathValue("integration"); name != "" {
		if !integration.ValidName(name) {
			writeErr(w, http.StatusNotFound, "There's no integration by that name. "+s.integrationNames(*c))
			return false
		}
		conn, ok := s.connectables().Lookup(name)
		if ok && workspaceOnly(*c, conn) {
			writeErr(w, http.StatusUnprocessableEntity, conn.Spec().Title+" is connected once for the whole workspace, not for one repository. A workspace admin can do it under the workspace's Knowledge › Documents.")
			return false
		}
		if !ok || !c.offers(conn) {
			writeErr(w, http.StatusNotFound, "There's no integration named "+name+". "+s.integrationNames(*c))
			return false
		}
		c.conn, c.spec = conn, conn.Spec()
	}
	return true
}

// offers is whether c's level connects conn: a repository any integration
// the server has, a workspace the doc sources that read only through a
// connection (docconnect reads with it).
func (c integrationCall) offers(conn integration.Connectable) bool {
	if c.levelKind() != string(levels.Org) {
		return !workspaceOnly(c, conn)
	}
	src, ok := sources.Default.Lookup(conn.Name())
	if !ok {
		return false
	}
	_, through := sources.ThroughOf(src)
	return through
}

// workspaceOnly is whether conn can only be connected for a workspace
// (docconnect reads with it there), and c is a repository's call: a doc
// source that reads only through a connection and is no task tracker. A
// connection saved for one repository would do nothing.
func workspaceOnly(c integrationCall, conn integration.Connectable) bool {
	if c.levelKind() == string(levels.Org) {
		return false
	}
	src, ok := sources.Default.Lookup(conn.Name())
	if !ok {
		return false
	}
	if _, through := sources.ThroughOf(src); !through {
		return false
	}
	return !slices.ContainsFunc(connected.Kinds(&tasksources.Default), func(k tasksources.Source) bool { return k.Spec.Name == conn.Name() })
}

// repoLevelID is a repository's level key for its connections: its code
// host and stable ID (store.RepoKey), or, on a server that reads no IDs,
// its name in lower case.
func repoLevelID(repo, host, id string) string {
	if host != "" && id != "" {
		return store.RepoKey(host, id)
	}
	return strings.ToLower(repo)
}

// integrationRole is the person's role on repo for the integrations API,
// read fresh from the code host. Without sign-in it is access.Owner: who
// may reach the pages may edit (as editAccess), and integrationAPI refuses
// adding and changing there, so only removing and revoking are left
// (docs/design/access, "Without sign-in"). Signed out, or without the
// GitHub App to ask, it is access.None.
func (s *Server) integrationRole(r *http.Request, repo string) (access.Role, error) {
	if s.Auth == nil {
		return access.Owner, nil
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return access.None, nil
	}
	return s.accessCheck().Role(r.Context(), access.Who{Login: u.Login, AccountID: u.ID}, access.Repo(repo), true)
}

// may is whether the person may do action here, answering 403 with who can
// when not.
func (c integrationCall) may(w http.ResponseWriter, action access.Action) bool {
	if access.Allows(c.role, action) {
		return true
	}
	msg := "Only the admins of " + c.place() + " can change its integrations. Ask one of them."
	if action == access.ChangeConnection {
		what := "this integration"
		if c.spec.Title != "" {
			what = c.spec.Title
		}
		msg = what + " is in use, so only someone with admin access to " + c.place() + " on GitHub can change it or remove it. Ask one of them, or revoke its secret to stop it now."
	}
	writeErr(w, http.StatusForbidden, msg)
	return false
}

// integrationNames says which integrations c's level can connect here.
func (s *Server) integrationNames(c integrationCall) string {
	var names []string
	for _, conn := range s.connectables().All() {
		if c.offers(conn) {
			names = append(names, conn.Name())
		}
	}
	if len(names) == 0 {
		return "This server has no integrations to connect here yet."
	}
	return "This server has: " + strings.Join(names, ", ") + "."
}

// dbProblem answers a store error: 409 while the organization's data is
// being deleted, 503 while the database can't be reached, otherwise the plain "couldn't save", logged without values.
func (s *Server) dbProblem(w http.ResponseWriter, c integrationCall, what string, err error) {
	if errors.Is(err, secret.ErrOrgDeleting) {
		// Checked first: it matches ErrNoOrgKey too, but the database is
		// fine and trying again in a minute doesn't help (#2610).
		writeErr(w, http.StatusConflict, integrationsDeleting)
		return
	}
	if errors.Is(err, ErrNoDatabase) || errors.Is(err, secret.ErrNoOrgKey) {
		// No organization key to seal with is the database not answering
		// too (#983).
		writeErr(w, http.StatusServiceUnavailable, integrationsNoDBNow)
		return
	}
	if errors.Is(err, secret.ErrOrgKeyOtherServerKey) {
		// Trying again doesn't help: the operator must act (#983).
		s.Log.Error("integrations: "+what, "at", c.place(), "err", err)
		writeErr(w, http.StatusInternalServerError, integrationsOtherKey)
		return
	}
	s.Log.Warn("integrations: "+what, "at", c.place(), "err", err)
	writeErr(w, http.StatusServiceUnavailable, integrationsCantDo)
}

// integrationEvent records a change in the event log: who, and what in
// words (keys only, never a value).
func (s *Server) integrationEvent(c integrationCall, kind, detail string) {
	if c.repo == "" {
		// A workspace's connection: the event log is kept by repository,
		// so it goes to the server's log (keys only, never a value).
		s.Log.Info("integrations: "+kind, "at", c.place(), "integration", c.spec.Name, "by", c.who, "detail", detail)
		return
	}
	if s.Events != nil {
		s.Events.Add(events.Event{Repo: c.repo, Kind: kind, Agent: c.who, Detail: c.spec.Title + ": " + detail})
	}
	if c.spec.Area == integration.AreaTaskSource && kind != eventIntegrationTested && s.Router != nil {
		s.Router.Invalidate(c.repo) // its tasks come, change or go now, not in a minute
	}
}

// connectionView is a connection in an answer: never a secret.
type connectionView struct {
	Integration string            `json:"integration"`
	Title       string            `json:"title"`
	Area        string            `json:"area"`
	Docs        string            `json:"docs"`
	Connected   bool              `json:"connected"`
	Options     map[string]string `json:"options"`
	Scope       map[string]string `json:"scope"`
	Audience    string            `json:"audience,omitempty"`
	// MayServe are the repositories that may receive what it reads.
	MayServe []string     `json:"may_serve"`
	Secrets  []secretView `json:"secrets"`
	// Way is how it was connected ("button" or "key"), when the
	// integration has more than one way.
	Way     string     `json:"way,omitempty"`
	AddedBy string     `json:"added_by,omitempty"`
	AddedAt *time.Time `json:"added_at,omitempty"`
	// InUse: a call made for it worked, so changing it needs admin access
	// on the code host; LastUsed and LastUsedBy say when and by what.
	InUse      bool       `json:"in_use"`
	LastUsed   *time.Time `json:"last_used,omitempty"`
	LastUsedBy string     `json:"last_used_by,omitempty"`
	// RevokedAt and RevokedBy are the last "Revoke the secret".
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	RevokedBy string     `json:"revoked_by,omitempty"`
	// Made holds the secrets Mergepace just made, shown this once.
	Made map[string]string `json:"made,omitempty"`
	// Note says what to do with Made.
	Note string `json:"note,omitempty"`
}

// secretView is one secret's state: whether it is set, when and by whom.
type secretView struct {
	Key    string     `json:"key"`
	Label  string     `json:"label"`
	Help   string     `json:"help,omitempty"`
	Made   bool       `json:"made_by_mergepace"`
	Set    bool       `json:"set"`
	SetAt  *time.Time `json:"set_at,omitempty"`
	SetBy  string     `json:"set_by,omitempty"`
	Status string     `json:"status"`
	// Page is where a person makes it, and PageHost the name of that site.
	Page     string `json:"-"`
	PageHost string `json:"-"`
}

func viewConnection(spec integration.Spec, c *store.Connection) connectionView {
	v := connectionView{Integration: spec.Name, Title: spec.Title, Area: string(spec.Area), Docs: spec.Docs,
		Options: map[string]string{}, Scope: map[string]string{}, MayServe: []string{}}
	if c != nil {
		v.Connected = true
		maps.Copy(v.Options, c.Options)
		maps.Copy(v.Scope, c.Scope)
		v.MayServe = append(v.MayServe, c.MayServe...)
		v.Audience, v.AddedBy = c.Audience, c.AddedBy
		at := c.At
		v.AddedAt = &at
		v.InUse, v.LastUsed, v.LastUsedBy = c.InUse(), c.LastUsed, c.LastUsedBy
		v.RevokedAt, v.RevokedBy = c.RevokedAt, c.RevokedBy
	}
	v.Secrets = secretViews(spec, c)
	v.Way = connectionWay(spec, c)
	return v
}

func secretViews(spec integration.Spec, c *store.Connection) []secretView {
	out := make([]secretView, 0, len(spec.Secrets))
	for _, sec := range spec.Secrets {
		sv := secretView{Key: sec.Key, Label: sec.Label, Help: sec.Help, Made: sec.Made, Status: "Not set"}
		if u, err := url.Parse(sec.Page); err == nil && u.Scheme == "https" {
			sv.Page, sv.PageHost = sec.Page, u.Host
		}
		if c != nil {
			if set, ok := c.SecretsSet[sec.Key]; ok && c.SealedSecret != nil {
				at := set.At
				sv.Set, sv.SetAt, sv.SetBy = true, &at, set.By
				sv.Status = "Saved by " + set.By + ", " + whenText(at)
			}
		}
		out = append(out, sv)
	}
	return out
}

// listIntegrations is GET .../integrations: every integration this server
// has, connected or not, with its saved options and its secrets' state.
func (s *Server) listIntegrations(w http.ResponseWriter, r *http.Request, c integrationCall) {
	saved, err := c.db.LevelConnections(r.Context(), c.levelKind(), c.levelID)
	if err != nil {
		s.dbProblem(w, c, "list", err)
		return
	}
	by := map[string]*store.Connection{}
	for i := range saved {
		by[saved[i].Integration] = &saved[i]
	}
	out := []connectionView{}
	for _, conn := range s.connectables().All() {
		if c.offers(conn) {
			out = append(out, viewConnection(conn.Spec(), by[conn.Name()]))
		}
	}
	if c.repo == "" {
		writeJSON(w, http.StatusOK, map[string]any{"workspace": c.workspace, "integrations": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repo": c.repo, "integrations": out})
}

// readBody decodes the request's JSON into v, refusing unknown fields; it
// answers and reports false when it can't.
func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, integrationBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "The request is too large. Send less, then try again.")
			return false
		}
		writeErr(w, http.StatusBadRequest, "Send a JSON object with only the fields the docs list (docs/integrations.md).")
		return false
	}
	return true
}

// putIntegration is PUT .../integrations/{integration}: connect the
// repository with these options and scope, or change them. Options and
// scope are checked against the Spec: unknown keys refused, defaults
// filled. The audience is admins of the repository, the only one there is
// at this level. Adding makes the secrets Mergepace makes, shown once.
func (s *Server) putIntegration(w http.ResponseWriter, r *http.Request, c integrationCall) {
	var body struct {
		Options  map[string]string `json:"options"`
		Scope    map[string]string `json:"scope"`
		Audience string            `json:"audience"`
		// MayServe: nil keeps what is saved (none for a new one).
		MayServe *[]string `json:"may_serve"`
		// SameAccountAs names another integration connected here whose
		// sign-in a new connection takes over (integration.Account):
		// its site, account and token, read and sealed again on the
		// server, never sent. "" for none.
		SameAccountAs string `json:"same_account_as"`
	}
	if !readBody(w, r, &body) {
		return
	}
	options, err := c.spec.CheckOptions(body.Options)
	if err != nil && body.SameAccountAs == "" {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	scope, err := c.spec.CheckScope(body.Scope)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if body.Audience != "" && body.Audience != store.ConnectionAudienceAdmins {
		writeErr(w, http.StatusUnprocessableEntity, `Only the admins of `+c.place()+` can use a connection made here: send "audience" as "admins", or leave it out.`)
		return
	}
	ctx := r.Context()
	now := s.Now().UTC()
	old, found, err := c.db.LevelConnection(ctx, c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return
	}
	// Changing a connection in use needs a code host role, and so does
	// making its secrets again after a revoke (docs/design/access).
	if found && (old.InUse() || old.RevokedAt != nil) && !c.may(w, access.ChangeConnection) {
		return
	}
	var taken map[string]string
	if body.SameAccountAs != "" {
		var from string
		var ok bool
		if options, taken, from, ok = takeAccount(s, w, r, c, body.SameAccountAs, body.Options, found); !ok {
			return
		}
		body.SameAccountAs = from
	}
	var mayServe []string
	switch {
	case body.MayServe != nil:
		var ok bool
		if mayServe, ok = s.checkMayServe(w, r, c, *body.MayServe, old.MayServe); !ok {
			return
		}
	case found:
		mayServe = old.MayServe
	}
	if found {
		// The missing secrets are made and sealed before anything is
		// saved, so a key that can't be read now saves nothing (#2597).
		pending, ok := s.prepareMissingSecrets(w, r, c, old, now)
		if !ok {
			return
		}
		before := old.MayServe
		old.Options, old.Scope, old.Audience, old.Repo, old.MayServe = options, scope, store.ConnectionAudienceAdmins, c.repo, mayServe
		old.ChangedBy, old.Changed = c.who, now
		ok, err := c.db.UpdateConnection(ctx, old)
		if err != nil {
			s.dbProblem(w, c, "update", err)
			return
		}
		if !ok {
			writeErr(w, http.StatusConflict, integrationsMoved)
			return
		}
		detail := "options and scope changed"
		if !slices.Equal(before, old.MayServe) {
			detail += "; may serve " + servedWords(old.MayServe)
		}
		s.integrationEvent(c, eventIntegrationChanged, detail)
		made, ok := s.storeMissingSecrets(w, r, c, &old, pending, now)
		if !ok {
			return
		}
		v := viewConnection(c.spec, &old)
		if len(made) > 0 {
			v.Made, v.Note = made, madeNote
		}
		writeJSON(w, http.StatusOK, v)
		return
	}
	conn := store.Connection{ID: newConnectionID(), Level: c.levelKind(), LevelID: c.levelID, Integration: c.spec.Name, Repo: c.repo,
		Options: options, Scope: scope, Audience: store.ConnectionAudienceAdmins, MayServe: mayServe,
		AddedBy: c.who, AddedByID: c.whoID, At: now, ChangedBy: c.who, Changed: now}
	made := map[string]string{}
	for _, sec := range c.spec.Secrets {
		if sec.Made {
			made[sec.Key] = newMadeSecret()
		}
	}
	if len(made) > 0 || len(taken) > 0 {
		// The account's secrets taken over are sealed again, bound to
		// this connection: its own copy, kept when the other goes.
		fresh := maps.Clone(made)
		maps.Copy(fresh, taken)
		var err error
		if conn.SealedSecret, conn.SecretsSet, err = sealSecrets(ctx, c, conn.ID, fresh, nil, now); err != nil {
			s.dbProblem(w, c, "seal", err)
			return
		}
	}
	switch err := c.db.AddConnection(ctx, conn); {
	case errors.Is(err, store.ErrConnectionTaken):
		writeErr(w, http.StatusConflict, integrationsMoved)
		return
	case errors.Is(err, store.ErrConnectionsFull):
		writeErr(w, http.StatusUnprocessableEntity, c.place()+" already has "+strconv.Itoa(store.MaxLevelConnections)+" integrations, the most it can have. Remove one first.")
		return
	case err != nil:
		s.dbProblem(w, c, "add", err)
		return
	}
	detail := "added; may serve " + servedWords(conn.MayServe)
	if len(taken) > 0 {
		detail += "; the same account as " + body.SameAccountAs
	}
	s.integrationEvent(c, eventIntegrationAdded, detail)
	v := viewConnection(c.spec, &conn)
	if len(made) > 0 {
		v.Made, v.Note = made, madeNote
	}
	writeJSON(w, http.StatusCreated, v)
}

// takeAccount is what a new connection of c's integration takes over from
// the connection of from at c's level, a workspace's only ("Use the same
// account"; integration.Account): the options typed, with those for that
// connection's site and its account's in their place, checked against c's
// Spec, and the account's secrets,
// opened from that connection's own sealed copy, to seal again for the new
// one. Nothing of it is ever answered. It answers the call itself and false
// when it can't: c's integration is connected already (its account is
// changed by pasting a token), from isn't connected here, shares no
// account, or its secrets aren't saved or can't be opened. title is from's
// title, for the event log.
func takeAccount(s *Server, w http.ResponseWriter, r *http.Request, c integrationCall, from string, typed map[string]string, found bool) (options, secrets map[string]string, title string, ok bool) {
	if c.levelKind() != string(levels.Org) {
		writeErr(w, http.StatusUnprocessableEntity, "Use the same account works only for a workspace's documents. Give the account here instead.")
		return nil, nil, "", false
	}
	if found {
		writeErr(w, http.StatusConflict, c.spec.Title+" is connected already, so it keeps its own account. To change it, paste a new token.")
		return nil, nil, "", false
	}
	other, known := s.connectables().Lookup(from)
	if !known || !integration.ValidName(from) || !c.offers(other) {
		writeErr(w, http.StatusUnprocessableEntity, "There's no integration named "+from+" here to take the account from. Give the account instead.")
		return nil, nil, "", false
	}
	spec := other.Spec()
	cantUse := spec.Title + "'s account can't be used for " + c.spec.Title + ": "
	saved, have, err := c.db.LevelConnection(r.Context(), c.levelKind(), c.levelID, spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return nil, nil, "", false
	}
	if !have || saved.SealedSecret == nil || saved.RevokedAt != nil {
		writeErr(w, http.StatusUnprocessableEntity, cantUse+spec.Title+" isn't connected here with a saved token. Give the account instead.")
		return nil, nil, "", false
	}
	given, keys, shares := integration.SameAccount(spec, saved.Options, c.spec)
	if !shares {
		writeErr(w, http.StatusUnprocessableEntity, cantUse+"it isn't the same kind of account on a site both read. Give the account instead.")
		return nil, nil, "", false
	}
	all := map[string]string{}
	maps.Copy(all, typed)
	maps.Copy(all, given)
	if options, err = c.spec.CheckOptions(all); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, cantUse+"its saved settings don't suit "+c.spec.Title+". Give the account instead.")
		return nil, nil, "", false
	}
	opened, err := openSecrets(r.Context(), c.sealer, saved)
	switch {
	case errors.Is(err, secret.ErrCantOpen):
		writeErr(w, http.StatusUnprocessableEntity, cantUse+"its token can't be read. Paste it again on "+spec.Title+", or give the account here.")
		return nil, nil, "", false
	case err != nil:
		s.dbProblem(w, c, "open secrets", err)
		return nil, nil, "", false
	}
	secrets = map[string]string{}
	for _, k := range keys {
		if opened[k] == "" {
			writeErr(w, http.StatusUnprocessableEntity, cantUse+"its token isn't saved. Paste it on "+spec.Title+", or give the account here.")
			return nil, nil, "", false
		}
		secrets[k] = opened[k]
	}
	return options, secrets, spec.Title, true
}

// servedWords is a "may serve" list in words for the event log.
func servedWords(repos []string) string {
	if len(repos) == 0 {
		return "no repository"
	}
	return strings.Join(repos, ", ")
}

// checkMayServe checks the repositories a connection made for c.repo may
// serve: none, or c.repo itself, and never while c.repo is public (read
// fresh from the code host; when that can't be read, it isn't served).
// It answers and reports false when it can't.
//
// At a workspace's level they are its code account's repositories, each
// private (docconnect.CheckMayServe), the ones in kept (saved already)
// not asked again.
func (s *Server) checkMayServe(w http.ResponseWriter, r *http.Request, c integrationCall, given, kept []string) ([]string, bool) {
	if len(given) == 0 {
		return nil, true
	}
	if c.levelKind() == string(levels.Org) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		out, no := docconnect.CheckMayServe(ctx, given, kept, c.owner, s.RepoPublic)
		if no != nil {
			code := http.StatusUnprocessableEntity
			if no.Later {
				code = http.StatusServiceUnavailable
			}
			writeErr(w, code, no.Msg)
			return nil, false
		}
		return out, true
	}
	for _, repo := range given {
		if !strings.EqualFold(strings.TrimSpace(repo), c.repo) {
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(integrationsCantServe, c.repo, c.repo))
			return nil, false
		}
	}
	if s.RepoPublic == nil {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(integrationsNoPublic, c.repo))
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	public, err := s.RepoPublic(ctx, c.repo)
	if err != nil {
		s.Log.Warn("integrations: is the repository public", "repo", c.repo, "err", err)
		writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf(integrationsPublicNow, c.repo))
		return nil, false
	}
	if public {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(integrationsPublic, c.repo))
		return nil, false
	}
	return []string{c.repo}, true
}

// missingSecrets are the secrets Mergepace makes that a connection
// lacks, made and sealed with the ones it keeps, not saved yet.
type missingSecrets struct {
	made   map[string]string
	sealed []byte
	set    map[string]store.SecretSet
}

// prepareMissingSecrets makes the secrets Mergepace makes that conn lacks
// (after they were removed), so saving an integration always leaves them
// set, as the fields part says, and seals them with the others, which are
// kept. When the saved ones can't be opened (another key, damaged),
// nothing is made: the person sets them again first. When their
// organization's key can't be read now, it answers through dbProblem
// ("try again in a minute") and false, before anything is saved (#2597).
// It answers nil when nothing is missing.
func (s *Server) prepareMissingSecrets(w http.ResponseWriter, r *http.Request, c integrationCall, conn store.Connection, now time.Time) (*missingSecrets, bool) {
	kept, err := openSecrets(r.Context(), c.sealer, conn)
	if errors.Is(err, secret.ErrCantOpen) {
		return nil, true
	}
	if err != nil {
		s.dbProblem(w, c, "open secrets", err)
		return nil, false
	}
	made := map[string]string{}
	for _, sec := range c.spec.Secrets {
		if _, set := kept[sec.Key]; sec.Made && !set {
			made[sec.Key] = newMadeSecret()
		}
	}
	if len(made) == 0 {
		return nil, true
	}
	all := map[string]string{}
	maps.Copy(all, kept)
	maps.Copy(all, made)
	if b, _ := json.Marshal(all); len(b) > secret.MaxSecret {
		writeErr(w, http.StatusUnprocessableEntity, integrationsTooLong)
		return nil, false
	}
	set := map[string]store.SecretSet{}
	maps.Copy(set, conn.SecretsSet)
	sealed, newSet, err := sealSecrets(r.Context(), c, conn.ID, made, kept, now)
	if err != nil {
		s.dbProblem(w, c, "seal", err)
		return nil, false
	}
	maps.Copy(set, newSet)
	return &missingSecrets{made: made, sealed: sealed, set: set}, true
}

// storeMissingSecrets saves the secrets prepareMissingSecrets made for
// conn, once its options are saved. It answers the made ones (to show
// once), or false after writing an error.
func (s *Server) storeMissingSecrets(w http.ResponseWriter, r *http.Request, c integrationCall, conn *store.Connection, m *missingSecrets, now time.Time) (map[string]string, bool) {
	if m == nil {
		return nil, true
	}
	ok, err := c.setSecret(r.Context(), *conn, m.sealed, m.set, now)
	if err != nil {
		s.dbProblem(w, c, "set secret", err)
		return nil, false
	}
	if !ok {
		// The options are saved already: say so, so nobody thinks they
		// were lost.
		writeErr(w, http.StatusConflict, integrationsMadeMoved)
		return nil, false
	}
	conn.SealedSecret, conn.SecretsSet = m.sealed, m.set
	s.integrationEvent(c, eventIntegrationSecretSet, strings.Join(slices.Sorted(maps.Keys(m.made)), ", ")+" made")
	return m.made, true
}

// setSecret saves sealed and set as conn's secrets, only while they are
// still conn's (and, with a store that keeps use, while conn is as in use
// and as revoked as when it was read, so a change decided for a
// connection not in use isn't applied to one that came into use).
func (c integrationCall) setSecret(ctx context.Context, conn store.Connection, sealed []byte, set map[string]store.SecretSet, now time.Time) (bool, error) {
	if c.uses != nil {
		return c.uses.SetConnectionSecretWhile(ctx, conn.ID, conn.SealedSecret, sealed, set, c.who, now, conn.InUse(), conn.RevokedAt)
	}
	return c.db.SetConnectionSecret(ctx, conn.ID, conn.SealedSecret, sealed, set, c.who, now)
}

// madeNote goes with the secrets Mergepace made.
const madeNote = "Copy the secrets in \"made\" now: Mergepace won't show them again. To get a new one later, make it again."

// newConnectionID is a new connection's ID: "c-" and 12 random bytes in
// hex, so it can't be another record's (launchers start with "l-").
func newConnectionID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "c-" + hex.EncodeToString(b)
}

// newMadeSecret is a secret Mergepace makes.
func newMadeSecret() string {
	b := make([]byte, madeSecretBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// sealSecrets seals every secret of the connection (kept and fresh) bound
// to id, with set's entries for those in fresh (now and c's person). On a
// hosted server they are sealed with the repository's organization's key
// (#983); when it can't be read, nothing is (secret.ErrNoOrgKey).
func sealSecrets(ctx context.Context, c integrationCall, id string, fresh, kept map[string]string, now time.Time) ([]byte, map[string]store.SecretSet, error) {
	all := map[string]string{}
	maps.Copy(all, kept)
	maps.Copy(all, fresh)
	set := map[string]store.SecretSet{}
	for k := range fresh {
		set[k] = store.SecretSet{At: now, By: c.who}
	}
	b, _ := json.Marshal(all)
	sealed, err := c.sealer.SealOrg(ctx, c.orgKey(), id, string(b))
	if err != nil {
		return nil, nil, err
	}
	return sealed, set, nil
}

// openSecrets opens a connection's sealed secrets; none when it has none.
// It returns secret.ErrCantOpen when they can't be opened, or another
// error when their organization's key can't be read now.
func openSecrets(ctx context.Context, sealer *secret.Sealer, c store.Connection) (map[string]string, error) {
	return docconnect.OpenSecrets(ctx, sealer, c)
}

// connection reads the integration's connection, answering 404 when the
// repository has none.
func (s *Server) connection(w http.ResponseWriter, r *http.Request, c integrationCall) (store.Connection, bool) {
	conn, found, err := c.db.LevelConnection(r.Context(), c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return store.Connection{}, false
	}
	if !found {
		writeErr(w, http.StatusNotFound, c.place()+" isn't connected to "+c.spec.Title+". Add it first (PUT "+c.apiBase()+"/"+c.spec.Name+").")
		return store.Connection{}, false
	}
	return conn, true
}

// putIntegrationSecret is PUT .../integrations/{integration}/secret: set
// or replace the secrets a person pastes ("secrets"), or have Mergepace
// make new ones of those it makes ("make"). The others are kept. The
// answer says when and by whom each is set; the ones made are answered
// this once.
func (s *Server) putIntegrationSecret(w http.ResponseWriter, r *http.Request, c integrationCall) {
	var body struct {
		Secrets map[string]string `json:"secrets"`
		Make    []string          `json:"make"`
		// Replace says yes to replacing the secrets of another way of
		// connecting (the answer asked first).
		Replace bool `json:"replace"`
	}
	if !readBody(w, r, &body) {
		return
	}
	if len(body.Secrets) == 0 && len(body.Make) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, `Send the secrets to set in "secrets" (by key), or the ones Mergepace makes in "make".`)
		return
	}
	specs := map[string]integration.SecretSpec{}
	for _, sec := range c.spec.Secrets {
		specs[sec.Key] = sec
	}
	fresh := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(body.Secrets)) {
		sec, ok := specs[k]
		switch {
		case !ok:
			writeErr(w, http.StatusUnprocessableEntity, c.spec.Title+" keeps no secret by that name. "+secretKeys(c.spec))
			return
		case sec.Made:
			writeErr(w, http.StatusUnprocessableEntity, "Mergepace makes "+sec.Label+" itself: send \"make\": [\""+k+"\"] for a new one.")
			return
		case sec.SignedIn:
			writeErr(w, http.StatusUnprocessableEntity, sec.Label+" comes only from signing in: press "+c.spec.SignIn.Label+" on the workspace's Knowledge › Documents.")
			return
		}
		v := strings.TrimSpace(body.Secrets[k])
		if msg := checkSecretValue(v); msg != "" {
			writeErr(w, http.StatusUnprocessableEntity, sec.Label+": "+msg)
			return
		}
		fresh[k] = v
	}
	made := map[string]string{}
	for _, k := range body.Make {
		sec, ok := specs[k]
		if !ok || !sec.Made {
			writeErr(w, http.StatusUnprocessableEntity, "Mergepace makes only the secrets marked so. "+secretKeys(c.spec))
			return
		}
		made[k] = newMadeSecret()
		fresh[k] = made[k]
	}
	conn, ok := s.connection(w, r, c)
	if !ok {
		return
	}
	// Only the first secret of a connection never in use and never
	// revoked is a plain Connect; replacing one that is set, or any
	// secret after a revoke or once in use, changes the connection
	// (docs/design/access, "What each source allows").
	change := conn.InUse() || conn.RevokedAt != nil
	for k := range fresh {
		if _, set := conn.SecretsSet[k]; set && conn.SealedSecret != nil {
			change = true
		}
	}
	clash := waysClash(c.spec, conn, slices.Sorted(maps.Keys(fresh)))
	if len(clash) > 0 {
		if !body.Replace {
			writeWayAsk(w, c.spec, conn)
			return
		}
		change = true
	}
	if change && !c.may(w, access.ChangeConnection) {
		return
	}
	kept, err := openSecrets(r.Context(), c.sealer, conn)
	if err != nil && !errors.Is(err, secret.ErrCantOpen) {
		// The organization's key can't be read now: keeping only the
		// ones given now would lose the others.
		s.dbProblem(w, c, "open secrets", err)
		return
	}
	set := map[string]store.SecretSet{}
	if err != nil {
		// Saved with another key or damaged: they can't be used anyway,
		// so only the ones given now are kept.
		kept = nil
	} else {
		maps.Copy(set, conn.SecretsSet)
	}
	for _, k := range clash {
		delete(kept, k)
		delete(set, k)
	}
	now := s.Now().UTC()
	all := map[string]string{}
	maps.Copy(all, kept)
	maps.Copy(all, fresh)
	if b, _ := json.Marshal(all); len(b) > secret.MaxSecret {
		writeErr(w, http.StatusUnprocessableEntity, integrationsTooLong)
		return
	}
	sealed, newSet, err := sealSecrets(r.Context(), c, conn.ID, fresh, kept, now)
	if err != nil {
		s.dbProblem(w, c, "seal", err)
		return
	}
	maps.Copy(set, newSet)
	ok, err = c.setSecret(r.Context(), conn, sealed, set, now)
	if err != nil {
		s.dbProblem(w, c, "set secret", err)
		return
	}
	if !ok {
		writeErr(w, http.StatusConflict, integrationsMoved)
		return
	}
	conn.SealedSecret, conn.SecretsSet = sealed, set
	s.integrationEvent(c, eventIntegrationSecretSet, strings.Join(slices.Sorted(maps.Keys(fresh)), ", ")+" set")
	v := viewConnection(c.spec, &conn)
	if len(made) > 0 {
		v.Made, v.Note = made, madeNote
	}
	writeJSON(w, http.StatusOK, v)
}

// checkSecretValue says what is wrong with a pasted secret, never
// repeating it; "" when it can be kept.
func checkSecretValue(v string) string {
	switch {
	case v == "":
		return "it is empty; paste it again"
	case len(v) > secret.MaxSecret:
		return "it is longer than 4 KB; check that you pasted only the secret"
	case !utf8.ValidString(v) || strings.IndexFunc(v, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) >= 0:
		return "it holds a line break, a control or an invisible character; paste only the secret"
	}
	return ""
}

func secretKeys(spec integration.Spec) string {
	if len(spec.Secrets) == 0 {
		return spec.Title + " keeps no secrets."
	}
	var keys []string
	for _, sec := range spec.Secrets {
		k := sec.Key
		if sec.Made {
			k += " (made by Mergepace)"
		}
		keys = append(keys, k)
	}
	return "Its secrets are: " + strings.Join(keys, ", ") + "."
}

// deleteIntegrationSecret is DELETE .../integrations/{integration}/secret:
// "Revoke the secret". Every secret of the connection goes at once, so
// whatever uses it stops; its options stay. It is recorded (when, by
// whom, and whether it was in use: then a new secret needs admin access
// on the code host) and shown with the connection. Anyone who may reach
// the integrations may do it, also without sign-in, so a leaked secret
// can always be stopped.
func (s *Server) deleteIntegrationSecret(w http.ResponseWriter, r *http.Request, c integrationCall) {
	conn, ok := s.connection(w, r, c)
	if !ok {
		return
	}
	if conn.SealedSecret != nil {
		now := s.Now().UTC()
		if c.uses != nil {
			revoked, ok, err := c.uses.RevokeConnectionSecret(r.Context(), conn.ID, conn.SealedSecret, c.who, now)
			if err != nil {
				s.dbProblem(w, c, "revoke secret", err)
				return
			}
			if !ok {
				writeErr(w, http.StatusConflict, integrationsMoved)
				return
			}
			conn = revoked
		} else {
			ok, err := c.db.SetConnectionSecret(r.Context(), conn.ID, conn.SealedSecret, nil, nil, c.who, now)
			if err != nil {
				s.dbProblem(w, c, "remove secret", err)
				return
			}
			if !ok {
				writeErr(w, http.StatusConflict, integrationsMoved)
				return
			}
		}
		detail := "secrets revoked"
		if conn.InUse() {
			detail = "secrets revoked while in use: what used them stops"
		}
		s.integrationEvent(c, eventIntegrationSecretRemoved, detail)
	}
	conn.SealedSecret, conn.SecretsSet = nil, nil
	writeJSON(w, http.StatusOK, viewConnection(c.spec, &conn))
}

// deleteIntegration is DELETE .../integrations/{integration}: remove the
// connection, its secrets with it.
//
// Removing one in use needs admin access on the code host
// (access.ChangeConnection).
func (s *Server) deleteIntegration(w http.ResponseWriter, r *http.Request, c integrationCall) {
	conn, found, err := c.db.LevelConnection(r.Context(), c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return
	}
	if found && conn.InUse() && !c.may(w, access.ChangeConnection) {
		return
	}
	// Without ChangeConnection the delete itself checks the connection is
	// still not in use, so one that comes into use after the read above
	// is never removed (#4223).
	onlyUnused := !access.Allows(c.role, access.ChangeConnection)
	_, found, err = c.db.DeleteConnection(r.Context(), c.levelKind(), c.levelID, c.spec.Name, onlyUnused)
	if errors.Is(err, store.ErrConnectionInUse) {
		c.may(w, access.ChangeConnection)
		return
	}
	if err != nil {
		s.dbProblem(w, c, "remove", err)
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, c.place()+" isn't connected to "+c.spec.Title+": there's nothing to remove.")
		return
	}
	s.integrationEvent(c, eventIntegrationRemoved, "removed, with its secrets")
	writeJSON(w, http.StatusOK, viewConnection(c.spec, nil))
}

// testIntegration is POST .../integrations/{integration}/test: one
// harmless read through the integration, answered in plain words ("ok"
// and "message"). A secret never shows in the answer: any that the
// integration's message repeats is hidden.
func (s *Server) testIntegration(w http.ResponseWriter, r *http.Request, c integrationCall) {
	conn, ok := s.connection(w, r, c)
	if !ok {
		return
	}
	secrets, err := openSecrets(r.Context(), c.sealer, conn)
	if err != nil && !errors.Is(err, secret.ErrCantOpen) {
		s.dbProblem(w, c, "open secrets", err)
		return
	}
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": "The saved secrets can't be opened: MERGEPACE_TOKEN_KEY changed since they were saved, or they are damaged. Set them again, then test."})
		return
	}
	signedIn := c.spec.SignIn != nil && secrets[c.spec.SignIn.Secret] != ""
	for _, sec := range c.spec.Secrets {
		// A connection made by signing in needs no typed secret, and
		// one made with them no sign-in.
		if _, set := secrets[sec.Key]; !set && !signedIn && !sec.SignedIn {
			msg := "Set " + sec.Label + " first, then test."
			if sec.Made {
				msg = "Mergepace hasn't made " + sec.Label + " yet: save " + c.spec.Title + " so it makes one, then test."
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": msg})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), integrationTestWait)
	defer cancel()
	// A test's calls are checked against the scope and logged, but don't
	// put the connection in use: nothing it reads goes to a repository.
	g := levelGuard(s, c.spec, conn, c.spec.Title+" for "+c.place(), "An admin of "+c.place()+" can widen it.", c.orgKey(), c.repo, "", c.who)
	msg, err := c.conn.Test(integration.WithGuard(ctx, g), integration.Connection{Options: conn.Options, Scope: conn.Scope, Secrets: secrets})
	worked := err == nil
	if err != nil {
		msg = err.Error()
	}
	msg = hideSecrets(msg, secrets)
	if strings.TrimSpace(msg) == "" {
		msg = map[bool]string{true: c.spec.Title + " answered.", false: c.spec.Title + " didn't work, and said nothing more."}[worked]
	}
	s.integrationEvent(c, eventIntegrationTested, map[bool]string{true: "test worked", false: "test failed"}[worked])
	writeJSON(w, http.StatusOK, map[string]any{"ok": worked, "message": msg})
}

// connectionGuard is the scope check for calls made with conn, a
// connection of repo to spec's integration (integration.Guard): inside
// its scope only, for forRepo only when conn may serve it, and every call
// to the read and write log. forRepo "" is a test by the person by: it
// needs no repository and doesn't put conn in use. Otherwise each call
// that works puts conn in use (from its first), recorded with the
// caller's name (integration.WithCaller). Whatever uses a connection
// makes its calls with the context integration.WithGuard gives.
func (s *Server) connectionGuard(repo string, spec integration.Spec, conn store.Connection, forRepo, by string) *integration.Guard {
	return levelGuard(s, spec, conn, spec.Title+" for "+repo, "An admin of "+repo+" can widen it.", orglimits.OrgOf(repo), repo, forRepo, by)
}

// levelGuard is connectionGuard for a connection of any level: name and
// widen are what a refusal says, org and repo ("" for a workspace's) whose
// read and write log each call goes to.
func levelGuard(s *Server, spec integration.Spec, conn store.Connection, name, widen, org, repo, forRepo, by string) *integration.Guard {
	g := &integration.Guard{Spec: spec, Scope: conn.Scope, Name: name, Widen: widen, MayServe: conn.MayServe, For: forRepo, Test: forRepo == "", Now: s.Now}
	uses := s.connectionUses()
	if uses == nil {
		return g
	}
	g.Log = docconnect.Uses{Store: uses, Warn: func(msg string, err error) {
		s.Log.Warn(msg, "at", name, "integration", spec.Name, "err", err)
	}}.Log(conn, org, repo, by, forRepo != "")
	return g
}

// integrationAnswer is what an integrations API handler answered a page's
// press. Error is why it was refused, "" when it wasn't.
type integrationAnswer struct {
	Code    int               `json:"-"`
	Error   string            `json:"error"`
	OK      *bool             `json:"ok"`
	Message string            `json:"message"`
	Made    map[string]string `json:"made"`
	Tasks   int               `json:"tasks"`
	Places  []taskhelp.Place  `json:"places"`
	// Seen are the places a documents' key can see (docconnect.Tried).
	Seen []sources.PlaceSeen `json:"seen"`
}

// callIntegration makes a page's press through the integrations API's own
// handler h, so the checks are the same. call is the method and what comes
// after the integration's name in the path ("PUT /secret").
func callIntegration(s *Server, r *http.Request, repo, name, call string, body any, adds bool, action access.Action, h func(http.ResponseWriter, *http.Request, integrationCall)) integrationAnswer {
	return callIntegrationAt(r, "/api/v1/repos/"+repo+"/integrations", name, call, body, s.integrationAPI(adds, action, h), nil)
}

// callWorkspaceIntegration is callIntegration for the workspace whose
// address is slug: through its integrations API's own handler
// (workspaceIntegrationAPI), so a page's press is checked as a call of
// that API is (#1141).
func callWorkspaceIntegration(s *Server, r *http.Request, slug, name, call string, body any, action access.Action, h func(http.ResponseWriter, *http.Request, integrationCall)) integrationAnswer {
	return callIntegrationAt(r, workspacesAPI+"/"+slug+"/integrations", name, call, body, workspaceIntegrationAPI(s, action, h), func(req *http.Request) {
		req.SetPathValue("slug", slug)
		req.URL.RawQuery = "" // the page's own query names no level
	})
}

// callIntegrationAt makes the call through api, the handler of the
// integrations at base; prep, when set, finishes the request first.
func callIntegrationAt(r *http.Request, base, name, call string, body any, api http.HandlerFunc, prep func(*http.Request)) integrationAnswer {
	b, _ := json.Marshal(body)
	req := r.Clone(r.Context())
	method, suffix, _ := strings.Cut(call, " ")
	req.Method, req.Body, req.ContentLength = method, io.NopCloser(bytes.NewReader(b)), int64(len(b))
	req.URL.Path = base + "/" + name + suffix
	req.SetPathValue("integration", name)
	if prep != nil {
		prep(req)
	}
	rec := &recorded{header: http.Header{}}
	api(rec, req)
	ans := integrationAnswer{Code: rec.code}
	_ = json.Unmarshal(rec.body.Bytes(), &ans)
	if rec.code >= 300 && ans.Error == "" {
		ans.Error = integrationsCantDo
	}
	return ans
}

// recorded keeps what an integrations API handler answered, for the page.
type recorded struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorded) Header() http.Header { return r.header }
func (r *recorded) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *recorded) Write(b []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(b)
}

// TrackerConnections finds the connections repositories keep to
// task trackers, for connected.New: each call checked and logged by the
// connection's guard. It fails closed: a repository that is public, or that
// can't be checked, is refused, also when it became public after an admin
// connected it.
func TrackerConnections(s *Server) connected.Open {
	return func(ctx context.Context, repo, name string) (connected.Opened, bool, error) {
		none := connected.Opened{}
		db, kind := s.connectionStore(), (integration.Connectable)(nil)
		if k, ok := s.connectables().Lookup(name); ok {
			kind = k
		}
		if db == nil || kind == nil || s.Launch.Sealer == nil {
			return none, false, nil
		}
		ref, ok := s.repoRef(ctx, repo)
		if !ok {
			return none, false, errors.New(errRepoIDNow)
		}
		conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), name)
		if err != nil {
			s.Log.Debug("task sources: reading a connection", "repo", repo, "integration", name, "err", err)
			return none, false, errors.New(integrationsNoDBNow)
		}
		if !found {
			return none, false, nil
		}
		spec := kind.Spec()
		if s.RepoPublic == nil {
			return none, true, fmt.Errorf(trackerUnchecked, repo)
		}
		if public, err := s.RepoPublic(ctx, repo); err != nil {
			return none, true, fmt.Errorf(integrationsPublicNow, repo)
		} else if public {
			return none, true, fmt.Errorf(trackerPublic, repo, spec.Title)
		}
		return connected.Opened{
			Connection: integration.Connection{Options: conn.Options, Scope: conn.Scope},
			Unseal: func(ctx context.Context) (map[string]string, error) {
				secrets, err := openSecrets(ctx, s.Launch.Sealer, conn)
				if err != nil {
					s.Log.Debug("task sources: opening a connection's secrets", "repo", repo, "integration", name, "err", err)
					return nil, fmt.Errorf("The saved key for %s can't be opened. Paste it again.", spec.Title)
				}
				return secrets, nil
			},
			// The sealed secrets differ each time they are saved.
			Version: fmt.Sprintf("%s@%d@%x", conn.ID, conn.Changed.UnixNano(), sha256.Sum256(conn.SealedSecret)),
			Guard:   s.connectionGuard(repo, spec, conn, repo, ""),
		}, true, nil
	}
}

// hideSecrets replaces every secret in msg and cuts it to maxTestMessage
// characters.
func hideSecrets(msg string, secrets map[string]string) string {
	// Longest first, so a secret inside another is hidden whole.
	vals := slices.Collect(maps.Values(secrets))
	slices.SortFunc(vals, func(a, b string) int { return len(b) - len(a) })
	for _, v := range vals {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "[secret hidden]")
		}
	}
	if r := []rune(msg); len(r) > maxTestMessage {
		msg = string(r[:maxTestMessage-1]) + "…"
	}
	return msg
}

// integrationFieldsView is what the shared fields part
// (templates/integration_fields.html, "integration-fields") shows for one
// integration: built from its Spec alone, so no integration has its own
// template.
type integrationFieldsView struct {
	ID      string // prefix of the fields' IDs
	Title   string
	DocsURL string // "" when the docs aren't published (no link)
	// GuideURL is the page of the user guide on this server; "" for none.
	GuideURL string
	Options  []fieldView
	Scope    []fieldView
	Secrets  []secretView
	// Late are options asked for after the secrets (askAfterKey).
	Late []fieldView
}

// askAfterKey moves the options from key on to after the secrets: what they
// ask for depends on what the secret can see.
func (v *integrationFieldsView) askAfterKey(key string) {
	i := slices.IndexFunc(v.Options, func(f fieldView) bool { return f.Name == "option:"+key })
	if key == "" || i < 0 {
		return
	}
	v.Options, v.Late = v.Options[:i:i], v.Options[i:]
	v.Late[0].Box = v.ID + "-place"
}

// fieldView is one option or scope option.
type fieldView struct {
	ID, Name, Label, Help string
	Type                  string // the input's type: text, url or number
	Multi                 bool   // a list: one entry per line
	Choices               []string
	Value                 string
	// Picks are the values to pick from when each has a text of its own.
	Picks []trackers.Choice
	// Ticks are the entries of a list to tick, in place of typing them.
	Ticks []docconnect.Tick
	// Box is the field's own ID on the page, for an answer that draws it
	// again (Swap).
	Box  string
	Swap bool
}

// integrationFields is the fields part's view of spec, filled with c's
// saved values (or the defaults when c is nil). Secrets show only when
// and by whom they were set.
func (s *Server) integrationFields(spec integration.Spec, c *store.Connection) integrationFieldsView {
	// A sign-in's tokens are never typed: no field for them.
	v := integrationFieldsView{ID: "integration-" + spec.Name, Title: spec.Title, Secrets: secretViews(typedSecrets(spec), c)}
	if base := s.docsOutside(); base != "" {
		v.DocsURL = base + "/" + strings.TrimPrefix(spec.Docs, "docs/")
	}
	field := func(prefix string, o integration.Option, saved map[string]string) fieldView {
		f := fieldView{ID: v.ID + "-" + prefix + "-" + o.Key, Name: prefix + ":" + o.Key, Label: o.Label, Help: o.Help, Type: "text", Value: o.Default}
		if c != nil {
			f.Value = saved[o.Key]
		}
		switch o.Kind {
		case integration.OptionURL:
			f.Type = "url"
		case integration.OptionNumber:
			f.Type = "number"
		case integration.OptionList:
			f.Multi = true
		case integration.OptionChoice:
			f.Choices = o.Choices
		}
		return f
	}
	var options, scope map[string]string
	if c != nil {
		options, scope = c.Options, c.Scope
	}
	for _, o := range spec.Options {
		v.Options = append(v.Options, field("option", o, options))
	}
	for _, o := range spec.Scope {
		v.Scope = append(v.Scope, field("scope", o, scope))
	}
	return v
}

// The cards of the signed webhooks a team's own tool posts to: the error
// tool, in Work's panel Errors from your app (docs/design/errors, "What a
// person sees"), and the preview webhook, in the panel of Try the app
// (docs/design/kinds/tryit.md, #1734). One part draws both, with their own
// words (webhookTool): Connect, Test and Remove for the repository's
// connection, the address to post to and the signing secret, shown once.
// Every press goes through the integrations API's own handler, so the
// checks are the same as for any connection. Drawn from saved data only:
// opening a card asks no other service for anything.

// webhookTool is what one card says and where it is.
type webhookTool struct {
	// ID is the card's id on the page and its address's last part.
	ID string
	// Integration is the connection's integration, SecretKey its secret.
	Integration, SecretKey string
	Title                  string
	// About is the card's first line.
	About string
	// Closed, when set, says this server doesn't offer the tool for repo:
	// one connected before can only be removed. ClosedText says so, and
	// ClosedBefore what to do with the one still connected.
	Closed                   func(s *Server, repo string) bool
	ClosedText, ClosedBefore string
	// Posts introduces the address; Hook is its path after the server's
	// address.
	Posts string
	Hook  func(repo string) string
	// Counted, when set, is a line on what has arrived.
	Counted func(ctx context.Context, s *Server, repo string) string
	// Home is the page the card is on, for a request without script; Where
	// names it in words.
	Home  func(repo string) string
	Where string
	// NoSignIn is what the card says while sign-in is off.
	NoSignIn string
	// Connected and Removed are what a press says.
	Connected, Removed string
	// Docs and DocsText are the card's link.
	Docs, DocsText string
}

// errorTool is the card of the tool that sends a team's app's errors.
var errorTool = webhookTool{
	ID: "error-tool", Integration: apperrors.WebhookName, SecretKey: apperrors.SecretKey,
	Title:        "Error tool",
	About:        "Send the errors your app hits in production here. Mergepace counts them, and what you picked for Errors from your app says what happens next.",
	Closed:       func(s *Server, repo string) bool { return !errorsOffered(s, panelSpot{repo: repo}) },
	ClosedText:   "This server doesn't take errors from your app.",
	ClosedBefore: "This tool was connected before. Remove it to delete its signing secret.",
	Posts:        "Your tool posts each error to this address, signed with the secret:",
	Hook:         func(repo string) string { return "/api/v1/errors/" + apperrors.WebhookName + "/" + repo },
	Counted:      errorsCounted,
	Home:         func(repo string) string { return repoPath(repo) + "/tasks?open=errors" },
	Where:        "Work › Errors from your app",
	NoSignIn:     "The error tool is set by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs the server can turn it on.",
	Connected:    "Errors are counted and change nothing until you answer the question on Work.",
	Removed:      "The error tool is disconnected, and its signing secret is deleted. Errors it sends are refused.",
	Docs:         "/docs/errors", DocsText: "How to send errors",
}

// previewWebhook is the card of the deploy tool that reports previews
// through the signed webhook, for Try the app.
var previewWebhook = webhookTool{
	ID: "preview-webhook", Integration: deploy.WebhookName, SecretKey: deploy.WebhookSecret,
	Title: "Preview webhook",
	About: "A deploy tool that reports its deploys to GitHub needs none of this: Try the app finds those previews itself. Connect here only if your tool can't, and have it post each preview, signed with the secret.",
	Posts: "Your deploy tool posts each preview to this address, signed with the secret:",
	Hook:  func(repo string) string { return "/api/v1/previews/" + repo },
	Home: func(repo string) string {
		return repoPath(repo) + "/agents?open=" + reviewkindsui.ID(reviewkinds.TryItName)
	},
	Where:     "Agents › Who does what › Reviewers › Try the app",
	NoSignIn:  "The preview webhook is set by an admin of the repository, signed in with GitHub. Sign-in with GitHub is off on this server; whoever runs the server can turn it on.",
	Connected: "Try the app opens the previews it sends for a pull request's exact commit.",
	Removed:   "The preview webhook is disconnected, and its signing secret is deleted. Previews it sends are refused.",
	Docs:      "/docs/qa#previews", DocsText: "How to send previews",
}

// webhookCard is one card as it is drawn.
type webhookCard struct {
	Tool      *webhookTool
	Repo      string
	Connected bool
	CanEdit   bool
	// Closed: this server doesn't offer the tool here, so it can only be
	// removed.
	Closed bool
	// Off says why nothing can be changed here, when it can't.
	Off string
	// Address is where the tool posts, Counted what has arrived.
	Address, Counted string
	// Made is the signing secret, shown this once; Notice and Problem
	// say how the last press went.
	Made, Notice, Problem string
}

// webhookCardRoutes adds each card's two addresses. They are spelled out, not
// built from the tool's ID, so internal/featurelist can read them.
func webhookCardRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/error-tool", webhookCardGet(s, &errorTool))
	mux.Handle("POST /r/{owner}/{name}/error-tool", webhookCardPost(s, &errorTool))
	mux.Handle("GET /r/{owner}/{name}/preview-webhook", webhookCardGet(s, &previewWebhook))
	mux.Handle("POST /r/{owner}/{name}/preview-webhook", webhookCardPost(s, &previewWebhook))
}

// webhookCardGet draws t's card.
func webhookCardGet(s *Server, t *webhookTool) http.Handler {
	return s.ui(func(w http.ResponseWriter, r *http.Request) { webhookCardPart(s, t, w, r) })
}

// webhookCardPost answers a press on t's card.
func webhookCardPost(s *Server, t *webhookTool) http.Handler {
	return s.ui(func(w http.ResponseWriter, r *http.Request) { webhookCardPress(s, t, w, r) })
}

// webhookCardLoading is t's frame for repo: it shows at once, and the card
// loads behind it.
func webhookCardLoading(s *Server, t *webhookTool, repo string) template.HTML {
	h, err := s.partial("agents", "webhook-card-loading", webhookCard{Tool: t, Repo: repo})
	if err != nil {
		s.Log.Error("drawing a webhook card's frame", "card", t.ID, "err", err)
	}
	return h
}

// errorToolConnected reports whether repo has an error tool, from saved data;
// false when that can't be read.
func errorToolConnected(ctx context.Context, s *Server, repo string) bool {
	if repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskSourcesReadWait))
	defer cancel()
	conn, err := repoConnection(s, ctx, repo, apperrors.WebhookName)
	return err == nil && conn != nil
}

// errorsCounted says how many kinds of error have arrived for repo.
func errorsCounted(ctx context.Context, s *Server, repo string) string {
	kinds := 0
	if rd, ok := s.TaskHooks.(appErrorReader); ok {
		if ks, err := rd.AppErrorKinds(ctx, repo, apperrors.MaxKinds); err == nil {
			kinds = len(ks)
		}
	}
	return apperrors.CountedText(kinds)
}

// repoConnection is repo's saved connection to the integration named
// name, nil when it has none; err when it can't be read.
func repoConnection(s *Server, ctx context.Context, repo, name string) (*store.Connection, error) {
	db := s.connectionStore()
	if db == nil {
		return nil, nil
	}
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return nil, errors.New(errRepoIDNow)
	}
	conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), name)
	if err != nil || !found {
		return nil, err
	}
	return &conn, nil
}

// closed is whether t isn't offered for repo.
func (t *webhookTool) closed(s *Server, repo string) bool {
	return t.Closed != nil && t.Closed(s, repo)
}

// webhookCardView builds t's card; n is what a press just left (nil when
// the card is only shown).
func webhookCardView(s *Server, r *http.Request, t *webhookTool, repo string, n *webhookCard) *webhookCard {
	v := &webhookCard{Tool: t, Repo: repo, Closed: t.closed(s, repo)}
	if n != nil {
		v.Made, v.Notice, v.Problem = n.Made, n.Notice, n.Problem
	}
	conn, err := repoConnection(s, r.Context(), repo, t.Integration)
	switch {
	case s.connectionStore() == nil:
		v.Off = integrationsNoDB
	case s.Launch.Sealer == nil:
		v.Off = integrationsNoKey
	case s.Auth == nil:
		v.Off = t.NoSignIn
	case err != nil:
		v.Off = integrationsNoDBNow
	default:
		v.CanEdit, _ = s.mayEdit(r.Context(), r, repo)
	}
	v.Connected = conn != nil
	if !v.Connected {
		return v
	}
	v.Address = s.publicBase() + t.Hook(repo)
	if t.Counted != nil {
		v.Counted = t.Counted(r.Context(), s, repo)
	}
	return v
}

// webhookCardPart is GET /r/{owner}/{name}/<t.ID>: the card, loaded
// behind the frame of the panel it is in.
func webhookCardPart(s *Server, t *webhookTool, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		http.Redirect(w, r, t.Home(repo), http.StatusSeeOther)
		return
	}
	s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, nil))
}

// webhookCardPress is POST /r/{owner}/{name}/<t.ID>: Connect (the
// connection and its signing secret, made and shown once), Test or Remove.
// The answer is the card alone and is never kept, as it may show the
// secret.
func webhookCardPress(s *Server, t *webhookTool, w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	if !isHX(r) {
		// The secret is shown once, in the card; a whole-page answer would
		// lose it, so nothing is made without the card to show it in.
		http.Error(w, "Nothing was changed: this press needs the page's script to show the signing secret. Turn script on, open "+t.Where+", and press it there.", http.StatusBadRequest)
		return
	}
	var method, suffix string
	var body any
	adds := true
	var h func(http.ResponseWriter, *http.Request, integrationCall)
	switch r.PostFormValue("action") {
	case "connect":
		body = map[string]any{"options": map[string]string{}}
		method, h = http.MethodPut, s.putIntegration
	case "test":
		method, suffix, h = http.MethodPost, "/test", s.testIntegration
	case "remove":
		method, h, adds = http.MethodDelete, s.deleteIntegration, false
	default:
		http.Error(w, "Press Connect, Test or Remove on "+t.Where+".", http.StatusBadRequest)
		return
	}
	if adds && t.closed(s, repo) {
		s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, &webhookCard{Problem: "Nothing was changed: " + lowerFirst(t.ClosedText) + " You can only remove a tool that is connected."}))
		return
	}
	ans := callIntegration(s, r, repo, t.Integration, method+" "+suffix, body, adds, access.Connect, h)
	n := &webhookCard{}
	switch {
	case ans.Error != "":
		n.Problem = ans.Error
	case ans.OK != nil && !*ans.OK:
		n.Problem = ans.Message
	case ans.OK != nil:
		n.Notice = ans.Message
	case method == http.MethodDelete:
		n.Notice = t.Removed
	default:
		n.Notice = "Connected. " + t.Connected
		if made := ans.Made[t.SecretKey]; made != "" {
			n.Made = made
			n.Notice = "Connected. Copy the signing secret now: Mergepace shows it only this once. " + t.Connected
		}
	}
	w.Header().Set("Cache-Control", "no-store") // the secret, shown once; never compressed or kept
	// 200 whatever the outcome, as htmx drops any other answer and the
	// card says why.
	s.renderHX(w, r, "agents", "webhook-card", webhookCardView(s, r, t, repo, n))
}

// docsSignInSave saves what a way back brought (docsignin.Handler.Save):
// one call of the workspace's integrations API, which checks again that the
// person may change its connections.
func docsSignInSave(s *Server, ctx context.Context, r *http.Request, p docsignin.Picked) docsignin.Outcome {
	body := signedInBody{Replace: p.Replace, Entries: p.Entries, Tokens: p.Tokens.Encode(), Account: p.Account}
	ans := callWorkspaceIntegration(s, r.WithContext(ctx), p.Workspace, p.Source, http.MethodPut+" /signed-in", body, access.Connect, putSignedIn(s))
	switch {
	case ans.Code < 300:
		return docsignin.Saved
	case ans.Code == http.StatusForbidden || ans.Code == http.StatusNotFound:
		return docsignin.NotAllowed
	}
	return docsignin.Failed
}

// signedInBody is what putSignedIn takes: never sent over the network, only
// from docsSignInSave.
type signedInBody struct {
	// Replace is the person's yes to replacing a key, asked on the page
	// before the sign-in (docsSignInAsk); without it a connection made
	// with a key is refused (writeWayAsk).
	Replace bool     `json:"replace"`
	Entries []string `json:"entries"`
	Tokens  string   `json:"tokens"`
	Account string   `json:"account"`
}

// putSignedIn keeps a sign-in's way back in c's connection to its
// integration: the entries picked added to its scope (each one checked;
// nothing saved is taken away), and the sign-in's tokens sealed, recorded
// as set by the person with the account they read with. It isn't routed:
// only docsSignInSave calls it, through the workspace's integrations API.
func putSignedIn(s *Server) func(w http.ResponseWriter, r *http.Request, c integrationCall) {
	return func(w http.ResponseWriter, r *http.Request, c integrationCall) { saveSignedIn(s, w, r, c) }
}

func saveSignedIn(s *Server, w http.ResponseWriter, r *http.Request, c integrationCall) {
	var body signedInBody
	if !readBody(w, r, &body) {
		return
	}
	si := c.spec.SignIn
	tok, ok := integration.DecodeSignedIn(body.Tokens)
	if si == nil || !ok || len(body.Entries) == 0 {
		writeErr(w, http.StatusUnprocessableEntity, "Nothing to save.")
		return
	}
	ctx := r.Context()
	now := s.Now().UTC()
	old, found, err := c.db.LevelConnection(ctx, c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return
	}
	// More to read widens it: for one in use, as any change of it does,
	// that needs a code host role (docs/design/access).
	if found && (old.InUse() || old.RevokedAt != nil) && !c.may(w, access.ChangeConnection) {
		return
	}
	scope := map[string]string{}
	if found {
		maps.Copy(scope, old.Scope)
	}
	scope[si.ScopeKey] = docsignin.Merge(scope[si.ScopeKey], body.Entries)
	if scope, err = c.spec.CheckScope(scope); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if found && len(waysClash(c.spec, old, []string{si.Secret})) > 0 && !body.Replace {
		writeWayAsk(w, c.spec, old)
		return
	}
	conn := old
	if !found {
		conn = store.Connection{ID: newConnectionID(), Level: c.levelKind(), LevelID: c.levelID, Integration: c.spec.Name, Repo: c.repo,
			Options: map[string]string{}, Audience: store.ConnectionAudienceAdmins, AddedBy: c.who, AddedByID: c.whoID, At: now}
	}
	conn.Scope, conn.ChangedBy, conn.Changed = scope, c.who, now
	kept := map[string]string{}
	set := map[string]store.SecretSet{}
	if found {
		got, err := openSecrets(ctx, c.sealer, old)
		switch {
		case err == nil:
			kept = got
			maps.Copy(set, old.SecretsSet)
		case !errors.Is(err, secret.ErrCantOpen):
			s.dbProblem(w, c, "open secrets", err)
			return
		}
	}
	for _, k := range waysClash(c.spec, old, []string{si.Secret}) {
		delete(kept, k)
		delete(set, k)
	}
	sealed, fresh, err := sealSecrets(ctx, c, conn.ID, map[string]string{si.Secret: tok.Encode()}, kept, now)
	if err != nil {
		s.dbProblem(w, c, "seal", err)
		return
	}
	// ByID says whose account it reads with (#1366): it stops when they
	// have no role left in the workspace.
	set[si.Secret] = store.SecretSet{At: fresh[si.Secret].At, By: docsignin.SignedBy(c.who, strings.TrimSpace(body.Account)), ByID: c.whoID}
	if !found {
		conn.SealedSecret, conn.SecretsSet = sealed, set
		if err := c.db.AddConnection(ctx, conn); err != nil {
			connectionAddProblem(s, w, c, err)
			return
		}
		s.integrationEvent(c, eventIntegrationAdded, "added by signing in; may serve "+servedWords(conn.MayServe))
		writeJSON(w, http.StatusCreated, viewConnection(c.spec, &conn))
		return
	}
	if ok, err := c.db.UpdateConnection(ctx, conn); err != nil || !ok {
		connectionMoved(s, w, c, err)
		return
	}
	if ok, err := c.setSecret(ctx, conn, sealed, set, now); err != nil || !ok {
		connectionMoved(s, w, c, err)
		return
	}
	conn.SealedSecret, conn.SecretsSet = sealed, set
	s.integrationEvent(c, eventIntegrationChanged, "signed in again; more picked to read")
	writeJSON(w, http.StatusOK, viewConnection(c.spec, &conn))
}

// connectionAddProblem answers an AddConnection that failed, as putIntegration does.
func connectionAddProblem(s *Server, w http.ResponseWriter, c integrationCall, err error) {
	switch {
	case errors.Is(err, store.ErrConnectionTaken):
		writeErr(w, http.StatusConflict, integrationsMoved)
	case errors.Is(err, store.ErrConnectionsFull):
		writeErr(w, http.StatusUnprocessableEntity, c.place()+" already has the most integrations it can have. Remove one first.")
	default:
		s.dbProblem(w, c, "add", err)
	}
}

// connectionMoved answers a save that found the connection changed
// meanwhile (err nil), or couldn't be made.
func connectionMoved(s *Server, w http.ResponseWriter, c integrationCall, err error) {
	if err != nil {
		s.dbProblem(w, c, "update", err)
		return
	}
	writeErr(w, http.StatusConflict, integrationsMoved)
}

// typedSecrets is spec without the secrets a sign-in keeps
// (SecretSpec.SignedIn): those a page may show a field or a line for.
func typedSecrets(spec integration.Spec) integration.Spec {
	out := spec
	out.Secrets = nil
	for _, sec := range spec.Secrets {
		if !sec.SignedIn {
			out.Secrets = append(out.Secrets, sec)
		}
	}
	return out
}

// setKeys are the secrets conn has saved.
func setKeys(conn *store.Connection) []string {
	if conn == nil || conn.SealedSecret == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(conn.SecretsSet))
}

// waysClash lists the secrets conn keeps that belong to another way of
// connecting than fresh (integration.Spec.WaysClash), which saving fresh
// would replace.
func waysClash(spec integration.Spec, conn store.Connection, fresh []string) []string {
	return spec.WaysClash(setKeys(&conn), fresh)
}

// connectionWay is the way c was connected with, "" when the integration
// has only one.
func connectionWay(spec integration.Spec, c *store.Connection) string {
	return spec.WayOf(setKeys(c))
}

// writeWayAsk answers a save that would replace the other way of connecting:
// nothing is changed, and sending it again with "replace": true says yes.
func writeWayAsk(w http.ResponseWriter, spec integration.Spec, conn store.Connection) {
	writeErr(w, http.StatusConflict, spec.WayAsk(connectionWay(spec, &conn)))
}
