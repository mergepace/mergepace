package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route/sources/connected"
)

// A repository's connection is opened with its key and a guard that lets it
// serve that repository; a repository that became public, or that can't be
// checked, gets nothing.
func TestTrackerConnections(t *testing.T) {
	t.Parallel()
	call, app, _, _, _, logs := integrationSite(t)
	public, checkErr := false, error(nil)
	app.RepoPublic = func(context.Context, string) (bool, error) { return public, checkErr }
	open := TrackerConnections(app)
	ctx := context.Background()
	if _, found, err := open(ctx, "acme/app", "tracker"); found || err != nil {
		t.Fatalf("before connecting: %v %v", found, err)
	}
	if _, found, err := open(ctx, "acme/app", "nope"); found || err != nil {
		t.Fatalf("a tracker this server doesn't have: %v %v", found, err)
	}
	if code, body := call("PUT", "/tracker", `{"options":{"team":"ABC"},"scope":{"projects":"WEB"},"may_serve":["acme/app"]}`); code != http.StatusCreated {
		t.Fatalf("connect: %d %s", code, body)
	}
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"key-one"}}`); code != http.StatusOK {
		t.Fatalf("key: %d %s", code, body)
	}
	c, found, err := open(ctx, "acme/app", "tracker")
	if err != nil || !found || c.Options["team"] != "ABC" || c.Secrets != nil || keyIn(t, c) != "key-one" || c.Version == "" {
		t.Fatalf("connected: %v %v %v", c, found, err)
	}
	if g := c.Guard; g == nil || g.For != "acme/app" || len(g.MayServe) != 1 || g.Test {
		t.Errorf("guard %+v", g)
	}
	version := c.Version
	if code, body := call("PUT", "/tracker/secret", `{"secrets":{"token":"key-two"}}`); code != http.StatusOK {
		t.Fatalf("new key: %d %s", code, body)
	}
	if c, _, _ := open(ctx, "acme/app", "tracker"); keyIn(t, c) != "key-two" || c.Version == version {
		t.Error("a new key keeps the old connection's version, so an old refusal would be remembered")
	}

	public = true
	if c, _, err := open(ctx, "acme/app", "tracker"); err == nil || !strings.Contains(err.Error(), "acme/app is public") || c.Unseal != nil {
		t.Errorf("a repository that became public: %v", err)
	}
	public, checkErr = false, errors.New("no answer")
	if c, _, err := open(ctx, "acme/app", "tracker"); err == nil || c.Unseal != nil {
		t.Errorf("a repository that can't be checked: %v", err)
	}
	app.RepoPublic = nil
	if _, _, err := open(ctx, "acme/app", "tracker"); err == nil {
		t.Error("a server that can't check visibility handed the connection out")
	}
	if strings.Contains(logs.String(), "key-one") || strings.Contains(logs.String(), "key-two") {
		t.Error("a key is in the log")
	}
}

// keyIn opens c's key: Open leaves it sealed.
func keyIn(t *testing.T, c connected.Opened) string {
	t.Helper()
	secrets, err := c.Unseal(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return secrets["token"]
}
