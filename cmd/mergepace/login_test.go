package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// A fake server: /cli/login is "approved" by the fake browser, which first
// sends a wrong state (refused, still waiting), then the right one.
func TestLoginGetsAndSavesTheKey(t *testing.T) {
	var challenge string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/cli/exchange" {
			http.NotFound(w, r)
			return
		}
		var req struct{ Code, Verifier string }
		json.NewDecoder(r.Body).Decode(&req)
		sum := sha256.Sum256([]byte(req.Verifier))
		if req.Code != "the-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":"wrong"}`)
			return
		}
		io.WriteString(w, `{"token":"mpt_x","role":"builder","repos":["acme/app"],"login":"octo","expires":"2027-01-01T00:00:00Z"}`)
	}))
	defer srv.Close()
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(page string) error {
		p, _ := url.Parse(page)
		q := p.Query()
		challenge = q.Get("challenge")
		go func() {
			back := "http://127.0.0.1:" + q.Get("port") + "/callback"
			resp, err := http.Get(back + "?code=forged&state=wrong")
			if err == nil {
				if resp.StatusCode != http.StatusBadRequest {
					t.Errorf("wrong state answered %d", resp.StatusCode)
				}
				resp.Body.Close()
			}
			resp, err = http.Get(back + "?code=the-code&state=" + url.QueryEscape(q.Get("state")))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	u, _ := url.Parse(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	keys, err := login(ctx, u, io.Discard, "")
	if err != nil || len(keys) != 1 || keys[0].Token != "mpt_x" || keys[0].Role != "builder" || len(keys[0].Repos) != 1 {
		t.Fatalf("login: %+v %v", keys, err)
	}
	k := keys[0]

	dir := t.TempDir()
	oldDir := keyDir
	t.Cleanup(func() { keyDir = oldDir })
	keyDir = func() (string, error) { return filepath.Join(dir, "mergepace"), nil }
	path, err := saveKey(k)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode: %v %v", fi.Mode(), err)
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Fatalf("key directory mode: %v", di.Mode())
	}
	if got, _, err := readKey("builder"); err != nil || got.Token != "mpt_x" {
		t.Fatalf("read back: %+v %v", got, err)
	}
	if _, err := saveKey(workerKey{Role: "admin"}); err == nil || !strings.Contains(err.Error(), "unknown role") {
		t.Fatalf("unknown role saved: %v", err)
	}
}

// #999: the opened page says this CLI keeps several keys (both=1) and
// names the role the line asked for; "Builder and reviewer" brings back
// one key per role, and keys that don't fit together are refused.
func TestLoginBuilderAndReviewer(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, answer)
	}))
	defer srv.Close()
	var opened url.Values
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(page string) error {
		p, _ := url.Parse(page)
		opened = p.Query()
		go func() {
			resp, err := http.Get("http://127.0.0.1:" + opened.Get("port") + "/callback?code=c&state=" + url.QueryEscape(opened.Get("state")))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	u, _ := url.Parse(srv.URL)
	run := func(role string) ([]workerKey, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return login(ctx, u, io.Discard, role)
	}

	answer = `{"token":"mpt_b","role":"builder","repos":["acme/app"],"keys":[` +
		`{"token":"mpt_b","role":"builder","repos":["acme/app"]},{"token":"mpt_r","role":"reviewer","repos":["acme/app"]}]}`
	keys, err := run("both")
	if err != nil || len(keys) != 2 || keys[0].Role != "builder" || keys[1].Role != "reviewer" || keys[1].Token != "mpt_r" || keys[1].Server != srv.URL {
		t.Fatalf("both: %+v %v", keys, err)
	}
	if opened.Get("both") != "1" || opened.Get("role") != "both" {
		t.Fatalf("opened page: %v", opened)
	}
	if _, err := run(""); err != nil || opened.Has("role") || opened.Get("both") != "1" {
		t.Fatalf("no role: %v %v", opened, err)
	}

	for _, bad := range []string{
		`{"token":"mpt_b","role":"builder","keys":[{"token":"mpt_b","role":"builder"},{"token":"mpt_c","role":"builder"}]}`,
		`{"token":"mpt_b","role":"builder","keys":[{"token":"mpt_b","role":"builder"},{"token":"","role":"reviewer"}]}`,
		`{"token":"a","role":"builder","keys":[{"token":"a","role":"builder"},{"token":"b","role":"reviewer"},{"token":"c","role":"x"}]}`,
	} {
		answer = bad
		if keys, err := run("both"); err == nil {
			t.Errorf("%s: accepted %+v", bad, keys)
		}
	}

	// #2438: --role planner picks the planner on the page, and its key is
	// kept; an unknown role is still refused, and the error names it.
	answer = `{"token":"mpt_p","role":"planner","repos":["acme/app"],"keys":[{"token":"mpt_p","role":"planner","repos":["acme/app"]}]}`
	keys, err = run("planner")
	if err != nil || len(keys) != 1 || keys[0].Role != "planner" || keys[0].Token != "mpt_p" || opened.Get("role") != "planner" {
		t.Fatalf("planner: %+v %v, opened %v", keys, err, opened)
	}
	if err := runLogin([]string{"--server", srv.URL, "--role", "admin"}); err == nil || !strings.Contains(err.Error(), "--role builder") || !strings.Contains(err.Error(), "--role planner") {
		t.Errorf("unknown role: %v", err)
	}
}

// logout cancels, then deletes; a key the server no longer knows (401) is
// deleted too; with both roles signed in it asks which.
func TestLogout(t *testing.T) {
	answer := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/work/logout" || r.Header.Get("Authorization") != "Bearer mpt_x" {
			t.Errorf("unexpected call %s", r.URL.Path)
		}
		w.WriteHeader(answer)
	}))
	defer srv.Close()
	dir := t.TempDir()
	oldDir := keyDir
	t.Cleanup(func() { keyDir = oldDir })
	keyDir = func() (string, error) { return dir, nil }
	save := func(role string) string {
		p, err := saveKey(workerKey{Server: srv.URL, Token: "mpt_x", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	b, r := save("builder"), save("reviewer")
	if err := runLogout(nil); err == nil || !strings.Contains(err.Error(), "--role") {
		t.Fatalf("both roles: %v", err)
	}
	answer = http.StatusServiceUnavailable
	if err := runLogout([]string{"--role", "builder"}); err == nil {
		t.Fatal("server down, yet logout said it worked")
	}
	if _, err := os.Stat(b); err != nil {
		t.Fatal("file deleted although the key wasn't cancelled")
	}
	answer = http.StatusOK
	if err := runLogout([]string{"--role", "builder"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Fatal("file kept after logout")
	}
	answer = http.StatusUnauthorized // already expired or cancelled
	if err := runLogout(nil); err != nil {
		t.Fatalf("expired key: %v", err)
	}
	if _, err := os.Stat(r); !os.IsNotExist(err) {
		t.Fatal("file of an expired key kept")
	}
}

// login --code: prints the address and code, waits through pending and
// slow_down, then gets the key.
func TestLoginWithCode(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/device":
			var req struct{ Machine string }
			json.NewDecoder(r.Body).Decode(&req)
			if req.Machine != "box" {
				t.Errorf("machine %q", req.Machine)
			}
			io.WriteString(w, `{"device_code":"dc","user_code":"BCDF-GHJK","interval":5,"expires_in":600}`)
		case "/api/v1/cli/device/token":
			polls++
			switch polls {
			case 1:
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"authorization_pending"}`)
			case 2:
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, `{"error":"slow_down","interval":10}`)
			default:
				io.WriteString(w, `{"token":"mpt_y","role":"reviewer","repos":["acme/app"],"login":"octo"}`)
			}
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	var waits []time.Duration
	var out strings.Builder
	k, err := loginWithCode(context.Background(), u, &out, "box", func(d time.Duration) { waits = append(waits, d) })
	if err != nil || k.Token != "mpt_y" || k.Role != "reviewer" {
		t.Fatalf("login: %+v %v", k, err)
	}
	if !strings.Contains(out.String(), srv.URL+"/cli/device") || !strings.Contains(out.String(), "BCDF-GHJK") {
		t.Fatalf("printed:\n%s", out.String())
	}
	if len(waits) != 3 || waits[0] != 5*time.Second || waits[2] != 10*time.Second {
		t.Fatalf("waits %v, want 5s, 5s, then 10s after slow_down", waits)
	}
}

