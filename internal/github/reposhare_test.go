package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

// shareHost is a GitHub with a limit of 10 calls an hour that counts every
// answer, but answers 304 to a read that sends an ETag.
type shareHost struct {
	clk   *clock
	reset time.Time
	used  atomic.Int32
	log   bytes.Buffer
	c     *Client
}

func newShareHost(t *testing.T) *shareHost {
	t.Helper()
	h := &shareHost{clk: &clock{time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC)}}
	h.reset = h.clk.t.Add(30 * time.Minute)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		same := r.Header.Get("If-None-Match") != ""
		if !same {
			h.used.Add(1)
		}
		w.Header().Set("X-RateLimit-Limit", "10")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(0, 10-int(h.used.Load()))))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(h.reset.Unix(), 10))
		if strings.HasSuffix(r.URL.Path, "/kept") {
			w.Header().Set("ETag", `"v1"`)
		}
		if same {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	h.c = &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: h.clk.now, Log: slog.New(slog.NewTextHandler(&h.log, nil)),
		RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
	return h
}

// read is one merge check's read (urgent) of repo.
func (h *shareHost) read(repo string) error {
	var out struct{}
	return h.c.get(integration.WithPriority(context.Background(), integration.Urgent), "/repos/"+repo+"/x", &out)
}

func (h *shareHost) reads(t *testing.T, repo string, n int) {
	t.Helper()
	for i := range n {
		if err := h.read(repo); err != nil {
			t.Fatalf("read %d of %s: %v", i+1, repo, err)
		}
	}
}

// With less than a fifth left, the repository that used more than half
// waits, its merge checks too, and another repository of the account goes
// on, until the limit resets (#2005).
func TestRepoShareKeepsTheRestForTheOthers(t *testing.T) {
	t.Parallel()
	h := newShareHost(t)
	h.reads(t, "acme/quiet", 1)
	h.reads(t, "acme/busy", 8) // 1 of 10 left
	sent := h.used.Load()
	var be *BudgetError
	for range 3 {
		if err := h.read("Acme/Busy"); !errors.As(err, &be) || !be.Share || !be.Until.Equal(h.reset) {
			t.Fatalf("the busy repository's merge check: %v, want it to wait for the others", err)
		}
	}
	if h.used.Load() != sent {
		t.Fatal("a call that waits was sent")
	}
	want := "This repository used more than half of GitHub's API limit for this installation (1 of 10 left until 14:30 UTC, in 30 min); Mergepace keeps the rest for your other repositories, and goes on with this one then."
	if be.Error() != want {
		t.Fatalf("words:\n%s\nwant\n%s", be.Error(), want)
	}
	if n := strings.Count(h.log.String(), "one repository used more than half"); n != 1 {
		t.Fatalf("%d log lines, want 1 a window:\n%s", n, h.log.String())
	}
	if err := h.c.Limited("acme", "busy"); !errors.As(err, &be) || !be.Share {
		t.Fatalf("Limited for the busy repository: %v", err)
	}
	if err := h.c.Limited("acme", "quiet"); !errors.As(err, &be) || be.Share {
		t.Fatalf("Limited for the quiet repository: %v", err)
	}
	h.reads(t, "acme/quiet", 1)

	// A new window: the counts start again.
	h.clk.t = h.reset.Add(time.Second)
	h.reset = h.reset.Add(time.Hour)
	h.used.Store(0)
	h.reads(t, "acme/busy", 1)
}

// Nobody waits while a fifth is left, when no repository used more than
// half, or when the account has one active repository.
func TestRepoShareHoldsNobodyElse(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]map[string]int{
		"a fifth is left": {"acme/busy": 7, "acme/quiet": 1},
		"half each":       {"acme/busy": 5, "acme/quiet": 4},
		"one repository":  {"acme/busy": 9},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newShareHost(t)
			h.reads(t, "acme/quiet", use["acme/quiet"])
			h.reads(t, "acme/busy", use["acme/busy"])
			h.reads(t, "acme/busy", 1)
		})
	}
}

// An answer from the cache isn't counted, as GitHub doesn't.
func TestRepoShareLeavesOutCachedAnswers(t *testing.T) {
	t.Parallel()
	h := newShareHost(t)
	h.reads(t, "acme/quiet", 4)
	var out struct{}
	for range 9 { // 1 counted, 8 unchanged
		if err := h.c.get(context.Background(), "/repos/acme/busy/kept", &out); err != nil {
			t.Fatal(err)
		}
	}
	h.reads(t, "acme/busy", 4) // 5 of 10 counted, 1 left
	h.reads(t, "acme/busy", 1)
}

// The repositories counted are bounded; one past the bound never waits.
func TestRepoSharesAreBounded(t *testing.T) {
	t.Parallel()
	var s repoShares
	reset := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	for i := range maxRepoShares + 10 {
		s.note(fmt.Sprintf("acme/r%d", i), reset)
	}
	if len(s.calls) != maxRepoShares {
		t.Fatalf("%d repositories counted, want %d", len(s.calls), maxRepoShares)
	}
	last := fmt.Sprintf("acme/r%d", maxRepoShares+9)
	for range 10 {
		s.note(last, reset)
	}
	if s.over(last, 10, reset) {
		t.Fatal("a repository that isn't counted waits")
	}
}
