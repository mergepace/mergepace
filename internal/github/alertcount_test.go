package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// alertsHost answers the open alert lists of acme/app: n open of each
// kind, served one page of per_page. It counts the reads by path and page
// size.
type alertsHost struct {
	mu    sync.Mutex
	n     int
	reads map[string]int // "<kind> <per_page>" → reads
}

func (h *alertsHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	kind := map[string]string{"/repos/acme/app/dependabot/alerts": "dependabot", "/repos/acme/app/code-scanning/alerts": "code-scanning"}[r.URL.Path]
	if kind == "" {
		http.NotFound(w, r)
		return
	}
	per := r.URL.Query().Get("per_page")
	h.reads[kind+" "+per]++
	var size int
	fmt.Sscan(per, &size)
	fmt.Fprint(w, "[")
	for i := 0; i < min(h.n, size); i++ {
		if i > 0 {
			fmt.Fprint(w, ",")
		}
		fmt.Fprintf(w, `{"number":%d}`, i+1)
	}
	fmt.Fprint(w, "]")
}

func (h *alertsHost) total() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := 0
	for _, n := range h.reads {
		t += n
	}
	return t
}

// Before: every merge decision read both kinds' lists with pages of 100
// (2 reads of up to 100 full alerts each, per decision). Now a page of one,
// kept until an alert webhook or the 30-minute backstop: 10 decisions make
// 2 small reads, and the same answer (alerts open or not).
func TestOpenSecurityAlertsKeptUntilForgotten(t *testing.T) {
	t.Parallel()
	h := &alertsHost{n: 3, reads: map[string]int{}}
	srv := githubtest.NewServer(t, http.HandlerFunc(h.serve))
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: func() time.Time { return now }}
	ctx := context.Background()
	for range 10 {
		n, err := c.OpenSecurityAlerts(ctx, "acme", "app")
		if err != nil || n == 0 {
			t.Fatalf("OpenSecurityAlerts = %d, %v; want alerts open", n, err)
		}
	}
	if got := h.total(); got != 2 {
		t.Fatalf("10 decisions made %d reads, want 2 (one per kind): %v", got, h.reads)
	}
	if h.reads["dependabot 1"] != 1 || h.reads["code-scanning 1"] != 1 {
		t.Fatalf("reads = %v, want pages of one", h.reads)
	}
	// Setup's count needs a full page: read once, then the decision's
	// answer for that kind comes from it.
	n, noAccess, err := c.openAlerts(ctx, "acme", "app", "dependabot", 100)
	if err != nil || noAccess || n != 3 {
		t.Fatalf("Setup count = %d, %v, %v; want 3", n, noAccess, err)
	}
	if n, _, _ := c.openAlerts(ctx, "acme", "app", "dependabot", 100); n != 3 || h.total() != 3 {
		t.Fatalf("Setup again: %d with %d reads, want 3 with 3 reads", n, h.total())
	}

	// The alerts are closed and a webhook says so: the next decision
	// reads again and sees none.
	h.mu.Lock()
	h.n = 0
	h.mu.Unlock()
	c.ForgetSecurityAlerts(ctx, "acme", "APP")
	if n, err := c.OpenSecurityAlerts(ctx, "acme", "app"); err != nil || n != 0 {
		t.Fatalf("after the webhook: %d, %v; want none", n, err)
	}
	if got := h.total(); got != 5 {
		t.Fatalf("after the webhook: %d reads, want 5", got)
	}
	// A missed webhook: the backstop reads again after 30 minutes.
	h.mu.Lock()
	h.n = 1
	h.mu.Unlock()
	now = now.Add(29 * time.Minute)
	if n, _ := c.OpenSecurityAlerts(ctx, "acme", "app"); n != 0 {
		t.Fatalf("within the backstop: %d, want the kept none", n)
	}
	now = now.Add(time.Minute)
	if n, _ := c.OpenSecurityAlerts(ctx, "acme", "app"); n == 0 {
		t.Fatal("after the backstop: none, want the new alert")
	}
}

