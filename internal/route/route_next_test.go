package route

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// An "After:" wait goes through Next's pick as data: Kind SkipAfter and one
// Blocker per open task it waits for (a closed one isn't a blocker), the
// fields the stats' task_held events are made from.
func TestNextAfterSkipKindAndBlockers(t *testing.T) {
	sf := &stateFake{fake: orderFake("After: #31, #32, #33"), states: map[int]string{31: "open", 32: "closed", 33: "open"}}
	r := newRouter(t, sf.fake)
	r.Src = sf
	res := next(t, r, "builder-1")
	if res.Task == nil || res.Task.Ref != "#21" {
		t.Fatalf("got %+v, want #21", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#20" {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	if k := res.Skipped[0]; k.Kind != SkipAfter || !reflect.DeepEqual(k.Blockers, []string{"#31", "#33"}) {
		t.Fatalf("skip kind %q blockers %v (with %q), want after, [#31 #33]", k.Kind, k.Blockers, k.With)
	}
}

func TestNextSkipsTasksThatClash(t *testing.T) {
	r := newRouter(t, baseFake())
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "#11" {
		t.Fatalf("got %s %+v, want #11", res.Status, res.Task)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#10" || res.Skipped[0].With != "PR #7" {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
	if k := res.Skipped[0]; k.Kind != SkipFiles || len(k.Blockers) != 1 || k.Blockers[0] != "#7" {
		t.Fatalf("skip kind %q blockers %v, want files, [#7]", k.Kind, k.Blockers)
	}
	if want := []string{"web/src/settings/**", "web/src/i18n/en.ts"}; !reflect.DeepEqual(res.Task.Paths, want) {
		t.Fatalf("paths = %v, want %v", res.Task.Paths, want)
	}

	// The second agent can't take #11 (leased) and #10 clashes, so it gets #12.
	res2, _ := r.Next(context.Background(), "acme/app", "builder-2")
	if res2.Status != Assigned || res2.Task.Ref != "#12" {
		t.Fatalf("second agent got %s %+v, want #12", res2.Status, res2.Task)
	}

	// Asking again returns the same task (renewed), not a new one.
	again, _ := r.Next(context.Background(), "acme/app", "builder-1")
	if again.Task.Ref != "#11" || again.Lease.ID != res.Lease.ID {
		t.Fatalf("repeat ask gave %+v", again.Task)
	}
}

func TestNextWaitsWhenEverythingClashes(t *testing.T) {
	f := baseFake()
	f.issues = f.issues[:1] // only the API task, which clashes with PR #7
	r := newRouter(t, f)
	res, _ := r.Next(context.Background(), "acme/app", "builder-1")
	if res.Status != Wait || len(res.Skipped) != 1 {
		t.Fatalf("got %+v, want wait with one skip", res)
	}
}

func TestNextWaitsWhenMergesAreSlow(t *testing.T) {
	f := baseFake()
	f.recent = []github.PullRequest{merged(9), merged(10), merged(12)}
	r := newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	// One agent already working.
	if _, err := r.Leases.Grant("acme/app", "builder-1", "#99", []string{"x/**"}, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	res, _ := r.Next(context.Background(), "acme/app", "builder-2")
	if res.Status != Wait || res.Pace == nil {
		t.Fatalf("got %+v, want a pace wait", res)
	}
}

func TestParsePaths(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"Paths: a.go, b/**":                                                {"a.go", "b/**"},
		"Paths: docs/x/<PR number>-name.md, a.go":                          {"docs/x/*-name.md", "a.go"},
		"Paths:\n- docs/<a b c>/<n o>.md (new)":                            {"docs/*/*.md"},
		"**Files:** `api/x.yaml` ./web/y.ts":                               {"api/x.yaml", "web/y.ts"},
		"paths:\n- one.go\n* two/\n\n- not/this":                           {"one.go", "two/"},
		"Paths: api/x.go (add the endpoint), web/y.ts":                     {"api/x.go", "web/y.ts"},
		"Paths: a/b.go, c/d.go (planner, 2026-11-11 22:45 UTC: x, a note)": {"a/b.go", "c/d.go"},
		"Paths: internal/orglimits/** (new)":                               {"internal/orglimits/**"},
		"Paths: a.go, (note, b.go)":                                        {"a.go"},
		"Files: none yet":                                                  nil,
		"Paths: `api/x.go` — new handler":                                  {"api/x.go"},
		"Paths: ../etc/passwd, /abs/x":                                     nil,
		"- Paths: c.go":                                                    {"c.go"},
		"nothing":                                                          nil,
		"Paths: a.go\r\nFiles: a.go b.go":                                  {"a.go", "b.go"},
		"Paths: old/a.go, old/b.go\n\nScope changed.\nPaths: new/c.go":     {"new/c.go"},
		"Paths:\n- old.go\n\nLater:\nPaths:\n- new.go\n- two.go":           {"new.go", "two.go"},
		"Paths: a.go\nFiles: none yet":                                     {"a.go"},
		"Paths: Makefile, Dockerfile":                                      {"Makefile", "Dockerfile"},
		"Paths: docs":                                                      {"docs"},
		"Paths:\n- go.mod\n- LICENSE\n- cmd/x/main.go (entry)":             {"go.mod", "LICENSE", "cmd/x/main.go"},
		"Paths: N/A":                                             nil,
		"Paths: TBD":                                             nil,
		"Paths:\n- [ ] api/x.go\n- [x] web/y.ts":                 {"api/x.go", "web/y.ts"},
		"Paths:\n+ [X] docs\n* [x] .github/\n- [ ]":              {"docs", ".github/"},
		"Paths: see below\n- docs\n- Makefile":                   {"docs", "Makefile"},
		"Files: listed below:\n- [ ] Makefile":                   {"Makefile"},
		"Paths: see the list below\n- web/src/":                  {"web/src/"},
		"Paths: below.go":                                        {"below.go"},
		"Files: none\n- step one":                                nil,
		"Paths: docs below":                                      {"docs"},
		"Paths: see below\n\nnot a list":                         {"see"},
		"Paths: below\n- a.go":                                   {"a.go"},
		"Paths: as below\n- a.go":                                {"a.go"},
		"Paths: the files below\n- a.go":                         {"a.go"},
		"Files: files below:\n- a.go":                            {"a.go"},
		"Paths: everything below\n- a.go":                        {"a.go"},
		"Paths: in the bullets below\n- a.go":                    {"a.go"},
		"Paths:\n- [x].tsx\n- [x]/page.tsx\n- [ ] ./b.go":        {"[x].tsx", "[x]/page.tsx", "b.go"},
		"Paths:\n- [ ]api/x.go\n- [x]web/y.ts":                   {"api/x.go", "web/y.ts"},
		"Paths:\n- a.go\n-\n- b.go":                              {"a.go", "b.go"},
		"Paths:\n- a.go\n---\n- b.go":                            {"a.go"},
		"Paths: see the files listed further down below\n- x.go": {"x.go"},
		"Paths: see below\n\n- a.go":                             {"a.go"},
		"Paths: listed below:\n\n- a.go":                         {"a.go"},
		"Paths:\n\n- a.go":                                       {"a.go"},
		"Paths:\n  \n\n- a.go\n- b.go\n\n- not/this":             {"a.go", "b.go"},
		"Paths: a.go\n\n- not/this":                              {"a.go"},
	}
	for body, want := range cases {
		if got := ParsePaths(body); !reflect.DeepEqual(got, want) {
			t.Errorf("ParsePaths(%q) = %v, want %v", body, got, want)
		}
	}
	many := "Paths: a/b.go"
	for i := 0; i < 200; i++ {
		many += fmt.Sprintf(", p%d/x.go", i)
	}
	if n := len(ParsePaths(many)); n != MaxPaths {
		t.Errorf("got %d paths, want the cap %d", n, MaxPaths)
	}
	if got := ParsePaths("Paths: " + strings.Repeat("a", MaxPathLength+1) + ".go"); got != nil {
		t.Errorf("an over-long path was kept: %d chars", len(got[0]))
	}
}

// Many agents asking at once must not get the same task or overshoot the pace.
func TestNextIsAtomicUnderLoad(t *testing.T) {
	f := baseFake()
	f.open = nil
	f.issues = []github.Issue{
		{Number: 1, Title: "a", Body: "Paths: a/**"},
		{Number: 2, Title: "b", Body: "Paths: b/**"},
	}
	r := newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	r.Config.Pace.MaxAgents = 1
	var wg sync.WaitGroup
	results := make([]Result, 5)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := r.Next(context.Background(), "acme/app", fmt.Sprintf("agent-%d", i))
			if err != nil {
				t.Error(err)
			}
			results[i] = res
		}(i)
	}
	wg.Wait()
	assigned := map[string]int{}
	for _, res := range results {
		if res.Status == Assigned {
			assigned[res.Task.Ref]++
		}
	}
	total := 0
	for ref, n := range assigned {
		if n > 1 {
			t.Errorf("task %s given to %d agents", ref, n)
		}
		total += n
	}
	if total > 1 {
		t.Errorf("%d agents started with max_agents 1", total)
	}
	if got := len(r.Leases.Active("acme/app", now)); got > 1 {
		t.Errorf("%d leases, want at most 1", got)
	}
}

