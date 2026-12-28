// Package groupconnect is "Connect a group" (docs/design/hosts, "Connecting a
// host"), for the code hosts that have no app to install. A person signed in
// with the host picks one of their groups and its repositories; the host asks
// them once more, for the wider access Mergepace acts there with; and that is
// kept as the group's connection (internal/hostconnect).
//
// Everything a person picks is checked twice with their own sign-in, read
// from the host each time: when they press Connect, and when they come back.
// A group whose top-level group is in no organization here gets one, made by
// and named for them, which takes an Owner of that top-level group.
package groupconnect

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosthooks"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The addresses, for a router: {host} is the host's config ID.
const (
	PagePath       = "/connect/host/{host}"
	PartPath       = "/connect/host/{host}/part"
	DisconnectPath = "/connect/host/{host}/disconnect"
	FinishPath     = "/auth/host/{host}/connected"
)

func at(path, id string) string { return strings.Replace(path, "{host}", url.PathEscape(id), 1) }

// CallbackPath is where host id sends the person back to after allowing a
// connection: the second address its OAuth app is registered with.
func CallbackPath(id string) string { return at(FinishPath, id) }

const (
	// timeout bounds the calls of one request: an action's, or the part's
	// when the Handler sets no Wait.
	timeout = 30 * time.Second
	// addFor is how long a person coming back waits for webhooks to be added,
	// enough for a few: a job adds the rest. removeFor is how long they are
	// taken away for; nothing goes on with those left.
	addFor, removeFor = 3 * time.Second, 12 * time.Second
	// pickTTL is how long the host has to send the person back.
	pickTTL = 10 * time.Minute
	// maxForm bounds a form: hostconnect.MaxRepos IDs fit well.
	maxForm = 256 << 10
)

// Group is a group the person may connect: they are at least Maintainer.
type Group struct {
	ID, Path string // Path is the full one, "top/sub"
	// TopID and TopPath are its top-level group's (its own, for one), which
	// is what an organization here is linked to.
	TopID, TopPath string
}

// Host is one code host whose groups can be connected. Its calls read with
// the access token given, which is the person's own.
type Host struct {
	ID    string // its config ID
	Title string // its name on screen
	// Flow asks for the wider access, sending the person back to
	// CallbackPath.
	Flow     oauthclient.Config
	Identity func(ctx context.Context, token string) (oauthclient.Identity, error)
	Groups   func(ctx context.Context, token string) ([]Group, error)
	// Owns is whether the person is Owner of the group with this ID.
	Owns func(ctx context.Context, token, groupID string) (bool, error)
	// Repos lists a group's repositories, its subgroups' included.
	Repos func(ctx context.Context, token, groupID string) ([]hostconnect.Repo, error)
}

// Sessions is what this needs of the server's sessions (*auth.Sessions).
type Sessions interface {
	Account(r *http.Request) *auth.User
	SessionHash(r *http.Request) string
	SetPending(w http.ResponseWriter, r *http.Request, payload []byte) error
	TakePending(w http.ResponseWriter, r *http.Request) (payload []byte, started time.Time, ok bool)
}

// Tokens gives the person's own sign-in with a host (*hosttoken.Keeper).
type Tokens interface {
	Token(ctx context.Context, session, host string) (string, error)
}

