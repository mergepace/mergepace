package web

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/whoseturn"
)

// The change's own page has "Start an agent again" (#1955) for the people
// who see it on Today, for a change whose agent gave up, and for nobody else.
func TestStartAgainOnChangePage(t *testing.T) {
	t.Parallel()
	gaveUp := stuckPRLine(stuck.FailingNotFixed)
	pressed := gaveUp
	pressed.Note = "An agent is starting."
	labels := func(a *taskAction) (out []string) {
		for _, b := range a.Buttons {
			out = append(out, b.Label)
		}
		return out
	}
	for _, c := range []struct {
		name string
		d    liveData
		want bool
	}{
		{"may start", liveData{CanStartAgain: true, Stuck: []stuckLine{gaveUp}}, true},
		{"may not start: lines only", liveData{Stuck: []stuckLine{gaveUp}}, false},
		{"another kind of stuck item", liveData{CanStartAgain: true, Stuck: []stuckLine{stuckPRLine(stuck.ChecksMissing)}}, false},
		{"another change", liveData{CanStartAgain: true, Stuck: []stuckLine{func() stuckLine { l := gaveUp; l.Ref = "PR #43"; return l }()}}, false},
		{"already pressed", liveData{CanStartAgain: true, Stuck: []stuckLine{pressed}}, false},
		{"not on Today", liveData{CanStartAgain: true}, false},
	} {
		a := withStartAgain(&taskAction{Title: "Waits for its author"}, c.d, "acme/app", "/r/acme/app/pr/42", 42)
		got := strings.Join(labels(a), ",") == whoseturn.StartAgainAction
		if got != c.want {
			t.Errorf("%s: buttons %v, want button %v", c.name, labels(a), c.want)
		}
		if got {
			b := a.Buttons[0]
			if b.Post != "/r/acme/app"+startBuilderPath || b.Fields[0].Value != "42" || b.Fields[len(b.Fields)-1].Value != "/r/acme/app/pr/42" {
				t.Errorf("%s: the button posts %q %+v, not Today's press for #42 back to the page", c.name, b.Post, b.Fields)
			}
		}
	}
}

// The press from the change's own page comes back to that page and starts
// one run, the same press as Today's.
func TestStartAgainPressComesBackToChangePage(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := heldSite(t, "write")
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-1": {ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	var mu sync.Mutex
	kicks := 0
	app.Launch.Kick = func(string) { mu.Lock(); kicks++; mu.Unlock() }
	seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{stuckPRLine(stuck.FailingNotFixed)}}, false)
	code, loc, body := postNoFollow(t, c, srv.URL, "/r/acme/app"+startBuilderPath, url.Values{"pr": {"42"}, "back": {"/r/acme/app/pr/42"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/pr/42" {
		t.Fatalf("press = %d to %q, want a redirect to the change's page:\n%s", code, loc, body)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := asks(app); len(got) != 1 || got[0].PR != 42 || kicks != 1 {
		t.Errorf("asks %+v, kicks %d, want one of each for #42", got, kicks)
	}
}
