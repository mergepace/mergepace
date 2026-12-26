package setupcheck

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func m(files ...string) Merge { return Merge{Files: files} }

var defaultDocs = []string{"docs/**", "README*"}

func TestSuggestWatch(t *testing.T) {
	merges := []Merge{
		m("internal/a.go", "docs/a.md"), m("internal/b.go", "README.md"), m("internal/c.go"), // internal: 2 of 3
		m("cmd/x.go", "docs/x.md"), m("cmd/y.go", "docs/y.md"), m("cmd/z.go", "docs/z.md"), m("cmd/w.go", "docs/w.md"), // cmd: 4 of 4
		m("web/a.html"), m("web/b.html"), m("web/c.html", "docs/c.md"), // web: 1 of 3: under half
		m("tools/a.go", "docs/t.md"), m("tools/b.go", "docs/t.md"), // tools: only 2 merges
		m(".github/ci.yml", "docs/ci.md"), m(".github/ci.yml", "docs/ci.md"), m(".github/ci.yml", "docs/ci.md"), // dot-folders never
		m("docs/only.md"), m("LICENSE"), // nothing to count
	}
	got := SuggestWatch(merges, defaultDocs)
	if want := []string{"cmd", "internal"}; !reflect.DeepEqual(got, want) {
		t.Errorf("suggested %v, want %v (best share first)", got, want)
	}
	if got := SuggestWatch(nil, defaultDocs); len(got) != 0 {
		t.Errorf("no merges: %v", got)
	}
	// At most three, whatever the history.
	var many []Merge
	for _, d := range []string{"a", "b", "c", "d", "e"} {
		for i := 0; i < 3; i++ {
			many = append(many, m(d+"/f.go", "docs/x.md"))
		}
	}
	if got := SuggestWatch(many, defaultDocs); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Errorf("capped list %v", got)
	}
}

func TestDocsWatchRow(t *testing.T) {
	rows := Rows(Facts{DocsSuggest: []string{"cmd", "internal"}})
	last := rows[len(rows)-1]
	if len(rows) != 11 || last.Key != KeyDocsWatch || last.State != Optional || !strings.Contains(last.Detail, "cmd, internal") ||
		!strings.Contains(last.Detail, "Docs writer") {
		t.Errorf("row %+v of %d", last, len(rows))
	}
	if n := len(Rows(Facts{})); n != 10 {
		t.Errorf("no suggestion: %d rows, want 10", n)
	}
	if n := len(Rows(Facts{DocsSuggest: []string{"cmd"}, DocsWatchSet: true})); n != 10 {
		t.Errorf("docs.watch already set: %d rows, want 10", n)
	}
}

// docsHost is fakeHost that also reads merges, counting the reads.
type docsHost struct {
	*fakeHost
	mu    sync.Mutex
	reads int
	err   error
	got   time.Time
	max   int
}

func (h *docsHost) RecentMerges(_ context.Context, _ string, since time.Time, max int) ([]Merge, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads++
	h.got, h.max = since, max
	if h.err != nil {
		return nil, h.err
	}
	return []Merge{m("cmd/a.go", "docs/a.md"), m("cmd/b.go", "docs/b.md"), m("cmd/c.go", "docs/c.md")}, nil
}

type docsSettings struct {
	fakeSettings
	watch []string
}

func (d docsSettings) Docs(string) ([]string, []string) { return defaultDocs, d.watch }

func docsRowOf(rows []Row) (Row, bool) {
	for _, r := range rows {
		if r.Key == KeyDocsWatch {
			return r, true
		}
	}
	return Row{}, false
}

func TestRunnerSuggestsDocsWatchOncePerDay(t *testing.T) {
	now := runAt
	h := &docsHost{fakeHost: &fakeHost{repos: []string{"acme/app"}}}
	r := &Runner{Host: h, Settings: docsSettings{}, Now: func() time.Time { return now }}
	ctx := context.Background()
	rows, err := r.Refresh(ctx, "acme/app")
	row, ok := docsRowOf(rows)
	if err != nil || !ok || !strings.Contains(row.Detail, "cmd") {
		t.Fatalf("rows %+v, err %v", rows, err)
	}
	if want := now.AddDate(0, 0, -90); !h.got.Equal(want) || h.max != MaxDocsMerges {
		t.Errorf("read since %v max %d, want %v and %d (bounded)", h.got, h.max, want, MaxDocsMerges)
	}
	// Checked again every 15 minutes: the kept answer is used.
	for i := 0; i < 3; i++ {
		now = now.Add(15 * time.Minute)
		if _, err := r.Refresh(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
	}
	if h.reads != 1 {
		t.Errorf("merges read %d times within a day, want 1", h.reads)
	}
	now = now.Add(24 * time.Hour)
	if _, err := r.Refresh(ctx, "acme/app"); err != nil || h.reads != 2 {
		t.Errorf("after a day: reads %d, err %v", h.reads, err)
	}
}

func TestRunnerNoDocsSuggestion(t *testing.T) {
	ctx := context.Background()
	// docs.watch already set: nothing read, no row.
	h := &docsHost{fakeHost: &fakeHost{repos: []string{"acme/app"}}}
	r := &Runner{Host: h, Settings: docsSettings{watch: []string{"cmd/**"}}}
	rows, _ := r.Refresh(ctx, "acme/app")
	if _, ok := docsRowOf(rows); ok || h.reads != 0 {
		t.Errorf("watch set: row %v, reads %d", ok, h.reads)
	}
	// A failed read gives no row, never fails the check, and is tried again.
	h = &docsHost{fakeHost: &fakeHost{repos: []string{"acme/app"}}, err: errors.New("502")}
	r = &Runner{Host: h, Settings: docsSettings{}}
	for i := 0; i < 2; i++ {
		rows, err := r.Refresh(ctx, "acme/app")
		if _, ok := docsRowOf(rows); ok || err != nil || len(rows) != 10 {
			t.Fatalf("failed read: row %v, err %v, %d rows", ok, err, len(rows))
		}
	}
	if h.reads != 2 {
		t.Errorf("failed read tried %d times, want 2", h.reads)
	}
	// A host that can't read merges: no row.
	r = &Runner{Host: &fakeHost{repos: []string{"acme/app"}}, Settings: docsSettings{}}
	if rows, _ := r.Refresh(ctx, "acme/app"); len(rows) != 10 {
		t.Errorf("%d rows, want 10", len(rows))
	}
}