// Store keeps the connections (store.DB).
type Store interface {
	HostConnections(ctx context.Context, host string, ownerIDs []string) ([]hostconnect.Connection, error)
	SaveHostConnection(ctx context.Context, c hostconnect.Connection, pair, hookKey []byte, by workspaces.Person) (out []hostconnect.Repo, err error)
	HostHooksMissing(ctx context.Context, host string, ownerIDs []string) (map[string][]hostconnect.Missing, error)
	// HostConnectionsActive says something happened at at for the
	// connections with these IDs: a quiet group's webhooks are looked at again.
	HostConnectionsActive(ctx context.Context, ids []string, at time.Time) error
	DeleteHostConnection(ctx context.Context, id string, by workspaces.Person) (bool, error)
	KeepHostPicks(ctx context.Context, id string, picks []byte, now, expires time.Time) error
	TakeHostPicks(ctx context.Context, id string, now time.Time) (picks []byte, ok bool, err error)
	WorkspaceOfAccount(ctx context.Context, host, ownerID string) (workspaces.Workspace, bool, error)
	MakeWorkspace(ctx context.Context, name, slug string, by workspaces.Person) (workspaces.Workspace, error)
	// AdminWorkspaces lists up to two organizations the person is an Admin of.
	AdminWorkspaces(ctx context.Context, who workspaces.Person, account int64) ([]workspaces.Workspace, error)
	LinkWorkspaceSource(ctx context.Context, id string, a workspaces.Account, by workspaces.Person) error
	// WorkspaceAccounts lists the code accounts linked to an organization: how
	// many tells whether another still fits.
	WorkspaceAccounts(ctx context.Context, id string) ([]workspaces.Account, error)
	DeleteWorkspace(ctx context.Context, id string, by workspaces.Person) error
}

// Hooks keeps the repositories' webhooks (*hosthooks.Keeper).
type Hooks interface {
	Added(ctx context.Context, connection string)
	Remove(ctx context.Context, host, token string, repos []hostconnect.Repo) (left int)
}

var _ Hooks = (*hosthooks.Keeper)(nil)
var _ Sessions = (*auth.Sessions)(nil)
var _ Tokens = (*hosttoken.Keeper)(nil)

// Handler connects groups of Hosts. A nil one, or one with any of its
// parts missing, connects nothing.
type Handler struct {
	Hosts    []Host
	Sessions Sessions
	Tokens   Tokens
	// GroupTokens gives a connected group's own access, by the group's ID.
	GroupTokens Tokens
	Hooks       Hooks
	// Store is the database, nil while it isn't connected.
	Store  func() Store
	Sealer hosttoken.Sealer
	Log    *slog.Logger
	Now    func() time.Time // nil: time.Now
	// Wait bounds the part's reads of the host; 0 is timeout.
	Wait time.Duration
	// Show answers with the page, or with View.Part only the part.
	Show func(w http.ResponseWriter, r *http.Request, code int, v View)

	owned owned // see owns.go
}

// View is the page.
type View struct {
	Host   string // the host's name
	Action string // where its forms go
	// SignIn is where to sign in with the host first; the rest is empty.
	SignIn string
	Login  string // who they are on the host
	// Problem is what went wrong and Done what just worked, in words.
	Problem, Done string
	Groups        []Row
	// Picked is the group being connected, nil while they pick one.
	Picked *Picked
	// Reading is where the page's part loads from, with what it reads in
	// words: the page's frame, answered before anything is read from the
	// host. Empty once it is read.
	Reading, ReadingText string
	// Part: answer with the part alone, for the frame to put in place.
	Part bool
}

// Row is one group in the list.
type Row struct {
	Path, Pick string // Pick is where picking it goes
	ID         string
	// Repos is how many repositories are connected, 0 for a group that
	// isn't.
	Repos int
	// Open is the connected repositories, by path, at most maxOpen: a longer
	// list is in the person's own.
	Open  []Link
	By    string    // who connected it
	Ended time.Time // when the host refused it; zero while it works
	// Waiting is how many webhooks are still to be added, and Problems, at
	// most maxProblems, those that couldn't be; More says how many more.
	Waiting  int
	Problems []hostconnect.Missing
	More     int
}

// Link is a repository's page.
type Link struct{ Path, To string }

// maxOpen is the most repositories a row links.
const maxOpen = 5

// maxProblems is the most webhooks a row names.
const maxProblems = 5

// Picked is the second step: the group's repositories.
type Picked struct {
	ID, Path string
	Repos    []Repo
	// Again: it is connected already, and this changes it.
	Again bool
	// MakesOrg: its top-level group (Top) is in no organization here, so
	// connecting makes one. Joins instead: it goes to the one organization
	// the person already runs, with this name.
	MakesOrg bool
	Joins    string
	Top      string
}

