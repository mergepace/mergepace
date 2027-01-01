package docconnect_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
)

// The workspace acme, on host.example with owner ID 5.
const (
	ws      = "host.example:5"
	wsAt    = "acme/host.example:5" // where its references are saved (store.RefAt)
	appRepo = "acme/app"
)

// fakeStore keeps connections by level ID, and fails while err is set.
type fakeStore struct {
	mu    sync.Mutex
	conns map[string]store.Connection
	err   error
	reads int
}

func (f *fakeStore) LevelConnection(_ context.Context, level, levelID, integ string) (store.Connection, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.err != nil {
		return store.Connection{}, false, f.err
	}
	c, ok := f.conns[level+" "+levelID+" "+integ]
	return c, ok, nil
}

func (f *fakeStore) ServingConnections(_ context.Context, level, integ, repo string) ([]store.Connection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []store.Connection
	for _, c := range f.conns {
		if c.Level == level && c.Integration == integ && c.Serves(repo) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeStore) put(c store.Connection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conns == nil {
		f.conns = map[string]store.Connection{}
	}
	f.conns[c.Level+" "+c.LevelID+" "+c.Integration] = c
}

// confluence is the registered Confluence source.
func confluence(t *testing.T) sources.Through {
	t.Helper()
	src, ok := sources.Default.Lookup("confluence")
	if !ok {
		t.Fatal("confluence isn't registered")
	}
	th, ok := sources.ThroughOf(src)
	if !ok {
		t.Fatal("confluence doesn't read through a connection")
	}
	return th
}

// fakeConfluence answers the page ENG:7 (and HR:9, outside the
// connection's spaces) and counts the reads.
type fakeConfluence struct {
	f     *integrationtest.Fake
	mu    sync.Mutex
	reads int
}

func newFakeConfluence(t *testing.T) *fakeConfluence {
	t.Helper()
	fc := &fakeConfluence{f: integrationtest.Start(t, confluence(t).Spec())}
	fc.f.Serve(func(w http.ResponseWriter, r *http.Request) {
		fc.mu.Lock()
		fc.reads++
		fc.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+fc.f.Secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		space := "ENG"
		if strings.HasSuffix(r.URL.Path, "/9") {
			space = "HR"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "7", "title": "Rules", "version": map[string]any{"number": 3},
			"space": map[string]any{"key": space}, "body": map[string]any{"export_view": map[string]any{"value": "<p>Be kind.</p>"}}})
	})
	return fc
}

func (fc *fakeConfluence) count() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.reads
}