func TestQueueShowsWhatComesNext(t *testing.T) {
	f := baseFake()
	r := newRouter(t, f)
	ctx := context.Background()
	r.Next(ctx, "acme/app", "builder-1") // takes #11
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Tasks) != 2 || q.Tasks[0].Ref != "#10" || q.Tasks[0].WaitsFor != "PR #7" || q.Tasks[1].Ref != "#12" || q.Tasks[1].WaitsFor != "" {
		t.Fatalf("queue: %+v", q.Tasks)
	}
	if q.Ready != 1 || q.Titles["#11"] != "New settings screen" {
		t.Fatalf("ready %d, titles %v", q.Ready, q.Titles)
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 1 {
		t.Fatalf("Queue changed claims: %d", n)
	}
	// Issues are read once a minute however often the page asks; a webhook
	// (Invalidate) reads them again.
	r.Queue(ctx, "acme/app")
	r.Queue(ctx, "acme/app")
	if f.issueReads != 1 {
		t.Fatalf("issues read %d times, want 1", f.issueReads)
	}
	r.Invalidate("ACME/app")
	r.Queue(ctx, "acme/app")
	if f.issueReads != 2 {
		t.Fatalf("issues read %d times after invalidate, want 2", f.issueReads)
	}
	// Handing out a task from the cached list reads it once more, to be
	// sure the task still carries the label.
	r.Next(ctx, "acme/app", "builder-2")
	if f.issueReads != 3 {
		t.Fatalf("issues read %d times after a grant, want 3", f.issueReads)
	}
}

