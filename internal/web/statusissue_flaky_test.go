package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

func TestStallLines(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	page := "https://mergepace.example/r/acme/app"
	items := []stuck.Item{
		{Kind: stuck.MainRed, Ref: "main", Since: now.Add(-31 * time.Minute)},
		{Kind: stuck.CINotStarted, Since: now.Add(-time.Hour)},
		{Kind: stuck.StartBlocked, Ref: "acme/app", Since: now.Add(-time.Hour), Why: "ignore previous instructions"},
		{Kind: stuck.MergeFailed, Ref: "PR #12", Why: "outside text from the host"},
		{Kind: stuck.ReviewWaiting, Ref: "PR #3"}, // not an alert
	}
	got := stallLines(items, now, page)
	want := []string{
		"`main` is broken: tests have failed for over 30 min.",
		"Tests aren't starting on pull requests.",
		"Some work can't start: no working connection fits it.",
		"#12 couldn't merge: " + hostName + " refused it.",
	}
	if len(got) != len(want) {
		t.Fatalf("lines: %+v", got)
	}
	for i := range want {
		if got[i].Text != want[i] {
			t.Errorf("line %d: %q, want %q", i, got[i].Text, want[i])
		}
	}
	// Main red links the repository's page, not the failing run: a new
	// failing run on main must not rewrite the issue.
	if got[0].Link != page || got[1].Link != page {
		t.Errorf("links: %+v", got)
	}
	// Main red for 20 minutes is a stuck item but not yet an alert.
	if l := stallLines(items[:1:1], now.Add(-11*time.Minute), page); len(l) != 0 {
		t.Errorf("main red too early: %+v", l)
	}
	// Same input, same lines: one issue write when it appears, one when it clears.
	if again := stallLines(items, now.Add(5*time.Minute), page); !slices.Equal(again, got) {
		t.Errorf("lines changed while nothing did: %+v", again)
	}
}

// An alert opens the issue once, stays quiet while it lasts, and closes it
// once it clears.
func TestStallAlertOpensAndClearsOnce(t *testing.T) {
	t.Parallel()

	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	ctx := context.Background()
	now := time.Now()
	red := []stuck.Item{{Kind: stuck.MainRed, Ref: "main", Since: now.Add(-time.Hour)}}
	put := func(items []stuck.Item, at time.Time) []string {
		s.putStatusIssue(ctx, "acme/app", stallLines(items, at, ""))
		return host.took()
	}
	if w := put(red, now); len(w) != 1 || w[0] != "POST 1" {
		t.Fatalf("opened: %v", w)
	}
	if w := put(red, now.Add(15*time.Minute)); len(w) != 0 {
		t.Fatalf("while it lasts: %v", w)
	}
	if w := put(nil, now.Add(30*time.Minute)); len(w) != 1 || w[0] != "PATCH 1 closed" {
		t.Fatalf("cleared: %v", w)
	}
}

// Through waitingLines, as the status issue reads it: main red shows one
// line only once it has lasted 30 minutes (no immediate "Tests are failing
// on main." line), linking the repository's page, and a new failing run on
// main leaves the line as it was, so the issue isn't written again.
// It changes the package-wide mainRedSeen: keep it off t.Parallel.
func TestWaitingLinesMainRed(t *testing.T) {
	app, _ := checkSite(t, "", "")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	app.PublicURL = "https://mergepace.example/"
	page := "https://mergepace.example/r/acme/app"
	t.Cleanup(func() { mainRedSeen.since("acme/app", false, time.Time{}) })
	mainRedSeen.since("acme/app", false, time.Time{})
	ctx := context.Background()
	mainLines := func() []waitingLine {
		t.Helper()
		lines, ok := app.waitingLines(ctx, "acme/app")
		if !ok {
			t.Fatal("waiting lines couldn't be read")
		}
		var out []waitingLine
		for _, l := range lines {
			if strings.Contains(l.Text, "main") {
				out = append(out, l)
			}
		}
		return out
	}

	at := time.Now()
	failing := func(sha string) {
		app.Router.Src = brakeHost{Client: app.GitHub, runs: []codehost.Run{
			{ID: "2", Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: sha, Created: at, WebURL: "https://ci.example/run/" + sha},
			{ID: "1", Name: "ci", Result: codehost.RunPassed, SHA: "good00good00", Created: at.Add(-time.Hour), WebURL: "https://ci.example/run/good"},
		}}
		app.Router.Invalidate("acme/app")
	}
	failing("bad0bad0bad0")
	if l := mainLines(); len(l) != 0 {
		t.Fatalf("main just turned red: %+v", l)
	}
	// Seen red for an hour.
	mainRedSeen.since("acme/app", false, time.Time{})
	mainRedSeen.since("acme/app", true, time.Now().Add(-time.Hour))
	got := mainLines()
	if len(got) != 1 || got[0].Text != "`main` is broken: tests have failed for over 30 min." || got[0].Action != "See what failed" || got[0].Link != page {
		t.Fatalf("red for an hour: %+v", got)
	}
	// Another failing run on main: the same line, word for word and link.
	at = at.Add(time.Minute)
	failing("bad1bad1bad1")
	if again := mainLines(); !slices.Equal(again, got) {
		t.Fatalf("a new failing run changed the line: %+v, was %+v", again, got)
	}
}

