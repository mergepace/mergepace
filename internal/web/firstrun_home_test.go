package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Someone whose agents already work in one repository isn't new: opening
// another one never brings the first run back above All repositories
// (#1063). While none of theirs is done, it shows.
func TestHomeFirstRunHidesOnceAnyRepoDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*Server)
		want bool
	}{
		{"none done", func(*Server) {}, true},
		{"the other one seen done", func(s *Server) { s.firstLabels.noteDone("acme/web") }, false},
		{"the other one noted done by another copy", func(s *Server) {
			s.note(context.Background(), "acme/web", setupcheck.Noted{FirstRunDone: s.Now()})
		}, false},
		{"an agent's pull request merged in the other one", func(s *Server) {
			s.Events.Add(events.Event{Repo: "acme/web", Kind: events.PRMerged, Agent: "octo/builder-1", Task: "#3", Detail: "agent squash"})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
			srv, app, c, key, _, answer := homeFastSite(t, lists, snaps)
			answer()
			app.Setup = firstNotes{firstSetup: &firstSetup{label: labelThereRow}, r: &setupcheck.Runner{}}
			if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app", "acme/web"}, time.Now()); err != nil {
				t.Fatal(err)
			}
			tc.set(app)
			// acme/app is first in the list, so the first run is about it.
			_, body := fetch(t, c, srv.URL+"/")
			if got := strings.Contains(body, `id="first-run"`); got != tc.want {
				t.Errorf("the first run shows: %v, want %v\n%.1500s", got, tc.want, body)
			}
		})
	}
}
