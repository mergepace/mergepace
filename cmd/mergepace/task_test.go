package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// taskSent is one call mergepace task made.
type taskSent struct {
	Method string
	Body   map[string]any
}

// taskServer answers /api/v1/tasks with code and answer, and records each
// call. These tests set MERGEPACE_URL, so they don't run in parallel.
func taskServer(t *testing.T, code int, answer string) *[]taskSent {
	t.Helper()
	var mu sync.Mutex
	var sent []taskSent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tasks" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, `{"error":"wrong call"}`, http.StatusTeapot)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		sent = append(sent, taskSent{r.Method, body})
		mu.Unlock()
		w.WriteHeader(code)
		w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MERGEPACE_URL", srv.URL)
	t.Setenv("MERGEPACE_TOKEN", "k")
	t.Setenv("MERGEPACE_REPO", "")
	t.Setenv("MERGEPACE_AGENT", "")
	return &sent
}

func TestTaskAddSendsEveryField(t *testing.T) {
	sent := taskServer(t, http.StatusCreated, `{"status":"added","ref":"LIN-482","title":"Fix the login page","note":"Mergepace's list is off for this repository."}`)
	out := capture(t)
	code, err := runTask([]string{"add", "--repo", "acme/app", "--ref", "LIN-482", "--title", "Fix the login page", "--url", "https://x.test/1", "--paths", "web/**, api/a.go,", "--done-when", "It works", "--priority", "2", "--agent", "planner-1"})
	if code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if len(*sent) != 1 || (*sent)[0].Method != http.MethodPost {
		t.Fatalf("sent %+v", *sent)
	}
	b := (*sent)[0].Body
	if b["repo"] != "acme/app" || b["ref"] != "LIN-482" || b["title"] != "Fix the login page" || b["url"] != "https://x.test/1" ||
		b["done_when"] != "It works" || b["priority"] != float64(2) || b["agent"] != "planner-1" {
		t.Fatalf("body %v", b)
	}
	if p, _ := b["paths"].([]any); len(p) != 2 || p[0] != "web/**" || p[1] != "api/a.go" {
		t.Fatalf("paths %v", b["paths"])
	}
	if got := out.String(); got != "Added task LIN-482: Fix the login page\nMergepace's list is off for this repository.\n" {
		t.Fatalf("printed %q", got)
	}
}