// login --code --role both: the CLI says it keeps one key per role (both)
// and names the role the page picks first, and both keys of the answer
// come back.
func TestLoginWithCodeAsBoth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/device":
			var req struct {
				Machine string
				Role    string
				Both    bool
			}
			json.NewDecoder(r.Body).Decode(&req)
			if req.Machine != "box" || req.Role != "both" || !req.Both {
				t.Errorf("asked %+v, want machine box, role both, both", req)
			}
			io.WriteString(w, `{"device_code":"dc","user_code":"BCDF-GHJK","interval":1,"expires_in":600}`)
		case "/api/v1/cli/device/token":
			io.WriteString(w, `{"token":"mpt_b","role":"builder","repos":["acme/app"],"login":"octo","keys":[`+
				`{"token":"mpt_b","role":"builder","repos":["acme/app"],"login":"octo"},`+
				`{"token":"mpt_r","role":"reviewer","repos":["acme/app"],"login":"octo"}]}`)
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	keys, err := loginWithCodeAs(context.Background(), u, io.Discard, "box", "both", func(time.Duration) {})
	if err != nil || len(keys) != 2 || keys[0].Role != "builder" || keys[0].Token != "mpt_b" ||
		keys[1].Role != "reviewer" || keys[1].Token != "mpt_r" || keys[1].Server != u.String() {
		t.Fatalf("keys %+v, %v", keys, err)
	}

	// No role named: none is sent, both still is.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/device":
			var req map[string]any
			json.NewDecoder(r.Body).Decode(&req)
			if _, ok := req["role"]; ok || req["both"] != true {
				t.Errorf("asked %v, want no role and both", req)
			}
			io.WriteString(w, `{"device_code":"dc","user_code":"BCDF-GHJK","interval":1,"expires_in":600}`)
		case "/api/v1/cli/device/token":
			io.WriteString(w, `{"token":"mpt_y","role":"reviewer","repos":["acme/app"]}`)
		}
	}))
	defer srv2.Close()
	u2, _ := url.Parse(srv2.URL)
	if keys, err := loginWithCodeAs(context.Background(), u2, io.Discard, "box", "", func(time.Duration) {}); err != nil || len(keys) != 1 || keys[0].Role != "reviewer" {
		t.Fatalf("one key: %+v, %v", keys, err)
	}
}

