package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// CI stopped on the head dates from the first time Mergepace saw it stopped
// there (#966): a later decision on the same head keeps that time, and a
// stop after CI moved again is a new one.
func TestCIStoppedFirstSeen(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	clock := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return clock }
	decide := func(ci string) mergeAnswer {
		t.Helper()
		h.mu.Lock()
		h.ci = ci
		h.mu.Unlock()
		app.forgetMerge("acme/app")
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		app.keepAnswer(ans)
		return ans
	}
	if ans := decide("success"); !ans.ciStoppedAt.IsZero() {
		t.Fatalf("green: stopped since %v", ans.ciStoppedAt)
	}
	first := clock
	if ans := decide("cancelled"); !ans.ciStoppedAt.Equal(first) {
		t.Fatalf("stopped: since %v, want %v", ans.ciStoppedAt, first)
	}
	clock = clock.Add(time.Hour)
	if ans := decide("stale"); !ans.ciStoppedAt.Equal(first) {
		t.Fatalf("an hour later: since %v, want the first time it was seen (%v)", ans.ciStoppedAt, first)
	}
	if ans := decide("success"); !ans.ciStoppedAt.IsZero() {
		t.Fatalf("run again and green: stopped since %v", ans.ciStoppedAt)
	}
	clock = clock.Add(time.Hour)
	if ans := decide("cancelled"); !ans.ciStoppedAt.Equal(clock) {
		t.Fatalf("stopped again: since %v, want %v", ans.ciStoppedAt, clock)
	}
	// Events drop the kept decision just before the next one (a review
	// or comment webhook, a status, changed rules): the time stays.
	first = clock
	clock = clock.Add(time.Hour)
	app.queueCheck("acme/app", 42)
	app.dropHeadAnswers("acme/app", "abc123")
	app.dropAnswers("acme/app")
	if _, _, ok := app.keptDecision("acme/app", 42); ok {
		t.Fatal("the kept decision should be dropped")
	}
	if ans := decide("stale"); !ans.ciStoppedAt.Equal(first) {
		t.Fatalf("after a webhook: since %v, want the first time it was seen (%v)", ans.ciStoppedAt, first)
	}
}

// #1537 item 1: while only starts are paused, Rules shows admins a Resume
// starts button beside the note; it resumes starts in one press. Anyone
// else, a key, or an access check that fails is refused (fail closed).
func TestResumeStartsButton(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	press := func(bearer string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/resume-starts", nil)
		req.Header.Set("Origin", srv.URL)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}

	for _, perm := range []string{"write", "outage"} {
		set(perm)
		if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, `id="starts-paused"`) || strings.Contains(b, "Resume starts</button>") {
			t.Fatalf("%s: want the note without the button:\n%s", perm, b)
		}
		if code, b := press(""); code == http.StatusSeeOther || !app.Settings.For("acme/app").StartsPaused {
			t.Fatalf("%s resumed starts: %d %s", perm, code, b)
		}
	}
	set("admin")
	if code, _ := press("tok"); code != http.StatusForbidden || !app.Settings.For("acme/app").StartsPaused {
		t.Fatalf("a key on the page address: %d", code)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, `action="/r/acme/app/resume-starts"`) || !strings.Contains(b, "Resume starts</button>") {
		t.Fatalf("an admin isn't offered Resume starts:\n%s", b)
	}
	if code, b := press(""); code != http.StatusSeeOther || app.Settings.For("acme/app").StartsPaused {
		t.Fatalf("admin resuming starts: %d %s", code, b)
	}
	resumed := 0
	for _, e := range app.Events.Recent("acme/app", 50) {
		if e.Kind == events.LaunchResumed && e.Agent == "octo" {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatalf("%d launch_resumed events by octo, want 1", resumed)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); strings.Contains(b, `id="starts-paused"`) {
		t.Fatal("the note is still shown after resuming")
	}
	// Pressing it again changes and records nothing.
	if code, _ := press(""); code != http.StatusSeeOther {
		t.Fatalf("second press: %d", code)
	}
}

