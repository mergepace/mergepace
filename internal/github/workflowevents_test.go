package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Each form of `on:` GitHub takes names the event, or doesn't; a file that
// isn't a workflow is an error.
func TestRunsOn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		runs, err  bool
	}{
		{"list", "on: [pull_request, merge_group]\njobs: {}\n", true, false},
		{"list without it", "on: [pull_request, push]\n", false, false},
		{"block list", "on:\n  - push\n  - merge_group\n", true, false},
		{"map", "on:\n  pull_request:\n    branches: [main]\n  merge_group:\n", true, false},
		{"map without it", "on:\n  pull_request:\n  push:\n    branches: [main]\n", false, false},
		{"word", "on: merge_group\n", true, false},
		{"other word", "on: push\n", false, false},
		{"quoted key", "\"on\": [merge_group]\n", true, false},
		{"a job named like it", "on: push\njobs:\n  merge_group:\n    runs-on: x\n", false, false},
		{"no on", "name: CI\njobs: {}\n", false, true},
		{"broken", "on: [push\n", false, true},
		{"not a map", "- on\n", false, true},
		{"empty", "", false, true},
	} {
		runs, err := RunsOn([]byte(c.body), "merge_group")
		if runs != c.runs || (err != nil) != c.err {
			t.Errorf("%s: runs %v, err %v; want %v, error %v", c.name, runs, err, c.runs, c.err)
		}
	}
}

// A push to the train's branch runs a workflow when its push filter lets the
// branch through; a filter Mergepace can't weigh says no.
func TestRunsOnPushToBranch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		runs       bool
	}{
		{"word", "on: push\n", true},
		{"list", "on: [pull_request, push]\n", true},
		{"no push", "on: pull_request\n", false},
		{"bare key", "on:\n  push:\n  pull_request:\n", true},
		{"all branches", "on:\n  push:\n    branches: ['**']\n", true},
		{"train glob", "on:\n  push:\n    branches: [main, 'mergepace/train/**']\n", true},
		{"one level star", "on:\n  push:\n    branches: ['mergepace/train/*']\n", true},
		{"star stops at slash", "on:\n  push:\n    branches: ['mergepace/*']\n", false},
		{"main only", "on:\n  push:\n    branches: [main]\n", false},
		{"negated", "on:\n  push:\n    branches: ['**', '!mergepace/train/**']\n", false},
		{"ignore other", "on:\n  push:\n    branches-ignore: ['release/**']\n", true},
		{"ignore it", "on:\n  push:\n    branches-ignore: ['mergepace/**']\n", false},
		{"tags only", "on:\n  push:\n    tags: ['v*']\n", false},
		{"paths filter", "on:\n  push:\n    branches: ['**']\n    paths: ['src/**']\n", false},
		{"odd pattern", "on:\n  push:\n    branches: ['mergepace/train/[0-9]']\n", false},
	} {
		runs, err := RunsOn([]byte(c.body), PushEventPrefix+"mergepace/train/1")
		if err != nil || runs != c.runs {
			t.Errorf("%s: runs %v, err %v; want %v", c.name, runs, err, c.runs)
		}
	}
	if _, err := RunsOn([]byte("name: CI\n"), PushEventPrefix+"x"); err == nil {
		t.Error("a file with no on: is read as a workflow")
	}
}

// memEvents is a WorkflowEventStore in memory, shared like the database
// between server copies.
type memEvents struct {
	mu   sync.Mutex
	rows map[string][2]string // repo|event → commit, answer
	err  error
}

func (m *memEvents) WorkflowEvent(_ context.Context, repo, event string) (string, WorkflowEvent, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return "", "", false, m.err
	}
	r, ok := m.rows[strings.ToLower(repo)+"|"+event]
	return r[0], WorkflowEvent(r[1]), ok, nil
}

func (m *memEvents) SaveWorkflowEvent(_ context.Context, repo, commit, event string, a WorkflowEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string][2]string{}
	}
	m.rows[strings.ToLower(repo)+"|"+event] = [2]string{commit, string(a)}
	return nil
}

// workflowHost answers acme/app's file reads from files (path at commit →
// body; a missing one is 404, one marked "500" is refused) and counts them.
type workflowHost struct {
	mu    sync.Mutex
	files map[string]string // "commit:path"
	reads int
}