// The answer's keys are checked before anything is saved: an unknown role,
// two for one role, an empty token or more than one per known role are
// refused; a planner key (#2477) is one of them.
func TestSignInAnswerKeys(t *testing.T) {
	u, _ := url.Parse("https://mp.example")
	key := func(token, role string) answerKey {
		return answerKey{Token: token, Role: role, Repos: []string{"acme/app"}}
	}
	for name, a := range map[string]signInAnswer{
		"unknown role":     {answerKey: key("mpt_a", "admin")},
		"unknown in keys":  {answerKey: key("mpt_b", "builder"), Keys: []answerKey{key("mpt_b", "builder"), key("mpt_x", "both")}},
		"two for one role": {Keys: []answerKey{key("mpt_b", "builder"), key("mpt_c", "builder")}},
		"empty token":      {Keys: []answerKey{key("", "builder")}},
		"three":            {Keys: []answerKey{key("mpt_b", "builder"), key("mpt_r", "reviewer"), key("mpt_c", "reviewer")}},
		"four":             {Keys: []answerKey{key("mpt_b", "builder"), key("mpt_r", "reviewer"), key("mpt_p", "planner"), key("mpt_i", "improver")}},
	} {
		if keys, err := a.keys(u, "mergepace login"); err == nil || keys != nil {
			t.Errorf("%s: %+v, %v; want refused", name, keys, err)
		} else if name == "unknown role" && (!strings.Contains(err.Error(), `unknown role "admin"`) || !strings.Contains(err.Error(), "Run mergepace login again")) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A server from before "Builder and reviewer": the one key at the top.
	keys, err := signInAnswer{answerKey: key("mpt_r", "reviewer")}.keys(u, "mergepace login")
	if err != nil || len(keys) != 1 || keys[0].Token != "mpt_r" || keys[0].Server != u.String() {
		t.Fatalf("one key: %+v, %v", keys, err)
	}
	keys, err = signInAnswer{Keys: []answerKey{key("mpt_b", "builder"), key("mpt_r", "reviewer"), key("mpt_p", "planner")}}.keys(u, "mergepace login")
	if err != nil || len(keys) != 3 || keys[2].Role != "planner" {
		t.Fatalf("with a planner key: %+v, %v", keys, err)
	}
}

func TestLoginAsksWhichServer(t *testing.T) {
	oldIn, oldOut, oldTTY, oldDef := loginIn, loginOut, loginInteractive, defaultServer
	t.Cleanup(func() { loginIn, loginOut, loginInteractive, defaultServer = oldIn, oldOut, oldTTY, oldDef })
	t.Setenv("MERGEPACE_URL", "")
	var out strings.Builder
	loginOut = &out

	// Enter alone takes the build-time default.
	got, err := askServer(bufio.NewReader(strings.NewReader("\n")), "https://hosted.example.com")
	if err != nil || got != "https://hosted.example.com" {
		t.Fatalf("default: %q %v", got, err)
	}
	if !strings.Contains(out.String(), "Which Mergepace server? [https://hosted.example.com]") {
		t.Errorf("question: %q", out.String())
	}
	// A typed answer wins.
	if got, _ = askServer(bufio.NewReader(strings.NewReader(" https://mine.example.com \n")), "https://hosted.example.com"); got != "https://mine.example.com" {
		t.Errorf("typed: %q", got)
	}
	// An answer that isn't an address is explained and asked once more.
	out.Reset()
	got, err = askServer(bufio.NewReader(strings.NewReader("mine.example.com\nhttps://mine.example.com\n")), "")
	if err != nil || got != "https://mine.example.com" {
		t.Errorf("asked again: %q %v", got, err)
	}
	if !strings.Contains(out.String(), "That isn't an address starting with http:// or https://. Type it again") || strings.Count(out.String(), "Which Mergepace server?") != 2 {
		t.Errorf("asked again: %q", out.String())
	}
	// Only once: a second bad answer is returned, and login explains it.
	out.Reset()
	if got, _ = askServer(bufio.NewReader(strings.NewReader("a\nb\nhttps://c.example.com\n")), ""); got != "b" || strings.Count(out.String(), "Which Mergepace server?") != 2 {
		t.Errorf("second bad answer: %q, %q", got, out.String())
	}

	// A bad first answer ended by Ctrl-D (no newline): the input ends before
	// the second answer, so the first comes back and login says what was
	// wrong with it.
	out.Reset()
	if got, err = askServer(bufio.NewReader(strings.NewReader("mine.example.com")), ""); err != nil || got != "mine.example.com" {
		t.Errorf("bad answer then EOF: %q %v", got, err)
	}
	loginInteractive = func() bool { return true }
	defaultServer = ""
	loginIn = strings.NewReader("mine.example.com")
	if err := runLogin(nil); err == nil || !strings.Contains(err.Error(), `"mine.example.com": that isn't an address`) || !strings.Contains(err.Error(), "--server") {
		t.Errorf("bad answer then EOF: %v", err)
	}

	// No terminal: today's error, with the next step.
	loginInteractive = func() bool { return false }
	if err := runLogin(nil); err == nil || !strings.Contains(err.Error(), "--server") {
		t.Errorf("no terminal: %v", err)
	}
	// A terminal, an empty answer and no default: the same error.
	loginInteractive = func() bool { return true }
	defaultServer = ""
	loginIn = strings.NewReader("\n")
	if err := runLogin(nil); err == nil || !strings.Contains(err.Error(), "--server") {
		t.Errorf("empty answer: %v", err)
	}
	// Two answers that aren't addresses: says what was wrong, and the next step.
	loginIn = strings.NewReader("nonsense\nstill nonsense\n")
	if err := runLogin(nil); err == nil || !strings.Contains(err.Error(), "--server") || !strings.Contains(err.Error(), `"still nonsense": that isn't an address`) {
		t.Errorf("bad answer: %v", err)
	}
	// The same for a bad --server, without asking.
	loginInteractive = func() bool { t.Error("asked with --server given"); return true }
	if err := runLogin([]string{"--server", "mergepace.example.com"}); err == nil || !strings.Contains(err.Error(), "that isn't an address starting with http://") {
		t.Errorf("bad --server: %v", err)
	}
	// A password in a bad --server is never printed back.
	for _, bad := range []string{"ftp://u:hunter2@host", "u:hunter2@host", "ftp://u:hunter2@ho st"} {
		err := runLogin([]string{"--server", bad})
		if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "that isn't an address") {
			t.Errorf("bad --server %q: %v", bad, err)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	// A piped stdin or stdout isn't a terminal, so login doesn't ask.
	if isTerminal(r) || isTerminal(w) {
		t.Error("a pipe counts as a terminal")
	}
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Error("a file counts as a terminal")
	}
	w.Close()
	if isTerminal(w) {
		t.Error("a closed file counts as a terminal")
	}
}

// A server that doesn't answer: both sign-ins end with the address of the
// guide's entry, with or without a trailing slash on the server address.
func TestLoginCantReachPointsAtHelp(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close() // nothing listens here any more
	u, _ := url.Parse(addr)
	want := "What to do: https://app.mergepace.com/docs/troubleshooting#cli-cant-reach"
	wantMsg := "Couldn't reach " + shown(u) + ". Check the address, or that the server is running.\n" + want

	_, err := loginWithCode(context.Background(), u, io.Discard, "box", func(time.Duration) {})
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("loginWithCode error = %v, want it to end with %q", err, want)
	}
	if err == nil || err.Error() != wantMsg {
		t.Errorf("loginWithCode error = %v, want %q (the same message as the browser sign-in)", err, wantMsg)
	}
	if err != nil && (strings.Contains(err.Error(), "dial") || strings.Contains(err.Error(), "refused") || strings.Contains(err.Error(), addr+"/docs")) {
		t.Errorf("loginWithCode error = %v: want the address, no raw network error, no link on that server", err)
	}

	// The browser sign-in says so at once and never opens the browser.
	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	opened := false
	openBrowser = func(string) error { opened = true; return nil }
	var out strings.Builder
	_, err = login(context.Background(), u, &out, "")
	if err == nil || err.Error() != wantMsg {
		t.Errorf("login error = %v, want %q", err, wantMsg)
	}
	if opened || out.Len() != 0 {
		t.Errorf("login opened the browser (%v) or printed %q for a server that doesn't answer", opened, out.String())
	}
}

