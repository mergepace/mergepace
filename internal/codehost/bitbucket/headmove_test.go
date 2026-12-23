package bitbucket

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A graph of commits: names are 40-digit hashes made from one letter.
func hx(c byte) string { return strings.Repeat(string(c), 40) }

var (
	cA, cM, cP, cQ, cR, cMB = hx('a'), hx('b'), hx('c'), hx('d'), hx('e'), hx('f')
)

const modPatch = "--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,3 @@\n a\n+b\n c\n"

func fileDiff(idx, header, body string) string {
	return "diff --git " + header + "\nindex " + idx + "\n" + body
}

// moveFake answers a repository's commits, merge bases and diffs.
type moveFake struct {
	parents  map[string][]string
	mbase    map[string]string // "sha..branch" → merge base
	stat     map[string][]map[string]any
	diff     map[string]string
	maxItems int // the most files the client reads (0: its default)
	calls    []string
}

func (m *moveFake) handle(w http.ResponseWriter, r *http.Request) bool {
	p := strings.TrimPrefix(r.URL.Path, readBase)
	if p == r.URL.Path {
		return false
	}
	m.calls = append(m.calls, p)
	seg := strings.TrimPrefix(p, "/")
	kind, arg, _ := strings.Cut(seg, "/")
	switch kind {
	case "commit":
		ps, ok := m.parents[arg]
		if !ok {
			w.WriteHeader(404)
			return true
		}
		var out []map[string]string
		for _, h := range ps {
			out = append(out, map[string]string{"hash": h})
		}
		jsonOut(w, map[string]any{"hash": arg, "parents": out})
	case "merge-base":
		mb, ok := m.mbase[arg]
		if !ok {
			w.WriteHeader(404)
			return true
		}
		jsonOut(w, map[string]string{"hash": mb})
	case "diffstat":
		if r.URL.Query().Get("topic") != "false" {
			w.WriteHeader(400)
			return true
		}
		resp := map[string]any{"values": m.stat[arg]}
		jsonOut(w, resp)
	case "diff":
		if r.URL.Query().Get("topic") != "false" {
			w.WriteHeader(400)
			return true
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, m.diff[arg])
	default:
		return false
	}
	return true
}

func stat(status, old, new string) map[string]any {
	d := diff(old, new)
	d["status"] = status
	return d
}

// cleanMerge: A is approved; M merges P (on main) into A; head M. Both
// heads' own changes are x.go, seen from the merge base MB.
func cleanMerge() *moveFake {
	own := fileDiff("1111..2222 100644", "a/x.go b/x.go", modPatch)
	ownMoved := fileDiff("3333..4444 100644", "a/x.go b/x.go", strings.Replace(modPatch, "-1,2 +1,3", "-5,2 +5,3", 1))
	return &moveFake{
		parents: map[string][]string{cM: {cA, cP}},
		mbase: map[string]string{
			cP + "..main": cP, cA + "..main": cMB, cM + "..main": cP,
		},
		stat: map[string][]map[string]any{
			cA + ".." + cMB: {stat("modified", "x.go", "x.go")},
			cM + ".." + cP:  {stat("modified", "x.go", "x.go")},
		},
		diff: map[string]string{cA + ".." + cMB: own, cM + ".." + cP: ownMoved},
	}
}

func readMove(t *testing.T, m *moveFake, approved, head, base string) (codehost.HeadMove, error) {
	t.Helper()
	f := &fake{extra: m.handle, maxItems: m.maxItems}
	a, id := ctxRepo(t, f)
	return a.ReadHeadMove(context.Background(), id, approved, head, base)
}

func TestReadHeadMoveCleanMerge(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !got.LinksComplete || len(got.Links) != 1 || got.Links[0].SHA != cM || len(got.Links[0].Parents) != 2 {
		t.Errorf("links = %+v complete=%v", got.Links, got.LinksComplete)
	}
	if !got.OnBase[cP] || len(got.OnBase) != 1 {
		t.Errorf("OnBase = %v", got.OnBase)
	}
	if !got.ApprovedDiff.Complete || !got.HeadDiff.Complete {
		t.Fatalf("diffs not complete: %+v %+v", got.ApprovedDiff, got.HeadDiff)
	}
	if got.ApprovedDiff.MergeBase != cMB || got.HeadDiff.MergeBase != cP {
		t.Errorf("merge bases = %q %q", got.ApprovedDiff.MergeBase, got.HeadDiff.MergeBase)
	}
	if id := got.ApprovedDiff.Files["x.go"]; id == "" || id != got.HeadDiff.Files["x.go"] {
		t.Errorf("own diffs differ: %q vs %q", id, got.HeadDiff.Files["x.go"])
	}
}

