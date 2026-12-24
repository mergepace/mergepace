package github

import (
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
)

func TestJobAttemptsReadsEveryAttempt(t *testing.T) {
	t.Parallel()
	var query string
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/commits/abc/check-runs" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.Query().Get("filter")
		w.Write([]byte(`{"check_runs":[
			{"id":1,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-16T10:00:00Z"},
			{"id":2,"name":"test","status":"completed","conclusion":"success","started_at":"2026-11-16T10:10:00Z"}]}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.JobAttempts(context.Background(), "acme", "app", "abc")
	if err != nil {
		t.Fatal(err)
	}
	if query != "all" {
		t.Fatalf("filter = %q, want all (every attempt)", query)
	}
	if len(got) != 2 || !got[0].TestsFailed() || got[1].Result != codehost.RunPassed || got[1].ID != 2 {
		t.Fatalf("attempts = %+v", got)
	}
}

func TestFailedTestsReadsAnnotations(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/check-runs/7/annotations" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`[
			{"annotation_level":"failure","title":"","message":"--- FAIL: TestRace (0.01s)\n  x_test.go:9: boom"},
			{"annotation_level":"failure","title":"TestOther","message":"x"},
			{"annotation_level":"failure","title":"TestOther","message":"again"},
			{"annotation_level":"warning","title":"TestWarn","message":"x"},
			{"annotation_level":"failure","title":"Process completed with exit code 1.","message":"x"}]`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.FailedTests(context.Background(), "acme", "app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"TestRace", "TestOther"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tests = %v, want %v", got, want)
	}
}

func TestFailedTestFilesKeepsOnlySafePaths(t *testing.T) {
	t.Parallel()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"annotation_level":"failure","title":"TestA","message":"x","path":"pkg/a_test.go"},
			{"annotation_level":"failure","title":"TestB","message":"x","path":"../../etc/passwd"},
			{"annotation_level":"failure","title":"TestC","message":"x"}]`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	got, err := c.FailedTestFiles(context.Background(), "acme", "app", 7)
	if err != nil {
		t.Fatal(err)
	}
	want := []events.FailedTest{{Name: "TestA", Path: "pkg/a_test.go"}, {Name: "TestB"}, {Name: "TestC"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFailedAttemptSaysWhenOnlyTheRunnerFailed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		body   string
		runner bool
		tests  []events.FailedTest
	}{
		{"lost runner", `[{"annotation_level":"failure","title":"","message":"The self-hosted runner lost communication with the server. Verify the machine is running."}]`, true, nil},
		{"lost hosted runner", `[{"annotation_level":"failure","title":"","message":"The hosted runner lost communication with the server. Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."}]`, true, nil},
		{"lost hosted runner and a test", `[{"annotation_level":"failure","message":"The hosted runner lost communication with the server."},{"annotation_level":"failure","title":"TestA","message":"x"}]`, false, []events.FailedTest{{Name: "TestA"}}},
		{"cancelled", `[{"annotation_level":"failure","title":"Check failure","message":"The operation was canceled."}]`, true, nil},
		{"container set-up out of disk", `[{"annotation_level":"failure","title":"","message":"Failed to initialize container postgres: initdb: No space left on device"}]`, true, nil},
		{"set-up and a test", `[{"annotation_level":"failure","message":"No space left on device"},{"annotation_level":"failure","title":"TestA","message":"x"}]`, false, []events.FailedTest{{Name: "TestA"}}},
		{"both", `[{"annotation_level":"failure","message":"The operation was canceled."},{"annotation_level":"failure","message":"The self-hosted runner lost communication with the server."}]`, true, nil},
		{"runner and a test", `[{"annotation_level":"failure","message":"The operation was canceled."},{"annotation_level":"failure","title":"TestA","message":"x"}]`, false, []events.FailedTest{{Name: "TestA"}}},
		{"another failure", `[{"annotation_level":"failure","message":"exit code 1"}]`, false, nil},
		{"no annotations", `[]`, false, nil},
		{"a warning only", `[{"annotation_level":"warning","message":"The operation was canceled."}]`, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			tests, runner, err := c.FailedAttempt(context.Background(), "acme", "app", 7)
			if err != nil {
				t.Fatal(err)
			}
			if runner != tc.runner || !reflect.DeepEqual(tests, tc.tests) {
				t.Fatalf("got %v, %v; want %v, %v", tests, runner, tc.tests, tc.runner)
			}
		})
	}
}

// GitHub leaves no annotation when a runner dies mid-job, only a step that
// never finished: the job is read then, and only then.
func TestFailedAttemptReadsALostRunnerWithNoAnnotation(t *testing.T) {
	t.Parallel()
	const lost = `{"status":"completed","conclusion":"failure","steps":[{"status":"in_progress","conclusion":null}]}`
	for _, tc := range []struct {
		name, notes, job string
		status           int
		runner           bool
		jobReads         int32
	}{
		{"lost runner", `[]`, lost, 200, true, 1},
		{"a warning beside it", `[{"annotation_level":"warning","message":"old action"}]`, lost, 200, true, 1},
		{"a step failed", `[]`, `{"status":"completed","conclusion":"failure","steps":[{"status":"completed","conclusion":"failure"},{"status":"in_progress"}]}`, 200, false, 1},
		{"every step finished", `[]`, `{"status":"completed","conclusion":"failure","steps":[{"status":"completed","conclusion":"success"}]}`, 200, false, 1},
		{"not an Actions job", `[]`, `{"message":"Not Found"}`, 404, false, 1},
		{"a failure annotation", `[{"annotation_level":"failure","message":"exit code 1"}]`, lost, 200, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/repos/acme/app/actions/jobs/7" {
					reads.Add(1)
					w.WriteHeader(tc.status)
					w.Write([]byte(tc.job))
					return
				}
				w.Write([]byte(tc.notes))
			}))
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			tests, runner, err := c.FailedAttempt(context.Background(), "acme", "app", 7)
			if err != nil || len(tests) != 0 || runner != tc.runner {
				t.Fatalf("got %v, %v, %v; want no tests, %v", tests, runner, err, tc.runner)
			}
			if got := reads.Load(); got != tc.jobReads {
				t.Errorf("%d reads of the job, want %d", got, tc.jobReads)
			}
		})
	}
}