// Repo is one repository to tick.
type Repo struct {
	ID, Path string
	On       bool
}

// problem is a refusal in words for the person, and its status.
type problem struct {
	code int
	text string
}

func (p *problem) Error() string { return p.text }

func refuse(code int, format string, args ...any) error {
	return &problem{code, fmt.Sprintf(format, args...)}
}

// visit is one request of a person signed in with a host.
type visit struct {
	*Handler
	host    Host
	store   Store
	account int64
	token   string // their own sign-in's
	me      oauthclient.Identity
}

// person is them as the organizations and their history have it.
func (v *visit) person() workspaces.Person {
	return workspaces.Person{ID: hostconnect.PersonID(v.host.ID, v.me.ID), Login: v.login()}
}

func (v *visit) login() string { return hostsignin.Shown(v.me.Login, "Someone on "+v.host.Title) }

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// Offers is the page where u, signed in with one of the hosts, can connect its
// groups, with the host's name; both "" for anyone else.
func (h *Handler) Offers(u *auth.User) (title, page string) {
	if !h.on() {
		return "", ""
	}
	for _, host := range h.Hosts {
		if signedInWith(u, host.ID) {
			return host.Title, at(PagePath, host.ID)
		}
	}
	return "", ""
}

// on is whether there is a database to keep connections in, and a key to seal
// them with.
func (h *Handler) on() bool {
	return h != nil && h.Store != nil && h.Tokens != nil && h.GroupTokens != nil && h.Hooks != nil && h.Sealer != nil
}

func signedInWith(u *auth.User, host string) bool {
	return u != nil && u.AccountID != 0 && u.Session != nil &&
		slices.ContainsFunc(u.Session.SignIns, func(s access.SignIn) bool { return s.Provider == host })
}

// serve runs do for the person on r and answers with what it gives, or what
// went wrong: over the groups when it can list them.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request, part bool, do func(ctx context.Context, v *visit) (View, error)) {
	host, ok := h.hostOf(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	wait := timeout
	if part && h.Wait > 0 {
		wait = h.Wait
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	// A browser without script loads the part's address itself and gets
	// the whole page, with its status; htmx puts only a 200 in place.
	asPart := part && r.Header.Get("HX-Request") == "true"
	show := func(code int, v View) {
		if v.Part = asPart; asPart {
			code = http.StatusOK
		}
		h.Show(w, r, code, v)
	}
	h.answer(ctx, r, host, show, do)
}

// hostOf is the host on r's address, false when there is none or nothing can
// be connected.
func (h *Handler) hostOf(r *http.Request) (Host, bool) {
	i := slices.IndexFunc(h.Hosts, func(x Host) bool { return x.ID == r.PathValue("host") })
	if i < 0 || !h.on() {
		return Host{}, false
	}
	return h.Hosts[i], true
}

func (h *Handler) signInLink(host Host) string {
	return at(hostsignin.StartPath, host.ID) + "?next=" + url.QueryEscape(at(PagePath, host.ID))
}

// answer runs do and shows what it gives, or what went wrong.
func (h *Handler) answer(ctx context.Context, r *http.Request, host Host, show func(code int, v View), do func(ctx context.Context, v *visit) (View, error)) {
	page := View{Host: host.Title, Action: at(PagePath, host.ID)}
	signIn := h.signInLink(host)
	v, err := h.visit(ctx, r, host)
	var got View
	if err == nil {
		page.Login = v.login()
		got, err = do(ctx, v)
	}
	if err == nil && got.Picked == nil && got.Groups == nil {
		got.Groups, err = v.rows(ctx)
	}
	got.Host, got.Action, got.Login = page.Host, page.Action, page.Login
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		err = refuse(http.StatusGatewayTimeout, "%s is slow to answer just now. Reload the page to try again.", host.Title)
	}
	if err == nil {
		show(http.StatusOK, got)
		return
	}
	var p *problem
	switch {
	case errors.Is(err, errGone): // already answered
	case errors.Is(err, oauthclient.ErrSignInAgain):
		page.SignIn = signIn
		show(http.StatusOK, page)
	case errors.As(err, &p):
		page.Problem = p.text
		if v != nil {
			// The list, when it can be read: the way on from here.
			page.Groups, _ = v.rows(ctx)
		}
		show(p.code, page)
	default:
		// The adapters' and the store's errors hold no token.
		h.Log.Warn("connect a group: refused", "host", host.ID, "err", err)
		page.Problem = "Mergepace couldn't do that with " + host.Title + " just now. Nothing changed. Try again in a minute."
		show(http.StatusBadGateway, page)
	}
}

