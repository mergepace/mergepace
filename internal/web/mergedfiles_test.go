package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/route"
)

// memoryMergedFiles is a MergedFileStore in memory: one entry per merge,
// the first save kept, as the database does.
type memoryMergedFiles struct {
	mu    sync.Mutex
	saved map[string][]string // "repo#pull" → files
	saves int
	// full makes WouldKeepMerged answer false (200 newer merges saved);
	// keepErr makes it fail.
	full    bool
	keepErr error
}

func (m *memoryMergedFiles) WouldKeepMerged(context.Context, string, int, time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.full && m.keepErr == nil, m.keepErr
}

func (m *memoryMergedFiles) SaveMergedFiles(_ context.Context, repo string, pull int, _ time.Time, files []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	key := strings.ToLower(repo) + "#" + strconv.Itoa(pull)
	if m.saved == nil {
		m.saved = map[string][]string{}
	}
	if _, ok := m.saved[key]; !ok {
		m.saved[key] = slices.Clone(files)
	}
	return nil
}

func (m *memoryMergedFiles) HasMergedFiles(_ context.Context, repo string, pull int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.saved[strings.ToLower(repo)+"#"+strconv.Itoa(pull)]
	return ok, nil
}

func (m *memoryMergedFiles) MergedFiles(context.Context, string) ([]pathsuggest.Merge, error) {
	return nil, nil
}

func (m *memoryMergedFiles) files(repo string, pull int) ([]string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.saved[strings.ToLower(repo)+"#"+strconv.Itoa(pull)]
	return f, ok
}

// mergedHead is the merged head the tests' pull request 12 has: a full SHA,
// so the GitHub client keeps its file list.
const mergedHead = "0123456789abcdef0123456789abcdef01234567"

// mergedFilesServer is a server with a saved-merges store whose code host
// counts the reads of pull request 12's files.
func mergedFilesServer(t *testing.T) (*Server, *httptest.Server, *memoryMergedFiles, *atomic.Int64) {
	t.Helper()
	var reads atomic.Int64
	const filesPath = "/repos/acme/app/pulls/12/files"
	routes := githubtest.Routes{
		filesPath: `[{"filename":"internal/a.go"},{"filename":"internal/a_test.go","previous_filename":"internal/old_test.go"}]`,
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == filesPath {
			reads.Add(1)
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	st := &memoryMergedFiles{}
	app.MergedFiles = st
	srv := serveApp(t, app)
	return app, srv, st, &reads
}

func mergedHook(merged bool, base string, closed time.Time) string {
	return `{"action":"closed","repository":{"full_name":"acme/app","default_branch":"main"},"pull_request":{"number":12,"state":"closed","merged":` +
		strconv.FormatBool(merged) + `,"closed_at":"` + stamp(closed) + `","body":"","head":{"ref":"feat/x","sha":"` + mergedHead +
		`","repo":{"full_name":"someone/app"}},"base":{"ref":"` + base + `"}}}`
}

// A merged pull request's files are saved once, a fork's and one into
// another branch too; the same merge seen again (a redelivery, Mergepace's
// own merge) reads and saves nothing more. A pull request closed without
// merging saves nothing.
func TestMergedFilesSavedOnce(t *testing.T) {
	t.Parallel()
	app, srv, st, reads := mergedFilesServer(t)
	now := time.Now()

	deliverOK(t, srv.URL, "pull_request", mergedHook(false, "main", now))
	settleBackground(t, app)
	if _, ok := st.files("acme/app", 12); ok || reads.Load() != 0 {
		t.Fatalf("closed without merging: saved %v, %d reads", ok, reads.Load())
	}

	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "release", now))
	settleBackground(t, app)
	files, ok := st.files("Acme/App", 12)
	if want := []string{"internal/a.go", "internal/a_test.go", "internal/old_test.go"}; !ok || !slices.Equal(files, want) {
		t.Fatalf("saved %v (%v), want %v", files, ok, want)
	}
	// Seen again: another delivery of the merge (a new ID, so it is
	// handled again) and Mergepace's own merge of the same head.
	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "release", now.Add(time.Second)))
	app.saveMerged("acme/app", 12, mergedHead, now)
	settleBackground(t, app)
	if reads.Load() != 1 || st.saves != 1 {
		t.Fatalf("the same merge seen again: %d reads, %d saves; want 1 and 1", reads.Load(), st.saves)
	}
}

