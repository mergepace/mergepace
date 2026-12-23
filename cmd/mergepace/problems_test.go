package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/problems"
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
		if on := p.repo != ""; on != c.on || on != (p.seen != nil) {
			t.Errorf("%s: on %v, want %v", c.name, on, c.on)
		}
		if got := buf.String(); (c.says == "") != (got == "") || !strings.Contains(got, c.says) {
			t.Errorf("%s: logged %q, want %q", c.name, got, c.says)
		}
		p.start(context.Background(), nil, nil, "")
		if c.on && !strings.Contains(buf.String(), "need the GitHub App and the database") {
			t.Errorf("%s: no line says what is missing: %q", c.name, buf.String())
		}
		p.watch.Error("still logged")
		if !strings.Contains(buf.String(), "still logged") {
			t.Errorf("%s: the log lost a line", c.name)
		}
	}
}
