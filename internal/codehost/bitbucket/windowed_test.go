package bitbucket

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

var (
	winFrom = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	winTo   = time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
)

// winFake answers the two history lists with fixed data, whatever the
// filter says, so the adapter's own check of the window is what's tested.
// Everything else (finding the repository) goes to the usual fake.
type winFake struct {
	base    *fake
	mu      sync.Mutex
	prs     map[string][]map[string]any // by state in the q: "OPEN" or "CLOSED"
	runs    []map[string]any
	queries []string
	status  int
	pageLen int
}

func at(d time.Time) string { return d.Format("2006-01-02T15:04:05+00:00") }

func day(n int) time.Time { return winFrom.AddDate(0, 0, n) }

func winPR(id int, state string, created, updated time.Time) map[string]any {
	p := pr(id, state, alice, "user", map[string]any{"uuid": repoUUID})
	p["created_on"], p["updated_on"] = at(created), at(updated)
	return p
}

func winRun(n int, ref string, created time.Time) map[string]any {
	p := pipeline(n, "COMPLETED", "SUCCESSFUL", ref)
	p["created_on"] = at(created)
	return p
}

func (w *winFake) serve(rw http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, readBase)
	if !ok || (rest != "/pullrequests" && rest != "/pipelines") {
		w.base.serve(rw, r)
		return
	}
	w.mu.Lock()
	w.queries = append(w.queries, rest+"?"+r.URL.RawQuery)
	status, pageLen := w.status, w.pageLen
	w.mu.Unlock()
	if status != 0 {
		rw.WriteHeader(status)
		fmt.Fprintf(rw, `{"error":{"message":"no %s"}}`, r.Header.Get("Authorization"))
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	f := &fake{pageLen: pageLen}
	switch {
	case rest == "/pipelines":
		f.page(rw, r, w.runs)
	case strings.HasPrefix(r.URL.Query().Get("q"), `state = "OPEN" `): // Bitbucket ignores ?state= beside a q
		f.page(rw, r, w.prs["OPEN"])
	default:
		f.page(rw, r, w.prs["CLOSED"])
	}
}

func (w *winFake) seen() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.queries)
}

// winSetup is setup for a winFake: the same adapter, its own server.
func winSetup(t *testing.T, w *winFake, maxItems int) (*Adapter, string, *syncBuffer) {
	t.Helper()
	if w.base == nil {
		w.base = &fake{}
	}
	w.base.repoPath = "acme/app"
	ts := httptest.NewTLSServer(http.HandlerFunc(w.serve))
	t.Cleanup(ts.Close)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	logs := &syncBuffer{}
	c := &integration.Client{
		Name: Name, Title: "Bitbucket", Retries: -1, MaxItems: maxItems,
		HTTP: &safehttp.Client{TLS: &tls.Config{RootCAs: pool},
			AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() }},
	}
	a := New(Config{ID: "bb", API: ts.URL + "/2.0/", Client: c,
		Token: func(context.Context) (string, error) { return token, nil }})
	r, err := a.Repo(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return a, r.ID, logs
}

func numbers(cs []codehost.Change) []int {
	var out []int
	for _, c := range cs {
		out = append(out, c.Number)
	}
	slices.Sort(out)
	return out
}