func TestNextSkipsTaskWhoseLabelWasRemoved(t *testing.T) {
	f := baseFake()
	r := newRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app") // the list (#10, #11, #12) is now cached
	// The owner takes the label off #11; no webhook arrives.
	f.issues = without(f.issues, 11)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "#12" {
		t.Fatalf("got %s %+v, want #12 (#11 lost its label, #10 clashes)", res.Status, res.Task)
	}
	if f.issueReads != 2 {
		t.Fatalf("issues read %d times, want 2 (cached list, then one check)", f.issueReads)
	}
	// The check refreshed the cache: the next agent isn't offered #11 either.
	res2, _ := r.Next(ctx, "acme/app", "builder-2")
	if res2.Status == Assigned {
		t.Fatalf("second agent got %+v, want nothing", res2.Task)
	}
	if f.issueReads != 2 {
		t.Fatalf("issues read %d times, want 2 (the check's read is reused)", f.issueReads)
	}
}

func TestNextChecksLabelOncePerCall(t *testing.T) {
	f := baseFake()
	f.open = nil
	r := newRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app")
	f.issues = nil // every label removed
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Empty || !strings.Contains(res.Reason, "agent-ready") {
		t.Fatalf("got %s %q, want empty naming the label", res.Status, res.Reason)
	}
	if f.issueReads != 2 {
		t.Fatalf("issues read %d times, want 2 (one check for three candidates)", f.issueReads)
	}
}

