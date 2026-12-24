package route

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

func TestUnmatched(t *testing.T) {
	files := []string{"Dockerfile", "README.md", "docs", "docs/a.md", "docs/sub", "docs/sub/b.md", "internal", "internal/web", "internal/web/x.go"}
	sort.Strings(files)
	paths := []string{"README.md", "docs/", "docs", "docs/*.md", "docs/**/*.md", "**/*.go", "*.md", "internal/web/**", "internal/*/x.go",
		"readme.md", "docs/*.txt", "internal/tasks/**", "web/**", "cmd/x.go", "internal/w*/y.go"}
	want := []string{"readme.md", "docs/*.txt", "internal/tasks/**", "web/**", "cmd/x.go", "internal/w*/y.go"}
	if got := unmatched(paths, files); !reflect.DeepEqual(got, want) {
		t.Fatalf("unmatched = %v, want %v", got, want)
	}
}

// A braille blank (U+2800) looks like a space but isn't one: PlainText
// refuses it, so a path holding one is refused (#1848), where the rule
// before PlainText let it through.
func TestValidPathRefusesBrailleBlank(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"docs/a⠀.md", "docs/⠀/a.md", "⠀docs/a.md"} {
		if ValidPath(s) {
			t.Errorf("ValidPath(%q) = true, want false", s)
		}
	}
}

// A task whose Paths line can't be read is held, not handed out.
// A planner's audit bullet "- Paths: added x (why)" is a note, not a Paths
// line: it never replaces the real line read before it (#3391).
func TestPathsNoteBulletKeepsRealLine(t *testing.T) {
	t.Parallel()
	real := "Paths: docs/a.md, internal/x/x.go\n"
	for name, body := range map[string]string{
		"added":   real + "\n## Audit\n- Paths: added `docs/guide/reference/command-line.md` (the CLI reference), and more\n",
		"removed": real + "- Paths: removed docs/a.md (not needed)\n",
		"now":     real + "* **Paths:** now also internal/y.go\n",
		"moved":   real + "- Paths: Moved to internal/z.go\n",
	} {
		got, bad := ParsePathsChecked(body)
		if bad != "" || !slices.Equal(got, []string{"docs/a.md", "internal/x/x.go"}) {
			t.Errorf("%s: got %q, %q, want the first line's paths and nothing unread", name, got, bad)
		}
	}
	// A plain later line still replaces, and a bullet naming a path does too.
	for _, body := range []string{real + "Paths: b.go\n", real + "- Paths: b.go\n"} {
		if got, bad := ParsePathsChecked(body); bad != "" || !slices.Equal(got, []string{"b.go"}) {
			t.Errorf("%q: got %q, %q, want b.go", body, got, bad)
		}
	}
	// A plain line starting with a change word is not a note (fail closed).
	if _, bad := ParsePathsChecked(real + "Paths: added docs/b.md\n"); bad == "" {
		t.Error("a plain \"Paths: added …\" line was taken as a note")
	}
	// With no earlier line, the bullet is read as before.
	if _, bad := ParsePathsChecked("- Paths: added docs/b.md\n"); bad == "" {
		t.Error("a note with no Paths line before it was skipped")
	}
}

// OutsidePaths counts the files no Path covers: all inside, some outside,
// no Paths (nothing to compare), and a list cut at the host's cap (at
// least). A head read once is not read again.
func TestOutsidePaths(t *testing.T) {
	t.Parallel()

	long := make([]string, MaxPullFiles)
	for i := range long {
		long[i] = fmt.Sprintf("web/f%d.ts", i)
	}
	long[0] = "other/x.go"
	f := &fake{files: map[int][]string{
		1: {"api/a.go", "api/b.go"},
		2: {"api/a.go", "docs/x.md", "web/y.ts"},
		3: long,
	}}
	r := newRouter(t, f)
	for _, c := range []struct {
		name    string
		pr      int
		paths   []string
		outside int
		total   int
		atLeast bool
		ok      bool
	}{
		{"all inside", 1, []string{"api/**"}, 0, 2, false, true},
		{"some outside", 2, []string{"api/**"}, 2, 3, false, true},
		{"no paths", 2, nil, 0, 0, false, false},
		{"cut list", 3, []string{"web/**"}, 1, MaxPullFiles, true, true},
	} {
		p := github.PullRequest{Number: c.pr}
		p.Head.SHA = "abc"
		out, total, atLeast, ok, err := r.OutsidePaths(context.Background(), "acme/app", p.Neutral(), c.paths)
		if err != nil || out != c.outside || total != c.total || atLeast != c.atLeast || ok != c.ok {
			t.Errorf("%s: %d of %d atLeast=%v ok=%v err=%v", c.name, out, total, atLeast, ok, err)
		}
	}
}

