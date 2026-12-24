package route

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// teamFake is fake with the TeamSource part: merged pull requests (with
// what they fix) and when the release notes file last changed.
type teamFake struct {
	*fake
	mergedPRs   []github.PullRequest
	notesAt     time.Time // zero: the file has no commits
	mergedReads int
	lastReads   int
}

func (f *teamFake) MergedSince(_ context.Context, _, _ string, since time.Time) ([]github.PullRequest, error) {
	f.mu.Lock()
	f.mergedReads++
	f.mu.Unlock()
	var out []github.PullRequest
	for _, p := range f.mergedPRs {
		if p.MergedAt != nil && !p.MergedAt.Before(since) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (f *teamFake) MergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.MergedSince(ctx, owner, name, since))
}

func (f *teamFake) LastChange(context.Context, string, string, string) (time.Time, bool, error) {
	f.mu.Lock()
	f.lastReads++
	f.mu.Unlock()
	return f.notesAt, !f.notesAt.IsZero(), nil
}

// mergedAt is pull request n merged ago before now, fixing fixes.
func mergedAt(n int, ago time.Duration, fixes ...string) github.PullRequest {
	m := now.Add(-ago)
	return github.PullRequest{Number: n, MergedAt: &m, Fixes: fixes}
}

// teamRouter is a router over tf whose config turns on docs tasks
// (watching src/**) and edit changes before use.
func teamRouter(t *testing.T, tf *teamFake, edit func(*config.Config)) *Router {
	t.Helper()
	r := newRouter(t, tf.fake)
	r.Src = tf
	r.Events = &events.Log{}
	r.Config.DocsTasks = "on"
	r.Config.Docs.Watch = []string{"src/**"}
	if edit != nil {
		edit(&r.Config)
	}
	return r
}

func refs(tasks []Task) []string {
	var out []string
	for _, t := range tasks {
		out = append(out, t.Ref)
	}
	return out
}