// The files the merge decision already read for the merged head serve the
// save: no read of the code host for it.
func TestMergedFilesFromKeptRead(t *testing.T) {
	t.Parallel()
	app, srv, st, reads := mergedFilesServer(t)
	// The merge decision's read at the head.
	if _, err := app.GitHub.PullFilesAt(context.Background(), "acme", "app", 12, mergedHead); err != nil {
		t.Fatal(err)
	}
	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "main", time.Now()))
	settleBackground(t, app)
	if _, ok := st.files("acme/app", 12); !ok {
		t.Fatal("the merge's files weren't saved")
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("%d reads of the files, want only the merge decision's", n)
	}
}

// Without a store nothing is read for a merge.
func TestMergedFilesNoStoreNoRead(t *testing.T) {
	t.Parallel()
	app, srv, _, reads := mergedFilesServer(t)
	app.MergedFiles = nil
	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "main", time.Now()))
	settleBackground(t, app)
	if n := reads.Load(); n != 0 {
		t.Fatalf("%d reads without a store, want 0", n)
	}
}

// Mergepace's own merge saves the merged pull request's files; one it
// didn't merge saves nothing.
func TestMergedFilesOwnMerge(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		app, h := approvedSite(t, on)
		h.mu.Lock()
		h.files = `[{"filename":"web/app.go"}]`
		h.mu.Unlock()
		st := &memoryMergedFiles{}
		app.MergedFiles = st
		app.runCheck(context.Background(), "acme/app", 42, 0)
		settleBackground(t, app)
		files, ok := st.files("acme/app", 42)
		if on && (!ok || !slices.Equal(files, []string{"web/app.go"})) {
			t.Fatalf("merged by Mergepace: saved %v (%v)", files, ok)
		}
		if !on && ok {
			t.Fatalf("not merged, yet saved %v", files)
		}
	}
}

// A merge older than the newest 200 saved, or one whose check fails, reads
// nothing from the code host (first time or on a redelivery), and saves
// nothing; a newer one is read once.
func TestMergedFilesOlderThanKeptNotRead(t *testing.T) {
	t.Parallel()
	app, srv, st, reads := mergedFilesServer(t)
	now := time.Now()
	st.mu.Lock()
	st.full = true
	st.mu.Unlock()
	for i := 0; i < 2; i++ {
		deliverOK(t, srv.URL, "pull_request", mergedHook(true, "main", now.Add(time.Duration(i)*time.Second)))
		settleBackground(t, app)
	}
	if reads.Load() != 0 || st.saves != 0 {
		t.Fatalf("an old merge: %d reads, %d saves; want none", reads.Load(), st.saves)
	}
	st.mu.Lock()
	st.full, st.keepErr = false, errors.New("db down")
	st.mu.Unlock()
	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "main", now.Add(time.Minute)))
	settleBackground(t, app)
	if reads.Load() != 0 || st.saves != 0 {
		t.Fatalf("a failed check: %d reads, %d saves; want none", reads.Load(), st.saves)
	}
	st.mu.Lock()
	st.keepErr = nil
	st.mu.Unlock()
	deliverOK(t, srv.URL, "pull_request", mergedHook(true, "main", now.Add(2*time.Minute)))
	settleBackground(t, app)
	if reads.Load() != 1 || st.saves != 1 {
		t.Fatalf("a newer merge: %d reads, %d saves; want 1 and 1", reads.Load(), st.saves)
	}
}