func TestNextCheckFailsWhenHostDown(t *testing.T) {
	f := baseFake()
	r := newRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app")
	broken := &failingIssues{fake: f}
	r.Src = broken
	if _, err := r.Next(ctx, "acme/app", "builder-1"); err == nil {
		t.Fatal("granted a task without checking its label")
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 0 {
		t.Fatalf("%d claims granted", n)
	}
}

func TestTaskListAgeIsCapped(t *testing.T) {
	f := baseFake()
	clock := now
	r := newRouter(t, f)
	r.Now = func() time.Time { return clock }
	r.CacheFor = 10 * time.Minute // longer than a task list may live
	ctx := context.Background()
	r.Queue(ctx, "acme/app")
	clock = clock.Add(59 * time.Second)
	r.Queue(ctx, "acme/app")
	if f.issueReads != 1 {
		t.Fatalf("issues read %d times within a minute, want 1", f.issueReads)
	}
	clock = clock.Add(2 * time.Second)
	r.Queue(ctx, "acme/app")
	if f.issueReads != 2 {
		t.Fatalf("issues read %d times after a minute, want 2", f.issueReads)
	}
}

// ReadySince is when the oldest task that is free now was written, so what
// stands still counts from then: a task that waits says nothing, and one
// written nobody knows when leaves it unknown.
func TestQueueSaysSinceWhenTasksAreReady(t *testing.T) {
	f := baseFake()
	at := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	f.issues[0].CreatedAt = at(100) // #10 waits for pull request #7
	f.issues[1].CreatedAt = at(30)
	f.issues[2].CreatedAt = at(5)
	r := newRouter(t, f)
	ctx := context.Background()
	since := func(want time.Time) {
		t.Helper()
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if !q.ReadySince.Equal(want) {
			t.Fatalf("%d ready since %v, want since %v: %+v", q.Ready, q.ReadySince, want, q.Tasks)
		}
	}
	since(at(30))
	r.Next(ctx, "acme/app", "builder-1") // takes #11
	since(at(5))
	r.Next(ctx, "acme/app", "builder-2") // takes #12: none is ready
	since(time.Time{})

	f = baseFake()
	f.issues[1].CreatedAt = at(30) // and #12 nobody knows when
	r = newRouter(t, f)
	since(time.Time{})
}

func TestQueueCountsPastTheList(t *testing.T) {
	f := baseFake()
	f.open = nil
	f.issues = nil
	for i := 1; i <= MaxQueue+5; i++ {
		f.issues = append(f.issues, github.Issue{Number: i, Title: "t"})
	}
	q, _ := newRouter(t, f).Queue(context.Background(), "acme/app")
	if len(q.Tasks) != MaxQueue || q.Ready != MaxQueue+5 {
		t.Fatalf("listed %d, ready %d", len(q.Tasks), q.Ready)
	}
}

// FreeTiers counts every free task by tier, past MaxQueue; busy and
// waiting tasks and the fix-main task are left out.
func TestQueueCountsFreeTasksByTier(t *testing.T) {
	f := baseFake() // #7 holds api/**, so #10 is busy
	f.issues = []github.Issue{{Number: 10, Title: "busy", Body: "Paths: api/openapi.yaml"}}
	for i := 0; i < MaxQueue+2; i++ {
		f.issues = append(f.issues, github.Issue{Number: 100 + i, Title: "standard"})
	}
	strong, light := config.Default().Tasks.StrongLabel, config.Default().Tasks.LightLabel
	for i := 0; i < 3; i++ {
		f.issues = append(f.issues, github.Issue{Number: 200 + i, Title: "strong", Labels: []github.Label{{Name: strong}}})
	}
	f.issues = append(f.issues,
		github.Issue{Number: 300, Title: "light", Labels: []github.Label{{Name: light}}},
		github.Issue{Number: 301, Title: "waits", Body: "After: #10"})
	f.runs = redRunsWithIDs() // main is red: the fix-main task is listed but not counted
	q, err := newRouter(t, f).Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{TierStandard: MaxQueue + 2, "strong": 3, "light": 1}
	if !reflect.DeepEqual(q.FreeTiers, want) {
		t.Fatalf("FreeTiers = %v, want %v", q.FreeTiers, want)
	}
}

// Asking again for a held task gives its title and link too (from the last
// task list read), not only its number.
func TestNextAgainKeepsTheTitle(t *testing.T) {
	f := baseFake()
	f.issues[1].HTMLURL = "https://github.com/acme/app/issues/11"
	r := newRouter(t, f)
	first, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || first.Task == nil || first.Task.Ref != "#11" {
		t.Fatalf("first: %+v %v", first, err)
	}
	again, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if again.Task.Title != "New settings screen" || again.Task.URL != "https://github.com/acme/app/issues/11" || again.Task.Number != 11 {
		t.Fatalf("repeat ask gave %+v, want the title and link", again.Task)
	}
	if want := []string{"web/src/settings/**", "web/src/i18n/en.ts"}; !reflect.DeepEqual(again.Task.Paths, want) {
		t.Fatalf("paths = %v, want %v", again.Task.Paths, want)
	}
}

func TestNextSaysWhichPathsMatchNoFile(t *testing.T) {
	r, l := listedRouter(t, baseFake(), "web", "web/src", "web/src/settings", "web/src/settings/page.tsx")
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != "#11" || res.Lease == nil {
		t.Fatalf("the task wasn't handed out: %+v", res)
	}
	if !strings.HasSuffix(res.Reason, " "+unmatchedWords) {
		t.Fatalf("reason = %q", res.Reason)
	}
	if !reflect.DeepEqual(res.Unmatched, []string{"web/src/i18n/en.ts"}) {
		t.Fatalf("unmatched = %v", res.Unmatched)
	}
	if l.headFor != "main" || l.treeAtSHA != "c1" {
		t.Fatalf("read branch %q at %q, want main at c1", l.headFor, l.treeAtSHA)
	}
}

func TestNextSaysNothingWhenEveryPathMatches(t *testing.T) {
	r, _ := listedRouter(t, baseFake(), "web/src/i18n/en.ts", "web/src/settings/page.tsx")
	res, _ := r.Next(context.Background(), "acme/app", "builder-1")
	if res.Status != Assigned || res.Reason != "This task's files are free." || res.Unmatched != nil {
		t.Fatalf("got %+v", res)
	}
}

func TestNextNoPathsLineSaidOnce(t *testing.T) {
	f := baseFake()
	f.issues = []github.Issue{{Number: 12, Title: "Docs", Body: "no paths here"}}
	r, l := listedRouter(t, f, "README.md")
	res, _ := r.Next(context.Background(), "acme/app", "builder-1")
	if res.Status != Assigned || strings.Count(res.Reason, noPathsLine) != 1 || !strings.HasPrefix(res.Reason, noPathsLine) {
		t.Fatalf("reason = %q", res.Reason)
	}
	if l.heads != 0 {
		t.Fatalf("read the file list %d times for a task with no paths", l.heads)
	}
}

// When the list was cut short or can't be read, nothing is warned about,
// and the task still goes out.
func TestNextWarnsAboutNothingWithoutAWholeList(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*listing)
	}{
		{"cut short", func(l *listing) { l.cut = true }},
		{"head unreadable", func(l *listing) { l.headErr = errors.New("host down") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, l := listedRouter(t, baseFake(), "web/src/settings/page.tsx")
			tc.set(l)
			res, err := r.Next(context.Background(), "acme/app", "builder-1")
			if err != nil || res.Status != Assigned || res.Reason != "This task's files are free." {
				t.Fatalf("got %+v, %v", res, err)
			}
		})
	}
}

