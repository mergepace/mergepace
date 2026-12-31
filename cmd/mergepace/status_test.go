package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const statusBody = `{"repo":"acme/app","agents":1,"target":2,"pace_reason":"Main is green.","main_red":false,"merge_hours":1.5,
"agent_pulls":3,"in_flight":[{"source":"PR #9","paths":["web/**"]}],
"leases":[{"repo":"acme/app","agent":"octo/b1","task":"#5","paths":["api/x.go","api/y.go"],"expires":"2026-11-05T23:00:00Z"}],
"stuck":[{"kind":"review_waiting","ref":"PR #9","why":"No review for 2 hours.","fix":"Start the reviewer."}],"held":["Today's 24 starts are used up."]}`

// fakeReads answers GET /api/v1/leases and /api/v1/status, and records the requests.
func fakeReads(t *testing.T, leases, status string, code int) *[]string {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		w.WriteHeader(code)
		switch r.URL.Path {
		case "/api/v1/leases":
			w.Write([]byte(leases))
		case "/api/v1/status":
			w.Write([]byte(status))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("MERGEPACE_URL", srv.URL)
	t.Setenv("MERGEPACE_TOKEN", "t")
	t.Setenv("MERGEPACE_REPO", "")
	return &seen
}

func captureOut(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	t.Cleanup(func() { stdout = old })
	return &buf
}

func TestLeasesText(t *testing.T) {
	seen := fakeReads(t, `[{"agent":"octo/b1","task":"#5","paths":["api/x.go","api/y.go"],"expires":"2026-11-05T23:00:00Z"}]`, "", 200)
	out := captureOut(t)
	if code, err := runLeases([]string{"--repo", "acme/app"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	want := "#5  octo/b1  api/x.go, api/y.go  until " + clock(time.Date(2026, 11, 5, 23, 0, 0, 0, time.UTC)) + "\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	if len(*seen) != 1 || (*seen)[0] != "GET /api/v1/leases?repo=acme%2Fapp Bearer t" {
		t.Fatalf("requests %v", *seen)
	}
}

func TestLeasesEmptyAndJSON(t *testing.T) {
	fakeReads(t, `[]`, "", 200)
	out := captureOut(t)
	t.Setenv("MERGEPACE_REPO", "acme/app") // the default for --repo
	if code, err := runLeases(nil); code != 0 || err != nil || out.String() != "No claims.\n" {
		t.Fatalf("%d %v %q", code, err, out.String())
	}
	out.Reset()
	if code, err := runLeases([]string{"--json"}); code != 0 || err != nil || out.String() != "[]\n" {
		t.Fatalf("json: %d %v %q", code, err, out.String())
	}
}

func TestStatusTextAndJSON(t *testing.T) {
	fakeReads(t, "", statusBody, 200)
	out := captureOut(t)
	if code, err := runStatus([]string{"--repo", "acme/app"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	for _, want := range []string{"acme/app\n", "Agents: 1 working, 2 wanted. Main is green.\n", "No failing tests on main.\n",
		"Time to merge: 1.5 hours", "Open agent pull requests: 3\n", "Working on #5: octo/b1, until ", "  api/x.go, api/y.go\n",
		"Files in use by PR #9: web/**\n", "Stuck: PR #9: No review for 2 hours. Start the reviewer.\n", "Waiting: Today's 24 starts are used up.\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code, err := runStatus([]string{"--repo", "acme/app", "--json"}); code != 0 || err != nil || !strings.HasPrefix(out.String(), `{"repo":"acme/app"`) {
		t.Fatalf("json: %d %v %q", code, err, out.String())
	}
}

func TestStatusMainRed(t *testing.T) {
	fakeReads(t, "", strings.Replace(statusBody, `"main_red":false`, `"main_red":true`, 1), 200)
	out := captureOut(t)
	if _, err := runStatus([]string{"--repo", "acme/app"}); err != nil || !strings.Contains(out.String(), "Tests fail on main.") {
		t.Fatalf("%v %q", err, out.String())
	}
}

// While the settings can't be read the server sends target_unknown (and
// target 0): the status says how many are wanted is unknown, never "0
// wanted".
func TestStatusTargetUnknown(t *testing.T) {
	body := strings.Replace(statusBody, `"target":2,"pace_reason":"Main is green."`,
		`"target":0,"target_unknown":true,"pace_reason":"Mergepace can't read this repository's settings just now."`, 1)
	fakeReads(t, "", body, 200)
	out := captureOut(t)
	if _, err := runStatus([]string{"--repo", "acme/app"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "Agents: 1 working. Mergepace can't tell yet how many it needs. Mergepace can't read this repository's settings just now.\n") ||
		strings.Contains(got, "0 wanted") {
		t.Fatalf("got %q", got)
	}
}

func TestReadCommandsErrors(t *testing.T) {
	fakeReads(t, `{"error":"Your key works only on acme/app."}`, `{"error":"Your key works only on acme/app."}`, 403)
	captureOut(t)
	for name, run := range map[string]func([]string) (int, error){"leases": runLeases, "status": runStatus} {
		code, err := run([]string{"--repo", "other/x"})
		if code != 1 || err == nil || err.Error() != "Your key works only on acme/app." {
			t.Errorf("%s refused: %d %v", name, code, err)
		}
		if code, err := run(nil); code != 2 || err == nil || !strings.Contains(err.Error(), "--repo") {
			t.Errorf("%s without --repo: %d %v", name, code, err)
		}
		if code, err := run([]string{"--repo", "acme/app", "extra"}); code != 2 || err == nil {
			t.Errorf("%s with a stray word: %d %v", name, code, err)
		}
	}
}

func TestStatusDropsControlCharacters(t *testing.T) {
	esc := `\u001b[2J\u001b]0;pwned\u0007`
	body := `{"repo":"acme/app","pace_reason":"ok` + esc + `",
"leases":[{"agent":"octo/b1` + esc + `","task":"#5\r","paths":["api/x.go\u202e"],"expires":"2026-11-05T23:00:00Z"}],
"in_flight":[{"source":"PR #9\n","paths":["web/**"]}],
"stuck":[{"ref":"PR #9","why":"Why` + esc + `","fix":"Fix\u200b"}],"held":["Held` + esc + `"]}`
	fakeReads(t, `[{"agent":"octo/b1`+esc+`","task":"#5\r","paths":["api/x.go\u202e"],"expires":"2026-11-05T23:00:00Z"}]`, body, 200)
	out := captureOut(t)
	if code, err := runStatus([]string{"--repo", "acme/app"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if code, err := runLeases([]string{"--repo", "acme/app"}); code != 0 || err != nil {
		t.Fatalf("leases: %d %v", code, err)
	}
	got := out.String()
	for _, bad := range []string{"\x1b", "\x07", "\r", "\u202e", "\u200b"} {
		if strings.Contains(got, bad) {
			t.Errorf("output keeps %q:\n%q", bad, got)
		}
	}
	// Escape sequences go whole, not just their ESC (#1930).
	for _, want := range []string{"Agents: 0 working, 0 wanted. ok\n", "Working on #5: octo/b1, until ", "  api/x.go\n",
		"Files in use by PR #9: web/**\n", "Stuck: PR #9: Why Fix\n", "Waiting: Held\n", "#5  octo/b1  api/x.go  until "} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%q", want, got)
		}
	}
}

// A claim with the same files as a pull request says so instead of listing them.
func TestStatusClaimWithSamePathsAsPR(t *testing.T) {
	body := strings.Replace(statusBody, `"paths":["api/x.go","api/y.go"],`, `"same_paths_as":"PR #9",`, 1)
	fakeReads(t, "", body, 200)
	out := captureOut(t)
	if code, err := runStatus([]string{"--repo", "acme/app"}); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if want := "  the files of PR #9\n"; !strings.Contains(out.String(), want) {
		t.Errorf("missing %q in:\n%s", want, out.String())
	}
}
