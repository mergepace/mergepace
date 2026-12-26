// Package docconnect joins the doc sources that read only through a
// connection (sources.Through: Confluence today; Google Docs, Notion and
// SharePoint can use the same reader later) to the connections workspaces
// keep (#1015; docs/design/access, "Connections"; docs/design/projects,
// "Who may read what").
//
// A workspace admin connects a source once for the workspace, at the level
// ID its settings use (store.OrgKey of its code account), with the scope it
// may read (Confluence's spaces) and the repositories it may serve. Then:
//
//   - Reader reads a page listed on the workspace's Rules, or on the Rules
//     of a repository the connection may serve, through that connection.
//     Any other level is refused, and so is a repository that isn't
//     chosen, is in another workspace, or is public (or can't be told).
//   - Gate says, on every serve, whether what was read may go to a
//     repository now: the connection is still there with its secret, may
//     serve that repository, and its scope still holds the page. When it
//     doesn't, nothing is served: never the old text.
//   - CheckMayServe checks the repositories an admin picks.
//   - Offered says whether a source counts as connected for a workspace or
//     a repository, for the list of documents to add.
//
// Nothing here names a source: each one's Spec and Within say what it
// reads.
package docconnect

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Level is the level workspace connections are kept at: the workspace's,
// as its settings are (levels.Org, with the level ID store.OrgKey).
const Level = string(levels.Org)

// Store reads connections (*store.DB is one).
type Store interface {
	LevelConnection(ctx context.Context, level, levelID, integ string) (store.Connection, bool, error)
}

var _ Store = (*store.DB)(nil)

// WorkspaceOf is the workspace level ID of a reference listed on a
// workspace's Rules: the key in where store.RefAt saved it
// ("acme/host.example:5" is "host.example:5"). ok is false at any other level.
func WorkspaceOf(level, at string) (string, bool) {
	if level != store.RefLevelOrganization {
		return "", false
	}
	_, key, ok := strings.Cut(at, "/")
	key = strings.TrimSpace(key)
	return key, ok && key != ""
}

// Repo is what the code host says of a repository now: its code host, its
// owner's stable ID there and whether it is public.
type Repo struct {
	Host, OwnerID string
	Public        bool
}

// Workspace is the level ID of the workspace r belongs to.
func (r Repo) Workspace() string {
	if r.Host == "" || r.OwnerID == "" {
		return ""
	}
	return store.OrgKey(r.Host, r.OwnerID)
}

// Read is the outcome of one read: the document, or why not. Stop is a
// read that found the page may not be sent at all now (agentrules.Read's
// Stop): nothing old is served either. Refused is a read the source
// answered by refusing the connection's sign-in (a token that ran out):
// not a stop, so the text read before is still served (marked, see
// Gate.ReadOn), and the connection is marked refused by its log
// (Uses.Log).
type Read struct {
	Doc     sources.Doc
	Err     error
	Stop    bool
	Refused bool
}

func stop(err error) Read { return Read{Err: err, Stop: true} }

// ErrTryLater is what opening a connection's secrets answers when its
// sign-in couldn't be renewed for a reason that isn't a refusal (the
// service is down, or the new tokens couldn't be kept just now). The secret
// itself is fine. It holds no token and none of the service's answer.
var ErrTryLater = errors.New("the sign-in couldn't be renewed just now")

// openFailed is a read's reason when the connection's secrets weren't
// opened: only a secret that really can't be opened asks for it to be set
// again.
func openFailed(title string, err error) Read {
	if errors.Is(err, secret.ErrCantOpen) {
		return failed(fmt.Sprintf("The saved secret of %s for this workspace can't be opened. A workspace admin can set it again.", title))
	}
	return failed(fmt.Sprintf("The sign-in to %s for this workspace couldn't be renewed just now. Nothing needs setting again: it is tried again at the next read.", title))
}
func failed(msg string) Read { return Read{Err: errors.New(msg)} }

