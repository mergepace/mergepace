package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

func pkce(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(s[:])
}

// #466: the browser approval makes a worker key for the chosen role and
// repositories; the CLI gets it only with the one-time code and its
// verifier.
func TestCLILogin(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	verifier := strings.Repeat("v", 43)
	q := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(verifier)}}

	if code, _ := get(t, c, srv.URL+"/cli/login?port=80&state=x&challenge=y"); code != http.StatusBadRequest {
		t.Fatalf("bad link: %d", code)
	}
	if code, page := get(t, c, srv.URL+"/cli/login?"+q.Encode()); code != http.StatusOK || !strings.Contains(page, "Connect this computer") ||
		!strings.Contains(page, `<span class="choice-title">Reviewer</span><span class="choice-line">Reviews and merges pull requests, never takes tasks</span>`) || !strings.Contains(page, `name="repo"`) {
		t.Fatalf("page: %d %s", code, page)
	}
	approve := func(v url.Values) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/login", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	form := func(extra url.Values) url.Values {
		v := url.Values{}
		for k, x := range q {
			v[k] = x
		}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	if r := approve(form(url.Values{"repo": {"acme/app"}})); r.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("no role: %d", r.StatusCode)
	}
	r := approve(form(url.Values{"role": {"reviewer"}, "repo": {"acme/app"}}))
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode != http.StatusSeeOther || loc.Host != "127.0.0.1:54321" || loc.Path != "/callback" || loc.Query().Get("state") != q.Get("state") {
		t.Fatalf("approve: %d %s", r.StatusCode, r.Header.Get("Location"))
	}
	if strings.Contains(loc.String(), agenttoken.Prefix) {
		t.Fatal("the key is in the address")
	}
	code := loc.Query().Get("code")

	exchange := func(code, verifier string) (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+verifier+`"}`)
	}
	// The sign-in is in the event log.
	logged := false
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.WorkerKeyMade && e.Agent == "octo" && strings.Contains(e.Detail, "reviewer access key for acme/app") {
			logged = true
		}
	}
	if !logged {
		t.Fatal("no worker_key_made event")
	}
	// A wrong verifier uses the code up, and the key it would have given
	// is cancelled.
	before := liveWorkerKeys(app)
	if st, _ := exchange(code, strings.Repeat("w", 43)); st != http.StatusBadRequest {
		t.Fatalf("wrong verifier: %d", st)
	}
	if liveWorkerKeys(app) != before-1 {
		t.Fatal("the unclaimed key still works")
	}
	if st, _ := exchange(code, verifier); st != http.StatusBadRequest {
		t.Fatalf("code used twice: %d", st)
	}
	// Again, the right way.
	r = approve(form(url.Values{"role": {"reviewer"}, "repo": {"acme/app"}}))
	loc, _ = url.Parse(r.Header.Get("Location"))
	st, out := exchange(loc.Query().Get("code"), verifier)
	if st != http.StatusOK || out["role"] != "reviewer" {
		t.Fatalf("exchange: %d %v", st, out)
	}
	tok := out["token"].(string)
	cl, err := app.Tokens.Check(tok, time.Now())
	if err != nil || cl.Kind != agenttoken.KindWorker || !cl.Serves("acme/app") || cl.Role != "reviewer" {
		t.Fatalf("access key: %+v %v", cl, err)
	}
	// The key works for start keys, and logout cancels it.
	if st, _ := post(t, srv.URL+"/api/v1/work/start-key", tok, `{"repo":"acme/app"}`); st != http.StatusOK {
		t.Fatalf("start key: %d", st)
	}
	if st, _ := post(t, srv.URL+"/api/v1/work/logout", tok, `{}`); st != http.StatusOK {
		t.Fatalf("logout: %d", st)
	}
	if st, _ := post(t, srv.URL+"/api/v1/work/start-key", tok, `{"repo":"acme/app"}`); st != http.StatusUnauthorized {
		t.Fatalf("after logout: %d", st)
	}
	// #2477: no planner key while the planner setting is off (fail
	// closed), however the role came in.
	before = liveWorkerKeys(app)
	if r := approve(form(url.Values{"role": {"planner"}, "repo": {"acme/app"}})); r.StatusCode != http.StatusUnprocessableEntity || liveWorkerKeys(app) != before {
		t.Fatalf("planner off: %d, %d keys (was %d)", r.StatusCode, liveWorkerKeys(app), before)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = config.PlannerQuestions }); err != nil {
		t.Fatal(err)
	}
	// With it on, the planner role is accepted, though this page doesn't
	// offer it; its start keys are planners'. Unknown roles are still
	// refused.
	r = approve(form(url.Values{"role": {"planner"}, "repo": {"acme/app"}}))
	loc, _ = url.Parse(r.Header.Get("Location"))
	if st, out = exchange(loc.Query().Get("code"), verifier); st != http.StatusOK || out["role"] != "planner" {
		t.Fatalf("planner: %d %v", st, out)
	}
	if st, sk := post(t, srv.URL+"/api/v1/work/start-key", out["token"].(string), `{"repo":"acme/app"}`); st != http.StatusOK || sk["role"] != "planner" {
		t.Fatalf("a planner's start key: %d %v", st, sk)
	}
	for _, role := range []string{"planners", "Planner"} {
		if r := approve(form(url.Values{"role": {role}, "repo": {"acme/app"}})); r.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("role %q: %d, want refused", role, r.StatusCode)
		}
	}
	// Without write access to a picked repository: refused.
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	forgetPerms(app)
	if r := approve(form(url.Values{"role": {"builder"}, "repo": {"acme/app"}})); r.StatusCode != http.StatusForbidden {
		t.Fatalf("without write: %d", r.StatusCode)
	}
}

