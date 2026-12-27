package web

import (
	"context"
	"strings"
	"time"

	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/agentplan"
)

// forgetTeamFacts drops the facts this copy holds, for a test that changes
// what the router reads between two visits.
func forgetTeamFacts(app *Server) {
	app.teamFacts.Mu.Lock()
	app.teamFacts.M = nil
	app.teamFacts.Mu.Unlock()
}

// getTeamWarm is GET url (a Agents page) once the saved facts the page is
// drawn from exist: a first visit has none and shows a placeholder while
// one read fills them in (teamsnap.go), so it visits once, waits for that
// read, and answers with the visit after.
func getTeamWarm(t *testing.T, c *http.Client, app *Server, url string) (int, string) {
	t.Helper()
	get(t, c, url)
	app.WaitTeamReads()
	return getTeam(t, c, url)
}

func teamSnapSite(t *testing.T, st PageSnapStore, read func(ctx context.Context, repo string) (teamPageFacts, bool)) (string, *Server, *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.KeepPageSnaps(st)
	app.readTeamFactsFn = read
	return srv.URL, app, c
}

func savedTeam(t *testing.T, st PageSnapStore, d teamPageFacts, at time.Time) {
	t.Helper()
	data, err := encodeTeamFacts(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SavePageSnap(context.Background(), "acme/app", "team", data, at); err != nil {
		t.Fatal(err)
	}
}

// With saved facts and a git host that doesn't answer, Team answers at
// once with the saved plan and its age, and asks for the fresh one.
func TestTeamShowsSavedFactsWhileTheGitHostIsSlow(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	saved := teamPageFacts{PlanOK: true, Plan: agentplan.Plan{Text: "saved plan"}}
	release := make(chan struct{})
	base, app, c := teamSnapSite(t, st, func(ctx context.Context, repo string) (teamPageFacts, bool) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return teamPageFacts{}, false
	})
	savedTeam(t, st, saved, time.Now().Add(-15*time.Minute))
	_, body := getTeam(t, c, base+"/r/acme/app/agents")
	if !strings.Contains(body, "What it needs is from 15 minutes ago · updating") {
		t.Errorf("Team doesn't say how old the saved facts are:\n%s", body)
	}
	if !strings.Contains(body, `hx-get="/r/acme/app/agents/needs"`) {
		t.Errorf("Team doesn't ask for the fresh plan:\n%s", body)
	}
	close(release)
	app.WaitTeamReads()
}

// A copy with an empty memory answers from the database: the saved facts
// are what the first visit shows, with no read finished yet.
func TestTeamNewCopyAnswersFromTheDatabase(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	savedTeam(t, st, teamPageFacts{PlanOK: true, Logins: []string{"octo"}, Known: true}, time.Now().Add(-time.Hour))
	_, app, _ := teamSnapSite(t, st, func(context.Context, string) (teamPageFacts, bool) { return teamPageFacts{}, false })
	app.Router = nil
	v, updated := app.teamFactsFor(nil, "acme/app")
	if !v.Has || !v.Known || len(v.Logins) != 1 || !strings.Contains(updated, "from 1 hour ago") {
		t.Errorf("facts %+v, %q", v, updated)
	}
	app.WaitTeamReads()
}

// A read that made no plan is not saved, so it never replaces good facts.
func TestTeamFactsSavedOnlyWhenRead(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	_, app, _ := teamSnapSite(t, st, func(context.Context, string) (teamPageFacts, bool) { return teamPageFacts{}, false })
	app.teamFactsFor(nil, "acme/app")
	app.WaitTeamReads()
	if _, _, found, _ := st.PageSnap(context.Background(), "acme/app", "team"); found {
		t.Error("a read with no plan was saved")
	}
}

// Saving the team decides from fresh data: a post's answer never takes the
// saved approvers, and a page after it reads them fresh.
func TestTeamSaveIgnoresSavedFacts(t *testing.T) {
	t.Parallel()

	st := &MemoryPageSnaps{}
	_, app, _ := teamSnapSite(t, st, func(context.Context, string) (teamPageFacts, bool) { return teamPageFacts{}, false })
	app.approversFn = func(context.Context, string, string) ([]string, error) { return []string{"a"}, nil }
	saved := &teamFactsView{teamPageFacts: teamPageFacts{Known: true, Logins: []string{"a", "b", "c"}}, Has: true}
	visit := context.WithValue(context.Background(), teamFactsKey{}, saved)
	if n, ok := app.teamApprovers(visit, "acme/app", nil); !ok || n != 2 {
		t.Errorf("a visit counts %d, %v: want the saved 2", n, ok)
	}
	if n, ok := app.teamApprovers(context.Background(), "acme/app", nil); !ok || n != 0 {
		t.Errorf("a post counts %d, %v: want the fresh 0", n, ok)
	}
	// Other reviewers than the saved read's: the saved list isn't used, and
	// the git host isn't asked for a visit.
	if n, ok := app.teamApprovers(visit, "acme/app", []string{"bot"}); ok && n == 2 {
		t.Errorf("saved approvers used with other reviewers: %d", n)
	}
}
