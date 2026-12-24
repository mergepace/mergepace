package web

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/events"
)

// After a restart, posting the verdict GitHub already shows isn't logged
// as a change; a different verdict, or no run yet, is logged once.
func TestMergeCheckAfterRestart(t *testing.T) {
	t.Parallel()

	// The default rules make #42 wait for a reviewer agent: in_progress.
	for name, c := range map[string]struct {
		status, conclusion string
		method             string
		want               []string
	}{
		"same verdict on GitHub": {"in_progress", "", "PATCH", nil},
		"different verdict":      {"completed", "failure", "PATCH", []string{"in_progress"}},
		"no run on GitHub":       {"", "", "POST", []string{"in_progress"}},
	} {
		app, h := checkSite(t, c.status, c.conclusion)
		if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
			t.Fatalf("%s: not posted (wait %v)", name, wait)
		}
		h.mu.Lock()
		posted := append([]string(nil), h.posted...)
		h.mu.Unlock()
		if len(posted) != 1 || posted[0] != c.method+" in_progress  Needs a person: start a reviewer" {
			t.Errorf("%s: posted %v", name, posted)
		}
		if got := checkEvents(app); len(got) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
			t.Errorf("%s: events %v, want %v", name, got, c.want)
		}
	}
}

// With a verdict in memory, the change is decided from it as before: the
// run on GitHub doesn't matter.
func TestMergeCheckUsesWhatItPosted(t *testing.T) {
	t.Parallel()

	// GitHub shows the same verdict, but this server last posted success.
	app, _ := checkSite(t, "in_progress", "")
	q := app.queue()
	q.mu.Lock()
	q.last[checkKey("acme/app", 42)] = postedCheck{repo: "acme/app", pr: 42, key: "old", status: "success", at: app.Now()}
	q.mu.Unlock()
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted (wait %v)", wait)
	}
	if got := checkEvents(app); len(got) != 1 || got[0] != "in_progress" {
		t.Fatalf("events %v, want one in_progress", got)
	}
	// Posting the same verdict again later logs nothing more.
	q.mu.Lock()
	q.force.Put(checkKey("acme/app", 42), true)
	q.mu.Unlock()
	if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("not posted again (wait %v)", wait)
	}
	if got := checkEvents(app); len(got) != 1 {
		t.Fatalf("events after the same verdict: %v", got)
	}
}

// A new pull request's first check is logged once, and posting it again
// (the server still running) adds nothing.
func TestMergeCheckFirstPostLoggedOnce(t *testing.T) {
	app, h := checkSite(t, "", "")
	for i := 0; i < 2; i++ {
		q := app.queue()
		q.mu.Lock()
		q.force.Put(checkKey("acme/app", 42), true)
		q.mu.Unlock()
		if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
			t.Fatalf("post %d: wait %v", i+1, wait)
		}
	}
	h.mu.Lock()
	n := len(h.posted)
	h.mu.Unlock()
	if got := checkEvents(app); n != 2 || len(got) != 1 || got[0] != "in_progress" {
		t.Fatalf("%d posts, events %v; want 2 posts and one in_progress", n, got)
	}
}

// The check's Details link opens the pull request's why page, and its
// summary names that and the Rules tab (check_whylink_test.go).
func TestMergeCheckDetailsURL(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "https://merge.example", GitHubURL: app.GitHub.BaseURL, APIURL: app.GitHub.BaseURL, HTTP: app.GitHub.HTTP})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	run := app.checkRun(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123"})
	want := "https://merge.example/r/acme/app/pr/42"
	rules := "https://merge.example/r/acme/app/rules?pr=42"
	if run.DetailsURL != want || !strings.Contains(run.Output.Summary, want) || !strings.Contains(run.Output.Summary, rules) {
		t.Fatalf("details %q, summary %q; want %q and %q", run.DetailsURL, run.Output.Summary, want, rules)
	}
}