// #466: one person holds at most maxWorkerKeysPerMaker working worker keys.
func TestWorkerKeysPerMaker(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	now := time.Now()
	login := "octo" // the account signIn uses
	for i := 0; i < maxWorkerKeysPerMaker; i++ {
		_, cl, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", login, 1, now)
		app.Issued.Add(cl, now)
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	v := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(strings.Repeat("v", 43))}, "role": {"builder"}, "repo": {"acme/app"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/login", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("over the cap: %d", resp.StatusCode)
	}
}

func liveWorkerKeys(app *Server) int {
	n := 0
	for _, t := range app.Issued.Live(app.Now()) {
		if t.Kind == agenttoken.KindWorker {
			n++
		}
	}
	return n
}

// An expired code's key is cancelled when the codes are next swept; a
// server without MERGEPACE_TOKEN_KEY says so up front.
func TestCLILoginExpiredCodeAndOff(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	q := "port=54321&state=state-0123456789abcdef&challenge=" + pkce(strings.Repeat("v", 43))
	if _, page := get(t, c, srv.URL+"/cli/login?"+q); !strings.Contains(html.UnescapeString(page), "doesn't make access keys") || strings.Contains(page, `action="/cli/login"`) {
		t.Fatal("no notice on a server without keys")
	}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok, cl, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "octo", 1, now)
	app.Issued.Add(cl, now)
	code, _ := app.keepCLICode([]string{tok}, pkce(strings.Repeat("v", 43)), now)
	now = now.Add(cliCodeFor)
	if st, _ := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+strings.Repeat("v", 43)+`"}`); st != http.StatusBadRequest {
		t.Fatalf("expired code: %d", st)
	}
	if got, _ := app.Issued.Get(cl.Nonce); got.Cancelled.IsZero() {
		t.Fatal("an expired code's key still works")
	}
}

// #796: the worker-key limit counts the signed-in account's keys by
// account ID. Keys made by account 2 when it held the login octo don't
// count for octo now (account 1); keys account 1 made under its former
// login do.
func TestWorkerKeysPerMakerFollowTheAccount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		login string
		id    int64
		want  int
	}{
		{"the old login's keys of another account", "octo", 2, http.StatusSeeOther},
		{"this account's keys under its former login", "octo-old", 1, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, app, h, c := signedInMergeSite(t)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			h.mu.Lock()
			h.perm = "write"
			h.mu.Unlock()
			now := time.Now()
			for i := 0; i < maxWorkerKeysPerMaker; i++ {
				_, cl, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", tc.login, tc.id, now)
				app.Issued.Add(cl, now)
			}
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			v := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(strings.Repeat("v", 43))}, "role": {"builder"}, "repo": {"acme/app"}}
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/login", strings.NewReader(v.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", srv.URL)
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if got := resp.StatusCode; got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