func TestReadHeadMoveRenameHasBothNames(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	d := fileDiff("1..2 100644", "a/old.go b/new.go", "similarity index 90%\nrename from old.go\nrename to new.go\n--- a/old.go\n+++ b/new.go\n@@ -1 +1 @@\n-a\n+b\n")
	m.stat[cA+".."+cMB] = []map[string]any{stat("renamed", "old.go", "new.go")}
	m.diff[cA+".."+cMB] = d
	m.stat[cM+".."+cP] = []map[string]any{stat("renamed", "old.go", "new.go")}
	m.diff[cM+".."+cP] = d
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	f := got.ApprovedDiff.Files
	if !got.ApprovedDiff.Complete || f["old.go"] == "" || f["old.go"] != f["new.go"] || len(f) != 2 {
		t.Errorf("files = %v complete=%v", f, got.ApprovedDiff.Complete)
	}
	if f["new.go"] != codehost.PatchID("renamed", "old.go", "rename from old.go\nrename to new.go\n@@ -1 +1 @@\n-a\n+b\n") {
		t.Errorf("patch id isn't of the change alone: %v", f)
	}
}

func TestReadHeadMoveStopsEarly(t *testing.T) {
	t.Parallel()
	t.Run("a rebase", func(t *testing.T) {
		m := &moveFake{parents: map[string][]string{cM: {cQ}}}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.LinksComplete || len(got.Links) != 1 || got.OnBase != nil {
			t.Errorf("got %+v, %v", got, err)
		}
		if len(m.calls) != 1 {
			t.Errorf("read more than needed: %v", m.calls)
		}
	})
	t.Run("a merge that doesn't end at the approved commit", func(t *testing.T) {
		m := &moveFake{parents: map[string][]string{cM: {cQ, cP}, cQ: {cR}}}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.LinksComplete || len(got.Links) != 2 || got.OnBase != nil {
			t.Errorf("got %+v, %v", got, err)
		}
	})
	t.Run("a merged-in commit not on the branch", func(t *testing.T) {
		m := cleanMerge()
		m.mbase[cP+"..main"] = cMB
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || !got.LinksComplete || got.OnBase[cP] || len(got.OnBase) != 1 {
			t.Errorf("got %+v, %v", got, err)
		}
		if got.ApprovedDiff.Files != nil || got.HeadDiff.Files != nil {
			t.Errorf("read the diffs after it couldn't carry: %+v", got)
		}
	})
	t.Run("a chain over the most links", func(t *testing.T) {
		m := &moveFake{parents: map[string][]string{}}
		cur := cM
		for i := 0; i < codehost.MaxMoveLinks+5; i++ {
			next := fmt.Sprintf("%040x", i+1)
			m.parents[cur] = []string{next, cP}
			cur = next
		}
		got, err := readMove(t, m, cA, cM, "main")
		if err != nil || got.LinksComplete || len(got.Links) != codehost.MaxMoveLinks || got.OnBase != nil {
			t.Errorf("links=%d complete=%v err=%v", len(got.Links), got.LinksComplete, err)
		}
	})
}

