package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

type giveBackBook struct {
	mu    sync.Mutex
	saved map[string][]route.GiveBack
	err   error
}

func (b *giveBackBook) SaveGiveBack(_ context.Context, _, task string, g route.GiveBack) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.saved[task] = append([]route.GiveBack{g}, b.saved[task]...)
	return nil
}

func (b *giveBackBook) GiveBacks(_ context.Context, _ string, tasks []string) (map[string][]route.GiveBack, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	out := map[string][]route.GiveBack{}
	for _, t := range tasks {
		if l := b.saved[t]; len(l) > 0 {
			out[t] = slices.Clone(l)
		}
	}
	return out, nil
}

func (b *giveBackBook) EndGiveBacks(_ context.Context, _, task string, upTo time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.saved[task] = slices.DeleteFunc(b.saved[task], func(g route.GiveBack) bool { return !g.At.After(upTo) })
	return nil
}

// count is how many give-backs task has saved.
func (b *giveBackBook) count(task string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.saved[task])
}

// failWith makes every call fail with err (nil: none fails).
func (b *giveBackBook) failWith(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

// givenBackIssues: #55 was given back twice (givenBackSite), #56 is free.
const givenBackIssues = `[
{"number":55,"title":"Flaky test","body":"Paths: web/a.go\n\n**Done when**\n- [x] It is found.\n- [ ] It passes 50 times in a row.","author_association":"MEMBER"},
{"number":56,"title":"Plain","body":"Paths: web/b.go","author_association":"MEMBER"}]`

// givenBackSite is taskSite with #55 given back twice with no pull request.
func givenBackSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *giveBackBook) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, givenBackIssues, config.Default().Ideas)
	at := time.Now().Add(-time.Hour)
	book := &giveBackBook{saved: map[string][]route.GiveBack{"#55": {{At: at.Add(20 * time.Minute)}, {At: at}}}}
	app.Router.GiveBacks = book
	return srv, app, c, book
}

// handOutForm is the start of the set-aside row's Hand it out again form.
const handOutForm = `<form method="post" action="/r/acme/app/tasks/hand-out-again" hx-post="/r/acme/app/tasks/hand-out-again" hx-target="#live" hx-swap="innerHTML" hx-sync="this:drop" hx-include="#agents-seen[open] input[name=seen_open]" class="ui-act"><input type="hidden" name="task" value="`