func (h *workflowHost) client(t *testing.T) *Client {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/contents/")
		if !ok {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		h.reads++
		body, found := h.files[r.URL.Query().Get("ref")+":"+path]
		h.mu.Unlock()
		switch {
		case !found:
			http.NotFound(w, r)
		case body == "500":
			http.Error(w, "refused", http.StatusUnprocessableEntity)
		default:
			json.NewEncoder(w).Encode(map[string]any{"type": "file", "encoding": "base64", "size": len(body),
				"content": base64.StdEncoding.EncodeToString([]byte(body)), "sha": "b-" + path})
		}
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

func (h *workflowHost) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads
}

// treeAt is a kept file list at commit.
func treeAt(commit string, files ...string) *codehost.Tree {
	t := codehost.NewTree(files, true)
	t.Commit = commit
	return t
}

// events is a WorkflowEvents over h whose head is *head.
func (h *workflowHost) events(t *testing.T, saved WorkflowEventStore, head **codehost.Tree) *WorkflowEvents {
	return &WorkflowEvents{
		Client: h.client(t),
		Saved:  saved,
		Kept:   func(string) (*codehost.Tree, bool) { return *head, *head != nil },
		Tree:   func(context.Context, string) (*codehost.Tree, bool) { return *head, *head != nil },
	}
}

const queueEvent = "merge_group"

// The answer is read once per head and saved: a second check on the same
// head, a restart and another copy read nothing; a new head makes one
// read of its files; pages (Known) never read.
func TestWorkflowEventsReadOncePerHead(t *testing.T) {
	t.Parallel()
	h := &workflowHost{files: map[string]string{
		"c1:.github/workflows/ci.yml":   "on: [pull_request]\n",
		"c1:.github/workflows/lint.yml": "on: push\n",
		"c2:.github/workflows/ci.yml":   "on: [pull_request, merge_group]\n",
		"c2:.github/workflows/lint.yml": "on: push\n",
	}}
	ctx := context.Background()
	db := &memEvents{}
	head := treeAt("c1", ".github/workflows/ci.yml", ".github/workflows/lint.yml", ".github/workflows/sub/x.yml", "README.md", ".github/workflows/notes.txt")
	w := h.events(t, db, &head)
	if got := w.Known(ctx, "acme/app", queueEvent); got != setupcheck.NotRead {
		t.Fatalf("known before any check: %v", got)
	}
	if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.No {
		t.Fatalf("first check: %v %v", got, err)
	}
	if n := h.count(); n != 2 {
		t.Fatalf("%d reads, want the 2 workflow files only", n)
	}
	if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.No || h.count() != 2 {
		t.Fatalf("second check on the same head: %v %v, %d reads", got, err, h.count())
	}
	// A restart, or another copy: the saved answer, no read.
	other := h.events(t, db, &head)
	if got, err := other.Check(ctx, "Acme/App", queueEvent); err != nil || got != setupcheck.No || h.count() != 2 {
		t.Fatalf("another copy: %v %v, %d reads", got, err, h.count())
	}
	if got := other.Known(ctx, "acme/app", queueEvent); got != setupcheck.No {
		t.Fatalf("another copy's page: %v", got)
	}
	// The head moves: the page doesn't show the old answer, and the next
	// check reads the new head's files once.
	head = treeAt("c2", ".github/workflows/ci.yml", ".github/workflows/lint.yml")
	if got := w.Known(ctx, "acme/app", queueEvent); got != setupcheck.NotRead || h.count() != 2 {
		t.Fatalf("page after the head moved: %v, %d reads", got, h.count())
	}
	if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.Yes || h.count() != 4 {
		t.Fatalf("new head: %v %v, %d reads", got, err, h.count())
	}
	if got := other.Known(ctx, "acme/app", queueEvent); got != setupcheck.Yes {
		t.Fatalf("another copy's page after the new head: %v", got)
	}
	// A page with no file list kept shows the newest head checked.
	head = nil
	if got := other.Known(ctx, "acme/app", queueEvent); got != setupcheck.Yes || h.count() != 4 {
		t.Fatalf("page without a kept list: %v, %d reads", got, h.count())
	}
}

// Without the database the answer is kept in memory: no second read.
func TestWorkflowEventsInMemory(t *testing.T) {
	t.Parallel()
	h := &workflowHost{files: map[string]string{"c1:.github/workflows/ci.yaml": "on:\n  merge_group:\n"}}
	head := treeAt("c1", ".github/workflows/ci.yaml")
	w := h.events(t, nil, &head)
	ctx := context.Background()
	for range 2 {
		if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.Yes {
			t.Fatalf("check: %v %v", got, err)
		}
	}
	if h.count() != 1 || w.Known(ctx, "acme/app", queueEvent) != setupcheck.Yes {
		t.Fatalf("%d reads, known %v", h.count(), w.Known(ctx, "acme/app", queueEvent))
	}
}

// Whatever can't be read leaves the fact NotRead, never Yes or No: a
// broken file (saved: it stays broken at that commit), a failed read
// (not saved: the next check tries again), a list cut short (nothing
// read), and a database that can't be read on a page.
func TestWorkflowEventsUnreadableIsNotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("broken file", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{files: map[string]string{
			"c1:.github/workflows/a.yml": "on: [merge_group]\n",
			"c1:.github/workflows/b.yml": "on: [push\n",
		}}
		db := &memEvents{}
		head := treeAt("c1", ".github/workflows/a.yml", ".github/workflows/b.yml")
		w := h.events(t, db, &head)
		if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.NotRead {
			t.Fatalf("got %v %v", got, err)
		}
		if got, _ := w.Check(ctx, "acme/app", queueEvent); got != setupcheck.NotRead || h.count() != 2 {
			t.Fatalf("again: %v, %d reads (saved, not read again)", got, h.count())
		}
		if db.rows["acme/app|"+queueEvent][1] != string(WorkflowUnreadable) {
			t.Fatalf("saved %v", db.rows)
		}
	})

	t.Run("failed read", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{files: map[string]string{"c1:.github/workflows/a.yml": "500"}}
		db := &memEvents{}
		head := treeAt("c1", ".github/workflows/a.yml")
		w := h.events(t, db, &head)
		if got, err := w.Check(ctx, "acme/app", queueEvent); err == nil || got != setupcheck.NotRead {
			t.Fatalf("got %v %v", got, err)
		}
		if len(db.rows) != 0 || w.Known(ctx, "acme/app", queueEvent) != setupcheck.NotRead {
			t.Fatalf("a failed read was saved: %v", db.rows)
		}
	})

	t.Run("list and commit disagree", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{files: map[string]string{}}
		head := treeAt("c1", ".github/workflows/gone.yml")
		w := h.events(t, &memEvents{}, &head)
		if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.NotRead {
			t.Fatalf("got %v %v", got, err)
		}
	})

	t.Run("list cut short", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{}
		head := codehost.NewTree([]string{".github/workflows/a.yml"}, false)
		head.Commit = "c1"
		w := h.events(t, &memEvents{}, &head)
		if got, err := w.Check(ctx, "acme/app", queueEvent); err != nil || got != setupcheck.NotRead || h.count() != 0 {
			t.Fatalf("got %v %v, %d reads", got, err, h.count())
		}
	})

	t.Run("no list", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{}
		var head *codehost.Tree
		w := h.events(t, &memEvents{}, &head)
		if got, err := w.Check(ctx, "acme/app", queueEvent); err == nil || got != setupcheck.NotRead || h.count() != 0 {
			t.Fatalf("got %v %v, %d reads", got, err, h.count())
		}
	})

	t.Run("database down on a page", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{}
		head := treeAt("c1")
		w := h.events(t, &memEvents{err: errors.New("down")}, &head)
		if got := w.Known(ctx, "acme/app", queueEvent); got != setupcheck.NotRead {
			t.Fatalf("got %v", got)
		}
	})

	t.Run("no event", func(t *testing.T) {
		t.Parallel()
		h := &workflowHost{}
		head := treeAt("c1", ".github/workflows/a.yml")
		w := h.events(t, &memEvents{}, &head)
		if got, err := w.Check(ctx, "acme/app", " "); err != nil || got != setupcheck.NotRead || h.count() != 0 {
			t.Fatalf("got %v %v, %d reads", got, err, h.count())
		}
	})
}

