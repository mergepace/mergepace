package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// droppedStore is a DroppedStatusStore that keeps what it was given.
type droppedStore struct {
	mu    sync.Mutex
	repos []string
	reads []store.DroppedRead
	err   error
}

func (d *droppedStore) NoteDroppedStatuses(_ context.Context, repo string, read store.DroppedRead, _ time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.repos = append(d.repos, repo)
	d.reads = append(d.reads, read)
	return d.err
}

// #5963: a merge decision's CI read saves the green statuses it left out
// for who posted them (a commit author here) and those a trusted pair let
// count, from the statuses it read anyway: no other read of the code host.
func TestFactReadsSaveDroppedStatuses(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	routes := githubtest.Routes{
		"/repos/acme/app/commits/" + head:                 `{"author":{"login":"octo-owner","id":42},"committer":{"login":"octo-owner","id":42}}`,
		"/repos/acme/app/pulls/7/commits":                 `[]`,
		"/repos/acme/app/commits/" + head + "/check-runs": `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"success","app":{"id":2}}]}`,
		"/repos/acme/app/commits/" + head + "/statuses": `[{"context":"ci","state":"success","created_at":"` + at + `","creator":{"login":"octo-owner","id":42}},` +
			`{"context":"deploy","state":"success","created_at":"` + at + `","creator":{"login":"octo-owner","id":42}}]`,
		"/repos/acme/app/commits/" + head + "/check-suites": `{"total_count":0,"check_suites":[]}`,
		"/repos/acme/app/rules/branches/main":               `[]`,
		"/repos/acme/app/branches/main":                     `{"name":"main","protected":false}`,
	}
	var mu sync.Mutex
	reads := map[string]int{}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads[r.URL.Path]++
		mu.Unlock()
		routes.ServeHTTP(w, r)
	}))
	var pr github.PullDetail
	if err := json.Unmarshal([]byte(`{"number":7,"user":{"login":"octo-owner"},"head":{"sha":"`+head+`"},"base":{"ref":"main","sha":"fedcba"}}`), &pr); err != nil {
		t.Fatal(err)
	}
	trusted := []config.TrustedStatus{{Name: "deploy", By: "octo-owner", ByID: 42}}
	for _, tc := range []struct {
		name string
		db   *droppedStore
	}{{"saved", &droppedStore{}}, {"a save that fails changes nothing", &droppedStore{err: errors.New("down")}}} {
		app := newWebTest(t, withGitHub(gh)).App
		app.DroppedStatuses = tc.db
		r := app.startFactReads(context.Background(), app.GitHub, "acme", "app", 7, &pr, nil, nil, trusted)
		ci, err := r.ci.Wait()
		r.stop()
		if err != nil || ci.State != github.ChecksPassing {
			// "ci" isn't required, so the read is green either way.
			t.Fatalf("%s: CI %+v, %v", tc.name, ci, err)
		}
		app.waitBackground()
		want := store.DroppedRead{PR: 7, Complete: true,
			Dropped: []store.DroppedStatus{{Name: "ci", Login: "octo-owner", AccountID: 42}},
			Trusted: []store.DroppedStatus{{Name: "deploy", Login: "octo-owner", AccountID: 42}}}
		tc.db.mu.Lock()
		if len(tc.db.reads) != 1 || tc.db.repos[0] != "acme/app" || !reflect.DeepEqual(tc.db.reads[0], want) {
			t.Fatalf("%s: saved %v %+v, want %+v", tc.name, tc.db.repos, tc.db.reads, want)
		}
		tc.db.mu.Unlock()
	}
	// Each CI read asked for the statuses once: saving them read nothing.
	mu.Lock()
	defer mu.Unlock()
	if n := reads["/repos/acme/app/commits/"+head+"/statuses"]; n != 2 {
		t.Fatalf("statuses read %d times for two decisions, want 2", n)
	}
	// Besides the routes, only the pull request's changes are asked for
	// (not answered here: they don't hold up the CI read).
	changes := []string{"/repos/acme/app/pulls/7/", "/repos/acme/app/compare/"}
	for path := range reads {
		if _, ok := routes[path]; !ok && !slices.ContainsFunc(changes, func(pre string) bool { return strings.HasPrefix(path, pre) }) {
			t.Fatalf("unexpected read %s", path)
		}
	}
}

// Without a store, or with nothing to save or clear, nothing is saved.
func TestNoteDroppedStatusesNothing(t *testing.T) {
	t.Parallel()
	app := newWebTest(t).App
	app.noteDroppedStatuses(context.Background(), "acme/app", 7, github.CI{DroppedStatuses: []github.StatusAccount{{Name: "ci", Login: "x"}}})
	db := &droppedStore{}
	app.DroppedStatuses = db
	app.noteDroppedStatuses(context.Background(), "acme/app", 7, github.CI{}) // statuses not all read, none noted
	app.waitBackground()
	if len(db.reads) != 0 {
		t.Fatalf("saved %+v", db.reads)
	}
}
