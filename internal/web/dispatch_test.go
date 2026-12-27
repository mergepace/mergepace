package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// dispatchHost is a fake git host for the dispatcher's facts.
type dispatchHost struct {
	mu sync.Mutex
	// people: answer a commit's author and committer (CommitPeople;
	// none unless extra names them). Off, the read fails, as it did
	// before the dispatcher read them (#1841).
	people  bool
	red     bool              // main's last run failed
	pulls   []string          // open pull requests, as JSON objects
	merged  []string          // recently closed pull requests, as JSON objects
	issues  []string          // ready issues, as JSON objects
	reviews map[int]string    // pull request → its reviews, as a JSON list
	files   map[int]string    // pull request → its changed files, as a JSON list (default none)
	bodies  map[int]string    // pull request → its description
	counts  map[int]int       // pull request → its head's changed-files count: its detail then names the head (default: no counts)
	notes   map[int]string    // pull request → its conversation comments, as a JSON list
	pages   map[int]string    // pull request → a JSON list served on every page of its comments
	perms   map[string]string // login → its permission on acme/app (none when missing)
	reads   map[string]int    // "reviews", "comments", "permission", "pull", "merged", "open", or a path served from extra → how many reads
	srv     *httptest.Server  // set by newDispatchHost
	app     *Server           // the server under test
	leases  *lease.Store      // its claims
	clock   func() time.Time  // its time
	extra   map[string]string // more paths → bodies
	failing map[string]bool   // "reviews", "comments", "pull", "ci", "questions" (the question label's issues) → answer with a server error
	// ci is a head's check run now: a conclusion, or "" while it runs.
	// A head not listed has one failed run.
	ci map[string]string
	// runs is a head's newest Actions run status (none when not listed).
	runs map[string]string
	// updates are the "pull@head" update-branch calls made; updateStatus is
	// the answer's status for a pull request (default 404: not offered).
	updates      []string
	updateStatus map[int]int
}

var dispatchNow = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func dts(d time.Duration) string { return dispatchNow.Add(d).Format(time.RFC3339) }

