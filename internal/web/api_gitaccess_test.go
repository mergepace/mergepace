package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
)

// gitAccessSite is a server with a worker builder key on acme/app, and the
// key's start key for one start.
func gitAccessSite(t *testing.T) (*httptest.Server, *Server, string, string) {
	t.Helper()
	h := newDispatchHost(t)
	app := h.app
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, app)
	tok, c, err := app.Tokens.MakeWorker([]string{"acme/app", "acme/other"}, agenttoken.RoleBuilder, "", 0, app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(c, app.Now())
	stok, sc, err := app.Tokens.MakeStart(c, "acme/app", "s-1", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(sc, app.Now())
	return srv, app, tok, stok
}

// Without a GitHub App only the address comes back: the computer's own
// git sign-in is used.
func TestWorkGitWithoutApp(t *testing.T) {
	t.Parallel()
	srv, _, tok, _ := gitAccessSite(t)
	code, out := post(t, srv.URL+"/api/v1/work/git", tok, `{"repo":"acme/app"}`)
	if code != http.StatusOK || !strings.HasSuffix(fmt.Sprint(out["url"]), "/acme/app.git") || out["token"] != nil {
		t.Fatalf("%d %v", code, out)
	}
	if !strings.Contains(fmt.Sprint(out["note"]), "own git sign-in") {
		t.Fatalf("note: %v", out["note"])
	}
}

// With an App a builder's worker key and its start key get a token for
// their repository, never cached; another role, another repository and a
// key that isn't a worker's get none.
func TestWorkGitTokenForBuildersOnly(t *testing.T) {
	t.Parallel()
	srv, app, tok, stok := gitAccessSite(t)
	var asked []string
	app.agentTokenMint = func(_ context.Context, owner, name string) (string, time.Time, error) {
		asked = append(asked, owner+"/"+name)
		return "ghs_run", time.Date(2026, 12, 13, 13, 0, 0, 0, time.UTC), nil
	}
	for _, key := range []string{tok, stok} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/work/git", strings.NewReader(`{"repo":"acme/app"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
		// handoff.open_pull_request is off here: the answer says a person
		// opens the pull requests, since the token can't.
		if code, out := post(t, srv.URL+"/api/v1/work/git", key, `{"repo":"acme/app"}`); code != http.StatusOK || out["token"] != "ghs_run" || out["expires_at"] == nil ||
			out["opens_pull_requests"] != nil || !strings.Contains(fmt.Sprint(out["note"]), "handoff.open_pull_request is off") {
			t.Fatalf("%d %v", code, out)
		}
	}
	// The start key is for acme/app alone, though its worker key also
	// serves acme/other.
	if code, out := post(t, srv.URL+"/api/v1/work/git", stok, `{"repo":"acme/other"}`); code != http.StatusForbidden {
		t.Fatalf("start key, other repository: %d %v", code, out)
	}
	if code, out := post(t, srv.URL+"/api/v1/work/git", tok, `{"repo":"acme/none"}`); code != http.StatusForbidden {
		t.Fatalf("worker key, repository it doesn't serve: %d %v", code, out)
	}
	rtok, rc, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "", 0, app.Now())
	app.Issued.Add(rc, app.Now())
	if code, out := post(t, srv.URL+"/api/v1/work/git", rtok, `{"repo":"acme/app"}`); code != http.StatusForbidden || out["token"] != nil {
		t.Fatalf("reviewer: %d %v", code, out)
	}
	atok, ac, _ := app.Tokens.Make("acme/app", "", app.Now())
	app.Issued.Add(ac, app.Now())
	if code, out := post(t, srv.URL+"/api/v1/work/git", atok, `{"repo":"acme/app"}`); code != http.StatusForbidden || out["token"] != nil {
		t.Fatalf("access key: %d %v", code, out)
	}
	for _, a := range asked {
		if a != "acme/app" {
			t.Fatalf("a token was made for %s", a)
		}
	}
}

// An App that can't write the repository's code gives no token, and says
// what to do.
func TestWorkGitAppWithoutContentsWrite(t *testing.T) {
	t.Parallel()
	srv, app, tok, _ := gitAccessSite(t)
	app.agentTokenMint = func(context.Context, string, string) (string, time.Time, error) {
		return "", time.Time{}, ghapp.ErrNoAgentAccess
	}
	code, out := post(t, srv.URL+"/api/v1/work/git", tok, `{"repo":"acme/app"}`)
	if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "Contents: read and write") {
		t.Fatalf("%d %v", code, out)
	}
}

// A CI job's and a launcher's builder start keys get no token: their runs
// have their own git access, and only a worker on someone's computer asks.
func TestWorkGitNotForCIOrLauncherStarts(t *testing.T) {
	t.Parallel()
	srv, app, _, _ := gitAccessSite(t)
	app.agentTokenMint = func(context.Context, string, string) (string, time.Time, error) {
		t.Error("a token was made")
		return "ghs_run", time.Now().Add(time.Hour), nil
	}
	r := agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	ci, cc, err := app.Tokens.MakeCIStart(r, "l-1", "s-ci", agenttoken.RoleBuilder, "standard", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(cc, app.Now())
	ln, lc, err := app.Tokens.MakeLauncherStart(r, "l-2", "s-ln", 7, "", 0, app.Now().Add(time.Hour), app.Now())
	if err != nil {
		t.Fatal(err)
	}
	app.Issued.Add(lc, app.Now())
	for name, key := range map[string]string{"CI": ci, "launcher": ln} {
		if code, out := post(t, srv.URL+"/api/v1/work/git", key, `{"repo":"acme/app"}`); code == http.StatusOK || out["token"] != nil {
			t.Fatalf("%s start key: %d %v", name, code, out)
		}
	}
}

// A setting that can't be read is not told as "off": the note says so and
// the worker asks again later (#6573).
func TestWorkGitUnreadableHandoffSetting(t *testing.T) {
	t.Parallel()
	srv, app, tok, _ := gitAccessSite(t)
	app.agentTokenMint = func(context.Context, string, string) (string, time.Time, error) {
		return "ghs_run", time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC), nil
	}
	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("read failed") }
	code, out := post(t, srv.URL+"/api/v1/work/git", tok, `{"repo":"acme/app"}`)
	note := fmt.Sprint(out["note"])
	if code != http.StatusOK || out["opens_pull_requests"] != nil || strings.Contains(note, "is off") || !strings.Contains(note, "couldn't read") {
		t.Fatalf("%d %v", code, out)
	}
}
