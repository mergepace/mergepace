package web

import (
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #344: All repositories shows each repository's open pull requests that
// can't merge because of conflicts, from the Setup checker's latest rows:
// the number, "N+" when there may be more, "—" when not read; a visit makes
// no call to the code host.
func TestOrgConflictsColumn(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	gh := alertsOAuth(t, &calls, map[string]string{
		"acme/app": `{"push":true}`, "acme/clean": `{"push":true}`, "acme/many": `{"pull":true}`,
		"acme/unread": `{"push":true}`, "acme/new": `{"push":true}`,
	})
	site, _, app := signinAppOn(t, gh)
	app.Setup = alertsSetup{
		"acme/app":   conflictRows(3, false),
		"acme/clean": conflictRows(0, false),
		"acme/many":  conflictRows(setupcheck.ConflictsMax, true),
		// Installed rows without a count: the read failed.
		"acme/unread": setupcheck.Rows(setupcheck.Facts{Installed: setupcheck.Yes}),
		// acme/new isn't checked yet.
	}
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	if strings.Contains(body, "Conflicts") {
		t.Errorf("conflicts have a column of their own:\n%s", body)
	}
	// Conflicts count in Needs you as one thing, as on Today.
	want := map[string]string{"acme/app": "1", "acme/clean": "—", "acme/many": "1", "acme/unread": "—", "acme/new": "—"}
	if got := needsCells(body); !maps.Equal(got, want) {
		t.Errorf("cells %v, want %v", got, want)
	}
	before := calls.Load()
	if code, body = get(t, browser, site.URL+"/"); code != http.StatusOK || !maps.Equal(needsCells(body), want) {
		t.Fatalf("second visit: %d %v", code, needsCells(body))
	}
	if n := calls.Load() - before; n != 0 {
		t.Errorf("a visit made %d calls to the code host", n)
	}
}

func TestOrgConflictsCell(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		rows []setupcheck.Row
		ok   bool
		want string
	}{
		{nil, false, "—"},
		{conflictRows(0, false), true, "0"},
		{conflictRows(2, true), true, "2+"},
		{setupcheck.Rows(setupcheck.Facts{Installed: setupcheck.Yes}), true, "—"},
	} {
		if got := orgConflictsCell(c.rows, c.ok); got != c.want {
			t.Errorf("orgConflictsCell(%v, %v) = %q, want %q", c.rows, c.ok, got, c.want)
		}
	}
}
