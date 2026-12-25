package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// refusal is how route.WriteRefusal reads an error (route imports this
// package, so the test can't).
func refusal(err error) string {
	var ge *Error
	switch {
	case !errors.As(err, &ge):
		return ""
	case ge.NotAllowed():
		return "not allowed"
	case ge.IssuesOff():
		return "issues off"
	}
	return ""
}

func TestReadFile(t *testing.T) {
	content := base64.StdEncoding.EncodeToString([]byte("alerts:\n  issue: true\n"))
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "abc" {
			t.Errorf("ref = %q", r.URL.Query().Get("ref"))
		}
		switch r.URL.Path {
		case "/repos/o/r/contents/.mergepace.yml":
			// GitHub wraps base64 at 60 characters.
			io.WriteString(w, `{"type":"file","encoding":"base64","size":22,"content":"`+content[:10]+`\n`+content[10:]+`"}`)
		case "/repos/o/r/contents/docs":
			io.WriteString(w, `[{"type":"file"}]`)
		case "/repos/o/r/contents/big.yml":
			io.WriteString(w, `{"type":"file","encoding":"base64","size":9000000,"content":""}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	b, found, err := c.ReadFile(ctx, "o", "r", "abc", ".mergepace.yml")
	if err != nil || !found || string(b) != "alerts:\n  issue: true\n" {
		t.Fatalf("got %q %v %v", b, found, err)
	}
	if _, found, err := c.ReadFile(ctx, "o", "r", "abc", "missing.yml"); err != nil || found {
		t.Fatalf("missing: found %v, err %v", found, err)
	}
	if _, _, err := c.ReadFile(ctx, "o", "r", "abc", "docs"); err == nil {
		t.Fatal("a directory was read as a file")
	}
	if _, _, err := c.ReadFile(ctx, "o", "r", "abc", "big.yml"); err == nil {
		t.Fatal("a file over the limit was read")
	}
}

func TestDefaultHead(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r":
			io.WriteString(w, `{"id":1,"full_name":"o/r","default_branch":"trunk"}`)
		case "/repos/o/r/branches/trunk":
			io.WriteString(w, `{"commit":{"sha":"h1"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	branch, head, err := c.DefaultHead(context.Background(), "o", "r")
	if err != nil || branch != "trunk" || head != "h1" {
		t.Fatalf("got %q %q %v", branch, head, err)
	}
}

// The default branch's name and its head are read at the same time when the
// branch was known: the name's answer waits here for the head's request. A
// default branch that changed gets its own head, and a refusal stays one.
func TestDefaultHeadSince(t *testing.T) {
	asked := make(chan struct{}, 4)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r":
			select {
			case <-asked:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, `{"id":1,"full_name":"o/r","default_branch":"trunk"}`)
		case "/repos/o/r/branches/trunk":
			asked <- struct{}{}
			io.WriteString(w, `{"commit":{"sha":"h1"}}`)
		case "/repos/o/r/branches/old":
			asked <- struct{}{}
			asked <- struct{}{} // the name is asked for again
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, was := range []string{"trunk", "old"} {
		branch, head, err := c.DefaultHeadSince(ctx, "o", "r", was)
		if err != nil || branch != "trunk" || head != "h1" {
			t.Fatalf("was %s: got %q %q %v", was, branch, head, err)
		}
		for len(asked) > 0 {
			<-asked
		}
	}
	var ge *Error
	asked <- struct{}{}
	if _, _, err := c.DefaultHeadSince(ctx, "o", "gone", "trunk"); !errors.As(err, &ge) || ge.Status != http.StatusNotFound {
		t.Fatalf("a repository that isn't there: %v", err)
	}
}

func TestIssueWriter(t *testing.T) {
	var queries []string
	var sent []map[string]string
	status := 0
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
			io.WriteString(w, `{"message":"no"}`)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues":
			queries = append(queries, r.URL.RawQuery)
			// Newest first: a pull request, someone else's issue with the
			// same title, then Mergepace's own.
			io.WriteString(w, `[
				{"number":9,"title":"Mergepace: waiting for you","state":"open","user":{"login":"mp[bot]"},"pull_request":{"url":"x"}},
				{"number":8,"title":"Mergepace: waiting for you","state":"open","user":{"login":"mallory"}},
				{"number":7,"title":"Other","state":"open","user":{"login":"mp[bot]"}},
				{"number":5,"title":"Mergepace: waiting for you","state":"closed","body":"old","user":{"login":"MP[bot]"}}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			sent = append(sent, in)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"number":12}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/issues/5":
			var in map[string]string
			json.NewDecoder(r.Body).Decode(&in)
			sent = append(sent, in)
			io.WriteString(w, `{"number":5}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	w := IssueWriter{C: c, Author: func(context.Context) string { return "mp[bot]" }}

	n, open, body, err := w.FindIssue(ctx, "o", "r", "Mergepace: waiting for you")
	if err != nil || n != 5 || open || body != "old" {
		t.Fatalf("FindIssue = %d %v %q %v, want 5, closed, old", n, open, body, err)
	}
	if len(queries) != 1 || !strings.Contains(queries[0], "creator=mp%5Bbot%5D") || !strings.Contains(queries[0], "state=all") {
		t.Fatalf("queries %v", queries)
	}
	if n, err := w.CreateIssue(ctx, "o", "r", "T", "B"); err != nil || n != 12 {
		t.Fatalf("CreateIssue = %d %v", n, err)
	}
	if err := w.EditIssue(ctx, "o", "r", 5, "new", true); err != nil {
		t.Fatal(err)
	}
	if err := w.EditIssue(ctx, "o", "r", 5, "done", false); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{
		{"title": "T", "body": "B"},
		{"body": "new", "state": "open"},
		{"body": "done", "state": "closed", "state_reason": "completed"},
	}
	for i := range want {
		if i >= len(sent) || !mapsEqual(sent[i], want[i]) {
			t.Fatalf("sent %v, want %v", sent, want)
		}
	}

	// Refusals say why, in the core's words.
	status = http.StatusForbidden
	if _, err := w.CreateIssue(ctx, "o", "r", "T", "B"); refusal(err) != "not allowed" {
		t.Fatalf("403: %v", err)
	}
	status = http.StatusGone
	if err := w.EditIssue(ctx, "o", "r", 5, "x", true); refusal(err) != "issues off" {
		t.Fatalf("410: %v", err)
	}
	status = http.StatusBadGateway
	if err := w.EditIssue(ctx, "o", "r", 5, "x", true); err == nil || refusal(err) != "" {
		t.Fatalf("502: %v", err)
	}

	// Without its own login it finds and opens nothing.
	status = 0
	none := IssueWriter{C: c, Author: func(context.Context) string { return "" }}
	if _, _, _, err := none.FindIssue(ctx, "o", "r", "T"); err == nil {
		t.Fatal("FindIssue without an author")
	}
	if _, err := none.CreateIssue(ctx, "o", "r", "T", "B"); err == nil {
		t.Fatal("CreateIssue without an author")
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestFlakyIssueWrites(t *testing.T) {
	t.Parallel()
	var posted []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
			var in struct {
				Title  string   `json:"title"`
				Labels []string `json:"labels"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			posted = append(posted, "issue "+in.Title+" "+strings.Join(in.Labels, ","))
			io.WriteString(w, `{"number":7}`)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/7/comments":
			var in struct{ Body string }
			json.NewDecoder(r.Body).Decode(&in)
			posted = append(posted, "comment "+in.Body)
			io.WriteString(w, `{}`)
		case r.URL.Path == "/repos/o/r/issues/7":
			io.WriteString(w, `{"created_at":"2026-11-10T00:00:00Z","user":{"login":"someone"}}`)
		case r.URL.Path == "/repos/o/r/issues/8":
			io.WriteString(w, `{"created_at":"2026-11-18T01:00:00Z","user":{"login":"Mergepace[bot]"}}`)
		case r.URL.Path == "/repos/o/r/issues/7/comments":
			if r.URL.Query().Get("since") != "2026-11-17T12:00:00Z" {
				t.Errorf("since = %q", r.URL.Query().Get("since"))
			}
			io.WriteString(w, `[{"user":{"login":"someone"},"created_at":"2026-11-17T13:00:00Z"},{"user":{"login":"mergepace[bot]"},"created_at":"2026-11-17T11:00:00Z"}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	w := IssueWriter{C: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, Author: func(context.Context) string { return "mergepace[bot]" }}
	ctx := context.Background()
	if n, err := w.OpenIssue(ctx, "o", "r", "Flaky test: TestX", "body", []string{"agent-ready"}); err != nil || n != 7 {
		t.Fatalf("OpenIssue = %d, %v", n, err)
	}
	if err := w.AddComment(ctx, "o", "r", 7, "again"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(posted, "|"); got != "issue Flaky test: TestX agent-ready|comment again" {
		t.Errorf("posted %q", got)
	}
	since := mustTime(t, "2026-11-17T12:00:00Z")
	// Someone else's comment and Mergepace's older one don't count.
	if on, err := w.ActiveSince(ctx, "o", "r", 7, since); err != nil || on {
		t.Errorf("ActiveSince(7) = %v, %v; want false", on, err)
	}
	// An issue Mergepace opened inside the day counts without reading comments.
	if on, err := w.ActiveSince(ctx, "o", "r", 8, since); err != nil || !on {
		t.Errorf("ActiveSince(8) = %v, %v; want true", on, err)
	}
	none := IssueWriter{C: w.C}
	if _, err := none.OpenIssue(ctx, "o", "r", "t", "b", nil); err == nil {
		t.Error("opened an issue without knowing its own login")
	}
	if err := none.AddComment(ctx, "o", "r", 7, "b"); err == nil {
		t.Error("commented without knowing its own login")
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// A flaky issue is found by its title however many newer issues Mergepace
// opened, and a search hit of someone else's or a pull request is ignored.
func TestFindTitledIssue(t *testing.T) {
	t.Parallel()
	var recentAsked bool
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/search/issues":
			q := r.URL.Query().Get("q")
			if !strings.Contains(q, "repo:o/r") || !strings.Contains(q, "mergepace[bot]") {
				t.Errorf("q = %q", q)
			}
			if strings.Contains(q, "TestOld") {
				io.WriteString(w, `{"items":[
					{"number":9,"title":"Flaky test: TestOld","state":"open","user":{"login":"someone"}},
					{"number":8,"title":"Flaky test: TestOld","state":"closed","user":{"login":"mergepace[bot]"}},
					{"number":7,"title":"Flaky test: TestOld extra","state":"open","user":{"login":"mergepace[bot]"}}]}`)
				return
			}
			io.WriteString(w, `{"items":[]}`)
		case "/repos/o/r/issues":
			recentAsked = true
			io.WriteString(w, `[{"number":30,"title":"Flaky test: TestNew","state":"open","user":{"login":"mergepace[bot]"}}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	w := IssueWriter{C: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, Author: func(context.Context) string { return "mergepace[bot]" }}
	ctx := context.Background()
	if n, open, err := w.FindTitledIssue(ctx, "o", "r", "Flaky test: TestOld"); err != nil || n != 8 || open {
		t.Errorf("TestOld = %d, %v, %v; want 8, closed", n, open, err)
	}
	// Not indexed by the search yet: the newest page has it.
	if n, open, err := w.FindTitledIssue(ctx, "o", "r", "Flaky test: TestNew"); err != nil || n != 30 || !open || !recentAsked {
		t.Errorf("TestNew = %d, %v, %v", n, open, err)
	}
	if n, _, err := w.FindTitledIssue(ctx, "o", "r", "Flaky test: Nope"); err != nil || n != 0 {
		t.Errorf("Nope = %d, %v", n, err)
	}
	if _, _, err := (IssueWriter{C: w.C}).FindTitledIssue(ctx, "o", "r", "t"); err == nil {
		t.Error("searched without knowing its own login")
	}
}

// ReadFileIfChanged sends the ETag it was given, answers 304 as unchanged,
// and takes a missing file as not found.
func TestReadFileIfChanged(t *testing.T) {
	t.Parallel()
	content := base64.StdEncoding.EncodeToString([]byte(".env*\n"))
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "" {
			t.Errorf("ref = %q, want the default branch (none)", r.URL.Query().Get("ref"))
		}
		switch {
		case r.URL.Path == "/repos/o/r/contents/.gitignore" && r.Header.Get("If-None-Match") == `"v1"`:
			w.WriteHeader(http.StatusNotModified)
		case r.URL.Path == "/repos/o/r/contents/.gitignore":
			w.Header().Set("ETag", `"v1"`)
			io.WriteString(w, `{"type":"file","encoding":"base64","size":6,"content":"`+content+`"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	ctx := context.Background()
	got, err := c.ReadFileIfChanged(ctx, "o", "r", ".gitignore", "")
	if err != nil || !got.Found || got.NotModified || string(got.Body) != ".env*\n" || got.ETag != `"v1"` {
		t.Fatalf("first read: %+v %v", got, err)
	}
	got, err = c.ReadFileIfChanged(ctx, "o", "r", ".gitignore", got.ETag)
	if err != nil || !got.NotModified || len(got.Body) != 0 {
		t.Fatalf("second read: %+v %v", got, err)
	}
	if got, err = c.ReadFileIfChanged(ctx, "o", "r", "none", ""); err != nil || got.Found {
		t.Fatalf("missing: %+v %v", got, err)
	}
}

// CloseIssue closes an issue or a pull request without touching its body.
func TestCloseIssue(t *testing.T) {
	t.Parallel()
	var got []string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(b))
		if r.URL.Path == "/repos/o/r/issues/9" {
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		io.WriteString(w, `{}`)
	}))
	defer srv.Close()
	w := IssueWriter{C: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}}
	if err := w.CloseIssue(context.Background(), "o", "r", 12); err != nil {
		t.Fatal(err)
	}
	if err := w.CloseIssue(context.Background(), "o", "r", 9); err == nil {
		t.Error("a refusal wasn't an error")
	}
	if len(got) != 2 || got[0] != `PATCH /repos/o/r/issues/12 {"state":"closed"}` {
		t.Errorf("sent %q", got)
	}
	// ReopenIssue opens it again, body left as it is (#34's Undo).
	if err := w.ReopenIssue(context.Background(), "o", "r", 12); err != nil {
		t.Fatal(err)
	}
	if err := w.ReopenIssue(context.Background(), "o", "r", 9); err == nil {
		t.Error("a refused reopen wasn't an error")
	}
	if len(got) != 4 || got[2] != `PATCH /repos/o/r/issues/12 {"state":"open"}` {
		t.Errorf("reopen sent %q", got)
	}
}

// The planner's tasks as issues (#627): FindTask takes only the issue
// Mergepace opened with the very title and text, OpenTask sends the labels
// and says which one GitHub dropped, HasTask reads "#N" refs only.
func TestTaskIssues(t *testing.T) {
	t.Parallel()
	var sent struct {
		Title, Body string
		Labels      []string
	}
	reads := 0
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/issues":
			io.WriteString(w, `{"items":[
				{"number":4,"title":"Show the queue","body":"other text","state":"open","user":{"login":"mergepace[bot]"}},
				{"number":3,"title":"Show the queue","body":"the text","state":"open","user":{"login":"someone"}},
				{"number":2,"title":"Show the queue","body":"the text","state":"closed","user":{"login":"mergepace[bot]"}}]}`)
		case r.URL.Path == "/repos/o/r/issues" && r.Method == http.MethodPost:
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Error(err)
			}
			labels := `[{"name":"agent-ready"},{"name":"agent-strong"}]`
			if sent.Title == "Dropped" {
				labels = `[{"name":"agent-ready"}]`
			}
			io.WriteString(w, `{"number":41,"labels":`+labels+`}`)
		case r.URL.Path == "/repos/o/r/issues":
			io.WriteString(w, `[{"number":5,"title":"Show the queue","body":"newer text","state":"open","user":{"login":"mergepace[bot]"}}]`)
		case r.URL.Path == "/repos/o/r/issues/12":
			reads++
			io.WriteString(w, `{"number":12}`)
		case r.URL.Path == "/repos/o/r/issues/99":
			reads++
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	w := IssueWriter{C: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, Author: func(context.Context) string { return "mergepace[bot]" }}
	ctx := context.Background()
	if ref, err := w.FindTask(ctx, "o/r", "Show the queue", "the text"); err != nil || ref != "#2" {
		t.Errorf("FindTask = %q, %v; want #2", ref, err)
	}
	if ref, err := w.FindTask(ctx, "o/r", "Show the queue", "new text"); err != nil || ref != "" {
		t.Errorf("FindTask of other text = %q, %v", ref, err)
	}
	ref, err := w.OpenTask(ctx, "o/r", "Show the queue", "the text", []string{"agent-ready", "agent-strong"})
	if err != nil || ref != "#41" || sent.Body != "the text" || len(sent.Labels) != 2 || sent.Labels[1] != "agent-strong" {
		t.Errorf("OpenTask = %q, %v; sent %+v", ref, err, sent)
	}
	_, err = w.OpenTask(ctx, "o/r", "Dropped", "the text", []string{"agent-ready", "agent-strong"})
	var dropped *LabelDroppedError
	if !errors.As(err, &dropped) || dropped.DroppedLabel() != "agent-strong" || dropped.Ref != "#41" {
		t.Errorf("a dropped label = %v", err)
	}
	if _, err := (IssueWriter{C: w.C}).OpenTask(ctx, "o/r", "t", "b", nil); err == nil {
		t.Error("opened an issue without knowing its own login")
	}
	if _, err := w.OpenTask(ctx, "not-a-repo", "t", "b", nil); err == nil {
		t.Error("opened an issue in a repository that isn't owner/name")
	}
	for ref, want := range map[string][2]bool{"#12": {true, true}, "#99": {false, true}, "ENG-4": {false, false}, "#0": {false, false}} {
		has, mine, err := w.HasTask(ctx, "o/r", ref)
		if err != nil || has != want[0] || mine != want[1] {
			t.Errorf("HasTask(%s) = %v, %v, %v; want %v", ref, has, mine, err, want)
		}
	}
	if reads != 2 {
		t.Errorf("HasTask read %d issues, want 2: a ref of another form costs no read", reads)
	}
}