// #999: the page preselects the role the CLI's line names; a CLI that
// keeps several keys (both=1) is offered "Builder and reviewer", and one
// approval makes one key per role in one setup group.
func TestCLILoginBuilderAndReviewer(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	verifier := strings.Repeat("v", 43)
	base := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(verifier)}}
	with := func(extra ...string) url.Values {
		v := url.Values{}
		for k, x := range base {
			v[k] = x
		}
		for i := 0; i+1 < len(extra); i += 2 {
			v.Add(extra[i], extra[i+1])
		}
		return v
	}
	const both = `value="both"`

	// An older CLI (no both=1) isn't offered both: the page says to update
	// it, and names the line that gets both roles.
	const bothLine = "To serve both roles, update mergepace, then run <code>mergepace login --role both</code>."
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("role", "both").Encode()); strings.Contains(page, both) ||
		!strings.Contains(page, bothLine) || strings.Contains(page, "login twice") || strings.Contains(page, " checked") {
		t.Fatalf("older CLI: %s", page)
	}
	// The role from the line is picked; nothing is picked without one.
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("both", "1", "role", "reviewer").Encode()); !strings.Contains(page, `value="reviewer" checked`) ||
		!strings.Contains(page, both) || strings.Contains(page, "To serve both roles") || !strings.Contains(page, `name="both" value="1"`) {
		t.Fatalf("reviewer line: %s", page)
	}
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("both", "1", "role", "both").Encode()); !strings.Contains(page, `value="both" checked`) ||
		!strings.Contains(page, "its approvals don't count") {
		t.Fatalf("both line: %s", page)
	}
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("both", "1", "role", "admin").Encode()); strings.Contains(page, " checked") {
		t.Fatalf("unknown role picked: %s", page)
	}
	// The device page offers both when the CLI keeps one key per role
	// (mergepace login --code --role both), and not otherwise.
	devicePage := func(ask string) string {
		t.Helper()
		st, out := post(t, srv.URL+"/api/v1/cli/device", "", ask)
		if st != http.StatusOK {
			t.Fatalf("device start: %d %v", st, out)
		}
		v := url.Values{"user_code": {out["user_code"].(string)}}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/device", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if page := devicePage(`{"machine":"box","role":"both","both":true}`); !strings.Contains(page, `value="both" checked`) ||
		!strings.Contains(page, "What may it do?<") || strings.Contains(page, "To serve both roles") {
		t.Fatalf("device page, both: %s", page)
	}
	if page := devicePage(`{"machine":"box"}`); strings.Contains(page, both) || !strings.Contains(page, bothLine) {
		t.Fatalf("device page, one key: %s", page)
	}

	approve := func(v url.Values) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/login", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b)
	}
	// "both" from a CLI that didn't say it keeps several keys: refused,
	// nothing made.
	before := liveWorkerKeys(app)
	if r, _ := approve(with("role", "both", "repo", "acme/app")); r.StatusCode != http.StatusUnprocessableEntity || liveWorkerKeys(app) != before {
		t.Fatalf("both from an older CLI: %d", r.StatusCode)
	}
	// A problem shows the page again with the picked role still picked.
	if r, page := approve(with("both", "1", "role", "both")); r.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, `value="both" checked`) {
		t.Fatalf("no repository: %d %s", r.StatusCode, page)
	}

	r, _ := approve(with("both", "1", "role", "both", "repo", "acme/app"))
	loc, _ := url.Parse(r.Header.Get("Location"))
	if r.StatusCode != http.StatusSeeOther || loc.Host != "127.0.0.1:54321" || liveWorkerKeys(app) != before+2 {
		t.Fatalf("approve both: %d %s, %d keys", r.StatusCode, r.Header.Get("Location"), liveWorkerKeys(app)-before)
	}
	st, out := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+loc.Query().Get("code")+`","verifier":"`+verifier+`"}`)
	keys, _ := out["keys"].([]any)
	if st != http.StatusOK || len(keys) != 2 || out["role"] != "builder" {
		t.Fatalf("exchange: %d %v", st, out)
	}
	var group string
	for i, want := range []string{"builder", "reviewer"} {
		k := keys[i].(map[string]any)
		cl, err := app.Tokens.Check(k["token"].(string), time.Now())
		if err != nil || cl.Kind != agenttoken.KindWorker || cl.Role != want || k["role"] != want || !cl.Serves("acme/app") || cl.Group == "" {
			t.Fatalf("key %d: %+v %v", i, cl, err)
		}
		if i == 0 {
			group = cl.Group
			if k["token"] != out["token"] {
				t.Fatal("the first key isn't the one at the top")
			}
		} else if cl.Group != group {
			t.Fatalf("not one setup group: %q %q", group, cl.Group)
		}
	}
	made := 0
	for _, e := range app.Events.Recent("acme/app", 20) {
		if e.Kind == events.WorkerKeyMade && (strings.HasPrefix(e.Detail, "builder access key") || strings.HasPrefix(e.Detail, "reviewer access key")) {
			made++
		}
	}
	if made < 2 {
		t.Fatalf("worker_key_made events: %d", made)
	}

	// A wrong verifier cancels both keys of the sign-in.
	r, _ = approve(with("both", "1", "role", "both", "repo", "acme/app"))
	loc, _ = url.Parse(r.Header.Get("Location"))
	n := liveWorkerKeys(app)
	if st, _ := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+loc.Query().Get("code")+`","verifier":"`+strings.Repeat("w", 43)+`"}`); st != http.StatusBadRequest || liveWorkerKeys(app) != n-2 {
		t.Fatalf("wrong verifier: %d, %d keys left of %d", st, liveWorkerKeys(app), n)
	}
	// One role still makes one key in a group of its own.
	r, _ = approve(with("both", "1", "role", "builder", "repo", "acme/app"))
	loc, _ = url.Parse(r.Header.Get("Location"))
	st, out = post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+loc.Query().Get("code")+`","verifier":"`+verifier+`"}`)
	if keys, _ := out["keys"].([]any); st != http.StatusOK || len(keys) != 1 {
		t.Fatalf("one role: %d %v", st, out)
	}
	if cl, err := app.Tokens.Check(out["token"].(string), time.Now()); err != nil || cl.Group != "" {
		t.Fatalf("one role's group: %+v %v", cl, err)
	}
}