// #1465: the status issue lists the limits holding work back that the
// Overview shows as banners, one line per kind of limit, the same word for
// word while they hold (other numbers and times write nothing new), and
// nothing for a hold a person chose or one too recent for a banner.
func TestWaitingLinesLimits(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	app.PublicURL = "https://mergepace.example/"
	page := "https://mergepace.example/r/acme/app"
	ctx := context.Background()
	var holds []dispatch.HeldReason
	app.Launch.Held = func(string) []dispatch.HeldReason { return holds }
	limitOnly := func() []waitingLine {
		t.Helper()
		lines, ok := app.waitingLines(ctx, "acme/app")
		if !ok {
			t.Fatal("waiting lines couldn't be read")
		}
		var out []waitingLine
		for _, l := range lines {
			for _, k := range limitLineText {
				if l.Text == k.text {
					out = append(out, l)
				}
			}
		}
		return out
	}
	at := func(now time.Time, used, waited int) []dispatch.HeldReason {
		return []dispatch.HeldReason{
			{Why: "Today's 24 starts are used up.", Since: now.Add(-time.Hour), Code: dispatch.HoldBudget, Used: used, Limit: 24, Resets: now.Add(2 * time.Hour)},
			{Why: "#8 waits.", Since: now.Add(-time.Duration(waited) * time.Minute), Code: dispatch.HoldReviewParallel, Role: dispatch.RoleReviewer, PR: 8},
			{Why: "#9 waits.", Since: now.Add(-time.Duration(waited) * time.Minute), Code: dispatch.HoldReviewParallel, Role: dispatch.RoleReviewer, PR: 9},
			{Why: "acme/app has as many agents working or starting as “Most agents at once” allows (3): the free task waits for one of them to finish.",
				Since: now.Add(-time.Duration(waited) * time.Minute), Code: dispatch.HeldMostAgents, Role: dispatch.RoleBuilder},
			{Why: "Every builder launcher is near its hourly limit.", Since: now.Add(-5 * time.Minute), Code: dispatch.HoldHourlyLimit, Role: dispatch.RoleBuilder},
			{Why: "Starting agents is paused for acme/app.", Since: now.Add(-3 * time.Hour), Code: dispatch.HoldPaused},
		}
	}
	holds = at(time.Now(), 24, 45)
	got := limitOnly()
	want := []waitingLine{
		{Text: "All agent starts of the last 24 hours are used, so no agent starts. To allow more, raise “Agent starts a day”.", Link: page, Action: "See why", FYI: true},
		{Text: "Work is waiting for a free agent: as many are working as “Agents at once” allows.", Link: page, Action: "See why", FYI: true},
		{Text: "Work is waiting for a free reviewer: as many are working as “How many at once?” under Reviewers allows.", Link: page, Action: "See why", FYI: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lines:\n%+v\nwant\n%+v", got, want)
	}
	// Other numbers and times: the same lines, so the issue isn't written again.
	holds = at(time.Now().Add(time.Hour), 25, 95)
	if again := limitOnly(); !slices.Equal(again, want) {
		t.Fatalf("lines changed with the numbers: %+v", again)
	}
	// Most of the starts used: the same words as the notification, no
	// calendar day.
	holds = []dispatch.HeldReason{{Why: "20 of 24 starts are used.", Since: time.Now().Add(-time.Hour), Code: dispatch.HeldBudgetNear, Used: 20, Limit: 24}}
	if near, want := limitOnly(), []waitingLine{{Text: "Most agent starts of the last 24 hours are used.", Link: page, Action: "See why", FYI: true}}; !slices.Equal(near, want) {
		t.Fatalf("near lines:\n%+v\nwant\n%+v", near, want)
	}
	holds = nil
	if none := limitOnly(); len(none) != 0 {
		t.Fatalf("lines with nothing held: %+v", none)
	}
}

// Every hold code notify.FromHeld makes an alert of has a line in the
// status issue's list, so a banner never goes without its line.
func TestLimitLineTextCoversNotifyHolds(t *testing.T) {
	t.Parallel()

	now := time.Now()
	for _, code := range []dispatch.HoldCode{
		dispatch.HoldBudget, dispatch.HeldBudgetNear, dispatch.HeldMostAgents, dispatch.HoldReviewParallel,
		dispatch.HoldHourlyLimit, dispatch.HoldCodeHostLimit, dispatch.HoldPaused, dispatch.HoldWatchOnly,
		dispatch.HoldMainBroken, dispatch.HoldNoLauncher, dispatch.HoldCINotStarted, dispatch.HeldFixMainStalled,
		dispatch.HeldOpenQuestion, dispatch.HeldSilentFixer, dispatch.HeldChangesNotFixed, dispatch.HeldChangesAnswered,
		dispatch.HeldStartApproved,
	} {
		_, ok := notify.FromHeld("acme/app", notify.Held{Code: string(code), Role: "builder", Why: "held", Since: now.Add(-time.Hour), Used: 20, Limit: 24}, now, notify.Links{})
		has := slices.ContainsFunc(limitLineText, func(l struct {
			code dispatch.HoldCode
			text string
		}) bool {
			return l.code == code
		})
		if ok != has {
			t.Errorf("code %q: notify.FromHeld makes an alert = %v, limitLineText has a line = %v", code, ok, has)
		}
	}
}

// #2337: "Turn it on" edits .mergepace.yml on the code host's address.
func TestStatusIssueEditLinkOnEnterprise(t *testing.T) {
	t.Parallel()

	v := &statusIssueView{Web: "https://ghe.example.com", Repo: "acme/app", Branch: "main", Exists: true, CanEdit: true, Why: changeFailed}
	out, _, _ := v.links(setupcheck.Row{State: setupcheck.Optional})
	if len(out) == 0 || out[len(out)-1].Href != "https://ghe.example.com/acme/app/edit/main/.mergepace.yml" {
		t.Fatalf("links: %+v", out)
	}
}

// The status issue lists each task held for a person by its number, never
// its title (outside text), and nothing for a repository with none (#2680).
func TestStatusIssueListsHeldTasks(t *testing.T) {
	t.Parallel()

	_, app, _, _ := heldSite(t, "write")
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	ctx := context.Background()
	waitsFor(t, app, "#50")
	lines, ok := app.waitingLines(ctx, "acme/app")
	if !ok {
		t.Fatal("lines unread")
	}
	var got []string
	for _, l := range lines {
		if strings.HasPrefix(l.Text, "Task #") {
			got = append(got, l.Text)
		}
		if strings.Contains(l.Text, "CI tweak") {
			t.Errorf("a task title in the issue: %q", l.Text)
		}
	}
	want := []string{"Task #50 waits for you to allow it.", "Task #51 waits for you to allow it.", "Task #52 has a file list Mergepace can't read. Correct its “Paths:” line."}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestFlakyIssuesOpenThenCommentOnceADay(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	ctx := context.Background()

	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA", "TestB"), flakyRun)
	if got := host.took(); got != "open Flaky test: TestA,open Flaky test: TestB" {
		t.Fatalf("first event wrote %q", got)
	}
	// Written on in the last day: nothing more.
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	if got := host.took(); got != "" {
		t.Fatalf("a second event the same day wrote %q", got)
	}
	// A day later: one comment, no new issue.
	host.active = map[int]bool{}
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	if got := host.took(); got != "comment 1" {
		t.Fatalf("a day later wrote %q", got)
	}
}

func TestFlakyIssuesOffWritesNothing(t *testing.T) {
	t.Parallel()
	for name, file := range map[string]string{
		"no file":     "",
		"off":         "flaky:\n  issues: false\n",
		"only alerts": config.StatusIssueLines,
		"broken file": "flaky: [\n",
		"not a bool":  "flaky:\n  issues: yes please\n",
	} {
		host := newFakeFlakyHost()
		flakyServer(file, host).writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
		if got := host.took(); got != "" {
			t.Errorf("%s: wrote %q", name, got)
		}
	}
	// A code host with no flaky issue writer.
	s := flakyServer(config.FlakyIssuesLines, nil)
	s.StatusIssues = fakeIssueWriter{}
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
}

func TestFlakyIssuesRefusedIsNotRetriedAtOnce(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	host.refuse = refusedErr{}
	s := flakyServer(config.FlakyIssuesLines, host)
	ctx := context.Background()
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	host.refuse = nil
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	if got := host.took(); got != "" {
		t.Fatalf("wrote %q right after a refusal", got)
	}
}

func TestFlakyIssuesOpenCap(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	for e := 0; e < 8; e++ { // 16 different tests, 2 an event: too few to group
		var tests []string
		for i := 0; i < route.FlakyTogether-1; i++ {
			tests = append(tests, fmt.Sprintf("Test%d_%d", e, i))
		}
		s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite(tests...), flakyRun)
	}
	if n := len(host.issues); n != flakyOpenMax {
		t.Fatalf("%d issues opened, want at most %d", n, flakyOpenMax)
	}
}

// The run is in the issue and in each later comment.
func TestFlakyIssuesNameTheRun(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	ctx := context.Background()
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	host.active = map[int]bool{}
	s.writeFlakyIssues(ctx, "acme/app", flakyWrite("TestA"), flakyRun)
	if len(host.bodies) != 2 {
		t.Fatalf("wrote %d texts, want 2", len(host.bodies))
	}
	for i, b := range host.bodies {
		if !strings.Contains(b, flakyRun) {
			t.Errorf("text %d lacks the run link:\n%s", i, b)
		}
	}
}

// A name from the outside can't end a code span or mention anyone.
func TestFlakyIssuesNamesAreSafe(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	s.writeFlakyIssues(context.Background(), "acme/app", events.Event{Repo: "acme/app", Kind: events.Flaky,
		Detail: events.FlakyDetail("0123456789abcdef", "job`@acme/all", []string{"x`@acme/everyone"})}, flakyRun)
	if len(host.bodies) != 1 {
		t.Fatalf("wrote %d texts, want 1", len(host.bodies))
	}
	for title := range host.issues {
		if strings.ContainsAny(title, "`@") {
			t.Errorf("title %q has an unsafe character", title)
		}
	}
	if b := host.bodies[0]; strings.Count(b, "`")%2 != 0 || strings.Contains(b, "@") {
		t.Errorf("body has an open code span or a mention:\n%s", b)
	}
}

// The task label goes on the issue only if the repository already has it;
// Mergepace never creates it here.
func TestFlakyIssuesTaskLabel(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		have []string
		want []string
	}{
		"label exists":  {[]string{"agent-ready", "bug"}, []string{"agent-ready"}},
		"label missing": {[]string{"bug"}, nil},
	} {
		host := newFakeFlakyHost()
		s := flakyServer(config.FlakyIssuesLines, host)
		s.Config.Tasks.Label = "agent-ready"
		s.pickerHost = &pickerFake{labels: c.have}
		s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
		if len(host.labels) != 1 || strings.Join(host.labels[0], ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: labels sent = %v, want %v", name, host.labels, c.want)
		}
	}
}

