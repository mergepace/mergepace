package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

// saveReferences makes the repository's saved references (store.DB's
// agent_references) the ones its settings row c now lists, right after the
// row is written: a new one is read soon (the reader is woken), a removed
// one goes with its text. A failure is logged, and the next save of the
// repository's settings tries again; the cap's refusal says what to do.
func (p *persister) saveReferences(ctx context.Context, db *store.DB, c settings.Change) {
	var refs []agentrules.Reference
	if c.Saved {
		refs = c.Settings.AgentReferences
	}
	changed, err := db.SaveReferences(ctx, store.RefLevelRepository, c.Key, refs, p.now())
	var full store.ErrReferencesFull
	switch {
	case errors.As(err, &full):
		p.log.Warn("references not added: "+err.Error(), "repo", c.Key)
	case err != nil:
		p.log.Warn("database: couldn't save the repository's references; they are saved with its next settings change", "repo", c.Key, "err", err)
	case changed && p.refs != nil:
		p.refs.kick()
	}
}

// Reading references (#4540; docs/design/projects, "References: documents
// the rules point to").
const (
	// referenceLookEvery is how often the reader looks for references due
	// to be read. It is a backstop, not the pace: each reference says
	// itself when it is next read (once a day at a time set by its ID, so
	// reads are spread over the day; never on a timer for a source that
	// says when it changes), and a save that adds one wakes the reader at
	// once.
	referenceLookEvery = 10 * time.Minute
	// referenceLookMost is the most references one look reads; the rest
	// are read on the next.
	referenceLookMost = 20
	// referenceReadTime is the most one read may take.
	referenceReadTime = time.Minute
)

// referenceReader reads the references that are due, on every server copy:
// each read runs under its reference's advisory lock (store.DB's
// ReadReference), so two copies never read one at once, and what it read
// is saved, so a restart reads nothing again. It also saves the server's
// own references (server: agent_references in .mergepace.yml) once the
// database is open.
type referenceReader struct {
	conn   func() *store.DB
	server []agentrules.Reference
	log    *slog.Logger
	now    func() time.Time
	kicks  chan struct{}
	// soon is how long after a full batch the next look comes (random, so
	// copies spread out); tests set it.
	soon func() time.Duration
	// serverSaved: the server's references were saved on this run.
	serverSaved bool
	// git reads git references through the code host, by each
	// repository's saved ID (main sets it; nil: they aren't read, and say
	// so, as without a code host). gitHost is that code host's name.
	git     *sources.Git
	gitHost string
	// docs reads the pages of sources that read only through a
	// workspace's connection (docconnect, #1015); nil: they aren't read,
	// and say so.
	docs *docconnect.Reader
}

// newReferenceReader reads through conn, with the server's references.
func newReferenceReader(conn func() *store.DB, server []agentrules.Reference, log *slog.Logger) *referenceReader {
	return &referenceReader{conn: conn, server: server, log: log, now: time.Now, kicks: make(chan struct{}, 1),
		soon: func() time.Duration { return rand.N(20*time.Second) + 5*time.Second }}
}

// readGitThrough has rr read git references through host (the code host's
// reader, which also names repositories by ID) on the code host named
// hostName. A nil host leaves them unread.
func (rr *referenceReader) readGitThrough(host sources.GitReader, hostName string) {
	if host == nil {
		return
	}
	rr.git, rr.gitHost = &sources.Git{Reader: host}, strings.ToLower(hostName)
}

// readDocsThrough has rr read the pages of sources that read through a
// workspace's connection (docconnect.Reader): connections in the database
// conn gives, their secrets opened with sealer, through client, each call
// logged in the connection's read and write log. A repository's own page
// is read only once its code host says the repository is private now
// (readGitThrough's reader; without one it isn't read).
func (rr *referenceReader) readDocsThrough(sealer *secret.Sealer, client *integration.Client) {
	if sealer == nil {
		return
	}
	rr.docs = &docconnect.Reader{
		Store: dbConnections{rr.conn},
		Open: func(ctx context.Context, c store.Connection) (map[string]string, error) {
			return docconnect.OpenSecrets(ctx, sealer, c)
		},
		Client: client,
		Now:    func() time.Time { return rr.now() },
		Log: func(c store.Connection, org, forRepo string) func(context.Context, integration.Use) {
			db := rr.conn()
			if db == nil {
				return nil
			}
			return docconnect.Uses{Store: db, Warn: func(msg string, err error) { rr.log.Warn(msg, "integration", c.Integration, "err", err) }}.
				Log(c, org, forRepo, "", true)
		},
	}
	rr.docs.RepoNow = rr.repoNow
}