// #2181, items 1 to 3: builders kept by a decision count only for the
// repository with the ID it was made for and for reviews on its head; a
// builder is matched by account ID first. Anything else isn't known.
func TestBuiltOfRepoHeadAndID(t *testing.T) {
	t.Parallel()

	app := &Server{}
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	const head = "aaaa1111bbbb2222"
	app.noteBuilders("acme/app", 7, builtFor{repoID: "github.com/1", head: head, logins: map[string]bool{"Dev": true}, ids: map[int64]bool{70: true}}, true, at)
	one := repoIDRead{byID: true, host: "github.com", id: "1"}
	on := func(commits ...string) []reviewOn {
		var out []reviewOn
		for i, c := range commits {
			out = append(out, reviewOn{commit: c, at: at.Add(time.Duration(i-1) * time.Minute)})
		}
		return out
	}
	id := func(n int64) func() int64 { return func() int64 { return n } }
	for _, c := range []struct {
		name         string
		rid          repoIDRead
		login        string
		reviews      []reviewOn
		idOf         func() int64
		built, known bool
	}{
		{"builder by login", one, "dev", on("x", head[:12]), nil, true, true},
		{"builder renamed, by ID", one, "dev2", on("x", head[:12]), id(70), true, true},
		{"someone else", one, "boss", on("x", head[:12]), id(80), false, true},
		{"ID not known", one, "boss", on("x", head[:12]), id(0), false, false},
		{"a bot: by login", one, "helper[bot]", on("x", head[:12]), nil, false, true},
		{"repository made again", repoIDRead{byID: true, host: "github.com", id: "2"}, "boss", on("x", head[:12]), id(80), false, false},
		{"ID can't be read", repoIDRead{byID: true}, "dev", on("x", head[:12]), nil, false, false},
		{"by name, kept by ID", repoIDRead{}, "dev", on("x", head[:12]), nil, false, false},
		{"no review on the head", one, "dev", on("cccc3333dddd"), nil, false, false},
		{"pushed since", one, "dev", on(head[:12], "cccc3333dddd"), nil, false, false},
		{"no reviews", one, "dev", nil, nil, false, false},
		{"short commit", one, "dev", on("x", "aaaa"), nil, false, false},
	} {
		built, known := app.builtOf("Acme/App", c.rid, 7, c.login, c.reviews, c.idOf)
		if built != c.built || known != c.known {
			t.Errorf("%s: built %v, known %v; want %v, %v", c.name, built, known, c.built, c.known)
		}
	}
	if _, known := app.builtOf("acme/app", one, 8, "dev", on(head), nil); known {
		t.Error("another pull request: known")
	}
}

// A check that keeps a new decision kicks the dispatcher once; the same
// decision again doesn't (#2725).
func TestMergeCheckKicksDispatcherOncePerDecision(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "in_progress", "")
	var kicks atomic.Int32
	app.Launch.KickIfLaunchers = func(repo string) {
		if repo == "acme/app" {
			kicks.Add(1)
		}
	}
	for i := 0; i < 3; i++ {
		if wait := app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
			t.Fatalf("check %d: wait %v", i+1, wait)
		}
	}
	if got := kicks.Load(); got != 1 {
		t.Fatalf("%d kicks for one decision, want 1", got)
	}
	// A different decision (the check's title changes) kicks again.
	q := app.queue()
	q.mu.Lock()
	q.last[checkKey("acme/app", 42)] = postedCheck{repo: "acme/app", pr: 42, key: "other", status: "in_progress", at: app.Now()}
	q.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := kicks.Load(); got != 2 {
		t.Fatalf("%d kicks after a changed decision, want 2", got)
	}
}

