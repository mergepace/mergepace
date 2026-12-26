package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// fakeIssuesHost is a code host with a repository's default branch, its
// .mergepace.yml and its issues, served over httptest for the GitHub
// client (never the real API).
type fakeIssuesHost struct {
	mu        sync.Mutex
	head      string
	file      string // "" : no .mergepace.yml
	fileReads int
	issues    map[int]*fakeIssue
	next      int
	writes    []string // "POST n", "PATCH n open|closed"
	refuse    int      // status every write gets; 0: none
	reads     int      // issue lists read
	headFails bool     // the default branch can't be read
}

type fakeIssue struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	State  string `json:"state"`
	User   struct {
		Login string `json:"login"`
	} `json:"user"`
}

func newFakeIssuesHost(t *testing.T) (*fakeIssuesHost, *github.Client) {
	t.Helper()
	f := &fakeIssuesHost{head: "h1", issues: map[int]*fakeIssue{}, next: 1}
	srv := githubtest.NewServer(t, http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

func (f *fakeIssuesHost) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.URL.Path == "/repos/acme/app":
		io.WriteString(w, `{"id":1,"full_name":"acme/app","default_branch":"main"}`)
	case r.URL.Path == "/repos/acme/app/branches/main" && f.headFails:
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"message":"down"}`)
	case r.URL.Path == "/repos/acme/app/branches/main":
		io.WriteString(w, `{"commit":{"sha":"`+f.head+`"}}`)
	case r.URL.Path == "/repos/acme/app/contents/.mergepace.yml":
		f.fileReads++
		if f.file == "" || r.URL.Query().Get("ref") != f.head {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"type":"file","encoding":"base64","size":%d,"content":%q}`, len(f.file), base64.StdEncoding.EncodeToString([]byte(f.file)))
	case r.URL.Path == "/repos/acme/app/issues" && r.Method == http.MethodGet:
		f.reads++
		creator := r.URL.Query().Get("creator")
		var out []*fakeIssue
		for n := f.next - 1; n > 0; n-- {
			if i := f.issues[n]; i != nil && i.User.Login == creator {
				out = append(out, i)
			}
		}
		json.NewEncoder(w).Encode(out)
	case r.URL.Path == "/repos/acme/app/issues" && r.Method == http.MethodPost:
		if f.refuse != 0 {
			w.WriteHeader(f.refuse)
			io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		i := &fakeIssue{Number: f.next, Title: in["title"], Body: in["body"], State: "open"}
		i.User.Login = "mergepace[bot]"
		f.issues[f.next] = i
		f.writes = append(f.writes, "POST "+strconv.Itoa(f.next))
		f.next++
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(i)
	case strings.HasPrefix(r.URL.Path, "/repos/acme/app/issues/") && r.Method == http.MethodPatch:
		if f.refuse != 0 {
			w.WriteHeader(f.refuse)
			io.WriteString(w, `{"message":"no"}`)
			return
		}
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/repos/acme/app/issues/"))
		i := f.issues[n]
		if i == nil {
			http.NotFound(w, r)
			return
		}
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		i.Body, i.State = in["body"], in["state"]
		f.writes = append(f.writes, "PATCH "+strconv.Itoa(n)+" "+i.State)
		json.NewEncoder(w).Encode(i)
	default:
		http.NotFound(w, r)
	}
}

// addIssue adds an issue someone opened.
func (f *fakeIssuesHost) addIssue(login, title, state string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := &fakeIssue{Number: f.next, Title: title, Body: "theirs", State: state}
	i.User.Login = login
	f.issues[f.next] = i
	f.next++
	return i.Number
}

func (f *fakeIssuesHost) took() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.writes
	f.writes = nil
	return out
}

func statusIssueServer(c *github.Client) *Server {
	return &Server{
		Log:          slog.New(slog.DiscardHandler),
		Now:          time.Now,
		PublicURL:    "https://mergepace.example/",
		RepoFiles:    c,
		StatusIssues: github.IssueWriter{C: c, Author: func(context.Context) string { return "mergepace[bot]" }},
	}
}

// issueReads is how many times the issues were listed.
func (f *fakeIssuesHost) issueReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// set changes the file and moves the default branch, as a push does.
func (f *fakeIssuesHost) set(head, file string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head, f.file = head, file
}

// fakeRepoFiles and fakeIssueWriter give the Setup page canned answers.
type fakeRepoFiles struct {
	file  string
	found bool
}

func (f fakeRepoFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	return "main", "h1", nil
}

func (f fakeRepoFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	return []byte(f.file), f.found, nil
}

type fakeIssueWriter struct{}

func (fakeIssueWriter) FindIssue(context.Context, string, string, string) (int, bool, string, error) {
	return 0, false, "", nil
}
func (fakeIssueWriter) CreateIssue(context.Context, string, string, string, string) (int, error) {
	return 0, nil
}
func (fakeIssueWriter) EditIssue(context.Context, string, string, int, string, bool) error {
	return nil
}

func statusIssueSetupBody(t *testing.T, files fakeRepoFiles, perm string, synced *statusIssueSync) string {
	t.Helper()
	return statusIssueSetupBodyAt(t, files, perm, synced, "")
}