// stopWhenSignerLeaves has rr check, before each read through a
// connection made by signing in, that the person who signed in still has
// a role in the workspace (docconnect.Reader's Leaver, #1366). Nothing
// changes without a reader of connections or without l.
func (rr *referenceReader) stopWhenSignerLeaves(l *docconnect.Leaver) {
	if rr == nil || rr.docs == nil || l == nil {
		return
	}
	rr.docs.Leaver = l
}

// repoNow is a repository's owner and visibility, read now from the code
// host readGitThrough set (an error without one: then nothing read
// through a connection is sent to it).
func (rr *referenceReader) repoNow(ctx context.Context, repo string) (docconnect.Repo, error) {
	var repos sources.GitRepos
	if rr.git != nil {
		repos, _ = rr.git.Reader.(sources.GitRepos)
	}
	if repos == nil {
		return docconnect.Repo{}, errors.New("no code host to ask")
	}
	owner, name, _ := strings.Cut(repo, "/")
	got, err := repos.RepoNamed(ctx, owner, name)
	if err != nil {
		return docconnect.Repo{}, err
	}
	return docconnect.Repo{Host: rr.gitHost, OwnerID: got.OwnerID, Public: got.Public}, nil
}

// dbConnections reads connections from the database conn gives.
type dbConnections struct{ conn func() *store.DB }

func (d dbConnections) LevelConnection(ctx context.Context, level, levelID, integ string) (store.Connection, bool, error) {
	db := d.conn()
	if db == nil {
		return store.Connection{}, false, web.ErrNoDatabase
	}
	return db.LevelConnection(ctx, level, levelID, integ)
}

// kick asks for a look soon. It never blocks.
func (rr *referenceReader) kick() {
	select {
	case rr.kicks <- struct{}{}:
	default:
	}
}

// run looks for due references every referenceLookEvery, first a random
// while after the start (so copies starting together don't look at once),
// and whenever kicked, until ctx ends.
func (rr *referenceReader) run(ctx context.Context) {
	t := time.NewTimer(rand.N(time.Minute) + time.Second)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			rr.look(ctx)
			t.Reset(referenceLookEvery)
		case <-rr.kicks:
			rr.look(ctx)
		case <-ctx.Done():
			return
		}
	}
}

// look saves the server's references if not done yet, then reads the
// references due now.
func (rr *referenceReader) look(ctx context.Context) {
	db := rr.conn()
	if db == nil {
		return
	}
	now := rr.now()
	if !rr.serverSaved {
		_, err := db.SaveReferences(ctx, store.RefLevelServer, "", rr.server, now)
		var full store.ErrReferencesFull
		switch {
		case errors.As(err, &full):
			rr.log.Warn("references in .mergepace.yml not added: " + err.Error())
			rr.serverSaved = true
		case err != nil:
			rr.log.Warn("database: couldn't save the references in .mergepace.yml; trying again later", "err", err)
		default:
			rr.serverSaved = true
		}
	}
	// Receipts are kept as long as claims are; older ones go here, a
	// handful of rows on each look.
	if _, err := db.DeleteOldReferenceReceipts(ctx, now.Add(-store.ReferenceReadsKeep)); err != nil {
		rr.log.Warn("database: couldn't delete old reads of references; trying again later", "err", err)
	}
	due, err := db.DueReferences(ctx, now, referenceLookMost)
	if err != nil {
		rr.log.Warn("database: couldn't list the references to read; trying again later", "err", err)
		return
	}
	for _, id := range due {
		if ctx.Err() != nil {
			return
		}
		r, read, err := db.ReadReference(ctx, id, rr.readReference, store.MovedByPush, referenceNext(rr.now()), rr.now(), false)
		if err != nil {
			rr.log.Warn("database: couldn't save a reference's read; it is read again later", "reference", id, "err", err)
			continue
		}
		if read && r.Problem != "" {
			rr.log.Info("reference not read", "reference", id, "level", r.Level, "repo", r.Repo, "problem", r.Problem)
		}
	}
	// A full batch means more may be waiting: look again soon, spread out
	// (not at once), rather than after the timer.
	if len(due) >= referenceLookMost {
		rr.kickSoon()
	}
}

