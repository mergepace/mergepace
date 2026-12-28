package web

import (
	"context"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Issue #147: with no claim held, the "Working now" card asks to connect an
// agent only when no agent has asked for work here for 7 days.
func TestRepoLiveLastAgent(t *testing.T) {
	t.Parallel()

	connect := `href="/r/acme/app/agents?open=addagent"`
	for name, c := range map[string]struct {
		ago      time.Duration // when the agent last asked; 0 for never
		kind     string
		want     []string
		dontWant []string
	}{
		"recent agent, no claim": {ago: 25 * time.Minute, kind: events.ClaimReleased,
			want:     []string{"No agent is working right now.", "Last one: octo/builder-a, 25 minutes ago.", "last asked for work 25 minutes ago"},
			dontWant: []string{connect, "Connect an agent", "No agent is working here."}},
		"recent can_merge question": {ago: 3 * time.Hour, kind: events.CanMerge,
			want:     []string{"Last one: octo/builder-a, 3 hours ago."},
			dontWant: []string{connect}},
		"no agent in 7 days": {ago: 8 * 24 * time.Hour, kind: events.ClaimGranted,
			want:     []string{"No agent is working here.", connect, "Connect an agent", "last asked for work 8 days ago"},
			dontWant: []string{"No agent is working right now."}},
		"never": {
			want:     []string{"No agent is working here.", connect},
			dontWant: []string{"No agent is working right now.", "last asked for work"}},
	} {
		app, srv := boardServer(t)
		if c.ago > 0 {
			app.Events.Add(events.Event{At: time.Now().Add(-c.ago), Repo: "acme/app", Kind: c.kind, Agent: "octo/builder-a", Task: "#5", PR: 9})
		}
		code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
		if code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", name, code, body)
		}
		if strings.ContainsAny(body, "\uE000\uE001\uE002") {
			t.Errorf("%s: a raw ago mark reached the page:\n%s", name, body)
		}
		body = withoutAgoTimes(body)
		for _, w := range c.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: page doesn't say %q:\n%s", name, w, body)
			}
		}
		for _, w := range c.dontWant {
			if strings.Contains(body, w) {
				t.Errorf("%s: page says %q:\n%s", name, w, body)
			}
		}
	}
}

// While the settings in force can't be told, the board says that, with
// what to do, not that GitHub couldn't be read.
func TestRepoLiveSettingsUnknown(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Router.ConfigFor = func(string) (config.Config, error) {
		return config.Config{}, settings.ErrRepoIDUnknown
	}
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || !strings.Contains(body, html.EscapeString(settings.ErrRepoIDUnknown.Error())) ||
		strings.Contains(body, "Couldn&#39;t read this repository from GitHub") {
		t.Fatalf("%d\n%s", code, body)
	}
}

// Claims held: the card lists them as before, whatever the last agent was.
func TestRepoLiveClaimsHeld(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Events.Add(events.Event{At: time.Now().Add(-10 * 24 * time.Hour), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "old"})
	app.Router.Next(context.Background(), "acme/app", "builder-1")
	code, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if code != http.StatusOK || !strings.Contains(body, "builder-1") || !strings.Contains(body, "/r/acme/app/task/%23") {
		t.Fatalf("with a claim: %d\n%s", code, body)
	}
	for _, not := range []string{"No agent is working", "Connect an agent", "Last asked for work"} {
		if strings.Contains(body, not) {
			t.Errorf("with a claim, page says %q", not)
		}
	}
}

// botIsAnAgent makes the fake host's "bot" an agent, so its pull request #2
// isn't a person's pull request that blocks tasks (#4087). Call it before
// the first read: the router keeps what it read.
func botIsAnAgent(app *Server) {
	app.Router.AgentPull = func(_ context.Context, _ string, p codehost.Change, _ config.Config) bool {
		return p.AuthorLogin == "bot"
	}
}

// waitingReview makes pull request #2 (open on fakeHost) wait for a
// reviewer agent since its tests passed ago.
func waitingReview(app *Server, ago time.Duration) {
	now := time.Now()
	botIsAnAgent(app)
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
		Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Needs: "Waiting for a review of this commit."}})
	app.Events.Add(events.Event{At: now.Add(-ago), Repo: "acme/app", Kind: events.CIPassed, PR: 2, Detail: "test"})
	// A reviewer was started for it (a hand-out, #664), so it is
	// review_waiting, not review_not_started.
	app.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 2, Head: "abc123", StartID: "s-00aa", At: now.Add(-ago)}))
}