// connection is acme's Confluence connection to fc, serving acme/app.
func connection(fc *fakeConfluence) store.Connection {
	return store.Connection{ID: "c-1", Level: docconnect.Level, LevelID: ws, Integration: "confluence",
		Options: map[string]string{"url": fc.f.URL + "/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		Audience: store.ConnectionAudienceAdmins, MayServe: []string{appRepo}, SealedSecret: []byte("sealed")}
}

// reader reads through st, its secret opened as fc's token, and repo facts
// from repos (by name; missing: an error).
func reader(fc *fakeConfluence, st *fakeStore, repos map[string]docconnect.Repo) (*docconnect.Reader, *[]integration.Use) {
	var mu sync.Mutex
	var uses []integration.Use
	rd := &docconnect.Reader{
		Store: st,
		Open: func(context.Context, store.Connection) (map[string]string, error) {
			return map[string]string{"token": fc.f.Secret}, nil
		},
		RepoNow: func(_ context.Context, repo string) (docconnect.Repo, error) {
			r, ok := repos[repo]
			if !ok {
				return docconnect.Repo{}, errors.New("not answered")
			}
			return r, nil
		},
		Client: fc.f.Client,
		Log: func(store.Connection, string, string) func(context.Context, integration.Use) {
			return func(_ context.Context, u integration.Use) {
				mu.Lock()
				uses = append(uses, u)
				mu.Unlock()
			}
		},
	}
	return rd, &uses
}

var private = map[string]docconnect.Repo{appRepo: {Host: "host.example", OwnerID: "5"}}

// A page on the workspace's Rules and one on a chosen repository's are
// read through the saved connection, with its token, each call checked
// against its spaces; the token shows nowhere.
func TestReaderReadsThroughTheWorkspaceConnection(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	st := &fakeStore{}
	st.put(connection(fc))
	rd, uses := reader(fc, st, private)
	for _, tc := range []struct{ level, at, wantFor string }{
		{store.RefLevelOrganization, wsAt, ""},
		{store.RefLevelRepository, appRepo, appRepo},
	} {
		got := rd.Read(context.Background(), confluence(t), tc.level, tc.at, "ENG:7")
		if got.Err != nil || got.Doc.Text != "Be kind." || got.Doc.Version != "3" {
			t.Fatalf("%s: %+v", tc.level, got)
		}
		last := (*uses)[len(*uses)-1]
		if wantLevel := map[bool]string{true: integration.LevelWorkspace}[tc.wantFor == ""]; last.Level != wantLevel {
			t.Errorf("%s: logged for level %q, want %q", tc.level, last.Level, wantLevel)
		}
		if last.For != tc.wantFor || last.Reach.Entry != "ENG" || last.Outcome != integration.UseOK {
			t.Errorf("%s: logged %+v", tc.level, last)
		}
	}
	if fc.count() != 2 {
		t.Errorf("%d calls, want 2", fc.count())
	}
}

// Every read that may not be sent now is stopped before any call: another
// level, a repository not chosen, in another workspace, public, or one
// whose visibility can't be told, no connection, no secret, a page outside
// the spaces. A store that can't be read now is only a failed read.
func TestReaderRefuses(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	repos := map[string]docconnect.Repo{
		appRepo:      {Host: "host.example", OwnerID: "5"},
		"acme/other": {Host: "host.example", OwnerID: "5"},
		"acme/open":  {Host: "host.example", OwnerID: "5", Public: true},
		"beta/app":   {Host: "host.example", OwnerID: "6"},
	}
	full := connection(fc)
	full.MayServe = []string{appRepo, "acme/open", "beta/app"}
	noSecret := connection(fc)
	noSecret.SealedSecret = nil
	for _, tc := range []struct {
		name, level, at, address string
		conn                     *store.Connection
		storeErr                 error
		nilRepos                 bool
		stop                     bool
		want                     string
	}{
		{name: "a project's Rules", level: store.RefLevelProject, at: "acme/0f6e", address: "ENG:7", conn: &full, stop: true, want: "workspace's Defaults or on a repository's"},
		{name: "the server's", level: store.RefLevelServer, address: "ENG:7", conn: &full, stop: true, want: "workspace's Defaults"},
		{name: "not chosen", level: store.RefLevelRepository, at: "acme/other", address: "ENG:7", conn: &full, stop: true, want: "doesn't serve acme/other"},
		{name: "another workspace", level: store.RefLevelRepository, at: "beta/app", address: "ENG:7", conn: &full, stop: true, want: "isn't connected"},
		{name: "public", level: store.RefLevelRepository, at: "acme/open", address: "ENG:7", conn: &full, stop: true, want: "is public"},
		{name: "can't tell", level: store.RefLevelRepository, at: "acme/unknown", address: "ENG:7", conn: &full, stop: true, want: "can't tell"},
		{name: "no code host", level: store.RefLevelRepository, at: appRepo, address: "ENG:7", conn: &full, nilRepos: true, stop: true, want: "can't tell"},
		{name: "not connected", level: store.RefLevelOrganization, at: wsAt, address: "ENG:7", stop: true, want: "isn't connected"},
		{name: "no secret", level: store.RefLevelOrganization, at: wsAt, address: "ENG:7", conn: &noSecret, stop: true, want: "no secret"},
		{name: "outside the spaces", level: store.RefLevelOrganization, at: wsAt, address: "HR:9", conn: &full, stop: true, want: "HR"},
		{name: "store down", level: store.RefLevelOrganization, at: wsAt, address: "ENG:7", conn: &full, storeErr: errors.New("down"), want: "read again later"},
	} {
		st := &fakeStore{err: tc.storeErr}
		if tc.conn != nil {
			st.put(*tc.conn)
		}
		rd, _ := reader(fc, st, repos)
		if tc.nilRepos {
			rd.RepoNow = nil
		}
		before := fc.count()
		got := rd.Read(context.Background(), confluence(t), tc.level, tc.at, tc.address)
		if got.Err == nil || got.Stop != tc.stop || !strings.Contains(got.Err.Error(), tc.want) || got.Doc.Text != "" {
			t.Errorf("%s: %+v, want stop %v and %q", tc.name, got, tc.stop, tc.want)
		}
		if fc.count() != before {
			t.Errorf("%s: Confluence was called", tc.name)
		}
		if got.Err != nil && strings.Contains(got.Err.Error(), fc.f.Secret) {
			t.Errorf("%s: the token shows in %q", tc.name, got.Err)
		}
	}
}

// What was read is served only while the connection, as it is now, is
// there with its secret, serves the repository and holds the page; it is
// read once per answer.
func TestGateServes(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	src := confluence(t)
	ctx := context.Background()
	serves := func(mod func(*store.Connection), repo string) bool {
		st := &fakeStore{}
		if mod != nil {
			c := connection(fc)
			mod(&c)
			st.put(c)
		}
		g := docconnect.Gate{Store: st}
		return g.Serves(ctx, src, ws, repo, "ENG:7")
	}
	keep := func(*store.Connection) {}
	if !serves(keep, appRepo) {
		t.Error("a chosen repository isn't served")
	}
	if !serves(keep, "ACME/App") {
		t.Error("a chosen repository in another case isn't served")
	}
	for name, mod := range map[string]func(*store.Connection){
		"its space removed": func(c *store.Connection) { c.Scope["spaces"] = "OPS" },
		"its repo removed":  func(c *store.Connection) { c.MayServe = nil },
		"secret revoked":    func(c *store.Connection) { c.SealedSecret = nil },
	} {
		if serves(mod, appRepo) {
			t.Errorf("%s: still served", name)
		}
	}
	if serves(nil, appRepo) {
		t.Error("served with the connection removed")
	}
	if serves(keep, "acme/other") {
		t.Error("a repository not chosen is served")
	}
	st := &fakeStore{}
	st.put(connection(fc))
	g := docconnect.Gate{Store: st}
	if g.Serves(ctx, src, "", appRepo, "ENG:7") {
		t.Error("served with no workspace")
	}
	for range 3 {
		g.Serves(ctx, src, ws, appRepo, "ENG:7")
	}
	if st.reads != 1 {
		t.Errorf("%d reads of the connection for one answer, want 1", st.reads)
	}
	down := docconnect.Gate{Store: &fakeStore{err: errors.New("down")}}
	if down.Serves(ctx, src, ws, appRepo, "ENG:7") {
		t.Error("served while the connection can't be read")
	}
	var none *docconnect.Gate
	if none.Serves(ctx, src, ws, appRepo, "ENG:7") {
		t.Error("a nil gate serves")
	}
}

// The repositories picked are the workspace's own, private now; a saved
// one isn't asked again, and a public one or one that can't be told is
// refused.
func TestCheckMayServe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asked := map[string]int{}
	var mu sync.Mutex
	public := func(_ context.Context, repo string) (bool, error) {
		mu.Lock()
		asked[repo]++
		mu.Unlock()
		switch repo {
		case "acme/open":
			return true, nil
		case "acme/down":
			return false, errors.New("no answer")
		}
		return false, nil
	}
	got, no := docconnect.CheckMayServe(ctx, []string{" acme/app ", "acme/api", "ACME/app"}, []string{"acme/api"}, "acme", public)
	if no != nil || strings.Join(got, ",") != "acme/app,acme/api" {
		t.Fatalf("got %v %v", got, no)
	}
	if asked["acme/api"] != 0 || asked["acme/app"] != 1 {
		t.Errorf("asked %v: a saved repository is asked again, or a new one isn't", asked)
	}
	for _, tc := range []struct {
		given []string
		later bool
		want  string
	}{
		{[]string{"beta/app"}, false, "isn't in this workspace"},
		{[]string{"acme"}, false, "owner/name"},
		{[]string{"acme/a b"}, false, "owner/name"},
		{[]string{"acme/open"}, false, "is public"},
		{[]string{"acme/down"}, true, "Try again"},
	} {
		if _, no := docconnect.CheckMayServe(ctx, tc.given, nil, "acme", public); no == nil || no.Later != tc.later || !strings.Contains(no.Msg, tc.want) {
			t.Errorf("%v: %+v, want %q", tc.given, no, tc.want)
		}
	}
	if _, no := docconnect.CheckMayServe(ctx, []string{"acme/app"}, nil, "acme", nil); no == nil {
		t.Error("added a repository with no way to tell whether it is public")
	}
	if got, no := docconnect.CheckMayServe(ctx, []string{"acme/api"}, []string{"acme/api"}, "acme", nil); no != nil || len(got) != 1 {
		t.Errorf("keeping a saved repository needs no check: %v %v", got, no)
	}
	many := make([]string, docconnect.MaxAddedAtOnce+1)
	for i := range many {
		many[i] = "acme/r" + strings.Repeat("x", i)
	}
	if _, no := docconnect.CheckMayServe(ctx, many, nil, "acme", public); no == nil || !strings.Contains(no.Msg, "at most") {
		t.Errorf("too many at once: %+v", no)
	}
}

// Confluence counts as connected only for the workspace that connected it
// and the repositories it serves; a source with no connection always is.
func TestOffered(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	ctx := context.Background()
	st := &fakeStore{}
	st.put(connection(fc))
	src := confluence(t)
	web, _ := sources.Default.Lookup("web")
	if !docconnect.OfferedForRepo(ctx, st, src, appRepo) || !docconnect.OfferedForWorkspace(ctx, st, src, ws) {
		t.Error("not offered where it is connected")
	}
	if docconnect.OfferedForRepo(ctx, st, src, "acme/other") || docconnect.OfferedForWorkspace(ctx, st, src, "host.example:6") {
		t.Error("offered where it isn't connected")
	}
	if docconnect.OfferedForRepo(ctx, nil, src, appRepo) || docconnect.OfferedForWorkspace(ctx, nil, src, ws) {
		t.Error("offered with no store")
	}
	revoked := connection(fc)
	revoked.SealedSecret = nil
	st.put(revoked)
	if docconnect.OfferedForRepo(ctx, st, src, appRepo) || docconnect.OfferedForWorkspace(ctx, st, src, ws) {
		t.Error("offered with its secret revoked")
	}
	if !docconnect.OfferedForRepo(ctx, nil, web, appRepo) || !docconnect.OfferedForWorkspace(ctx, nil, web, "") {
		t.Error("the web source isn't offered")
	}
}

// A workspace reference's level ID is the key in where it is saved.
func TestWorkspaceOf(t *testing.T) {
	t.Parallel()
	if got, ok := docconnect.WorkspaceOf(store.RefLevelOrganization, wsAt); !ok || got != ws {
		t.Errorf("got %q %v", got, ok)
	}
	for _, tc := range [][2]string{{store.RefLevelRepository, appRepo}, {store.RefLevelProject, "acme/p"}, {store.RefLevelOrganization, "acme"}, {store.RefLevelOrganization, "acme/ "}} {
		if _, ok := docconnect.WorkspaceOf(tc[0], tc[1]); ok {
			t.Errorf("WorkspaceOf(%q, %q) is a workspace", tc[0], tc[1])
		}
	}
}

// fakeUses records the log and the calls that put a connection in use.
type fakeUses struct {
	mu     sync.Mutex
	rows   []store.ConnectionUse
	marked []string
}

func (f *fakeUses) AddConnectionUse(_ context.Context, u store.ConnectionUse) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = append(f.rows, u)
	return nil
}