// --help prints the help and exits cleanly, for login, logout and setup.
func TestHelpIsNotAnError(t *testing.T) {
	if err := runLogout([]string{"--help"}); err != nil {
		t.Errorf("logout --help: %v", err)
	}
	if err := runLogin([]string{"--help"}); err != nil {
		t.Errorf("login --help: %v", err)
	}
	if err := runSetup([]string{"--help"}); err != nil {
		t.Errorf("setup --help: %v", err)
	}
}

// #1871: a device sign-in whose key was cancelled meanwhile says so (not
// that the code ran out), and one whose keys couldn't be checked says to
// try again in a moment rather than waiting on.
func TestLoginWithCodeCancelledOrNotChecked(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusBadRequest, `{"error":"access_denied"}`, "this sign-in was cancelled. Run mergepace login --code again"},
		{http.StatusServiceUnavailable, `{"error":"keys_not_checked"}`, "couldn't check the keys. Run mergepace login --code again in a moment"},
		// #1888: the server's own words, when it sends them, in this CLI's style.
		{http.StatusBadRequest, `{"error":"access_denied","error_description":"This sign-in's keys ran out before they were collected. Run mergepace login --code again."}`,
			"this sign-in's keys ran out before they were collected. Run mergepace login --code again"},
		{http.StatusBadRequest, `{"error":"access_denied","error_description":"Mergepace has no record of this sign-in's keys any more, so it can't hand them out. Sign in again: run mergepace login --code."}`,
			"Mergepace has no record of this sign-in's keys any more, so it can't hand them out. Sign in again: run mergepace login --code"},
		// #1898: a description with nothing left once cleaned falls back
		// to this CLI's own words.
		{http.StatusBadRequest, `{"error":"access_denied","error_description":" \u001b\n\u200b "}`, "this sign-in was cancelled. Run mergepace login --code again"},
		// An unknown error code is cleaned too.
		{http.StatusBadRequest, `{"error":"odd\u001b[2J\nthing"}`, "Couldn't sign in (the server answered 400 odd thing). Nothing changed. Run mergepace login again in 1 minute."},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/cli/device":
				io.WriteString(w, `{"device_code":"dc","user_code":"BCDF-GHJK","interval":5,"expires_in":600}`)
			case "/api/v1/cli/device/token":
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}
		}))
		u, _ := url.Parse(srv.URL)
		polls := 0
		_, err := loginWithCode(context.Background(), u, io.Discard, "box", func(time.Duration) { polls++ })
		srv.Close()
		if err == nil || err.Error() != c.want || polls != 1 {
			t.Errorf("%s: %v after %d polls, want %q after 1", c.body, err, polls, c.want)
		}
	}
}