// A task given back twice with no pull request shows in Needs you as set
// aside, through the same row and Hand it out again as a task over its
// review rounds (#5114): why, what is left of its Done when, and Close on
// GitHub. Allow doesn't release it; Hand it out again starts its count
// over, and the next next_task hands it out.
func TestGivenBackNeedsYou(t *testing.T) {
	t.Parallel()
	srv, app, c, book := givenBackSite(t, "write")
	if w := waitsFor(t, app, "#55"); w != route.GivenBackWaits {
		t.Fatalf("#55 before: %q", w)
	}
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	for _, want := range []string{"#55 “Flaky test”", heldWhyGivenBack, "Still to do: It passes 50 times in a row.", handOutForm + "#55", ">Hand it out again</button>", `Close on GitHub ↗</a>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("Needs you lacks %q:\n%s", want, body)
		}
	}
	if n := strings.Count(body, ">Hand it out again</button>"); n != 1 {
		t.Fatalf("%d Hand it out again buttons, want 1:\n%s", n, body)
	}
	if strings.Contains(body, "Still to do: It is found.") || strings.Contains(body, allowForm+"#55") || strings.Contains(body, "for you to allow") {
		t.Fatalf("a done line, or an allow item:\n%s", body)
	}
	// Allow is for tasks held for an allow: this one stays set aside.
	if code, _ := pressAllow(t, c, srv, srv.URL, "#55"); code == http.StatusSeeOther || book.count("#55") != 2 {
		t.Fatalf("Allow released a task given back: %d, %d give-backs", code, book.count("#55"))
	}
	const path = "/r/acme/app/tasks/hand-out-again"
	// Not set aside.
	if code, _, msg := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#56"}}); code != http.StatusConflict || !strings.Contains(msg, "isn't set aside") {
		t.Fatalf("#56: %d %q", code, msg)
	}
	// The give-backs can't be read: nothing changes (fail closed).
	book.failWith(errors.New("db down"))
	if code, _, msg := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#55"}}); code != http.StatusServiceUnavailable || !strings.Contains(msg, "Try again") {
		t.Fatalf("db down: %d %q", code, msg)
	}
	book.failWith(nil)
	if book.count("#55") != 2 {
		t.Fatal("a refused press started the count over")
	}
	if code, _, msg := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#55"}}); code != http.StatusSeeOther {
		t.Fatalf("hand it out again: %d %q", code, msg)
	}
	if n := book.count("#55"); n != 0 {
		t.Fatalf("%d give-backs left", n)
	}
	res, err := app.Router.Next(context.Background(), "acme/app", "octo/b1")
	if err != nil || res.Task == nil || res.Task.Ref != "#55" {
		t.Fatalf("next_task after Hand it out again: %+v %v, want #55", res, err)
	}
}

// Without write access the row shows without the button, saying who can,
// and a press is refused: the task stays set aside.
func TestGivenBackWithoutWriteAccess(t *testing.T) {
	t.Parallel()
	srv, app, c, book := givenBackSite(t, "read")
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, heldWhyGivenBack) || strings.Contains(body, handOutForm+"#55") || !strings.Contains(body, "can hand it out again here") {
		t.Fatalf("read access: the row without a button expected:\n%s", body)
	}
	if code, _, _ := postAgentsForm(t, c, srv.URL, "/r/acme/app/tasks/hand-out-again", "", url.Values{"task": {"#55"}}); code != http.StatusForbidden {
		t.Fatalf("read access handed it out again: %d", code)
	}
	if n := book.count("#55"); n != 2 || waitsFor(t, app, "#55") != route.GivenBackWaits {
		t.Fatalf("refused press changed the count: %d", n)
	}
}

// A planner's start_info lists a task given back in set_aside, with its own
// note and no pull request to close (#5114).
func TestGivenBackPlannerRows(t *testing.T) {
	t.Parallel()
	_, app, _, _ := givenBackSite(t, "write")
	got := app.givenBackRows(context.Background(), "acme/app", nil)
	if len(got) != 1 || got[0].Task != "#55" || !got[0].GivenBack || got[0].PR != 0 || got[0].Note != givenBackNote {
		t.Fatalf("set_aside rows: %+v", got)
	}
	// Already listed (or the list full): not again.
	if again := app.givenBackRows(context.Background(), "acme/app", got); len(again) != 0 {
		t.Fatalf("listed twice: %+v", again)
	}
}

// repo_status's held line names a task given back, what is left of it and
// what to do next (#5300).
func TestHeldTaskLinesGivenBack(t *testing.T) {
	t.Parallel()
	rows := heldRowsWith(changeLinks{Web: "https://github.com"}, "acme/app", []route.Queued{{
		Task:     route.Task{Ref: "#55", Number: 55, Paths: []string{"a.go"}},
		WaitsFor: route.GivenBackWaits,
		Check:    taskcheck.Task{Body: "Done when:\n- [x] Found.\n- [ ] It passes.\n- [ ] Docs."},
	}}, nil)
	got := heldTaskLines(rows)
	if len(got) != 1 || !strings.Contains(got[0], "#55 waits for a person: builders gave it back twice with no pull request.") ||
		!strings.Contains(got[0], "It passes.; Docs.") || strings.Contains(got[0], "Found.") || !strings.Contains(got[0], "Hand it out again") {
		t.Fatalf("held lines: %q", got)
	}
	// The org page's held list is for allows only.
	if r := heldRows(changeLinks{Web: "https://github.com"}, "acme/app", []route.Queued{{Task: route.Task{Ref: "#55"}, WaitsFor: route.GivenBackWaits}}); len(r) != 0 {
		t.Fatalf("heldRows: %+v", r)
	}
}

// wordCount counts the words of a line of text.