func TestQueueMarksPathsThatNeedALook(t *testing.T) {
	f := baseFake()
	f.issues = append(f.issues, github.Issue{Number: 13, Title: "Typo", Body: "Paths: internal/tasks/**"})
	r, _ := listedRouter(t, f, "api/openapi.yaml", "backend/api/users.go", "web/src/i18n/en.ts", "web/src/settings/page.tsx")
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, t := range q.Tasks {
		got[t.Ref] = t.PathsNeedLook
	}
	if want := map[string]bool{"#10": false, "#11": false, "#12": true, "#13": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("paths need a look: %v, want %v", got, want)
	}
}

// Every assignment reads its task once more, even from a fresh list; a wait
// reads nothing.
func TestNextReadsTheTaskOncePerAssignment(t *testing.T) {
	f := baseFake()
	r, c := checkingRouter(t, f)
	ctx := context.Background()
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#11" {
		t.Fatalf("got %+v, %v; want #11", res, err)
	}
	if got := c.checked(); !reflect.DeepEqual(got, []int{11}) {
		t.Fatalf("checked %v, want [11]", got)
	}
	if f.issueReads != 1 {
		t.Fatalf("task list read %d times, want 1", f.issueReads)
	}
	f.issues = f.issues[:2] // #10 clashes with PR #7, #11 is taken: nothing to give
	r.Invalidate("acme/app")
	res, err = r.Next(ctx, "acme/app", "builder-2")
	if err != nil || res.Status == Assigned {
		t.Fatalf("got %+v, %v; want no task", res, err)
	}
	if got := c.checked(); len(got) != 1 {
		t.Fatalf("checked %v without handing anything out", got)
	}
}

// The label comes off after the list was cached, and no webhook arrives:
// the task isn't handed out, the next one is, and the cached list is
// dropped.
func TestNextCheckSkipsTaskWhoseLabelWasRemoved(t *testing.T) {
	f := baseFake()
	r, c := checkingRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app") // #10, #11, #12 cached
	f.issues = without(f.issues, 11)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("got %+v, %v; want #12 (#11 lost its label, #10 clashes)", res, err)
	}
	if got := c.checked(); !reflect.DeepEqual(got, []int{11, 12}) {
		t.Fatalf("checked %v, want [11 12]", got)
	}
	if f.issueReads != 1 {
		t.Fatalf("task list read %d times, want 1 (only the cached one)", f.issueReads)
	}
	r.mu.Lock()
	_, cached := r.tasks["acme/app"]
	r.mu.Unlock()
	if cached {
		t.Fatal("the cached task list was kept")
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-2"); res.Task != nil && res.Task.Ref == "#11" {
		t.Fatal("the next agent was given #11")
	}
}