// #2083: the pull request's author is left out by account ID too: an
// approval or verdict by an account with the author's ID doesn't count,
// whatever its login, whether the ID is the review's own or the
// write-access lookup's.
func TestAuthorLeftOutByID(t *testing.T) {
	t.Parallel()

	approves := func(login string, id int) string {
		return fmt.Sprintf(`[{"state":"APPROVED","commit_id":"abc123","user":{"login":%q,"id":%d},"submitted_at":"2026-11-01T11:00:00Z"}]`, login, id)
	}
	verdict := `[{"body":"Review on abc123: Approve","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}]`
	cases := []struct {
		name                            string
		authorID, headByID, committerID int64
		reviews, comments               string
		want                            int
	}{
		{"another person", 4, 0, 0, approves("lead", 0), `[]`, 1},
		{"the author's ID from the lookup", 9, 0, 0, approves("lead", 0), `[]`, 0},
		{"the review's own author ID", 4, 0, 0, approves("lead", 4), `[]`, 0},
		{"a verdict by the author's ID", 9, 0, 0, `[]`, verdict, 0},
		{"a verdict by another person", 4, 0, 0, `[]`, verdict, 1},
		// The head commit's author and committer, by ID (#2083).
		{"the head author's ID from the lookup", 4, 9, 0, approves("lead", 0), `[]`, 0},
		{"the review's own ID is the head committer's", 4, 0, 6, approves("lead", 6), `[]`, 0},
		{"the head committer's ID from the lookup", 4, 0, 9, approves("lead", 0), `[]`, 0},
		{"a verdict by the head author's ID", 4, 9, 0, `[]`, verdict, 0},
		{"head author and committer are other people", 4, 7, 8, approves("lead", 0), `[]`, 1},
	}
	for _, c := range cases {
		_, app, h := mergeSite(t)
		h.perm, h.authorID, h.reviews, h.comments = "write", c.authorID, c.reviews, c.comments
		h.headByID, h.committerID = c.headByID, c.committerID
		f, err := app.prFacts(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(f.Reviewers) != c.want {
			t.Errorf("%s: Reviewers = %v, want %d", c.name, f.Reviewers, c.want)
		}
	}

	// A trusted reviewer account that isn't a bot, with the author's ID.
	_, app, h := mergeSite(t)
	cfg := app.Settings.Base
	cfg.Merge.Reviewers = []string{"lead"}
	app.Settings = &settings.Store{Base: cfg}
	h.perm, h.authorID, h.reviews = "write", 9, approves("lead", 0)
	if f, err := app.prFacts(context.Background(), "acme/app", 42); err != nil || len(f.Reviewers) != 0 {
		t.Errorf("trusted account with the author's ID: Reviewers = %v (%v), want none", f.Reviewers, err)
	}
}

// A pull request on a branch without an agent's prefix, by an account
// that isn't an agent's, still counts as opened by an agent for opened_by
// when an agent claimed its task through Mergepace (#1674): anyone can name
// a branch, so more agents is stricter. The same goes for outside_paths,
// which looks only at an agent's pull request, and for a task of any
// source. Saved claims that can't be read count as an agent's (fail
// closed); without the saved log the recent claims decide. The claims count
// whatever the lines ask: more than opened_by depends on them.
func TestOpenedByCountsClaimedTask(t *testing.T) {
	t.Parallel()

	agentLine := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Agents", When: mergerule.Cond{OpenedBy: mergerule.ByAgent}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1},
	}
	personLine := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "People", When: mergerule.Cond{OpenedBy: mergerule.ByPerson}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1},
	}
	outsideLine := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Outside", When: mergerule.Cond{OutsidePaths: true}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1},
	}
	noLine := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Docs", When: mergerule.Cond{OnlyIn: []string{"docs/**"}}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.People, People: 1},
	}
	down := errors.New("database down")
	for _, c := range []struct {
		name   string
		policy mergerule.Policy
		task   string // the task it closes ("": #7)
		recent bool   // the task's claim is among the recent events
		saved  bool   // the task's claim is in the saved log
		noLog  bool   // no saved log (TaskClaims nil)
		err    error  // the saved log can't be read
		fork   bool
		agent  bool // want ByAgent
		rule   int  // want the rule line that matches (0: the default)
		reads  int  // want saved-log reads
	}{
		{name: "claimed recently, agent line", policy: agentLine, recent: true, agent: true, rule: 1},
		{name: "claimed recently, person line", policy: personLine, recent: true, agent: true, rule: 0},
		{name: "claim saved, agent line", policy: agentLine, saved: true, agent: true, rule: 1, reads: 1},
		{name: "no claim, agent line", policy: agentLine, agent: false, rule: 0, reads: 1},
		{name: "no claim, person line", policy: personLine, agent: false, rule: 1, reads: 1},
		{name: "saved claims unreadable", policy: personLine, err: down, agent: true, rule: 0, reads: 1},
		{name: "no saved log, no recent claim", policy: personLine, noLog: true, agent: false, rule: 1},
		{name: "no saved log, recent claim", policy: personLine, noLog: true, recent: true, agent: true, rule: 0},
		{name: "a fork stays a person's", policy: agentLine, recent: true, fork: true, agent: false, rule: 0},
		{name: "no line asks who opened it", policy: noLine, saved: true, agent: true, rule: 0, reads: 1},
		{name: "claimed recently, outside line", policy: outsideLine, recent: true, agent: true, rule: 1},
		{name: "claim saved, outside line", policy: outsideLine, saved: true, agent: true, rule: 1, reads: 1},
		{name: "no claim, outside line", policy: outsideLine, agent: false, rule: 0, reads: 1},
		// Read once for whose it is, once for which task it is for.
		{name: "a tracker's task", policy: agentLine, task: "LIN-482", saved: true, agent: true, rule: 1, reads: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.task == "" {
				c.task = "#7"
			}
			_, app, h := mergeSite(t)
			h.mu.Lock()
			h.ref, h.author, h.body = "fix-login", "mallory", "Closes "+c.task
			if c.fork {
				h.headRepo = `{"full_name":"mallory/app"}`
			}
			h.mu.Unlock()
			st := settings.From("acme/app", app.Settings.Base)
			p := c.policy
			st.Merge, st.UpdatedAt = &p, time.Now()
			if err := app.Settings.Set(st); err != nil {
				t.Fatal(err)
			}
			claim := events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: c.task}
			if c.recent {
				app.Events.Add(claim)
			}
			var mu sync.Mutex
			reads := 0
			app.TaskClaims = func(_ context.Context, repo string, tasks []string) ([]events.Event, error) {
				mu.Lock()
				reads++
				mu.Unlock()
				if c.err != nil {
					return nil, c.err
				}
				if c.saved && slices.Contains(tasks, c.task) {
					return []events.Event{claim}, nil
				}
				return nil, nil
			}
			if c.noLog {
				app.TaskClaims = nil
			}
			f, err := app.prFacts(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			if f.ByAgent != c.agent {
				t.Errorf("by agent %v, want %v", f.ByAgent, c.agent)
			}
			if d := p.Decide(f); d.Rule != c.rule {
				t.Errorf("rule %d (%s), want %d", d.Rule, d.Why, c.rule)
			}
			mu.Lock()
			defer mu.Unlock()
			if reads != c.reads {
				t.Errorf("saved claims read %d times, want %d", reads, c.reads)
			}
		})
	}
}
