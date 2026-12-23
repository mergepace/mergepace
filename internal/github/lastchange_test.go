package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestLastChange(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/commits" || r.URL.Query().Get("per_page") != "1" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("path") {
		case "CHANGELOG.md":
			io.WriteString(w, `[{"commit":{"committer":{"date":"2026-11-01T10:00:00Z"}}}]`)
		default:
			io.WriteString(w, `[]`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	at, found, err := c.LastChange(context.Background(), "acme", "app", "CHANGELOG.md")
	if err != nil || !found || !at.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("got %v %v %v", at, found, err)
	}
	if _, found, err := c.LastChange(context.Background(), "acme", "app", "NEWS.md"); err != nil || found {
		t.Fatalf("no commit: found %v, err %v", found, err)
	}
}

func TestMergedSince(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/pulls" || r.URL.Query().Get("state") != "closed" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `[
			{"number":3,"updated_at":"2026-11-07T12:00:00Z","merged_at":"2026-11-07T11:00:00Z","body":"Fixes mergepace:docs-2. Part of #11"},
			{"number":4,"updated_at":"2026-11-07T11:30:00Z","merged_at":null,"body":"closed unmerged"},
			{"number":2,"updated_at":"2026-11-07T10:30:00Z","merged_at":"2026-11-07T10:00:00Z","body":"Fixes #9"},
			{"number":1,"updated_at":"2026-11-07T10:20:00Z","merged_at":"2026-11-05T10:00:00Z","body":""},
			{"number":0,"updated_at":"2026-11-01T00:00:00Z","merged_at":"2026-11-01T00:00:00Z","body":""}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.MergedSince(context.Background(), "acme", "app", time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Number != 2 || got[1].Number != 3 {
		t.Fatalf("got %+v, want #2 then #3", got)
	}
	if len(got[0].Closes) != 1 || got[0].Closes[0] != 9 || len(got[1].Fixes) != 1 || got[1].Fixes[0] != "mergepace:docs-2" {
		t.Fatalf("closes %v, fixes %v", got[0].Closes, got[1].Fixes)
	}
	if len(got[1].PartOf) != 1 || got[1].PartOf[0] != 11 || len(got[0].PartOf) != 0 {
		t.Fatalf("part of %v and %v, want none then #11", got[0].PartOf, got[1].PartOf)
	}
}

// closedPage is n closed pull requests as GitHub lists them, numbered down
// from first and updated a second apart, back from at; each merged then.
func closedPage(first, n int, at time.Time) string {
	list := make([]map[string]any, n)
	for i := range list {
		when := at.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
		list[i] = map[string]any{"number": first - i, "updated_at": when, "merged_at": when}
	}
	b, _ := json.Marshal(list)
	return string(b)
}

// MergedAll says whether its list reaches back to since: not when it ran
// out of pages. A pull request that
// moves to the top while the pages are read is still found.
func TestMergedAll(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	first := 0
	for name, tc := range map[string]struct {
		page     func(n int) string
		want     int
		complete bool
		reads    int
	}{
		"none closed":        {func(int) string { return `[]` }, 0, true, 1},
		"one page":           {func(int) string { return closedPage(5, 5, now) }, 5, true, 1},
		"reaches past since": {func(int) string { return closedPage(100, 100, since.Add(9*time.Second)) }, 10, true, 1},
		"out of pages":       {func(n int) string { return closedPage(10000-n*100, 100, now) }, 1000, false, maxMergedPages},
		"moved to the top": {func(n int) string {
			if n == 2 {
				return closedPage(100, 3, now.Add(-100*time.Second))
			}
			if first++; first == 1 {
				return closedPage(200, 100, now)
			}
			return strings.TrimSuffix(closedPage(999, 1, now.Add(time.Second)), "]") + "," + strings.TrimPrefix(closedPage(200, 99, now), "[")
		}, 104, true, 3},
		"all moved": {func(n int) string {
			if n == 2 {
				return closedPage(100, 3, now.Add(-100*time.Second))
			}
			return closedPage(1000, 100, now.Add(time.Duration(n)*time.Hour))
		}, 0, false, 0},
	} {
		reads := 0
		srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads++
			n, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if name == "all moved" && n == 1 && reads == 1 {
				io.WriteString(w, closedPage(200, 100, now))
				return
			}
			io.WriteString(w, tc.page(n))
		}))
		c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
		got, complete, err := c.MergedAll(context.Background(), "acme", "app", since)
		srv.Close()
		if err != nil || complete != tc.complete {
			t.Errorf("%s: complete %v, err %v; want %v", name, complete, err, tc.complete)
		}
		if name != "all moved" && (len(got) != tc.want || reads != tc.reads) {
			t.Errorf("%s: %d merges in %d reads, want %d in %d", name, len(got), reads, tc.want, tc.reads)
		}
	}
}

// An entry with no update time fails MergedAll: where the list ends can't
// be told.
func TestMergedAllNoUpdateTime(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `[{"number":3}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	if got, complete, err := c.MergedAll(context.Background(), "acme", "app", time.Now()); err == nil || complete {
		t.Fatalf("got %v, complete %v, err %v", got, complete, err)
	}
}
