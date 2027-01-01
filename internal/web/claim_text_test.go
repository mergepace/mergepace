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
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// A claim that names no files, made before any list is remembered (right
// after a start, a merge or an event), reads the list and gets the task's
// Paths line and its text, as next_task gives them (#1824).
func TestAPIClaimWithoutPathsReadsTheList(t *testing.T) {
	t.Parallel()
	srv, _, done := countingAPIServer(t, "secret", nil)
	defer done()
	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"6"}`)
	if code != http.StatusOK || out["status"] != "assigned" {
		t.Fatalf("claim: %d %v, want assigned from the list read again", code, out)
	}
	if got := out["task"].(map[string]any)["paths"].([]any); len(got) != 1 || got[0] != "web/**" {
		t.Fatalf("paths %v, want #6's Paths line", got)
	}
	text, _ := out["task_text"].(string)
	if !strings.Contains(text, "Title: Web") || !strings.Contains(text, "task text from github") {
		t.Fatalf("task_text %q, want #6's title in the marked block", text)
	}
}

// With the list not remembered and the git host down, a claim that names
// no files is told to try again, never that the task isn't on the list.
func TestClaimPathsListUnreadable(t *testing.T) {
	t.Parallel()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"down"}`, http.StatusBadGateway)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	paths, msg := app.claimPaths(context.Background(), "acme/app", "#6", nil)
	if paths != nil || msg != tasksReadingRule {
		t.Fatalf("got %v %q, want %q", paths, msg, tasksReadingRule)
	}
}