// #1860: a key cancelled after the code is approved and before it is
// exchanged isn't handed out (the key list decides, not the signature
// alone), and the rest of that sign-in is cancelled too.
func TestCLIExchangeCancelledMeanwhile(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := signedInMergeSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok1, cl1, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "octo", 1, now)
	tok2, cl2, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "reviewer", "octo", 1, now)
	app.Issued.Add(cl1, now)
	app.Issued.Add(cl2, now)
	verifier := strings.Repeat("v", 43)
	code, _ := app.keepCLICode([]string{tok1, tok2}, pkce(verifier), now)
	if _, err := app.Issued.Cancel(cl2.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	st, out := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+verifier+`"}`)
	if st != http.StatusBadRequest || out["token"] != nil || out["keys"] != nil {
		t.Fatalf("a cancelled key handed out: %d %v", st, out)
	}
	if msg, _ := out["error"].(string); msg != signInRefused(agenttoken.ErrCancelled, "mergepace login") {
		t.Fatalf("message %q", msg)
	}
	if got, _ := app.Issued.Get(cl1.Nonce); got.Cancelled.IsZero() {
		t.Fatal("the rest of the sign-in still works")
	}
}

// #1871: when the key list can't vouch for the keys right now (ErrNotRead),
// the sign-in is still cancelled (fail closed), but the answer is 503 "try
// again in a moment", not "wrong, used or too old". A sign-in that goes
// through leaves the keys' "last used" as it was.
func TestCLIExchangeKeysNotChecked(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := signedInMergeSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	tok1, cl1, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "octo", 1, now)
	tok2, cl2, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "reviewer", "octo", 1, now)
	app.Issued.Add(cl1, now)
	app.Issued.Add(cl2, now)
	verifier := strings.Repeat("v", 43)

	code, _ := app.keepCLICode([]string{tok1}, pkce(verifier), now)
	if st, out := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+verifier+`"}`); st != http.StatusOK || out["token"] != tok1 {
		t.Fatalf("exchange: %d %v", st, out)
	}
	if got, _ := app.Issued.Get(cl1.Nonce); !got.LastUsed.IsZero() {
		t.Fatalf("the hand-out recorded a use: %v", got.LastUsed)
	}

	// The code host can't say which repository is at the name right now.
	app.Issued.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	code, _ = app.keepCLICode([]string{tok2}, pkce(verifier), now)
	st, out := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+verifier+`"}`)
	if st != http.StatusServiceUnavailable || out["token"] != nil || out["keys"] != nil {
		t.Fatalf("keys not checked: %d %v", st, out)
	}
	if msg, _ := out["error"].(string); msg != msgKeysNotChecked {
		t.Fatalf("message %q", msg)
	}
	if got, _ := app.Issued.Get(cl2.Nonce); got.Cancelled.IsZero() {
		t.Fatal("the sign-in wasn't cancelled")
	}
}