func newDispatchHost(t *testing.T) *dispatchHost {
	t.Helper()
	h := &dispatchHost{reviews: map[int]string{}, bodies: map[int]string{}, notes: map[int]string{}, pages: map[int]string{}, perms: map[string]string{}, reads: map[string]int{}, extra: map[string]string{}, failing: map[string]bool{}, ci: map[string]string{}, runs: map[string]string{}}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		p := r.URL.Path
		rest, _ := strings.CutPrefix(p, "/repos/acme/app/pulls/")
		num, numErr := strconv.Atoi(strings.Split(rest, "/")[0])
		switch {
		case r.Method == http.MethodPut && strings.HasSuffix(p, "/update-branch") && numErr == nil:
			var in struct {
				Expected string `json:"expected_head_sha"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			h.updates = append(h.updates, fmt.Sprintf("%d@%s", num, in.Expected))
			st := h.updateStatus[num]
			if st == 0 {
				st = http.StatusNotFound
			}
			w.WriteHeader(st)
			io.WriteString(w, `{"message":"update"}`)
		case p == "/repos/acme/app":
			io.WriteString(w, `{"full_name":"acme/app","default_branch":"main"}`)
		case p == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "all":
			h.reads["merged"]++
			io.WriteString(w, "["+strings.Join(h.merged, ",")+"]")
		case p == "/repos/acme/app/pulls":
			h.reads["open"]++
			io.WriteString(w, "["+strings.Join(h.pulls, ",")+"]")
		case strings.HasSuffix(p, "/files"):
			if list := h.files[num]; list != "" {
				io.WriteString(w, list)
				return
			}
			io.WriteString(w, `[]`)
		case strings.HasSuffix(p, "/reviews") && numErr == nil:
			h.reads["reviews"]++
			if h.failing["reviews"] {
				http.Error(w, "unavailable", http.StatusBadGateway)
				return
			}
			list := h.reviews[num]
			if list == "" || r.URL.Query().Get("page") != "1" {
				list = "[]"
			}
			io.WriteString(w, list)
		case numErr == nil && !strings.Contains(rest, "/"):
			h.reads["pull"]++
			if h.failing["pull"] {
				http.Error(w, "unavailable", http.StatusBadGateway)
				return
			}
			body, ok := h.bodies[num]
			if !ok {
				http.NotFound(w, r)
				return
			}
			sha, extra := "x", ""
			if n, ok := h.counts[num]; ok {
				sha, extra = fmt.Sprintf("h%d", num), fmt.Sprintf(`,"changed_files":%d,"additions":%d,"deletions":0`, n, 10*n)
			}
			fmt.Fprintf(w, `{"number":%d,"state":"open","body":%q,"head":{"ref":"claude/%d-x","sha":%q,"repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}%s}`, num, body, num, sha, extra)
		case strings.HasPrefix(p, "/repos/acme/app/compare/") && h.extra[p] != "":
			// What changed on the base branch (CompareCommits): set in
			// extra by the test that needs it.
			h.reads["compare"]++
			io.WriteString(w, h.extra[p])
		case strings.HasPrefix(p, "/repos/acme/app/commits/") && (strings.HasSuffix(p, "/check-runs") || strings.HasSuffix(p, "/status")) && h.extra[p] != "":
			h.reads[p]++
			io.WriteString(w, h.extra[p])
		// A commit's author and committer (CommitPeople): none unless a
		// test sets them in extra.
		case h.people && strings.HasPrefix(p, "/repos/acme/app/commits/") && !strings.Contains(strings.TrimPrefix(p, "/repos/acme/app/commits/"), "/"):
			h.reads["people"]++
			if b := h.extra[p]; b != "" {
				io.WriteString(w, b)
				return
			}
			io.WriteString(w, `{}`)
		case p == "/repos/acme/app/commits/main/check-runs":
			// The default branch's checks (main's state): its workflow runs
			// below say whether it is red.
			io.WriteString(w, `{"total_count":0,"check_runs":[]}`)
		case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/check-runs"):
			h.reads["ci"]++
			if h.failing["ci"] {
				http.Error(w, "unavailable", http.StatusBadGateway)
				return
			}
			concl, ok := h.ci[strings.Split(strings.TrimPrefix(p, "/repos/acme/app/commits/"), "/")[0]]
			if !ok {
				concl = "failure"
			}
			status := "completed"
			if concl == "" {
				status = "in_progress"
			}
			fmt.Fprintf(w, `{"total_count":1,"check_runs":[{"name":"test","status":%q,"conclusion":%q,"app":{"id":15368}}]}`, status, concl)
		case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/status"):
			io.WriteString(w, `{"state":"pending","total_count":0}`)
		// What a strict CI read (CommitCIFor) reads besides the check runs
		// (#1755), unless a test sets its own in extra: no statuses, no
		// check suite running, no rules and main not protected.
		case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/statuses") && h.extra[p] == "":
			io.WriteString(w, `[]`)
		case strings.HasPrefix(p, "/repos/acme/app/commits/") && strings.HasSuffix(p, "/check-suites") && h.extra[p] == "":
			io.WriteString(w, `{"total_count":0,"check_suites":[]}`)
		case p == "/repos/acme/app/rules/branches/main" && h.extra[p] == "":
			io.WriteString(w, `[]`)
		case p == "/repos/acme/app/branches/main" && h.extra[p] == "":
			io.WriteString(w, `{"name":"main","protected":false}`)
		// The runs the runner wait reads (RunnerWaits): none unless a test
		// sets them in extra.
		case p == "/repos/acme/app/actions/runs" && r.URL.Query().Get("created") != "":
			h.reads["waitruns"]++
			if b := h.extra["waitruns"]; b != "" {
				io.WriteString(w, b)
				return
			}
			io.WriteString(w, `{"workflow_runs":[]}`)
		case p == "/repos/acme/app/actions/runs" && r.URL.Query().Get("head_sha") != "":
			h.reads["runs"]++
			if b, ok := h.extra["runs/"+r.URL.Query().Get("head_sha")]; ok {
				io.WriteString(w, b)
				return
			}
			if st, ok := h.runs[r.URL.Query().Get("head_sha")]; ok {
				fmt.Fprintf(w, `{"workflow_runs":[{"id":2,"status":%q}]}`, st)
				return
			}
			io.WriteString(w, `{"workflow_runs":[]}`)
		case p == "/repos/acme/app/actions/runs" && r.URL.Query().Get("status") == "queued":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		case p == "/repos/acme/app/actions/runs" && h.extra["runs"] != "":
			io.WriteString(w, h.extra["runs"])
		case p == "/repos/acme/app/actions/runs":
			concl := "success"
			if h.red {
				concl = "failure"
			}
			fmt.Fprintf(w, `{"workflow_runs":[{"id":1,"name":"ci","head_branch":"main","event":"push","status":"completed","conclusion":%q,"created_at":"%s"}]}`, concl, dts(-time.Hour))
		case p == "/repos/acme/app/issues":
			if r.URL.Query().Get("labels") == "needs-answer" {
				h.reads["questions"]++
			}
			if h.failing["questions"] && r.URL.Query().Get("labels") == "needs-answer" {
				http.Error(w, "unavailable", http.StatusBadGateway)
				return
			}
			io.WriteString(w, "["+strings.Join(memberIssues(h.issues), ",")+"]")
		case strings.HasPrefix(p, "/repos/acme/app/issues/") && strings.HasSuffix(p, "/comments"):
			h.reads["comments"]++
			if h.failing["comments"] {
				http.Error(w, "unavailable", http.StatusBadGateway)
				return
			}
			n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "/repos/acme/app/issues/"), "/comments"))
			list := h.notes[n]
			if list == "" || r.URL.Query().Get("page") != "1" {
				list = "[]"
			}
			if pg, ok := h.pages[n]; ok {
				list = pg
			}
			io.WriteString(w, list)
		case strings.HasPrefix(p, "/repos/acme/app/collaborators/") && strings.HasSuffix(p, "/permission"):
			h.reads["permission"]++
			login := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/acme/app/collaborators/"), "/permission")
			perm, ok := h.perms[login]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"permission":%q,"user":{"id":1}}`, perm)
		default:
			if strings.HasSuffix(p, "/timeline") {
				h.reads["timeline"]++
			}
			if b, ok := h.extra[p]; ok {
				h.reads[p]++
				io.WriteString(w, b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.srv.Close)
	client := &github.Client{BaseURL: h.srv.URL, HTTP: githubtest.HTTP(h.srv)}
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h.clock = func() time.Time { return dispatchNow }
	app.Now = h.clock
	h.leases, _ = lease.Open("")
	app.Router = &route.Router{Src: client, Leases: h.leases, Config: cfg, Now: h.clock}
	h.app = app
	return h
}

func (h *dispatchHost) set(f func()) {
	h.mu.Lock()
	f()
	h.mu.Unlock()
	h.app.Router.Invalidate("acme/app")
}

func (h *dispatchHost) read(kind string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[kind]
}

func (h *dispatchHost) facts(t *testing.T) dispatch.RepoFacts {
	t.Helper()
	f, err := h.app.RepoFacts(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// answer is a kept decision as the merge rules check makes it.
func answer(pr int, head, ci, kind string, allowed bool) mergeAnswer {
	a := mergeAnswer{Repo: "acme/app", PR: pr, Head: head, CI: ci}
	a.Outcome = mergerule.Outcome{Kind: kind}
	a.Allowed = allowed
	if !allowed {
		a.Needs = "Waiting for a review of this commit."
	}
	return a
}

func TestKeepAnswerStampsWhenDecided(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	a.Checked = dispatchNow.Add(-20 * time.Second) // from decideMerge's short cache
	h.app.keepAnswer(a)
	if _, at, ok := h.app.keptDecision("acme/app", 1); !ok || !at.Equal(a.Checked) {
		t.Fatalf("kept at %v, want %v", at, a.Checked)
	}
}

// memberIssues marks each issue that doesn't say otherwise as opened by a
// member, as GitHub does for people with write access: only such issues,
// or ones labelled by them, are tasks (#1640).
func memberIssues(issues []string) []string {
	out := make([]string, len(issues))
	for i, is := range issues {
		if !strings.Contains(is, `"author_association"`) {
			is = strings.Replace(is, "{", `{"author_association":"MEMBER",`, 1)
		}
		out[i] = is
	}
	return out
}

// bodySource is a git host whose pull requests all have body.
type bodySource struct {
	route.Source
	body string
}

// movingClock makes h's clock (the server's and the router's) one the
// test moves.
func (h *dispatchHost) movingClock() func(time.Duration) {
	var mu sync.Mutex
	at := dispatchNow
	h.clock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return at
	}
	h.app.Now = h.clock
	h.app.Router.Now = h.clock
	return func(d time.Duration) {
		mu.Lock()
		at = at.Add(d)
		mu.Unlock()
	}
}

// labelHost is a GitHub that records the label calls it gets.
type labelHost struct {
	mu    sync.Mutex
	calls []string
}

func (h *labelHost) client(t *testing.T) *github.Client {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.calls = append(h.calls, r.Method+" "+r.URL.Path)
		h.mu.Unlock()
		io.WriteString(w, `[]`)
	}))
	t.Cleanup(gh.Close)
	return &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
}

func (h *labelHost) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.calls...)
}

// roundsServer is a server keeping rounds in book, whose repository's own
// .mergepace.yml is file, labelling through h.
func roundsServer(t *testing.T, book *roundBook, h *labelHost, file string) *Server {
	t.Helper()
	app, err := New(h.client(t), config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.TaskRounds = book
	app.RepoFiles = fakeRepoFiles{file: file, found: file != ""}
	return app
}

// #316: every request for changes the dispatcher acts on is a review round
// of its task (one per review, the fix-main task left out); at "Most review
// rounds" (3 unless changed) the task's request carries what sets it aside,
// and its issue gets agent-needs-person once, only where labels are
// switched on. Rounds that can't be kept start no builder.
func TestDispatchReviewRounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name, file string
		label      bool
	}{
		{"labels off", "", false},
		{"labels on", "tasks:\n  create_label: true\n", true},
	} {
		book, h := newRoundBook(), &labelHost{}
		book.set("#3", 2)
		app := roundsServer(t, book, h, c.file)
		list := []dispatch.ChangeRequest{
			{PR: 9, ReviewID: "r3", ReviewAt: time.Now(), Task: "#3"},
			{PR: 10, ReviewID: "r1", ReviewAt: time.Now(), Task: "#4"},
			{PR: 11, ReviewID: "r9", ReviewAt: time.Now(), Task: "fix-main", FixMain: true},
		}
		app.reviewRounds(ctx, "acme/app", list, nil)
		if list[0].Rounds != 3 || list[0].MaxRounds != 3 || list[1].Rounds != 1 || list[1].MaxRounds != 3 {
			t.Fatalf("%s: %+v", c.name, list[:2])
		}
		if list[2].MaxRounds != 0 || book.rounds("fix-main") != 0 {
			t.Fatalf("%s: the fix-main task was counted: %+v", c.name, list[2])
		}
		want := []string(nil)
		if c.label {
			want = []string{"POST /repos/acme/app/issues/3/labels"}
		}
		if got := h.got(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s: label calls %v, want %v", c.name, got, want)
		}
		// The next run sees the same review: no new round, no new label.
		app.reviewRounds(ctx, "acme/app", list[:1], nil)
		if book.rounds("#3") != 3 || len(h.got()) != len(want) {
			t.Fatalf("%s: run again: %d rounds, calls %v", c.name, book.rounds("#3"), h.got())
		}
		// Handed out again: the label comes off where Mergepace put it.
		app.unlabelSetAside(ctx, "acme/app", "#3")
		if c.label && h.got()[len(h.got())-1] != "DELETE /repos/acme/app/issues/3/labels/agent-needs-person" {
			t.Fatalf("%s: calls %v", c.name, h.got())
		}
	}

	book := newRoundBook()
	book.err = fmt.Errorf("database down")
	app := roundsServer(t, book, &labelHost{}, "")
	list := []dispatch.ChangeRequest{{PR: 9, ReviewID: "r3", Task: "#3"}}
	app.reviewRounds(ctx, "acme/app", list, nil)
	if !list[0].RoundsUnread {
		t.Fatalf("rounds unread: %+v", list[0])
	}
	// No rounds kept at all: nothing is counted or held.
	app.TaskRounds = nil
	list = []dispatch.ChangeRequest{{PR: 9, ReviewID: "r3", Task: "#3"}}
	app.reviewRounds(ctx, "acme/app", list, nil)
	if list[0].RoundsUnread || list[0].MaxRounds != 0 {
		t.Fatalf("no database: %+v", list[0])
	}
}

// headStartsDB is startsDB that also finds starts by head, as *store.DB does.
type headStartsDB struct{ *startsDB }

func (f headStartsDB) HeadStarts(_ context.Context, repo string, heads []string) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []launcher.Start
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && slices.Contains(heads, st.Head) {
			out = append(out, st)
		}
	}
	return out, nil
}

// secondReviewerStore is a store where launcher l-1's run s-000000a1
// approved head of pr, and launcher l-2 started a reviewer run s-000000b2
// for the same head at secondAt (ended when ended is set), for #4323.
func secondReviewerStore(pr int, head string, secondAt time.Time, ended bool) headStartsDB {
	second := launcher.Start{ID: "s-000000b2", Repo: "acme/app", LauncherID: "l-2", Role: launcher.RoleReviewer, Rule: string(dispatch.RuleReview), PR: pr, Head: head, At: secondAt, Result: launcher.ResultSent}
	if ended {
		second.Ended = secondAt.Add(time.Minute)
	}
	db := withLauncherL1(newStartsDB(
		launcher.Start{ID: "s-000000a1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: string(dispatch.RuleReview), PR: pr, Head: head, At: secondAt.Add(-time.Hour), Result: launcher.ResultSent},
		second,
	))
	db.saved["l-2"] = launcher.Launcher{ID: "l-2", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleReviewer, Roles: []launcher.Role{launcher.RoleReviewer}}
	return headStartsDB{db}
}

// #4323: a head one launcher's run approved, while a run of another
// launcher reviews it, is neither held nor waiting: it is being reviewed.
// Once that run ended, it is held as before.
func TestRepoFactsAnotherLauncherReviewingHead(t *testing.T) {
	t.Parallel()

	for _, ended := range []bool{false, true} {
		h := newDispatchHost(t)
		h.set(func() {
			h.pulls = []string{personPull(6, "h6", false, "acme/app")}
			h.extra["/repos/acme/app/issues/6/timeline"] = `[]`
		})
		h.app.keepAnswer(answer(6, "h6", github.ChecksPassing, mergerule.ReviewerAgent, false))
		h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.Approved, PR: 6, Agent: "octo/reviewer-s-000000a1", Detail: "h6", At: dispatchNow.Add(-10 * time.Minute)})
		h.app.Launch.Store = secondReviewerStore(6, "h6", dispatchNow.Add(-5*time.Minute), ended)

		f := h.facts(t)
		if ended {
			if len(f.StartApproved) != 1 || len(f.WaitingReview) != 0 {
				t.Errorf("second run ended: start approved %+v, waiting %+v, want #6 held", f.StartApproved, f.WaitingReview)
			}
			continue
		}
		if len(f.StartApproved) != 0 || len(f.WaitingReview) != 0 {
			t.Errorf("second run working: start approved %+v, waiting %+v, want none", f.StartApproved, f.WaitingReview)
		}
	}
}

// #4393: the dispatcher's facts list the live claims' tasks (in lower
// case), so a fixer refused for another agent's claim waits until it ends,
// and which fix tasks are held for a person (none here: read, not unread).
func TestRepoFactsClaimedAndForPerson(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		h.bodies[1] = "Closes #12"
	})
	f := h.facts(t)
	if f.Claimed == nil || len(f.Claimed) != 0 || f.ForPerson == nil || len(f.ForPerson) != 0 {
		t.Fatalf("no claims: Claimed %v, ForPerson %v; want both read and empty", f.Claimed, f.ForPerson)
	}
	if _, err := h.leases.Grant("acme/app", "builder-2", "LIN-40", []string{"internal/store/repoids.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	if f = h.facts(t); !f.Claimed["lin-40"] || len(f.Claimed) != 1 {
		t.Fatalf("Claimed = %v, want lin-40", f.Claimed)
	}
}

// #4393: the preview reads a saved start as the dispatcher does
// (dispatch.DecideStarts), why its claim was refused included.
func TestPreviewStartsCarryClaimAndPerson(t *testing.T) {
	t.Parallel()

	app, clock := handoutApp(t)
	now := *clock
	starts := []launcher.Start{
		{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 9, ReviewID: "r1", Task: "#3",
			At: now.Add(-3 * time.Minute), HeldClaim: "#46", HeldFile: "internal/store/repoids.go"},
		{ID: "s-00000000f2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "ci_failing", PR: 10, Head: "abc", Task: "#4",
			At: now.Add(-3 * time.Minute), HeldPerson: true},
		{ID: "s-00000000f3", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 11, Task: "#5", At: now, Result: launcher.ResultFailed},
	}
	got := app.previewStarts("acme/app", starts)
	if len(got) != 2 || got[0].HeldClaim != "#46" || got[0].HeldFile != "internal/store/repoids.go" || !got[1].HeldPerson {
		t.Fatalf("preview starts %+v, want the claim and the person refusal kept and the failed start left out", got)
	}
}

// #4698: the dispatcher's facts rank a pull request by the free tasks
// waiting for its files, read from the queue's PullBlocks.
func TestRepoFactsBlocksFromQueue(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`, 2: `[{"filename":"docs/b.md"}]`}
		h.bodies[1], h.bodies[2] = "Closes #11", "Closes #12"
		h.issues = []string{
			`{"number":71,"title":"A","body":"Paths: docs/a.md","labels":[{"name":"agent-ready"}]}`,
			`{"number":72,"title":"B1","body":"Paths: docs/b.md","labels":[{"name":"agent-ready"}]}`,
			`{"number":73,"title":"B2","body":"Paths: docs/b.md","labels":[{"name":"agent-ready"}]}`,
		}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	f := h.facts(t)
	blocks := map[int]int{}
	for _, w := range f.WaitingReview {
		blocks[w.PR] = w.Blocks
	}
	for _, w := range f.WaitingReview {
		if w.SharesFiles {
			t.Fatalf("#%d shares files, but the pull requests change different files", w.PR)
		}
	}
	if blocks[1] != 1 || blocks[2] != 2 {
		t.Fatalf("blocks = %v (waiting %+v), want #1: 1 and #2: 2", blocks, f.WaitingReview)
	}
}

