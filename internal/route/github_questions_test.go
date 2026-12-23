package route

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/github"
)

var (
	_ QuestionSource = GitHubIssues{}
	_ PlanSource     = GitHubIssues{}
	_ labelTimer     = (*github.Client)(nil)
	_ issueCommenter = (*github.Client)(nil)
	_ IssueTrust     = (*github.Client)(nil)
	_ recentLabelled = (*github.Client)(nil)
)

// questionHost is a fake GitHub for questions: open issues carrying the
// question label (or not), their comments and who may write. It counts the
// reads, and fails the paths in fail.
type questionHost struct {
	mu       sync.Mutex
	issues   []string          // JSON objects
	comments map[int][]string  // issue → JSON objects, oldest first
	events   map[int][]string  // issue → JSON objects, oldest first
	timeline map[int][]string  // issue → JSON objects, oldest first
	perms    map[string]string // login → permission
	fail     map[string]bool   // "issues", "comments", "events", "permission"
	reads    map[string]int    // the same kinds, read
}

func (h *questionHost) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	kind := ""
	p := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/")
	switch {
	case p == "issues":
		kind = "issues"
	case strings.HasPrefix(p, "issues/") && strings.HasSuffix(p, "/comments"):
		kind = "comments"
	case strings.HasPrefix(p, "issues/") && strings.HasSuffix(p, "/events"):
		kind = "events"
	case strings.HasPrefix(p, "issues/") && strings.HasSuffix(p, "/timeline"):
		kind = "timeline"
	case strings.HasPrefix(p, "collaborators/") && strings.HasSuffix(p, "/permission"):
		kind = "permission"
	default:
		http.NotFound(w, r)
		return
	}
	h.reads[kind]++
	if h.fail[kind] {
		http.Error(w, `{"message":"down"}`, http.StatusBadGateway)
		return
	}
	switch kind {
	case "issues":
		// Like GitHub: open issues and pull requests carrying the label,
		// in the order asked for, a page of per_page.
		q := r.URL.Query()
		type item struct {
			s                string
			created, updated time.Time
		}
		var list []item
		for _, s := range h.issues {
			var is github.Issue
			if err := json.Unmarshal([]byte(s), &is); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !slices.ContainsFunc(is.Labels, func(l github.Label) bool { return strings.EqualFold(l.Name, q.Get("labels")) }) && q.Get("labels") != "" {
				continue
			}
			list = append(list, item{s, is.CreatedAt, is.UpdatedAt})
		}
		slices.SortStableFunc(list, func(a, b item) int {
			x, y := a.created, b.created
			if q.Get("sort") == "updated" {
				x, y = a.updated, b.updated
			}
			if q.Get("direction") == "desc" {
				x, y = y, x
			}
			return x.Compare(y)
		})
		per, _ := strconv.Atoi(q.Get("per_page"))
		page, _ := strconv.Atoi(q.Get("page"))
		lo, hi := min(len(list), (page-1)*per), min(len(list), page*per)
		var out []string
		for _, it := range list[lo:hi] {
			out = append(out, it.s)
		}
		fmt.Fprint(w, "["+strings.Join(out, ",")+"]")
	case "comments":
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "issues/"), "/comments"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		list := h.comments[n]
		lo, hi := min(len(list), (page-1)*100), min(len(list), page*100)
		fmt.Fprint(w, "["+strings.Join(list[lo:hi], ",")+"]")
	case "events":
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "issues/"), "/events"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		list := h.events[n]
		lo, hi := min(len(list), (page-1)*100), min(len(list), page*100)
		fmt.Fprint(w, "["+strings.Join(list[lo:hi], ",")+"]")
	case "timeline":
		n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(p, "issues/"), "/timeline"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		list := h.timeline[n]
		lo, hi := min(len(list), (page-1)*100), min(len(list), page*100)
		fmt.Fprint(w, "["+strings.Join(list[lo:hi], ",")+"]")
	case "permission":
		login := strings.TrimSuffix(strings.TrimPrefix(p, "collaborators/"), "/permission")
		perm := h.perms[login]
		if perm == "" {
			perm = "read"
		}
		fmt.Fprintf(w, `{"permission":%q,"user":{"login":%q,"id":1}}`, perm, login)
	}
}

