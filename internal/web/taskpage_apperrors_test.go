package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeErrorStore is the saved errors, and the task webhook's store as far
// as the pages need it.
type fakeErrorStore struct {
	TaskHookStore
	kinds   []store.AppErrorKind
	watches []apperrors.Watch
	err     error
}

func (f fakeErrorStore) AppErrorKinds(context.Context, string, int) ([]store.AppErrorKind, error) {
	return f.kinds, f.err
}

func (f fakeErrorStore) AppErrorWatchesAll(context.Context, string) ([]apperrors.Watch, error) {
	return f.watches, f.err
}

var errPageNow = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

// errorKindFor is a saved kind whose task's ref is ref.
func errorKindFor(text string) (store.AppErrorKind, string) {
	r := apperrors.Report{Type: "TypeError", File: "app/cart.js", Function: "total"}
	return store.AppErrorKind{Key: r.Key(), Type: r.Type, File: r.File, Function: r.Function, Text: text, Versions: []string{"v7"},
		Seen: 12, FirstSeen: errPageNow.Add(-72 * time.Hour), LastSeen: errPageNow.Add(-time.Hour)}, apperrors.RefPrefix + r.Key()[:apperrors.KindRefLen]
}

// #575: an error task's page says when the error was first seen, how often,
// in which version, the helper's notes as a suggestion, why it waits and the
// result after the deploy. The error's text shows quoted, as plain text with
// no link made from it.
func TestTaskPageShowsTheError(t *testing.T) {
	t.Parallel()
	kind, ref := errorKindFor(`bad <a href="https://evil.example/x">click</a>`)
	own := newFakeOwnTasks()
	text := "An error.\n\nSuggested by `the helper`, from names in the code only. A suggestion, not a fact:\n> Title: Empty cart\n> Likely cause: The total reads a missing list.\n" +
		"\nWaits for `err-other`: the helper thinks they share a cause.\n"
	if _, err := own.PutOwnTask(context.Background(), store.OwnTask{Repo: "acme/app", Ref: ref, Title: "Fix the error", DoneWhen: text, By: apperrors.AskBy}, store.OwnTaskPut{}, errPageNow); err != nil {
		t.Fatal(err)
	}
	w := newWebTest(t, withServer(func(s *Server) {
		s.Now = func() time.Time { return errPageNow }
		s.TaskHooks = fakeErrorStore{kinds: []store.AppErrorKind{kind}, watches: []apperrors.Watch{{Ref: ref, Kinds: []string{ref}, State: apperrors.Fixed, Since: errPageNow.Add(-time.Hour), Fixes: 1}}}
		leases, _ := lease.Open("")
		s.Router = &route.Router{Src: s.GitHub, Leases: leases, Config: config.Default(), Now: time.Now, TaskSources: []route.TaskSource{&route.Builtin{Store: own}}}
		s.Why = fakeWhy{evs: []events.Event{{At: errPageNow.Add(-5 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: ref}}}
	}))
	code, body := whyPage(t, http.DefaultClient, w.Srv.URL, "/r/acme/app/task/"+ref)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	inOrder(t, body, "The error", "Fixed. Not seen in the 48 hours since the deploy.", "It waits for err-other", "First seen:</span> 3 days ago",
		"How often:</span> 12 times", "In version:</span> v7", "Suggested by the helper", "Title: Empty cart", "outside text")
	// whyPage unescapes the page: read the raw one to see what a browser gets.
	resp, err := http.Get(w.Srv.URL + "/r/acme/app/task/" + ref)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "<a href=\"https://evil") || !strings.Contains(string(raw), "bad &lt;a href=&#34;https://evil.example/x&#34;&gt;click&lt;/a&gt;") {
		t.Fatalf("the error's text isn't quoted as plain text:\n%s", raw)
	}
}

// An error task whose errors can't be read shows no error part, and a task
// that isn't from an error never does.
func TestTaskPageWithoutErrors(t *testing.T) {
	t.Parallel()
	_, ref := errorKindFor("x")
	w := newWebTest(t, withServer(func(s *Server) {
		s.TaskHooks = fakeErrorStore{err: errors.New("down")}
		s.Why = fakeWhy{evs: []events.Event{{At: errPageNow, Repo: "acme/app", Kind: events.ClaimGranted, Task: ref}, {At: errPageNow, Repo: "acme/app", Kind: events.ClaimGranted, Task: "#41"}}}
	}))
	for _, task := range []string{ref, "%2341"} {
		if _, body := whyPage(t, http.DefaultClient, w.Srv.URL, "/r/acme/app/task/"+task); strings.Contains(body, "task-error") {
			t.Errorf("%s shows an error part", task)
		}
	}
}
