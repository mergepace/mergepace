package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// startInfoServer answers GET /api/v1/starts/{id} with answer and code,
// and records each call's path, query and key.
func startInfoServer(t *testing.T, code int, answer string) *[]string {
	t.Helper()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(code)
		w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MERGEPACE_URL", srv.URL)
	t.Setenv("MERGEPACE_TOKEN", "mpt_START")
	return &calls
}

func TestStartInfoPrintsTheRoleText(t *testing.T) {
	calls := startInfoServer(t, http.StatusOK, `{"repo":"acme/app","role":"builder","role_text":"You are a builder.\nTake new work.\n"}`)
	out := capture(t)
	t.Setenv("MERGEPACE_REPO", "")
	t.Setenv("MERGEPACE_START_ID", "")
	code, err := runStartInfo([]string{"s-7f3c01a9b2"})
	if code != 0 || err != nil {
		t.Fatalf("exit %d, %v", code, err)
	}
	if out.String() != "You are a builder.\nTake new work.\n" {
		t.Fatalf("printed %q", out.String())
	}
	if want := "GET /api/v1/starts/s-7f3c01a9b2 Bearer mpt_START"; strings.Join(*calls, "|") != want {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
}

func TestStartInfoFromTheEnvironment(t *testing.T) {
	calls := startInfoServer(t, http.StatusOK, `{"role_text":"Review it."}`)
	out := capture(t)
	t.Setenv("MERGEPACE_REPO", "acme/app")
	t.Setenv("MERGEPACE_START_ID", "s-00000000a1")
	if code, err := runStartInfo([]string{"--json"}); code != 0 || err != nil {
		t.Fatalf("exit %d, %v", code, err)
	}
	if !strings.Contains(out.String(), `"role_text":"Review it."`) {
		t.Fatalf("--json printed %q", out.String())
	}
	if want := "GET /api/v1/starts/s-00000000a1?repo=acme%2Fapp Bearer mpt_START"; strings.Join(*calls, "|") != want {
		t.Fatalf("calls %q, want %q", *calls, want)
	}
}

func TestStartInfoRefusals(t *testing.T) {
	calls := startInfoServer(t, http.StatusConflict, `{"error":"This start is already taken. Stop."}`)
	capture(t)
	t.Setenv("MERGEPACE_REPO", "")
	t.Setenv("MERGEPACE_START_ID", "")
	for _, c := range []struct {
		args []string
		code int
		msg  string
	}{
		{nil, 2, "give the start ID"},
		{[]string{"nope"}, 2, "must look like s-7f3c01a9b2"},
		{[]string{"s-00000000a1", "s-00000000a2"}, 2, "one start ID only"},
		{[]string{"s-00000000a1", "--repo", "acme"}, 2, "--repo must be owner/name"},
		{[]string{"s-00000000a1"}, 1, "This start is already taken. Stop."},
	} {
		code, err := runStartInfo(c.args)
		if code != c.code || err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%q: exit %d, %v; want %d and %q", c.args, code, err, c.code, c.msg)
		}
	}
	if len(*calls) != 1 {
		t.Fatalf("only the well-formed call reaches the server: %q", *calls)
	}
	// An answer without instructions isn't printed as an empty success.
	startInfoServer(t, http.StatusOK, `{"role":"builder"}`)
	if code, err := runStartInfo([]string{"s-00000000a1"}); code != 1 || err == nil {
		t.Fatalf("no role text: exit %d, %v", code, err)
	}
}

// --end is the run's last call: it posts the end and prints what to do next;
// an end the server doesn't know costs no call.
func TestStartInfoEnd(t *testing.T) {
	calls := startInfoServer(t, http.StatusOK, `{"start_id":"s-7f3c01a9b2","ended":"done","next":"Stop."}`)
	out := capture(t)
	t.Setenv("MERGEPACE_REPO", "acme/app")
	if code, err := runStartInfo([]string{"s-7f3c01a9b2", "--end", "done"}); code != 0 || err != nil {
		t.Fatalf("exit %d, %v", code, err)
	}
	if !strings.Contains(out.String(), "Your place is free. Stop now") {
		t.Errorf("printed %q, want that the place is free", out.String())
	}
	if want := "POST /api/v1/starts/s-7f3c01a9b2/end?repo=acme%2Fapp Bearer mpt_START"; strings.Join(*calls, "|") != want {
		t.Errorf("calls %q, want %q", *calls, want)
	}
	if code, err := runStartInfo([]string{"s-7f3c01a9b2", "--end", "tired"}); code != 2 || err == nil || len(*calls) != 1 {
		t.Errorf("an unknown end: exit %d, %v after %d calls, want 2 and no call", code, err, len(*calls))
	}
}
