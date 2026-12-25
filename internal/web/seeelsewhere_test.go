package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/route"
)

var _ repoSeer = (*hostsource.Repo)(nil)

// seenRepo is a reader on another host whose repository its session can open.
type seenRepo struct {
	route.Source
	session *string // set to the one it was asked for
	ok      bool
	err     error
}

func (r seenRepo) CanSee(_ context.Context, session string) (bool, error) {
	*r.session = session
	return r.ok, r.err
}

// Who can open a repository on another code host is asked there, with their own
// sign-in; the main host is never asked, whatever it would say.
func TestWhoCanOpenARepositoryElsewhere(t *testing.T) {
	t.Parallel()
	var asked string
	site, _, app := signinAppWith(t, fakeOAuth(t), nil)
	app.Log = slog.New(slog.DiscardHandler)
	c, _ := signIn(t, site, "good")
	app.canSeeFn = func(_ context.Context, _ *http.Request, repo string) (bool, error) {
		if repo != "acme/app" {
			t.Errorf("the main host was asked about %s", repo)
		}
		return true, nil
	}
	app.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/mine":
			return seenRepo{session: &asked, ok: true}
		case "forge.example:acme/theirs":
			return seenRepo{session: &asked}
		case "forge.example:acme/away":
			return seenRepo{session: &asked, ok: true, err: errors.New("away")}
		case "forge.example:acme/plain":
			return onlyReads{}
		}
		return nil
	}
	req := func(client *http.Client) *http.Request {
		r := httptest.NewRequest(http.MethodGet, site.URL+"/", nil)
		for _, k := range client.Jar.Cookies(r.URL) {
			r.AddCookie(k)
		}
		return r
	}
	for repo, want := range map[string]bool{
		"acme/app": true, "forge.example:acme/mine": true, "forge.example:acme/theirs": false,
		"forge.example:acme/away": false, "forge.example:acme/plain": false,
	} {
		if got := app.canSee(req(c), repo); got != want {
			t.Errorf("%s: %v, want %v", repo, got, want)
		}
		if app.removedPage(httptest.NewRecorder(), req(c), repo) {
			t.Errorf("%s: answered as one the app was removed from", repo)
		}
	}
	asked = ""
	app.canSee(req(c), "forge.example:acme/mine")
	if asked != app.Auth.SessionHash(req(c)) || asked == "" {
		t.Errorf("asked for session %q", asked)
	}
	asked = ""
	if app.canSee(req(noFollowT(t)), "forge.example:acme/mine") || asked != "" {
		t.Errorf("signed out, it was opened or asked about (%q)", asked)
	}
}
