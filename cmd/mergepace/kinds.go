package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	_ "github.com/mergepace/mergepace/internal/agentrules/sources/jira" // doc sources in their own package, one import each
	"github.com/mergepace/mergepace/internal/apperrors/tools"
	githubqueue "github.com/mergepace/mergepace/internal/codehost/githubhost/mergequeue"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/identity"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/claudecode"
	"github.com/mergepace/mergepace/internal/launcher/startevent"
	"github.com/mergepace/mergepace/internal/launcher/webhook"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergequeue"
	tasksources "github.com/mergepace/mergepace/internal/route/sources"
	_ "github.com/mergepace/mergepace/internal/route/sources/clickup" // task trackers, one import each
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	_ "github.com/mergepace/mergepace/internal/route/sources/gitlab"
	_ "github.com/mergepace/mergepace/internal/route/sources/jira"
	_ "github.com/mergepace/mergepace/internal/route/sources/linear"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// startEvent is the start event kind. serve gives it the code host adapter
// and the repositories' launch.start_event switch before it serves
// (connectStartEvent); until then it starts nothing.
var startEvent = &startevent.Kind{}

// launcherClient makes every launcher kind's calls, so the per-host limit is
// shared and one Health records how each launcher address answers. It is
// built once; the kinds that take a client get this one. Its MaxBody is how
// much of an answer each of them reads (16 KB): a kind's own smaller limit
// applies only when it makes its own client (no Client set).
var launcherClient = &integration.Client{
	Name:    "launcher",
	Title:   "The launcher",
	MaxBody: 16 << 10,
	Health:  &integration.Health{},
}

// The launcher kinds this build can start agents with. Adding a kind is
// one line here; main.go doesn't change.
func init() {
	launcher.Register(&claudecode.Kind{Client: launcherClient})
	launcher.Register(&webhook.Kind{Client: launcherClient})
	launcher.Register(startEvent)
	launcher.Register(labelKind)
	// The integrations a repository connects to with options, a scope
	// and secrets (task sources, notifiers …) register here with
	// integration.RegisterConnectable, one line each.
	integration.RegisterConnectable(&digest.Webhook{Client: notifierClient})
	// The signed webhook any deploy tool calls with a pull request's
	// preview, for Try the app (#1523).
	integration.RegisterConnectable(deploy.Webhook{})
	// The doc sources a workspace connects to: every registered one that
	// reads only through a connection. Adding one is its import above.
	for _, c := range throughConnectables(&sources.Default, docSourceClient) {
		integration.RegisterConnectable(c)
	}
	// The error tools a repository connects to (docs/design/errors): each
	// one the signed webhook's Tools registry lists.
	for _, t := range tools.Tools().All() {
		integration.RegisterConnectable(t)
	}
	// The task trackers a repository connects to: every registered source
	// with something to give. Adding one is its import above.
	for _, k := range connected.Kinds(&tasksources.Default) {
		integration.RegisterConnectable(connected.Connectable(k))
	}
	// The identity providers people can sign in with (docs/design/access,
	// "Identity providers"), one line each. Not offered on any page yet.
	identity.Register(&oidc.Kind{Client: identityClient})
}

// throughConnectables are the doc sources in reg that read only through a
// connection (sources.Through), each as the integration a workspace
// connects to and tests, making its calls with client.
func throughConnectables(reg *integration.Registry[sources.DocSource], client *integration.Client) []integration.Connectable {
	var out []integration.Connectable
	for _, src := range reg.All() {
		th, ok := sources.ThroughOf(src)
		if !ok {
			continue
		}
		if c, ok := th.Through(client, nil).(integration.Connectable); ok {
			out = append(out, c)
		}
	}
	return out
}

// trackerSources are the connected task trackers of every repository.
func trackerSources(app *web.Server) *connected.Set {
	return connected.New(connected.Kinds(&tasksources.Default), web.TrackerConnections(app), app.Log, app.Now)
}

// identityClient makes the identity providers' calls (discovery, keys,
// the code exchange), with its own per-host limit and Health.
var identityClient = &integration.Client{
	Name:   oidc.Name,
	Title:  "Your company's sign-in",
	Health: &integration.Health{},
}

// docSourceMaxBody is the most bytes of a doc source's answer read: a
// Word file up to 8 MB.
const docSourceMaxBody = 8 << 20

// docSourceClient makes the doc sources' calls that connections test (and
// later read with), with its own per-host limit and Health.
var docSourceClient = &integration.Client{
	Name:  "docsources",
	Title: "The doc sources' addresses",
	// A Word file is read whole, so answers up to 8 MB are kept.
	MaxBody: docSourceMaxBody,
	Health:  &integration.Health{},
}

// notifierClient makes the notifiers' calls (the daily digest's), with
// its own per-host limit and Health. Answers are read up to 4 KB and
// never kept.
var notifierClient = &integration.Client{
	Name:    digest.Name,
	Title:   "The digest's address",
	MaxBody: 4 << 10,
	Health:  &integration.Health{},
}

// The server keeps connections (#346) in the database, through the
// launcher store, so the integrations API finds them there.
var _ web.ConnectionStore = launcherDB{}

func (l launcherDB) LevelConnection(ctx context.Context, level, levelID, integ string) (store.Connection, bool, error) {
	db, err := l.db()
	if err != nil {
		return store.Connection{}, false, err
	}
	return db.LevelConnection(ctx, level, levelID, integ)
}

func (l launcherDB) LevelConnections(ctx context.Context, level, levelID string) ([]store.Connection, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.LevelConnections(ctx, level, levelID)
}

// launcherDB finds the workspace connections that serve a repository
// (#1015), for the list of documents on its Rules.
var _ docconnect.Serving = launcherDB{}

