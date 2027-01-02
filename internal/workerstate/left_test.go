package workerstate

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A start command is shown only when it is a plain one: outside text,
// anything else is the usual place's command (#1798).
func TestStart(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"~/.local/bin/mergepace work":                          "~/.local/bin/mergepace work",
		"/usr/local/bin/mergepace work --setup acme-app-codex": "/usr/local/bin/mergepace work --setup acme-app-codex",
		" ~/bin/mergepace work ":                               "~/bin/mergepace work",
		"":                                                     DefaultStart,
		"mergepace work":                                       DefaultStart,
		"~/bin/mergepace work; rm -rf ~":                       DefaultStart,
		"~/bin/mergepace work --setup Acme":                    DefaultStart,
		"~/bin/$(id)/mergepace work":                           DefaultStart,
		"/a/../b/mergepace work":                               DefaultStart,
		"~/my bin/mergepace work":                              DefaultStart,
		"/" + strings.Repeat("a", 400) + " work":               DefaultStart,
	} {
		if got := Start(in); got != want {
			t.Errorf("Start(%q) = %q, want %q", in, got, want)
		}
	}
}

// Stops lists a repository's workers away for LeftAfter, newest first,
// forgets them after LeftListed and holds at most leftMax.
func TestStops(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var l Stops
	l.Note(Stopped{Key: "a", Repos: []string{"acme/app"}, At: now.Add(-time.Hour)})
	l.Note(Stopped{Key: "b", Repos: []string{"acme/app", "acme/shop"}, At: now.Add(-10 * time.Minute)})
	l.Note(Stopped{Key: "c", Repos: []string{"acme/app"}, At: now.Add(-time.Minute)}) // between two waits
	l.Note(Stopped{Key: "d", Repos: []string{"acme/app"}, At: now.Add(-LeftListed)})  // too long ago
	l.Note(Stopped{Key: "e", Repos: []string{"acme/app"}, At: now.Add(-time.Hour)})   // waits again
	waits := func(k string) bool { return k == "e" }
	got := l.In("acme/app", now, waits)
	if len(got) != 2 || got[0].Key != "b" || got[1].Key != "a" {
		t.Fatalf("In: %+v", got)
	}
	if got := l.In("acme/shop", now, waits); len(got) != 1 || got[0].Key != "b" {
		t.Fatalf("other repository: %+v", got)
	}
	if _, kept := l.gone["d"]; kept {
		t.Error("one past LeftListed is still kept")
	}
	for i := range leftMax + 10 {
		l.Note(Stopped{Key: fmt.Sprint("k", i), Repos: []string{"x/y"}, At: now.Add(time.Duration(i) * time.Second)})
	}
	if len(l.gone) != leftMax {
		t.Errorf("%d kept, want %d", len(l.gone), leftMax)
	}
	if _, kept := l.gone["k0"]; kept {
		t.Error("the oldest wasn't dropped")
	}
}
