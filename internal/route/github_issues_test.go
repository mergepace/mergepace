package route

import (
	"context"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

// The access answers for issue authors and labellers are kept across reads
// for a few minutes (#1751), so a repository with many outsider issues
// doesn't spend calls on each read; they are asked again after that.
func TestGitHubIssuesKeepWriterAnswersAcrossReads(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	reads := map[string]int{}
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	cache := &WriterCache{Now: func() time.Time { mu.Lock(); defer mu.Unlock(); return now }}
	g := GitHubIssues{Src: trustHost(t, reads, &mu), Writers: cache,
		Label:  func(string) string { return "agent-ready" },
		Urgent: func(string) string { return "urgent" }}
	read := func() {
		t.Helper()
		if _, err := g.Tasks(context.Background(), "acme/app"); err != nil {
			t.Fatal(err)
		}
	}
	read()
	read()
	mu.Lock()
	first := reads["alex"]
	mu.Unlock()
	if first != 1 {
		t.Fatalf("alex's access read %d times over two reads, want once", first)
	}
	mu.Lock()
	now = now.Add(writerCacheFor - time.Second)
	mu.Unlock()
	read()
	mu.Lock()
	if reads["alex"] != 1 {
		t.Fatalf("read again before %s: %v", writerCacheFor, reads)
	}
	now = now.Add(2 * time.Second)
	mu.Unlock()
	read()
	mu.Lock()
	defer mu.Unlock()
	if reads["alex"] != 2 {
		t.Fatalf("alex's access reads = %d after the answer expired, want 2", reads["alex"])
	}
}

// #3848: the answers are kept for the host, not for one Source value: two
// looks through two GitHub clients for the same address (as a server that
// builds or wraps a client per look would make) ask each login's access
// once per repository within writerCacheFor, while another address, or
// another repository, asks for itself.
func TestGitHubIssuesKeepWriterAnswersAcrossSources(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	reads := map[string]int{}
	first := trustHost(t, reads, &mu)
	second := &github.Client{BaseURL: first.BaseURL, HTTP: first.HTTP}
	cache := &WriterCache{}
	look := func(src IssueList, repo string) {
		t.Helper()
		g := GitHubIssues{Src: src, Writers: cache,
			Label:  func(string) string { return "agent-ready" },
			Urgent: func(string) string { return "urgent" }}
		if _, err := g.Tasks(context.Background(), repo); err != nil {
			t.Fatal(err)
		}
	}
	look(first, "acme/app")
	look(second, "acme/app")
	mu.Lock()
	got := reads["alex"]
	mu.Unlock()
	if got != 1 {
		t.Fatalf("alex's access read %d times over two looks through two clients for one host, want once", got)
	}

	// Another host (here a second fake server) never shares the answers.
	other := trustHost(t, reads, &mu)
	look(other, "acme/app")
	mu.Lock()
	defer mu.Unlock()
	if reads["alex"] != 2 {
		t.Fatalf("alex's access reads = %d after a look at another host, want 2", reads["alex"])
	}
}

// #3848: an answer that can't be read is never kept, for any client of the
// host: the next look asks again, and a lost write access counts within
// writerCacheFor (fail closed).
func TestWriterAnswersKeepOnlyWhatWasRead(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	perm := "" // "" answers 500
	asked := 0
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/app/issues":
			io.WriteString(w, `[{"number":1,"title":"x","author_association":"NONE","user":{"login":"tess"}}]`)
		case r.URL.Path == "/repos/acme/app/issues/1/events":
			io.WriteString(w, `[{"event":"labeled","actor":{"login":"alex"},"label":{"name":"agent-ready"}}]`)
		case r.URL.Path == "/repos/acme/app/collaborators/alex/permission":
			mu.Lock()
			defer mu.Unlock()
			asked++
			if perm == "" {
				http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"permission":%q}`, perm)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var clock sync.Mutex
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	cache := &WriterCache{Now: func() time.Time { clock.Lock(); defer clock.Unlock(); return now }}
	look := func() int {
		t.Helper()
		src := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)} // a new client each look
		g := GitHubIssues{Src: src, Writers: cache, Label: func(string) string { return "agent-ready" }}
		tasks, err := g.Tasks(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return len(tasks)
	}
	if n := look(); n != 0 {
		t.Fatalf("an unreadable access answer made %d tasks, want none", n)
	}
	// Counted per look, not per request: a retried failing read sends more.
	mu.Lock()
	failedAsks := asked
	perm = "write"
	mu.Unlock()
	if n := look(); n != 1 {
		t.Fatalf("tasks = %d once the access reads as write, want 1", n)
	}
	mu.Lock()
	if asked == failedAsks {
		t.Fatalf("access not asked again after an unreadable answer: it was kept")
	}
	perm = "read" // write access lost
	mu.Unlock()
	clock.Lock()
	now = now.Add(writerCacheFor)
	clock.Unlock()
	if n := look(); n != 0 {
		t.Fatalf("tasks = %d %s after write access was lost, want none", n, writerCacheFor)
	}
}

// The cache is bounded: at the cap one answer is evicted.
func TestWriterCacheIsBounded(t *testing.T) {
	t.Parallel()
	c := &WriterCache{}
	for i := range writerCacheMax + 10 {
		c.put(writerKey{host: hostKey("https://api.example"), owner: "o", name: "n", login: string(rune('a'+i%26)) + string(rune(i))}, true)
	}
	if c.m.Len() > writerCacheMax {
		t.Fatalf("%d answers kept, want at most %d", c.m.Len(), writerCacheMax)
	}
}

// fakeTrust answers IssueTrust from maps and counts the access lookups.
type fakeTrust struct {
	perm    map[string]string
	lookups []string
}

func (f *fakeTrust) LabelAdders(context.Context, string, string, int) (map[string][]string, error) {
	return map[string][]string{}, nil
}

func (f *fakeTrust) Permission(_ context.Context, _, _, login string) (string, int64, error) {
	f.lookups = append(f.lookups, login)
	return f.perm[login], 0, nil
}

// #2326: asking about an author the host gave no association for counts
// against maxTrustReads, as label event reads do; an author already asked
// about this read is answered past it.
func TestTrustCheckCapsUnknownLookups(t *testing.T) {
	t.Parallel()
	src := &fakeTrust{perm: map[string]string{}}
	c := trustCheck{src: src, owner: "acme", name: "app", writer: map[string]bool{}}
	issue := func(login string) github.Issue {
		var is github.Issue
		is.User.Login = login
		return is
	}
	for i := 0; i < maxTrustReads+5; i++ {
		login := fmt.Sprintf("w%d", i)
		src.perm[login] = "write"
		ok, _, _ := c.check(context.Background(), issue(login), "agent-ready", "")
		if want := i < maxTrustReads; ok != want {
			t.Fatalf("issue %d: task = %v, want %v", i, ok, want)
		}
	}
	if got := len(src.lookups); got != maxTrustReads {
		t.Fatalf("%d lookups, want %d", got, maxTrustReads)
	}
	if ok, _, _ := c.check(context.Background(), issue("w0"), "agent-ready", ""); !ok {
		t.Fatal("an author already asked about isn't answered past the cap")
	}
}

// An issue's author association is read with the shared helper
// (match.StandingOf), as the merge rules and the dispatcher read it: any
// case and spaces for the listed ones, and an association the host doesn't
// send or that isn't known is asked about rather than trusted or skipped.
func TestTrustCheckReadsAssociations(t *testing.T) {
	t.Parallel()
	src := &fakeTrust{perm: map[string]string{"wren": "write", "rae": "read"}}
	c := trustCheck{src: src, owner: "acme", name: "app", writer: map[string]bool{}}
	issue := func(login, assoc string) github.Issue {
		var is github.Issue
		is.User.Login, is.AuthorAssociation = login, assoc
		return is
	}
	for _, tc := range []struct {
		login, assoc string
		want         bool
	}{
		{"mia", " member ", true},       // listed: no lookup
		{"wren", "SOMETHING_NEW", true}, // not known: asked, and writes
		{"rae", "", false},              // not sent: asked, and only reads
		{"otto", "NONE", false},         // an outsider: no lookup
	} {
		if ok, _, _ := c.check(context.Background(), issue(tc.login, tc.assoc), "agent-ready", ""); ok != tc.want {
			t.Errorf("%s (%q): task = %v, want %v", tc.login, tc.assoc, ok, tc.want)
		}
	}
	if got := strings.Join(src.lookups, ","); got != "wren,rae" {
		t.Errorf("looked up %q, want wren,rae", got)
	}
}

// A Paths line with an entry that can't be read holds the task: the GitHub
// source sets it from the issue's text, so next_task skips the issue instead of
// handing it out with only the paths before the entry (#2457).
func TestGitHubIssuesHoldUnreadablePaths(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/issues" {
			io.WriteString(w, `[{"number":9,"title":"x","body":"Paths: a/x.go, and their _test.go files","author_association":"MEMBER","user":{"login":"mia"}}]`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	g := GitHubIssues{Src: &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)},
		Label: func(string) string { return "agent-ready" }}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].PathsUnread != "and their _test.go files" {
		t.Fatalf("tasks = %+v, want #9 with its unreadable entry named", tasks)
	}
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{g}
	res := next(t, r, "builder-1")
	if res.Status == Assigned {
		t.Fatalf("handed out a task with an unreadable Paths line: %+v", res)
	}
	if len(res.Skipped) != 1 || !strings.HasPrefix(res.Skipped[0].With, "Paths line can't be read: and their _test.go files") {
		t.Fatalf("skipped = %+v", res.Skipped)
	}
}

// appLabelFake is a git host where outsider issue #70's task label was
// added by adder (Mergepace's App, through Add the task label on a triage
// note), with each login's permission in perm.
type appLabelFake struct {
	*fake
	adder string
	perm  map[string]string
}

func (f *appLabelFake) LabelAdders(context.Context, string, string, int) (map[string][]string, error) {
	return map[string][]string{"agent-ready": {f.adder}}, nil
}

func (f *appLabelFake) Permission(_ context.Context, _, _, login string) (string, int64, error) {
	if p, ok := f.perm[login]; ok {
		return p, 0, nil
	}
	return "none", 0, nil
}

const appLabelBody = "Paths: a/x.go"

func newAppLabelFake(adder string) *appLabelFake {
	is := github.Issue{Number: 70, Title: "From an outsider", Body: appLabelBody, AuthorAssociation: "NONE", CreatedAt: now.Add(-time.Minute)}
	is.User.Login = "otto"
	return &appLabelFake{
		fake:  &fake{issues: []github.Issue{is}, recent: []github.PullRequest{merged(1), merged(1.5), merged(2)}},
		adder: adder,
		perm:  map[string]string{"wren": "write", "rae": "read"},
	}
}

// #6060: an outsider's issue whose task label Mergepace's App added (Add
// the task label on a triage note) is a task once a person with write
// access approved its text as it is now: the router, with its saved task
// texts, hands it out.
func TestAppLabelWithWriterApprovalIsTask(t *testing.T) {
	t.Parallel()
	src := newAppLabelFake("mergepace-app[bot]")
	texts := &textsFake{rows: map[string]TaskText{"#70": {Approved: TextKey(appLabelBody), ApprovedBy: "wren", ApprovedAt: now}}}
	r := editedRouter(t, src.fake, texts)
	r.Src = src
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != "#70" {
		t.Fatalf("got %+v, want #70 handed out", res)
	}
}

// #6060: an app's label stays untrusted (fail closed) without a writer's
// approval of the text the issue has now: no saved approval, one saved as
// first read, one by someone who only reads (or by an app's account), one
// of another text, one held since, or a store that can't be read. A
// person's label with the same approval stays untrusted too: only an app's
// label is helped, and no app's account writes by itself.
func TestAppLabelWithoutWriterApprovalIsNotTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	good := TaskText{Approved: TextKey(appLabelBody), ApprovedBy: "wren"}
	for _, c := range []struct {
		name  string
		adder string
		row   *TaskText
		err   error
		nil_  bool
	}{
		{name: "no saved approval", adder: "mergepace-app[bot]"},
		{name: "saved as first read", adder: "mergepace-app[bot]", row: &TaskText{Approved: TextKey(appLabelBody)}},
		{name: "approved by a reader", adder: "mergepace-app[bot]", row: &TaskText{Approved: TextKey(appLabelBody), ApprovedBy: "rae"}},
		{name: "approved by an app", adder: "mergepace-app[bot]", row: &TaskText{Approved: TextKey(appLabelBody), ApprovedBy: "mergepace-app[bot]"}},
		{name: "another text approved", adder: "mergepace-app[bot]", row: &TaskText{Approved: TextKey("Paths: b/**"), ApprovedBy: "wren"}},
		{name: "held since", adder: "mergepace-app[bot]", row: &TaskText{Approved: TextKey(appLabelBody), ApprovedBy: "wren", Held: true, EditedBy: "otto"}},
		{name: "store can't be read", adder: "mergepace-app[bot]", row: &good, err: errors.New("down")},
		{name: "no store", adder: "mergepace-app[bot]", row: &good, nil_: true},
		{name: "a reader's label", adder: "rae", row: &good},
	} {
		src := newAppLabelFake(c.adder)
		// Even a host that says the app writes never makes its label count.
		src.perm["mergepace-app[bot]"] = "write"
		texts := &textsFake{rows: map[string]TaskText{}, err: c.err}
		if c.row != nil {
			texts.rows["#70"] = *c.row
		}
		g := GitHubIssues{Src: src, Writers: &WriterCache{}, Label: func(string) string { return "agent-ready" }, Approvals: texts}
		if c.nil_ {
			g.Approvals = nil
		}
		tasks, err := g.Tasks(ctx, "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(tasks) != 0 {
			t.Errorf("%s: tasks = %+v, want none", c.name, tasks)
		}
	}
}

// #6060: with a writer's approval of the text as it is now, an app's
// label makes the issue a task, but never its urgent label.
func TestAppLabelApprovalNotUrgent(t *testing.T) {
	t.Parallel()
	src := newAppLabelFake("mergepace-app[bot]")
	src.urgent = []int{70}
	texts := &textsFake{rows: map[string]TaskText{"#70": {Approved: TextKey(appLabelBody), ApprovedBy: "wren"}}}
	g := GitHubIssues{Src: &urgentAdders{src}, Writers: &WriterCache{}, Approvals: texts,
		Label:  func(string) string { return "agent-ready" },
		Urgent: func(string) string { return config.Default().Tasks.UrgentLabel }}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Ref != "#70" || tasks[0].Priority == UrgentPriority {
		t.Fatalf("tasks = %+v, want #70, not urgent", tasks)
	}
}

// urgentAdders says the App added the urgent label as well as the task
// label.
type urgentAdders struct{ *appLabelFake }

func (u *urgentAdders) LabelAdders(context.Context, string, string, int) (map[string][]string, error) {
	return map[string][]string{"agent-ready": {u.adder}, strings.ToLower(config.Default().Tasks.UrgentLabel): {u.adder}}, nil
}

// #616: an issue Mergepace opened and wrote itself is a task while its text
// is as it wrote it, though no person approved it. An edited one, one held
// since, one a person opened, or one with a person's label is not.
func TestOwnIssueTextIsTask(t *testing.T) {
	t.Parallel()
	const app = "mergepace-app[bot]"
	own := TaskText{Approved: TextKey(appLabelBody), ApprovedBy: OwnTaskText}
	held := own
	held.Held = true
	for _, c := range []struct {
		name, author, adder string
		row                 TaskText
		want                int
	}{
		{"as written", app, app, own, 1},
		{"another text", app, app, TaskText{Approved: TextKey("Paths: b/**"), ApprovedBy: OwnTaskText}, 0},
		{"held since", app, app, held, 0},
		{"a person's issue", "otto", app, own, 0},
		{"a reader's label", app, "rae", own, 0},
	} {
		src := newAppLabelFake(c.adder)
		src.issues[0].User.Login = c.author
		g := GitHubIssues{Src: src, Writers: &WriterCache{}, Label: func(string) string { return "agent-ready" },
			Approvals: &textsFake{rows: map[string]TaskText{"#70": c.row}}}
		tasks, err := g.Tasks(context.Background(), "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(tasks) != c.want {
			t.Errorf("%s: %d tasks, want %d", c.name, len(tasks), c.want)
		}
	}
}