func (h *questionHost) read(kind string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reads[kind]
}

func newQuestionHost(t *testing.T) (*questionHost, *github.Client) {
	t.Helper()
	h := &questionHost{comments: map[int][]string{}, events: map[int][]string{}, timeline: map[int][]string{}, perms: map[string]string{}, fail: map[string]bool{}, reads: map[string]int{}}
	srv := githubtest.NewServer(t, http.HandlerFunc(h.serve))
	t.Cleanup(srv.Close)
	return h, &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

var questionBase = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)

// questionIssue is issue n, written n minutes after questionBase and
// last updated then too.
func questionIssue(n int, labels ...string) string {
	return questionItem(n, n, "", labels...)
}

// questionItem is issue n written n minutes after questionBase, last
// updated updated minutes after it; extra is more JSON fields (e.g. a
// pull_request).
func questionItem(n, updated int, extra string, labels ...string) string {
	var ls []string
	for _, l := range labels {
		ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
	}
	at := questionBase.Add(time.Duration(n) * time.Minute).Format(time.RFC3339)
	up := questionBase.Add(time.Duration(updated) * time.Minute).Format(time.RFC3339)
	return fmt.Sprintf(`{"number":%d,"created_at":%q,"updated_at":%q,"labels":[%s],"user":{"login":"lead"}%s}`, n, at, up, strings.Join(ls, ","), extra)
}

func questionComment(login, assoc, body string, min int) string {
	at := questionBase.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	return fmt.Sprintf(`{"body":%q,"html_url":"https://example.test/c/%d","user":{"login":%q,"id":1},"author_association":%q,"created_at":%q,"updated_at":%q}`, body, min, login, assoc, at, at)
}

// mergedPull is a timeline event: a pull request naming the issue, merged
// min minutes after questionBase.
func mergedPull(min int) string {
	at := questionBase.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	return fmt.Sprintf(`{"event":"cross-referenced","source":{"issue":{"pull_request":{"merged_at":%q}}}}`, at)
}

// closedBy is a timeline event: a commit closing the issue min minutes after
// questionBase (what a merged "Fixes #N" pull request leaves).
func closedBy(min int) string {
	at := questionBase.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	return fmt.Sprintf(`{"event":"closed","commit_id":"abc123","created_at":%q}`, at)
}

