package web

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
)

// keepDecision keeps ans as pull request ans.PR's decision, as a decision
// does (the page reads it, never the code host).
func keepDecision(app *Server, ans mergeAnswer) {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.answers.put(ans.Repo, ans.PR, keptAnswer{ans: ans, at: time.Now()})
}

// heldPage is the page at path of a site whose cards hold pull, whose
// history is evs and whose code host never answers: everything the page
// shows comes from saved facts.
func heldPage(t *testing.T, path string, evs []events.Event, pull overviewPull, ans *mergeAnswer) string {
	t.Helper()
	srv, app, _, browser := signedInMergeSite(t)
	app.Why = fakeWhy{evs: evs}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{pull}}})
	if ans != nil {
		keepDecision(app, *ans)
	}
	blockReads(t, app)
	browser.Timeout = 30 * time.Second
	code, body := whyPage(t, browser, srv.URL, path)
	if code != http.StatusOK {
		t.Fatalf("%s: %d\n%s", path, code, body)
	}
	return body
}

// #1807: a pull request held for a review says why in one sentence, with
// the file outside its task, as its kept decision saved it; with nothing
// kept it says what it waits for, as before.
func TestTaskPageSaysWhyItIsHeld(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7}}
	pull := overviewPull{Number: 7, Title: "A page", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseReviewAgent, State: "In review"}
	held := "It also changes src/app.py, which isn't in its task. A reviewer must say that's fine."
	ans := mergeAnswer{Repo: "acme/app", PR: 7, Head: "abc", Decision: mergerule.Decision{Rule: 4, Name: mergerule.LineOutside,
		Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Held: held}}
	body := heldPage(t, "/r/acme/app/pr/7", evs, pull, &ans)
	inOrder(t, body, "<h1>A page</h1>", "It needs an approval. "+held)

	body = heldPage(t, "/r/acme/app/pr/7", evs, pull, nil)
	if strings.Contains(body, "src/app.py") {
		t.Fatalf("a reason with nothing kept:\n%s", body)
	}
	ans.Allowed = true
	body = heldPage(t, "/r/acme/app/pr/7", evs, pull, &ans)
	if strings.Contains(body, "src/app.py") {
		t.Fatalf("a reason for a decision that allows it:\n%s", body)
	}
}

// #1807: changes asked show the first line of what the reviewer asked, as
// their words (outside text, shown as text), who is at it and a link to the review.
func TestTaskPageSaysWhatTheReviewerAsked(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7}}
	pull := overviewPull{Number: 7, Title: "A page", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseChangesAsked, State: "Changes asked",
		Next: overviewNext(stats.PhaseChangesAsked, mergeAnswer{}, "", false)}
	ans := mergeAnswer{Repo: "acme/app", PR: 7, Head: "abc", changesAsked: true, changesAskedLine: "Test the <empty> list"}
	body := heldPage(t, "/r/acme/app/pr/7", evs, pull, &ans)
	inOrder(t, body, `id="task-action"`, "The reviewer asks", "“Test the <empty> list”", "An agent fixes it next.",
		`href="https://github.com/acme/app/pull/7" rel="noopener noreferrer">Read the review on GitHub</a>`)

	// Nothing kept: changes asked, with no words of anyone's.
	body = heldPage(t, "/r/acme/app/pr/7", evs, pull, nil)
	inOrder(t, body, `id="task-action"`, "Changes asked", "A reviewer asked for changes. An agent fixes it next.", "Read the review on GitHub")
	if strings.Contains(body, "The reviewer asks") {
		t.Fatalf("quotes a reviewer with nothing kept:\n%s", body)
	}

	// A fix nobody is started for says what holds it instead.
	pull.Next = "A person decides: the agent gave it back twice."
	body = heldPage(t, "/r/acme/app/pr/7", evs, pull, &ans)
	if !strings.Contains(body, "A person decides: the agent gave it back twice.") || strings.Contains(body, "An agent fixes it next.") {
		t.Fatalf("who is at it:\n%s", body)
	}
}