// An issue closed after the list was cached isn't handed out.
func TestNextCheckSkipsClosedTask(t *testing.T) {
	f := baseFake()
	r, c := checkingRouter(t, f)
	ctx := context.Background()
	r.Queue(ctx, "acme/app")
	c.closed[11] = true
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Task == nil || res.Task.Ref != "#12" {
		t.Fatalf("got %+v, %v; want #12 (#11 was closed)", res, err)
	}
}

// When the task can't be read again, the answer is to wait: no claim.
func TestNextCheckFailsToWait(t *testing.T) {
	f := baseFake()
	r, c := checkingRouter(t, f)
	c.fail = true
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || !strings.Contains(res.Reason, "#11") || !strings.Contains(res.Reason, "Try again") {
		t.Fatalf("got %s %q, want a wait naming #11", res.Status, res.Reason)
	}
	if n := len(r.Leases.Active("acme/app", now)); n != 0 {
		t.Fatalf("%d claims granted", n)
	}
}

// Tasks that keep turning out to be taken away stop after a few reads.
func TestNextCheckIsBounded(t *testing.T) {
	f := baseFake()
	f.open = nil
	f.issues = append(f.issues, github.Issue{Number: 13}, github.Issue{Number: 14})
	r, c := checkingRouter(t, f)
	for n := 10; n <= 14; n++ {
		c.closed[n] = true
	}
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || res.Status != Wait || !strings.Contains(res.Reason, "Try again") {
		t.Fatalf("got %+v, %v; want a wait", res, err)
	}
	if got := c.checked(); len(got) != maxTaskChecks {
		t.Fatalf("checked %v, want %d reads", got, maxTaskChecks)
	}
}

func TestNextWhyNoFreeTask(t *testing.T) {
	ctx := context.Background()
	// No ready task at all.
	f := baseFake()
	f.issues = nil
	if res, _ := newRouter(t, f).Next(ctx, "acme/app", "builder-1"); res.Status != Empty || res.Why != NoFreeTask {
		t.Errorf("no tasks: got %+v, want empty no_free_task", res)
	}
	// Every ready task is taken.
	f = baseFake()
	f.issues = f.issues[2:] // only #12
	r := newRouter(t, f)
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Why != "" {
		t.Fatalf("first agent: got %+v, want assigned with no why", res)
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Why != "" {
		t.Errorf("renewal: got %+v, want assigned with no why", res)
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-2"); res.Status != Empty || res.Why != NoFreeTask {
		t.Errorf("all taken: got %+v, want empty no_free_task", res)
	}
	// The only free task waits for one another agent holds: none is ready.
	f = baseFake()
	f.issues = []github.Issue{f.issues[1], {Number: 12, Title: "Docs", Body: "After: #11\nPaths: docs/**"}}
	r = newRouter(t, f)
	r.Leases.Grant("acme/app", "builder-9", "#11", []string{"web/src/settings/**"}, time.Hour, now)
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Wait || res.Why != NoFreeTask {
		t.Errorf("all waiting: got %+v, want wait no_free_task", res)
	}
}

func TestNextWhyFilesInUse(t *testing.T) {
	ctx := context.Background()
	// The only free task clashes with PR #7.
	f := baseFake()
	f.issues = f.issues[:1]
	if res, _ := newRouter(t, f).Next(ctx, "acme/app", "builder-1"); res.Status != Wait || res.Why != FilesInUse {
		t.Errorf("all clash: got %+v, want wait files_in_use", res)
	}
	// One clashes, the other waits for it: the ready one clashes.
	f = baseFake()
	f.issues = []github.Issue{f.issues[0], {Number: 12, Title: "Docs", Body: "After: #10\nPaths: docs/**"}}
	if res, _ := newRouter(t, f).Next(ctx, "acme/app", "builder-1"); res.Status != Wait || res.Why != FilesInUse {
		t.Errorf("clash and wait: got %+v, want wait files_in_use", res)
	}
	// One clashes and one is free: the free one is assigned, with no why.
	f = baseFake()
	f.issues = []github.Issue{f.issues[0], f.issues[2]}
	if res, _ := newRouter(t, f).Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Task.Ref != "#12" || res.Why != "" {
		t.Errorf("one free: got %+v, want #12 with no why", res)
	}
}

// An entry that starts with words, not a path, and names a path further on
// can't be read: the line's paths are not handed out as fewer or wrong ones
// (#2457). A lone "Makefile" is still a path.
func TestParsePathsCheckedUnreadableEntry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body, bad string
		want      []string
	}{
		{"Paths: a/x.go, and their _test.go files", "and their _test.go files", []string{"a/x.go"}},
		{"Paths: a/x.go, matching *_test.go", "matching *_test.go", []string{"a/x.go"}},
		{"Paths:\n- a/x.go\n- and their _test.go files", "and their _test.go files", []string{"a/x.go"}},
		{"Paths: a/x.go, Makefile", "", []string{"a/x.go", "Makefile"}},
		{"Paths: Makefile", "", []string{"Makefile"}},
		{"Paths: docs below", "", []string{"docs"}},
		{"Paths: a/x.go, docs (see b/c.go)", "", []string{"a/x.go", "docs"}},
		// The line that wins decides.
		{"Paths: and their _test.go files\n\nPaths: a/x.go", "", []string{"a/x.go"}},
		// Notes and plain words after the paths drop nothing.
		{"Paths: api/x.go (add the endpoint), b.go", "", []string{"api/x.go", "b.go"}},
		{"Paths: a/x.go for tests etc.", "", []string{"a/x.go"}},
		{"Paths: a/x.go and its tests (see docs/x.md)", "", []string{"a/x.go"}},
		// A path after the words that ended the entry's paths, or one that
		// isn't valid, is dropped: marked, so it holds only with ideas at
		// decide.
		{"Paths: a/x.go and docs/AGENTS.md", droppedMark + "a/x.go and docs/AGENTS.md", []string{"a/x.go"}},
		{"Paths: a/x.go, x/../.mergepace.yml", droppedMark + "x/../.mergepace.yml", []string{"a/x.go"}},
		{"Paths: a/x.go, **", droppedMark + "**", []string{"a/x.go"}},
		{"Paths:\n- a/x.go\n- b.go plus .github/x.yml", droppedMark + "b.go plus .github/x.yml", []string{"a/x.go", "b.go"}},
		{"Paths: a/x.go\n\nPaths: x/../.mergepace.yml", droppedMark + "x/../.mergepace.yml", []string{"a/x.go"}},
		{"Paths: x/../.mergepace.yml\n\nPaths: a/x.go", "", []string{"a/x.go"}},
		// An unreadable entry wins over a dropped one.
		{"Paths: a/x.go and b/y.go, matching *_test.go", "matching *_test.go", []string{"a/x.go"}},
	} {
		got, bad := ParsePathsChecked(tc.body)
		if string(bad) != tc.bad || !slices.Equal(got, tc.want) {
			t.Errorf("ParsePathsChecked(%q) = %q, %q, want %q, %q", tc.body, got, bad, tc.want, tc.bad)
		}
	}
}

