package azuredevops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
)

// Commits, as 40-digit hashes made from one letter.
func hx(c byte) string { return strings.Repeat(string(c), 40) }

var (
	cA, cM, cP, cQ, cMB = hx('a'), hx('b'), hx('c'), hx('d'), hx('f')
)

// mvChange is one changed file of a diff, as Azure DevOps lists it.
func mvChange(kind, path, orig, blob string) map[string]any {
	return map[string]any{
		"changeType": kind, "originalPath": orig,
		"item": map[string]any{"path": path, "objectId": blob, "gitObjectType": "blob"},
	}
}

// mvDiff is one answer of the diffs call.
type mvDiff struct {
	common  string
	changes []map[string]any
	counts  map[string]int // nil: counted from changes
	partial bool           // allChangesIncluded false
	status  int            // 0: 200
}

// moveFake answers commits and diffs with the branch "main".
type moveFake struct {
	mu      sync.Mutex
	parents map[string][]string
	diffs   map[string]mvDiff // by commit
	calls   []string
}

func (m *moveFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	prefix := "/acme/_apis/git/repositories/" + repoID
	p := r.URL.EscapedPath()
	q := r.URL.Query()
	switch {
	case strings.HasPrefix(p, prefix+"/commits/"):
		sha := strings.TrimPrefix(p, prefix+"/commits/")
		m.calls = append(m.calls, "commit "+sha)
		ps, ok := m.parents[sha]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		write(map[string]any{"commitId": sha, "parents": ps})
	case p == prefix+"/diffs/commits":
		sha := q.Get("targetVersion")
		m.calls = append(m.calls, "diff "+sha)
		d, ok := m.diffs[sha]
		if !ok || q.Get("baseVersion") != "main" || q.Get("baseVersionType") != "branch" || q.Get("targetVersionType") != "commit" || q.Get("diffCommonCommit") != "true" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if d.status != 0 {
			w.WriteHeader(d.status)
			return
		}
		top, _ := strconv.Atoi(q.Get("$top"))
		skip, _ := strconv.Atoi(q.Get("$skip"))
		end := min(skip+top, len(d.changes))
		counts := d.counts
		if counts == nil {
			counts = map[string]int{"Edit": len(d.changes)}
		}
		write(map[string]any{
			"commonCommit": d.common, "changes": d.changes[min(skip, end):end],
			"allChangesIncluded": !d.partial && end == len(d.changes), "changeCounts": counts,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// cleanMerge: A is approved; M merges P (on main) into A; head M. Both
// heads' own changes are x.go, seen from their common commits with main.
func cleanMerge() *moveFake {
	own := []map[string]any{mvChange("edit", "/x.go", "", "blob1")}
	return &moveFake{
		parents: map[string][]string{cM: {cA, cP}},
		diffs: map[string]mvDiff{
			cP: {common: cP},
			cA: {common: cMB, changes: own},
			cM: {common: cP, changes: own},
		},
	}
}

func readMove(t *testing.T, m *moveFake, approved, head, base string) (codehost.HeadMove, error) {
	t.Helper()
	srv := httptest.NewTLSServer(m)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	a, err := New(Config{
		ID: "ado-1", BaseURL: srv.URL + "/acme/",
		Token: func(context.Context) (string, error) { return token, nil },
		TLS:   &tls.Config{RootCAs: pool},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.http.Retries = -1
	return a.ReadHeadMove(context.Background(), repoID, approved, head, base)
}

func TestReadHeadMoveCleanMergeCarries(t *testing.T) {
	t.Parallel()
	got, err := readMove(t, cleanMerge(), cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !got.LinksComplete || !got.OnBase[cP] || !got.ApprovedDiff.Complete || !got.HeadDiff.Complete {
		t.Fatalf("not read in full: %+v", got)
	}
	if got.ApprovedDiff.MergeBase != cMB || got.HeadDiff.MergeBase != cP {
		t.Errorf("merge bases = %q, %q", got.ApprovedDiff.MergeBase, got.HeadDiff.MergeBase)
	}
	if ok, why := approvals.Carries(got, cA, cM, "main"); !ok {
		t.Errorf("an approval doesn't carry over a clean merge of main: %v", why)
	}
}

func TestReadHeadMoveChangedOwnDiffDoesNotCarry(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	m.diffs[cM] = mvDiff{common: cP, changes: []map[string]any{mvChange("edit", "/x.go", "", "blob2")}}
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := approvals.Carries(got, cA, cM, "main"); ok {
		t.Errorf("an approval carried over a head whose own change differs: %+v", got)
	}
}

func TestReadHeadMoveRenameHasBothNames(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	mv := []map[string]any{mvChange("edit, rename", "/new.go", "/old.go", "blob1")}
	m.diffs[cA] = mvDiff{common: cMB, changes: mv}
	m.diffs[cM] = mvDiff{common: cP, changes: mv}
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	f := got.ApprovedDiff.Files
	if !got.ApprovedDiff.Complete || f["old.go"] == "" || f["old.go"] != f["new.go"] || len(f) != 2 {
		t.Errorf("files = %v complete=%v", f, got.ApprovedDiff.Complete)
	}
	if ok, _ := approvals.Carries(got, cA, cM, "main"); !ok {
		t.Error("a renamed file read the same on both heads doesn't carry")
	}
}

func TestReadHeadMoveStopsEarly(t *testing.T) {
	t.Parallel()
	t.Run("a rebase", func(t *testing.T) {
		t.Parallel()
		m := &moveFake{parents: map[string][]string{cM: {cQ}}}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.LinksComplete || len(got.Links) != 1 || got.OnBase != nil {
			t.Errorf("got %+v, %v", got, err)
		}
		if len(m.calls) != 1 {
			t.Errorf("read more than needed: %v", m.calls)
		}
	})
	t.Run("a merged-in commit not on the branch", func(t *testing.T) {
		t.Parallel()
		m := cleanMerge()
		m.diffs[cP] = mvDiff{common: cMB}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || !got.LinksComplete || got.OnBase[cP] {
			t.Errorf("got %+v, %v", got, err)
		}
		if got.ApprovedDiff.Files != nil || got.HeadDiff.Files != nil {
			t.Errorf("read the diffs after it couldn't carry: %+v", got)
		}
	})
	t.Run("a chain over the most links", func(t *testing.T) {
		t.Parallel()
		m := &moveFake{parents: map[string][]string{}}
		cur := cM
		for i := 0; i < codehost.MaxMoveLinks+5; i++ {
			next := fmt.Sprintf("%040x", i+1)
			m.parents[cur] = []string{next, cP}
			cur = next
		}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.LinksComplete || len(got.Links) != codehost.MaxMoveLinks {
			t.Errorf("links = %d complete=%v err=%v", len(got.Links), got.LinksComplete, err)
		}
	})
	t.Run("an approved diff cut short", func(t *testing.T) {
		t.Parallel()
		m := cleanMerge()
		d := m.diffs[cA]
		d.partial = true
		m.diffs[cA] = d
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.ApprovedDiff.Complete || got.HeadDiff.Files != nil {
			t.Errorf("got %+v, %v", got, err)
		}
	})
}

func TestReadHeadMoveCutShortIsNotComplete(t *testing.T) {
	t.Parallel()
	for name, mod := range map[string]func(d *mvDiff){
		"allChangesIncluded false":    func(d *mvDiff) { d.partial = true },
		"fewer changes than counted":  func(d *mvDiff) { d.counts = map[string]int{"Edit": 2} },
		"a file without a content ID": func(d *mvDiff) { d.changes = []map[string]any{mvChange("edit", "/x.go", "", "")} },
		"no changes":                  func(d *mvDiff) { d.changes = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := cleanMerge()
			d := m.diffs[cA]
			mod(&d)
			m.diffs[cA] = d
			got, err := readMove(t, m, cA, cM, "main")
			if err != nil || got.ApprovedDiff.Complete {
				t.Errorf("Complete = %v, err %v; want an incomplete diff", got.ApprovedDiff.Complete, err)
			}
			if ok, _ := approvals.Carries(got, cA, cM, "main"); ok {
				t.Error("an approval carried over a diff that was cut short")
			}
		})
	}
}

func TestReadHeadMovePagesThroughManyFiles(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	var many []map[string]any
	for i := range 250 {
		many = append(many, mvChange("add", fmt.Sprintf("/f%03d.go", i), "", fmt.Sprintf("blob%03d", i)))
	}
	m.diffs[cA] = mvDiff{common: cMB, changes: many}
	m.diffs[cM] = mvDiff{common: cP, changes: many}
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil || !got.ApprovedDiff.Complete || len(got.ApprovedDiff.Files) != 250 {
		t.Fatalf("files = %d complete=%v err=%v", len(got.ApprovedDiff.Files), got.ApprovedDiff.Complete, err)
	}
}

func TestReadHeadMoveFailsClosed(t *testing.T) {
	t.Parallel()
	t.Run("a rate limit on a diff is an error", func(t *testing.T) {
		t.Parallel()
		m := cleanMerge()
		m.diffs[cA] = mvDiff{status: http.StatusTooManyRequests}
		if _, err := readMove(t, m, cA, cM, "main"); err == nil {
			t.Error("a rate limit read as an answer")
		}
	})
	t.Run("an unknown commit is an error", func(t *testing.T) {
		t.Parallel()
		if _, err := readMove(t, &moveFake{}, cA, cM, "main"); err == nil {
			t.Error("a commit Azure DevOps doesn't have read as an answer")
		}
	})
	t.Run("a parent that isn't a full SHA is an error", func(t *testing.T) {
		t.Parallel()
		m := &moveFake{parents: map[string][]string{cM: {"abc123", cP}}}
		if _, err := readMove(t, m, cA, cM, "main"); err == nil {
			t.Error("a short parent was taken")
		}
	})
	t.Run("a bad SHA or branch sends nothing", func(t *testing.T) {
		t.Parallel()
		for _, c := range [][3]string{{"abc", cM, "main"}, {cA, "abc", "main"}, {cA, cM, "a..b"}, {cA, cM, ""}} {
			m := cleanMerge()
			got, err := readMove(t, m, c[0], c[1], c[2])
			if err != nil || len(m.calls) != 0 || got.LinksComplete || len(got.Links) != 0 {
				t.Errorf("%v: got %+v, %v after %v", c, got, err, m.calls)
			}
		}
	})
	t.Run("a repository that isn't an ID is not found", func(t *testing.T) {
		t.Parallel()
		a := &Adapter{base: "https://x.example/acme"}
		if _, err := a.ReadHeadMove(context.Background(), "not-an-id", cA, cM, "main"); err != codehost.ErrNotFound {
			t.Errorf("err = %v; want ErrNotFound", err)
		}
	})
}