// errGone says the answer is already written (a redirect).
var errGone = errors.New("answered")

// visit finds who is on r, with their own sign-in with host.
// oauthclient.ErrSignInAgain when they have none here.
func (h *Handler) visit(ctx context.Context, r *http.Request, host Host) (*visit, error) {
	u := h.Sessions.Account(r)
	if !signedInWith(u, host.ID) {
		return nil, oauthclient.ErrSignInAgain
	}
	store := h.Store()
	if store == nil {
		return nil, refuse(http.StatusServiceUnavailable, "Mergepace can't reach its database just now. Nothing changed. Try again in a minute.")
	}
	token, err := h.Tokens.Token(ctx, h.Sessions.SessionHash(r), host.ID)
	if err != nil {
		return nil, err
	}
	me, err := host.Identity(ctx, token)
	if err != nil {
		return nil, err
	}
	return &visit{Handler: h, host: host, store: store, account: u.AccountID, token: token, me: me}, nil
}

// Page answers at once with the page's frame, reading nothing from the host:
// what it shows loads behind it from Part.
func (h *Handler) Page(w http.ResponseWriter, r *http.Request) {
	host, ok := h.hostOf(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	page := View{Host: host.Title, Action: at(PagePath, host.ID)}
	if !signedInWith(h.Sessions.Account(r), host.ID) {
		page.SignIn = h.signInLink(host)
		h.Show(w, r, http.StatusOK, page)
		return
	}
	q := url.Values{}
	for _, k := range []string{"group", "done"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	page.Reading, page.ReadingText = at(PartPath, host.ID), "Reading your groups on "+host.Title+"…"
	if q.Has("group") {
		page.ReadingText = "Reading the group's repositories on " + host.Title + "…"
	}
	if len(q) > 0 {
		page.Reading += "?" + q.Encode()
	}
	h.Show(w, r, http.StatusOK, page)
}

// Part is what the page shows, read from the host: the list of groups, or
// with ?group= one group's repositories.
func (h *Handler) Part(w http.ResponseWriter, r *http.Request) {
	h.serve(w, r, true, func(ctx context.Context, v *visit) (View, error) {
		id := r.URL.Query().Get("group")
		if id == "" {
			return View{Done: v.done(ctx, r.URL.Query().Get("done"))}, nil
		}
		g, err := v.group(ctx, id)
		if err != nil {
			return View{}, err
		}
		makes, joins, err := v.orgFor(ctx, g)
		if err != nil {
			return View{}, err
		}
		repos, err := v.host.Repos(ctx, v.token, g.ID)
		if err != nil {
			return View{}, err
		}
		if len(repos) == 0 {
			return View{}, refuse(http.StatusOK, "%s has no repositories on %s yet. Add one there, then connect it.", g.Path, v.host.Title)
		}
		have, err := v.connection(ctx, g)
		if err != nil {
			return View{}, err
		}
		p := &Picked{ID: g.ID, Path: g.Path, Again: have != nil, MakesOrg: makes, Joins: joins, Top: g.TopPath}
		slices.SortFunc(repos, func(a, b hostconnect.Repo) int { return cmp.Compare(a.Path, b.Path) })
		for _, repo := range repos {
			// All of them to start with; then those picked last time.
			on := have == nil || slices.ContainsFunc(have.Repos, func(x hostconnect.Repo) bool { return x.ID == repo.ID })
			p.Repos = append(p.Repos, Repo{repo.ID, repo.Path, on})
		}
		return View{Picked: p}, nil
	})
}

// done is the sentence for the group just connected, "" when it isn't.
func (v *visit) done(ctx context.Context, id string) string {
	if id == "" {
		return ""
	}
	g, err := v.group(ctx, id)
	if err != nil {
		return ""
	}
	c, err := v.connection(ctx, g)
	if err != nil || c == nil || !c.Ended.IsZero() {
		return ""
	}
	return fmt.Sprintf("%s is connected, with %s. Next: open one below and add its first task.", c.GroupPath, count(len(c.Repos)))
}

func count(n int) string {
	if n == 1 {
		return "1 repository"
	}
	return fmt.Sprintf("%d repositories", n)
}

// rows is the person's groups, subgroups after their parent, each with its
// connection.
func (v *visit) rows(ctx context.Context) ([]Row, error) {
	groups, err := v.host.Groups(ctx, v.token)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(groups, func(a, b Group) int {
		return slices.Compare(strings.Split(a.Path, "/"), strings.Split(b.Path, "/"))
	})
	var tops []string
	for _, g := range groups {
		if !slices.Contains(tops, g.TopID) {
			tops = append(tops, g.TopID)
		}
	}
	list, err := v.store.HostConnections(ctx, v.host.ID, tops)
	if err != nil {
		return nil, err
	}
	missing, err := v.store.HostHooksMissing(ctx, v.host.ID, tops)
	if err != nil {
		return nil, err
	}
	by := map[string]hostconnect.Connection{}
	ids := make([]string, 0, len(list))
	for _, c := range list {
		by[c.GroupID] = c
		ids = append(ids, c.ID())
	}
	// A visit wakes the groups it shows; the list doesn't wait on it.
	if err := v.store.HostConnectionsActive(ctx, ids, v.now()); err != nil {
		v.Log.Warn("connect a group: couldn't save the visit", "host", v.host.ID, "err", err)
	}
	rows := make([]Row, 0, len(groups))
	for _, g := range groups {
		c := by[g.ID]
		row := Row{Path: g.Path, ID: g.ID, Pick: at(PagePath, v.host.ID) + "?group=" + url.QueryEscape(g.ID),
			Repos: len(c.Repos), By: c.Login, Ended: c.Ended}
		if c.Ended.IsZero() { // else that is what to say
			repos := slices.SortedFunc(slices.Values(c.Repos), func(a, b hostconnect.Repo) int { return cmp.Compare(a.Path, b.Path) })
			for _, r := range repos[:min(len(repos), maxOpen)] {
				row.Open = append(row.Open, Link{r.Path, "/r/" + hostconnect.RepoName(v.host.ID, r.Path) + "/today"})
			}
			for _, m := range missing[g.ID] {
				switch {
				case m.Why == "":
					row.Waiting++
				case len(row.Problems) < maxProblems:
					row.Problems = append(row.Problems, m)
				default:
					row.More++
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// group is the person's group with this ID, read from the host now.
func (v *visit) group(ctx context.Context, id string) (Group, error) {
	groups, err := v.host.Groups(ctx, v.token)
	if err != nil {
		return Group{}, err
	}
	for _, g := range groups {
		if g.ID == id && id != "" {
			return g, nil
		}
	}
	return Group{}, refuse(http.StatusForbidden, "You need to be Maintainer or Owner of that group on %s to connect it. Ask one of its Owners there.", v.host.Title)
}

// connection is the group's, nil when it has none.
func (v *visit) connection(ctx context.Context, g Group) (*hostconnect.Connection, error) {
	list, err := v.store.HostConnections(ctx, v.host.ID, []string{g.TopID})
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		if c.GroupID == g.ID {
			return &c, nil
		}
	}
	return nil, nil
}

// makesOrg is whether connecting g makes an organization here for its
// top-level group; only an Owner of that group may.
func (v *visit) makesOrg(ctx context.Context, g Group) (bool, error) {
	_, linked, err := v.store.WorkspaceOfAccount(ctx, v.host.ID, g.TopID)
	if err != nil || linked {
		return false, err
	}
	owns, err := v.host.Owns(ctx, v.token, g.TopID)
	if err != nil {
		return false, err
	}
	if !owns {
		return false, refuse(http.StatusForbidden, "Nobody has added %s to Mergepace yet, and only one of its Owners on %s can. Ask one of them to connect it first.", g.TopPath, v.host.Title)
	}
	return true, nil
}

// orgFor says where connecting g puts its top-level group, as link does: in
// the one organization the person already runs (joins, its name), or in a new
// one (makes). Both are empty when it is in one already.
func (v *visit) orgFor(ctx context.Context, g Group) (makes bool, joins string, err error) {
	if makes, err = v.makesOrg(ctx, g); err != nil || !makes {
		return false, "", err
	}
	o, err := v.joinable(ctx)
	if err != nil || o == nil {
		return true, "", err
	}
	return false, o.Name, nil
}

// joinable is the one organization g's top-level group would join: the one
// the person is an Admin of, when it is only one and has room for another
// code account. nil when a new one is made. The page and link both ask, so
// what the page says is what Connect does.
func (v *visit) joinable(ctx context.Context) (*workspaces.Workspace, error) {
	mine, err := v.store.AdminWorkspaces(ctx, v.person(), v.account)
	if err != nil || len(mine) != 1 {
		return nil, err
	}
	linked, err := v.store.WorkspaceAccounts(ctx, mine[0].ID)
	if err != nil || len(linked) >= workspaces.MaxAccounts {
		return nil, err
	}
	return &mine[0], nil
}

// picks is what a person picked, kept while they are on the host.
type picks struct {
	Host    string   `json:"h"`
	Group   string   `json:"g"`
	Repos   []string `json:"r"`
	Account int64    `json:"a"`
}

// pending is what their browser keeps meanwhile.
type pending struct {
	Connect  string `json:"connect"` // the host: no sign-in has this field
	State    string `json:"s"`
	Verifier string `json:"v"`
}

// key is what picks are kept under: never the state itself.
func key(state string) string {
	sum := sha256.Sum256([]byte("connect a group\x00" + state))
	return hex.EncodeToString(sum[:])
}

// chosen checks that the person may connect g with the repositories with
// these IDs, all read from the host now, and gives them back.
func (v *visit) chosen(ctx context.Context, group string, ids []string) (Group, []hostconnect.Repo, bool, error) {
	g, err := v.group(ctx, group)
	if err != nil {
		return g, nil, false, err
	}
	if len(ids) == 0 {
		return g, nil, false, refuse(http.StatusBadRequest, "Pick at least one repository of %s.", g.Path)
	}
	makes, err := v.makesOrg(ctx, g)
	if err != nil {
		return g, nil, false, err
	}
	all, err := v.host.Repos(ctx, v.token, g.ID)
	if err != nil {
		return g, nil, false, err
	}
	var out []hostconnect.Repo
	for _, repo := range all {
		if slices.Contains(ids, repo.ID) {
			out = append(out, repo)
		}
	}
	if len(out) != len(ids) {
		return g, nil, false, refuse(http.StatusConflict, "The repositories of %s changed on %s. Pick them again.", g.Path, v.host.Title)
	}
	return g, out, makes, nil
}

// Connect takes the group and repositories picked and sends the person to the
// host, to allow it.
func (h *Handler) Connect(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxForm)
	h.serve(w, r, false, func(ctx context.Context, v *visit) (View, error) {
		if err := r.ParseForm(); err != nil {
			return View{}, refuse(http.StatusBadRequest, "Mergepace couldn't read that form. Reload the page and try again.")
		}
		ids := slices.Compact(slices.Sorted(slices.Values(r.PostForm["repo"])))
		g, _, _, err := v.chosen(ctx, r.PostForm.Get("group"), ids)
		if err != nil {
			return View{}, err
		}
		p := pending{Connect: v.host.ID, State: oauthclient.NewState(), Verifier: oauthclient.NewVerifier()}
		link, err := v.host.Flow.AuthURL(p.State, p.Verifier)
		if err != nil {
			return View{}, err
		}
		kept, err := json.Marshal(picks{v.host.ID, g.ID, ids, v.account})
		if err != nil {
			return View{}, err
		}
		cookie, err := json.Marshal(p)
		if err != nil {
			return View{}, err
		}
		now := h.now()
		if err := v.store.KeepHostPicks(ctx, key(p.State), kept, now, now.Add(pickTTL)); err != nil {
			return View{}, err
		}
		if err := h.Sessions.SetPending(w, r, cookie); err != nil {
			return View{}, err
		}
		http.Redirect(w, r, link, http.StatusSeeOther)
		return View{}, errGone
	})
}

// Finish is where the host sends the person back: it checks everything again
// and keeps the connection. The host's own words are never shown.
func (h *Handler) Finish(w http.ResponseWriter, r *http.Request) {
	raw, _, ok := h.Sessions.TakePending(w, r)
	h.serve(w, r, false, func(ctx context.Context, v *visit) (View, error) {
		q := r.URL.Query()
		var p pending
		if !ok || json.Unmarshal(raw, &p) != nil || p.Connect != v.host.ID || p.State == "" ||
			subtle.ConstantTimeCompare([]byte(p.State), []byte(q.Get("state"))) != 1 {
			return View{}, v.expired()
		}
		kept, ok, err := v.store.TakeHostPicks(ctx, key(p.State), h.now())
		if err != nil {
			return View{}, err
		}
		var what picks
		if !ok || json.Unmarshal(kept, &what) != nil || what.Host != v.host.ID || what.Account != v.account {
			return View{}, v.expired()
		}
		if q.Get("error") != "" {
			return View{}, refuse(http.StatusForbidden, "It was cancelled on %s, so nothing is connected. Pick the group to try again.", v.host.Title)
		}
		g, repos, makes, err := v.chosen(ctx, what.Group, what.Repos)
		if err != nil {
			return View{}, err
		}
		tok, err := v.allowed(ctx, q.Get("code"), p.Verifier)
		if err != nil {
			return View{}, err
		}
		if makes {
			if err := v.link(ctx, g); err != nil {
				return View{}, err
			}
		}
		if err := v.save(ctx, g, repos, tok); err != nil {
			return View{}, err
		}
		http.Redirect(w, r, at(PagePath, v.host.ID)+"?done="+url.QueryEscape(g.ID), http.StatusSeeOther)
		return View{}, errGone
	})
}

func (v *visit) expired() error {
	return refuse(http.StatusBadRequest, "That took longer than 10 minutes, or was started in another browser. Nothing is connected. Pick the group again.")
}

// allowed trades code for the connection's tokens, and checks that whoever
// allowed it on the host is the person signed in here.
func (v *visit) allowed(ctx context.Context, code, verifier string) (oauthclient.Token, error) {
	tok, err := v.host.Flow.Exchange(ctx, code, verifier)
	if err != nil {
		// Not their sign-in's fault, whatever the host says about the code.
		v.Log.Warn("connect a group: the host gave no access", "host", v.host.ID, "err", err)
		return tok, refuse(http.StatusBadGateway, "%s didn't give Mergepace the access it needs, so nothing is connected. Pick the group to try again.", v.host.Title)
	}
	who, err := v.host.Identity(ctx, tok.Access)
	if err != nil {
		return tok, err
	}
	if who.ID == "" || who.ID != v.me.ID {
		return tok, refuse(http.StatusForbidden, "You're signed in here as %s, but someone else allowed it on %s. Sign in there as %s, then try again.", v.login(), v.host.Title, v.login())
	}
	return tok, nil
}

// link links g's top-level group to the one organization its person is
// already an Admin of, or else makes one named for the group.
func (v *visit) link(ctx context.Context, g Group) error {
	by := v.person()
	var o workspaces.Workspace
	join, err := v.joinable(ctx)
	if err != nil {
		return err
	}
	if join != nil {
		// Nothing to undo if it fails: it was there before.
		err = v.store.LinkWorkspaceSource(ctx, join.ID, workspaces.Account{Host: v.host.ID, OwnerID: g.TopID, Login: g.TopPath}, by)
		switch {
		case errors.Is(err, workspaces.ErrLinkedElsewhere):
			return nil
		case !errors.Is(err, workspaces.ErrTooManyAccounts):
			return err
		}
		// It filled up since the page said so: this group gets one of its own.
	}
	for _, suffix := range []string{"", " (" + v.host.Title + ")", " 2", " 3", " 4", " 5"} {
		name := g.TopPath
		if room := workspaces.MaxName - len([]rune(suffix)); len([]rune(name)) > room {
			name = string([]rune(name)[:room])
		}
		name += suffix
		if o, err = v.store.MakeWorkspace(ctx, name, workspaces.SlugFrom(name), by); !errors.Is(err, workspaces.ErrNameTaken) {
			break
		}
	}
	var full *orglimits.FullError
	switch {
	case errors.Is(err, workspaces.ErrNameTaken), errors.As(err, &full):
		return refuse(http.StatusConflict, "%s", err.Error())
	case err != nil:
		return err
	}
	err = v.store.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: v.host.ID, OwnerID: g.TopID, Login: g.TopPath}, by)
	if err != nil {
		// Someone else linked it meanwhile, or the link failed: this one
		// would be left with nothing in it.
		if derr := v.store.DeleteWorkspace(ctx, o.ID, by); derr != nil {
			v.Log.Warn("connect a group: an empty organization is left", "org", o.ID, "err", derr)
		}
	}
	if errors.Is(err, workspaces.ErrLinkedElsewhere) {
		return nil // in one now, which is all this was for
	}
	return err
}

func (v *visit) save(ctx context.Context, g Group, repos []hostconnect.Repo, tok oauthclient.Token) error {
	c := hostconnect.Connection{Host: v.host.ID, GroupID: g.ID, GroupPath: g.Path, OwnerID: g.TopID, Account: v.account,
		Login: v.login(), Repos: repos, Made: v.now().UTC()}
	id := c.ID()
	out, err := v.store.SaveHostConnection(ctx, c, v.Sealer.Seal(hosttoken.SealID(id), hosttoken.Encode(tok)),
		v.Sealer.Seal(hostconnect.HookKeySealID(id), hostconnect.NewHookKey()), v.person())
	for _, known := range []error{hostconnect.ErrRepoTaken, hostconnect.ErrRepos, hostconnect.ErrNotLinked} {
		if errors.Is(err, known) {
			return refuse(http.StatusConflict, "%s", known.Error())
		}
	}
	if err != nil {
		return err
	}
	// It is connected, whatever comes of these: the list says how they are.
	remove, cancel := context.WithTimeout(ctx, removeFor)
	defer cancel()
	v.Hooks.Remove(remove, v.host.ID, tok.Access, out)
	add, cancel := context.WithTimeout(ctx, addFor)
	defer cancel()
	v.Hooks.Added(add, id)
	return nil
}

// Disconnect ends a group's connection.
func (h *Handler) Disconnect(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	h.serve(w, r, false, func(ctx context.Context, v *visit) (View, error) {
		g, err := v.group(ctx, r.PostFormValue("group"))
		if err != nil {
			return View{}, err
		}
		done := g.Path + " is disconnected. Mergepace deleted its access to it."
		c, err := v.connection(ctx, g)
		if err != nil || c == nil {
			return View{Done: done}, err
		}
		// Read before it is deleted, to take the webhooks away with; "" when
		// the host refuses it.
		token, _ := v.GroupTokens.Token(ctx, g.ID, v.host.ID)
		if _, err := v.store.DeleteHostConnection(ctx, c.ID(), v.person()); err != nil {
			return View{}, err
		}
		hctx, cancel := context.WithTimeout(ctx, removeFor)
		defer cancel()
		if left := v.Hooks.Remove(hctx, v.host.ID, token, c.Repos); left > 0 {
			done += fmt.Sprintf(" Its webhooks are still on %s in %s. They do nothing now; you can delete them there.", v.host.Title, count(left))
		}
		return View{Done: done}, nil
	})
}