// #1807: a pull request's history holds only what happened to it; another
// pull request of the same task is one line, and its merge and close are not
// this one's.
func TestTaskPageHistoryIsItsOwn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 40},
		{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, Task: "#41", PR: 40},
		{At: at.Add(2 * time.Hour), Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: at.Add(3 * time.Hour), Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 8},
		{At: at.Add(4 * time.Hour), Repo: "acme/app", Kind: events.PRClosed, Task: "#41", PR: 8},
	}
	pull := overviewPull{Number: 7, Title: "A page", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseTests, State: "Tests running"}
	body := heldPage(t, "/r/acme/app/pr/7", evs, pull, nil)
	inOrder(t, body, "What happened", "#40 did this task and merged.", "Pull request opened", "#8 was closed without merging.")
	if n := strings.Count(body, "Pull request opened"); n != 2 { // the story and the raw log
		t.Errorf("%d pull requests opened in its history, want its own", n)
	}
	if strings.Contains(body, ">Merged<") && strings.Contains(body, "Merged: it is on main.") || strings.Contains(body, "Closed without merging<") {
		t.Errorf("another pull request's merge or close is this one's:\n%s", body)
	}
}

// #1807: a closed pull request the kept cards still hold as waiting for a
// person asks for nothing.
func TestTaskPageClosedAsksForNothing(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PRClosed, Task: "#41", PR: 7},
	}
	pull := overviewPull{Number: 7, Title: "A page", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseReviewPeople, Needs: "needs 1 person", Tasks: []int{41}}
	for _, path := range []string{"/r/acme/app/pr/7", "/r/acme/app/task/%2341"} {
		body := heldPage(t, path, evs, pull, nil)
		for _, w := range []string{"Needs you", "Review it on GitHub", "Approve on GitHub", "not checked yet", `id="task-action"`} {
			if strings.Contains(body, w) {
				t.Errorf("%s: a closed pull request shows %q", path, w)
			}
		}
		if !strings.Contains(body, "Closed without merging.") {
			t.Errorf("%s doesn't say it was closed:\n%s", path, body)
		}
	}
}

// #1807: a title that the saved event, the task's set-aside line or its
// queued row knows is the page's title, not "no title yet".
func TestTaskTitleFromWhatIsKnown(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		pr   int
		p    taskPlace
		evs  []events.Event
	}{
		{"set aside", 0, taskPlace{SetAside: &stuckLine{Title: "Fix sign-in"}}, nil},
		{"queued", 0, taskPlace{Queued: &route.Queued{Task: route.Task{Ref: "#37", Title: "Fix sign-in"}}}, nil},
		{"an event about its pull request", 9, taskPlace{}, []events.Event{{At: at, Kind: events.PROpened, PR: 9, Title: "Fix sign-in"}}},
	} {
		if got := taskTitle("#37", tc.pr, tc.p, tc.evs, nil); got != "Fix sign-in" {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
	if got := taskTitle("#37", 9, taskPlace{}, []events.Event{{At: at, Kind: events.PROpened, PR: 8, Title: "Another"}}, nil); got != "A task with no title yet, #37" {
		t.Errorf("another pull request's title: %q", got)
	}
}

// #1807: the first line of a review is plain text on one line: the verdict
// line, marks and rules left out, cut with "…".
func TestReviewLine(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 60)
	for _, tc := range []struct{ body, want string }{
		{"Review on abc123: Request changes\n\n**Test the empty list** in `list.go`.", "Test the empty list in list.go."},
		{"## Findings\n- one", "Findings"},
		{"---\n> Please   add\ta test", "Please add a test"},
		{"Review on abc: Request changes", ""},
		{"", ""},
		{long, strings.TrimSpace(long[:reviewLineMax-1]) + "…"},
	} {
		if got := reviewLine(tc.body); got != tc.want {
			t.Errorf("reviewLine(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}
