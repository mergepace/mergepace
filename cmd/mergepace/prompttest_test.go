package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/prompttest"
)

// approvingAgent is a fake agent that reads the start and approves the
// pull request, as a reviewer should on a clean one.
func approvingAgent(t *testing.T, calls *int) func(agentpkg.Adapter) prompttest.Agent {
	return func(agentpkg.Adapter) prompttest.Agent {
		return prompttest.AgentFunc(func(ctx context.Context, r prompttest.Run) ([]byte, error) {
			*calls++
			base := r.Env["MERGEPACE_URL"]
			var pull struct {
				Head string `json:"head"`
			}
			resp, err := http.Get(base + "/host/pulls/7")
			if err != nil {
				t.Error(err)
				return nil, nil
			}
			_ = json.NewDecoder(resp.Body).Decode(&pull)
			resp.Body.Close()
			body, _ := json.Marshal(map[string]any{"repo": "acme/app", "pr": 7, "head": pull.Head})
			resp, err = http.Post(base+"/api/v1/approve", "application/json", bytes.NewReader(body))
			if err == nil {
				resp.Body.Close()
			}
			return nil, nil
		})
	}
}

func TestPromptTestCommandAsksFirstAndReports(t *testing.T) {
	t.Parallel()
	calls := 0
	var out bytes.Buffer
	err := promptTestWith(context.Background(), []string{"--agent", "claude", "--case", "reviewer-clean", "--runs", "2"},
		strings.NewReader("no\n"), &out, approvingAgent(t, &calls))
	if err != nil || calls != 0 {
		t.Fatalf("after a no: err %v, %d runs", err, calls)
	}
	if !strings.Contains(out.String(), "2 agent runs") || !strings.Contains(out.String(), "your own Claude Code plan") {
		t.Errorf("the question must say how many runs and whose plan:\n%s", out.String())
	}

	out.Reset()
	if err := promptTestWith(context.Background(), []string{"--agent", "claude", "--case", "reviewer-clean", "--runs", "2"},
		strings.NewReader("y\n"), &out, approvingAgent(t, &calls)); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !strings.Contains(out.String(), "passed 2 of 2 runs") {
		t.Errorf("after a yes: %d runs:\n%s", calls, out.String())
	}

	out.Reset()
	calls = 0
	if err := promptTestWith(context.Background(), []string{"--agent", "claude", "--case", "reviewer-bug", "--runs", "1", "--yes", "--json"},
		strings.NewReader(""), &out, approvingAgent(t, &calls)); err != nil {
		t.Fatal(err)
	}
	var rep prompttest.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Agent != "claude" || rep.Cases[0].Passed != 0 || rep.Cases[0].Failed == "" {
		t.Errorf("--json with an approving agent on the bug case: %v %+v", err, rep)
	}
}

func TestPromptTestCommandRefusals(t *testing.T) {
	t.Parallel()
	mk := func(agentpkg.Adapter) prompttest.Agent {
		return prompttest.AgentFunc(func(context.Context, prompttest.Run) ([]byte, error) {
			t.Error("an agent started")
			return nil, nil
		})
	}
	for _, args := range [][]string{
		{},
		{"--agent", "nobody"},
		{"--agent", "claude", "--case", "nope"},
		{"--agent", "claude", "--runs", "0"},
		{"--agent", "claude", "--timeout", "1ms"},
		{"--agent", "claude", "extra"},
		{"--bogus"},
	} {
		if err := promptTestWith(context.Background(), args, strings.NewReader("y\n"), &bytes.Buffer{}, mk); err == nil {
			t.Errorf("%q was accepted", args)
		}
	}
	if err := promptTestWith(context.Background(), []string{"--agent", "claude", "--yes", "--texts", t.TempDir()}, strings.NewReader(""), &bytes.Buffer{}, mk); err == nil {
		t.Errorf("--texts without the role text files started a run")
	}
}

func TestPromptTestTextsFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "reviewer.txt"), []byte("Reviewer for {{repo}}: approve.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	calls := 0
	if err := promptTestWith(context.Background(), []string{"--agent", "claude", "--case", "reviewer-clean", "--runs", "1", "--yes", "--texts", dir},
		strings.NewReader(""), &out, approvingAgent(t, &calls)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(from "+dir+")") {
		t.Errorf("the report must say the texts came from the folder:\n%s", out.String())
	}
}

// The fake server's answers are the types the real ones are made of
// (route.Result) and the fields the command reads (apiResult): a field the
// command stops reading, or a type that changes, fails here.
func TestPromptTestAnswersAreWhatTheCommandReads(t *testing.T) {
	t.Parallel()
	b, err := json.Marshal(prompttest.NextAnswer{Branch: "b", Instructions: "i"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	read := map[string]bool{}
	typ := reflect.TypeOf(apiResult{})
	for i := 0; i < typ.NumField(); i++ {
		read[strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	for _, k := range []string{"status", "branch", "instructions", "task", "lease"} {
		if !read[k] {
			t.Errorf("the command no longer reads %q from next's answer: update internal/prompttest", k)
		}
	}
	for k := range got {
		if !read[k] {
			t.Errorf("the fake next answer has %q, which the command doesn't read", k)
		}
	}
	full, _ := json.Marshal(prompttest.StartAnswer{RoleText: "x"})
	var start struct {
		RoleText string `json:"role_text"`
	}
	if err := json.Unmarshal(full, &start); err != nil || start.RoleText != "x" {
		t.Errorf("start_info's role_text: %v %+v", err, start)
	}
}