// statusIssueSetupBodyAt is the Setup page at query (what a press that opened
// nothing comes back to).
func statusIssueSetupBodyAt(t *testing.T, files fakeRepoFiles, perm string, synced *statusIssueSync, query string) string {
	t.Helper()
	site, app := connectorApp(t, perm)
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Installed")}}
	app.RepoFiles, app.StatusIssues = files, fakeIssueWriter{}
	if synced != nil {
		app.statusIssue.putSync("acme/app", *synced)
	}
	browser, _ := signIn(t, site, "good")
	code, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=setup"+query)
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, body)
	}
	// Links use the code host's address (the test host's here); the cases
	// below name GitHub's.
	return strings.ReplaceAll(body, app.webBase(), "https://github.com")
}

// fakeFlakyHost is a code host's issues: the status issue writer and the
// flaky issue writer in one, keeping what was written.
type fakeFlakyHost struct {
	mu     sync.Mutex
	issues map[string]int // title → number
	open   map[int]bool
	active map[int]bool // issues Mergepace wrote on in the last day
	log    []string
	refuse error
	next   int
	labels [][]string
	bodies []string
}

func newFakeFlakyHost() *fakeFlakyHost {
	return &fakeFlakyHost{issues: map[string]int{}, open: map[int]bool{}, active: map[int]bool{}, next: 1}
}

func (f *fakeFlakyHost) FindIssue(_ context.Context, _, _, title string) (int, bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.issues[title]
	return n, f.open[n], "", f.refuse
}
func (f *fakeFlakyHost) FindTitledIssue(_ context.Context, _, _, title string) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.issues[title]
	return n, f.open[n], f.refuse
}
func (f *fakeFlakyHost) CreateIssue(context.Context, string, string, string, string) (int, error) {
	return 0, nil
}
func (f *fakeFlakyHost) EditIssue(context.Context, string, string, int, string, bool) error {
	return nil
}
func (f *fakeFlakyHost) OpenIssue(_ context.Context, _, _, title, body string, labels []string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, body)
	if f.refuse != nil {
		return 0, f.refuse
	}
	n := f.next
	f.next++
	f.issues[title], f.open[n], f.active[n] = n, true, true
	f.log = append(f.log, "open "+title)
	f.labels = append(f.labels, labels)
	return n, nil
}
func (f *fakeFlakyHost) AddComment(_ context.Context, _, _ string, n int, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, body)
	f.active[n] = true
	f.log = append(f.log, "comment "+string(rune('0'+n)))
	return nil
}
func (f *fakeFlakyHost) ActiveSince(_ context.Context, _, _ string, n int, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active[n], nil
}
func (f *fakeFlakyHost) took() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := strings.Join(f.log, ",")
	f.log = nil
	return s
}

type refusedErr struct{}

func (refusedErr) Error() string    { return "forbidden" }
func (refusedErr) NotAllowed() bool { return true }

func flakyServer(file string, host *fakeFlakyHost) *Server {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	return &Server{
		Log:          slog.New(slog.DiscardHandler),
		Now:          func() time.Time { return now },
		RepoFiles:    fakeRepoFiles{file: file, found: file != ""},
		StatusIssues: host,
	}
}

const flakyRun = "https://github.com/acme/app/actions/runs/42"

func flakyWrite(tests ...string) events.Event {
	return events.Event{Repo: "acme/app", Kind: events.Flaky, Detail: events.FlakyDetail("0123456789abcdef", "test", tests)}
}

var _ route.FlakyIssues = (*fakeFlakyHost)(nil)

// refusingFiles answers err for the default branch's head, and counts.
type refusingFiles struct {
	fakeRepoFiles
	err   error
	asked *int
}

func (f refusingFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	*f.asked++
	return "", "", f.err
}

// A repository whose head the code host refuses to say (one with no commits)
// is asked about once a minute, not by every part of a page; any other
// failure is asked again at once, and the status issue's own round (fresh 0)
// always asks.
func TestRefusedHeadIsNotAskedAgainAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want int // asks after three in a row
	}{
		{"refused", &github.Error{Status: http.StatusNotFound}, 1},
		{"slow", context.DeadlineExceeded, 3},
	} {
		app, _ := tokenServer(t)
		now, asked := statsNow, 0
		app.Now = func() time.Time { return now }
		app.RepoFiles = refusingFiles{err: c.err, asked: &asked}
		ctx, cfg := context.Background(), config.Default()
		for range 3 {
			if got := app.RepoFileSettings("acme/app", cfg); !reflect.DeepEqual(got, cfg) {
				t.Errorf("%s: a read that failed changed the settings", c.name)
			}
		}
		if asked != c.want {
			t.Errorf("%s: asked %d times, want %d", c.name, asked, c.want)
		}
		app.repoAlertsFor(ctx, "acme/app", 0)
		if asked != c.want+1 {
			t.Errorf("%s: a round of the status issue didn't ask", c.name)
		}
		now = now.Add(statusIssueFresh)
		app.RepoFileSettings("acme/app", cfg)
		if asked != c.want+2 {
			t.Errorf("%s: not asked again after a minute", c.name)
		}
	}
}