// #1898: the browser exchange says why a sign-in's keys were refused, in
// the same words as the device code's (for mergepace login), and cancels
// every key of the sign-in.
func TestCLIExchangeRefusedWords(t *testing.T) {
	t.Parallel()

	srv, app, _, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h := &repoIDHost{}
	h.set("acme/app", "42")
	withRepoIDs(app, h)
	host := app.GitHub.Host()
	now := time.Now()
	app.Now = func() time.Time { return now }
	verifier := strings.Repeat("v", 43)
	exchange := func(toks ...string) (int, string) {
		t.Helper()
		code, _ := app.keepCLICode(toks, pkce(verifier), now)
		st, out := post(t, srv.URL+"/api/v1/cli/exchange", "", `{"code":"`+code+`","verifier":"`+verifier+`"}`)
		if out["token"] != nil || out["keys"] != nil {
			t.Fatalf("keys handed out: %d %v", st, out)
		}
		msg, _ := out["error"].(string)
		return st, msg
	}
	make2 := func() (string, string, agenttoken.Claims, agenttoken.Claims) {
		t.Helper()
		repo := []agenttoken.Repo{{Name: "acme/app", Host: host, ID: "42"}}
		tok1, cl1, err1 := app.Tokens.MakeWorkerFor(repo, "builder", "octo", 1, now)
		tok2, cl2, err2 := app.Tokens.MakeWorkerFor(repo, "reviewer", "octo", 1, now)
		if err1 != nil || err2 != nil {
			t.Fatal(err1, err2)
		}
		app.Issued.Add(cl1, now)
		app.Issued.Add(cl2, now)
		return tok1, tok2, cl1, cl2
	}
	cancelled := func(cls ...agenttoken.Claims) bool {
		for _, cl := range cls {
			if got, _ := app.Issued.Get(cl.Nonce); got.Cancelled.IsZero() {
				return false
			}
		}
		return true
	}

	// One key cancelled meanwhile.
	tok1, tok2, cl1, cl2 := make2()
	if _, err := app.Issued.Cancel(cl2.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	if st, msg := exchange(tok1, tok2); st != http.StatusBadRequest || msg != signInRefused(agenttoken.ErrCancelled, "mergepace login") || !cancelled(cl1, cl2) {
		t.Fatalf("cancelled: %d %q", st, msg)
	}
	if !strings.HasSuffix(signInRefused(agenttoken.ErrCancelled, "mergepace login"), " Sign in again: run mergepace login.") {
		t.Fatal("the browser sign-in's words name mergepace login")
	}

	// The repository replaced by another of the same name.
	tok1, tok2, cl1, cl2 = make2()
	h.set("acme/app", "43")
	if st, msg := exchange(tok1, tok2); st != http.StatusBadRequest || msg != signInRefused(agenttoken.ErrReplaced, "mergepace login") || !cancelled(cl1, cl2) {
		t.Fatalf("replaced: %d %q", st, msg)
	}
}

// #2438: mergepace login --role planner (browser or device code) has the
// page offer the planner, picked, and keep offering it when the page is
// shown again; the problem names the roles the page offers. Without it
// the page offers no planner, as before. A planner key is still made only
// while the planner is on.
func TestCLILoginPlannerRole(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := url.Values{"port": {"54321"}, "state": {"state-0123456789abcdef"}, "challenge": {pkce(strings.Repeat("v", 43))}}
	with := func(extra ...string) url.Values {
		v := url.Values{}
		for k, x := range base {
			v[k] = x
		}
		for i := 0; i+1 < len(extra); i += 2 {
			v.Add(extra[i], extra[i+1])
		}
		return v
	}
	const planner = `value="planner"`
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("both", "1", "role", "planner").Encode()); !strings.Contains(page, `value="planner" checked`) ||
		!strings.Contains(page, `name="planner" value="1"`) || !strings.Contains(page, "Answers builders' questions") {
		t.Fatalf("planner line: %s", page)
	}
	if _, page := get(t, c, srv.URL+"/cli/login?"+with("both", "1", "role", "builder").Encode()); strings.Contains(page, planner) || strings.Contains(page, `name="planner"`) {
		t.Fatalf("builder line offers the planner: %s", page)
	}

	approve := func(v url.Values) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/login", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp.StatusCode, string(b)
	}
	before := liveWorkerKeys(app)
	// No role picked: the problem names the planner, and the page shown
	// again still offers it.
	if st, page := approve(with("both", "1", "planner", "1", "repo", "acme/app")); st != http.StatusUnprocessableEntity ||
		!strings.Contains(page, "Pick a role: builder, reviewer, builder and reviewer, or planner.") || !strings.Contains(page, planner) {
		t.Fatalf("no role, planner offered: %d %s", st, page)
	}
	if st, page := approve(with("planner", "1", "repo", "acme/app")); st != http.StatusUnprocessableEntity ||
		!strings.Contains(page, "Pick one role: builder, reviewer or planner.") {
		t.Fatalf("no role, one key: %d %s", st, page)
	}
	if st, page := approve(with("repo", "acme/app")); st != http.StatusUnprocessableEntity ||
		!strings.Contains(page, "Pick one role: builder or reviewer.") || strings.Contains(page, planner) {
		t.Fatalf("no role, no planner: %d %s", st, page)
	}
	// The planner is off in acme/app: no planner key, and the page says how
	// to turn it on, with the planner still picked.
	if st, page := approve(with("planner", "1", "role", "planner", "repo", "acme/app")); st != http.StatusUnprocessableEntity ||
		!strings.Contains(page, "The planner is off in acme/app") || !strings.Contains(page, `value="planner" checked`) {
		t.Fatalf("planner off: %d %s", st, page)
	}
	if liveWorkerKeys(app) != before {
		t.Fatalf("keys made: %d", liveWorkerKeys(app)-before)
	}

	// The device page offers the planner from the CLI's line too.
	st, out := post(t, srv.URL+"/api/v1/cli/device", "", `{"machine":"box","role":"planner","both":true}`)
	if st != http.StatusOK {
		t.Fatalf("device start: %d %v", st, out)
	}
	device := func(v url.Values) string {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/device", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	code := out["user_code"].(string)
	if page := device(url.Values{"user_code": {code}}); !strings.Contains(page, `value="planner" checked`) {
		t.Fatalf("device page, planner: %s", page)
	}
	if page := device(url.Values{"user_code": {code}, "approve": {"1"}, "repo": {"acme/app"}}); !strings.Contains(page, "Pick a role: builder, reviewer, builder and reviewer, or planner.") ||
		!strings.Contains(page, planner) {
		t.Fatalf("device page, no role: %s", page)
	}
}