func (l launcherDB) ServingConnections(ctx context.Context, level, integ, repo string) ([]store.Connection, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.ServingConnections(ctx, level, integ, repo)
}

func (l launcherDB) AddConnection(ctx context.Context, c store.Connection) error {
	db, err := l.db()
	if err != nil {
		return err
	}
	return db.AddConnection(ctx, c)
}

func (l launcherDB) UpdateConnection(ctx context.Context, c store.Connection) (bool, error) {
	db, err := l.db()
	if err != nil {
		return false, err
	}
	return db.UpdateConnection(ctx, c)
}

func (l launcherDB) SetConnectionSecret(ctx context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time) (bool, error) {
	db, err := l.db()
	if err != nil {
		return false, err
	}
	return db.SetConnectionSecret(ctx, id, before, sealed, set, by, at)
}

// launcherDB stops a document connection whose signer left its workspace
// (#1366): the grants it reads and the write that stops it.
var (
	_ docconnect.GrantStore = launcherDB{}
	_ docconnect.LeftStore  = launcherDB{}
)

func (l launcherDB) CodeHostGrants(ctx context.Context, key, host string, userID int64) (account bool, groups store.GroupRole, err error) {
	db, err := l.db()
	if err != nil {
		return false, store.GroupsUnknown, err
	}
	return db.CodeHostGrants(ctx, key, host, userID)
}

func (l launcherDB) MarkSignerLeft(ctx context.Context, id string, before []byte, login string, at time.Time) (bool, error) {
	db, err := l.db()
	if err != nil {
		return false, err
	}
	return db.MarkSignerLeft(ctx, id, before, login, at)
}

// launcherDB keeps connections' use too (#980): revokes, calls that
// worked, and the read and write log.
var _ web.ConnectionUseStore = launcherDB{}

func (l launcherDB) SetConnectionSecretWhile(ctx context.Context, id string, before, sealed []byte, set map[string]store.SecretSet, by string, at time.Time, inUse bool, revokedAt *time.Time) (bool, error) {
	db, err := l.db()
	if err != nil {
		return false, err
	}
	return db.SetConnectionSecretWhile(ctx, id, before, sealed, set, by, at, inUse, revokedAt)
}

func (l launcherDB) RevokeConnectionSecret(ctx context.Context, id string, before []byte, by string, at time.Time) (store.Connection, bool, error) {
	db, err := l.db()
	if err != nil {
		return store.Connection{}, false, err
	}
	return db.RevokeConnectionSecret(ctx, id, before, by, at)
}

func (l launcherDB) MarkConnectionUsed(ctx context.Context, id, caller string, at time.Time) error {
	db, err := l.db()
	if err != nil {
		return err
	}
	return db.MarkConnectionUsed(ctx, id, caller, at)
}

func (l launcherDB) AddConnectionUse(ctx context.Context, u store.ConnectionUse) error {
	db, err := l.db()
	if err != nil {
		return err
	}
	return db.AddConnectionUse(ctx, u)
}

func (l launcherDB) DeleteConnection(ctx context.Context, level, levelID, integ string, onlyUnused bool) (store.Connection, bool, error) {
	db, err := l.db()
	if err != nil {
		return store.Connection{}, false, err
	}
	return db.DeleteConnection(ctx, level, levelID, integ, onlyUnused)
}

// connectStartEvent gives the start event kind its code host and the
// switch each repository turns it on with. Call it once, before serving.
func connectStartEvent(host startevent.Host, enabled func(ctx context.Context, repo string) bool) {
	startEvent.Host, startEvent.Enabled = host, enabled
}

// registerMergeQueues puts the merge queues this build has into the
// server's registry (mergequeue.Queues), which the Setup page reads. The
// GitHub one adds pull requests through host (the GitHub client). Call it
// once, before serving; a second call (tests) changes nothing, where
// Register itself would panic. No call to GitHub is made here.
func registerMergeQueues(host githubqueue.Enqueuer) {
	if _, ok := mergequeue.Queues().Lookup(githubqueue.GitHubName); ok {
		return
	}
	mergequeue.Queues().Register(&githubqueue.GitHub{Host: host, Record: &integration.Health{}})
}

// The references screen's part of the database (web.ReferenceStore), and
// the saves of an organization's or a project's references
// (web.ReferenceSaver).
var (
	_ web.ReferenceStore = launcherDB{}
	_ web.ReferenceSaver = launcherDB{}
)

// SaveReferences saves a level's references (store.DB.SaveReferences) and,
// when that added or removed one, wakes this copy's reader, so a new one is
// read now rather than at its next look.
func (l launcherDB) SaveReferences(ctx context.Context, level, at string, refs []agentrules.Reference, now time.Time) (bool, error) {
	db, err := l.db()
	if err != nil {
		return false, err
	}
	changed, err := db.SaveReferences(ctx, level, at, refs, now)
	if changed && err == nil && l.refs != nil {
		l.refs.kick()
	}
	return changed, err
}

func (l launcherDB) References(ctx context.Context, level, repo string) ([]store.StoredReference, error) {
	db, err := l.db()
	if err != nil {
		return nil, err
	}
	return db.References(ctx, level, repo)
}

func (l launcherDB) ReferencesHeld(ctx context.Context, level, repo string) (int64, string, error) {
	db, err := l.db()
	if err != nil {
		return 0, "", err
	}
	return db.ReferencesHeld(ctx, level, repo)
}

func (l launcherDB) AcceptReference(ctx context.Context, id int64, heldPin string, by store.Who, level levels.Ref) (store.StoredReference, bool, error) {
	db, err := l.db()
	if err != nil {
		return store.StoredReference{}, false, err
	}
	return db.AcceptReference(ctx, id, heldPin, by, level)
}