// AskedSince says what is asked and whether it is answered (#3365): the
// newest question line, its age from that line (not from the label), its
// link; a later writer's reply or a later merged pull request settles it; a
// new question after an answer is open again; an outsider's reply doesn't
// settle; a comment without a question line doesn't move the wait.
func TestAskedSinceReadsQuestions(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	h.issues = []string{
		questionIssue(1, "needs-answer"), questionIssue(2, "needs-answer"), questionIssue(3, "needs-answer"),
		questionIssue(4, "needs-answer"), questionIssue(5, "needs-answer"), questionIssue(6, "needs-answer"), questionIssue(7, "needs-answer"),
	}
	for n := 1; n <= 7; n++ {
		h.events[n] = []string{labelled("labeled", "lead", "needs-answer", 1)}
	}
	long := "Question: " + strings.Repeat("x", 200)
	// #1: open; the question's own time and link, cut at 120 characters.
	h.comments[1] = []string{questionComment("lead", "MEMBER", "Plan:\n"+long, 10), questionComment("visitor", "NONE", "Answer: nope", 20)}
	// #2: answered by a reply from a writer.
	h.comments[2] = []string{questionComment("lead", "MEMBER", "Owner? which table?", 10), questionComment("lead", "MEMBER", "Answer: the first", 20)}
	// #3: answered, then asked again: open at the new line.
	h.comments[3] = []string{questionComment("lead", "MEMBER", "Question: a?", 10), questionComment("lead", "MEMBER", "Answer: b", 20), questionComment("lead", "MEMBER", "Question: and c?", 30)}
	// #4: answered by a pull request that closed it, merged after the question.
	h.comments[4] = []string{questionComment("lead", "MEMBER", "Question: d?", 10)}
	h.timeline[4] = []string{mergedPull(50), closedBy(50)}
	// #5: a pull request merged before the question doesn't settle it.
	h.comments[5] = []string{questionComment("lead", "MEMBER", "Question: e?", 60)}
	h.timeline[5] = []string{mergedPull(50)}
	// #7: a pull request merged after the question only mentions the issue
	// (nothing closed it then): still waiting.
	h.comments[7] = []string{questionComment("lead", "MEMBER", "Question: f?", 10)}
	h.timeline[7] = []string{mergedPull(50)}
	// #6: no question line at all: the label's time stands, as before.
	h.comments[6] = []string{questionComment("lead", "MEMBER", "just a note", 10)}
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.AskedSince(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Question{}
	for _, q := range got {
		by[q.Ref] = q
	}
	at := func(m int) time.Time { return questionBase.Add(time.Duration(m) * time.Minute) }
	line := string([]rune(long)[:MaxQuestionLine-1]) + "…"
	want := map[string]Question{
		"#1": {Ref: "#1", At: at(10), Line: line, URL: "https://example.test/c/10", FullLine: long},
		"#2": {Ref: "#2", At: at(10), Line: "Owner? which table?", URL: "https://example.test/c/10", Settled: true, FullLine: "Owner? which table?"},
		"#3": {Ref: "#3", At: at(30), Line: "Question: and c?", URL: "https://example.test/c/30", FullLine: "Question: and c?"},
		"#4": {Ref: "#4", At: at(10), Line: "Question: d?", URL: "https://example.test/c/10", Settled: true, FullLine: "Question: d?"},
		"#5": {Ref: "#5", At: at(60), Line: "Question: e?", URL: "https://example.test/c/60", FullLine: "Question: e?"},
		"#6": {Ref: "#6", At: at(1)},
		"#7": {Ref: "#7", At: at(10), Line: "Question: f?", URL: "https://example.test/c/10", FullLine: "Question: f?"},
	}
	for ref, w := range want {
		if by[ref] != w {
			t.Errorf("%s: got %+v, want %+v", ref, by[ref], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d items: %+v", len(got), got)
	}
}

// Only "Question:" comments from accounts with write access count, whatever
// GitHub lists them as; each issue gives the newest such comment's time and
// nothing of what it says. Issues the list returns without the label, and
// other comments, don't count.
func TestQuestionsWaitingWritersOnly(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"], h.perms["maint"] = "write", "maintain"
	h.issues = []string{questionIssue(5, "agent-ready", "Needs-Answer"), questionIssue(6, "needs-answer"), questionIssue(7, "agent-ready"), questionIssue(8, "needs-answer")}
	h.comments[5] = []string{
		questionComment("lead", "MEMBER", "Question: which table?", 10),
		questionComment("lead", "MEMBER", "  Question: still, which table?", 20), // the newest from a writer
		questionComment("visitor", "NONE", "Question: me too?", 30),              // newer, no write access
		questionComment("maint", "MEMBER", "Answer: the first one. No Question: here", 40),
	}
	// #6: a member GitHub lists as MEMBER who may only read.
	h.comments[6] = []string{questionComment("reader", "MEMBER", "Question: is this right?", 15)}
	// #8: a writer GitHub lists as NONE (#524) counts.
	h.comments[8] = []string{questionComment("maint", "NONE", "Question: and this?", 25)}
	g := GitHubIssues{Src: gh, Writers: &WriterCache{}}
	got, err := g.QuestionsWaiting(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	want := []Question{{Ref: "#8", At: questionBase.Add(25 * time.Minute)}, {Ref: "#5", At: questionBase.Add(20 * time.Minute)}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("questions %+v, want %+v", got, want)
	}
	if n := h.read("comments"); n != 3 {
		t.Fatalf("%d comment reads, want 3 (#7 lacks the label)", n)
	}
	// Each account is looked up once per read (lead, visitor, reader, maint).
	if n := h.read("permission"); n != 4 {
		t.Fatalf("%d permission lookups, want 4", n)
	}
}

// Any read that fails, a lookup included, fails the whole read: never a
// list missing a question as if none waited.
func TestQuestionsWaitingFailedReads(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issues", "comments", "permission"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h, gh := newQuestionHost(t)
			h.perms["lead"] = "write"
			h.issues = []string{questionIssue(5, "needs-answer")}
			h.comments[5] = []string{questionComment("lead", "MEMBER", "Question: which?", 10)}
			h.fail[kind] = true
			got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.QuestionsWaiting(context.Background(), "acme/app", "needs-answer")
			if err == nil || got != nil {
				t.Fatalf("got %+v, %v; want no list and an error", got, err)
			}
		})
	}
	// A code host that can't read comments or access can't tell either.
	if _, err := (GitHubIssues{Src: &fake{}}).QuestionsWaiting(context.Background(), "acme/app", "needs-answer"); !errors.Is(err, errQuestionsUnreadable) {
		t.Fatalf("no comment reader: %v, want errQuestionsUnreadable", err)
	}
	// No question label: none, and nothing read.
	h, gh := newQuestionHost(t)
	if got, err := (GitHubIssues{Src: gh}).QuestionsWaiting(context.Background(), "acme/app", " "); got != nil || err != nil || h.read("issues") != 0 {
		t.Fatalf("no label: %+v, %v, %d reads", got, err, h.read("issues"))
	}
}

// Reads are capped: only the newest maxQuestions issues are looked at, and
// at most maxQuestionLookups new accounts per read (past it, the read says
// it couldn't check them all).
func TestQuestionsWaitingCapped(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	for n := 1; n <= maxQuestions+10; n++ {
		h.issues = append(h.issues, questionIssue(n, "needs-answer"))
		h.comments[n] = []string{questionComment("lead", "MEMBER", "Question: which?", n)}
	}
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.QuestionsWaiting(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxQuestions || got[0].Ref != fmt.Sprintf("#%d", maxQuestions+10) || got[len(got)-1].Ref != "#11" {
		t.Fatalf("%d questions, first %+v; want the newest %d", len(got), got[0], maxQuestions)
	}
	if n := h.read("comments"); n != maxQuestions {
		t.Fatalf("%d comment reads, want %d", n, maxQuestions)
	}

	h, gh = newQuestionHost(t)
	h.issues = []string{questionIssue(5, "needs-answer")}
	for i := range maxQuestionLookups + 1 {
		h.comments[5] = append(h.comments[5], questionComment(fmt.Sprintf("u%d", i), "NONE", "Question: hm?", i))
	}
	if got, err := (GitHubIssues{Src: gh, Writers: &WriterCache{}}).QuestionsWaiting(context.Background(), "acme/app", "needs-answer"); !errors.Is(err, errQuestionLookups) || got != nil {
		t.Fatalf("too many accounts: %+v, %v; want errQuestionLookups", got, err)
	}
	if n := h.read("permission"); n != maxQuestionLookups {
		t.Fatalf("%d permission lookups, want %d", n, maxQuestionLookups)
	}
}

// The issues looked at are the most recently updated, not the newest
// written: a new "Question:" on an older issue counts, however many newer
// labelled issues stay open. Still one list read.
func TestQuestionsWaitingOlderIssueUpdated(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	h.issues = []string{questionItem(1, 1000, "", "needs-answer")} // written first, asked in last
	h.comments[1] = []string{questionComment("lead", "MEMBER", "Question: still?", 1000)}
	for n := 2; n <= maxQuestions+10; n++ {
		h.issues = append(h.issues, questionIssue(n, "needs-answer"))
	}
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.QuestionsWaiting(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Ref != "#1" {
		t.Fatalf("questions %+v, want #1", got)
	}
	if n := h.read("issues"); n != 1 {
		t.Fatalf("%d list reads, want 1", n)
	}
	if n := h.read("comments"); n != maxQuestions {
		t.Fatalf("%d comment reads, want %d", n, maxQuestions)
	}
}

// A labelled pull request counts like an issue, with the same check: only a
// "Question:" from an account with write access.
func TestQuestionsWaitingPullRequests(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	pr := `,"pull_request":{"url":"x"}`
	h.issues = []string{questionItem(7, 7, pr, "needs-answer"), questionItem(9, 9, pr, "needs-answer")}
	h.comments[7] = []string{questionComment("lead", "MEMBER", "Question: which base?", 10)}
	h.comments[9] = []string{questionComment("visitor", "NONE", "Question: me?", 11)}
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.QuestionsWaiting(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != (Question{Ref: "#7", At: questionBase.Add(10 * time.Minute)}) {
		t.Fatalf("questions %+v, want #7 only", got)
	}
}

// labelled is an issue event: login added (or, with event "unlabeled",
// removed) label min minutes after questionBase. An empty login has no
// actor (an account GitHub no longer knows).
func labelled(event, login, label string, min int) string {
	at := questionBase.Add(time.Duration(min) * time.Minute).Format(time.RFC3339)
	actor := "null"
	if login != "" {
		actor = fmt.Sprintf(`{"login":%q}`, login)
	}
	return fmt.Sprintf(`{"event":%q,"actor":%s,"label":{"name":%q},"created_at":%q}`, event, actor, label, at)
}

// Only a plan label last added by an account with write access counts,
// whatever GitHub lists the account as, with when it was added; pull
// requests, issues without the label, and a label added last by someone
// else (even when a writer added it before) don't.
func TestPlansWaitingWritersOnly(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms = map[string]string{"lead": "admin", "dev": "write", "member": "read", "triager": "triage"}
	h.issues = []string{
		questionIssue(1, "plan"),
		questionIssue(2, "Plan"),
		questionIssue(3, "plan"),
		questionIssue(4, "plan"),
		questionIssue(5, "plan"),
		questionItem(6, 6, `,"pull_request":{"url":"x"}`, "plan"),
		questionIssue(7, "agent-ready"),
		questionIssue(8, "plan"),
	}
	h.events[1] = []string{labelled("labeled", "lead", "plan", 10)}
	// Added by a writer, removed, then added again by a member: no.
	h.events[2] = []string{labelled("labeled", "dev", "plan", 11), labelled("unlabeled", "dev", "plan", 12), labelled("labeled", "member", "plan", 13)}
	// Added by a member, removed, then by a writer: yes, at the writer's time.
	h.events[3] = []string{labelled("labeled", "member", "plan", 14), labelled("unlabeled", "lead", "plan", 15), labelled("labeled", "dev", "PLAN", 16), labelled("labeled", "member", "bug", 17)}
	h.events[4] = []string{labelled("labeled", "triager", "plan", 18)}
	h.events[5] = []string{labelled("labeled", "", "plan", 19)} // no actor
	h.events[6] = []string{labelled("labeled", "lead", "plan", 20)}
	// issue 8: no event adds it (can't tell who did): no.
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.PlansWaiting(context.Background(), "acme/app", " plan ")
	if err != nil {
		t.Fatal(err)
	}
	want := []Plan{{Ref: "#3", At: questionBase.Add(16 * time.Minute)}, {Ref: "#1", At: questionBase.Add(10 * time.Minute)}}
	if !slices.Equal(got, want) {
		t.Fatalf("plans = %+v, want %+v", got, want)
	}
	if h.read("events") != 6 {
		t.Errorf("events read %d times, want 6 (pull requests aren't planned)", h.read("events"))
	}
}

// A read that fails (the list, the events, a write check) fails the whole
// read: no list, an error. A host that can't tell when a label was added
// says so; without a label nothing is read.
func TestPlansWaitingFailedReads(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issues", "events", "permission"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			h, gh := newQuestionHost(t)
			h.issues = []string{questionIssue(1, "plan")}
			h.events[1] = []string{labelled("labeled", "lead", "plan", 10)}
			h.fail[kind] = true
			got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.PlansWaiting(context.Background(), "acme/app", "plan")
			if err == nil || got != nil {
				t.Fatalf("got %+v, %v; want an error and no list", got, err)
			}
		})
	}
	if _, err := (GitHubIssues{Src: &fake{}}).PlansWaiting(context.Background(), "acme/app", "plan"); !errors.Is(err, errPlansUnreadable) {
		t.Errorf("err = %v", err)
	}
	h, gh := newQuestionHost(t)
	if got, err := (GitHubIssues{Src: gh}).PlansWaiting(context.Background(), "acme/app", " "); got != nil || err != nil || h.read("issues") != 0 {
		t.Errorf("no label: %+v, %v, %d reads", got, err, h.read("issues"))
	}
}

// AskedSince lists open issues with the label (pull requests and other
// labels aren't), each at the time the label was last added, whoever added
// it; an issue with no such event shows its last change.
func TestAskedSince(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.issues = []string{
		questionIssue(1, "needs-answer"),
		questionIssue(2, "Needs-Answer"),
		questionItem(3, 3, `,"pull_request":{"url":"x"}`, "needs-answer"),
		questionIssue(4, "agent-ready"),
		questionItem(5, 40, "", "needs-answer"),
	}
	h.events[1] = []string{labelled("labeled", "anyone", "needs-answer", 10)}
	h.events[2] = []string{labelled("labeled", "bot", "needs-answer", 11), labelled("unlabeled", "bot", "needs-answer", 12), labelled("labeled", "bot", "needs-answer", 13)}
	got, err := GitHubIssues{Src: gh, Writers: &WriterCache{}}.AskedSince(context.Background(), "acme/app", " needs-answer ")
	if err != nil {
		t.Fatal(err)
	}
	want := []Question{{Ref: "#5", At: questionBase.Add(40 * time.Minute)}, {Ref: "#2", At: questionBase.Add(13 * time.Minute)}, {Ref: "#1", At: questionBase.Add(10 * time.Minute)}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	h.mu.Lock()
	h.fail["events"] = true
	h.mu.Unlock()
	if got, err := (GitHubIssues{Src: gh}).AskedSince(context.Background(), "acme/app", "needs-answer"); err == nil || got != nil {
		t.Errorf("failed read: %+v, %v; want an error and no list", got, err)
	}
	if _, err := (GitHubIssues{Src: &fake{}}).AskedSince(context.Background(), "acme/app", "needs-answer"); !errors.Is(err, errAskedUnreadable) {
		t.Errorf("err = %v", err)
	}
	if got, err := (GitHubIssues{Src: gh}).AskedSince(context.Background(), "acme/app", " "); got != nil || err != nil {
		t.Errorf("no label: %+v, %v", got, err)
	}
}

// AskedSince marks a question NotTask when its issue lacks the task label,
// whether or not its comments could be read (#5325).
func TestAskedSinceSetsNotTask(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	h.issues = []string{questionIssue(1, "needs-answer", "task"), questionIssue(2, "needs-answer")}
	for n := 1; n <= 2; n++ {
		h.events[n] = []string{labelled("labeled", "lead", "needs-answer", 1)}
		h.comments[n] = []string{questionComment("lead", "MEMBER", "Question: a?", 10), questionComment("lead", "MEMBER", "Answer: b", 20)}
	}
	g := GitHubIssues{Src: gh, Writers: &WriterCache{}, Label: func(string) string { return "task" }}
	got, err := g.AskedSince(context.Background(), "acme/app", "needs-answer")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Question{}
	for _, q := range got {
		by[q.Ref] = q
	}
	if by["#1"].NotTask || !by["#2"].NotTask || !by["#2"].Settled {
		t.Errorf("got #1 %+v, #2 %+v: want only #2 NotTask (and settled)", by["#1"], by["#2"])
	}
}
