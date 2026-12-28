package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// #192: the task page puts a task and its pull request on one page: the
// title, its state pill, the step track (the Work board's columns, with
// times), "What happened" in plain words and the "For engineers" fold,
// from the saved events and Today's cards as kept. Engineer words show
// only inside the fold.
func TestTaskPageShowsTaskAndPullRequest(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	app.Why = fakeWhy{evs: []events.Event{
		{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: "#41"},
		{At: at.Add(26 * time.Minute), Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: at.Add(30 * time.Minute), Repo: "acme/app", Kind: events.CIFailed, PR: 7},
	}}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{
		{Number: 7, Title: "Handle organizations that have no owner", Link: "https://github.com/acme/app/pull/7", Phase: stats.PhaseTests, State: "Tests running"},
	}}})
	for _, path := range []string{"/r/acme/app/task/%2341", "/r/acme/app/pr/7"} {
		code, body := whyPage(t, browser, srv.URL, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d", path, code)
		}
		inOrder(t, body, ">Back to Work</a>", "Task #41 · Pull request #7", "<h1>Handle organizations that have no owner</h1>",
			"Opened on GitHub, waiting for tests. Tests running.", `class="ui-pill ok">Moving`,
			`<li class="mp-step done">`, "Up next", `<li class="mp-step done">`, "Working", `<time datetime="2026-11-26T10:00:00Z">`,
			`<li class="mp-step now here" aria-current="step">`, "Pull request", "for ", `<li class="mp-step next">`, "Review", "Merged",
			`href="https://github.com/acme/app/pull/7" rel="noopener noreferrer">Open on GitHub</a>`, "What happened", "Started by octo/builder-a", "Pull request opened", `<li class="mp-event hold">`, "Tests failed",
			"For engineers", "Pull request:</span> #7", "Checks:</span> Tests running")
		if !strings.Contains(body, `aria-label="Steps: Up next done, Working done, Pull request happening now, Review not started, Merging not started, Merged not started."`) {
			t.Errorf("%s: the step track has no words for screen readers", path)
		}
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s: %d h1", path, n)
		}
		if w := shownWords(body); len(w) != 0 {
			t.Errorf("%s shows %q outside the fold", path, w)
		}
		if !strings.Contains(body, taskUndoLater) || strings.Contains(body, "/undo/7") {
			t.Errorf("%s: an open pull request says Undo comes once merged, with no button", path)
		}
	}
}

// A pull request's page says what it waits for, not what its column on Work
// says of the others: a draft waits to be marked ready, and one whose tests
// fail isn't waiting for tests.
func TestTaskPageSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	opened := app.Now().Add(-20 * time.Second)
	app.Why = fakeWhy{evs: []events.Event{
		{At: opened, Repo: "acme/app", Kind: events.PROpened, PR: 7},
		{At: opened, Repo: "acme/app", Kind: events.PROpened, PR: 8},
		{At: opened, Repo: "acme/app", Kind: events.PROpened, PR: 9},
	}}
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{
		{Number: 7, Title: "A page", Phase: stats.PhaseDraft, State: "Draft"},
		{Number: 8, Title: "A fix", Phase: stats.PhaseTestsFailed, State: "Tests failing"},
		{Number: 9, Title: "A clash", Phase: stateConflict, State: "Conflicts with main", Next: "It can't merge until main is merged into its branch."},
	}}})
	_, draft := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	inOrder(t, draft, "Opened on GitHub. Draft: it waits until it is marked ready for review.", `class="ui-pill">Draft<`, "just started")
	_, failing := whyPage(t, browser, srv.URL, "/r/acme/app/pr/8")
	inOrder(t, failing, "Opened on GitHub. Tests failing: the agent fixes them.", `class="ui-pill warn">Waiting`)
	_, clash := whyPage(t, browser, srv.URL, "/r/acme/app/pr/9")
	inOrder(t, clash, "Opened on GitHub. Conflicts with main. It can't merge until main is merged into its branch.", `class="ui-pill warn">Waiting`)
	for _, body := range []string{draft, failing, clash} {
		if strings.Contains(body, "waiting for tests") || strings.Contains(body, "for just started") {
			t.Errorf("says it waits for tests, or \"for just started\":\n%s", body)
		}
	}
}

