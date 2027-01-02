package github

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

func limitOutClient(t *testing.T, body string, clk *clock, reset time.Time) *Client {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		http.Error(w, body, http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet,
		RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
}

// The hourly limit running out tells the hook once, with the caller that
// made most of the hour's calls; the calls refused after it tell nothing.
func TestLimitOutTellsOnceWithTopCaller(t *testing.T) {
	t.Parallel()
	clk := &clock{time.Date(2027, 1, 2, 12, 52, 0, 0, time.UTC)}
	reset := time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC)
	c := limitOutClient(t, `{"message":"API rate limit exceeded for installation ID 1."}`, clk, reset)
	var mu sync.Mutex
	var got []LimitOut
	told := make(chan struct{}, 4)
	c.OnLimitOut(func(o LimitOut) {
		mu.Lock()
		got = append(got, o)
		mu.Unlock()
		told <- struct{}{}
	})
	ctx := integration.WithCaller(context.Background(), "page")
	c.GetRepo(ctx, "acme", "app") // refused by GitHub: the limit starts
	<-told
	for i := 0; i < 3; i++ {
		c.GetRepo(ctx, "acme", "app") // not sent: the limit is in force
	}
	// A second, separate installation runs out on its own.
	c.GetRepo(ctx, "other", "app")
	<-told
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("told %d times, want once for each installation: %+v", len(got), got)
	}
	o := got[0]
	if o.Host != "GitHub" || o.Installation != "acme" || !o.Until.Equal(reset) || o.Top != "page" || o.TopCalls != 1 || o.Calls != 1 {
		t.Fatalf("got %+v, want acme until 13:00 with page as the top caller", o)
	}
}

// The short "too many calls at once" refusal tells nothing.
func TestLimitOutIgnoresSecondaryLimit(t *testing.T) {
	t.Parallel()
	clk := &clock{time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)}
	c := limitOutClient(t, `{"message":"You have exceeded a secondary rate limit."}`, clk, clk.t.Add(time.Minute))
	var n int
	var mu sync.Mutex
	c.OnLimitOut(func(LimitOut) { mu.Lock(); n++; mu.Unlock() })
	c.GetRepo(context.Background(), "acme", "app")
	if lerr := c.Limited("acme", "app"); lerr == nil {
		t.Fatal("the secondary limit wasn't kept")
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 0 {
		t.Fatalf("told %d times for a secondary limit, want none", n)
	}
}