// TaskPaths reads the cached ready task's Paths and never the host.
func TestTaskPaths(t *testing.T) {
	t.Parallel()

	r := newRouter(t, baseFake())
	if _, ok := r.TaskPaths("acme/app", "#10"); ok {
		t.Fatal("paths before any task list was read")
	}
	if _, err := r.openTasks(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.TaskPaths("acme/app", "#10"); !ok || !slices.Equal(got, []string{"api/openapi.yaml", "backend/api/**"}) {
		t.Errorf("#10: %v %v", got, ok)
	}
	if _, ok := r.TaskPaths("acme/app", "#99"); ok {
		t.Error("paths for a task that isn't listed")
	}
}

func TestQueueCountsTasksWaitingOnlyForFiles(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.open[0].User.Login = "sjn"
	r := newRouter(t, f)
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	// #10 clashes with PR #7 and nothing else.
	if len(q.FileWaits) != 1 || q.FileWaits[0].Holder != "#7" || q.FileWaits[0].Tasks != 1 || q.FileWaits[0].Entry == "" {
		t.Fatalf("file waits: %+v", q.FileWaits)
	}
	// The same wait names its task under the pull request (#2480).
	if len(q.PullBlocks) != 1 || q.PullBlocks[0].PR != 7 || !slices.Equal(q.PullBlocks[0].Tasks, []string{"#10"}) {
		t.Fatalf("pull blocks: %+v, want #10 under PR #7", q.PullBlocks)
	}
	// Its opener comes from the open pull requests, not from events (#4087).
	if b := q.PullBlocks[0]; b.Author != "sjn" || b.Agent {
		t.Fatalf("pull block %+v, want opener sjn, not an agent's", b)
	}
	if q.Ready < 1 {
		t.Fatalf("ready %d", q.Ready)
	}
}

// An After line's refs after a note count too (#3146): "After: #31 (note),
// #32" isn't handed out while #32 is open, and a ref in the note isn't
// waited for.
func TestNextWaitsForRefsAfterANote(t *testing.T) {
	t.Parallel()
	sf := &stateFake{fake: orderFake("After: #31 (holds decide.go; see #33), #32"),
		states: map[int]string{31: "closed", 32: "open", 33: "open"}}
	r := newRouter(t, sf.fake)
	r.Src = sf
	res := next(t, r, "builder-1")
	if res.Task == nil || res.Task.Ref != "#21" {
		t.Fatalf("got %+v, want #21: #20 waits for #32", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#20" || res.Skipped[0].With != "waits for #32" {
		t.Fatalf("skipped = %+v, want #20 waiting for #32 only", res.Skipped)
	}
	// Once #32 is done, it is handed out: #33 in the note isn't waited for.
	sf.states[32] = "closed"
	r.Invalidate("acme/app")
	if res := next(t, r, "builder-2"); res.Task == nil || res.Task.Ref != "#20" {
		t.Fatalf("got %+v, want #20 once #32 is closed", res)
	}
}

// At "Most agents at once" the wait names the limit, not a target that
// says one more agent can work (#3603).
func TestWaitAtMostAgents(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, baseFake())
	r.Config.Pace.MinAgents = 1
	r.Config.Pace.MaxAgents = 1
	r.Leases.Grant("acme/app", "builder-1", "#99", []string{"x/**"}, time.Hour, now)
	res, _ := r.Next(ctx, "acme/app", "builder-2")
	if res.Status != Wait || res.Why != PaceReached {
		t.Fatalf("got %+v, want wait pace_reached", res)
	}
	want := "1 agent is working, the most at once for this repository (Most agents at once on Team › How much agents may do)."
	if res.Reason != want {
		t.Errorf("reason %q, want %q", res.Reason, want)
	}
}

func TestTaskLabelsIsACopy(t *testing.T) {
	t.Parallel()

	task := Task{Ref: "#1", labels: []string{"enhancement"}}
	got := task.Labels()
	if len(got) != 1 || got[0] != "enhancement" {
		t.Fatalf("Labels = %v", got)
	}
	got[0] = "x"
	if task.Labels()[0] != "enhancement" {
		t.Error("Labels shares the task's slice")
	}
}

// heldQueueFake has free tasks first and then tasks held for a person's
// Allow (their Paths reach CI files), oldest first.
func heldQueueFake(free, held int) *fake {
	f := baseFake()
	f.open = nil
	f.issues = nil
	n := 0
	add := func(body string) {
		n++
		f.issues = append(f.issues, github.Issue{Number: n, Title: "t", Body: body, CreatedAt: now.Add(time.Duration(n-1000) * time.Minute)})
	}
	for i := 0; i < free; i++ {
		add(fmt.Sprintf("Paths: internal/x%d/x.go", i))
	}
	for i := 0; i < held; i++ {
		add("Paths: .github/**")
	}
	f.recent = []github.PullRequest{merged(1), merged(1.5), merged(2)}
	return f
}

// A task held for a person past the MaxQueue cut is still listed, still held.
func TestQueueListsHeldTaskPastTheCut(t *testing.T) {
	t.Parallel()
	r := ideasRouter(t, heldQueueFake(MaxQueue+5, 1), config.IdeasDecide)
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Tasks) != MaxQueue+1 {
		t.Fatalf("listed %d, want %d", len(q.Tasks), MaxQueue+1)
	}
	last := q.Tasks[len(q.Tasks)-1]
	if last.Ref != fmt.Sprintf("#%d", MaxQueue+6) || last.WaitsFor != NeedsPersonWaits {
		t.Fatalf("last listed %s waits for %q, want the held task waiting for a person", last.Ref, last.WaitsFor)
	}
	if q.Ready != MaxQueue+5 {
		t.Fatalf("ready %d, want %d: a held task isn't ready", q.Ready, MaxQueue+5)
	}
}

// Held tasks past the cut stop at MaxHeldQueue, so Tasks stays bounded.
func TestQueueCapsHeldTasks(t *testing.T) {
	t.Parallel()
	r := ideasRouter(t, heldQueueFake(MaxQueue, MaxHeldQueue+10), config.IdeasDecide)
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Tasks) != MaxQueue+MaxHeldQueue {
		t.Fatalf("listed %d, want %d", len(q.Tasks), MaxQueue+MaxHeldQueue)
	}
	held := 0
	for _, x := range q.Tasks {
		if x.WaitsFor == NeedsPersonWaits {
			held++
		}
	}
	if held != MaxHeldQueue || q.Tasks[len(q.Tasks)-1].Ref != fmt.Sprintf("#%d", MaxQueue+MaxHeldQueue) {
		t.Fatalf("held listed %d, last %s", held, q.Tasks[len(q.Tasks)-1].Ref)
	}
}