// Reader reads references through workspace connections. It is used by
// one reader at a time per reference (the store's lock on each read), so
// it keeps nothing between reads.
type Reader struct {
	Store Store
	// Open opens a connection's sealed secrets (bound to its ID). An error
	// never holds a secret.
	Open func(ctx context.Context, c store.Connection) (map[string]string, error)
	// RepoNow reads a repository from the code host now. nil: a page on a
	// repository's Rules isn't read (whether it is public can't be told).
	RepoNow func(ctx context.Context, repo string) (Repo, error)
	// Client makes the source's calls; nil keeps the source's own. Either
	// way the shared client refuses private addresses on every call.
	Client *integration.Client
	// Log, when set, is the guard's log for each read of conn, a
	// connection of org (the workspace's code account), for forRepo (""
	// for the workspace's Rules): Uses.Log.
	Log func(conn store.Connection, org, forRepo string) func(context.Context, integration.Use)
	// Now is the guard's clock; time.Now when nil.
	Now func() time.Time
	// Leaver, when set, checks before each read of a connection made by
	// signing in that its signer still has a role in the workspace
	// (#1366): one who left stops it, and one that can't be told now
	// reads nothing new. nil: not checked.
	Leaver *Leaver
}

// Read reads address from src for the reference listed at level and at
// (store.StoredReference's Level and Repo).
func (rd *Reader) Read(ctx context.Context, src sources.Through, level, at, address string) Read {
	title := src.Spec().Title
	if err := src.Check(address); err != nil {
		return Read{Err: err}
	}
	workspace, forRepo, r := rd.place(ctx, title, level, at)
	if r != nil {
		return *r
	}
	conn, found, err := rd.Store.LevelConnection(ctx, Level, workspace, src.Name())
	switch {
	case err != nil:
		return failed("The connection can't be read just now. The page is read again later.")
	case !found:
		return stop(fmt.Errorf("%s isn't connected for this workspace. A workspace admin can connect it.", title))
	case forRepo != "" && !conn.Serves(forRepo):
		return stop(fmt.Errorf("%s for this workspace doesn't serve %s. A workspace admin can add it to the connection's repositories.", title, forRepo))
	case conn.Left():
		// Not a stop: the text read before is still served, marked.
		return Read{Err: LeftError(title), Refused: true}
	case conn.SealedSecret == nil:
		return stop(fmt.Errorf("%s for this workspace has no secret: it was revoked or never set. A workspace admin can set it again.", title))
	}
	opts := integration.Connection{Options: conn.Options, Scope: conn.Scope}
	if err := src.Within(opts, address); err != nil {
		return stop(err)
	}
	org, _, _ := strings.Cut(at, "/")
	org = strings.ToLower(strings.TrimSpace(org))
	if rd.Leaver != nil {
		switch left, err := rd.Leaver.Check(ctx, src.Spec(), conn, org, false); {
		case err != nil:
			return cantCheck(title)
		case left:
			return Read{Err: LeftError(title), Refused: true}
		}
	}
	secrets, err := rd.Open(ctx, conn)
	if err != nil {
		return openFailed(title, err)
	}
	opened := integration.Connection{Options: conn.Options, Scope: conn.Scope, Secrets: secrets}
	g := &integration.Guard{Spec: src.Spec(), Scope: conn.Scope, Name: title + " for this workspace",
		Widen: "A workspace admin can widen it.", MayServe: conn.MayServe, For: forRepo, Now: rd.Now}
	if forRepo == "" {
		// Read for the workspace's Rules: what it reads goes to no
		// repository until Gate checks "may serve" on each serve, so the
		// scope is checked with no repository named.
		g.Test = true
		g.Level = integration.LevelWorkspace
	}
	var log func(context.Context, integration.Use)
	if rd.Log != nil {
		log = rd.Log(conn, org, forRepo)
	}
	// Each call's answer is seen here, so a refused sign-in is told apart
	// from a page that failed whatever words the source put in its error.
	var mu sync.Mutex
	refused := false
	g.Log = func(ctx context.Context, u integration.Use) {
		if integration.SignInRefusedStatus(u.Status) {
			mu.Lock()
			refused = true
			mu.Unlock()
		}
		if log != nil {
			log(ctx, u)
		}
	}
	reader := src.Through(rd.Client, func(context.Context) (integration.Connection, error) { return opened, nil })
	doc, err := sources.Fetch(integration.WithGuard(ctx, g), reader, address)
	mu.Lock()
	refused = refused || integration.IsSignInRefused(err)
	mu.Unlock()
	switch {
	case err != nil && refused:
		return Read{Err: RefusedError(title), Refused: true}
	case err != nil:
		return Read{Err: err, Stop: errors.Is(err, integration.ErrOutOfScope)}
	}
	return Read{Doc: doc}
}