func TestChangesBetween(t *testing.T) {
	t.Parallel()
	w := &winFake{prs: map[string][]map[string]any{
		"OPEN": {
			winPR(1, "OPEN", day(-30), day(-10)), // open all along, quiet: counts
			winPR(2, "OPEN", day(3), day(4)),     // created inside
			winPR(3, "OPEN", day(8), day(8)),     // created after the window
		},
		"CLOSED": {
			winPR(4, "MERGED", day(-3), day(2)),    // opened before, merged inside
			winPR(5, "DECLINED", day(-9), day(-5)), // closed before the window
			winPR(6, "SUPERSEDED", day(1), day(2)), // closed unmerged inside
			winPR(7, "MERGED", day(9), day(9)),     // created after
			winPR(2, "OPEN", day(3), day(4)),       // listed twice: counts once
		},
	}}
	a, id, _ := winSetup(t, w, 0)
	got, err := a.ChangesBetween(context.Background(), id, winFrom, winTo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{1, 2, 4, 6}; !slices.Equal(numbers(got), want) {
		t.Errorf("changes = %v, want %v", numbers(got), want)
	}
	for _, c := range got {
		switch c.Number {
		case 4:
			if c.State != codehost.ChangeMerged {
				t.Errorf("#4 state = %v, want merged", c.State)
			}
		case 6:
			if c.State != codehost.ChangeClosed {
				t.Errorf("#6 state = %v, want closed", c.State)
			}
		}
	}
	// The time is asked of Bitbucket, not read from the whole history.
	qs := strings.Join(w.seen(), "\n")
	for _, want := range []string{"created_on", "updated_on", "2026-11-27T00%3A00%3A00Z", "2026-11-20T00%3A00%3A00Z"} {
		if !strings.Contains(qs, want) {
			t.Errorf("queries %q don't filter on %s", qs, want)
		}
	}
}

func TestChangesBetweenPages(t *testing.T) {
	t.Parallel()
	w := &winFake{pageLen: 2, prs: map[string][]map[string]any{
		"OPEN": {winPR(1, "OPEN", day(1), day(1)), winPR(2, "OPEN", day(1), day(1)), winPR(3, "OPEN", day(1), day(1))},
	}}
	a, id, _ := winSetup(t, w, 0)
	got, err := a.ChangesBetween(context.Background(), id, winFrom, winTo)
	if err != nil || !slices.Equal(numbers(got), []int{1, 2, 3}) {
		t.Errorf("changes = %v, %v; want 1 2 3 over two pages", numbers(got), err)
	}
}

func TestChangesBetweenStopsAtTheCap(t *testing.T) {
	t.Parallel()
	w := &winFake{pageLen: 2, prs: map[string][]map[string]any{
		"OPEN": {winPR(1, "OPEN", day(1), day(1)), winPR(2, "OPEN", day(1), day(1)), winPR(3, "OPEN", day(1), day(1))},
	}}
	a, id, _ := winSetup(t, w, 2)
	got, err := a.ChangesBetween(context.Background(), id, winFrom, winTo)
	if !errors.Is(err, errTooMany) || got != nil {
		t.Errorf("changes = %v, %v; want errTooMany and no partial list", numbers(got), err)
	}
	if n := len(w.seen()); n != 1 {
		t.Errorf("%d reads, want 1: paging stops at the cap", n)
	}
}

func TestChangesBetweenFailsClosed(t *testing.T) {
	t.Parallel()
	bad := winPR(1, "OPEN", day(1), day(1))
	bad["created_on"] = "yesterday"
	for name, w := range map[string]*winFake{
		"refused":         {status: http.StatusForbidden},
		"server error":    {status: http.StatusInternalServerError},
		"unreadable time": {prs: map[string][]map[string]any{"OPEN": {bad}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, id, logs := winSetup(t, w, 0)
			got, err := a.ChangesBetween(context.Background(), id, winFrom, winTo)
			if err == nil || got != nil {
				t.Errorf("changes = %v, %v; want an error", got, err)
			}
			noSecret(t, logs, err)
		})
	}
}

func TestWindowedNeedsAKnownRepository(t *testing.T) {
	t.Parallel()
	a, _, _ := winSetup(t, &winFake{}, 0)
	if _, err := a.ChangesBetween(context.Background(), "{no}", winFrom, winTo); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ChangesBetween err = %v, want ErrNotFound", err)
	}
	if _, err := a.RunsBetween(context.Background(), "{no}", "", winFrom, winTo); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("RunsBetween err = %v, want ErrNotFound", err)
	}
}

func runNumbers(rs []codehost.Run) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