// #192: a question shows the agent's words, its answer buttons for a
// person who may answer, and "Write my own answer"; pressing an answer
// goes through the answer handler as on Today (the question label comes
// off, as the person) and comes back to the task page.
func TestTaskPageAnswersAQuestion(t *testing.T) {
	t.Parallel()
	srv, app, c, fake, _, host := answerSite(t, "write", optionsLine)
	seedComputed(t, app)
	_, body := get(t, c, srv.URL+"/r/acme/app/task/%23448")
	body = html.UnescapeString(body)
	inOrder(t, body, `class="ui-pill bad">Needs you`, `id="task-action"`, "The agent asks", "“which way?”",
		"Recommended: (2) drop it", "(1) keep it", `href="https://github.com/acme/app/issues/448#issuecomment-1" rel="noopener noreferrer">Write my own answer</a>`)
	form := strings.Index(body, `<form method="post" action="/r/acme/app/questions/answer" class="ui-act">`)
	if form < 0 || !strings.Contains(body[form:], `name="back" value="/r/acme/app/task/%23448"`) {
		t.Fatalf("no answer form coming back to the page:\n%s", body)
	}
	app.Now = func() time.Time { return time.Date(2026, 12, 22, 23, 30, 0, 0, time.UTC) }
	code, loc, msg := postNoFollow(t, c, srv.URL, "/r/acme/app"+answerPath, url.Values{"ref": {"#448"}, "option": {"2"}, "text": {"drop it"}, "back": {"/r/acme/app/task/%23448"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/task/%23448?answered=1" {
		t.Fatalf("answer: %d %q\n%s", code, loc, msg)
	}
	if got := host.took(); len(got) != 1 || got[0] != "acme/app|448|Answer (owner, 2026-12-22): drop it|needs-answer|octo|token" {
		t.Fatalf("answer calls: %q, want the label taken off as octo", got)
	}
	if fake.count() != 1 {
		t.Fatalf("recorded %+v", fake.rows)
	}

	// A reader sees the question and where to answer it, no buttons.
	srv, app, c, _, _, _ = answerSite(t, "read", optionsLine)
	seedComputed(t, app)
	_, body = get(t, c, srv.URL+"/r/acme/app/task/%23448")
	body = html.UnescapeString(body)
	if !strings.Contains(body, "“which way?”") || !strings.Contains(body, "Write my own answer") || strings.Contains(body, "/questions/answer") {
		t.Fatalf("a reader's page:\n%s", body)
	}
}

// #192: Allow and Hand out again on the task page post to their own
// handlers, with the same checks, and come back to the page.
func TestTaskPageAllowAndHandOutComeBack(t *testing.T) {
	t.Parallel()
	srv, app, c, book := heldSite(t, "write")
	app.AllowTask = book.allow
	seedComputed(t, app)
	_, body := get(t, c, srv.URL+"/r/acme/app/task/%2350")
	at := strings.Index(body, `<form method="post" action="/r/acme/app/tasks/allow" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(body[at:], `name="back" value="/r/acme/app/task/%2350"`) || !strings.Contains(body, "Waits for you to allow it") {
		t.Fatalf("no Allow on the page:\n%s", body)
	}
	code, loc, msg := postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/allow", url.Values{"task": {"#50"}, "back": {"/r/acme/app/task/%2350"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/task/%2350" {
		t.Fatalf("allow: %d %q\n%s", code, loc, msg)
	}
	srv2, app2, c2, _ := heldSite(t, "read")
	seedComputed(t, app2)
	if _, b := get(t, c2, srv2.URL+"/r/acme/app/task/%2350"); strings.Contains(b, "tasks/allow") {
		t.Fatalf("Allow shown to a reader:\n%s", b)
	}

	// Hand out again on a task set aside after too many review rounds.
	srv, app, c, _ = roundsSite(t, "write")
	if res, err := app.Router.Next(context.Background(), "acme/app", "octo/b1"); err != nil || res.Task == nil {
		t.Fatalf("next_task: %+v %v", res, err)
	}
	d, _ := app.computeLive(context.Background(), "acme/app")
	d.Stuck = stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.Held, Ref: "acme/app", Since: time.Now().Add(-time.Hour), Why: "#50 had 3 review rounds (the last on #812), so it is set aside."}})
	seedCards(app, d)
	_, body = get(t, c, srv.URL+"/r/acme/app/task/%2350")
	at = strings.Index(body, `<form method="post" action="/r/acme/app/tasks/hand-out-again" class="ui-act"><input type="hidden" name="task" value="#50">`)
	if at < 0 || !strings.Contains(body[at:], `name="back" value="/r/acme/app/task/%2350"`) {
		t.Fatalf("no Hand out again on the page:\n%s", body)
	}
	code, loc, msg = postNoFollow(t, c, srv.URL, "/r/acme/app/tasks/hand-out-again", url.Values{"task": {"#50"}, "back": {"/r/acme/app/task/%2350"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/task/%2350" {
		t.Fatalf("hand out again: %d %q\n%s", code, loc, msg)
	}
}

// #192: Follow on the task page follows its pull request, as on Rules, and
// comes back to the page; once followed it reads "Following ✓".
func TestTaskPageFollow(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	seedCards(app, liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{{Number: 42, Title: "Faster sign-in", Phase: stats.PhaseTests}}}})
	_, body := get(t, c, srv.URL+"/r/acme/app/pr/42")
	if !strings.Contains(body, `action="/r/acme/app/follow"`) || !strings.Contains(body, `name="back" value="/r/acme/app/pr/42"`) || !strings.Contains(body, ">Follow</button>") {
		t.Fatalf("no Follow:\n%s", body)
	}
	if !strings.Contains(body, "You are told on each change, under Needs you.") {
		t.Fatalf("Follow doesn't say what it does:\n%s", body)
	}
	code, loc, msg := postNoFollow(t, c, srv.URL, "/r/acme/app/follow", url.Values{"pr": {"42"}, "back": {"/r/acme/app/pr/42"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/pr/42" {
		t.Fatalf("follow: %d %q\n%s", code, loc, msg)
	}
	if fs, _ := st.Follows(context.Background(), 1, time.Now()); len(fs) != 1 || fs[0].PR != 42 {
		t.Fatalf("follows %+v", fs)
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/pr/42"); !strings.Contains(body, "Following ✓") || !strings.Contains(body, `action="/r/acme/app/unfollow"`) || strings.Contains(body, "You are told on each change") {
		t.Fatalf("not following:\n%s", body)
	}
}

// #192: the page's first byte comes from saved data: with the code host
// never answering, it shows the frame and "Reading…" and asks again; a
// held task's text (read from the code host) loads behind the page.
func TestTaskPageFirstByteFromSavedData(t *testing.T) {
	t.Parallel()
	srv, app, _, _, browser := acceptSite(t, "write", "Do it.")
	blockReads(t, app)
	browser.Timeout = 30 * time.Second
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341")
	if code != http.StatusOK || !strings.Contains(body, "<h1>A task with no title yet, #41</h1>") || !strings.Contains(body, "Reading…") ||
		!strings.Contains(body, `hx-get="/r/acme/app/task/%2341" hx-trigger="load delay:3s"`) {
		t.Fatalf("no frame with Reading…: %d\n%s", code, body)
	}
	if !strings.Contains(body, `hx-get="/r/acme/app/task/%2341/held" hx-trigger="load"`) || strings.Contains(body, "Edited by") {
		t.Fatalf("the held part isn't loaded behind the page:\n%s", body)
	}
}

// #192: a press comes back only to a task or pull request page of the same
// repository, made again from its parts.
func TestTaskBackPath(t *testing.T) {
	t.Parallel()
	for back, want := range map[string]string{
		"/r/acme/app/task/%2341":         "/r/acme/app/task/%2341",
		"/r/acme/app/task/LIN-482":       "/r/acme/app/task/LIN-482",
		"/r/acme/app/pr/7":               "/r/acme/app/pr/7",
		"/r/acme/app/pr/07":              "",
		"/r/acme/app/pr/0":               "",
		"/r/acme/app/pr/7/x":             "",
		"/r/acme/other/pr/7":             "",
		"/r/acme/app/today":              "",
		"//evil.example/r/acme/app/pr/7": "",
		"https://evil.example/":          "",
		"/r/acme/app/task/%00":           "",
		"work":                           "",
		"":                               "",
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"back": {back}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		got, ok := taskBackPath(r, "acme/app")
		if got != want || ok != (want != "") {
			t.Errorf("back %q: got %q %v, want %q", back, got, ok, want)
		}
	}
}

// #192: where a task and its pull request are, as the Work board places
// them; the question or set-aside line makes it need a person.
func TestPlaceTask(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	d := liveData{Repo: "acme/app",
		Over:  overview{Pulls: []overviewPull{{Number: 7, Phase: stats.PhaseReviewAgent}, {Number: 8, Phase: stats.PhaseReady}}},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: stuck.NeedsAnswer, Ref: "#42", Why: "#42 has waited 3 h for an answer: Move them or freeze them?"}}},
	}
	if p := placeTask(d, "#41", 7, now); !p.Found || p.Step != colReview || p.State != ui.StateHold || p.Pull == nil {
		t.Errorf("in review: %+v", p)
	}
	if p := placeTask(d, "", 8, now); p.Step != colMerging {
		t.Errorf("ready: %+v", p)
	}
	p := placeTask(d, "#42", 0, now)
	if !p.Found || p.Step != colUpNext || p.State != ui.StateStop || p.Ask == nil || questionWords(*p.Ask) != "Move them or freeze them?" {
		t.Errorf("question: %+v", p)
	}
	if p := placeTask(d, "#99", 0, now); p.Found {
		t.Errorf("unknown task placed: %+v", p)
	}
}

// #337: a number Mergepace has nothing about answers 404 (the page stays),
// but only after a finished read of both the history and the board found
// nothing. Still reading, a history that can't be read and a server with no
// history all stay 200.
func TestTaskPageUnknownPullRequestIs404(t *testing.T) {
	t.Parallel()
	const path = "/r/acme/app/pr/99"
	cases := []struct {
		name string
		why  WhyStore
		seed bool
		want int
	}{
		{"nothing saved, board read", fakeWhy{}, true, http.StatusNotFound},
		{"board still being read", fakeWhy{}, false, http.StatusOK},
		{"history can't be read", fakeWhy{err: context.DeadlineExceeded}, true, http.StatusOK},
		{"no history kept", nil, true, http.StatusOK},
		{"history has it", fakeWhy{evs: []events.Event{{At: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), Repo: "acme/app", Kind: events.PROpened, PR: 99}}}, true, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, browser := signedInMergeSite(t)
			if tc.why != nil {
				app.Why = tc.why
			}
			if tc.seed {
				seedCards(app, liveData{Repo: "acme/app"})
			}
			code, body := whyPage(t, browser, srv.URL, path)
			if code != tc.want {
				t.Fatalf("%d, want %d", code, tc.want)
			}
			if tc.want == http.StatusNotFound && (!strings.Contains(body, "Nothing saved about it yet") || !strings.Contains(body, ">Back to Work</a>")) {
				t.Errorf("the 404 page lost its content:\n%s", body)
			}
		})
	}
}

// #337: a signed-out call to a JSON address says to sign in, not that a
// session ended; the status stays 401.
func TestSignedOutJSONSaysToSignIn(t *testing.T) {
	t.Parallel()
	srv, _, _, _ := signedInMergeSite(t)
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(srv.URL + "/r/acme/app/report.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 1024)
	for n, _ := resp.Body.Read(buf); n > 0; n, _ = resp.Body.Read(buf) {
		b.Write(buf[:n])
	}
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(b.String(), msgSignInAgain) || strings.Contains(b.String(), "session has ended") {
		t.Fatalf("%d %q", resp.StatusCode, b.String())
	}
}

// #839: a closed pull request's task that is free again, or worked on by
// another agent, says where it is now with one line about the pull request;
// the closed pull request's own page shows no step waiting or moving, even
// when the kept cards still hold it.
func TestTaskPageClosedPullRequestSaysWhereTheTaskIs(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 25},
		{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PRClosed, Task: "#41", PR: 25},
	}
	stale := overviewPull{Number: 25, Title: "Faster sign-in", Phase: stats.PhaseReviewAgent, State: "In review"}
	cases := []struct {
		name string
		d    liveData
		want []string
		not  []string
	}{
		{"free again", liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{stale}},
			Queue: []route.Queued{{Task: route.Task{Ref: "#41", Title: "Faster sign-in"}}}},
			[]string{"Its pull request #25 was closed without merging."}, []string{">Closed<"}},
		{"held by another agent", liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{stale}},
			Status: route.Status{Taken: []route.TakenTask{{Task: "#41", Title: "Faster sign-in", HeldBy: "other"}}}},
			[]string{"Its pull request #25 was closed without merging.", "Taken by other"}, []string{">Closed<"}},
		{"nowhere", liveData{Repo: "acme/app", Over: overview{Pulls: []overviewPull{stale}}},
			[]string{"Closed without merging.", ">Closed<"}, []string{"mp-step hold", "mp-step now", "Its pull request #25"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, browser := signedInMergeSite(t)
			app.Why = fakeWhy{evs: evs}
			seedCards(app, tc.d)
			paths := []string{"/r/acme/app/task/%2341"}
			if tc.name == "nowhere" {
				paths = append(paths, "/r/acme/app/pr/25")
			}
			for _, path := range paths {
				code, body := whyPage(t, browser, srv.URL, path)
				if code != http.StatusOK {
					t.Fatalf("%s: %d", path, code)
				}
				for _, w := range tc.want {
					if !strings.Contains(body, w) {
						t.Errorf("%s lacks %q:\n%s", path, w, body)
					}
				}
				for _, w := range tc.not {
					if strings.Contains(body, w) {
						t.Errorf("%s shows %q", path, w)
					}
				}
			}
		})
	}
}

// #839: a task nobody heard of answers 404 after a finished read, and
// neither page offers Follow then; while the board is still being read it
// answers as before.
func TestTaskPageUnknownTaskIs404(t *testing.T) {
	t.Parallel()
	for _, seed := range []bool{true, false} {
		srv, app, _, browser := signedInMergeSite(t)
		app.Why = fakeWhy{}
		if seed {
			seedCards(app, liveData{Repo: "acme/app"})
		}
		code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/nope")
		want := http.StatusOK
		if seed {
			want = http.StatusNotFound
		}
		if code != want {
			t.Errorf("seeded %v: %d, want %d", seed, code, want)
		}
		if strings.Contains(body, ">Follow</button>") {
			t.Errorf("seeded %v: offers Follow", seed)
		}
	}
	srv, app, c, _ := notifySite(t)
	app.Why = fakeWhy{}
	seedCards(app, liveData{Repo: "acme/app"})
	if code, body := get(t, c, srv.URL+"/r/acme/app/pr/99"); code != http.StatusNotFound || strings.Contains(body, ">Follow</button>") {
		t.Errorf("unknown pull request: %d, Follow offered: %v", code, strings.Contains(body, ">Follow</button>"))
	}
}

// "What happened" names the tests that failed, from what was saved, as
// text only; an older failure with nothing saved, or saved names that
// can't be read, read "Tests failed" as before (#26).
func TestTaskPageNamesFailedTests(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	st := newMemFailedNames(
		events.FailedRun{PR: 7, Run: "CI", At: at.Add(30*time.Minute + time.Second), Names: []string{"TestX", "TestY", "TestZ"}, Count: 3},
		events.FailedRun{PR: 7, Run: "Lint", At: at.Add(50 * time.Minute), Names: []string{"<b>lint</b>"}, Count: 1, Jobs: true},
	)
	settleBackground(t, app)
	app.Why = fakeWhy{evs: []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: at.Add(10 * time.Minute), Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "CI"},
		{At: at.Add(30 * time.Minute), Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "CI"},
		{At: at.Add(50 * time.Minute), Repo: "acme/app", Kind: events.CIFailed, PR: 7, Detail: "Lint"},
	}}
	app.Launch.Store = st
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	inOrder(t, body, "What happened", "Pull request opened", "Tests failed", "CI finished and a test failed.",
		"Tests failed: TestX and 2 more", "CI finished and 3 tests failed: TestX, TestY and TestZ.",
		"Tests failed: <b>lint</b>", "CI finished and the job <b>lint</b> failed.")
	resp, err := browser.Get(srv.URL + "/r/acme/app/pr/7")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(raw), "<b>lint</b>") || !strings.Contains(string(raw), "&lt;b&gt;lint&lt;/b&gt;") {
		t.Error("a job's name is shown as HTML, not as text")
	}

	st.mu.Lock()
	st.fail = true
	st.mu.Unlock()
	_, body = whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if strings.Contains(body, "Tests failed:") || !strings.Contains(body, "Tests failed") {
		t.Error("without the saved names, a failure doesn't read as before")
	}
}

// The task page has one line naming the files attached to the task, from
// what was saved when it was handed out, as text only; nothing when none
// were saved or they can't be read (#1261).
func TestTaskPageNamesAttachedFiles(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	st := newMemAttached(attachments.Saved{Task: "#41", At: at, Author: attachments.Writer,
		Files: []attachments.File{{Name: "login.png", Kind: attachments.Picture}, {Name: "<b>spec</b>.docx", Kind: attachments.Word}}})
	settleBackground(t, app)
	app.Why = fakeWhy{evs: []events.Event{
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: at, Repo: "acme/app", Kind: events.PROpened, Task: "#42", PR: 8},
	}}
	app.Launch.Store = st
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341")
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	inOrder(t, body, "Where it is", "2 files: login.png, <b>spec</b>.docx", attachments.PageNote, "What happened")
	resp, err := browser.Get(srv.URL + "/r/acme/app/task/%2341")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(raw), "<b>spec</b>") {
		t.Error("a file's name is shown as HTML, not as text")
	}
	if _, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2342"); strings.Contains(body, attachments.PageNote) {
		t.Error("a task with nothing saved shows a files line")
	}
	st.mu.Lock()
	st.fail = true
	st.mu.Unlock()
	if code, body := whyPage(t, browser, srv.URL, "/r/acme/app/task/%2341"); code != http.StatusOK || strings.Contains(body, "login.png") {
		t.Errorf("with the saved files unreadable: %d, line shown: %v", code, strings.Contains(body, "login.png"))
	}
}