// outside_paths (#1026): under the default rules, an agent's docs change
// whose task's Paths don't cover it waits for a reviewer agent, and the
// check lists the file; one inside merges as docs. The Paths come from the
// task's oldest saved claim (a later claim to fix the pull request lists
// its files), plus the files added to the claims. Paths that can't be read
// count as outside (fail closed): none saved, the saved claims or added
// files unreadable, or a claim kept only in memory (#4325: memory keeps
// only the newest events); a file added only in memory counts as outside
// (#4389). A pull request is an agent's by its claim too, whatever its
// branch is called and whoever's account opened it, and its task is one of
// any source, not only an issue: the one claimed that its branch is named
// after, or that it says it finishes. A person's pull request has no task.
func TestMergeCheckOutsideTaskPaths(t *testing.T) {
	t.Parallel()
	claim := func(task string, paths ...string) events.Event {
		return events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: task, Paths: events.ClaimPaths(paths)}
	}
	for _, tc := range []struct {
		name     string
		ref      string // head branch ("": an agent's)
		author   string
		body     string
		events   []events.Event // saved, and kept in memory
		memory   []events.Event // kept in memory only
		readErr  bool           // reading the saved claims fails
		addErr   bool           // reading the saved added files fails
		claimErr bool           // reading who claimed what fails
		allowed  bool
		title    string
		summary  string // in the check's summary
		noReason bool   // the summary says nothing about Paths
	}{
		{name: "no task", body: "", allowed: true, title: "Ready to merge", noReason: true},
		{name: "inside", body: "Closes #12", events: []events.Event{claim("#12", "docs/**")}, allowed: true, title: "Ready to merge", noReason: true},
		{name: "outside", body: "Closes #12", events: []events.Event{claim("#12", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside #12's Paths: docs/a.md."},
		{name: "added to the claim", body: "Closes #12", events: []events.Event{claim("#12", "web/**"),
			{Repo: "acme/app", Kind: events.ClaimPathsAdded, Agent: "builder", Task: "#12", Paths: events.ClaimPaths([]string{"docs/a.md"})}},
			allowed: true, title: "Ready to merge", noReason: true},
		{name: "added only in memory", body: "Closes #12", events: []events.Event{claim("#12", "web/**")},
			memory: []events.Event{{Repo: "acme/app", Kind: events.ClaimPathsAdded, Agent: "builder", Task: "#12", Paths: events.ClaimPaths([]string{"docs/a.md"})}},
			title:  "Needs a person: start a reviewer", summary: "Outside #12's Paths: docs/a.md."},
		{name: "added files unreadable", body: "Closes #12", events: []events.Event{claim("#12", "docs/**")}, addErr: true,
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside #12's Paths just now."},
		{name: "a later fix claim doesn't widen it", body: "Closes #12", events: []events.Event{claim("#12", "web/**"), claim("#12", "docs/a.md")},
			title: "Needs a person: start a reviewer", summary: "Outside #12's Paths: docs/a.md."},
		{name: "Paths unread", body: "Closes #12",
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside #12's Paths just now."},
		{name: "kept only in memory", body: "Closes #12", memory: []events.Event{claim("#12", "docs/**")},
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside #12's Paths just now."},
		{name: "saved claims unreadable", body: "Closes #12", events: []events.Event{claim("#12", "docs/**")}, readErr: true,
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside #12's Paths just now."},
		{name: "claim on everything", body: "Closes #12", events: []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#12", Paths: events.AllPaths}},
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside #12's Paths just now."},
		{name: "part of", body: "Part of #12", events: []events.Event{claim("claude/x", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside claude/x's Paths: docs/a.md."},
		{name: "a person's", ref: "fix-docs", author: "mallory", body: "Closes #12", allowed: true, title: "Ready to merge", noReason: true},

		{name: "on a branch Mergepace suggests", ref: "fix/12-docs", author: "mallory", body: "Closes #12", events: []events.Event{claim("#12", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside #12's Paths: docs/a.md."},
		{name: "inside, on a branch Mergepace suggests", ref: "fix/12-docs", author: "mallory", body: "Closes #12", events: []events.Event{claim("#12", "docs/**")},
			allowed: true, title: "Ready to merge", noReason: true},

		{name: "a tracker's task", body: "Fixes LIN-482", events: []events.Event{claim("LIN-482", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside LIN-482's Paths: docs/a.md."},
		{name: "inside a tracker's task", body: "Fixes LIN-482", events: []events.Event{claim("LIN-482", "docs/**")}, allowed: true, title: "Ready to merge", noReason: true},
		{name: "a tracker's task by its branch", ref: "KAN-4", author: "mallory", events: []events.Event{claim("KAN-4", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside KAN-4's Paths: docs/a.md."},
		{name: "a project's issue", ref: "tidy", author: "mallory", body: "Closes group/project#1", events: []events.Event{claim("group/project#1", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside group/project#1's Paths: docs/a.md."},
		{name: "a task on Mergepace's list", body: "Done mp-7f3c1a", events: []events.Event{claim("mp-7f3c1a", "web/**")},
			title: "Needs a person: start a reviewer", summary: "Outside mp-7f3c1a's Paths: docs/a.md."},
		{name: "words that name no task", body: "Fixes the typo", events: []events.Event{claim("#12", "web/**")}, allowed: true, title: "Ready to merge", noReason: true},
		{name: "who claimed it unreadable", body: "Fixes LIN-482", claimErr: true,
			title: "Needs a person: start a reviewer", summary: "Can't tell which files are outside"},
	} {
		app, h := checkSite(t, "", "")
		h.mu.Lock()
		h.files, h.body, h.ref, h.author = `[{"filename":"docs/a.md"}]`, tc.body, tc.ref, tc.author
		h.mu.Unlock()
		for _, e := range append(slices.Clone(tc.events), tc.memory...) {
			app.Events.Add(e)
		}
		app.FirstTaskClaim = savedFirstClaims(tc.events, tc.readErr)
		app.TaskAddedPaths = savedAddedPaths(tc.events, tc.addErr)
		if tc.claimErr {
			app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
				return nil, errors.New("database down")
			}
		}
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		run := app.checkRun(ans)
		if ans.Allowed != tc.allowed || run.Output.Title != tc.title {
			t.Errorf("%s: allowed %v, title %q (%s)", tc.name, ans.Allowed, run.Output.Title, ans.Why)
		}
		if tc.summary != "" && !strings.Contains(run.Output.Summary, tc.summary) {
			t.Errorf("%s: summary %q", tc.name, run.Output.Summary)
		}
		if tc.noReason && strings.Contains(run.Output.Summary, "Paths") {
			t.Errorf("%s: summary names Paths: %q", tc.name, run.Output.Summary)
		}
	}
}

// savedFirstClaims plays Server.FirstTaskClaim over saved, the events in
// the order they were saved: a task's first claim_granted in the
// repository. With fail, every read is an error.
func savedFirstClaims(saved []events.Event, fail bool) func(ctx context.Context, repo, task string) (events.Event, bool, error) {
	return func(ctx context.Context, repo, task string) (events.Event, bool, error) {
		if fail {
			return events.Event{}, false, errors.New("database down")
		}
		for _, e := range saved {
			if e.Kind == events.ClaimGranted && strings.EqualFold(e.Repo, repo) && e.Task == task {
				return e, true, nil
			}
		}
		return events.Event{}, false, nil
	}
}

// savedAddedPaths plays Server.TaskAddedPaths over saved: the files the
// task's claim_paths_added events added, in order. With fail, every read
// is an error.
func savedAddedPaths(saved []events.Event, fail bool) func(ctx context.Context, repo, task string) ([]string, error) {
	return func(ctx context.Context, repo, task string) ([]string, error) {
		if fail {
			return nil, errors.New("database down")
		}
		var out []string
		for _, e := range saved {
			if e.Kind == events.ClaimPathsAdded && strings.EqualFold(e.Repo, repo) && e.Task == task {
				out = append(out, e.Paths.List()...)
			}
		}
		return out, nil
	}
}