func TestRunsBetween(t *testing.T) {
	t.Parallel()
	w := &winFake{runs: []map[string]any{
		winRun(1, "main", day(1)),
		winRun(2, "feat", day(2)),
		winRun(3, "main", day(-1)), // before the window
		winRun(4, "main", day(7)),  // at the end: the window is half open
		winRun(5, "main", day(0)),  // at the start: inside
	}}
	a, id, _ := winSetup(t, w, 0)
	all, err := a.RunsBetween(context.Background(), id, "", winFrom, winTo)
	if err != nil || !slices.Equal(runNumbers(all), []string{"{p1}", "{p2}", "{p5}"}) {
		t.Errorf("all branches = %v, %v; want p1 p2 p5", runNumbers(all), err)
	}
	main, err := a.RunsBetween(context.Background(), id, "main", winFrom, winTo)
	if err != nil || !slices.Equal(runNumbers(main), []string{"{p1}", "{p5}"}) {
		t.Errorf("main = %v, %v; want p1 p5", runNumbers(main), err)
	}
	qs := w.seen()
	if last := qs[len(qs)-1]; !strings.Contains(last, "target.ref_name=main") || strings.Contains(last, "q=") {
		t.Errorf("last query %q doesn't filter on the branch the way Bitbucket reads (it ignores a q here)", last)
	}
	if first := qs[0]; strings.Contains(first, "target.ref_name") {
		t.Errorf("query %q filters on a branch when none was asked", first)
	}
}

// Bitbucket can't filter pipelines by time: reading stops at the page that
// reaches back before the window, not at the start of the history.
func TestRunsBetweenStopsReadingAtTheWindow(t *testing.T) {
	t.Parallel()
	w := &winFake{pageLen: 2, runs: []map[string]any{
		winRun(5, "main", day(3)), winRun(4, "main", day(2)),
		winRun(3, "main", day(1)), winRun(2, "main", day(-1)),
		winRun(1, "main", day(-2)), winRun(0, "main", day(-3)),
	}}
	a, id, _ := winSetup(t, w, 0)
	got, err := a.RunsBetween(context.Background(), id, "", winFrom, winTo)
	if err != nil || !slices.Equal(runNumbers(got), []string{"{p3}", "{p4}", "{p5}"}) {
		t.Errorf("runs = %v, %v; want p3 p4 p5", runNumbers(got), err)
	}
	if n := len(w.seen()); n != 2 {
		t.Errorf("%d reads, want 2: the third page is all before the window", n)
	}
	for _, r := range got {
		if r.Name != "Pipeline" || r.Created.IsZero() {
			t.Errorf("run %s: name %q, created %v; want one name for every run, and a time", r.ID, r.Name, r.Created)
		}
	}
}

func TestRunsBetweenStopsAtTheCap(t *testing.T) {
	t.Parallel()
	w := &winFake{pageLen: 2, runs: []map[string]any{
		winRun(1, "main", day(1)), winRun(2, "main", day(1)), winRun(3, "main", day(1)),
	}}
	a, id, _ := winSetup(t, w, 2)
	got, err := a.RunsBetween(context.Background(), id, "", winFrom, winTo)
	if !errors.Is(err, errTooMany) || got != nil {
		t.Errorf("runs = %v, %v; want errTooMany and no partial list", runNumbers(got), err)
	}
	if n := len(w.seen()); n != 1 {
		t.Errorf("%d reads, want 1: paging stops at the cap", n)
	}
}

func TestRunsBetweenFailsClosed(t *testing.T) {
	t.Parallel()
	bad := winRun(1, "main", day(1))
	bad["created_on"] = ""
	for name, w := range map[string]*winFake{
		"refused":         {status: http.StatusUnauthorized},
		"server error":    {status: http.StatusBadGateway},
		"unreadable time": {runs: []map[string]any{bad}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, id, logs := winSetup(t, w, 0)
			got, err := a.RunsBetween(context.Background(), id, "", winFrom, winTo)
			if err == nil || got != nil {
				t.Errorf("runs = %v, %v; want an error", got, err)
			}
			noSecret(t, logs, err)
		})
	}
}