// #1898: the device code's start shows none of the server's text raw. Its
// user code loses control and format characters before it is printed, and
// a refused start ends with the guide's entry (help) or falls back to this
// CLI's own words when nothing of the server's is left once cleaned.
func TestLoginWithCodeStartCleaned(t *testing.T) {
	t.Parallel()

	t.Run("user code", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/cli/device":
				io.WriteString(w, `{"device_code":"dc","user_code":"BCDF\u001b[2J\u202e-GHJK","interval":5,"expires_in":600}`)
			case "/api/v1/cli/device/token":
				io.WriteString(w, `{"token":"mpt_y","role":"builder","repos":["acme/app"],"login":"octo"}`)
			}
		}))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		var out strings.Builder
		if _, err := loginWithCode(context.Background(), u, &out, "box", func(time.Duration) {}); err != nil {
			t.Fatalf("login: %v", err)
		}
		if !strings.Contains(out.String(), "  BCDF-GHJK\n") {
			t.Errorf("printed:\n%q\nwant the user code without its escape and bidi characters", out.String())
		}
		for _, r := range out.String() {
			if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				t.Errorf("printed %U, a control or format character:\n%q", r, out.String())
			}
		}
	})

	// #1917: a user code empty once cleaned, or over userCodeMax runes,
	// isn't printed: the sign-in stops before polling.
	t.Run("user code unusable", func(t *testing.T) {
		t.Parallel()
		for _, code := range []string{"\u001b[2J\u200b ", strings.Repeat("B", userCodeMax+1)} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"device_code": "dc", "user_code": code, "interval": 5, "expires_in": 600})
			}))
			u, _ := url.Parse(srv.URL)
			var out strings.Builder
			_, err := loginWithCode(context.Background(), u, &out, "box", func(time.Duration) {
				t.Errorf("%q: polled with no code shown", code)
			})
			srv.Close()
			if err == nil || !strings.Contains(err.Error(), "can't be shown. Run mergepace login --code again") {
				t.Errorf("%q: error = %v", code, err)
			}
			if out.Len() != 0 {
				t.Errorf("%q: printed %q", code, out.String())
			}
		}
	})

	t.Run("refused start", func(t *testing.T) {
		t.Parallel()
		var body string
		var mu sync.Mutex
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, body)
		}))
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		for _, c := range []struct{ body, want string }{
			{`{"error":"Sign-in is off.","help":"/docs/troubleshooting#x"}`,
				"sign-in is off. What to do: " + srv.URL + "/docs/troubleshooting#x"},
			{`{"error":"Sign-in is off.","help":"https://elsewhere.example/docs/x"}`, "sign-in is off"},
			{`{"error":"\u001b\t \u200b","help":"/docs/troubleshooting#x"}`, "Couldn't ask for a sign-in code (the server answered 403). Nothing changed. Run mergepace login again in 1 minute."},
		} {
			mu.Lock()
			body = c.body
			mu.Unlock()
			_, err := loginWithCode(context.Background(), u, io.Discard, "box", func(time.Duration) {
				t.Errorf("%s: polled after a refused start", c.body)
			})
			if err == nil || err.Error() != c.want {
				t.Errorf("%s: error = %v, want %q", c.body, err, c.want)
			}
		}
	})
}

