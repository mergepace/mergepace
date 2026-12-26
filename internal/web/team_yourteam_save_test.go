package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/team"
)

// Your team's save writes the settings it changes (the planner here) at
// the repository's level too (#2810), as the person who saved.
func TestYourTeamSavedAtLevel(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	fl := heldLevels(app)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	r := launcher.Launcher{ID: "routine-1", Repo: "acme/app", Kind: "webhook", URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	r.Sealed = sealer.Seal(r.ID, "s3cret")
	app.Launch.Store, app.Launch.Sealer = &fakeLaunchers{saved: map[string]launcher.Launcher{r.ID: r}}, sealer
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?team=full_team")
	v, cf := teamVersionRE.FindStringSubmatch(teamBlock(b)), teamConfirmRE.FindAllStringSubmatch(teamBlock(b), -1)
	if v == nil || cf == nil {
		t.Fatalf("no list before saving:\n%s", b)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/team",
		strings.NewReader(url.Values{"answer": {"full_team"}, "v": {v[1]}, "confirm": {html.UnescapeString(cf[len(cf)-1][1])}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || saves[0].who.Login != "octo" || saves[0].who.ID == "" {
		t.Fatalf("saves at the level: %+v", saves)
	}
	if got := heldWritten(fl)[levels.Planner]; got != app.Settings.For("acme/app").Apply(app.Settings.Base).PlannerLevel() {
		t.Fatalf("planner at the level: %v", got)
	}
}

// The list before saving sends the versions of the repository's level it
// was shown with, so a save over someone else's newer change saves nothing
// and says so in the same words as the other saves.
func TestYourTeamSaveConflict(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	fl := heldLevels(app)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	r := launcher.Launcher{ID: "routine-1", Repo: "acme/app", Kind: "webhook", URL: "https://hooks.example.com/x", Role: launcher.RoleBuilder,
		Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}, RunsAs: "octo"}
	r.Sealed = sealer.Seal(r.ID, "s3cret")
	app.Launch.Store, app.Launch.Sealer = &fakeLaunchers{saved: map[string]launcher.Launcher{r.ID: r}}, sealer
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?team=full_team")
	v, cf, lv := teamVersionRE.FindStringSubmatch(teamBlock(b)), teamConfirmRE.FindAllStringSubmatch(teamBlock(b), -1), regexp.MustCompile(`name="lv" value="([^"]*)"`).FindStringSubmatch(teamBlock(b))
	if v == nil || cf == nil || lv == nil || lv[1] != "-" {
		t.Fatalf("the list sends no versions of the level:\n%s", b)
	}
	// Someone else changes the planner after the page was opened.
	fl.set(&fl.repo, levelsRepo, levels.Planner, levels.Entry{Value: config.PlannerQuestions})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/team",
		strings.NewReader(url.Values{"answer": {"full_team"}, "v": {v[1]}, heldField: {lv[1]},
			"confirm": {html.UnescapeString(cf[len(cf)-1][1])}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "Someone else changed this at 14:02. Reload to see their change, then make yours again.") {
		t.Fatalf("conflict: %d\n%s", resp.StatusCode, body)
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves at levels after a conflict", n)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("repo_settings saved after a conflict")
	}
}

// With merge rules set at the organization and none on the repository
// (#2839), Your team reads and saves against the rules the levels above
// put in force, not the server's: an answer whose rules are the
// organization's changes nothing, and another is measured against them and
// saved, with no "changed since".
func TestYourTeamUnderInheritedRules(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	// The organization sets the merge rules (Just me's: "I'll approve").
	justMe := app.Settings.Base
	justMe.Merge, _ = mergerule.Preset("tests_pass")
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: justMe.Merge})

	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?team=small_team")
	if strings.Contains(b, "Merge rules") {
		t.Fatalf("the list changes merge rules the organization sets:\n%s", b)
	}
	v, cf := teamVersionRE.FindStringSubmatch(teamBlock(b)), teamConfirmRE.FindAllStringSubmatch(teamBlock(b), -1)
	if v == nil || cf == nil {
		t.Fatalf("no list before saving:\n%s", b)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/team",
		strings.NewReader(url.Values{"answer": {"small_team"}, "v": {v[1]}, "confirm": {html.UnescapeString(cf[len(cf)-1][1])}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := heldWritten(fl)[levels.Merge]; ok {
		t.Fatalf("a merge rule was written at the level: %+v", heldWritten(fl)[levels.Merge])
	}
}

// Who works here sets roles only (#3309): saving any answer, where nobody
// but you can approve or where someone else can, leaves the merge rules
// exactly as they were. Who may merge is Rules' to change.
func TestYourTeamNeverChangesMergeRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		approvers func(context.Context, string, string) ([]string, error)
		answer    string
	}{
		{"solo small team", func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }, "small_team"},
		{"solo full team", func(context.Context, string, string) ([]string, error) { return []string{"octo"}, nil }, "full_team"},
		{"another approver", func(context.Context, string, string) ([]string, error) { return []string{"octo", "alice"}, nil }, "small_team"},
		{"approvers unknown", func(context.Context, string, string) ([]string, error) { return nil, errors.New("down") }, "full_team"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c := signedInMergeSite(t)
			h.mu.Lock()
			h.octo = "admin"
			h.mu.Unlock()
			app.approversFn = tc.approvers
			before := app.Settings.For("acme/app").Apply(app.Settings.Base).Merge
			_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?team="+tc.answer)
			if strings.Contains(b, "Merge rules") || strings.Contains(b, "question 3") {
				t.Fatalf("the list mentions merge answers:\n%s", b)
			}
			v, cf := teamVersionRE.FindStringSubmatch(teamBlock(b)), teamConfirmRE.FindAllStringSubmatch(teamBlock(b), -1)
			if v == nil || cf == nil {
				t.Fatalf("no list before saving:\n%s", b)
			}
			form := url.Values{"answer": {tc.answer}, "v": {v[1]}, "confirm": {html.UnescapeString(cf[len(cf)-1][1])}}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/team", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", srv.URL)
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("save: %d", resp.StatusCode)
			}
			cfg := app.Settings.For("acme/app").Apply(app.Settings.Base)
			if got := team.InForce(cfg); got != team.Answer(tc.answer) {
				t.Fatalf("in force: %s", got)
			}
			if !sameRules(cfg.Merge, before) || app.Settings.For("acme/app").Merge != nil {
				t.Errorf("merge rules changed:\n was %+v\n now %+v", before, cfg.Merge)
			}
		})
	}
}
