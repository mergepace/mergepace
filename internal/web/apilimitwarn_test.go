package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// #3763: the item shows from 70% of the hour's limit used, names the top
// caller and the reset, and is gone below 70% and after the reset.
func TestAPILimitNeed(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 11, 22, 17, 0, 0, 0, time.UTC)
	now := reset.Add(-20 * time.Minute) // a fake clock
	use := func(remaining int) github.HourUse {
		return github.HourUse{Calls: map[string]int{"merge check": 2000, "page": 900, "rules page": 100}, Limit: 5000, Remaining: remaining, Reset: reset}
	}
	// useSource has no embedded git host: any other call would panic, so
	// this also shows the item is built from what is kept, with no GitHub call.
	s := &Server{Router: &route.Router{Src: useSource{use: use(1480)}}, Now: func() time.Time { return now }}
	n := s.apiLimitNeedFor(context.Background(), "acme/app")
	want := "GitHub calls: 3,520 of 5,000 used this hour, mostly merge checks. Resets at 17:00 UTC."
	if n == nil || n.Text != want || n.Href != "/r/acme/app/report?open=rp5#github-calls" {
		t.Fatalf("at 70.4%%: %+v", n)
	}
	// Exactly 70% shows; one call less doesn't.
	if n := (&Server{Router: &route.Router{Src: useSource{use: use(1500)}}, Now: func() time.Time { return now }}).apiLimitNeedFor(context.Background(), "acme/app"); n == nil {
		t.Fatal("no item at exactly 70%")
	}
	if n := (&Server{Router: &route.Router{Src: useSource{use: use(1501)}}, Now: func() time.Time { return now }}).apiLimitNeedFor(context.Background(), "acme/app"); n != nil {
		t.Fatalf("item below 70%%: %+v", n)
	}
	// After the reset it goes on its own.
	s.Now = func() time.Time { return reset }
	if n := s.apiLimitNeedFor(context.Background(), "acme/app"); n != nil {
		t.Fatalf("item after the reset: %+v", n)
	}
	// Nothing known: no numbers from GitHub yet, or a source that doesn't count.
	s.Now = func() time.Time { return now }
	s.Router.Src = useSource{use: github.HourUse{Calls: map[string]int{"page": 5000}, Remaining: -1}}
	if n := s.apiLimitNeedFor(context.Background(), "acme/app"); n != nil {
		t.Fatalf("item with no limit seen: %+v", n)
	}
	type noCount struct{ route.Source }
	s.Router.Src = noCount{}
	if n := s.apiLimitNeedFor(context.Background(), "acme/app"); n != nil {
		t.Fatalf("item without counts: %+v", n)
	}
	// No caller counted: the line leaves out the caller.
	text, ok := apiLimitText(github.HourUse{Limit: 5000, Remaining: 0, Reset: reset}, now)
	if !ok || strings.Contains(text, "mostly") || !strings.HasPrefix(text, "GitHub calls: 5,000 of 5,000 used this hour. ") {
		t.Fatalf("no callers: %q", text)
	}
}

// The item shows in Today's Needs you with one button, and not below 70%.
func TestAPILimitNeedOnToday(t *testing.T) {
	t.Parallel()
	url, app := recentSite(t, func(fl *fakeLevels) LevelsStore { return &recentLevels{fakeLevels: fl} })
	reset := useReset
	app.Now = func() time.Time { return reset.Add(-time.Hour) }
	use := github.HourUse{Calls: map[string]int{"merge check": 10}, Limit: 5000, Remaining: 1000, Reset: reset}
	app.Router.Src = useSource{Source: app.Router.Src, use: use}
	_, body := get(t, noFollow(), url+"/r/acme/app/live")
	if !strings.Contains(body, "GitHub calls: 4,000 of 5,000 used this hour, mostly merge checks. Resets at") ||
		!strings.Contains(body, `href="/r/acme/app/report?open=rp5#github-calls"`) || !strings.Contains(body, "See GitHub calls") {
		t.Fatalf("no item in Needs you:\n%s", body)
	}
	use.Remaining = 2000
	app.Router.Src = useSource{Source: app.Router.Src.(useSource).Source, use: use}
	_, body = get(t, noFollow(), url+"/r/acme/app/live")
	if strings.Contains(body, "See GitHub calls") {
		t.Fatal("item below 70%")
	}
}

// limitSource knows the limit's numbers from memory; counted counts the
// reads of the callers' counts, which come from the database.
type limitSource struct {
	useSource
	counted *int
}

func (l limitSource) LimitUse(string, string) (github.HourUse, bool) {
	return github.HourUse{Limit: l.use.Limit, Remaining: l.use.Remaining, Reset: l.use.Reset}, true
}

func (l limitSource) HourUse(ctx context.Context, owner, name string) (github.HourUse, bool) {
	*l.counted++
	return l.useSource.HourUse(ctx, owner, name)
}

// #1028: every page asks for every repository, so below the warning level
// the callers' counts aren't read; at it they are, for the line's words.
func TestAPILimitNeedReadsCountsOnlyWhenDue(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 11, 22, 17, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		remaining, counted int
		shown              bool
	}{{1501, 0, false}, {1500, 1, true}} {
		n := 0
		src := limitSource{useSource{use: github.HourUse{Calls: map[string]int{"page": 9}, Limit: 5000, Remaining: c.remaining, Reset: reset}}, &n}
		s := &Server{Router: &route.Router{Src: src}, Now: func() time.Time { return reset.Add(-time.Minute) }}
		need := s.apiLimitNeedFor(context.Background(), "acme/app")
		if (need != nil) != c.shown || n != c.counted {
			t.Errorf("%d left: item %+v, counts read %d times, want %d", c.remaining, need, n, c.counted)
		}
	}
}
