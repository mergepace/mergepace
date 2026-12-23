package setupcheck

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/repofiles"
)

func TestRepoFilesRowKeepsEachKindAndIsOptional(t *testing.T) {
	t.Parallel()
	rows := Rows(Facts{RepoFilesRead: true, RepoFiles: []repofiles.Result{
		{Kind: "agents", Status: repofiles.Missing, VendorFiles: []string{"TOOL.md"}},
		{Kind: "readme", Status: repofiles.Present},
		{Kind: "security", Status: repofiles.CantCheck, Why: "the list of files couldn't be read"},
	}})
	var got *Row
	for i := range rows {
		if rows[i].Key == KeyRepoFiles {
			got = &rows[i]
		}
	}
	if got == nil || got.State != Optional || got.Files == nil || len(got.Files.Kinds) != 3 {
		t.Fatalf("row %+v: want an optional row with 3 kinds", got)
	}
	want := []RepoFile{
		{Kind: "agents", Status: FileMissing, Vendor: []string{"TOOL.md"}},
		{Kind: "readme", Status: FilePresent},
		{Kind: "security", Status: FileCantCheck, Why: "the list of files couldn't be read"},
	}
	for i, w := range want {
		g := got.Files.Kinds[i]
		if g.Kind != w.Kind || g.Status != w.Status || g.Why != w.Why || len(g.Vendor) != len(w.Vendor) {
			t.Errorf("file %d: %+v, want %+v", i, g, w)
		}
	}
	// Nothing asked for: no row.
	for _, r := range Rows(Facts{}) {
		if r.Key == KeyRepoFiles {
			t.Fatal("a row with no files check")
		}
	}
}

func TestRunnerChecksRepoFilesOncePerCheckAndReadsNothingElse(t *testing.T) {
	t.Parallel()
	h := &fakeHost{repos: []string{"acme/a"}}
	f := goodFake()
	rd := new(RepoFilesReader)
	var rounds []uint64
	r := &Runner{Host: h, RepoFiles: func(ctx context.Context, repo string, round uint64) []repofiles.Result {
		rounds = append(rounds, round)
		in := f.input(round)
		in.Repo = repo
		return rd.RepoFiles(ctx, in)
	}}
	for range 2 {
		if _, err := r.Refresh(context.Background(), "acme/a"); err != nil {
			t.Fatal(err)
		}
	}
	if len(rounds) != 2 || rounds[0] == rounds[1] {
		t.Fatalf("rounds %v: want one call per check, each its own round", rounds)
	}
	// The .gitignore is read once a round, the tree and CI runs from what is kept.
	if f.giReads.Load() != 2 {
		t.Errorf("%d .gitignore reads in 2 checks, want 2", f.giReads.Load())
	}
	rows, _, ok := r.Latest("acme/a")
	if !ok {
		t.Fatal("no rows kept")
	}
	var row *Row
	for i := range rows {
		if rows[i].Key == KeyRepoFiles {
			row = &rows[i]
		}
	}
	if row == nil || row.State != Optional || row.Files == nil || len(row.Files.Kinds) < 10 {
		t.Fatalf("row %+v: want the kept optional row with every kind", row)
	}
	// It never changes whether anything else needs doing.
	var other []Row
	for _, x := range rows {
		if x.Key != KeyRepoFiles {
			other = append(other, x)
		}
	}
	h2 := &fakeHost{repos: []string{"acme/a"}}
	r2 := &Runner{Host: h2}
	for range 2 {
		if _, err := r2.Refresh(context.Background(), "acme/a"); err != nil {
			t.Fatal(err)
		}
	}
	base, _, _ := r2.Latest("acme/a")
	if len(base) != len(other) {
		t.Errorf("%d other rows with the files check, %d without", len(other), len(base))
	}
	if len(h.reads) != len(h2.reads) {
		t.Errorf("host read %d times with the files check, %d without", len(h.reads), len(h2.reads))
	}
}

// #609: only two known facts together say that a repository runs no tests.
func TestNoTestRun(t *testing.T) {
	t.Parallel()
	unseen := Row{Key: KeyTests, State: Problem, Problem: "no_tests"}
	files := func(kind, status string) Row {
		return Row{Key: KeyRepoFiles, State: Optional, Files: &RepoFilesFound{Kinds: []RepoFile{{Kind: kind, Status: status}}}}
	}
	for name, c := range map[string]struct {
		rows []Row
		want bool
	}{
		"both known":         {[]Row{unseen, files("ci_tests", FileMissing)}, true},
		"nothing checked":    {nil, false},
		"only the pulls":     {[]Row{unseen}, false},
		"only the branch":    {[]Row{files("ci_tests", FileMissing)}, false},
		"branch not known":   {[]Row{unseen, files("ci_tests", FileCantCheck)}, false},
		"another file":       {[]Row{unseen, files("readme", FileMissing)}, false},
		"files row is empty": {[]Row{unseen, {Key: KeyRepoFiles}}, false},
	} {
		if got := NoTestRun(c.rows); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