// #1888: the browser sign-in words the server's refusal as the device
// sign-in words its own errors: lower case first, no full stop. #1898: it
// also points at the guide's entry the server sends (help), shows only a
// path under /docs/ on that server, and falls back to its own words when
// nothing of the server's is left once cleaned.
func TestLoginServerErrorStyle(t *testing.T) {
	var body string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, body)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)

	old := openBrowser
	t.Cleanup(func() { openBrowser = old })
	openBrowser = func(page string) error {
		p, _ := url.Parse(page)
		q := p.Query()
		go func() {
			resp, err := http.Get("http://127.0.0.1:" + q.Get("port") + "/callback?code=c&state=" + url.QueryEscape(q.Get("state")))
			if err == nil {
				resp.Body.Close()
			}
		}()
		return nil
	}
	for _, c := range []struct{ body, want string }{
		{`{"error":"Couldn't check the keys. Run mergepace login again in a moment."}`,
			"couldn't check the keys. Run mergepace login again in a moment"},
		{`{"error":"GitHub isn't answering.","help":"/docs/troubleshooting#host-not-answering"}`,
			"GitHub isn't answering. What to do: " + srv.URL + "/docs/troubleshooting#host-not-answering"},
		{`{"error":"Nope.","help":"https://elsewhere.example/docs/x"}`, "nope"},
		{`{"error":"Nope.","help":"/docs/x\u001b[2J"}`, "nope"},
		{`{"error":" \u001b\n\t​ "}`, "Couldn't sign in (the server answered 503). Nothing changed. Run mergepace login again in 1 minute."},
		// A cut sentence is followed by the help after a space, not ". ".
		{`{"error":"` + strings.Repeat("a", serverSaysMax+5) + `","help":"/docs/troubleshooting#x"}`,
			strings.Repeat("a", serverSaysMax) + "… What to do: " + srv.URL + "/docs/troubleshooting#x"},
		// A help path over helpPathMax bytes isn't shown.
		{`{"error":"Nope.","help":"/docs/` + strings.Repeat("x", helpPathMax) + `"}`, "nope"},
	} {
		mu.Lock()
		body = c.body
		mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := login(ctx, u, io.Discard, "")
		cancel()
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: login error = %v, want %q", c.body, err, c.want)
		}
	}
}