// No workflow files at all: CI doesn't run on the event.
func TestWorkflowEventsNoWorkflows(t *testing.T) {
	t.Parallel()
	h := &workflowHost{}
	head := treeAt("c1", "README.md")
	w := h.events(t, &memEvents{}, &head)
	if got, err := w.Check(context.Background(), "acme/app", queueEvent); err != nil || got != setupcheck.No || h.count() != 0 {
		t.Fatalf("got %v %v, %d reads", got, err, h.count())
	}
}

// #418: a carried answer says so, and which commit the known answer stands
// for tells a carried one from one read again.
func TestWorkflowEventsKnownCommitAndCarried(t *testing.T) {
	t.Parallel()
	h := &workflowHost{files: map[string]string{
		"c1:.github/workflows/ci.yml": "on: merge_group\n",
		"c3:.github/workflows/ci.yml": "on: merge_group\n",
	}}
	ctx := context.Background()
	db := &memEvents{}
	head := treeAt("c1", ".github/workflows/ci.yml")
	w := h.events(t, db, &head)
	if got := w.KnownCommit(ctx, "acme/app", queueEvent); got != "" {
		t.Fatalf("known at %q before any read", got)
	}
	if _, err := w.Check(ctx, "acme/app", queueEvent); err != nil {
		t.Fatal(err)
	}
	if got := w.KnownCommit(ctx, "acme/app", queueEvent); got != "c1" {
		t.Fatalf("known at %q, want c1", got)
	}
	head = treeAt("c2", ".github/workflows/ci.yml")
	if got := w.KnownCommit(ctx, "acme/app", queueEvent); got != "" {
		t.Fatalf("known at %q while the new head isn't checked", got)
	}
	if !w.Carry(ctx, "acme/app", queueEvent, "c1", "c2", []string{"a.go"}) {
		t.Error("a push that changed no workflow file wasn't carried")
	}
	if got := w.KnownCommit(ctx, "acme/app", queueEvent); got != "c2" {
		t.Fatalf("known at %q, want c2", got)
	}
	if w.Carry(ctx, "acme/app", queueEvent, "c2", "c3", []string{".github/workflows/ci.yml"}) {
		t.Error("a push that changed a workflow file was carried")
	}
	if w.Carry(ctx, "acme/app", queueEvent, "c0", "c3", []string{"a.go"}) {
		t.Error("carried from a commit nothing is known for")
	}
}