func (f *fakeUses) MarkConnectionUsed(_ context.Context, id, _ string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marked = append(f.marked, id)
	return nil
}

// Every call checked goes to the log; one that worked puts the connection
// in use only when it was made for use, not by a person's test.
func TestUsesLog(t *testing.T) {
	t.Parallel()
	conn := store.Connection{ID: "c-9", Integration: "confluence"}
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for _, inUse := range []bool{true, false} {
		f := &fakeUses{}
		log := docconnect.Uses{Store: f}.Log(conn, "acme", "", "octo", inUse)
		log(context.Background(), integration.Use{At: at, Method: "GET", Outcome: integration.UseOK, Reach: integration.Reach{Key: "spaces", Entry: "ENG"}})
		log(context.Background(), integration.Use{At: at, Method: "GET", Outcome: integration.UseRefused})
		want := store.ConnectionUse{Org: "acme", ConnectionID: "c-9", Integration: "confluence", At: at, By: "octo", Method: "GET",
			ReachKey: "spaces", ReachEntry: "ENG", Outcome: integration.UseOK}
		if len(f.rows) != 2 || f.rows[0] != want {
			t.Errorf("logged %+v, want first %+v", f.rows, want)
		}
		if len(f.marked) != 0 { // a person's, with a list to pick from or a test
			t.Errorf("in use %v, by a person: marked %v", inUse, f.marked)
		}
		byNobody := docconnect.Uses{Store: f}.Log(conn, "acme", "", "", inUse)
		byNobody(context.Background(), integration.Use{At: at, Method: "GET", Outcome: integration.UseOK})
		if marks := map[bool]int{true: 1, false: 0}[inUse]; len(f.marked) != marks {
			t.Errorf("in use %v: marked %v", inUse, f.marked)
		}
	}
}