func readAll(t *testing.T, r *Router) []Task {
	t.Helper()
	tasks, _, err := r.readTasks(context.Background(), "acme/app", true)
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

// A merge that changed watched paths and no docs gets one docs task, light,
// after every other task; one that changed docs too, or nothing watched,
// gets none.
func TestDocsTaskForMergeWithoutDocs(t *testing.T) {
	tf := &teamFake{fake: baseFake(), mergedPRs: []github.PullRequest{mergedAt(40, 3*time.Hour), mergedAt(41, 2*time.Hour), mergedAt(42, time.Hour)}}
	tf.files = map[int][]string{7: {"api/openapi.yaml"}, 40: {"src/app.go"}, 41: {"src/app.go", "docs/app.md"}, 42: {"tests/x_test.go"}}
	r := teamRouter(t, tf, nil)
	tasks := readAll(t, r)
	got := refs(tasks)
	if !slices.Equal(got, []string{"#10", "#11", "#12", "mergepace:docs-40"}) {
		t.Fatalf("tasks = %v, want the issues then the docs task for #40", got)
	}
	d := tasks[3]
	if d.Title != "Docs for #40" || d.Tier != TierLight || !slices.Equal(d.Paths, []string{"docs/**", "README*"}) ||
		!strings.Contains(d.Body, "src/app.go") || !strings.Contains(d.Body, NoDocsNeeded) || d.DoneWhen == "" {
		t.Fatalf("docs task = %+v", d)
	}
	if !strings.Contains(d.Body, `Write "Fixes mergepace:docs-40" in the pull request's description`) {
		t.Errorf("docs task body doesn't say to write the Fixes line:\n%s", d.Body)
	}
}

// Docs tasks wait until docs.watch is set, and stay off for a value
// Mergepace can't read.
func TestDocsTasksOff(t *testing.T) {
	for name, edit := range map[string]func(*config.Config){
		"off":      func(c *config.Config) { c.DocsTasks = "off" },
		"no watch": func(c *config.Config) { c.Docs.Watch = nil },
		"unknown":  func(c *config.Config) { c.DocsTasks = "yes" },
	} {
		tf := &teamFake{fake: baseFake(), mergedPRs: []github.PullRequest{mergedAt(40, time.Hour)}}
		tf.files = map[int][]string{40: {"src/app.go"}}
		r := teamRouter(t, tf, edit)
		if got := refs(readAll(t, r)); slices.ContainsFunc(got, IsDocsRef) {
			t.Errorf("%s: tasks = %v, want no docs task", name, got)
		}
		if tf.mergedReads != 0 {
			t.Errorf("%s: merged pull requests read %d times, want none", name, tf.mergedReads)
		}
	}
}

// At most MaxDocsPerDay docs tasks for one day's merges; merges older than
// a day make none; the task's own pull request and Mergepace tasks' pull
// requests make none.
func TestDocsTasksCapAndWindow(t *testing.T) {
	tf := &teamFake{fake: baseFake()}
	tf.issues = nil
	tf.files = map[int][]string{}
	for n := 100; n < 100+MaxDocsPerDay+3; n++ {
		tf.mergedPRs = append(tf.mergedPRs, mergedAt(n, time.Duration(n-90)*time.Minute))
		tf.files[n] = []string{"src/x.go"}
	}
	tf.mergedPRs = append(tf.mergedPRs, mergedAt(90, 25*time.Hour), mergedAt(91, time.Minute, "mergepace:fix-main"))
	tf.files[90], tf.files[91] = []string{"src/old.go"}, []string{"src/fix.go"}
	r := teamRouter(t, tf, nil)
	got := refs(readAll(t, r))
	if len(got) != MaxDocsPerDay || slices.Contains(got, DocsRef(90)) || slices.Contains(got, DocsRef(91)) {
		t.Fatalf("tasks = %v, want %d docs tasks, none for #90 or #91", got, MaxDocsPerDay)
	}
}

// A docs task ends when a pull request that fixes it merges, is held while
// one is open, and closes for good with no_docs_needed (also for a new
// router reading the same events, as after a restart).
func TestDocsTaskDoneAndClosed(t *testing.T) {
	tf := &teamFake{fake: baseFake(), mergedPRs: []github.PullRequest{mergedAt(40, 3*time.Hour), mergedAt(41, 2*time.Hour),
		mergedAt(50, time.Hour, DocsRef(40))}}
	tf.issues = nil
	tf.open = []github.PullRequest{{Number: 60, Fixes: []string{DocsRef(41)}, Head: struct {
		Ref  string       `json:"ref"`
		SHA  string       `json:"sha"`
		Repo *github.Repo `json:"repo"`
	}{Ref: "claude/docs-41", Repo: &github.Repo{FullName: "acme/app"}}, Base: struct {
		Repo *github.Repo `json:"repo"`
	}{Repo: &github.Repo{FullName: "acme/app"}}}}
	tf.files = map[int][]string{40: {"src/a.go"}, 41: {"src/b.go"}, 50: {"docs/a.md"}, 60: {"docs/b.md"}}
	r := teamRouter(t, tf, nil)
	if got := refs(readAll(t, r)); !slices.Equal(got, []string{DocsRef(41)}) {
		t.Fatalf("tasks = %v, want only the docs task for #41 (#40's is done)", got)
	}
	if res := next(t, r, "builder-1"); res.Task != nil {
		t.Fatalf("got %+v, want nothing: an open pull request fixes the docs task for #41", res.Task)
	}
	tf.open = nil
	r.Invalidate("acme/app")
	res := next(t, r, "builder-1")
	if res.Task == nil || res.Task.Ref != DocsRef(41) {
		t.Fatalf("got %+v, want the docs task for #41", res)
	}
	if err := r.CloseDocsTask("acme/app", DocsRef(41), "builder-1", "  only tests changed\n"); err != nil {
		t.Fatal(err)
	}
	if got := refs(readAll(t, r)); len(got) != 0 {
		t.Fatalf("tasks after close = %v, want none", got)
	}
	again := teamRouter(t, tf, nil)
	again.Events = r.Events
	if got := refs(readAll(t, again)); len(got) != 0 {
		t.Fatalf("tasks for a new router = %v, want none", got)
	}
	ev := r.Events.KeptLonger("acme/app")
	if len(ev) != 1 || ev[0].Kind != events.TaskClosed || ev[0].Detail != "no_docs_needed: only tests changed" || ev[0].Agent != "builder-1" {
		t.Fatalf("events = %+v", ev)
	}
}

// Only a docs task closes, and only with a one-line why.
func TestCloseDocsTaskRefuses(t *testing.T) {
	r := teamRouter(t, &teamFake{fake: baseFake()}, nil)
	for ref, why := range map[string]string{"#12": "no docs", ReleaseNotesRef: "nothing", "mergepace:docs-0": "x", DocsRef(4): " ",
		DocsRef(5): strings.Repeat("x", MaxCloseWhy+1)} {
		if err := r.CloseDocsTask("acme/app", ref, "b", why); err == nil {
			t.Errorf("%s %q: closed, want refused", ref, why)
		}
	}
	if ev := r.Events.KeptLonger("acme/app"); len(ev) != 0 {
		t.Fatalf("events = %+v", ev)
	}
}

// Weekly release notes are due a week after the notes file last changed,
// listing what merged since; every N merges once N merged; with no file
// they reach back a week. Release notes' own pull requests aren't listed.
func TestReleaseNotesTask(t *testing.T) {
	week := 7 * 24 * time.Hour
	prs := []github.PullRequest{mergedAt(30, 6*24*time.Hour), mergedAt(31, 2*time.Hour), mergedAt(32, time.Hour, ReleaseNotesRef)}
	cases := []struct {
		name, mode string
		notesAt    time.Time
		want       string // the task's title, "" for none
		listed     []string
	}{
		{"weekly due", "weekly", now.Add(-week - time.Hour), "Release notes since 2026-10-24", []string{"#30, #31"}},
		{"weekly not yet", "weekly", now.Add(-2 * 24 * time.Hour), "", nil},
		{"weekly no file", "weekly", time.Time{}, "Release notes since 2026-10-24", []string{"#30, #31"}},
		{"every 5 not yet", "every_5_merges", now.Add(-week - time.Hour), "", nil},
		{"unknown", "monthly", now.Add(-week - time.Hour), "", nil},
	}
	for _, c := range cases {
		tf := &teamFake{fake: baseFake(), mergedPRs: prs, notesAt: c.notesAt}
		tf.issues = nil
		r := teamRouter(t, tf, func(cfg *config.Config) { cfg.DocsTasks = "off"; cfg.ReleaseNotes = c.mode })
		tasks := readAll(t, r)
		if c.want == "" {
			if len(tasks) != 0 {
				t.Errorf("%s: tasks = %v, want none", c.name, refs(tasks))
			}
			continue
		}
		if len(tasks) != 1 || tasks[0].Ref != ReleaseNotesRef || tasks[0].Title != c.want || tasks[0].Tier != TierLight ||
			!slices.Equal(tasks[0].Paths, []string{"CHANGELOG.md"}) || strings.Contains(tasks[0].Body, "#32") {
			t.Errorf("%s: tasks = %+v", c.name, tasks)
			continue
		}
		for _, l := range c.listed {
			if !strings.Contains(tasks[0].Body, l) {
				t.Errorf("%s: body doesn't list %s:\n%s", c.name, l, tasks[0].Body)
			}
		}
		if !strings.Contains(tasks[0].Body, `Write "Fixes mergepace:release-notes" in the pull request's description`) {
			t.Errorf("%s: body doesn't say to write the Fixes line:\n%s", c.name, tasks[0].Body)
		}
	}
	// Every 5 merges: due at the fifth.
	tf := &teamFake{fake: baseFake(), notesAt: now.Add(-48 * time.Hour)}
	tf.issues = nil
	for n := 1; n <= 5; n++ {
		tf.mergedPRs = append(tf.mergedPRs, mergedAt(n, time.Duration(n)*time.Hour))
	}
	r := teamRouter(t, tf, func(cfg *config.Config) { cfg.DocsTasks = "off"; cfg.ReleaseNotes = "every_5_merges" })
	if got := refs(readAll(t, r)); !slices.Equal(got, []string{ReleaseNotesRef}) {
		t.Fatalf("every 5 merges, 5 merged: tasks = %v", got)
	}
}

// The release-notes read is reused for a while, and read again at once
// when release notes merge.
func TestReleaseNotesCache(t *testing.T) {
	tf := &teamFake{fake: baseFake(), mergedPRs: []github.PullRequest{mergedAt(31, 2*time.Hour)}, notesAt: now.Add(-8 * 24 * time.Hour)}
	tf.issues = nil
	r := teamRouter(t, tf, func(cfg *config.Config) { cfg.DocsTasks = "off"; cfg.ReleaseNotes = "weekly" })
	readAll(t, r)
	readAll(t, r)
	if tf.lastReads != 1 {
		t.Fatalf("notes file read %d times, want 1", tf.lastReads)
	}
	m := now.Add(-time.Minute)
	tf.notesAt = m
	tf.mergedPRs = append(tf.mergedPRs, github.PullRequest{Number: 33, MergedAt: &m, Fixes: []string{ReleaseNotesRef}})
	if got := refs(readAll(t, r)); len(got) != 0 || tf.lastReads != 2 {
		t.Fatalf("after the notes merged: tasks = %v, reads = %d", got, tf.lastReads)
	}
}

// A Source without the TeamSource part makes no docs or release-notes
// tasks.
func TestTeamTasksNeedTeamSource(t *testing.T) {
	r := newRouter(t, baseFake())
	r.Config.DocsTasks, r.Config.Docs.Watch, r.Config.ReleaseNotes = "on", []string{"src/**"}, "weekly"
	if got := refs(readAll(t, r)); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "mergepace:") }) {
		t.Fatalf("tasks = %v", got)
	}
}

// The GitHub client is a TeamSource, so the server makes these tasks.
var _ TeamSource = (*github.Client)(nil)