// A rename counts once, by its new name; "at least" needs MaxPullFiles
// entries, not paths.
func TestOutsidePathsEntries(t *testing.T) {
	t.Parallel()

	long := make([]string, MaxPullFiles-1)
	for i := range long {
		long[i] = fmt.Sprintf("web/f%d.ts", i)
	}
	f := &fake{files: map[int][]string{
		1: {"web/new.ts", "docs/old.md"},                           // moved docs/old.md → web/new.ts
		2: {"docs/new.md", "web/old.ts"},                           // moved web/old.ts → docs/new.md
		3: append(slices.Clone(long), "web/last.ts", "web/old.ts"), // a rename in the last entry
	}}
	r := newRouter(t, f)
	r.Src = entryFake{fake: f, entries: map[int][]string{
		1: {"web/new.ts"},
		2: {"docs/new.md"},
		3: append(slices.Clone(long), "web/renamed.ts"),
	}}
	for _, c := range []struct {
		name    string
		pr      int
		outside int
		total   int
		atLeast bool
	}{
		{"rename into the Paths", 1, 0, 1, false},
		{"rename out of the Paths", 2, 1, 1, false},
		{"paths over the cap, entries at it", 3, 0, MaxPullFiles, true},
	} {
		p := github.PullRequest{Number: c.pr}
		p.Head.SHA = "abc"
		out, total, atLeast, ok, err := r.OutsidePaths(context.Background(), "acme/app", p.Neutral(), []string{"web/**"})
		if err != nil || !ok || out != c.outside || total != c.total || atLeast != c.atLeast {
			t.Errorf("%s: %d of %d atLeast=%v ok=%v err=%v", c.name, out, total, atLeast, ok, err)
		}
	}
	// One entry short of the cap, though its paths reach it.
	r2 := newRouter(t, f)
	r2.Src = entryFake{fake: f, entries: map[int][]string{4: long}}
	p := github.PullRequest{Number: 4}
	p.Head.SHA = "abc"
	if _, total, atLeast, _, err := r2.OutsidePaths(context.Background(), "acme/app", p.Neutral(), []string{"web/**"}); err != nil || total != MaxPullFiles-1 || atLeast {
		t.Errorf("under the cap: total %d atLeast=%v err=%v", total, atLeast, err)
	}
}

// Reading the entries of a head first must not hide its files from the
// claims (and the other way round); each list is read once per head.
func TestPullEntriesAndFilesSameHead(t *testing.T) {
	t.Parallel()

	for _, entriesFirst := range []bool{true, false} {
		f := &fake{files: map[int][]string{1: {"web/new.ts", "docs/old.md"}}}
		r := newRouter(t, f)
		var nf, ne atomic.Int32
		r.Src = countEntryFake{fake: f, entries: []string{"web/new.ts"}, files: &nf, listed: &ne}
		p := github.PullRequest{Number: 1}
		p.Head.SHA = "abc"
		ctx := context.Background()
		readFiles := func() {
			got, err := r.pullFiles(ctx, "acme/app", p.Neutral())
			if err != nil || !reflect.DeepEqual(got, []string{"web/new.ts", "docs/old.md"}) {
				t.Fatalf("entriesFirst=%v: files %v, %v", entriesFirst, got, err)
			}
		}
		readEntries := func() {
			if _, total, _, _, err := r.OutsidePaths(ctx, "acme/app", p.Neutral(), []string{"web/**"}); err != nil || total != 1 {
				t.Fatalf("entriesFirst=%v: total %d, %v", entriesFirst, total, err)
			}
		}
		if entriesFirst {
			readEntries()
			readFiles()
		} else {
			readFiles()
			readEntries()
		}
		readFiles()
		readEntries()
		if nf.Load() != 1 || ne.Load() != 1 {
			t.Errorf("entriesFirst=%v: host read files %d, entries %d times, want 1 each", entriesFirst, nf.Load(), ne.Load())
		}
	}
}