// #4698: pull requests whose files overlap are found from the router's list.
func TestPullsSharingFiles(t *testing.T) {
	t.Parallel()
	got := pullsSharingFiles([]route.InFlight{
		{PR: 1, Paths: []string{"docs/a.md"}},
		{PR: 2, Paths: []string{"docs/a.md", "x.go"}},
		{PR: 3, Paths: []string{"y.go"}},
		{Paths: []string{"y.go"}}, // a claim, not a pull request
	})
	if !got[1] || !got[2] || got[3] || len(got) != 2 {
		t.Fatalf("sharing = %v, want only #1 and #2", got)
	}
}

// #4738 (docs/design/launch/README.md, "A red main stops merges, not
// work"): while main is red, a pull request whose failing tests all fail on
// main's red commit too starts no failing-CI builder and is held as
// waiting for main to be fixed; the next run reads neither commit's
// failures again. One failing a test main doesn't gets its builder.
func TestRepoFactsCIFailingWaitsForMain(t *testing.T) {
	t.Parallel()

	const mainChecks = `/repos/acme/app/commits/m1/check-runs`
	const prChecks = `/repos/acme/app/commits/h1/check-runs`
	const prTests = `/repos/acme/app/check-runs/77/annotations`
	for _, c := range []struct {
		name, prTest string
		waits        bool
	}{
		{"same test as main", "TestA", true},
		{"a test main doesn't fail", "TestB", false},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.red = true
			h.extra["runs"] = fmt.Sprintf(`{"workflow_runs":[{"id":1,"name":"ci","head_branch":"main","head_sha":"m1","event":"push","status":"completed","conclusion":"failure","created_at":"%s"}]}`, dts(-time.Hour))
			h.extra[mainChecks] = `{"total_count":1,"check_runs":[{"id":88,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
			h.extra["/repos/acme/app/check-runs/88/annotations"] = `[{"annotation_level":"failure","title":"TestA","message":"--- FAIL: TestA"}]`
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra[prChecks] = `{"total_count":1,"check_runs":[{"id":77,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-01T11:00:00Z","app":{"id":15368,"slug":"github-actions"}}]}`
			h.extra["runs/h1"] = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
			h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Run go test","status":"completed","conclusion":"failure"}]}]}`
			h.extra[prTests] = fmt.Sprintf(`[{"annotation_level":"failure","title":%q,"message":"--- FAIL: %s"}]`, c.prTest, c.prTest)
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		decide := func(f dispatch.RepoFacts) dispatch.Decision {
			return dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{
				Budget: 24, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}}})
		}
		builder := func(d dispatch.Decision) bool {
			return slices.ContainsFunc(d.Starts, func(s dispatch.StartRequest) bool { return s.Rule == dispatch.RuleCIFailing && s.PR == 1 })
		}
		waiting := func(d dispatch.Decision) bool {
			return slices.ContainsFunc(d.Held, func(hd dispatch.Hold) bool {
				return hd.Reason == dispatch.HeldWaitsForMain && hd.PR == 1 && hd.Why == dispatch.WaitsForMainWhy(1)
			})
		}

		f := h.facts(t)
		if !f.MainRed || len(f.MainFailed) != 1 || !slices.Equal(f.MainFailed[0].Tests, []string{"TestA"}) {
			t.Fatalf("%s: red %v, main failed %+v, want job test with TestA", c.name, f.MainRed, f.MainFailed)
		}
		if len(f.CIFailing) != 1 || len(f.CIFailing[0].Failed) != 1 || !slices.Equal(f.CIFailing[0].Failed[0].Tests, []string{c.prTest}) {
			t.Fatalf("%s: CI failing %+v, want #1 failing %s", c.name, f.CIFailing, c.prTest)
		}
		d := decide(f)
		if builder(d) == c.waits || waiting(d) != c.waits {
			t.Fatalf("%s: starts %+v, held %+v; want waiting for main %v", c.name, d.Starts, d.Held, c.waits)
		}
		if !c.waits {
			continue
		}
		// The next run: both commits' failures are kept, so neither is
		// read again, and #1 still waits.
		reads := map[string]int{}
		for _, p := range []string{mainChecks, prChecks, prTests} {
			reads[p] = h.read(p)
		}
		h.app.Router.Invalidate("acme/app")
		if d := decide(h.facts(t)); builder(d) || !waiting(d) {
			t.Fatalf("%s, next run: starts %+v, held %+v; want #1 still waiting", c.name, d.Starts, d.Held)
		}
		for p, n := range reads {
			if got := h.read(p); got != n {
				t.Errorf("%s, next run: %s read %d more times, want none", c.name, p, got-n)
			}
		}
	}
}

