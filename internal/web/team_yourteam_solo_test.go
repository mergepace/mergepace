package web

import (
	"context"
	"errors"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// #2760: when nobody but you can approve (agents open pull requests under
// your account), Just me isn't recommended: Small team is, the page says
// why in one line, and "Set up my team" opens Small team's list.
func TestYourTeamSolo(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	_, b := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	if !regexp.MustCompile(`Small team</span><span class="choice-line">[^<]*Recommended\.`).MatchString(b) ||
		regexp.MustCompile(`Just me</span><span class="choice-line">[^<]*Recommended\.`).MatchString(b) ||
		!strings.Contains(b, html.EscapeString(teamWhySolo)) {
		t.Fatalf("solo owner:\n%s", b)
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?team=set_up"); !strings.Contains(b, "Set up your team as Small team?") {
		t.Fatalf("Set up my team:\n%s", b)
	}
}

// #2784: for a solo owner on Small team, Your team says risky pull requests
// need a person nobody here can give and offers the Rules choice "Use a
// reviewer agent for risky files"; nothing changes until it is pressed.
func TestYourTeamSoloRisky(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	_, b := getTeamWarm(t, c, app, srv.URL+"/r/acme/app/agents")
	if !strings.Contains(b, `name="answer" value="small_team" checked disabled>`) || !strings.Contains(b, html.EscapeString(teamSoloRiskyText)) ||
		!strings.Contains(b, `name="risky" value="reviewer"`) || !strings.Contains(b, `value="answer:only_docs" class="primary">Use a reviewer agent for risky files</button>`) {
		t.Fatalf("solo owner on Small team:\n%s", b)
	}
	if got := app.Settings.For("acme/app"); got.Merge != nil {
		t.Fatalf("the rules changed without the button: %+v", got.Merge)
	}
}

// #2784: with someone else able to approve, there is no note.
func TestYourTeamNoSoloRiskyNote(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"octo", "alice"}, nil }
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	if _, b := getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, `name="answer" value="small_team" checked disabled>`) || strings.Contains(b, html.EscapeString(teamSoloRiskyText)) {
		t.Fatalf("note with another approver:\n%s", b)
	}
}

// #2760: when who can approve can't be read, nothing is guessed: with
// nothing connected Just me stays recommended, without the solo line.
func TestYourTeamApproversUnknown(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.approversFn = func(context.Context, string, string) ([]string, error) { return nil, errors.New("down") }
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents")
	if !regexp.MustCompile(`Just me</span><span class="choice-line">[^<]*Recommended\.`).MatchString(b) ||
		strings.Contains(b, html.EscapeString(teamWhySolo)) {
		t.Fatalf("approvers unknown:\n%s", b)
	}
}
