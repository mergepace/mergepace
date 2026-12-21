package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #4591: an installation event that accepts Actions: read and write clears
// the "re-running main's failed jobs isn't allowed" note of each repository
// it names, so Setup's row goes at once. Accepting another permission, or
// a repository with no refusal noted, changes nothing.
func TestInstallationAcceptedClearsRerunRefused(t *testing.T) {
	t.Parallel()
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	app.pickerHost = &pickerFake{head: "h1"}
	app.WebhookSecret = "s3cret"
	runner := &setupcheck.Runner{Now: app.Now}
	app.Setup = runner
	srv := serveApp(t, app)
	ctx := context.Background()
	refusedAt := now.Add(-time.Hour)
	app.RerunRefused(ctx, "acme/app", true, refusedAt)
	refused := func(repo string) bool { return app.noted(repo).RerunRefused }
	accepted := func(perms string) string {
		return `{"action":"new_permissions_accepted","installation":{"id":5,"account":{"login":"acme","id":50,"type":"Organization"},"permissions":` + perms +
			`},"repositories":[{"full_name":"acme/app"},{"full_name":"acme/other"}]}`
	}

	deliverOK(t, srv.URL, "installation", accepted(`{"issues":"write","actions":"read"}`))
	if !refused("acme/app") {
		t.Fatal("another permission accepted: the note was cleared")
	}
	deliverOK(t, srv.URL, "installation", accepted(`{"issues":"write","actions":"write"}`))
	if refused("acme/app") {
		t.Fatal("Actions: read and write accepted: the note stays")
	}
	if n := app.noted("acme/app"); !n.RerunAt.Equal(now) {
		t.Errorf("noted at %v, want %v", n.RerunAt, now)
	}
	if n := app.noted("acme/other"); !n.RerunAt.IsZero() {
		t.Errorf("a repository with no refusal got a note: %+v", n)
	}
}

// listedRunner is a Setup source that knows which repositories are listed.
type listedRunner struct {
	*setupcheck.Runner
	repos []string
}

func (l listedRunner) ListedUnder(owner string) []string {
	var out []string
	for _, r := range l.repos {
		if strings.HasPrefix(r, strings.ToLower(owner)+"/") {
			out = append(out, r)
		}
	}
	return out
}

func TestWebhookRerunAllowedWithoutRepositories(t *testing.T) {
	t.Parallel()
	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	app.pickerHost = &pickerFake{head: "h1"}
	app.WebhookSecret = "s3cret"
	app.Setup = listedRunner{&setupcheck.Runner{Now: app.Now}, []string{"acme/app", "acme/other", "zed/app"}}
	srv := serveApp(t, app)
	ctx := context.Background()
	at := now.Add(-time.Hour)
	app.RerunRefused(ctx, "acme/app", true, at)
	app.RerunRefused(ctx, "zed/app", true, at)
	refused := func(repo string) bool { return app.noted(repo).RerunRefused }
	send := func(login, perms string) {
		deliverOK(t, srv.URL, "installation", `{"action":"new_permissions_accepted","installation":{"id":5,"account":{"login":"`+login+`","id":50,"type":"Organization"},"permissions":`+perms+`}}`)
	}

	send("acme", `{"actions":"read"}`)
	if !refused("acme/app") {
		t.Fatal("without Actions: write the note was cleared")
	}
	send("other", `{"actions":"write"}`)
	if !refused("acme/app") || !refused("zed/app") {
		t.Fatal("another account's delivery cleared a note")
	}
	send("acme", `{"actions":"write"}`)
	if refused("acme/app") {
		t.Error("Actions: write accepted with no repositories named: the note stays")
	}
	if !refused("zed/app") {
		t.Error("another account's repository was cleared")
	}
}