func TestReadHeadMoveUnreadDiffsAreNeverComplete(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]func(m *moveFake){
		"binary": func(m *moveFake) {
			m.diff[cA+".."+cMB] = "diff --git a/x.go b/x.go\nindex 1..2 100644\nBinary files a/x.go and b/x.go differ\n"
		},
		"more files than one page": func(m *moveFake) {
			m.maxItems = 1
			m.stat[cA+".."+cMB] = append(m.stat[cA+".."+cMB], stat("added", "", "y.go"))
			m.diff[cA+".."+cMB] += fileDiff("0..3 100644", "a/y.go b/y.go", "--- /dev/null\n+++ b/y.go\n@@ -0,0 +1 @@\n+y\n")
		},
		"a file the patch lacks": func(m *moveFake) {
			m.stat[cA+".."+cMB] = append(m.stat[cA+".."+cMB], stat("added", "", "y.go"))
		},
		"an unknown status": func(m *moveFake) { m.stat[cA+".."+cMB] = []map[string]any{stat("merge conflict", "x.go", "x.go")} },
		"no files":          func(m *moveFake) { m.stat[cA+".."+cMB] = nil },
	} {
		t.Run(name, func(t *testing.T) {
			m := cleanMerge()
			tc(m)
			got, err := readMove(t, m, cA, cM, "main")
			if err != nil {
				t.Fatal(err)
			}
			if got.ApprovedDiff.Complete {
				t.Errorf("complete: %+v", got.ApprovedDiff)
			}
			if got.HeadDiff.Files != nil {
				t.Errorf("read the head's diff after the approved one was unread")
			}
			for p, id := range got.ApprovedDiff.Files {
				if id != "" && name != "more files than one page" && name != "a file the patch lacks" {
					t.Errorf("%s has a patch id %q", p, id)
				}
			}
		})
	}
}

func TestReadHeadMoveDiffCutShort(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	m.diff[cA+".."+cMB] += strings.Repeat("+x\n", 1<<19)
	got, err := readMove(t, m, cA, cM, "main")
	if err != nil {
		t.Fatal(err)
	}
	if got.ApprovedDiff.Complete || got.ApprovedDiff.Files["x.go"] != "" {
		t.Errorf("a cut-short diff reads as complete or read: %+v", got.ApprovedDiff)
	}
}

func TestReadHeadMoveNeedsFullSHAs(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	for _, c := range []struct{ approved, head, base string }{
		{"abc1234", cM, "main"}, {cA, "abc1234", "main"}, {cA, cM, ""}, {cA, cM, "a..b"}, {cA, cM, "-x"},
	} {
		got, err := readMove(t, m, c.approved, c.head, c.base)
		if err != nil || len(got.Links) != 0 {
			t.Errorf("%+v: got %+v, %v", c, got, err)
		}
	}
	if len(m.calls) != 0 {
		t.Errorf("sent %v", m.calls)
	}
}

func TestReadHeadMoveFailsClosed(t *testing.T) {
	t.Parallel()
	a, _ := setup(t, &fake{})
	if _, err := a.ReadHeadMove(context.Background(), repoUUID, cA, cM, "main"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("unknown repository: %v", err)
	}
	m := cleanMerge()
	delete(m.mbase, cA+"..main")
	if _, err := readMove(t, m, cA, cM, "main"); err == nil {
		t.Error("a merge base that can't be read isn't an error")
	}
	m = cleanMerge()
	m.parents[cM] = []string{cA, "nothash"}
	if _, err := readMove(t, m, cA, cM, "main"); !errors.Is(err, errUnreadable) {
		t.Errorf("a parent that isn't a hash: %v", err)
	}
	m = cleanMerge()
	delete(m.parents, cM)
	if _, err := readMove(t, m, cA, cM, "main"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("unknown commit: %v", err)
	}
}

func TestReadHeadMoveEscapesTheBranch(t *testing.T) {
	t.Parallel()
	m := cleanMerge()
	m.mbase[cP+"..release/1.0"] = cP
	m.mbase[cA+"..release/1.0"] = cMB
	m.mbase[cM+"..release/1.0"] = cP
	var raw []string
	f := &fake{extra: func(w http.ResponseWriter, r *http.Request) bool {
		raw = append(raw, r.URL.EscapedPath())
		return m.handle(w, r)
	}}
	a, id := ctxRepo(t, f)
	if _, err := a.ReadHeadMove(context.Background(), id, cA, cM, "release/1.0"); err != nil {
		t.Fatal(err)
	}
	want := url.PathEscape(cP + "..release/1.0")
	found := false
	for _, p := range raw {
		found = found || strings.HasSuffix(p, "/merge-base/"+want)
	}
	if !found {
		t.Errorf("branch not escaped as one segment: %v", raw)
	}
}
