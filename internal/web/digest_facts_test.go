package web

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// teamSrc is the router's source with merged pull requests to read.
type teamSrc struct {
	route.Source
	mu     sync.Mutex
	merged []github.PullRequest
	err    error
	reads  int
}

func (s *teamSrc) MergedSince(_ context.Context, _, _ string, since time.Time) ([]github.PullRequest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	var out []github.PullRequest
	for _, p := range s.merged {
		if !p.MergedAt.Before(since) {
			out = append(out, p)
		}
	}
	return out, s.err
}

func (f *teamSrc) MergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.MergedSince(ctx, owner, name, since))
}

func (s *teamSrc) LastChange(context.Context, string, string, string) (time.Time, bool, error) {
	return time.Time{}, false, nil
}

// The facts come from the same reads as the repository's page: the
// merged pull requests in the digest's time only (the read reused for a
// few minutes), and what can't be read is named, never taken as nothing.
func TestDigestFacts(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := digestSite(t)
	now := time.Date(2026, 11, 17, 20, 30, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	src := &teamSrc{Source: app.Router.Src, merged: []github.PullRequest{
		{Number: 1, Title: "too early", MergedAt: at(-25 * time.Hour)},
		{Number: 2, Title: "in time", MergedAt: at(-time.Hour)},
		{Number: 3, Title: "after until", MergedAt: at(time.Hour)},
	}}
	app.Router.Src = src
	f := app.digestFacts(context.Background(), "acme/app", now.Add(-24*time.Hour), now, false, false)
	if !slices.Equal(f.Unread, []string{"main"}) || len(f.Merged) != 1 || f.Merged[0].Number != 2 || f.Running != "unknown" {
		t.Fatalf("facts: %+v", f)
	}
	app.digestFacts(context.Background(), "acme/app", now.Add(-24*time.Hour), now, false, false)
	if src.reads != 1 {
		t.Errorf("%d reads, want the first reused", src.reads)
	}
	app.digestFacts(context.Background(), "acme/app", now.Add(-24*time.Hour), now, true, false)
	if src.reads != 2 {
		t.Errorf("%d reads, want a fresh one for a send", src.reads)
	}
	src.mu.Lock()
	src.err = io.ErrUnexpectedEOF
	src.mu.Unlock()
	f = app.digestFacts(context.Background(), "acme/app", now.Add(-24*time.Hour), now, true, false)
	if len(f.Merged) != 0 || !slices.Equal(f.Unread, []string{"merged", "main"}) || digest.Build(f).Quiet() {
		t.Errorf("merged unreadable: %+v", f)
	}
	app.Router = nil
	f = app.digestFacts(context.Background(), "acme/app", now.Add(-24*time.Hour), now, true, false)
	if strings.Join(f.Unread, ",") != "merged,stuck,needs_you,tasks,questions" {
		t.Errorf("no router: unread %v", f.Unread)
	}
}

// The "New agents" line (#4168) is built from the saved agents seen only:
// agents first seen in the digest's time (3 named), and, with "Only known
// agents" on, those waiting to be accepted, with one link to the Agents tab.
func TestDigestNewAgents(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := digestSite(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 17, 20, 30, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.SeenAgents = &agents.Book{Store: &agents.Memory{}}
	app.PublicURL = "https://mp.example"
	src := &teamSrc{Source: app.Router.Src}
	app.Router.Src = src
	since := now.Add(-7 * 24 * time.Hour)
	note := func(name string, ago time.Duration) {
		t.Helper()
		if _, err := app.SeenAgents.Note(ctx, "acme/app", agents.Sighting{Name: name}, now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	facts := func() digest.Facts { return app.digestFacts(ctx, "acme/app", since, now, true, true) }

	if d := digest.Build(facts()); d.NewAgents != nil {
		t.Fatalf("no agents: line %+v", d.NewAgents)
	}
	note("old-one", 30*24*time.Hour)
	note("a1", 2*24*time.Hour)
	note("a2", 24*time.Hour)
	note("a3", 20*time.Hour)
	note("a4", time.Hour)
	d := digest.Build(facts())
	if n := d.NewAgents; n == nil || n.Count != 4 || len(n.Names) != 3 || n.More != 1 || n.Waiting != 0 || n.Link != "" {
		t.Fatalf("setting off: %+v", n)
	}
	if got := d.NewAgents.Words(); got != "4 new agents: a4, a3, a2 and 1 more" {
		t.Errorf("words: %q", got)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.OnlyKnownAgents = true }); err != nil {
		t.Fatal(err)
	}
	d = digest.Build(facts())
	if n := d.NewAgents; n == nil || n.Count != 4 || n.Waiting != 5 || !strings.HasSuffix(n.Link, "/r/acme/app/agents") {
		t.Fatalf("setting on: %+v", n)
	}
	if !strings.Contains(d.Text(), "New agents: 4, 5 waiting to be accepted (accept them: ") {
		t.Errorf("text: %s", d.Text())
	}
	if src.reads != 3 { // one merged-list read per digest built, none for agents
		t.Errorf("%d code host reads, want one per digest (the merged pull requests)", src.reads)
	}
}

// #4243: the Digest page's reads (one repository's, and each one's on the
// account digest) are made with the signed-in person's own token; the API's
// stay the installation's, and a person whose own limit is used up still
// gets the digest, from the installation.
func TestDigestReadsWithPersonToken(t *testing.T) {
	t.Parallel()
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		site, _, browser, ts, _ := personSite(t)
		if code, page := getHX(t, browser, site.URL+"/r/acme/app/digest/part"); code != http.StatusOK {
			t.Fatalf("digest part: %d %s", code, page)
		}
		if p, _ := ts.whoRead("/repos/acme/app/pulls"); !p {
			t.Fatalf("the digest didn't read with the person's token: %v", ts.seen())
		}
	})
	t.Run("account digest", func(t *testing.T) {
		t.Parallel()
		_, app, _, ts, req := personSite(t)
		if a := app.accountDigest(context.Background(), req, []string{"acme/app"}); len(a.Repos) != 1 {
			t.Fatalf("account digest: %+v", a)
		}
		if p, _ := ts.whoRead("/repos/acme/app/pulls"); !p {
			t.Fatalf("the account digest didn't read with the person's token: %v", ts.seen())
		}
	})
	t.Run("API", func(t *testing.T) {
		t.Parallel()
		_, app, _, ts, _ := personSite(t)
		app.accountDigest(context.Background(), nil, []string{"acme/app"})
		if p, i := readBy(ts); p != 0 || i == 0 {
			t.Fatalf("person reads %d, installation reads %d, want the installation's only: %v", p, i, ts.seen())
		}
	})
	t.Run("person's limit used up", func(t *testing.T) {
		t.Parallel()
		site, _, browser, ts, _ := personSite(t)
		ts.reset(true)
		if code, page := getHX(t, browser, site.URL+"/r/acme/app/digest/part"); code != http.StatusOK || !strings.Contains(page, "acme/app") {
			t.Fatalf("digest part with the person's limit used up: %d %s", code, page)
		}
		if _, i := ts.whoRead("/repos/acme/app/pulls"); !i {
			t.Fatalf("the installation didn't read for the person: %v", ts.seen())
		}
	})
}
