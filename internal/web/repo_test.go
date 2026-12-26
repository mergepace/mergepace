package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// The API's release takes reason no_docs_needed and a why, as the
// connector's release_claim does: it closes a docs task, and only one.
// (Here rather than in api_test.go, which this change's paths leave out.)
func TestAPIReleaseNoDocsNeeded(t *testing.T) {
	t.Parallel()

	var reads atomic.Int64
	srv, app, done := countingAPIServer(t, "secret", &reads)
	defer done()
	if app.Router.Events == nil {
		app.Router.Events = &events.Log{}
	}
	release := func(body string) (int, map[string]any) {
		t.Helper()
		return post(t, srv.URL+"/api/v1/release", "secret", body)
	}
	// A why alone is fine on any give-back (#6491): only the claim is missing.
	if code, out := release(`{"lease_id":"x","why":"no reason"}`); code != http.StatusNotFound {
		t.Fatalf("why alone: %d %v", code, out)
	}
	if code, out := release(`{"lease_id":"x","reason":"done"}`); code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out["error"]), "The reasons are") {
		t.Fatalf("unknown reason: %d %v", code, out)
	}
	_, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	issue := out["lease"].(map[string]any)["id"].(string)
	if code, out := release(`{"lease_id":"` + issue + `","reason":"no_docs_needed","why":"nothing"}`); code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out["error"]), "Only a docs task") {
		t.Fatalf("an issue's claim: %d %v, want refused", code, out)
	}
	if _, ok := app.Router.Leases.Get(issue, time.Now()); !ok {
		t.Fatal("a refused close gave the claim back")
	}
	_, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-2","task":"mergepace:docs-40","paths":["docs/**"]}`)
	docs := out["lease"].(map[string]any)["id"].(string)
	if code, out := release(`{"lease_id":"` + docs + `","reason":"no_docs_needed","why":"only tests changed"}`); code != http.StatusOK || out["task"] != "closed" {
		t.Fatalf("close the docs task: %d %v", code, out)
	}
	if _, ok := app.Router.Leases.Get(docs, time.Now()); ok {
		t.Fatal("the docs task's claim is still held")
	}
	var closed []events.Event
	for _, e := range app.Router.Events.KeptLonger("acme/app") {
		if e.Kind == events.TaskClosed {
			closed = append(closed, e)
		}
	}
	if len(closed) != 1 || closed[0].Task != "mergepace:docs-40" || closed[0].Detail != "no_docs_needed: only tests changed" {
		t.Fatalf("task_closed events = %+v", closed)
	}
}

// While the repository's settings can't be read, the pace target is
// unknown (#1201): the "agents working" tile says so, never "of 0", and
// the agent plan asks for no builders, saying why.
func TestTargetUnknownShown(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	tile := func(st route.Status) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", liveData{Repo: "acme/app", Status: st, RunningLine: runningLine(st.Running)})
		return rec.Body.String()
	}
	one := []route.RunningAgent{{Role: route.RoleBuilder, Task: "#9", State: route.AgentWorking}}
	if body := tile(route.Status{Agents: 1, Running: one, Target: 3}); !strings.Contains(body, "1 agent working (1 on #9), up to 3 at once on new tasks.") {
		t.Fatalf("target known: want the target after what the agent does\n%s", body)
	}
	if body := tile(route.Status{Agents: 1, Running: one, TargetUnknown: true}); !strings.Contains(body, "unknown for now") || strings.Contains(body, "<small>of 0</small>") || strings.Contains(body, "Up to 0") {
		t.Fatalf("target unknown: want it said unknown on the tile\n%s", body)
	}

	q := &route.Queue{Ready: 2, Tasks: []route.Queued{{Task: route.Task{Ref: "#1"}}, {Task: route.Task{Ref: "#4"}}}}
	p := app.planFor(context.Background(), "acme/app", route.Status{TargetUnknown: true}, q, nil)
	if p.Builders.Need != 0 || p.Builders.Missing != 0 || !strings.Contains(p.Builders.Text, "unknown for now") {
		t.Fatalf("plan while the target is unknown: %+v; want no builders asked, saying why", p.Builders)
	}
	if p := app.planFor(context.Background(), "acme/app", route.Status{Target: 3}, q, nil); p.Builders.Need != 2 {
		t.Fatalf("plan with a target: %+v; want 2 builders", p.Builders)
	}
}

// Adding a trusted reviewer account on the Merging page asks first ("Looser:"
// naming it); after the save, the page never shows review.other_person's
// sentence for it (the address carries no review=), and removing it doesn't
// either. (Beside TestRulesReviewOtherPerson in merge_test.go, kept here
// for #1249's paths.)
func TestRulesReviewersSaveNamesTheAccount(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	c := noFollow()
	v := rulesForm()
	v.Set("action", "save")
	v.Set("reviewers", "octo-bot")
	resp, body := sendMerge(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "Looser: an approval from octo-bot now counts as a reviewer agent&#39;s.") {
		t.Fatalf("not asked first: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge != nil && len(st.Merge.Reviewers) > 0 {
		t.Fatalf("saved before asking: %+v", st.Merge)
	}
	save := func(v url.Values) (string, string) {
		t.Helper()
		resp, _ := sendMergeConfirmed(t, c, srv.URL, v)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save: %d", resp.StatusCode)
		}
		loc := resp.Header.Get("Location")
		_, body := get(t, c, srv.URL+loc)
		return loc, body
	}
	loc, body := save(v)
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || len(st.Merge.Reviewers) != 1 || st.Merge.Reviewers[0] != "octo-bot" {
		t.Fatalf("not saved: %+v", st.Merge)
	}
	if strings.Contains(loc, "review=") || strings.Contains(body, "from the person who built the pull request") {
		t.Fatalf("added: other_person's sentence shown: %s\n%s", loc, body)
	}
	v.Del("reviewers")
	loc, body = save(v)
	if strings.Contains(loc, "review=") || strings.Contains(body, "counts only from another person") {
		t.Fatalf("removed: other_person's sentence shown: %s\n%s", loc, body)
	}
}

// #2949: only an account refusal at or after the tests passed on the
// current head counts. #3216: reviewed only when one of them was a run's
// own approval (Detail refusedReviewed), not the hand-out's.
func TestApprovalRefusedSince(t *testing.T) {
	t.Parallel()
	now := time.Now()
	since := now.Add(-time.Hour)
	refused := func(at time.Time, pr int, maker int64) []events.Event {
		return []events.Event{{At: at, Kind: events.ApproveRefused, PR: pr, MakerID: maker}}
	}
	reviewed := func(at time.Time, pr int, maker int64) []events.Event {
		return []events.Event{{At: at, Kind: events.ApproveRefused, PR: pr, MakerID: maker, Detail: refusedReviewed}}
	}
	unans := func(at time.Time, pr int, maker int64) []events.Event {
		return []events.Event{{At: at, Kind: events.ApproveRefused, PR: pr, MakerID: maker, Holder: refusedGitHubUnanswered}}
	}
	for name, c := range map[string]struct {
		evs                   []events.Event
		since                 time.Time
		wantRefused, wantSeen bool
		wantUnanswered        bool
	}{
		"on the head":                     {refused(now.Add(-10*time.Minute), 7, 5), since, true, false, false},
		"reviewed on the head":            {reviewed(now.Add(-10*time.Minute), 7, 5), since, true, true, false},
		"hand-out then review":            {append(refused(now.Add(-20*time.Minute), 7, 5), reviewed(now.Add(-10*time.Minute), 7, 5)...), since, true, true, false},
		"reviewed, older head":            {reviewed(now.Add(-2*time.Hour), 7, 5), since, false, false, false},
		"older head":                      {refused(now.Add(-2*time.Hour), 7, 5), since, false, false, false},
		"other pull":                      {reviewed(now.Add(-10*time.Minute), 8, 5), since, false, false, false},
		"base change only":                {refused(now.Add(-10*time.Minute), 7, 0), since, false, false, false},
		"unknown since":                   {reviewed(now.Add(-10*time.Minute), 7, 5), time.Time{}, false, false, false},
		"none":                            {nil, since, false, false, false},
		"only while GitHub didn't answer": {unans(now.Add(-10*time.Minute), 7, 5), since, true, false, true},
		"one answered, one not":           {append(unans(now.Add(-20*time.Minute), 7, 5), reviewed(now.Add(-10*time.Minute), 7, 5)...), since, true, true, false},
	} {
		if got, seen, un := approvalRefusedSince(c.evs, 7, c.since); got != c.wantRefused || seen != c.wantSeen || un != c.wantUnanswered {
			t.Errorf("%s: %v, %v, %v, want %v, %v, %v", name, got, seen, un, c.wantRefused, c.wantSeen, c.wantUnanswered)
		}
	}
}

// A Report read is shared by every server copy on one database (#3062):
// the copy that starts it writes its progress, numbers and changed files,
// and a poll landing on another copy shows that read and starts none of
// its own; report.json there answers 202 until the files are in, then the
// file. A read whose copy stopped (its heartbeat old) shows as stopped,
// and another copy reads again.
func TestReportReadSharedAcrossCopies(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	clock := &fakeClock{t: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)}
	var mu sync.Mutex
	starts := map[*Server][]*job{}
	copyOf := func() (string, *Server) {
		site, app := settingsSite(t)
		app.mu.Lock()
		app.Now, app.ReplayJobs = clock.Now, db
		app.runReport = func(j *job) { mu.Lock(); starts[app] = append(starts[app], j); mu.Unlock() } // under s.mu; reads nothing
		app.mu.Unlock()
		return site.URL, app
	}
	startsOf := func(s *Server) []*job { mu.Lock(); defer mu.Unlock(); return slices.Clone(starts[s]) }
	baseA, a := copyOf()
	baseB, b := copyOf()
	// The rows, then the panel with the download, as both poll.
	part := func(base string) string {
		t.Helper()
		all := ""
		for _, panel := range []string{"", "&panel=rp1", "&panel=rp2"} {
			req, _ := http.NewRequest(http.MethodGet, base+"/r/acme/app/report/part?days=14&full=1"+panel, nil)
			req.Header.Set("HX-Request", "true")
			resp, err := noFollow().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			all += string(body)
		}
		return all
	}
	download := func(base string) (int, string) {
		t.Helper()
		return get(t, noFollow(), base+"/r/acme/app/report.json?days=14")
	}

	// The page on copy A starts the read; A claims it and writes its step.
	part(baseA)
	sa := startsOf(a)
	if len(sa) != 1 {
		t.Fatalf("copy A started %d reads, want 1", len(sa))
	}
	j := sa[0]
	if !a.claimShared(j) {
		t.Fatal("copy A couldn't claim the first read")
	}
	a.mu.Lock()
	j.Progress = "Reading CI runs"
	a.mu.Unlock()
	a.share(j, true)

	// The next poll lands on copy B: it shows A's read and starts none.
	if body := part(baseB); !strings.Contains(body, "Reading the last 14 days from GitHub: Reading CI runs.") ||
		!strings.Contains(body, `hx-swap-oob="true"`) || !strings.Contains(body, `data-download="waiting"`) {
		t.Fatalf("copy B doesn't show A's read:\n%s", body)
	}
	if code, body := download(baseB); code != http.StatusAccepted || !strings.Contains(body, `"reading"`) {
		t.Fatalf("copy B's download while reading: %d %s", code, body)
	}
	if n := len(startsOf(b)); n != 0 {
		t.Fatalf("copy B started %d reads of its own", n)
	}
	// Were B to start one anyway (its timer), A's read keeps its place.
	other := &job{ID: "b-own", Repo: "acme/app", Days: 14, Started: clock.Now(), Progress: "Starting"}
	b.mu.Lock()
	b.jobs[other.ID] = other
	b.mu.Unlock()
	if b.claimShared(other) {
		t.Fatal("copy B claimed over A's running read")
	}
	b.mu.Lock()
	_, kept := b.jobs[other.ID]
	b.mu.Unlock()
	if kept {
		t.Fatal("copy B kept its refused read")
	}

	// The numbers are in, the changed files still being read: B shows the
	// numbers, the download still waits.
	clock.Add(time.Minute)
	a.mu.Lock()
	j.Report = &replay.Report{Repo: "acme/app", PullsMerged: 7, FilesPending: true}
	j.Done, j.Ended, j.Progress = true, clock.Now(), "Done"
	a.mu.Unlock()
	a.share(j, true)
	if body := part(baseB); !strings.Contains(body, "Reading the changed files") || !strings.Contains(body, `data-download="waiting"`) {
		t.Fatalf("copy B with the numbers in:\n%s", body)
	}
	if code, _ := download(baseB); code != http.StatusAccepted {
		t.Fatalf("copy B's download with files pending: %d", code)
	}

	// The files are in: B's download is the file, and the button is on.
	a.mu.Lock()
	full := *j.Report
	full.FilesPending, full.SameFileTimes = false, 4
	j.Report = &full
	a.mu.Unlock()
	a.share(j, true)
	code, body := download(baseB)
	var got struct {
		PullsMerged   int `json:"pulls_merged"`
		SameFileTimes int `json:"same_file_times"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.PullsMerged != 7 || got.SameFileTimes != 4 {
		t.Fatalf("copy B's download: %d %s", code, body)
	}
	if body := part(baseB); !strings.Contains(body, `<a class="button" href="/r/acme/app/report.json?days=14" download>Download (JSON)</a>`) {
		t.Fatalf("copy B's button isn't on:\n%s", body)
	}
	// Only the copy that read it saves it to the history.
	if n := len(b.UnsavedReplays()); n != 0 {
		t.Errorf("copy B would save %d replays it didn't read", n)
	}
	if n := len(a.UnsavedReplays()); n != 1 {
		t.Errorf("copy A would save %d replays, want 1", n)
	}

	// A new read on A, then A goes away: its heartbeat gets old. B shows
	// that read as stopped, and once a visit would read again, B reads.
	clock.Add(2 * time.Hour)
	again := &job{ID: "a-again", Repo: "acme/app", Days: 14, Started: clock.Now(), Progress: "Starting", basis: j.Started}
	a.mu.Lock()
	a.jobs[again.ID] = again
	a.mu.Unlock()
	if !a.claimShared(again) {
		t.Fatal("copy A couldn't refresh its finished read")
	}
	clock.Add(replayStaleAfter + time.Minute)
	b.mu.Lock()
	b.jobs = map[string]*job{} // B knows only what is shared
	b.mu.Unlock()
	if body := part(baseB); !strings.Contains(body, msgReadStopped) {
		t.Fatalf("copy B doesn't say the read stopped:\n%s", body)
	}
	clock.Add(5 * time.Minute)
	part(baseB)
	sb := startsOf(b)
	if len(sb) != 1 {
		t.Fatalf("copy B started %d reads after A stopped, want 1", len(sb))
	}
	if !b.claimShared(sb[0]) {
		t.Fatal("copy B couldn't take over the stopped read")
	}
	// A, back, can't write over B's read.
	a.mu.Lock()
	again.Progress = "late"
	a.mu.Unlock()
	a.share(again, true)
	a.mu.Lock()
	still := again.shared
	a.mu.Unlock()
	if still {
		t.Error("copy A still writes a read B took over")
	}
}

// #3452, #3504: opening a report reads it again when its last read is over
// an hour old, whatever the period; a recent one is shown as it is.
func TestVisitReadsOldLongReport(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 13, 0, 0, 0, time.UTC)
	cases := []struct {
		days int
		age  time.Duration
		want bool
	}{
		{30, 2 * time.Hour, true},
		{14, 2 * time.Hour, true},
		{30, 10 * time.Minute, false},
		{7, 2 * time.Hour, true},
		{3, 10 * time.Minute, false},
	}
	for _, c := range cases {
		var started []*job
		s := &Server{jobs: map[string]*job{
			"a": {ID: "a", Repo: "acme/app", Days: c.days, Started: now.Add(-c.age), Done: true, Report: &replay.Report{DefaultBranch: "main"}},
		}, Now: func() time.Time { return now }}
		s.runReport = func(j *job) { started = append(started, j) }
		got, ok, _ := s.latestOrStart("acme/app", c.days, true)
		if (len(started) == 1) != c.want {
			t.Errorf("%d days, %v old: started %d reads, want a read: %v", c.days, c.age, len(started), c.want)
		}
		if !ok || got.ID != "a" {
			t.Errorf("%d days, %v old: shows %q, want the stored report while the new one reads", c.days, c.age, got.ID)
		}
	}
}

// #2928: the Report's Week / Month switch (#196) updates in place (boosted, no
// jump to the top) and stays plain links without scripts.
func TestReportPeriodSwitchStaysInPlace(t *testing.T) {
	t.Parallel()

	_, srv := boardServer(t)
	_, body := getReport(t, noFollow(), srv.URL+"/r/acme/app/report?days=7")
	if !strings.Contains(body, `aria-label="Period" hx-boost="true" hx-swap="innerHTML show:none"`) || !strings.Contains(body, `href="?days=30"`) {
		t.Errorf("period switch isn't in-place links:\n%s", body)
	}
}

func TestShownNameAndWaitText(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"octo-owner/builder-strong-s-68deb979f4": "octo-owner/builder-strong",
		"reviewer-a@l-6b5eb149c649":              "reviewer-a",
		"reviewer-a@l-6b5eb149c649-s-c5c0a44389": "reviewer-a",
		"builder-a":                              "builder-a",
	} {
		if got := shownName(in); got != want {
			t.Errorf("shownName(%q) = %q, want %q", in, got, want)
		}
	}
	var d liveData
	for in, want := range map[string]string{
		"octo-owner/builder-strong-s-68deb979f4 on #2976": "Waits for octo-owner/builder-strong on #2976",
		"PR #12":                               "After #12 merges",
		"#5":                                   "Waits for #5",
		route.EditedAfterLabelWaits("mallory"): route.EditedAfterLabelWaits("mallory"),
	} {
		if got := d.WaitText(in); got != want {
			t.Errorf("WaitText(%q) = %q, want %q", in, got, want)
		}
	}
}

// #4262: the Overview's /live poll reads with the signed-in person's own
// token when it starts a read, and with the installation's when nobody is
// signed in.
func TestRepoLiveReadsWithPersonToken(t *testing.T) {
	t.Parallel()
	t.Run("signed in", func(t *testing.T) {
		t.Parallel()
		site, app, browser, ts, _ := personSite(t)
		if code, page := getHX(t, browser, site.URL+"/r/acme/app/live"); code != http.StatusOK {
			t.Fatalf("live: %d %s", code, page)
		}
		app.live.WG.Wait()
		if p, _ := ts.whoRead("/repos/acme/app/pulls"); !p {
			t.Fatalf("the live poll didn't read with the person's token: %v", ts.seen())
		}
	})
	t.Run("nobody signed in", func(t *testing.T) {
		t.Parallel()
		site, app, _ := mergeSite(t)
		ts := seeTokens(t, app)
		if code, page := getHX(t, site.Client(), site.URL+"/r/acme/app/live"); code != http.StatusOK {
			t.Fatalf("live: %d %s", code, page)
		}
		app.live.WG.Wait()
		if p, i := readBy(ts); p != 0 || i == 0 {
			t.Fatalf("person reads %d, installation reads %d, want the installation's only: %v", p, i, ts.seen())
		}
	})
}

// roundBook is the review rounds kept per task (web.TaskRoundStore), as
// the database keeps them: rounds since the last reset.
type roundBook struct {
	mu       sync.Mutex
	reviews  map[string]map[string]bool // task → review IDs since its reset
	labelled map[string]bool
	resetBy  map[string]string
	err      error
}

func newRoundBook() *roundBook {
	return &roundBook{reviews: map[string]map[string]bool{}, labelled: map[string]bool{}, resetBy: map[string]string{}}
}

// set gives task n rounds.
func (b *roundBook) set(task string, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reviews[task] = map[string]bool{}
	for i := range n {
		b.reviews[task][fmt.Sprintf("old-%d", i)] = true
	}
}

func (b *roundBook) RecordTaskRounds(_ context.Context, _ string, rounds []store.TaskRound) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	for _, r := range rounds {
		if b.reviews[r.Task] == nil {
			b.reviews[r.Task] = map[string]bool{}
		}
		b.reviews[r.Task][r.ReviewID] = true
	}
	return nil
}

func (b *roundBook) TaskRounds(_ context.Context, _ string, tasks []string) (map[string]store.TaskRoundState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	out := map[string]store.TaskRoundState{}
	for _, t := range tasks {
		if n := len(b.reviews[t]); n > 0 {
			out[t] = store.TaskRoundState{Task: t, Rounds: n, Labelled: b.labelled[t], Last: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
		}
	}
	return out, nil
}

func (b *roundBook) TasksSetAside(ctx context.Context, repo string, most, limit int) ([]store.TaskRoundState, error) {
	b.mu.Lock()
	var tasks []string
	for t := range b.reviews {
		tasks = append(tasks, t)
	}
	b.mu.Unlock()
	got, err := b.TaskRounds(ctx, repo, tasks)
	var out []store.TaskRoundState
	for _, s := range got {
		if s.Rounds >= most && len(out) < limit {
			out = append(out, s)
		}
	}
	return out, err
}

func (b *roundBook) ResetTaskRounds(_ context.Context, _, task, by string, _ time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	delete(b.reviews, task)
	delete(b.labelled, task)
	b.resetBy[task] = by
	return nil
}

func (b *roundBook) MarkTaskRoundsLabelled(_ context.Context, _, task string, _ time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.labelled[task] = true
	return nil
}

func (b *roundBook) rounds(task string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.reviews[task])
}

// plainIssues are three tasks with their own files, #50 the oldest.
const plainIssues = `[
{"number":50,"title":"One","body":"Paths: a/x.go","author_association":"MEMBER","created_at":"2026-11-25T08:00:00Z"},
{"number":51,"title":"Two","body":"Paths: b/x.go","author_association":"MEMBER","created_at":"2026-11-25T08:01:00Z"},
{"number":52,"title":"Three","body":"Paths: c/x.go","author_association":"MEMBER","created_at":"2026-11-25T08:02:00Z"}]`

// roundsSite is taskSite (as octo with perm) with plainIssues and the
// review rounds kept in book, #50 set aside after 3 rounds.
func roundsSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *roundBook) {
	t.Helper()
	srv, app, c, _ := taskSite(t, perm, plainIssues, config.IdeasAsk)
	book := newRoundBook()
	book.set("#50", 3)
	app.TaskRounds = book
	app.Router.Holds = app.Holds()
	return srv, app, c, book
}

// #316: a task set aside after 3 review rounds isn't handed out (another
// is), and the queue shows it waiting for a person. Only a person signed
// in on the pages with write access hands it out again: an access key or
// a reader can't, nor can anyone for a task that isn't set aside; then
// next_task hands it out.
func TestHandOutAgain(t *testing.T) {
	t.Parallel()
	srv, app, c, book := roundsSite(t, "write")
	ctx := context.Background()
	res, err := app.Router.Next(ctx, "acme/app", "octo/b1")
	if err != nil || res.Task == nil || res.Task.Ref != "#51" {
		t.Fatalf("next_task: %+v %v, want #51 while #50 is set aside", res, err)
	}
	if w := waitsFor(t, app, "#50"); w != route.ReviewRoundsWaits {
		t.Fatalf("#50 waits for %q", w)
	}
	const path = "/r/acme/app/tasks/hand-out-again"
	// A key, not a person.
	if code, _, body := postAgentsForm(t, c, srv.URL, path, "tok", url.Values{"task": {"#50"}}); code != http.StatusForbidden || !strings.Contains(body, "Only a person") {
		t.Fatalf("with a key: %d %q", code, body)
	}
	// Not set aside, or no task named.
	if code, _, body := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#52"}}); code != http.StatusConflict || !strings.Contains(body, "isn't set aside") {
		t.Fatalf("not set aside: %d %q", code, body)
	}
	if code, _, _ := postAgentsForm(t, c, srv.URL, path, "", url.Values{}); code != http.StatusUnprocessableEntity {
		t.Fatalf("no task: %d", code)
	}
	// The save fails: it stays set aside.
	book.mu.Lock()
	book.err = errors.New("db down")
	book.mu.Unlock()
	if code, _, body := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#50"}}); code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again") {
		t.Fatalf("db down: %d %q", code, body)
	}
	book.mu.Lock()
	book.err = nil
	book.mu.Unlock()
	if book.rounds("#50") != 3 {
		t.Fatal("a refused press reset the count")
	}
	if code, _, body := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#50"}}); code != http.StatusSeeOther {
		t.Fatalf("hand it out again: %d %q", code, body)
	}
	if book.rounds("#50") != 0 || book.resetBy["#50"] != "octo" {
		t.Fatalf("after: %d rounds, reset by %q", book.rounds("#50"), book.resetBy["#50"])
	}
	res, err = app.Router.Next(ctx, "acme/app", "octo/b2")
	if err != nil || res.Task == nil || res.Task.Ref != "#50" {
		t.Fatalf("next_task after: %+v %v, want #50", res, err)
	}
}

// A person without write access, or with no database kept, can't hand a
// task out again.
func TestHandOutAgainRefused(t *testing.T) {
	t.Parallel()
	srv, _, c, book := roundsSite(t, "read")
	const path = "/r/acme/app/tasks/hand-out-again"
	if code, _, body := postAgentsForm(t, c, srv.URL, path, "", url.Values{"task": {"#50"}}); code != http.StatusForbidden || !strings.Contains(body, "can hand a task out again") {
		t.Fatalf("read access: %d %q", code, body)
	}
	if book.rounds("#50") != 3 {
		t.Fatal("a reader reset the count")
	}
	srv2, app2, c2, _ := roundsSite(t, "write")
	app2.TaskRounds = nil
	if code, _, body := postAgentsForm(t, c2, srv2.URL, path, "", url.Values{"task": {"#50"}}); code != http.StatusServiceUnavailable || !strings.Contains(body, "no database") {
		t.Fatalf("no database: %d %q", code, body)
	}
}

// A task set aside after too many review rounds is a Today › Needs you item
// that says "Needs a person or a split: 3 review rounds"; with write access
// (CanHandOut) it has the one action "Hand it out again", without it only a
// line saying who can (#321).
func TestNeedsYouSetAsideTask(t *testing.T) {
	t.Parallel()
	app, _ := boardServer(t)
	why := dispatch.ReviewRoundsWhy("#40", 3, 812)
	items := []stuck.Item{{Kind: stuck.Held, Ref: "acme/app", Since: time.Now().Add(-time.Hour), Why: why, Fix: "Read the reviews on #812. Then fix it yourself, split #40 into smaller tasks, or hand it out again so agents try once more."}}
	lines := stuckLines(changeLinks{Web: "https://github.com"}, "acme/app", items)
	if len(lines) != 1 || lines[0].SetAside != "#40" || lines[0].Rounds != 3 {
		t.Fatalf("set-aside item not read: %+v", lines)
	}
	if other := stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.Held, Why: "Paused."}}); other[0].SetAside != "" {
		t.Fatalf("another hold read as a set-aside task: %+v", other)
	}
	for _, can := range []bool{true, false} {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", liveData{Repo: "acme/app", Stuck: lines, CanHandOut: can})
		got := rec.Body.String()
		if !strings.Contains(got, "Needs a person or a split: 3 review rounds") || !strings.Contains(got, `href="https://github.com/acme/app/issues/40"`) {
			t.Errorf("can %v: no set-aside line:\n%s", can, got)
		}
		if has := strings.Contains(got, `action="/r/acme/app/tasks/hand-out-again"`) && strings.Contains(got, ">Hand it out again</button>") && strings.Contains(got, `name="task" value="#40"`); has != can {
			t.Errorf("can %v: Hand it out again shown = %v:\n%s", can, has, got)
		}
		if has := strings.Contains(got, "can hand it out again here"); has == can {
			t.Errorf("can %v: note about who can = %v", can, has)
		}
	}
}

// Cards saved earlier say their "ago" and "left" at the time the page or
// /live answer is built, not when they were read (#4708).
func TestLiveAgoWordsFollowTheClock(t *testing.T) {
	t.Parallel()
	read := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	d := liveData{LastAt: read.Add(-5 * time.Minute), Working: []working{{Lease: lease.Lease{Granted: read.Add(-10 * time.Minute), Expires: read.Add(2 * time.Hour)}}}}
	d.agoWords(read)
	if !strings.Contains(d.LastAgo, "\uE001"+"5 minutes ago\uE002") || !strings.Contains(d.Working[0].Since, "\uE001"+"10 minutes ago\uE002") {
		t.Fatalf("when read: %q, %q", d.LastAgo, d.Working[0].Since)
	}
	cached := d
	d.agoWords(read.Add(time.Hour))
	if !strings.Contains(d.LastAgo, "hour") || !strings.Contains(d.Working[0].Since, "hour") || d.Working[0].Left != "1 h left" {
		t.Fatalf("an hour on: %q, %q, %q", d.LastAgo, d.Working[0].Since, d.Working[0].Left)
	}
	if !strings.Contains(cached.Working[0].Since, "10 minutes ago") {
		t.Error("the cached card was changed in place")
	}
}

// #4496: a roles change reads as what the launcher started before and,
// when it does, whose approvals now count.
func TestEventTextLauncherRoles(t *testing.T) {
	t.Parallel()
	for detail, want := range map[string]string{
		"l-1 (pasted planner, ): was builder" + rolesCountsOther:         "carol changed the roles of a planner launcher (was builder), so the reviewer's approvals of its pull requests now count",
		"l-1 (pasted planner+reviewer, ): was planner" + rolesCountsSelf: "carol changed the roles of a planner and reviewer launcher (was planner), so its approvals now count",
		"l-1 (pasted planner, ): was reviewer" + rolesCountsMaybe:        "carol changed the roles of a planner launcher (was reviewer), so reviewer approvals may now count",
		"l-1 (pasted builder+reviewer, ): was builder":                   "carol changed the roles of a builder and reviewer launcher (was builder)",
		"l-1 (pasted builder+reviewer, )":                                "carol changed the roles of a builder and reviewer launcher",
	} {
		e := events.Event{Kind: events.LauncherRolesChanged, Agent: "carol", Launcher: "l-1", Detail: detail}
		if got := eventText(e); got != want {
			t.Errorf("%q: %q, want %q", detail, got, want)
		}
	}
}

// #5307: Mergepace undoing a merge by itself, and not undoing one, read as
// what happened, with the revert's number or the reason.
func TestEventTextAutoRevert(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		e    events.Event
		want string
	}{
		{events.Event{Kind: events.AutoReverted, PR: 7, Detail: "51"}, "Mergepace undid #7: it broke main. #51 reverts it"},
		{events.Event{Kind: events.AutoRevertSkipped, PR: 7, Detail: "#9 merged after #7, so Mergepace didn't undo #7 by itself."}, "Mergepace didn't undo #7: #9 merged after #7, so Mergepace didn't undo #7 by itself."},
		{events.Event{Kind: events.AutoRevertSkipped, Detail: "Mergepace couldn't tell which pull request's merge broke main, so it undid nothing."}, "Mergepace didn't undo the merge that broke main: Mergepace couldn't tell which pull request's merge broke main, so it undid nothing."},
	} {
		if got := eventText(c.e); got != c.want {
			t.Errorf("%s: %q, want %q", c.e.Kind, got, c.want)
		}
	}
}

// Accept on a held task's page (#5320) reads in the timeline with the
// person's login.
func TestEventTextTaskAccepted(t *testing.T) {
	t.Parallel()

	got := eventText(events.Event{Kind: events.TaskAccepted, Agent: "octo", Task: "#41"})
	if want := "octo accepted #41 after it was edited"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// #5269: Stuck now's questions carry their options and the recommended
// one, read from the whole question line; a line whose options can't be
// read (a marker written twice, or none kept) gives none.
func TestAskedOfFillsOptions(t *testing.T) {
	t.Parallel()
	at := time.Now()
	a := askedOf(route.Question{Ref: "#448", At: at, Line: "which way?", URL: "https://x/1", NotTask: true,
		FullLine: "Needs a person: which way? Options: (1) keep it (2) drop it Recommended: (2)"})
	if a.Ref != "#448" || !a.Since.Equal(at) || a.Line != "which way?" || a.Link != "https://x/1" || !a.NotTask ||
		!slices.Equal(a.Options, []string{"keep it", "drop it"}) || a.Recommended != 2 {
		t.Fatalf("got %+v", a)
	}
	for _, line := range []string{"Needs a person: q? Options: (1) like (2) above (2) b", ""} {
		if a := askedOf(route.Question{Ref: "#1", FullLine: line}); a.Options != nil || a.Recommended != 0 {
			t.Errorf("%q: options %q %d, want none", line, a.Options, a.Recommended)
		}
	}
}
