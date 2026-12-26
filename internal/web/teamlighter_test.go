package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/tierread"
)

// lighterDB is fakeLaunchers with the sizes read and the week's numbers
// for Team's lighter model suggestion (#21).
type lighterDB struct {
	*fakeLaunchers
	mu        sync.Mutex
	read      map[string]string
	week      tierread.Week
	dismissed time.Time
	by        string
}

func (d *lighterDB) TiersRead(context.Context, []string) (map[string]string, error) {
	return d.read, nil
}

func (d *lighterDB) TierWeek(context.Context, string, time.Time) (tierread.Week, error) {
	return d.week, nil
}

func (d *lighterDB) TierSuggestionDismissed(context.Context, string) (time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dismissed, nil
}

func (d *lighterDB) DismissTierSuggestion(_ context.Context, _, by string, until time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dismissed, d.by = until, by
	return nil
}

// Team › Your agents shows "Small tasks could run on a lighter model"
// after a week of reports when light tasks are at least a quarter of the
// builder starts, and not while a builder connection is light, read or
// picked. Dismiss hides it for 30 days, for someone who may change the
// repository.
func TestTeamLighterSuggestion(t *testing.T) {
	t.Parallel()
	app, _, fl := launcherServer(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	const repo = "acme/app"
	fl.saved["l-1"] = launcher.Launcher{ID: "l-1", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Tier: "standard"}
	db := &lighterDB{fakeLaunchers: fl, week: tierread.Week{
		Starts:      map[string]int{"light": 10, "standard": 20},
		Reported:    map[string]int{"light": 10, "standard": 20},
		Tokens:      map[string]int64{"light": 10 * 100_000, "standard": 20 * 400_000},
		FirstReport: now.Add(-8 * 24 * time.Hour),
	}}
	app.Launch.Store = db

	row := app.lighterSuggestion(context.Background(), repo)
	if row == nil || row.Title != "Small tasks could run on a lighter model: about 3M tokens a week" {
		t.Fatalf("row %+v", row)
	}
	if row.Action == nil || row.Action.Label != "Add a light connection" || !strings.Contains(row.Action.Href, "tier=light") ||
		len(row.Also) != 1 || row.Also[0].Post != "/r/acme/app"+lighterDismissPath {
		t.Fatalf("buttons %+v %+v", row.Action, row.Also)
	}
	page, err := app.partial("agents", "yours", pageData{Repo: repo, Lighter: row, AgentsPage: &agentsPageView{Of: "builders"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "about 3M tokens a week") || !strings.Contains(string(page), "Dismiss") {
		t.Fatalf("Team doesn't show it:\n%s", page)
	}

	// A connection read as light already takes them: no suggestion.
	db.read = map[string]string{"l-1": "light"}
	if row := app.lighterSuggestion(context.Background(), repo); row != nil {
		t.Fatalf("suggested with a connection read as light: %+v", row)
	}
	db.read = nil

	// Dismiss: refused without sign-in or for an agent's key, saved for
	// 30 days otherwise.
	site := serveApp(t, app)
	form := url.Values{}
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/r/acme/app"+lighterDismissPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+sharedToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an API key dismissed it: %d", resp.StatusCode)
	}
	if until, _ := db.TierSuggestionDismissed(context.Background(), repo); !until.IsZero() {
		t.Fatal("dismissed on a refused press")
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = noRedirect.PostForm(site.URL+"/r/acme/app"+lighterDismissPath, form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("dismiss: %d", resp.StatusCode)
	}
	if until, _ := db.TierSuggestionDismissed(context.Background(), repo); !until.Equal(now.Add(30 * 24 * time.Hour)) {
		t.Fatalf("dismissed until %v", until)
	}
	if row := app.lighterSuggestion(context.Background(), repo); row != nil {
		t.Fatalf("shown while dismissed: %+v", row)
	}
	now = now.Add(31 * 24 * time.Hour)
	db.week.FirstReport = now.Add(-8 * 24 * time.Hour)
	if row := app.lighterSuggestion(context.Background(), repo); row == nil {
		t.Fatal("not shown again after 30 days")
	}
}
