package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestIssueState(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/issues/1":
			fmt.Fprint(w, `{"number":1,"state":"open","repository_url":"https://api.example/repos/o/r"}`)
		case "/repos/o/r/issues/2":
			fmt.Fprint(w, `{"number":2,"state":"closed","repository_url":"https://api.example/repos/O/R"}`)
		case "/repos/o/r/issues/3": // an open pull request
			fmt.Fprint(w, `{"number":3,"state":"open","repository_url":"https://api.example/repos/o/r","pull_request":{"url":"x"}}`)
		case "/repos/o/r/issues/4":
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		case "/repos/o/r/issues/5":
			http.Error(w, `{"message":"This issue was deleted"}`, http.StatusGone)
		case "/repos/o/r/issues/6": // moved: the redirect lands on another repository
			http.Redirect(w, r, "/repos/o/other/issues/17", http.StatusMovedPermanently)
		case "/repos/o/other/issues/17":
			fmt.Fprint(w, `{"number":17,"state":"open","repository_url":"https://api.example/repos/o/other"}`)
		case "/repos/o/r/issues/7":
			fmt.Fprint(w, `{"number":7,"state":"weird","repository_url":"https://api.example/repos/o/r"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	for _, tc := range []struct {
		n       int
		want    string
		wantErr bool
		status  int
	}{
		{n: 1, want: "open"},
		{n: 2, want: "closed"},
		{n: 3, want: "open"},
		{n: 4, wantErr: true, status: http.StatusNotFound},
		{n: 5, wantErr: true, status: http.StatusGone},
		{n: 6, wantErr: true},
		{n: 7, wantErr: true},
	} {
		got, err := c.IssueState(context.Background(), "o", "r", tc.n)
		if tc.wantErr {
			if err == nil {
				t.Errorf("#%d: got %q, want an error", tc.n, got)
				continue
			}
			if got := errors.Is(err, ErrNotFound); got != (tc.status != 0) {
				t.Errorf("#%d: errors.Is(err, ErrNotFound) = %v for %v", tc.n, got, err)
			}
			if tc.status != 0 {
				ge, ok := err.(*Error)
				if !ok || ge.Status != tc.status {
					t.Errorf("#%d: got %v, want a %d *Error", tc.n, err, tc.status)
				}
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("#%d: got %q, %v; want %q", tc.n, got, err, tc.want)
		}
	}
}

// ReadyTask reads one issue again: still a task only while it is an open
// issue (not a pull request) in this repository with the label and without
// the question label.
func TestReadyTask(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const repo = `"repository_url":"https://api.example/repos/o/r"`
		switch r.URL.Path {
		case "/repos/o/r/issues/1":
			fmt.Fprint(w, `{"number":1,"state":"open",`+repo+`,"labels":[{"name":"bug"},{"name":"agent-ready"}]}`)
		case "/repos/o/r/issues/2": // the label in other letter case
			fmt.Fprint(w, `{"number":2,"state":"open",`+repo+`,"labels":[{"name":"Agent-Ready"}]}`)
		case "/repos/o/r/issues/3": // label removed
			fmt.Fprint(w, `{"number":3,"state":"open",`+repo+`,"labels":[{"name":"bug"}]}`)
		case "/repos/o/r/issues/4": // closed
			fmt.Fprint(w, `{"number":4,"state":"closed",`+repo+`,"labels":[{"name":"agent-ready"}]}`)
		case "/repos/o/r/issues/5": // a pull request
			fmt.Fprint(w, `{"number":5,"state":"open",`+repo+`,"pull_request":{"url":"x"},"labels":[{"name":"agent-ready"}]}`)
		case "/repos/o/r/issues/6":
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		case "/repos/o/r/issues/7":
			http.Error(w, `{"message":"This issue was deleted"}`, http.StatusGone)
		case "/repos/o/r/issues/8": // moved to another repository
			http.Redirect(w, r, "/repos/o/other/issues/17", http.StatusMovedPermanently)
		case "/repos/o/other/issues/17":
			fmt.Fprint(w, `{"number":17,"state":"open","repository_url":"https://api.example/repos/o/other","labels":[{"name":"agent-ready"}]}`)
		case "/repos/o/r/issues/9":
			http.Error(w, `{"message":"Bad request"}`, http.StatusBadRequest)
		case "/repos/o/r/issues/10": // a question on it, in other letter case
			fmt.Fprint(w, `{"number":10,"state":"open",`+repo+`,"labels":[{"name":"agent-ready"},{"name":"Needs-Answer"}]}`)
		case "/repos/o/r/issues/11": // assigned: another agent has it
			fmt.Fprint(w, `{"number":11,"state":"open",`+repo+`,"labels":[{"name":"agent-ready"}],"assignees":[{"login":"copilot"}]}`)
		case "/repos/o/r/issues/12": // a held label, in other letter case
			fmt.Fprint(w, `{"number":12,"state":"open",`+repo+`,"labels":[{"name":"agent-ready"},{"name":"For-Jules"}]}`)
		case "/repos/o/r/issues/13": // assignees empty, another label
			fmt.Fprint(w, `{"number":13,"state":"open",`+repo+`,"labels":[{"name":"agent-ready"},{"name":"bug"}],"assignees":[]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	for _, tc := range []struct {
		n       int
		want    bool
		wantErr bool
	}{
		{n: 1, want: true},
		{n: 2, want: true},
		{n: 3},
		{n: 4},
		{n: 5},
		{n: 6},
		{n: 7},
		{n: 8},
		{n: 9, wantErr: true},
		{n: 10},
		{n: 11},
		{n: 12},
		{n: 13, want: true},
	} {
		got, err := c.ReadyTask(context.Background(), "o", "r", tc.n, "agent-ready", "needs-answer", []string{"for-jules"})
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("#%d: got %v, %v; want %v (error %v)", tc.n, got, err, tc.want, tc.wantErr)
		}
	}
	// With the question label off, a labelled issue is a task.
	if got, err := c.ReadyTask(context.Background(), "o", "r", 10, "agent-ready", "", nil); err != nil || !got {
		t.Errorf("#10, no question label: got %v, %v; want true", got, err)
	}
	// With no held labels, a label is only a label; an assignee still holds it.
	if got, err := c.ReadyTask(context.Background(), "o", "r", 12, "agent-ready", "", nil); err != nil || !got {
		t.Errorf("#12, no held labels: got %v, %v; want true", got, err)
	}
	if got, err := c.ReadyTask(context.Background(), "o", "r", 11, "agent-ready", "", nil); err != nil || got {
		t.Errorf("#11, no held labels: got %v, %v; want false", got, err)
	}
}

// negated looks only at the last few bytes ahead of a closing word: a
// negation far back doesn't count, and one right ahead still does after a
// long text, including when the window starts in the middle of a word.
func TestNegatedWindow(t *testing.T) {
	long := strings.Repeat("words and more words ", 100)
	for body, want := range map[string][]int{
		long + "doesn't fix #1":                        nil,
		long + "fixes #1":                              {1},
		"not" + strings.Repeat(" x", 20) + " fixes #2": {2},
		// The window starts at "not" inside "knot": still not a negation.
		strings.Repeat("y", 1) + "knot" + strings.Repeat(" ", negatedWindow-3) + "fixes #3": {3},
		"not" + strings.Repeat(" ", negatedWindow-3) + "fixes #4":                           nil,
	} {
		if got := ClosedBy(body); !reflect.DeepEqual(got, want) {
			t.Errorf("ClosedBy(%.40q…) = %v, want %v", body, got, want)
		}
	}
}

// OpenIssues keeps each issue's creation time (the task's order) and
// leaves pull requests out.
func TestOpenIssuesCreatedAt(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labels") != "agent-ready" || r.URL.Query().Get("sort") != "created" {
			t.Errorf("query = %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `[{"number":9,"title":"A","created_at":"2026-11-01T09:30:00Z"},`+
			`{"number":10,"created_at":"2026-11-01T10:00:00Z","pull_request":{"url":"x"}},`+
			`{"number":11,"title":"B"}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	issues, err := c.OpenIssues(context.Background(), "o", "r", "agent-ready")
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 2 || issues[0].Number != 9 || issues[1].Number != 11 {
		t.Fatalf("issues = %+v", issues)
	}
	if want := time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC); !issues[0].CreatedAt.Equal(want) {
		t.Errorf("created at = %v, want %v", issues[0].CreatedAt, want)
	}
	if !issues[1].CreatedAt.IsZero() {
		t.Errorf("no created_at: got %v, want zero", issues[1].CreatedAt)
	}
}

// RecentLabelled reads one bounded page of the most recently updated
// labelled issues, pull requests kept, newest first.
func TestRecentLabelled(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	var perPage atomic.Value
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/repos/o/r/issues" || q.Get("labels") != "needs answer" || q.Get("state") != "open" ||
			q.Get("sort") != "updated" || q.Get("direction") != "desc" || q.Get("page") != "1" {
			t.Errorf("read %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		perPage.Store(q.Get("per_page"))
		fmt.Fprint(w, `[{"number":3,"updated_at":"2026-11-02T09:00:00Z"},`+
			`{"number":10,"updated_at":"2026-11-01T10:00:00Z","pull_request":{"url":"x"}},`+
			`{"number":1,"updated_at":"2026-10-01T10:00:00Z"}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.RecentLabelled(context.Background(), "o", "r", "needs answer", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Number != 3 || got[1].Number != 10 || got[1].PullRequest == nil {
		t.Fatalf("got %+v, want #3 then pull request #10", got)
	}
	if want := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC); !got[0].UpdatedAt.Equal(want) {
		t.Errorf("updated at = %v, want %v", got[0].UpdatedAt, want)
	}
	if perPage.Load() != "2" {
		t.Errorf("per_page = %v, want 2", perPage.Load())
	}
	for n, want := range map[int]string{0: "1", 500: "100"} {
		if _, err := c.RecentLabelled(context.Background(), "o", "r", "needs answer", n); err != nil {
			t.Fatal(err)
		}
		if perPage.Load() != want {
			t.Errorf("n %d: per_page = %v, want %s", n, perPage.Load(), want)
		}
	}
	if n := reads.Load(); n != 3 {
		t.Errorf("%d reads, want one per call", n)
	}
}

// An issue carries its author and how the author is tied to the
// repository, which decide whether it may be a task (#1640).
func TestOpenIssuesAuthor(t *testing.T) {
	t.Parallel()

	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"number":9,"author_association":"NONE","user":{"login":"stranger"}}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	issues, err := c.OpenIssues(context.Background(), "o", "r", "agent-ready")
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 1 || issues[0].AuthorAssociation != "NONE" || issues[0].User.Login != "stranger" {
		t.Fatalf("issues = %+v", issues)
	}
}

// OpenIssues keeps each issue's assignees and labels from the same read.
func TestOpenIssuesAssignees(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, `[{"number":9,"assignees":[{"login":"copilot"},{"login":"octo"}],"labels":[{"name":"agent-ready"},{"name":"jules"}]},{"number":10}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	issues, err := c.OpenIssues(context.Background(), "o", "r", "agent-ready")
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 2 || len(issues[0].Assignees) != 2 || issues[0].Assignees[0].Login != "copilot" ||
		issues[0].Assignees[1].Login != "octo" || len(issues[0].Labels) != 2 || issues[0].Labels[1].Name != "jules" {
		t.Fatalf("issues = %+v", issues)
	}
	if len(issues[1].Assignees) != 0 {
		t.Errorf("#10 assignees = %+v, want none", issues[1].Assignees)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("reads = %d, want 1", n)
	}
}

// LabelAdders lists who added each label from the issue's labeled events,
// page by page, and reads no more than labelEventPages pages.
func TestLabelAdders(t *testing.T) {
	t.Parallel()

	var pages []string
	full := func(n int) string { // n events that aren't labels, filling a page
		evs := make([]string, n)
		for i := range evs {
			evs[i] = `{"event":"commented","actor":{"login":"x"}}`
		}
		return strings.Join(evs, ",")
	}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/issues/7/events" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("path = %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		switch page {
		case "1":
			fmt.Fprint(w, `[{"event":"labeled","actor":{"login":"stranger"},"label":{"name":"Agent-Ready"}},`+
				`{"event":"unlabeled","actor":{"login":"mallory"},"label":{"name":"urgent"}},`+
				`{"event":"labeled","actor":null,"label":{"name":"urgent"}},`+
				`{"event":"labeled","actor":{"login":"alex"},"label":{"name":"agent-ready"}},`+
				`{"event":"labeled","actor":{"login":"alex"},"label":{"name":"agent-ready"}},`+full(95)+`]`)
		default:
			fmt.Fprint(w, `[{"event":"labeled","actor":{"login":"octo"},"label":{"name":"urgent"}}]`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.LabelAdders(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"agent-ready": {"stranger", "alex"}, "urgent": {"octo"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("adders = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(pages, []string{"1", "2"}) {
		t.Errorf("pages read = %v, want 1 and 2", pages)
	}
}

func TestLabelAddersCapped(t *testing.T) {
	t.Parallel()

	var reads atomic.Int64
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		evs := make([]string, 100)
		for i := range evs {
			evs[i] = `{"event":"labeled","actor":{"login":"p` + r.URL.Query().Get("page") + `"},"label":{"name":"x"}}`
		}
		fmt.Fprint(w, "["+strings.Join(evs, ",")+"]")
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.LabelAdders(context.Background(), "o", "r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if reads.Load() != labelEventPages || len(got["x"]) != labelEventPages {
		t.Fatalf("read %d pages, adders %v; want %d pages", reads.Load(), got, labelEventPages)
	}
}

func TestLabelAddersError(t *testing.T) {
	t.Parallel()

	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	if got, err := c.LabelAdders(context.Background(), "o", "r", 7); err == nil || got != nil {
		t.Fatalf("got %v, %v; want an error", got, err)
	}
}

// Closing words quoted or in code marks close nothing (#1210): a
// description that quotes another's "Fixes #12" doesn't close #12.
func TestClosedByIgnoresQuotes(t *testing.T) {
	t.Parallel()
	for body, want := range map[string][]int{
		"Fixes #1":                                                   {1},
		"The words `Fixes #1` close an issue":                        nil,
		"Use ``Fixes #1`` or `x`; Fixes #2":                          {2},
		"An unclosed `Fixes #1":                                      {1},
		`It said "Closes #1", so Fixes #2`:                           {2},
		"It said \u201cCloses #1\u201d. Fixes #2":                    {2},
		"An unclosed \"Fixes #1":                                     {1},
		"> Resolves #1\nFixes #2":                                    {2},
		"  > Resolves #1":                                            nil,
		"```\nFixes #1\n```\nFixes #2":                               {2},
		"~~~~md\nFixes #1\n~~~\nstill code Fixes #3\n~~~~\nFixes #2": {2},
		"```\nFixes #1 never closed":                                 nil,
		"A \"quote\nFixes #1\" across lines":                         {1},
		"Fixes #3\r\n`Fixes #4`\r\n> Fixes #5\r\nFixes #6":           {3, 6},
	} {
		if got := ClosedBy(body); !reflect.DeepEqual(got, want) {
			t.Errorf("ClosedBy(%q) = %v, want %v", body, got, want)
		}
	}
	if got := PartOf("`Part of #1` and Part of #2"); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("PartOf = %v, want [2]", got)
	}
	if got := FixedTasks("`Fixes mergepace:fix-main`, Fixes `mergepace:docs-a`"); !reflect.DeepEqual(got, []string{"mergepace:docs-a"}) {
		t.Errorf("FixedTasks = %v, want only the unquoted one", got)
	}
}