// #4701: through the dispatcher, more reviews asking for changes on one
// unchanged head are one review round of the task, and a review on a new
// head after them is the next; each round is saved with its head.
func TestDispatchReviewRoundsPerHead(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	h := newDispatchHost(t)
	h.app.TaskRounds = db
	review := func(by, head string, at time.Duration) string {
		return `{"state":"CHANGES_REQUESTED","commit_id":"` + head + `","user":{"login":"` + by + `"},"submitted_at":"` + dts(at) + `"}`
	}
	var reviews []string
	run := func(head string, updated time.Duration, add string) dispatch.ChangeRequest {
		t.Helper()
		reviews = append([]string{add}, reviews...)
		h.set(func() {
			h.pulls = []string{agentPull(1, head, updated)}
			h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`}
			h.reviews[1] = "[" + strings.Join(reviews, ",") + "]"
			h.bodies[1] = "Closes #12"
			h.perms = map[string]string{"rev1": "write", "rev2": "write", "rev3": "write"}
		})
		f := h.facts(t)
		if len(f.ChangesRequested) != 1 {
			t.Fatalf("on %s: changes requested %+v, want #1", head, f.ChangesRequested)
		}
		return f.ChangesRequested[0]
	}
	// Three reviews on h1, one dispatcher run each: one round.
	for i, by := range []string{"rev1", "rev2", "rev3"} {
		at := time.Duration(i-5) * time.Hour
		if c := run("h1", at, review(by, "h1", at)); c.Rounds != 1 || c.MaxRounds != 3 {
			t.Fatalf("review %d on h1: rounds %d of %d, want 1 of 3", i+1, c.Rounds, c.MaxRounds)
		}
	}
	// A new head and a review on it: the next round.
	if c := run("h2", -time.Hour, review("rev1", "h2", -time.Hour)); c.Rounds != 2 {
		t.Fatalf("a review on h2: rounds %d, want 2", c.Rounds)
	}
	got, err := db.TaskRounds(context.Background(), "acme/app", []string{"#12"})
	if err != nil {
		t.Fatal(err)
	}
	if st := got["#12"]; st.Rounds != 2 || len(st.ReviewIDs) != 4 || st.PR != 1 {
		t.Fatalf("saved: %+v, want 2 rounds of 4 reviews on #1", st)
	}
}

// RepoFacts carries "Most reviews per run" in force, so rule 3 starts one
// reviewer for every few waiting heads (#5229); 0 while it can't be read.
func TestRepoFactsRunReviews(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	if f := h.facts(t); f.RunReviews != 0 {
		t.Fatalf("settings at levels off: %d, want 0 (one reviewer per head)", f.RunReviews)
	}
	fl := &fakeLevels{version: 1}
	h.app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	h.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	if f := h.facts(t); f.RunReviews != settings.DefaultRunReviews {
		t.Fatalf("default: %d, want %d", f.RunReviews, settings.DefaultRunReviews)
	}
	fl.set(&fl.repo, levelsRepo, levels.RunReviews, levels.Entry{Value: 2})
	h.app.LevelsChanged()
	if f := h.facts(t); f.RunReviews != 2 {
		t.Fatalf("set: %d, want 2", f.RunReviews)
	}
}

// #5536: the dispatcher starts the agent the fix-main task is kept for
// through its own launcher, unless that agent is running or no launcher is
// known for it.
func TestFixMainLauncher(t *testing.T) {
	t.Parallel()
	app, _, db := launcherServer(t)
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/builder-a": "l-a"}}
	ctx := context.Background()
	for name, c := range map[string]struct {
		st   route.Status
		want string
	}{
		"kept for an agent that isn't running": {route.Status{FixMainFor: "octo/builder-a-s-1111"}, "l-a"},
		"another agent is running":             {route.Status{FixMainFor: "octo/builder-a-s-1111", Running: []route.RunningAgent{{Name: "octo/builder-b"}}}, "l-a"},
		"that agent is running":                {route.Status{FixMainFor: "octo/builder-a-s-1111", Running: []route.RunningAgent{{Name: "octo/builder-a-s-2222"}}}, ""},
		"kept for no one":                      {route.Status{}, ""},
		"no launcher known":                    {route.Status{FixMainFor: "octo/builder-z-s-1111"}, ""},
	} {
		if got := app.fixMainLauncher(ctx, "acme/app", c.st); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// #5607: an approved agent pull request with passing tests that waits only
// for agent checks nobody reported is listed for a checks builder; one with
// checks reported, tests not passing or an older head is not.
func TestRepoFactsChecksMissing(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.people = true
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour), agentPull(4, "h4", -time.Hour)}
		h.bodies[1] = "Closes #11"
	})
	waits := func(pr int, head, ci string, reported bool) mergeAnswer {
		a := answer(pr, head, ci, mergerule.AgentMerges, false)
		a.ChecksOnly = true
		a.Needs = "Waiting for the agent to report the checks it ran on this commit (report_checks): these rules need agent checks to pass."
		if reported {
			a.AgentChecks = []agentCheckOut{{Name: "go vet"}}
		}
		return a
	}
	h.app.keepAnswer(waits(1, "h1", github.ChecksPassing, false))
	h.app.keepAnswer(waits(2, "h2", github.ChecksPassing, true))   // checks reported
	h.app.keepAnswer(waits(3, "h3", github.ChecksPending, false))  // tests not passing yet
	h.app.keepAnswer(waits(4, "old", github.ChecksPassing, false)) // an older head
	f := h.facts(t)
	if len(f.ChecksMissing) != 1 {
		t.Fatalf("checks missing: %+v, want only #1", f.ChecksMissing)
	}
	if c := f.ChecksMissing[0]; c.PR != 1 || c.Head != "h1" || c.Task != "#11" || c.TaskHeld {
		t.Fatalf("#1: %+v", c)
	}
}

// An outside issue opened while triage is on reaches the dispatcher from
// what the webhook saved, with no read of the issue: the facts name it,
// and the decision is one triage start for that issue (#5832).
func TestOutsideIssueReachesTriage(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	app.Router.Config.Triage = config.TriageOn
	app.Router.Config.TriageDaily = 3
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	now := time.Now()
	deliverOK(t, srv.URL, "issues", outsideIssueHook("opened", 20, "FIRST_TIME_CONTRIBUTOR", "", now))
	deliverOK(t, srv.URL, "issues", outsideIssueHook("opened", 21, "OWNER", "", now))
	f, err := app.repoFacts(context.Background(), "acme/app", false)
	if err != nil {
		t.Fatal(err)
	}
	if f.TriageLevel != config.TriageOn || f.TriageDaily != 3 || f.TriageUnread || !slices.Equal(f.TriageAsked, []int{20}) {
		t.Fatalf("triage facts: level %q, daily %d, unread %v, asked %v", f.TriageLevel, f.TriageDaily, f.TriageUnread, f.TriageAsked)
	}
	sf := dispatch.StartFacts{Budget: 10, Launchers: map[dispatch.Role]int{dispatch.RoleTriage: 1}}
	var tri []dispatch.StartRequest
	for _, s := range dispatch.Decide(dispatch.Facts{Now: now, RepoFacts: f, StartFacts: sf}).Starts {
		if s.Role == dispatch.RoleTriage {
			tri = append(tri, s)
		}
	}
	if len(tri) != 1 || tri[0].Task != "#20" || tri[0].Rule != dispatch.RuleTriage {
		t.Fatalf("triage starts %+v, want one for #20", tri)
	}
}