func TestServerSays(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"Couldn't check the keys. Try again.":  "couldn't check the keys. Try again",
		"This sign-in code is wrong.":          "this sign-in code is wrong",
		"Mergepace has no record of this key.": "Mergepace has no record of this key",
		"GitHub can't be reached right now.":   "GitHub can't be reached right now",
		"already lower case":                   "already lower case",
		"  Spaces around.  ":                   "spaces around",
		"":                                     "",
		"A":                                    "a",
		"\x1b[2JHi\u202e.":                     "hi",
		"Red \x1b[31;1mtext\x1b[0m here.":      "red text here",
		"\x1b]0;title\x07Set.":                 "set",
		"\x1b]8;;http://x\x1b\\Link\x1b]8;;\x1b\\.": "link",
		"\u009b2JC1 csi.":            "c1 csi",
		"\u009d0;title\u009cC1 osc.": "c1 osc",
		"\x1b]0;title\u009cEnds C1.": "ends C1",
		"Open \x1b[":                 "open",
		"Lone \x1bXescape.":          "lone escape",
		// A line break inside an escape becomes a space first, so the
		// whole sequence is still dropped (was "31m" before #1947).
		"\x1b[\n31m":           "",
		"Split \x1b[\n31mred.": "split red",
		"Line one.\nLine two.": "line one. Line two",
		"Tab\tand\r\nbreaks.":  "tab and breaks",
		" \x1b\t\n\u200b ":     "",
		"École fermée.":        "école fermée",
	} {
		if got := serverSays(in); got != want {
			t.Errorf("serverSays(%q) = %q, want %q", in, got, want)
		}
	}

	// An over-long sentence is cut on a rune boundary, with "…" to show it.
	long := strings.Repeat("é", serverSaysMax+50)
	got := serverSays(long)
	if want := strings.Repeat("é", serverSaysMax) + "…"; got != want {
		t.Errorf("serverSays(%d runes) = %d runes, want %d", serverSaysMax+50, utf8.RuneCountInString(got), serverSaysMax+1)
	}
	if !utf8.ValidString(got) {
		t.Errorf("serverSays(long) = %q, not valid UTF-8", got)
	}
}

