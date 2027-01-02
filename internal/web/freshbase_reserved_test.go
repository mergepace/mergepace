package web

import (
	"context"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
)

// #1887: a pull request Mergepace is still merging, or has put in the code
// host's merge queue, keeps its folders for the fresh-base rule until the
// code host confirmed the merge: its answer to Mergepace's own merge, or
// the pr_merged event, whichever comes first.

// reservedCopies is #42's site (approvedSite: it changes web/) as one
// copy, or as two copies on one database, one host. The first copy merges
// #42; the pull request that may wait for it is checked on the last one.
func reservedCopies(t *testing.T, two bool) (merger, checker *Server, h *prHost) {
	t.Helper()
	a, h := approvedSite(t, true)
	if !two {
		return a, a, h
	}
	db := sharedDB(t)
	b, _ := approvedSite(t, true)
	b.GitHub = a.GitHub // one host: the same base branch
	a.FreshPasses, b.FreshPasses = db, db
	return a, b, h
}

// onMerge calls during while the code host holds Mergepace's merge of #42,
// before it answers (a fake in front of app's).
func onMerge(t *testing.T, app *Server, during func()) {
	t.Helper()
	target, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	var front *httputil.ReverseProxy
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/pulls/42/merge") {
			once.Do(during)
		}
		front.ServeHTTP(w, r)
	}))
	front = httputil.NewSingleHostReverseProxy(target)
	front.Transport = srv.Client().Transport // the fakes share one certificate
	app.GitHub.BaseURL = srv.URL
}

// heldFor checks #43, changing web/ as #42 does, on app and says whether
// the fresh-base rule holds it for #42.
func heldFor(t *testing.T, app *Server) bool {
	t.Helper()
	a := freshAnswer(43, "bbb", "web")
	held := app.freshHold(a, false)
	if held && a.brake != "Waiting: #42 merges first" {
		t.Fatalf("#43 held for something else: %q", a.brake)
	}
	return held
}

// mergedEvent is the code host's pr_merged event for #42, heard by app.
func mergedEvent(app *Server) {
	app.Events.Add(events.Event{At: app.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 42})
}

func TestFreshBaseReservedKeepsFolders(t *testing.T) {
	t.Parallel()

	for _, two := range []bool{false, true} {
		name := "memory"
		if two {
			name = "two copies"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			t.Run("merged", func(t *testing.T) {
				t.Parallel()
				a, b, h := reservedCopies(t, two)
				var during bool
				onMerge(t, a, func() { during = heldFor(t, a) && heldFor(t, b) })
				a.runCheck(context.Background(), "acme/app", 42, 0)
				if got := merges(h); len(got) != 1 {
					t.Fatalf("merges: %v", got)
				}
				if !during {
					t.Fatal("#43 let through while #42's merge had no answer yet")
				}
				// The code host's answer frees them on the copy that merged.
				if heldFor(t, a) {
					t.Fatal("#43 still held after the code host merged #42")
				}
			})

			t.Run("refused", func(t *testing.T) {
				t.Parallel()
				a, b, h := reservedCopies(t, two)
				h.mu.Lock()
				h.mergeErr = http.StatusMethodNotAllowed
				h.mu.Unlock()
				var during bool
				onMerge(t, a, func() { during = heldFor(t, a) && heldFor(t, b) })
				a.runCheck(context.Background(), "acme/app", 42, 0)
				if got := merges(h); len(got) != 1 {
					t.Fatalf("merges: %v", got)
				}
				if !during {
					t.Fatal("#43 let through while #42's merge had no answer yet")
				}
				// Refused: #42's pass goes on as today, so #43 waits.
				if !heldFor(t, a) || !heldFor(t, b) {
					t.Fatal("a refused merge freed #42's folders")
				}
			})

			t.Run("event before the answer", func(t *testing.T) {
				t.Parallel()
				a, b, h := reservedCopies(t, two)
				var during bool
				onMerge(t, a, func() {
					mergedEvent(a)
					mergedEvent(b)
					during = heldFor(t, b)
				})
				a.runCheck(context.Background(), "acme/app", 42, 0)
				if got := merges(h); len(got) != 1 {
					t.Fatalf("merges: %v", got)
				}
				if during {
					t.Fatal("#43 still held after the pr_merged event")
				}
			})

			t.Run("merge queue", func(t *testing.T) {
				t.Parallel()
				a, b, _ := reservedCopies(t, two)
				q := registerFakeQueue()
				a.Settings.Base.Merge.Queue = q.name
				a.runCheck(context.Background(), "acme/app", 42, 0)
				if got := q.calls(); len(got) != 1 {
					t.Fatalf("queued: %v", got)
				}
				// In the queue, not merged: it keeps its folders.
				if !heldFor(t, a) || !heldFor(t, b) {
					t.Fatal("#43 let through while #42 waits in the merge queue")
				}
				// The queue merged it: the pr_merged event frees them.
				mergedEvent(a)
				mergedEvent(b)
				if heldFor(t, b) {
					t.Fatal("#43 still held after the queue merged #42")
				}
			})
		})
	}
}

// The place in the hour's merges is still taken while the merge has no
// answer: two checks at once can't both take the last place.
func TestReserveMergeCountsUnconfirmed(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	p := capOf(1)
	if !app.reserveMerge(context.Background(), "acme/app", 42, p) {
		t.Fatal("first place refused")
	}
	if app.reserveMerge(context.Background(), "acme/app", 43, p) {
		t.Fatal("a second merge took the last place while the first had no answer")
	}
	app.queue().confirmMerge("acme/app", 42)
	if app.reserveMerge(context.Background(), "acme/app", 43, p) {
		t.Fatal("a confirmed merge gave its place back")
	}
	if _, ok := app.mergedByMergepace("acme/app", 42); !ok {
		t.Fatal("not counted as merged by Mergepace")
	}
}