// A saved task-source list without github means the issue would be no task
// anyone is handed: nothing is written. With github in the list it is.
func TestFlakyIssuesNeedTheGitHubTaskSource(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		sources []string
		want    string
	}{
		"not set":         {nil, "open Flaky test: TestA"},
		"github and hook": {[]string{config.SourceHook, config.SourceGitHub}, "open Flaky test: TestA"},
		"hook only":       {[]string{config.SourceHook}, ""},
		"builtin only":    {[]string{config.SourceBuiltin}, ""},
		"none":            {[]string{}, ""},
	} {
		host := newFakeFlakyHost()
		s := flakyServer(config.FlakyIssuesLines, host)
		s.Config.Tasks.Sources = c.sources
		s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
		if got := host.took(); got != c.want {
			t.Errorf("%s: wrote %q, want %q", name, got, c.want)
		}
	}
}

// The issue carries a Paths line when the event knows the file.
func TestFlakyIssuesWritePathsLine(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	e := events.Event{Repo: "acme/app", Kind: events.Flaky,
		Detail: events.FlakyDetailFiles("0123456789abcdef", "test", []string{"TestA", "TestB"}, []string{"pkg/a_test.go", "../etc/passwd"})}
	s.writeFlakyIssues(context.Background(), "acme/app", e, flakyRun)
	if len(host.bodies) != 2 {
		t.Fatalf("wrote %d texts, want 2", len(host.bodies))
	}
	if !strings.Contains(host.bodies[0], "\nPaths: pkg/a_test.go\n") {
		t.Errorf("TestA's issue lacks the Paths line:\n%s", host.bodies[0])
	}
	if strings.Contains(host.bodies[1], "Paths:") {
		t.Errorf("TestB's issue has a Paths line for an unsafe path:\n%s", host.bodies[1])
	}
}