// #1917: the server's text in setup, work and CI sign-in errors is cleaned
// as serverSays cleans it (serverText, worded as the server sent it):
// escape sequences, line breaks and invisible characters never reach the
// terminal.
func TestServerTextCleanedEverywhere(t *testing.T) {
	t.Parallel()

	const dirty = "Bad\x1b[2J‮ key.\nNow."
	answer := func(status int, body map[string]any) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(body)
		}))
	}
	check := func(t *testing.T, what string, err error, want string) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("%s: error = %v, want %q", what, err, want)
		}
	}

	t.Run("setup code refused", func(t *testing.T) {
		t.Parallel()
		srv := answer(http.StatusForbidden, map[string]any{"error": dirty})
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		_, err := tradeSetupCode(context.Background(), u, "c", "box", io.Discard, func(time.Duration) {})
		check(t, "start", err, "Bad key. Now.")
	})
	t.Run("setup approval refused", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			body map[string]any
			want string
		}{
			{map[string]any{"error": "access_denied", "error_description": dirty}, "Bad key. Now."},
			{map[string]any{"error": "odd\x1b[2J\nthing"}, "setting up failed (400 odd thing). Make a new line on Mergepace's Agents screen and run it again"},
			{map[string]any{}, "setting up failed (400). Make a new line on Mergepace's Agents screen and run it again"},
		} {
			body := c.body
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/cli/setup" {
					io.WriteString(w, `{"request":"rq","interval":1}`)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(body)
			}))
			u, _ := url.Parse(srv.URL)
			_, err := tradeSetupCode(context.Background(), u, "c", "box", io.Discard, func(time.Duration) {})
			srv.Close()
			check(t, fmt.Sprint(body), err, c.want)
		}
	})
	t.Run("work waits", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			status int
			want   string
		}{
			{http.StatusUnauthorized, errKeyStopped.Error() + ": Bad key. Now. Run mergepace login again"},
			{http.StatusInternalServerError, "waiting: Bad key. Now."},
		} {
			srv := answer(c.status, map[string]any{"error": dirty})
			w := newTestWorker(&fakeWork{}, srv, "builder", nil)
			_, err := w.waitOffers(context.Background())
			srv.Close()
			check(t, fmt.Sprint(c.status), err, c.want)
		}
		for _, c := range []struct{ problem, want string }{
			{dirty, "Bad key. Now."},
			{"\x1b[2J", "Mergepace can't give this worker work right now"},
		} {
			srv := answer(http.StatusOK, map[string]any{"problem": c.problem})
			w := newTestWorker(&fakeWork{}, srv, "builder", nil)
			_, err := w.waitOffers(context.Background())
			srv.Close()
			check(t, "problem "+fmt.Sprintf("%q", c.problem), err, c.want)
		}
	})
	t.Run("work calls", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			status int
			body   map[string]any
			want   string
		}{
			{http.StatusUnauthorized, map[string]any{"error": dirty}, errKeyStopped.Error() + ": Bad key. Now. Run mergepace login again"},
			{http.StatusConflict, map[string]any{"error": dirty}, "Bad key. Now."},
			{http.StatusConflict, map[string]any{"error": "\x1b[2J"}, "Mergepace answered 409"},
		} {
			srv := answer(c.status, c.body)
			w := newTestWorker(&fakeWork{}, srv, "builder", nil)
			_, err := w.call(context.Background(), "/api/v1/x", w.key.Token, nil, nil)
			srv.Close()
			check(t, fmt.Sprint(c.status, c.body), err, c.want)
		}
	})
	t.Run("CI sign-in", func(t *testing.T) {
		t.Parallel()
		srv := answer(http.StatusForbidden, map[string]any{"error": dirty})
		defer srv.Close()
		u, _ := url.Parse(srv.URL)
		_, err := ciLogin(context.Background(), srv.Client(), u, "ID")
		check(t, "refused", err, "signing in with the CI identity token: Bad key. Now.")
	})
}

// #1930: plain, used for text from the server everywhere in the CLI, drops
// an escape sequence whole, not just its ESC.
func TestPlainDropsEscapes(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"acme/\x1b[31mapp":          "acme/app",
		"\x1b]0;title\x07acme/app":  "acme/app",
		"acme/\u009d8;;x\u009capp":  "acme/app",
		"\x1b[2J\x1b[Hfix-login":    "fix-login",
		"\x1b]0;open title runs on": "",
		"tab\there":                 "tabhere",
	} {
		if got := plain(in); got != want {
			t.Errorf("plain(%q) = %q, want %q", in, got, want)
		}
	}
}