// AddFiles adds free files to the caller's own claim without asking, and
// refuses, path by path, what clashes (another claim, another open pull
// request) and what only a person may allow (risky, agent-rules and CI
// files). The added files survive a restart and the next claim by another
// agent routes around them (#2749).
func TestAddFiles(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "leases.json")
	s, err := lease.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := newRouter(t, baseFake())
	r.Leases = s
	one := WithHolder(context.Background(), "account:1")
	two := WithHolder(context.Background(), "account:2")
	mine, _ := r.Claim(one, "acme/app", "octo/b1", "#20", []string{"web/src/app.css"})
	theirs, _ := r.Claim(two, "acme/app", "octo/b2", "#21", []string{"docs/a.md"})
	if mine.Status != Assigned || theirs.Status != Assigned {
		t.Fatalf("claims: %+v %+v, want both assigned", mine, theirs)
	}
	res, err := r.AddFiles(one, mine.Lease.ID, []string{
		"web/src/app.css",                 // already held
		"web/src/app_test.css",            // free
		"docs/a.md",                       // octo/b2's claim
		"backend/api/users.go",            // open pull request #7
		"internal/store/migrations/1.sql", // risky
		"AGENTS.md",                       // agent rules
		".github/workflows/ci.yml",        // CI
		"web/lib/x.css",                   // free
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Conflict {
		t.Errorf("status %q, want conflict", res.Status)
	}
	if want := []string{"web/src/app_test.css", "web/lib/x.css"}; !slices.Equal(res.Added, want) {
		t.Errorf("added %v, want %v", res.Added, want)
	}
	if want := []string{"web/src/app.css", "web/src/app_test.css", "web/lib/x.css"}; !slices.Equal(res.Paths, want) {
		t.Errorf("paths %v, want %v", res.Paths, want)
	}
	if len(res.Conflicts) != 2 || res.Conflicts[0].With != "octo/b2 on #21" || res.Conflicts[1].Blockers[0] != "#7" {
		t.Errorf("conflicts %+v, want octo/b2's claim and #7", res.Conflicts)
	}
	if want := []string{"internal/store/migrations/1.sql", "AGENTS.md", ".github/workflows/ci.yml"}; !slices.Equal(res.NeedsQuestion, want) {
		t.Errorf("needs question %v, want %v", res.NeedsQuestion, want)
	}
	for _, w := range []string{"Added to your claim: web/src/app_test.css, web/lib/x.css", "octo/b2 on #21", "Ask on the task"} {
		if !strings.Contains(res.Reason, w) {
			t.Errorf("reason %q doesn't say %q", res.Reason, w)
		}
	}
	// Only risky files left: needs_question, nothing added. A glob that
	// could reach one counts too.
	if res, err := r.AddFiles(one, mine.Lease.ID, []string{"go.mod", "web/lib/*.css"}); err != nil || res.Status != FilesNeedQuestion || len(res.Added) != 0 {
		t.Errorf("risky only: %+v %v, want needs_question", res, err)
	}
	// Free files only: added.
	if res, err := r.AddFiles(one, mine.Lease.ID, []string{"web/src/b.css"}); err != nil || res.Status != FilesAdded {
		t.Errorf("free only: %+v %v, want added", res, err)
	}
	// Someone else's claim looks missing.
	if _, err := r.AddFiles(two, mine.Lease.ID, []string{"web/x.css"}); !errors.Is(err, lease.ErrNotFound) {
		t.Errorf("another holder: %v, want lease.ErrNotFound", err)
	}
	// Too many paths: nothing added.
	many := make([]string, MaxClaimFiles)
	for i := range many {
		many[i] = fmt.Sprintf("lots/%d.go", i)
	}
	if _, err := r.AddFiles(one, mine.Lease.ID, many); !errors.Is(err, ErrTooManyFiles) {
		t.Errorf("too many: %v, want ErrTooManyFiles", err)
	}
	// After a restart, another agent's claim routes around the added files.
	s2, err := lease.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r2 := newRouter(t, baseFake())
	r2.Leases = s2
	for _, p := range []string{"web/src/app_test.css", "web/lib/x.css"} {
		res, err := r2.Claim(two, "acme/app", "octo/b2", "#22", []string{p})
		if err != nil || res.Status != Conflict || res.Skipped[0].With != "octo/b1 on #20" {
			t.Errorf("claim on %s after a restart: %+v %v, want a conflict with octo/b1", p, res, err)
		}
	}
}

// A risky file the task's own Paths line allows is added with no question
// (#5115): the #5015 case, a fixer's claim that holds only the pull
// request's files adding the migration the task's Paths line names with a
// glob. A risky file the line doesn't allow, a glob, agent rules and CI
// still need a person, whatever the line says; and a claim whose task
// isn't in the task list (a branch name) gets nothing on the line's word.
func TestAddFilesRiskyAllowedByPathsLine(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = append(f.issues, github.Issue{Number: 40, Title: "Split proposals",
		Body: "Paths: internal/web/proposals.go, internal/store/migrations/*_proposals_*split*.sql, AGENTS.md, .github/workflows/ci.yml"})
	r := newRouter(t, f)
	ctx := WithHolder(context.Background(), "account:1")
	fixer, err := r.Claim(ctx, "acme/app", "octo/fixer", "#40", []string{"internal/web/proposals.go"})
	if err != nil || fixer.Status != Assigned {
		t.Fatalf("claim: %+v %v, want assigned", fixer, err)
	}
	res, err := r.AddFiles(ctx, fixer.Lease.ID, []string{
		"internal/store/migrations/0151_proposals_split.sql", // the line's glob allows it
		"internal/store/migrations/0152_other.sql",           // risky, not on the line
		"internal/store/migrations/*_proposals_*.sql",        // a glob: only an exact entry counts
		"AGENTS.md",                // agent rules, even on the line
		".github/workflows/ci.yml", // CI, even on the line
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"internal/store/migrations/0151_proposals_split.sql"}; !slices.Equal(res.Added, want) || !slices.Equal(res.AllowedByPaths, want) {
		t.Errorf("added %v, allowed by paths %v, want %v", res.Added, res.AllowedByPaths, want)
	}
	if want := []string{"internal/store/migrations/0152_other.sql", "internal/store/migrations/*_proposals_*.sql", "AGENTS.md", ".github/workflows/ci.yml"}; !slices.Equal(res.NeedsQuestion, want) {
		t.Errorf("needs question %v, want %v", res.NeedsQuestion, want)
	}
	if res.Status != FilesNeedQuestion {
		t.Errorf("status %q, want needs_question", res.Status)
	}
	for _, w := range []string{"internal/store/migrations/0151_proposals_split.sql: allowed by #40's Paths line.",
		"Ask a person to add them to the task's Paths line", "a Paths line doesn't allow them"} {
		if !strings.Contains(res.Reason, w) {
			t.Errorf("reason %q doesn't say %q", res.Reason, w)
		}
	}
	// The exact entry, glob and all, is allowed as written.
	if res, err := r.AddFiles(ctx, fixer.Lease.ID, []string{"internal/store/migrations/*_proposals_*split*.sql"}); err != nil || res.Status != FilesAdded {
		t.Errorf("the line's own entry: %+v %v, want added", res, err)
	}

	// A claim on a branch name (no task in the list) gets no risky file.
	branch, err := r.Claim(ctx, "acme/app", "octo/fixer2", "fix/40-split", []string{"internal/web/other.go"})
	if err != nil || branch.Status != Assigned {
		t.Fatalf("branch claim: %+v %v, want assigned", branch, err)
	}
	if res, err := r.AddFiles(ctx, branch.Lease.ID, []string{"internal/store/migrations/0153_proposals_split.sql"}); err != nil || res.Status != FilesNeedQuestion || len(res.Added) != 0 {
		t.Errorf("branch claim: %+v %v, want needs_question", res, err)
	}
}

// A Paths line edited after the claim was made counts (#5115): the task
// list is read again after the issue's webhook, not the claim's copy.
func TestAddFilesRiskyPathsLineEditedAfterClaim(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = append(f.issues, github.Issue{Number: 41, Title: "Split proposals", Body: "Paths: internal/web/proposals.go"})
	r := newRouter(t, f)
	ctx := WithHolder(context.Background(), "account:1")
	c, err := r.Claim(ctx, "acme/app", "octo/fixer", "#41", []string{"internal/web/proposals.go"})
	if err != nil || c.Status != Assigned {
		t.Fatalf("claim: %+v %v, want assigned", c, err)
	}
	mig := "internal/store/migrations/0151_proposals_split.sql"
	if res, err := r.AddFiles(ctx, c.Lease.ID, []string{mig}); err != nil || res.Status != FilesNeedQuestion {
		t.Fatalf("before the edit: %+v %v, want needs_question", res, err)
	}
	f.mu.Lock()
	f.issues[len(f.issues)-1].Body = "Paths: internal/web/proposals.go, internal/store/migrations/*_proposals_*split*.sql"
	f.mu.Unlock()
	r.Invalidate("acme/app") // the issue's edited webhook
	res, err := r.AddFiles(ctx, c.Lease.ID, []string{mig})
	if err != nil || res.Status != FilesAdded || !slices.Equal(res.AllowedByPaths, []string{mig}) {
		t.Errorf("after the edit: %+v %v, want added, allowed by the Paths line", res, err)
	}
}

// #723: a claimed task without the label (one claimed by hand) takes its
// title from the open pull request of the repository's own that closes it,
// with no extra read; a fork's pull request names nothing, and a task no
// pull request closes has no title, so its card shows its number.
func TestQueueTitlesClaimedTaskWithoutLabel(t *testing.T) {
	t.Parallel()
	f := baseFake()
	own := samePull(40, "fix/46-login", "octo", 46)
	own.Title = "fix: the login page loads again"
	later := samePull(41, "fix/46-login-2", "octo", 46)
	later.Title = "a later one"
	fork := github.PullRequest{Number: 39, Title: "Pick me", Closes: []int{46, 47}} // no head repository: a fork's
	f.open = append(f.open, later, fork, own)
	r := newRouter(t, f)
	ctx := context.Background()
	for _, task := range []string{"#46", "#47", "#48"} {
		if _, err := r.Leases.Grant("acme/app", "person-"+task, task, []string{"docs/" + task[1:] + ".md"}, time.Hour, now); err != nil {
			t.Fatal(err)
		}
	}
	listed := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.pulls }
	reads := listed()
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got := q.Titles["#46"]; got != "fix: the login page loads again" {
		t.Errorf("#46's title = %q; want the lowest-numbered own pull request's that closes it", got)
	}
	if got, ok := q.Titles["#47"]; ok {
		t.Errorf("#47's title = %q; want none: only a fork's pull request names it", got)
	}
	if got, ok := q.Titles["#48"]; ok {
		t.Errorf("#48's title = %q; want none: no pull request closes it", got)
	}
	if q.Titles["#10"] != "Edit the API" {
		t.Errorf("a labelled task's title = %q; want its own", q.Titles["#10"])
	}
	if n := listed() - reads; n > 1 {
		t.Errorf("Queue listed the open pull requests %d times; want at most the one read it always makes", n)
	}
}

func TestClaimedTitlesKeepsTheTasksOwn(t *testing.T) {
	t.Parallel()
	titles := map[string]string{"#12": "Docs"}
	active := []lease.Lease{{Task: "#12"}, {Task: "#13"}}
	open := []codehost.Change{{Number: 5, Title: "Another title", Closes: []int{12}}, {Number: 6, Title: "  ", Closes: []int{13}}}
	claimedTitles(titles, active, open)
	if titles["#12"] != "Docs" {
		t.Errorf("#12 = %q; want its own title kept", titles["#12"])
	}
	if _, ok := titles["#13"]; ok {
		t.Errorf("#13 = %q; want none from a blank title", titles["#13"])
	}
}
