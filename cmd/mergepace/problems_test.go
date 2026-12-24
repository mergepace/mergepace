package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/store"
)

// The git host's issue writer is what the server gives the reports: when it
// stops fitting, they would be off with only a log line.
var _ problems.Issues = github.IssueWriter{}

// #544: issues for server errors are on only with a repository; without the
// GitHub App or the database one line says what is missing.
func TestProblemsFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, repo string
		on         bool
		says       string
	}{
		{"unset", "", false, ""},
		{"not a repository", "acme", false, "must be a repository"},
		{"set", " acme/app ", true, ""},
	} {
		var buf bytes.Buffer
		p := problemsFrom(func(string) string { return c.repo }, time.Now, slog.New(slog.NewTextHandler(&buf, nil)))
		if on := p.repo != ""; on != c.on || p.seen == nil {
			t.Errorf("%s: on %v, want %v", c.name, on, c.on)
		}
		if got := buf.String(); (c.says == "") != (got == "") || !strings.Contains(got, c.says) {
			t.Errorf("%s: logged %q, want %q", c.name, got, c.says)
		}
		p.start(context.Background(), nil, nil, "", nil, operatorTold{})
		if c.on && !strings.Contains(buf.String(), "need the GitHub App and the database") {
			t.Errorf("%s: no line says what is missing: %q", c.name, buf.String())
		}
		p.watch.Error("still logged")
		if !strings.Contains(buf.String(), "still logged") {
			t.Errorf("%s: the log lost a line", c.name)
		}
	}
}

// #736: the errors are counted without a repository, and a case that can't
// be saved without the database says so and wakes nothing.
func TestErrorsAreCountedWithoutARepository(t *testing.T) {
	t.Parallel()
	p := problemsFrom(func(string) string { return "" }, time.Now, slog.New(slog.DiscardHandler))
	if p.repo != "" || p.seen == nil {
		t.Fatalf("repo %q, collector %v: want no issues but errors counted", p.repo, p.seen)
	}
	woke := false
	e := errorCases{conn: func() *store.DB { return nil }, wake: func() { woke = true }}
	if _, _, err := e.SawServerError(context.Background(), "k", "t", "v", time.Now()); err == nil || woke {
		t.Fatalf("no database: err %v, woke %v", err, woke)
	}
	keepErrorCases(nil, e.conn, duework.Requests, slog.New(slog.DiscardHandler))(context.Background()) // returns at once
}
