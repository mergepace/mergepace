package docconnect

import (
	"context"
	"fmt"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// Picking pages (docs/design/knowledge/README.md, "The picker"): a person
// who may add a document to a repository's Knowledge, or to the
// workspace's, looks through the titles the workspace's connection may
// read. Whether the person may add there is the caller's check, made
// before List. The titles go to that person only: nothing here keeps or
// logs them (the read and write log keeps which space, page or site a
// call reached, as for every call).

// Pages lists pages through the connections workspaces keep.
type Pages struct {
	Store Store
	// Open opens a connection's sealed secrets (bound to its ID), for the
	// one search. An error never holds a secret.
	Open func(ctx context.Context, c store.Connection) (map[string]string, error)
	// Client makes the source's calls; nil keeps the source's own.
	Client *integration.Client
	// Guard, when set, is the scope check of the calls made with conn for
	// forRepo ("" for the workspace's own Rules), with its log. nil: the
	// connection's scope and repositories, not logged.
	Guard func(conn store.Connection, forRepo string) *integration.Guard
}

// Listing is a search's answer: the pages, or why there are none.
type Listing struct {
	Pages []sources.Listed
	// NotConnected is true when the workspace has no connection to the
	// source that can list for this place now (none, one that doesn't
	// serve the repository, or one with no secret): Connect is the way on.
	NotConnected bool
	// Err is why nothing was listed, in plain words that say what to do.
	Err error
}

// Place is where the pages would be added: the workspace (its level ID),
// and the repository ("" for the workspace's own Rules), which must be
// known to be private.
type Place struct {
	Workspace, Repo string
	Private         bool
}

// List lists at most most pages of src the workspace's connection may
// read whose title holds find, for place. It fails closed: a public
// repository (or one not known to be private), a connection that doesn't
// serve the repository, one with no secret and one whose signer left list
// nothing.
func (l *Pages) List(ctx context.Context, src sources.Lister, place Place, find string, most int) Listing {
	title := src.Spec().Title
	here := "this workspace"
	if place.Repo != "" {
		here = place.Repo
	}
	switch {
	case l == nil || l.Store == nil || l.Open == nil || place.Workspace == "":
		return Listing{NotConnected: true, Err: fmt.Errorf("%s isn't connected for %s. A workspace admin can connect it.", title, here)}
	case place.Repo != "" && !place.Private:
		return Listing{Err: fmt.Errorf("%s is public, or Mergepace can't tell it is private, and pages read through a connection never go to a public repository. Paste a link to a page anyone may read instead.", place.Repo)}
	}
	conn, found, err := l.Store.LevelConnection(ctx, Level, place.Workspace, src.Name())
	switch {
	case err != nil:
		return Listing{Err: fmt.Errorf("The connection to %s can't be read just now. Try again in a minute, or paste the page's link.", title)}
	case !found || conn.SealedSecret == nil && !conn.Left() || place.Repo != "" && !conn.Serves(place.Repo):
		return Listing{NotConnected: true, Err: fmt.Errorf("%s isn't connected for %s. A workspace admin can connect it.", title, here)}
	case conn.Left():
		return Listing{Err: LeftError(title)}
	}
	secrets, err := l.Open(ctx, conn)
	if err != nil {
		return Listing{Err: fmt.Errorf("The sign-in to %s can't be used just now. Try again in a minute, or paste the page's link.", title)}
	}
	var g *integration.Guard
	if l.Guard != nil {
		g = l.Guard(conn, place.Repo)
	}
	if g == nil {
		g = &integration.Guard{Spec: src.Spec(), Scope: conn.Scope, Name: title + " for this workspace", MayServe: conn.MayServe, For: place.Repo,
			Test: place.Repo == "", Level: integration.LevelWorkspace}
	}
	lister := src.Through(l.Client, func(context.Context) (integration.Connection, error) {
		return integration.Connection{Options: conn.Options, Scope: conn.Scope, Secrets: secrets}, nil
	})
	as, ok := lister.(sources.Lister)
	if !ok {
		return Listing{Err: fmt.Errorf("Mergepace can't list the pages of %s. Paste the page's link instead.", title)}
	}
	opened := integration.Connection{Options: conn.Options, Scope: conn.Scope, Secrets: secrets}
	pages, err := sources.ListWithin(integration.WithGuard(ctx, g), as, opened, find, most)
	switch {
	case err != nil && integration.IsSignInRefused(err):
		return Listing{Err: RefusedError(title)}
	case err != nil:
		return Listing{Err: fmt.Errorf("Mergepace couldn't list the pages of %s: %s Paste the page's link instead.", title, err.Error())}
	}
	return Listing{Pages: pages}
}