// A read for the workspace's own Rules is logged as read for the
// workspace, not as a test with no one named.
func TestUsesLogSaysWorkspace(t *testing.T) {
	t.Parallel()
	f := &fakeUses{}
	log := docconnect.Uses{Store: f}.Log(store.Connection{ID: "c-9", Integration: "confluence"}, "acme", "", "", true)
	log(context.Background(), integration.Use{Method: "GET", Level: integration.LevelWorkspace, Outcome: integration.UseOK})
	log(context.Background(), integration.Use{Method: "GET", For: "acme/app", Level: integration.LevelWorkspace, Outcome: integration.UseOK})
	if len(f.rows) != 2 || f.rows[0].For != integration.LevelWorkspace || f.rows[1].For != "acme/app" {
		t.Errorf("logged %+v", f.rows)
	}
}

// A secret that can't be opened keeps its words; a sign-in that couldn't be
// renewed says so and that it is tried again, and no secret is in either.
func TestReaderSaysWhyTheSecretWasNotOpened(t *testing.T) {
	t.Parallel()
	fc := newFakeConfluence(t)
	for _, tc := range []struct {
		err        error
		want, deny string
	}{
		{secret.ErrCantOpen, "can't be opened. A workspace admin can set it again", "renewed"},
		{docconnect.ErrTryLater, "couldn't be renewed just now", "set it again"},
		{errors.New("key not read"), "couldn't be renewed just now", "set it again"},
	} {
		st := &fakeStore{}
		st.put(connection(fc))
		rd, _ := reader(fc, st, private)
		rd.Open = func(context.Context, store.Connection) (map[string]string, error) { return nil, tc.err }
		got := rd.Read(context.Background(), confluence(t), store.RefLevelOrganization, wsAt, "ENG:7")
		if got.Err == nil || !strings.Contains(got.Err.Error(), tc.want) || strings.Contains(got.Err.Error(), tc.deny) {
			t.Errorf("%v: %v", tc.err, got.Err)
		}
	}
}