// Turning Dependabot alerts on counts within 5 minutes: no webhook says so,
// and until then every pull request is held. Code scanning being off is still
// asked only every 30 minutes.
func TestAlertsTurnedOnCountSoon(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	on, reads := false, map[string]int{}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads[r.URL.Path]++
		if on && r.URL.Path == "/repos/acme/app/dependabot/alerts" {
			fmt.Fprint(w, `[]`)
			return
		}
		http.Error(w, `{"message":"alerts are disabled for this repository."}`, http.StatusForbidden)
	}))
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: func() time.Time { return now }}
	ask := func() error { _, err := c.OpenSecurityAlerts(context.Background(), "acme", "app"); return err }
	if err := ask(); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("alerts off: %v, want no access", err)
	}
	mu.Lock()
	on = true
	mu.Unlock()
	now = now.Add(4 * time.Minute)
	if err := ask(); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("after 4 minutes: %v, want the kept answer", err)
	}
	now = now.Add(time.Minute)
	if err := ask(); err != nil {
		t.Fatalf("after 5 minutes: %v, want no alert open", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if d, s := reads["/repos/acme/app/dependabot/alerts"], reads["/repos/acme/app/code-scanning/alerts"]; d != 2 || s != 1 {
		t.Errorf("%d Dependabot and %d code scanning reads, want 2 and 1", d, s)
	}
}

// A read that fails isn't kept (the decision fails, closed, as before),
// and no access is kept like an answer.
func TestOpenSecurityAlertsFailureNotKept(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	fail, reads := true, 0
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if r.URL.Path == "/repos/acme/app/code-scanning/alerts" {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		if fail {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	if _, err := c.OpenSecurityAlerts(ctx, "acme", "app"); err == nil {
		t.Fatal("a failed read gave no error")
	}
	mu.Lock()
	fail = false
	failed := reads // the client may try a failing read more than once
	mu.Unlock()
	for range 3 {
		if n, err := c.OpenSecurityAlerts(ctx, "acme", "app"); err != nil || n != 0 {
			t.Fatalf("OpenSecurityAlerts = %d, %v; want 0", n, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	// After the failed read, dependabot once: code scanning's "no access"
	// from the first read was kept.
	if reads != failed+1 {
		t.Fatalf("%d reads after the failed one, want 1", reads-failed)
	}
}

// fakeMarks is AlertMarks shared by server copies, as the database is.
type fakeMarks struct {
	mu   sync.Mutex
	gen  map[string]int64
	fail bool
}

func (m *fakeMarks) AlertsGen(_ context.Context, repo string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return 0, fmt.Errorf("database down")
	}
	return m.gen[repo], nil
}

func (m *fakeMarks) BumpAlerts(_ context.Context, repo string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen == nil {
		m.gen = map[string]int64{}
	}
	m.gen[repo]++
	return nil
}

// A webhook reaches one server copy: another copy that kept "no alerts"
// sees the alert on its next decision, through the shared mark, not 30
// minutes later. A mark that can't be read never lets a kept answer
// stand (fail closed).
func TestOpenSecurityAlertsWebhookReachesEveryCopy(t *testing.T) {
	t.Parallel()
	h := &alertsHost{reads: map[string]int{}}
	srv := githubtest.NewServer(t, http.HandlerFunc(h.serve))
	marks := &fakeMarks{}
	copies := make([]*Client, 2)
	for i := range copies {
		copies[i] = &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
		copies[i].KeepAlertMarks(marks)
	}
	ctx := context.Background()
	for _, c := range copies {
		if n, err := c.OpenSecurityAlerts(ctx, "acme", "app"); err != nil || n != 0 {
			t.Fatalf("before: %d, %v; want none", n, err)
		}
	}
	// Kept: a second decision on each copy reads nothing.
	for _, c := range copies {
		c.OpenSecurityAlerts(ctx, "acme", "app")
	}
	if got := h.total(); got != 4 {
		t.Fatalf("%d reads for 4 decisions on 2 copies, want 4 (2 kinds each, kept)", got)
	}
	// An alert opens; only copy 0 gets the webhook.
	h.mu.Lock()
	h.n = 1
	h.mu.Unlock()
	if err := copies[0].ForgetSecurityAlerts(ctx, "acme", "app"); err != nil {
		t.Fatal(err)
	}
	if n, err := copies[1].OpenSecurityAlerts(ctx, "acme", "app"); err != nil || n == 0 {
		t.Fatalf("the copy without the webhook: %d, %v; want the open alert", n, err)
	}
	// The mark can't be read: kept answers don't stand, GitHub is read.
	marks.mu.Lock()
	marks.fail = true
	marks.mu.Unlock()
	before := h.total()
	copies[1].OpenSecurityAlerts(ctx, "acme", "app")
	copies[1].OpenSecurityAlerts(ctx, "acme", "app")
	if got := h.total() - before; got != 4 {
		t.Fatalf("%d reads with the mark unreadable, want 4 (nothing kept)", got)
	}
}