// again reads one saved reference now, due or not: a person asked.
func (rr *referenceReader) again(ctx context.Context, id int64) (store.StoredReference, bool, error) {
	if rr == nil || rr.conn() == nil {
		return store.StoredReference{}, false, errors.New("the database isn't connected")
	}
	return rr.conn().ReadReference(ctx, id, rr.readReference, store.MovedByPush, referenceNext(rr.now()), rr.now(), true)
}

// kickSoon kicks after a random few seconds, so a backlog drains without a
// burst and copies don't look together. It never blocks.
func (rr *referenceReader) kickSoon() {
	time.AfterFunc(rr.soon(), rr.kick)
}

// readReference reads r from its doc source, with the limits every source
// shares (sources.Fetch, sources.CutText). A source no longer known says so
// in plain words. A git reference is read through the code host by its
// repository's saved ID (the first read finds it by the address's name and
// returns it, to be saved), so a renamed repository is still read and one
// that took its old name never is. Its owner is checked on every read,
// before any file is read (docs/design/projects, "Who may read what"): a
// repository whose owner ID isn't the one its first read saved (moved to
// another organization), or whose owner can't be told (the lookup fails,
// no code host, another code host), stops the reference (Read.Stop):
// nothing is kept and its pin isn't served until a later read passes. A
// pin moves on its own only to the commit a push to a branch with required
// reviews put there (store.MovedByPush, #4543); every other new version is
// held for a person to accept.
//
// A skill (docs/design/projects, "Skills: references agents follow") is
// read as a folder (sources.GitWant.Skill): its files kept whole, not cut,
// within the skill limits. Its first read may find a public repository of
// another organization than the level's (at the server level, which has
// no organization, any public repository), saved as Target.Foreign: its new
// versions are always held (store.MovedByPush), and once it isn't public
// it is stopped ("Can't send <skill>: it's private now"), never falling
// back to the pin.
func (rr *referenceReader) readReference(ctx context.Context, r store.StoredReference) (agentrules.Read, store.ReferenceTarget) {
	src, ok := sources.Default.Lookup(r.Source)
	if !ok {
		return agentrules.Read{Err: fmt.Errorf("Mergepace doesn't read documents from %q any more. Remove this reference, or add the document from another place.", r.Source)}, store.ReferenceTarget{}
	}
	ctx, cancel := context.WithTimeout(ctx, referenceReadTime)
	defer cancel()
	if r.IsSkill() && src.Name() != "git" {
		return agentrules.Read{Err: errors.New("a skill is a folder in a repository (git). Remove it, and add the skill again from a repository.")}, store.ReferenceTarget{}
	}
	if th, ok := sources.ThroughOf(src); ok {
		// Read through the workspace's connection, checked on every read:
		// a page that may not be sent now is stopped, never served old.
		if rr.docs == nil {
			return agentrules.Read{Err: fmt.Errorf("This server can't read %s pages yet: it has no database or no MERGEPACE_TOKEN_KEY. Whoever runs it can set them.", th.Spec().Title), Stop: true}, store.ReferenceTarget{}
		}
		got := rr.docs.Read(ctx, th, r.Level, r.Repo, r.Address)
		return agentrules.Read{Title: got.Doc.Title, Version: got.Doc.Version, Text: got.Doc.Text, Err: got.Err, Stop: got.Stop}, store.ReferenceTarget{}
	}
	if src.Name() != "git" {
		doc, err := sources.Fetch(ctx, src, r.Address)
		return agentrules.Read{Title: doc.Title, Version: doc.Version, Text: doc.Text, Err: err}, store.ReferenceTarget{}
	}
	if rr.git == nil {
		// No code host to ask who owns the repository: send nothing.
		return agentrules.Read{Err: errors.New("Mergepace isn't connected to a code host, so it can't check which organization the repository belongs to. Connect one; the reference is read again at its next time."), Stop: true}, store.ReferenceTarget{}
	}
	if r.Target.Known() && r.Target.Host != rr.gitHost {
		// Saved for a repository on another code host: never read one
		// with the same ID here.
		return agentrules.Read{Err: fmt.Errorf("it was added for a repository on %s, which this server no longer reads. Remove it, and add the document again.", r.Target.Host), Stop: true}, store.ReferenceTarget{}
	}
	if err := src.Check(r.Address); err != nil {
		return agentrules.Read{Err: err}, store.ReferenceTarget{}
	}
	// A first read at a level with an organization reads only that
	// organization's repository: one transferred away since it was added
	// (GitHub follows the move) is refused, and nothing is saved as the
	// organization the rule allows. The server level may name any. Every
	// later read reads by the saved ID and refuses another owner ID.
	want := sources.GitWant{ID: r.Target.RepoID, OwnerID: r.Target.OwnerID, Org: r.Org, Foreign: r.Target.Foreign}
	if r.IsSkill() {
		want.Skill = r.Name
	}
	doc, repo, err := rr.git.ReadByID(ctx, r.Address, want)
	var target store.ReferenceTarget
	if repo.ID != "" && repo.OwnerID != "" {
		// Another organization's (a public skill's): at a level with an
		// organization, a repository of another owner. The server level
		// has no organization whose reviews could decide for it, so every
		// public skill it names counts as another organization's: held on
		// every new version, and stopped once it isn't public (fail closed).
		foreign := r.Org != "" && !strings.EqualFold(repo.Owner, r.Org)
		if r.Org == "" && r.IsSkill() && repo.Public {
			foreign = true
		}
		target = store.ReferenceTarget{Host: rr.gitHost, RepoID: repo.ID, OwnerID: repo.OwnerID, Public: repo.Public, Foreign: foreign}
	}
	if err != nil {
		var refused *sources.GitRefusal
		return agentrules.Read{Err: err, Stop: errors.As(err, &refused)}, target
	}
	if !r.IsSkill() {
		// A skill's files are kept whole, within the skill limits.
		doc.Text = sources.CutText(doc.Text)
	}
	if doc.Version == "" {
		doc.Version = sources.VersionOf(doc.Text)
	}
	return agentrules.Read{Version: doc.Version, Text: doc.Text}, target
}