// #976: the open list keeps the refs of any source a description says it
// finishes, read as the router reads them (taskhelp.ClosingRefs), and the
// neutral change carries them; the description itself isn't kept.
func TestOpenPullsClosingRefs(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"number":3,"user":{"login":"octo"},"head":{"ref":"octo/login","repo":{"full_name":"o/r"}},"base":{"repo":{"full_name":"o/r"}},"body":"Fixes LIN-482: the login. Closes #12. Fixes LIN-482."},`+
			`{"number":4,"user":{"login":"octo"},"head":{"ref":"x","repo":{"full_name":"o/r"}},"base":{"repo":{"full_name":"o/r"}},"body":null}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	changes, err := c.OpenChanges(context.Background(), "o", "r")
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 {
		t.Fatalf("changes = %+v", changes)
	}
	if want := []string{"LIN-482", "#12"}; !reflect.DeepEqual(changes[0].ClosingRefs, want) || len(changes[1].ClosingRefs) != 0 {
		t.Fatalf("closing refs = %q, %q; want %q, none", changes[0].ClosingRefs, changes[1].ClosingRefs, want)
	}
}

// #1712: a list that stops at its page limit with a full last page is cut,
// and says so; the pull requests read come back with it, and OpenChanges
// keeps them.
func TestOpenPullsListCut(t *testing.T) {
	t.Parallel()
	page := func(pages int) *Client {
		var n atomic.Int32
		srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := int(n.Add(1))
			if p > pages {
				fmt.Fprint(w, `[]`)
				return
			}
			var items []string
			for i := 0; i < 100; i++ {
				items = append(items, fmt.Sprintf(`{"number":%d,"user":{"login":"octo"},"head":{"ref":"b%d","repo":{"full_name":"o/r"}},"base":{"repo":{"full_name":"o/r"}},"body":null}`, p*1000+i, p*1000+i))
			}
			fmt.Fprint(w, "["+strings.Join(items, ",")+"]")
		}))
		t.Cleanup(srv.Close)
		return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	}
	got, err := page(10).OpenPulls(context.Background(), "o", "r")
	if !errors.Is(err, ErrListCut) || len(got) != 1000 {
		t.Fatalf("10 full pages: %d pulls, err %v; want 1000 and ErrListCut", len(got), err)
	}
	changes, err := page(10).OpenChanges(context.Background(), "o", "r")
	if err != nil || len(changes) != 1000 {
		t.Fatalf("OpenChanges on a cut list: %d, %v; want 1000 and no error", len(changes), err)
	}
	got, err = page(9).OpenPulls(context.Background(), "o", "r")
	if err != nil || len(got) != 900 {
		t.Fatalf("9 full pages: %d pulls, err %v; want 900 and none", len(got), err)
	}
}