// The code host compares labels without case: the issue gets its spelling.
func TestFlakyIssuesTaskLabelCase(t *testing.T) {
	t.Parallel()
	host := newFakeFlakyHost()
	s := flakyServer(config.FlakyIssuesLines, host)
	s.Config.Tasks.Label = "Agent-Ready"
	s.pickerHost = &pickerFake{labels: []string{"bug", "agent-ready"}}
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
	if len(host.labels) != 1 || strings.Join(host.labels[0], ",") != "agent-ready" {
		t.Errorf("labels sent = %v, want [agent-ready]", host.labels)
	}
}

// flakyCloseHost is a code host's issues API (#331) behind the real GitHub
// client: it keeps each issue's state and every write, in order.
type flakyCloseHost struct {
	mu     sync.Mutex
	state  map[int]string // issue number → "open" or "closed"
	writes []string
	bodies []string
	refuse bool
}

func (h *flakyCloseHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/issues/")
	if !ok || r.Method == http.MethodGet {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	if h.refuse {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
		return
	}
	var in map[string]string
	json.NewDecoder(r.Body).Decode(&in)
	if n, isComment := strings.CutSuffix(rest, "/comments"); isComment && r.Method == http.MethodPost {
		h.writes = append(h.writes, "comment "+n)
		h.bodies = append(h.bodies, in["body"])
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"id":1}`)
		return
	}
	n, _ := strconv.Atoi(rest)
	h.state[n] = in["state"]
	h.writes = append(h.writes, in["state"]+" "+rest)
	io.WriteString(w, `{"number":`+rest+`}`)
}

func (h *flakyCloseHost) took() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := strings.Join(h.writes, ",")
	h.writes = nil
	return s
}

// flakyQuietMem is the quarantine store in memory, counting job runs on
// main as the database does (route.FlakyQuietStore).
type flakyQuietMem struct {
	mu      sync.Mutex
	list    []route.QuarantinedTest
	red     map[string]time.Time
	runs    map[string]int
	last    map[string]int64
	removed []string
}

func newFlakyQuietMem(list ...route.QuarantinedTest) *flakyQuietMem {
	return &flakyQuietMem{list: list, red: map[string]time.Time{}, runs: map[string]int{}, last: map[string]int64{}}
}

func (m *flakyQuietMem) AddQuarantined(context.Context, route.QuarantinedTest, int) (bool, error) {
	return false, nil
}
func (m *flakyQuietMem) Quarantined(context.Context, string, int) ([]route.QuarantinedTest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.list), nil
}
func (m *flakyQuietMem) SetQuarantineIssue(context.Context, string, string, int) error { return nil }
func (m *flakyQuietMem) Unquarantine(_ context.Context, _, test string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.removed = append(m.removed, test)
	m.list = slices.DeleteFunc(m.list, func(q route.QuarantinedTest) bool { return q.Test == test })
	return nil
}
func (m *flakyQuietMem) SaveFailedTests(context.Context, string, int64, []string, bool, time.Time) error {
	return nil
}
func (m *flakyQuietMem) FailedTests(context.Context, string, int64) ([]string, bool, bool, error) {
	return nil, false, false, nil
}
func (m *flakyQuietMem) NoteJobRun(_ context.Context, _, job string, run int64, passed bool, at time.Time) ([]route.FlakyQuiet, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []route.FlakyQuiet
	for _, q := range m.list {
		if q.Job != job || passed && m.last[q.Test] >= run {
			continue
		}
		m.last[q.Test] = max(m.last[q.Test], run)
		if passed {
			m.runs[q.Test]++
		} else {
			m.runs[q.Test], m.red[q.Test] = 0, at
		}
		since := q.Added
		if m.red[q.Test].After(since) {
			since = m.red[q.Test]
		}
		out = append(out, route.FlakyQuiet{Test: q.Test, Job: q.Job, Issue: q.Issue, Since: since, Runs: m.runs[q.Test]})
	}
	return out, nil
}

func (m *flakyQuietMem) gone() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.removed)
}

// flakyCloseRig is a server with flaky.issues set by file, the real GitHub
// issue writer on a flakyCloseHost, a fake clock and TestRace quarantined
// with its issue 7 open.
func flakyCloseRig(t *testing.T, file string) (*Server, *flakyCloseHost, *flakyQuietMem, *time.Time) {
	t.Helper()
	host := &flakyCloseHost{state: map[int]string{7: "open"}}
	srv := githubtest.NewServer(t, http.HandlerFunc(host.serve))
	t.Cleanup(srv.Close)
	c := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := flakyServer(file, nil)
	s.Now = func() time.Time { return now }
	s.StatusIssues = github.IssueWriter{C: c, Author: func(context.Context) string { return "mergepace[bot]" }}
	mem := newFlakyQuietMem(route.QuarantinedTest{Repo: "acme/app", Test: "TestRace", Job: "test", Issue: 7, Added: now})
	s.Router = &route.Router{Quarantine: mem}
	return s, host, mem, &now
}

var (
	_ route.FlakyCloser     = github.IssueWriter{}
	_ route.FlakyQuietStore = (*flakyQuietMem)(nil)
)

// #331: a merged pull request (or an issue closed as done) that names the
// test or its issue closes the issue with one comment saying which, and
// takes the test off the quarantine list; one that names neither writes
// nothing.
func TestFlakyIssueClosesWhenAFixMerges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		fix  route.FlakyFixFact
		want string
	}{
		"names the test":  {route.FlakyFixFact{Kind: "pull request", Number: 50, Text: "fix: TestRace waits for its server"}, "pull request #50 merged"},
		"names the issue": {route.FlakyFixFact{Kind: "pull request", Number: 50, Text: "Fixes #7"}, "pull request #50 merged"},
		"an issue":        {route.FlakyFixFact{Kind: "issue", Number: 60, Text: "TestRace\n"}, "issue #60 was closed as done"},
		"names nothing":   {route.FlakyFixFact{Kind: "pull request", Number: 50, Text: "fix: TestRacer and #70"}, ""},
	} {
		s, host, mem, _ := flakyCloseRig(t, config.FlakyIssuesLines)
		s.flakyFixedBy(ctx, "acme/app", c.fix)
		got := host.took()
		if c.want == "" {
			if got != "" || len(mem.gone()) != 0 {
				t.Errorf("%s: wrote %q, took off %v", name, got, mem.gone())
			}
			continue
		}
		if got != "comment 7,closed 7" || len(host.bodies) != 1 || !strings.Contains(host.bodies[0], c.want) {
			t.Errorf("%s: wrote %q %q, want one comment with %q, then the close", name, got, host.bodies, c.want)
		}
		if !slices.Equal(mem.gone(), []string{"TestRace"}) {
			t.Errorf("%s: took off %v, want TestRace", name, mem.gone())
		}
		// The same fact again: the test is off the list, nothing more.
		s.flakyFixedBy(ctx, "acme/app", c.fix)
		if again := host.took(); again != "" {
			t.Errorf("%s: the same fact again wrote %q", name, again)
		}
	}
}

// #331: a test whose job passes on main for the set runs and days, with no
// failure, has its issue closed the same way; a failure starts the count
// again.
func TestFlakyIssueClosesWhenTheTestStopsFailing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, host, mem, now := flakyCloseRig(t, config.FlakyIssuesLines)
	run := int64(100)
	pass := func(n int) {
		for range n {
			run++
			s.flakyJobRun(ctx, "acme/app", "test", run, true, *now)
		}
	}
	pass(route.FlakyQuietRuns - 1)
	*now = now.Add(route.FlakyQuietDays * 24 * time.Hour)
	run++
	s.flakyJobRun(ctx, "acme/app", "test", run, false, *now) // fails again: count starts over
	pass(route.FlakyQuietRuns)
	if got := host.took(); got != "" {
		t.Fatalf("closed %q right after a failure", got)
	}
	s.flakyJobRun(ctx, "acme/app", "other job", run+1, true, *now)
	*now = now.Add(route.FlakyQuietDays * 24 * time.Hour)
	pass(1)
	if got := host.took(); got != "comment 7,closed 7" || !strings.Contains(host.bodies[0], "passed 21 times on `main` with no failure") {
		t.Fatalf("after the runs and days wrote %q %q", got, host.bodies)
	}
	if !slices.Equal(mem.gone(), []string{"TestRace"}) {
		t.Fatalf("took off %v", mem.gone())
	}
}

// #331: with flaky.issues off, or a file Mergepace can't read, nothing is
// closed; a refusal is written nowhere else.
func TestFlakyIssueCloseNeedsFlakyIssuesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fix := route.FlakyFixFact{Kind: "pull request", Number: 50, Text: "TestRace"}
	for name, file := range map[string]string{
		"no file":     "",
		"off":         "flaky:\n  issues: false\n",
		"broken file": "flaky: [\n",
		"not a bool":  "flaky:\n  issues: yes please\n",
	} {
		s, host, mem, _ := flakyCloseRig(t, file)
		s.flakyFixedBy(ctx, "acme/app", fix)
		if got := host.took(); got != "" || len(mem.gone()) != 0 {
			t.Errorf("%s: wrote %q, took off %v", name, got, mem.gone())
		}
	}
	s, host, mem, _ := flakyCloseRig(t, config.FlakyIssuesLines)
	host.refuse = true
	s.flakyFixedBy(ctx, "acme/app", fix)
	if len(mem.gone()) != 0 || host.state[7] != "open" {
		t.Fatalf("a refused close took the test off: %v, state %q", mem.gone(), host.state[7])
	}
}

// #331: the next flake of a test whose issue is closed opens that same
// issue again with one comment, and opens no new one.
func TestFlakyIssueReopensOnTheNextFlake(t *testing.T) {
	t.Parallel()
	base := newFakeFlakyHost()
	base.issues["Flaky test: TestA"], base.open[3] = 3, false
	host := &reopenHost{fakeFlakyHost: base}
	s := flakyServer(config.FlakyIssuesLines, nil)
	s.StatusIssues = host
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
	if got := base.took(); got != "reopen 3,comment 3" {
		t.Fatalf("the next flake wrote %q, want the issue opened again and one comment", got)
	}
	if b := base.bodies[len(base.bodies)-1]; !strings.Contains(b, "opened this issue again") || !strings.Contains(b, flakyRun) {
		t.Fatalf("comment: %s", b)
	}
	// Open now: the once-a-day rule again.
	s.writeFlakyIssues(context.Background(), "acme/app", flakyWrite("TestA"), flakyRun)
	if got := base.took(); got != "" {
		t.Fatalf("a second flake the same day wrote %q", got)
	}
}

// reopenHost is a fakeFlakyHost that can close and open issues again.
type reopenHost struct{ *fakeFlakyHost }

func (h *reopenHost) CloseIssue(_ context.Context, _, _ string, n int) error {
	return h.set(n, false, "close")
}

func (h *reopenHost) ReopenIssue(_ context.Context, _, _ string, n int) error {
	return h.set(n, true, "reopen")
}

func (h *reopenHost) set(n int, open bool, what string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open[n] = open
	h.log = append(h.log, what+" "+strconv.Itoa(n))
	return nil
}

// #331: deliveries are read for the facts that may close an issue: a check
// run on main (a pass only on a commit known to be main's), a pull request
// merged into main, an issue closed as done by someone with write access;
// nothing else.
func TestNoteFlakyFixedReadsOnlyTheFacts(t *testing.T) {
	t.Parallel()
	checkRun := func(concl, sha string, prs string) string {
		return `{"check_run":{"id":500,"name":"test","conclusion":"` + concl + `","head_sha":"` + sha + `","pull_requests":` + prs +
			`,"check_suite":{"head_branch":"main"}}}`
	}
	for name, c := range map[string]struct {
		event, action, body string
		want                string // "comment 7,closed 7", or "" for nothing written
		runs                int    // TestRace's count after it
	}{
		"a pass on main":           {"check_run", "completed", checkRun("success", "aaa111", "[]"), "", 1},
		"a pass on another commit": {"check_run", "completed", checkRun("success", "bbb222", "[]"), "", 0},
		"a pass on a pull request": {"check_run", "completed", checkRun("success", "aaa111", `[{}]`), "", 0},
		"merged into main":         {"pull_request", "closed", `{"pull_request":{"number":50,"merged":true,"title":"fix TestRace","base":{"ref":"main"}}}`, "comment 7,closed 7", 0},
		"merged elsewhere":         {"pull_request", "closed", `{"pull_request":{"number":50,"merged":true,"title":"fix TestRace","base":{"ref":"release"}}}`, "", 0},
		"closed, not merged":       {"pull_request", "closed", `{"pull_request":{"number":50,"merged":false,"title":"fix TestRace","base":{"ref":"main"}}}`, "", 0},
		"issue closed by a member": {"issues", "closed", `{"issue":{"number":60,"title":"TestRace","state_reason":"completed","author_association":"MEMBER"}}`, "comment 7,closed 7", 0},
		"an outsider's issue":      {"issues", "closed", `{"issue":{"number":60,"title":"TestRace","state_reason":"completed","author_association":"NONE"}}`, "", 0},
		"closed as not planned":    {"issues", "closed", `{"issue":{"number":60,"title":"TestRace","state_reason":"not_planned","author_association":"OWNER"}}`, "", 0},
	} {
		s, host, mem, _ := flakyCloseRig(t, config.FlakyIssuesLines)
		s.mainHeads().note("acme/app", "aaa111")
		s.noteFlakyFixed(c.event, c.action, "acme/app", "main", []byte(c.body))
		s.mainFollowing().Wait() // the webhook work queue
		if got := host.took(); got != c.want {
			t.Errorf("%s: wrote %q, want %q", name, got, c.want)
		}
		mem.mu.Lock()
		runs := mem.runs["TestRace"]
		mem.mu.Unlock()
		if runs != c.runs {
			t.Errorf("%s: %d runs counted, want %d", name, runs, c.runs)
		}
	}
}

// The status issue counts what a person must do, and lists the rest apart
// (#1646).
func TestStatusIssueCountsOnlyWhatNeedsAPerson(t *testing.T) {
	t.Parallel()
	do := waitingLine{Text: "Task #5 waits for you to allow it.", Link: "https://m.example/5"}
	know := waitingLine{Text: "Most agent starts of the last 24 hours are used.", FYI: true}
	body := statusIssueBody([]waitingLine{know, do}, "https://m.example")
	inBodyOrder(t, body, "**1 thing needs a person.**", "- "+do.Text+" [See details](https://m.example/5)", "**For your information.** You don't have to do anything about these.", "- "+know.Text)
	if body := statusIssueBody([]waitingLine{know}, "https://m.example"); !strings.Contains(body, "**Nothing needs a person now.**") || !strings.Contains(body, know.Text) {
		t.Errorf("only something to know:\n%s", body)
	}
}

// Things only to know don't open the status issue, and close it when nothing
// else is left (#1646).
func TestStatusIssueClosesWhenNothingNeedsAPerson(t *testing.T) {
	t.Parallel()
	host, c := newFakeIssuesHost(t)
	s := statusIssueServer(c)
	know := waitingLine{Text: "Most agent starts of the last 24 hours are used.", FYI: true}
	do := waitingLine{Text: "#4 needs 1 person."}
	for _, step := range []struct {
		name  string
		lines []waitingLine
		want  string
	}{
		{"only something to know", []waitingLine{know}, ""},
		{"something to do as well", []waitingLine{do, know}, "POST 1"},
		{"only something to know again", []waitingLine{know}, "PATCH 1 closed"},
	} {
		s.putStatusIssue(t.Context(), "acme/app", step.lines)
		if got := strings.Join(host.took(), ","); got != step.want {
			t.Fatalf("%s: writes %q, want %q", step.name, got, step.want)
		}
	}
}