// #2438: a setup code's rows list three roles as "builder, reviewer and
// planner", two as "builder and reviewer".
func TestSetupRowsListRoles(t *testing.T) {
	t.Parallel()
	_, app, _, _ := signedInMergeSite(t)
	for roles, want := range map[string]string{
		"builder reviewer planner": "(builder, reviewer and planner for acme/app)",
		"builder reviewer":         "(builder and reviewer for acme/app)",
		"planner":                  "(planner for acme/app)",
	} {
		rec := httptest.NewRecorder()
		row := setupCodeRow{Code: "BCDF-GHJK", State: setupDone, Choice: setupChoice{Repos: []string{"acme/app"}, Roles: strings.Fields(roles)}}
		app.render(rec, "clilogin", "setuprows", setupCodePage{Rows: []setupCodeRow{row}})
		if !strings.Contains(html.UnescapeString(rec.Body.String()), want) {
			t.Errorf("%s: want %q in\n%s", roles, want, rec.Body.String())
		}
		rec = httptest.NewRecorder()
		row.State = setupUsed
		app.render(rec, "clilogin", "setuprows", setupCodePage{Rows: []setupCodeRow{row}})
		if want := "(" + strings.TrimSuffix(strings.TrimPrefix(want, "("), " for acme/app)") + ")"; !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s, Approve?: want %q in\n%s", roles, want, rec.Body.String())
		}
	}
}

// #3247: a key of a sign-in that didn't finish and can't be cancelled is
// logged (with its ID, not a secret), not dropped; one that can is silent.
func TestCancelSignInLogsFailure(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	s := &Server{Issued: &agenttoken.Registry{}, Log: slog.New(slog.NewTextHandler(&buf, nil))}
	s.cancelSignIn("no-such-key", time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))
	got := buf.String()
	if !strings.Contains(got, "sign-in that didn't finish") || !strings.Contains(got, "no-such-key") || !strings.Contains(got, "no such access key") {
		t.Fatalf("log %q doesn't say which key couldn't be cancelled, or why", got)
	}
}
