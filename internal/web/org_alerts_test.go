package web

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #343: All repositories shows each repository's open security alerts,
// from the Setup checker's latest rows, to people with write access only
// (from the repository list sign-in already read): a read-only
// repository's cell is empty, and a visit makes no call to the code host.
func TestOrgSecurityAlertsColumn(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	gh := alertsOAuth(t, &calls, map[string]string{
		"acme/app": `{"push":true}`, "acme/full": `{"admin":true}`, "acme/off": `{"push":true}`,
		"acme/none": `{"push":true}`, "acme/new": `{"push":true}`,
		"acme/public": `{"pull":true,"triage":true}`,
	})
	site, _, app := signinAppOn(t, gh)
	app.Setup = alertsRows
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	if strings.Contains(body, "Security alerts") {
		t.Fatalf("security alerts have a column of their own:\n%s", body)
	}
	// Alerts count in Needs you as one thing for people with write access; the
	// read-only repository's never do.
	want := map[string]string{"acme/app": "1", "acme/full": "1", "acme/off": "—", "acme/none": "—", "acme/new": "—", "acme/public": "—"}
	if got := needsCells(body); !maps.Equal(got, want) {
		t.Errorf("cells %v, want %v", got, want)
	}
	// Today has the line for the same people.
	r := asSignedIn(t, site, browser)
	for repo, want := range map[string]string{"acme/app": "3", "acme/full": "100+", "acme/none": "", "acme/public": ""} {
		if f := app.repoFindingsFor(r, repo); f.Alerts != want {
			t.Errorf("%s: Today's alerts %q, want %q", repo, f.Alerts, want)
		}
	}
	// Once the list is read, a visit asks the code host nothing more.
	before := calls.Load()
	if code, body = get(t, browser, site.URL+"/"); code != http.StatusOK || !maps.Equal(needsCells(body), want) {
		t.Fatalf("second visit: %d %v", code, needsCells(body))
	}
	if n := calls.Load() - before; n != 0 {
		t.Errorf("a visit made %d calls to the code host", n)
	}
}

// #343: someone with read access only (a public repository's visitor, say)
// sees no alert count anywhere on the page, in Needs you either.
func TestOrgSecurityAlertsHiddenFromReaders(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	gh := alertsOAuth(t, &calls, map[string]string{"acme/public": `{"pull":true}`, "acme/app": ""})
	site, _, app := signinAppOn(t, gh)
	app.Setup = alertsRows
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	if !strings.Contains(body, "acme/public") {
		t.Fatalf("the repository isn't listed:\n%s", body)
	}
	if strings.Contains(body, "Security alerts") || needsCells(body)["acme/public"] != "—" {
		t.Errorf("a read-only viewer sees security alerts:\n%s", body)
	}
}

// orgAlertsCell's states, and withAlerts without sign-in (as canEdit:
// whoever runs the server sees them) and without a Setup checker.
func TestOrgAlertsCellAndWithoutSignIn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rows []setupcheck.Row
		ok   bool
		want string
	}{
		{nil, false, "—"},
		{alertsRows["acme/app"], true, "3"},
		{alertsRows["acme/none"], true, "0"},
		{[]setupcheck.Row{{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: 99}}, true, "99"},
		{[]setupcheck.Row{{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: 250}}, true, "100+"},
		{alertsRows["acme/off"], true, "Off"},
		{[]setupcheck.Row{{Key: setupcheck.KeyAlerts, State: setupcheck.Unknown}}, true, "—"},
		{[]setupcheck.Row{{Key: setupcheck.KeyTests, State: setupcheck.Done}}, true, "—"},
	} {
		if got := orgAlertsCell(c.rows, c.ok); got != c.want {
			t.Errorf("%+v: %q, want %q", c, got, c.want)
		}
	}

	s, reads := orgSite(t)
	s.Setup = alertsRows
	repos := []string{"acme/app", "acme/off", "acme/new"}
	o := s.orgPage(context.Background(), repos)
	s.withAlerts(httptest.NewRequest("GET", "/", nil), &o)
	if n := reads.Load(); n != 0 {
		t.Errorf("%d code host reads", n)
	}
	var counts []int
	for _, r := range o.Groups[0].Rows {
		counts = append(counts, r.alertN)
	}
	slices.Sort(counts)
	if want := []int{0, 0, 3}; !slices.Equal(counts, want) {
		t.Errorf("without sign-in: alerts counted %v, want %v", counts, want)
	}
	if got := orgNeedsCell(orgRow{alertN: 3}); got != "1" {
		t.Errorf("Needs you with 3 alerts: %q", got)
	}
	// The rows kept for every visit never hold a person's cells.
	if k, ok := s.orgLast.get("acme/app", s.Now()); ok && (k.row.AlertsShown || k.row.Alerts != "") {
		t.Errorf("kept row holds the alerts: %+v", k.row)
	}
	s.Setup = nil
	o = s.orgPage(context.Background(), repos)
	s.withAlerts(httptest.NewRequest("GET", "/", nil), &o)
	for _, r := range o.Groups[0].Rows {
		if r.alertN != 0 || r.AlertsShown {
			t.Errorf("alerts counted without a Setup checker: %+v", r)
		}
	}
}
