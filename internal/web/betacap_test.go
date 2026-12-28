package web

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/orglimits"
)

// betaCapDB is the organizations' places with the day's cap on new
// organizations reached: an organization with no place yet is refused as
// store.DB.TakeOnRepo refuses it; one already known is served.
type betaCapDB struct{ *orgReposDB }

func (d betaCapDB) known(repo string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	org := orglimits.OrgOf(repo)
	for r := range d.taken {
		if strings.EqualFold(orglimits.OrgOf(r), org) {
			return true
		}
	}
	return false
}

func (d betaCapDB) full(repo string) error {
	return &orglimits.FullError{Org: orglimits.OrgOf(repo), Kind: orglimits.NewOrgsPerDay, Cap: 10}
}

func (d betaCapDB) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	if !d.known(repo) {
		return false, d.full(repo)
	}
	return d.orgReposDB.TakeOnRepo(ctx, repo, now, delivered)
}

func (d betaCapDB) CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error) {
	if !d.known(repo) {
		return false, d.full(repo)
	}
	return d.orgReposDB.CheckRepoAt(ctx, repo, now)
}

// #1212: once the day's new organizations are in, a new organization is
// told "No more new workspaces today." and gets nothing: its
// webhook records and starts nothing, and no agent is started for it. An
// organization already in keeps working.
func TestBetaFullRefusedOrganizationGetsNothing(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	db := betaCapDB{newOrgReposDB(10, "acme/one")}
	app.Launch.Store = db

	body := `{"action":"opened","repository":{"full_name":"newco/app","default_branch":"main"},"pull_request":{"number":3}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusForbidden {
		t.Fatalf("delivery for a new organization: %d", code)
	}
	if db.known("newco/app") {
		t.Fatal("the refused organization was recorded")
	}
	// No agent is started for it: it has no facts, so there is nothing to decide on.
	f, err := app.repoFacts(context.Background(), "newco/app", false)
	if err != nil || !reflect.DeepEqual(f, dispatch.RepoFacts{Repo: "newco/app"}) {
		t.Fatalf("repoFacts for a refused organization: %+v, %v", f, err)
	}
	if d := dispatch.Decide(dispatch.Facts{Now: time.Now(), RepoFacts: f, StartFacts: watchStartFacts(f)}); len(d.Starts) != 0 {
		t.Fatalf("starts for a refused organization: %+v", d.Starts)
	}
	if code, msg := app.checkOrgRepo(context.Background(), "newco/app"); code != http.StatusForbidden || msg != orglimits.NewOrgsFullText {
		t.Fatalf("checkOrgRepo: %d %q", code, msg)
	}
	// An organization already in is never refused by the cap.
	if code, msg := app.takeOnRepo(context.Background(), "acme/two"); code != 0 {
		t.Fatalf("a known organization: %d %q", code, msg)
	}
}

// toldCapDB is betaCapDB with one operator who signed in (login octo, person
// 7), and how many organizations are in today.
type toldCapDB struct {
	betaCapDB
	OrgListStore
	in     *int
	unread *bool // the operators can't be read
	room   *bool // a new organization still fits
}

func (d toldCapDB) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	if *d.room {
		return d.orgReposDB.TakeOnRepo(ctx, repo, now, delivered)
	}
	return d.betaCapDB.TakeOnRepo(ctx, repo, now, delivered)
}

func (d toldCapDB) NewOrgsOn(context.Context, time.Time) (int, error) { return *d.in, nil }

func (d toldCapDB) OperatorPeople(_ context.Context, logins []string, _ time.Time) ([]int64, error) {
	if *d.unread {
		return nil, errors.New("no database")
	}
	if !slices.Contains(logins, "octo") {
		return nil, nil
	}
	return []int64{7}, nil
}

// Whoever runs the server hears once a day that no more new workspaces fit,
// however many people are turned away.
func TestOperatorsToldOnceTheDayIsFull(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	in, unread, room := 2, true, false
	app.Launch.Store = toldCapDB{betaCapDB: betaCapDB{newOrgReposDB(10, "acme/one")}, in: &in, unread: &unread, room: &room}
	notes := notify.NewMemory()
	app.Notify, app.ServerAdmins = notes, []string{"octo"}
	now := time.Date(2026, 12, 28, 23, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	ctx := context.Background()
	told := func() []notify.Item {
		t.Helper()
		items, err := notes.Items(ctx, 7, time.Time{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	refuse := func(repo string) {
		t.Helper()
		if code, msg := app.checkOrgRepo(ctx, repo); code != http.StatusForbidden || msg != orglimits.NewOrgsFullText {
			t.Fatalf("%s: %d %q", repo, code, msg)
		}
	}
	// While the operators can't be read, the person is still answered and
	// the next one tells them.
	refuse("first/app")
	if got := told(); len(got) != 0 {
		t.Fatalf("told %+v", got)
	}
	unread = false
	refuse("newco/app")
	refuse("other/app")
	got := told()
	if len(got) != 1 || got[0].Text != "Today's 10 new workspaces are in. Anyone else is turned away until tomorrow." {
		t.Fatalf("told %+v, want it once", got)
	}
	now = now.Add(2 * time.Hour) // the next UTC day
	refuse("later/app")
	if got := told(); len(got) != 2 {
		t.Fatalf("told %d times over two days, want 2", len(got))
	}
	// The day after, the last one to fit tells them, before anyone is
	// turned away.
	now, room = now.Add(24*time.Hour), true
	n := orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: &[]int{3}[0]}, false)
	app.limits().caps = &n
	take := func(repo string, want int) {
		t.Helper()
		if code, msg := app.takeOnRepo(ctx, repo); code != 0 {
			t.Fatalf("%s: %d %q", repo, code, msg)
		}
		if got := told(); len(got) != want {
			t.Errorf("after %s: told %d times, want %d", repo, len(got), want)
		}
	}
	take("second/app", 2)
	in = 3
	take("third/app", 3)
}
