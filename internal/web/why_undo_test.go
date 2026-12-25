package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
)

// whyUndoSite is undoMergeSite with a why page that has something to show.
func whyUndoSite(t *testing.T, perm, who string) (string, *Server, *undoGitHub, *http.Client) {
	t.Helper()
	srv, app, g, browser := undoMergeSite(t, perm, who)
	app.Why = fakeWhy{evs: []events.Event{{At: time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC), Repo: "acme/app", Kind: events.PROpened, PR: 7}}}
	return srv.URL, app, g, browser
}

const undoButton = `href="/r/acme/app/pr/7?undo=1#task-action">Undo this merge`

func TestWhyPageUndoButton(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, perm, who string
		want            bool
	}{
		{"admin, Mergepace merged", "admin", events.MergedByMergepace(), true},
		{"write, Mergepace merged", "write", events.MergedByMergepace(), true},
		{"read only", "read", events.MergedByMergepace(), false},
		{"a person merged", "admin", "octo", false},
		{"an agent merged", "admin", "agent:octo/builder-a", false},
		{"no merge record", "admin", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			site, _, g, browser := whyUndoSite(t, c.perm, c.who)
			code, body := whyPage(t, browser, site, "/r/acme/app/pr/7")
			if code != http.StatusOK {
				t.Fatalf("status %d", code)
			}
			if got := strings.Contains(body, undoButton); got != c.want {
				t.Errorf("button shown = %v, want %v\n%s", got, c.want, body)
			}
			if w, _ := g.snapshot(); len(w) != 0 {
				t.Errorf("the why page wrote: %v", w)
			}
			// #192: the button is the page's one action, not a loose link.
			card := regexp.MustCompile(`(?s)<section[^>]*id="task-action".*?</section>`).FindString(body)
			if got := strings.Contains(card, `class="button danger ui-act" href="/r/acme/app/pr/7?undo=1#task-action"`); got != c.want {
				t.Errorf("button in the page's action = %v, want %v\n%s", got, c.want, body)
			}
			if strings.Contains(body, `class="actions"`) {
				t.Errorf("a loose actions paragraph is left:\n%s", body)
			}
		})
	}
}

func TestWhyPageUndone(t *testing.T) {
	t.Parallel()
	site, app, _, browser := whyUndoSite(t, "admin", events.MergedByMergepace())
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.MergeUndone, PR: 7, Detail: "51"})
	_, body := whyPage(t, browser, site, "/r/acme/app/pr/7")
	if strings.Contains(body, "Undo this merge") || !strings.Contains(body, "Undone: #51 reverts it") || !strings.Contains(body, "/pull/51") {
		t.Errorf("an undone merge's page:\n%s", body)
	}
}

// Opening the why page asks the code host for nothing.
func TestWhyPageUndoMakesNoHostCalls(t *testing.T) {
	t.Parallel()
	site, app, _, browser := whyUndoSite(t, "admin", events.MergedByMergepace())
	var calls atomic.Int32
	app.RevertHost = hostCallCounter{n: &calls}
	if _, body := whyPage(t, browser, site, "/r/acme/app/pr/7"); !strings.Contains(body, undoButton) {
		t.Fatalf("no button:\n%s", body)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d code host calls", n)
	}
}

// hostCallCounter counts the calls that would reach the code host (Info is
// local); any other method would panic on the nil Host.
type hostCallCounter struct {
	codehost.Host
	n *atomic.Int32
}

func (hostCallCounter) Info() codehost.Info { return codehost.Info{Title: "Forge"} }

func (c hostCallCounter) Repo(context.Context, string) (codehost.Repo, error) {
	c.n.Add(1)
	return codehost.Repo{}, nil
}