// launcherDB finds the git references a push is about and asks for their
// read (web.ReferencePushStore, #4543): without it, the webhook's type
// assertion fails and a push moves no pin.
var _ web.ReferencePushStore = launcherDB{}

func (l launcherDB) ReferencesTo(ctx context.Context, host, repoID string) ([]store.StoredReference, error) {
	db := l.conn.Load()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.ReferencesTo(ctx, host, repoID)
}

// NoteReferencePush saves the push on the references and wakes this
// copy's reader, so they are read now rather than at its next look; any
// other copy reads them at its own next look if this one stops first.
func (l launcherDB) NoteReferencePush(ctx context.Context, ids []int64, push store.ReferencePush, now time.Time) error {
	db := l.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	if err := db.NoteReferencePush(ctx, ids, push, now); err != nil {
		return err
	}
	if l.refs != nil {
		l.refs.kick()
	}
	return nil
}

// launcherDB saves what a run received (web.ReferenceReceiptStore, #1226):
// without it, the type assertion fails and no read is saved.
var _ web.ReferenceReceiptStore = launcherDB{}

func (l launcherDB) SaveReferenceReceipt(ctx context.Context, r store.ReferenceReceipt) error {
	db := l.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	return db.SaveReferenceReceipt(ctx, r)
}

// launcherDB keeps the must-read versions a task uses (web.MustReadStore,
// #1227): without it, the type assertion fails and the version pinned now
// is listed and served.
var _ web.MustReadStore = launcherDB{}

func (l launcherDB) KeepReferenceVersions(ctx context.Context, repo, usedBy string, uses []store.VersionUse, now time.Time) ([]store.VersionMove, error) {
	db := l.conn.Load()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.KeepReferenceVersions(ctx, repo, usedBy, uses, now)
}

func (l launcherDB) UsedReferenceVersions(ctx context.Context, repo, usedBy string) (map[int64]string, error) {
	db := l.conn.Load()
	if db == nil {
		return nil, web.ErrNoDatabase
	}
	return db.UsedReferenceVersions(ctx, repo, usedBy)
}

func (l launcherDB) ReferenceVersionText(ctx context.Context, id int64, version string) (string, bool, error) {
	db := l.conn.Load()
	if db == nil {
		return "", false, web.ErrNoDatabase
	}
	return db.ReferenceVersionText(ctx, id, version)
}

