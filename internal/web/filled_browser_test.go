package web

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
)

// filledPages are the pages the browser pass opens on a busy repository.
var filledPages = []phonePage{
	{"Busy Today", "/r/acme/app/today", true},
	{"Busy Work", "/r/acme/app/tasks", true},
	{"Busy task page", "/r/acme/app/task/%2341", true},
	{"Busy task panel", "/r/acme/app/tasks?open=acme/app/task/%2341", true},
}

// filledSite is a test site whose acme/app is busy: long titles, long agent
// and file names, tasks that wait, a question and a long history. An empty
// page hides every layout mistake that needs real words to show.
func filledSite(t *testing.T) string {
	t.Helper()
	app, srv := boardServer(t)
	now := time.Now()
	agent := func(n int) string { return fmt.Sprintf("octo-engineering/builder-strong-s-%010x", n) }
	d := liveData{Repo: "acme/app", CanAllow: true, CanHandOut: true,
		Top:         &overviewCard{Tone: "warn", Facts: factsNeeds, Title: "1 thing needs you"},
		RunningLine: "1 on #297 · 1 on #232",
		Status:      route.Status{Agents: 2, Target: 3, PaceReason: "pull requests take more than twice the target time to merge, so half as many agents can work."},
		Queue: []route.Queued{
			{Task: route.Task{Ref: "#41", Title: "Report \"More\": undone within 7 days, needed a person, agents busy, test minutes"},
				WaitsFor: route.SkipFolderBusy + ": internal/web (2 open): it waits until a pull request there merges"},
			{Task: route.Task{Ref: "#42", Title: "TestAnswersCarryEveryRuleAcrossEveryLevelOfTheWorkspace"}, WaitsFor: "#41"},
		},
		Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.NoMerges, Ref: "acme/app", Since: now.Add(-26 * time.Hour), Why: "Nothing has merged for 26 hours while 3 pull requests are ready."},
			{Kind: stuck.ChangesNotFixed, Ref: "PR #61", Since: now.Add(-4 * time.Hour), Why: "Changes were asked on PR #61 4 hours ago and nobody fixed them."},
			{Kind: stuck.FlakyTest, Ref: "TestExportKeepsTheOrderOfEveryColumnTheCustomerPicked", Since: now.Add(-9 * time.Hour), Why: "It failed, then passed on the same commit."},
			{Kind: stuck.FailingNotFixed, Ref: "PR #60", Since: now.Add(-5 * time.Hour), Why: "Tests fail on PR #60 and nobody fixes them."}}),
		Waits: route.WaitCounts{Ready: 1, AfterTask: 17, Folder: 11, Files: 2, Person: 3}, Folders: []route.FolderLoad{{Folder: "internal/web", Open: 4, Waiting: 11}},
		Merges: []mergeSeen{{PR: 59, At: now.Add(-2 * time.Minute)}, {PR: 58, At: now.Add(-50 * time.Minute)}, {PR: 57, At: now.Add(-29 * time.Hour)}}, MergesKnown: true,
	}
	for i := range 3 {
		d.Working = append(d.Working, working{Title: "", Lease: lease.Lease{Agent: agent(i), Task: fmt.Sprintf("#%d", 50+i),
			Paths: []string{"internal/web/recovery_kept_questions_and_answers_store.go"}, Granted: now.Add(-11 * time.Minute), LastSeen: now}})
	}
	for i, ph := range []string{stats.PhaseTests, stats.PhaseReviewAgent, stats.PhaseReady} {
		d.Over.Pulls = append(d.Over.Pulls, overviewPull{Number: 60 + i, Title: "Today and the digest show the six headline numbers", Phase: ph, ByAgent: true})
	}
	seedCards(app, d)
	var evs []events.Event
	for i := range 9 {
		at := now.Add(time.Duration(i-10) * time.Hour)
		evs = append(evs, events.Event{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: agent(i), Task: "#41"},
			events.Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: events.ClaimExpired, Agent: agent(i), Task: "#41"})
	}
	app.Why = fakeWhy{evs: evs}
	return srv.URL
}

// The busy pages answer, in a person's words: no code word for why a task
// waits, no agent start IDs, and older steps folded.
func TestFilledPagesReadPlainly(t *testing.T) {
	t.Parallel()
	base := filledSite(t)
	for _, p := range filledPages {
		code, body := get(t, noFollow(), base+p.Path)
		if code != 200 {
			t.Fatalf("%s answered %d", p.Name, code)
		}
		if strings.Contains(body, route.SkipFolderBusy) {
			t.Errorf("%s shows the code word %s", p.Name, route.SkipFolderBusy)
		}
	}
	_, work := get(t, noFollow(), base+"/r/acme/app/tasks")
	wantAll(t, work, "Waits for other work in internal/web to merge")
	if strings.Contains(work, "recovery_kept") {
		t.Error("a Work card shows a file name")
	}
	_, task := get(t, noFollow(), base+"/r/acme/app/task/%2341")
	wantAll(t, task, "10 earlier steps", "Started by octo-engineering/builder-strong<")
}

// TestFilledPagesBrowser is TestPhonePassBrowser on the busy site.
func TestFilledPagesBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	browserPass(t, filledSite(t), filledPages)
}

// signedInPages are the pages the browser pass opens signed in, by world of
// TestPressEverything: most of a page shows only to someone who may use it.
var signedInPages = map[string][]phonePage{
	"admin": {
		{"Admin Today", "/r/acme/app/today", true},
		{"Admin Team", "/r/acme/app/agents", true},
		{"Admin Merging", "/r/acme/app/merging", true},
		{"Admin Customize", "/r/acme/app/merging/rules", true},
		{"Admin Settings", "/settings?repo=acme/app", false},
		{"Admin Account", "/settings?open=signin", false},
		{"Admin home", "/", false},
	},
	"workspace admin": {
		{"Workspace Home", "/w/acme", true},
		{"Workspace Defaults", "/w/acme/defaults", true},
		{"Workspace People", "/w/acme/people", true},
		{"Workspace settings", "/w/acme/settings", true},
		{"Workspace groups", "/w/acme?open=group", true},
		{"Workspace default", "/w/acme/defaults?open=approval", true},
		{"Invite someone", "/w/acme/people?open=people", true},
		{"Connected accounts", "/w/acme/settings?open=ws2", true},
	},
}

// TestSignedInPagesBrowser is TestPhonePassBrowser signed in.
func TestSignedInPagesBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	for _, w := range pressWorlds() {
		if pages := signedInPages[w.name]; pages != nil {
			t.Run(w.name, func(t *testing.T) {
				srv, c := w.make(t)
				browserPass(t, srv.URL, pages, "E2E_COOKIE="+cookieLine(srv.URL, c))
			})
		}
	}
}