func TestTaskEditSendsOnlyTheFlagsGiven(t *testing.T) {
	sent := taskServer(t, http.StatusOK, `{"status":"updated","ref":"LIN-482","title":"Fix it"}`)
	out := capture(t)
	if code, err := runTask([]string{"edit", "--repo", "acme/app", "--ref", "LIN-482", "--priority", "0", "--url", ""}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	s := (*sent)[0]
	if s.Method != http.MethodPatch || len(s.Body) != 4 || s.Body["priority"] != float64(0) || s.Body["url"] != "" || s.Body["ref"] != "LIN-482" {
		t.Fatalf("sent %+v", s)
	}
	if _, ok := s.Body["title"]; ok {
		t.Fatalf("a flag not given was sent: %v", s.Body)
	}
	if !strings.HasPrefix(out.String(), "Updated task LIN-482: Fix it\n") {
		t.Fatalf("printed %q", out.String())
	}
}

func TestTaskRemove(t *testing.T) {
	sent := taskServer(t, http.StatusOK, `{"status":"removed","ref":"LIN-482"}`)
	out := capture(t)
	if code, err := runTask([]string{"remove", "--repo", "acme/app", "--ref", "LIN-482"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if s := (*sent)[0]; s.Method != http.MethodDelete || len(s.Body) != 2 || s.Body["ref"] != "LIN-482" {
		t.Fatalf("sent %+v", s)
	}
	if out.String() != "Removed task LIN-482.\n" {
		t.Fatalf("printed %q", out.String())
	}
}

func TestTaskAddOfADoneRef(t *testing.T) {
	taskServer(t, http.StatusOK, `{"status":"ignored","ref":"LIN-1","note":"A task with this ref is done."}`)
	out := capture(t)
	if code, err := runTask([]string{"add", "--repo", "acme/app", "--ref", "LIN-1", "--title", "t"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if out.String() != "Nothing changed: task LIN-1 is done.\n" {
		t.Fatalf("printed %q", out.String())
	}
}

// Mistakes in the command exit 2 before anything is sent, each saying
// what to type instead.
func TestTaskCommandMistakes(t *testing.T) {
	sent := taskServer(t, http.StatusOK, `{}`)
	capture(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "add, edit or remove"},
		{[]string{"list"}, `unknown task command "list"`},
		{[]string{"add", "--repo", "acme/app"}, "add needs --title"},
		{[]string{"edit", "--repo", "acme/app", "--title", "t"}, "edit needs --ref"},
		{[]string{"edit", "--repo", "acme/app", "--ref", "A-1"}, "at least one change"},
		{[]string{"remove", "--repo", "acme/app"}, "remove needs --ref"},
		{[]string{"remove", "--repo", "acme/app", "--ref", "A-1", "--title", "t"}, "flag provided but not defined: -title"},
		{[]string{"add", "--title", "t"}, "say which repository with --repo"},
		{[]string{"add", "--repo", "acme/app", "--priority", "high", "--title", "t"}, "invalid value"},
		{[]string{"add", "--repo", "acme/app", "--title", "t", "extra"}, `unexpected "extra"`},
	} {
		code, err := runTask(tc.args)
		if code != 2 || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %d %v, want 2 with %q", tc.args, code, err, tc.want)
		}
	}
	if len(*sent) != 0 {
		t.Fatalf("a mistaken command called the server: %+v", *sent)
	}
}

// A refusal prints the server's own words and exits 1.
func TestTaskRefusedByTheServer(t *testing.T) {
	taskServer(t, http.StatusForbidden, `{"error":"The server-wide access key (MERGEPACE_API_TOKEN) can't add, change or remove tasks."}`)
	capture(t)
	code, err := runTask([]string{"add", "--repo", "acme/app", "--title", "t"})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "can't add, change or remove tasks") {
		t.Fatalf("%d %v", code, err)
	}
}

// add sends the fields of the one task format too (empty when not given);
// edit only the ones given (#624).
func TestTaskSendsTheFormatFields(t *testing.T) {
	sent := taskServer(t, http.StatusCreated, `{"status":"added","ref":"ENG-5","title":"Export"}`)
	capture(t)
	if code, err := runTask([]string{"add", "--repo", "acme/app", "--ref", "ENG-5", "--title", "Export", "--what", "Export it as CSV.",
		"--after", "ENG-4, #12", "--how-to-check", "go test ./api", "--not-in-task", "The page.", "--design", "tasks design"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	b := (*sent)[0].Body
	if b["what"] != "Export it as CSV." || b["how_to_check"] != "go test ./api" || b["not_in_task"] != "The page." || b["design"] != "tasks design" {
		t.Fatalf("body %v", b)
	}
	if a, _ := b["after"].([]any); len(a) != 2 || a[0] != "ENG-4" || a[1] != "#12" {
		t.Fatalf("after %v", b["after"])
	}
	if code, err := runTask([]string{"add", "--repo", "acme/app", "--title", "Plain"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if b := (*sent)[1].Body; b["what"] != "" || b["design"] != "" {
		t.Fatalf("add without them sends them empty: %v", b)
	}
	if code, err := runTask([]string{"edit", "--repo", "acme/app", "--ref", "ENG-5", "--after", ""}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if s := (*sent)[2]; s.Method != http.MethodPatch || len(s.Body) != 3 {
		t.Fatalf("edit sent %+v", s)
	} else if a, ok := s.Body["after"].([]any); !ok || len(a) != 0 {
		t.Fatalf("edit after: %v", s.Body)
	}
}