// launcherDB ends the must-read versions a task kept once its work is
// over (web.ReferenceUseEnder, #1364): without it, the type assertion fails
// and they stay until their reference keeps too many.
var _ web.ReferenceUseEnder = launcherDB{}

func (l launcherDB) NoteReferencePull(ctx context.Context, repo string, pr int, usedBy []string) error {
	return l.pullUses(ctx, repo, pr, usedBy, (*store.DB).NoteReferencePull)
}

func (l launcherDB) EndPullReferenceUses(ctx context.Context, repo string, pr int, usedBy []string) error {
	return l.pullUses(ctx, repo, pr, usedBy, (*store.DB).EndPullReferenceUses)
}

// pullUses is f, a pull request's change to the uses of kept versions, on
// the database.
func (l launcherDB) pullUses(ctx context.Context, repo string, pr int, usedBy []string,
	f func(*store.DB, context.Context, string, int, []string) error) error {
	return l.withDB(func(db *store.DB) error { return f(db, ctx, repo, pr, usedBy) })
}

func (l launcherDB) EndTaskReferenceUses(ctx context.Context, repo, usedBy string) error {
	return l.withDB(func(db *store.DB) error { return db.EndTaskReferenceUses(ctx, repo, usedBy) })
}

// withDB is f on the database, or web.ErrNoDatabase while there is none.
func (l launcherDB) withDB(f func(*store.DB) error) error {
	db := l.conn.Load()
	if db == nil {
		return web.ErrNoDatabase
	}
	return f(db)
}

// gitDocs is the GitHub client as the git doc source's reader: branches,
// trees and files, and repositories by their ID (sources.GitRepos). Its
// calls count as "references" in Report › GitHub calls.
type gitDocs struct{ gh *github.Client }

var (
	_ sources.GitReader = gitDocs{}
	_ sources.GitRepos  = gitDocs{}
)

// gitDocsCaller names the reference reads in the GitHub calls report.
func gitDocsCaller(ctx context.Context) context.Context {
	return integration.WithPriority(integration.WithCaller(ctx, "references"), integration.Background)
}

func (g gitDocs) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	r, err := g.gh.GetRepo(gitDocsCaller(ctx), owner, name)
	return r.DefaultBranch, err
}

func (g gitDocs) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	return g.gh.BranchHead(gitDocsCaller(ctx), owner, name, branch)
}

func (g gitDocs) TreePaths(ctx context.Context, owner, name, commit string) ([]string, bool, error) {
	return g.gh.TreePaths(gitDocsCaller(ctx), owner, name, commit)
}

func (g gitDocs) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	return g.gh.ReadFile(gitDocsCaller(ctx), owner, name, ref, path)
}

func (g gitDocs) RepoNamed(ctx context.Context, owner, name string) (sources.GitRepo, error) {
	r, err := g.gh.GetRepo(gitDocsCaller(ctx), owner, name)
	if err != nil {
		return sources.GitRepo{}, err
	}
	return gitRepoOf(r)
}

func (g gitDocs) RepoWithID(ctx context.Context, id string) (sources.GitRepo, error) {
	r, err := g.gh.RepoByID(gitDocsCaller(ctx), id)
	if err != nil {
		return sources.GitRepo{}, err
	}
	return gitRepoOf(r)
}

// gitRepoOf is a repository as GitHub answered it, which must carry its
// ID, its owner's ID and its name.
func gitRepoOf(r github.Repo) (sources.GitRepo, error) {
	owner, name, ok := strings.Cut(r.FullName, "/")
	if r.ID <= 0 || r.Owner.ID <= 0 || !ok || owner == "" || name == "" {
		return sources.GitRepo{}, errors.New("GitHub's answer didn't say which repository it is; try again later")
	}
	return sources.GitRepo{ID: strconv.FormatInt(r.ID, 10), OwnerID: strconv.FormatInt(r.Owner.ID, 10),
		Owner: owner, Name: name, Public: !r.Private, DefaultBranch: r.DefaultBranch}, nil
}

// referenceNext is when a reference read at now is read next
// (agentrules.NextRead, by its source's way of learning of changes).
func referenceNext(now time.Time) func(store.StoredReference, bool) time.Time {
	return func(r store.StoredReference, pinned bool) time.Time {
		changes := sources.ChangesDaily
		if src, ok := sources.Default.Lookup(r.Source); ok {
			changes = src.Changes()
		}
		return agentrules.NextRead(r.ID, changes, pinned, now)
	}
}
