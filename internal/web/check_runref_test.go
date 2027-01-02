package web

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/store"
)

// refReporter is a code host that takes the merge check with the check it
// made on the commit known: it records what it was told was known and
// answers run IDs r1, r2 … (none while noID is set).
type refReporter struct {
	reporterHost
	known []codehost.CheckRef
	n     int
	noID  bool
}

func (h *refReporter) ReportCheckPrevious(ctx context.Context, repoID, sha string, c codehost.Check) (codehost.CheckState, error) {
	panic("the saved run wasn't used")
}

func (h *refReporter) ReportCheckRef(ctx context.Context, repoID, sha string, c codehost.Check, known codehost.CheckRef) (codehost.CheckState, string, error) {
	if err := h.ReportCheck(ctx, repoID, sha, c); err != nil {
		return "", "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.known = append(h.known, known)
	if h.noID {
		return "", "", nil
	}
	if known.ID != "" && !c.Fresh {
		return known.State, known.ID, nil
	}
	h.n++
	return "", "r" + string(rune('0'+h.n)), nil
}

func (h *refReporter) lastKnown() codehost.CheckRef {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.known[len(h.known)-1]
}

// runIDs is a database of posted checks that keeps check run IDs too.
type runIDs struct {
	mu   sync.Mutex
	rows map[string]store.CheckRunID
}

func (d *runIDs) SavePostedCheck(context.Context, store.PostedCheck) error { return nil }
func (d *runIDs) PostedCheckOf(context.Context, string, int) (store.PostedCheck, bool, error) {
	return store.PostedCheck{}, false, nil
}
func (d *runIDs) SaveCheckRunID(_ context.Context, c store.CheckRunID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows[strings.ToLower(c.Repo)+"@"+c.Head] = c
	return nil
}
func (d *runIDs) CheckRunIDOf(_ context.Context, repo, head string) (store.CheckRunID, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.rows[strings.ToLower(repo)+"@"+head]
	return c, ok, nil
}
func (d *runIDs) ForgetCheckRunID(_ context.Context, repo, head string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.rows, strings.ToLower(repo)+"@"+head)
	return nil
}

// refSite is checkSite whose code host takes the check by its run, with
// db keeping the runs when set.
func refSite(t *testing.T, db *runIDs) (*Server, *refReporter) {
	t.Helper()
	app, _ := checkSite(t, "", "")
	settleBackground(t, app) // before what the check uses is set
	h := &refReporter{}
	app.RevertHost = h
	if db != nil {
		app.KeepPostedChecks(func() PostedCheckStore { return db })
	}
	return app, h
}

// The check run made on a commit is kept and handed to the next post on
// that commit, with what it said, so the host updates it without a read;
// what the caller learns of the earlier verdict is that saved one (#2011).
func TestPostCheckKeepsRunRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, db := range []*runIDs{nil, {rows: map[string]store.CheckRunID{}}} {
		app, h := refSite(t, db)
		if prev, err := app.postMergeCheckPrevious(ctx, "acme/app", runOf("in_progress", "", "wait"), false); err != nil || prev != "" {
			t.Fatalf("db %v: first post: prev %q, %v", db != nil, prev, err)
		}
		if k := h.lastKnown(); k.ID != "" {
			t.Fatalf("db %v: first post was told of run %+v", db != nil, k)
		}
		prev, err := app.postMergeCheckPrevious(ctx, "Acme/App", runOf("completed", "success", "ok"), false)
		if err != nil || prev != "in_progress" {
			t.Fatalf("db %v: second post: prev %q, %v; want in_progress", db != nil, prev, err)
		}
		if k := h.lastKnown(); k.ID != "r1" || k.State != codehost.CheckPending {
			t.Fatalf("db %v: second post was told of %+v, want r1 pending", db != nil, k)
		}
		other := runOf("completed", "failure", "no")
		other.HeadSHA = "def456"
		if _, err := app.postMergeCheckPrevious(ctx, "acme/app", other, false); err != nil {
			t.Fatal(err)
		}
		if k := h.lastKnown(); k.ID != "" {
			t.Fatalf("db %v: another commit was told of %+v", db != nil, k)
		}
		// A post that names no run forgets the one kept: the next looks it up.
		h.noID = true
		if _, err := app.postMergeCheckPrevious(ctx, "acme/app", runOf("completed", "failure", "no"), true); err != nil {
			t.Fatal(err)
		}
		h.noID = false
		if _, err := app.postMergeCheckPrevious(ctx, "acme/app", runOf("completed", "failure", "no"), false); err != nil {
			t.Fatal(err)
		}
		if k := h.lastKnown(); k.ID != "" {
			t.Fatalf("db %v: a run no longer known was handed on: %+v", db != nil, k)
		}
	}
}

// The database's runs are what a restart or another server copy uses.
func TestPostCheckRunRefSurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &runIDs{rows: map[string]store.CheckRunID{}}
	first, _ := refSite(t, db)
	if _, err := first.postMergeCheckPrevious(ctx, "acme/app", runOf("completed", "failure", "no"), false); err != nil {
		t.Fatal(err)
	}
	again, h := refSite(t, db)
	prev, err := again.postMergeCheckPrevious(ctx, "acme/app", runOf("completed", "success", "ok"), false)
	if err != nil || prev != "failure" {
		t.Fatalf("after a restart: prev %q, %v; want failure", prev, err)
	}
	if k := h.lastKnown(); k.ID != "r1" || k.State != codehost.CheckFail {
		t.Fatalf("after a restart the post was told of %+v, want r1 fail", k)
	}
}
