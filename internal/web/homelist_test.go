package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const homeChecks = "Checking you can still open each one"

// homeHolds is homeFastSite with acme/app and acme/web saved and Home open on its names.
// From here every wait of a page lasts, and waiting tells when one began. The read of the
// list ends when held is released, with readErr.
func homeHolds(t *testing.T, readErr error) (u string, app *Server, c *http.Client, held *heldList, answer func(), waiting chan struct{}) {
	t.Helper()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	at := time.Now().Add(-3 * time.Minute)
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", at)
	var lasts atomic.Bool
	waiting = make(chan struct{}, 1)
	app.frameAfterFn = func(d time.Duration) <-chan time.Time {
		if !lasts.Load() {
			return firedAfter(d)
		}
		select {
		case waiting <- struct{}{}:
		default:
		}
		return nil
	}
	held.repos = []string{"acme/app", "acme/web"}
	app.setListRepos(func(ctx context.Context, r *http.Request) ([]string, error) {
		repos, err := held.list(ctx, r)
		return repos, errors.Join(err, readErr)
	})
	if _, body := fetch(t, c, srv.URL+"/"); !strings.Contains(body, homeChecks) || !strings.Contains(body, `hx-trigger="load"`) {
		t.Fatalf("Home on a new copy must show the names and ask at once:\n%.1500s", body)
	}
	lasts.Store(true)
	return srv.URL, app, c, held, answer, waiting
}

// While Home has only names, its own ask is held until the list is read, and
// answers with the workspaces: no fixed wait in between (#1650).
func TestHomePartIsHeldUntilTheListIsRead(t *testing.T) {
	t.Parallel()
	u, app, c, held, answer, waiting := homeHolds(t, nil)
	got := make(chan string, 1)
	go func() {
		_, body := fetch(t, c, u+"/home/part")
		got <- body
	}()
	<-waiting
	select {
	case body := <-got:
		t.Fatalf("the part answered before the list was read:\n%.800s", body)
	default:
	}
	answer()
	close(held.release)
	body := <-got
	if strings.Contains(body, homeChecks) || !strings.Contains(body, "acme/app") {
		t.Errorf("once the list is read, the part shows:\n%.1500s", body)
	}
	settleBackground(t, app)
}

// A held ask whose read fails still shows names only, and asks no more.
func TestHomePartHeldReadFails(t *testing.T) {
	t.Parallel()
	u, app, c, held, answer, waiting := homeHolds(t, errors.New("host down"))
	got := make(chan string, 1)
	go func() {
		_, body := fetch(t, c, u+"/home/part")
		got <- body
	}()
	<-waiting
	answer()
	close(held.release)
	body := <-got
	if !strings.Contains(body, homeChecks) || strings.Contains(body, "Saved line of acme/app") || strings.Contains(body, "hx-trigger=\"load") {
		t.Errorf("after a failed read, the part:\n%.1500s", body)
	}
	settleBackground(t, app)
}

// After more than repoListTTL away, Home shows the names at once, as a new
// copy does, never "Reading your repositories…" (#1650).
func TestHomeShowsNamesAfterALongAbsence(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	answer()
	held.repos = []string{"acme/app", "acme/web"}
	close(held.release)
	fetch(t, c, srv.URL+"/")
	settleBackground(t, app)

	app.mu.Lock()
	app.repoLists[key].at = app.Now().Add(-repoListTTL - time.Minute)
	app.mu.Unlock()
	saveHomeRow(t, snaps, "acme/app", "Saved line of acme/app", time.Now())
	again := &heldList{release: make(chan struct{}), repos: []string{"acme/app", "acme/web"}}
	app.setListRepos(again.list)
	_, body := fetch(t, c, srv.URL+"/")
	close(again.release)
	if !strings.Contains(body, homeChecks) || !strings.Contains(body, `href="/r/acme/app"`) {
		t.Errorf("Home after a long absence:\n%.1500s", body)
	}
	if strings.Contains(body, "Saved line of acme/app") || strings.Contains(body, "Reading your repositories") {
		t.Error("Home shows a row before the read confirmed the list, or no names at all")
	}
	settleBackground(t, app)
}
