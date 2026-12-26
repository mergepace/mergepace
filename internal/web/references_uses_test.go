package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// usesServer is a server whose launcher store is db, set before it serves,
// and its address.
func usesServer(t *testing.T, db *store.DB) string {
	t.Helper()
	gh := fakeHost(t)
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	app.Launch.Store = db
	return serveApp(t, app).URL
}

// pullHook is a pull_request delivery for acme/app's pull request n from
// branch head (from repository from), with body.
func pullHook(action string, n int, head, from, body string, merged bool) string {
	at := time.Now().UTC().Format(time.RFC3339)
	return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":` + strconv.Itoa(n) +
		`,"state":"open","closed_at":"` + at + `","updated_at":"` + at + `","merged":` + strconv.FormatBool(merged) + `,"body":` + jsonString(body) +
		`,"base":{"ref":"main"},"head":{"ref":"` + head + `","repo":{"full_name":"` + from + `"}},"user":{"login":"bot"}}}`
}

// A task's kept must-read versions end with its work, from the code host's
// events alone: its issue closed with no open pull request, or its pull
// request merged or closed. One whose pull request is still open keeps
// them while its issue closes, a fork's pull request ends nothing, and a
// pull request reopened after that gets the version pinned now.
func TestKeptVersionsEndWithTheirTask(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	url := usesServer(t, db)
	now := time.Now()
	for _, task := range []string{"#12", "#13", "#14"} {
		if _, err := db.KeepReferenceVersions(ctx, "acme/app", mustReadUsedBy(task),
			[]store.VersionUse{{ReferenceID: 7, Version: "v1", Text: "one"}}, now); err != nil {
			t.Fatal(err)
		}
	}
	keeps := func(task string) bool {
		t.Helper()
		used, err := db.UsedReferenceVersions(ctx, "acme/app", mustReadUsedBy(task))
		if err != nil {
			t.Fatal(err)
		}
		return used[7] == "v1"
	}

	deliverOK(t, url, "pull_request", pullHook("opened", 40, "fix/12-guide", "acme/app", "Fixes #12", false))
	deliverOK(t, url, "pull_request", pullHook("closed", 41, "fork-branch", "stranger/app", "Fixes #14", false))
	deliverOK(t, url, "issues", issueHook("closed", "completed", "", "", "", now))
	if !keeps("#12") {
		t.Fatal("#12 closed while #40 is open: its kept version went")
	}
	if !keeps("#14") {
		t.Fatal("a fork's pull request ended #14's kept version")
	}
	deliverOK(t, url, "issues", strings.Replace(issueHook("closed", "completed", "", "", "", now), `"number":12`, `"number":13`, 1))
	if keeps("#13") {
		t.Fatal("#13 closed with no open pull request: its version is still kept")
	}
	deliverOK(t, url, "pull_request", pullHook("closed", 40, "fix/12-guide", "acme/app", "Fixes #12", true))
	if keeps("#12") {
		t.Fatal("#40 merged: #12's version is still kept")
	}
	if _, ok, err := db.ReferenceVersionText(ctx, 7, "v1"); err != nil || !ok {
		t.Fatalf("v1 went while #14 still uses it: %v %v", ok, err)
	}

	// Reopened, #40 is listed the version pinned now.
	deliverOK(t, url, "pull_request", pullHook("reopened", 40, "fix/12-guide", "acme/app", "Fixes #12", false))
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/g", Title: "Guide", MustRead: true}
	m := mustReader{db: db, log: slog.New(slog.NewTextHandler(io.Discard, nil)), now: time.Now,
		served: func(context.Context, string) ([]servedRef, error) {
			return []servedRef{{out: referenceOut{ID: 7, Title: "Guide", Pin: "v2"}, ref: ref, text: "two"}}, nil
		}}
	got := m.list(ctx, "acme/app", agentrules.RoleReviewer, "#12", nil, false)
	if len(got.MustRead) != 1 || got.MustRead[0].Version != "v2" {
		t.Fatalf("reopened: listed %+v; want the version pinned now", got.MustRead)
	}
	if got := m.list(ctx, "acme/app", agentrules.RoleReviewer, "#14", nil, false); len(got.MustRead) != 1 || got.MustRead[0].Version != "v1" {
		t.Fatalf("#14 still open: listed %+v; want its kept version", got.MustRead)
	}
}

// Without a launcher store that ends uses, or without a database, a
// delivery is handled as before.
func TestKeptVersionsWithoutADatabase(t *testing.T) {
	t.Parallel()
	p := &webhookPayload{Action: "closed", Issue: &webhookIssue{Number: 3}}
	if err := referenceUsesAfter(context.Background(), nil, "issues", "acme/app", p); err != nil {
		t.Fatal(err)
	}
	if err := referenceUsesAfter(context.Background(), noDBEnder{}, "issues", "acme/app", p); err != nil {
		t.Fatalf("no database: %v", err)
	}
	if err := referenceUsesAfter(context.Background(), failingEnder{}, "issues", "acme/app", p); err == nil {
		t.Fatal("a failed save isn't reported: the delivery wouldn't come again")
	}
}

type noDBEnder struct{}

func (noDBEnder) NoteReferencePull(context.Context, string, int, []string) error {
	return ErrNoDatabase
}
func (noDBEnder) EndPullReferenceUses(context.Context, string, int, []string) error {
	return ErrNoDatabase
}
func (noDBEnder) EndTaskReferenceUses(context.Context, string, string) error { return ErrNoDatabase }

type failingEnder struct{ noDBEnder }

func (failingEnder) EndTaskReferenceUses(context.Context, string, string) error {
	return http.ErrServerClosed
}
