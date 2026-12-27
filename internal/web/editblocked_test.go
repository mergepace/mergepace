package web

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// limitedSource is a git host whose API limit for every repository is used
// up until until (the github client's Limited).
type limitedSource struct {
	route.Source
	until time.Time
}

func (l limitedSource) Limited(string, string) error {
	return &github.RateLimitError{Scope: "installation", Key: "acme", Until: l.until}
}

const (
	notAdminLine = "Only the repository's admins can change these rules."
	cantLoadLine = "Settings can't load right now, so they can't be changed."
	hostLine     = "Check that the code host is reachable"
)

// Each reason a person can't change settings says its own sentence and not
// the others.
func TestEditBlockedSentences(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	until := time.Now().Add(20 * time.Minute).UTC()
	idUnknown := settings.ErrRepoIDUnknown

	// Not an admin: no note; each page keeps its admins-only line.
	if got := app.editNote("acme/app", editNotAdmin, nil); got != "" {
		t.Errorf("not an admin: note %q, want none", got)
	}
	// Settings not loaded (no limit): the can't-load line, in a minute.
	b, err := app.whyNotEdit(t.Context(), httptestRequest(), "acme/app", true, idUnknown)
	if b != editNotLoaded {
		t.Fatalf("settings not loaded: %v", b)
	}
	got := app.editNote("acme/app", b, err)
	if !strings.Contains(got, cantLoadLine) || !strings.HasSuffix(got, "Try again in a minute.") || strings.Contains(got, "admins") {
		t.Errorf("settings not loaded: %q", got)
	}
	if got := app.settingsProblem("acme/app", idUnknown); !strings.Contains(got, hostLine) {
		t.Errorf("no limit: the red box changed: %q", got)
	}
	// Settings loaded and an admin: nothing blocks.
	if b, _ := app.whyNotEdit(t.Context(), httptestRequest(), "acme/app", true, nil); b != editOK {
		t.Errorf("loaded admin: %v", b)
	}

	// Held back for the API limit: the reset time, and no "code host is
	// reachable".
	app.Router.Src = limitedSource{Source: app.Router.Src, until: until}
	got = app.editNote("acme/app", editUnanswered, errors.New("x"))
	if !strings.Contains(got, cantLoadLine) || !strings.Contains(got, "Try again after "+until.Format("15:04 UTC")+".") || strings.Contains(got, "admins") {
		t.Errorf("limit: %q", got)
	}
	got = app.settingsProblem("acme/app", idUnknown)
	if !strings.Contains(got, "API limit") || !strings.Contains(got, until.Format("15:04 UTC")) || strings.Contains(got, hostLine) {
		t.Errorf("limit: red box %q", got)
	}
	// Another error stays as it is, limit or not.
	if got := app.settingsProblem("acme/app", settings.ErrNoRepoID); got != settings.ErrNoRepoID.Error() {
		t.Errorf("other error: %q", got)
	}
}

func httptestRequest() *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "/", nil)
	return r
}

// A person without admin access still reads the admins-only line on
// Customize, and nothing about settings not loading.
func TestCustomizeNotAnAdminSaysSo(t *testing.T) {
	t.Parallel()

	site, _ := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	_, b := get(t, browser, site.URL+"/r/acme/app/merging/rules")
	if !strings.Contains(b, htmlText(notAdminLine)) || strings.Contains(b, cantLoadLine) {
		t.Fatalf("not an admin:\n%s", b)
	}
	_, b = get(t, browser, site.URL+"/r/acme/app/rules")
	if !strings.Contains(b, "Only the repository's admins can change") || strings.Contains(b, cantLoadLine) {
		t.Fatalf("not an admin, Rules:\n%s", b)
	}
}