// place is the workspace a reference at level and at is read for, and the
// repository when it is a repository's: refused (a Read) at any other
// level, and for a repository that is public or can't be told.
func (rd *Reader) place(ctx context.Context, title, level, at string) (workspace, forRepo string, refused *Read) {
	if ws, ok := WorkspaceOf(level, at); ok {
		return ws, "", nil
	}
	if level != store.RefLevelRepository {
		r := stop(fmt.Errorf("A page from %s can be listed only in a workspace's Defaults or on a repository's Knowledge page: it is read through the workspace's connection. Remove it here, and add it there.", title))
		return "", "", &r
	}
	repo := strings.TrimSpace(at)
	if rd.RepoNow == nil {
		r := stop(fmt.Errorf("Mergepace can't tell whether %s is public, so it sends it nothing read through a connection. Whoever runs the server can connect a code host.", repo))
		return "", "", &r
	}
	facts, err := rd.RepoNow(ctx, repo)
	switch {
	case err != nil || facts.Workspace() == "":
		r := stop(fmt.Errorf("Mergepace can't tell just now whether %s is public, so it sends it nothing read through a connection. It tries again at the next read.", repo))
		return "", "", &r
	case facts.Public:
		r := stop(fmt.Errorf("%s is public, and a page read through a connection is never sent to a public repository. Make it private, or remove the page.", repo))
		return "", "", &r
	}
	return facts.Workspace(), repo, nil
}

// Gate checks serves against the connections as they are now. It reads
// each workspace's connection to a source once; make one per answer.
type Gate struct {
	Store Store
	read  map[string]gateConn
}

type gateConn struct {
	conn  store.Connection
	found bool
}

// Serves says whether a page from src at address, read through workspace's
// connection, may be served for repo now. It fails closed: no workspace,
// a connection that can't be read, is gone, has no secret, doesn't serve
// repo, or whose scope no longer holds the page. One whose signer left
// the workspace (store.Connection.Left) has no secret and still serves
// what was read before, marked (ReadOn).
func (g *Gate) Serves(ctx context.Context, src sources.Through, workspace, repo, address string) bool {
	if g == nil || g.Store == nil || workspace == "" || repo == "" {
		return false
	}
	c, err := g.conn(ctx, src, workspace)
	if err != nil || (c.SealedSecret == nil && !c.Left()) || !c.Serves(repo) {
		return false
	}
	return src.Within(integration.Connection{Options: c.Options, Scope: c.Scope}, address) == nil
}

// conn is workspace's connection to src, read once per Gate: errNoConn
// when there is none, the store's error when it can't be read (not kept:
// the next answer asks again).
func (g *Gate) conn(ctx context.Context, src sources.Through, workspace string) (store.Connection, error) {
	if g == nil || g.Store == nil || workspace == "" {
		return store.Connection{}, errNoConn
	}
	key := workspace + " " + src.Name()
	c, ok := g.read[key]
	if !ok {
		conn, found, err := g.Store.LevelConnection(ctx, Level, workspace, src.Name())
		if err != nil {
			return store.Connection{}, err
		}
		if g.read == nil {
			g.read = map[string]gateConn{}
		}
		c = gateConn{conn, found}
		g.read[key] = c
	}
	if !c.found {
		return store.Connection{}, errNoConn
	}
	return c.conn, nil
}
