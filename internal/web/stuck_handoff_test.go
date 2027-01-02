package web

import (
	"context"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

type failingHandoffs struct{ memHandoffs }

func (*failingHandoffs) Handoffs(context.Context, string, int) ([]route.Handoff, error) {
	return nil, errors.New("database down")
}

func TestPendingHandoffsFromSavedRows(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	mem := &memHandoffs{rows: []route.Handoff{
		{Task: "#7", Branch: "feat/7-x", Why: "<b>500</b>", SavedAt: now.Add(-time.Hour)},
		{Task: "#8", Branch: "feat/8-y", SavedAt: now.Add(-2 * time.Hour)},
		{Task: "#9", Branch: "feat/9-old", SavedAt: now.Add(-8 * 24 * time.Hour)}, // expired
	}}
	s := &Server{Router: &route.Router{Handoffs: mem}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	got := s.pendingHandoffs(context.Background(), "acme/app", now)
	if len(got) != 2 || got[0].Task != "#7" || got[0].Branch != "feat/7-x" || got[1].Task != "#8" {
		t.Fatalf("two saved rows should show as two, the expired one not: %+v", got)
	}
	// Shown as data: a page escapes the builder's line.
	page := template.Must(template.New("x").Parse(`{{.}}`))
	var b strings.Builder
	if err := page.Execute(&b, got[0].Why); err != nil || strings.Contains(b.String(), "<b>") {
		t.Errorf("markup not escaped: %q (%v)", b.String(), err)
	}

	// An ended row (deleted) is gone from the list.
	mem.rows = mem.rows[1:]
	if got := s.pendingHandoffs(context.Background(), "acme/app", now); len(got) != 1 || got[0].Task != "#8" {
		t.Fatalf("after the row ended: %+v", got)
	}
	mem.rows = nil
	if got := s.pendingHandoffs(context.Background(), "acme/app", now); len(got) != 0 {
		t.Fatalf("no rows should show none: %+v", got)
	}

	// No store, or a store that fails: nothing shown.
	if got := (&Server{Router: &route.Router{}}).pendingHandoffs(context.Background(), "acme/app", now); got != nil {
		t.Fatalf("no store: %+v", got)
	}
	s.Router.Handoffs = &failingHandoffs{}
	if got := s.pendingHandoffs(context.Background(), "acme/app", now); got != nil {
		t.Fatalf("a failed read shows nothing: %+v", got)
	}
}

// A pull request Mergepace opened ends the line at once, before the list of
// open pull requests shows it; the setting decides whether the 2 minutes
// apply.
func TestPendingHandoffsOpenedAndSetting(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	saved := now.Add(-time.Minute)
	mem := &memHandoffs{rows: []route.Handoff{
		{Task: "#7", Branch: "feat/7-x", SavedAt: saved, LastError: "no"},
		{Task: "#8", Branch: "feat/8-y", SavedAt: saved},
	}}
	log := &events.Log{}
	s := &Server{Router: &route.Router{Handoffs: mem}, Events: log, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got := s.pendingHandoffs(context.Background(), "acme/app", now)
	if len(got) != 2 || got[0].Opens || got[0].Error != "no" {
		t.Fatalf("setting unreadable counts as off: %+v", got)
	}
	log.Add(events.Event{Repo: "acme/app", Kind: events.HandoffPROpened, PR: 9, Task: "#7", Detail: "feat/7-x", At: saved.Add(5 * time.Second)})
	if got := s.pendingHandoffs(context.Background(), "acme/app", now); len(got) != 1 || got[0].Task != "#8" {
		t.Fatalf("an opened pull request should end its line: %+v", got)
	}
}

// With handoff.open_pull_request on, rows carry Opens (the 2 minutes apply)
// and the saved reason; when the setting can't be read they show at once.
func TestPendingHandoffsOpensFollowsSetting(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	mem := &memHandoffs{rows: []route.Handoff{{Task: "#7", Branch: "feat/7-x", SavedAt: now.Add(-time.Minute), LastError: "no access"}}}
	on := func(string) (config.Config, error) {
		cfg := config.Default()
		cfg.Handoff.OpenPullRequest = true
		return cfg, nil
	}
	s := &Server{Router: &route.Router{Handoffs: mem, ConfigFor: on}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	got := s.pendingHandoffs(context.Background(), "acme/app", now)
	if len(got) != 1 || !got[0].Opens || got[0].Error != "no access" {
		t.Fatalf("setting on: want Opens and the saved reason: %+v", got)
	}
	s.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("unreadable") }
	if got := s.pendingHandoffs(context.Background(), "acme/app", now); len(got) != 1 || got[0].Opens {
		t.Fatalf("unreadable setting counts as off: %+v", got)
	}
}
