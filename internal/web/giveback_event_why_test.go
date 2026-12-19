package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
)

// A claim given back with a why says it on the activity log's "gave back"
// line (#82); one given back without a why reads as before.
func TestGaveBackLineShowsWhy(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	app.Router.Leases.OnEvent = app.ClaimEvent
	now := time.Now()
	l1, _ := app.Router.Leases.Grant("acme/app", "octo/b1", "#7", []string{"a.go"}, 2*time.Hour, now)
	app.Router.NoteGiveBackWhy("acme/app", "#7", "the Paths line misses b.go")
	if err := app.Router.Leases.Release(l1.ID); err != nil {
		t.Fatal(err)
	}
	l2, _ := app.Router.Leases.Grant("acme/app", "octo/b2", "#8", []string{"c.go"}, 2*time.Hour, now)
	if err := app.Router.Leases.Release(l2.ID); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == "claim_released" {
			texts = append(texts, eventText(e))
			if e.Task == "#7" && e.Detail != route.GiveBackWhyPrefix+"the Paths line misses b.go" {
				t.Errorf("detail %q", e.Detail)
			}
		}
	}
	got := strings.Join(texts, " | ")
	for _, want := range []string{"b1 gave back #7: the Paths line misses b.go", "b2 gave back #8"} {
		if !strings.Contains(got, want) {
			t.Errorf("activity lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "#8:") {
		t.Errorf("a give-back without a why shows one: %s", got)
	}
}
