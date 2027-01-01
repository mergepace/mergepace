package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

func TestAPINextClaimRelease(t *testing.T) {
	t.Parallel()

	srv, done := apiServer(t, "secret")
	defer done()

	code, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	if task := out["task"].(map[string]any); task["ref"] != "#6" {
		t.Fatalf("got task %v, want #6 (the one not touching api/openapi.yaml)", task)
	}
	// The issue's own text comes in a marked block, apart from Mergepace's
	// instructions (#252).
	if tt, _ := out["task_text"].(string); !strings.Contains(tt, "--- task text from github ---\nTitle: Web\n") || !strings.HasSuffix(tt, "--- end of task text ---\n") {
		t.Fatalf("task_text: %q", tt)
	}
	leaseID := out["lease"].(map[string]any)["id"].(string)

	// "6" is the same task as "#6": builder-1's own claim is renewed.
	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"6","paths":["web/index.html"]}`)
	if code != 200 || out["status"] != "assigned" || out["task"].(map[string]any)["ref"] != "#6" || out["lease"].(map[string]any)["id"] != leaseID {
		t.Fatalf("claim of a bare number: %d %v, want builder-1's claim on #6 renewed", code, out)
	}
	// A renewed claim on a listed task carries the same marked block (#3401).
	if tt, _ := out["task_text"].(string); !strings.Contains(tt, "--- task text from github ---\nTitle: Web\n") {
		t.Fatalf("renewed claim's task_text: %q", tt)
	}

	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-2","task":"hotfix","paths":["web/index.html"]}`)
	if code != http.StatusConflict || out["status"] != "conflict" {
		t.Fatalf("claim on a held path: %d %v", code, out)
	}

	// The answer says the task stays held, so the agent doesn't ask for it
	// again at once (#2214).
	if code, out := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+leaseID+`"}`); code != 200 ||
		out["status"] != "released" || out["reason"] != "Task #6 stays held for about two minutes." {
		t.Fatalf("release: %d %v", code, out)
	}
	if code, _ := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+leaseID+`"}`); code != http.StatusNotFound {
		t.Fatalf("second release: %d, want 404", code)
	}

	code, out = post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"bad name","agent":"x"}`)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("bad repo: %d %v", code, out)
	}
}

func TestRepoPageListsWork(t *testing.T) {
	t.Parallel()

	srv, done := apiServer(t, "secret")
	defer done()
	post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	_, body := get(t, http.DefaultClient, srv.URL+"/r/acme/app/live")
	b := []byte(body)
	if !strings.Contains(string(b), "builder-1") || !strings.Contains(string(b), "web/**") {
		t.Fatalf("repository page doesn't show the claim:\n%s", b)
	}
	// #5 touches the file open PR #2 changes, so it waits.
	if !strings.Contains(string(b), "After #2 merges") {
		t.Fatalf("up next doesn't say what #5 waits for:\n%s", b)
	}
}

// On the API, the owner in an agent name (the part before "/") comes from
// the access key: only the key's maker, so a key holder can't name itself
// after someone else and take over their claims.
func TestAPIAgentOwnerComesFromTheKey(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	next := func(token, agent string) (int, string) {
		return call(t, "POST", srv.URL+"/api/v1/next", token, `{"repo":"acme/app","agent":"`+agent+`"}`)
	}

	// The key's own login, in any letter case, and no "/" at all, work.
	for _, agent := range []string{"octo/b1", "OCTO/b2", "b3"} {
		if code, body := next(tok, agent); code != http.StatusOK {
			t.Fatalf("%s: %d %s", agent, code, body)
		}
	}
	// Another login is refused, with what to send instead.
	for _, agent := range []string{"rival/b1", "Kcto/b1", "/b1", "octo1/b1"} {
		code, body := next(tok, agent)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "use the key's own login") || !strings.Contains(body, "octo/") {
			t.Fatalf("%s: %d %s", agent, code, body)
		}
	}
	// The Kelvin sign (U+212A) isn't "k": a key made by kate refuses it.
	kate, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "kate", time.Now()))
	if code, body := next(kate, "\u212Aate/b1"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "use the key's own login") || !strings.Contains(body, "kate/") {
		t.Fatalf("Kelvin sign: %d %s", code, body)
	}
	if code, body := call(t, "POST", srv.URL+"/api/v1/claim", tok, `{"repo":"acme/app","agent":"rival/b1","task":"t","paths":["a.go"]}`); code != http.StatusUnprocessableEntity {
		t.Fatalf("claim as another login: %d %s", code, body)
	}
	for _, l := range app.Router.Leases.Active("acme/app", time.Now()) {
		if !lease.OwnedBy(l.Agent, "octo") && lease.Owner(l.Agent) != "" {
			t.Fatalf("a refused name got a claim: %+v", l)
		}
	}

	// The server-wide access key, and a key made without sign-in, have no owner: any
	// "/" is refused, and plain names still work.
	app.APIToken = "shared"
	noMaker, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "", time.Now()))
	for _, token := range []string{"shared", noMaker} {
		if code, body := next(token, "octo/b9"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "this key has none. Drop the") {
			t.Fatalf("owner-less key with octo/b9: %d %s", code, body)
		}
		if code, body := call(t, "POST", srv.URL+"/api/v1/claim", token, `{"repo":"acme/app","agent":"octo/b9","task":"t9","paths":["z.go"]}`); code != http.StatusUnprocessableEntity {
			t.Fatalf("owner-less key claiming as octo/b9: %d %s", code, body)
		}
		if code, body := next(token, "b9"); code != http.StatusOK {
			t.Fatalf("owner-less key with b9: %d %s", code, body)
		}
	}
}

// Renew, release and the claims list act on the key owner's claims (and on
// claims without an owner); another owner's claim looks missing.
func TestAPIClaimsBelongToTheKeyOwner(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	tok, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	now := time.Now()
	theirs, _ := app.Router.Leases.Grant("acme/app", "rival/b1", "#1", []string{"a.go"}, time.Hour, now)
	mine, _ := app.Router.Leases.Grant("acme/app", "Octo/b2", "#2", []string{"b.go"}, time.Minute, now)
	bare, _ := app.Router.Leases.Grant("acme/app", "b3", "#3", []string{"c.go"}, time.Hour, now)
	op := func(token, what, id string) (int, string) {
		return call(t, "POST", srv.URL+"/api/v1/"+what, token, `{"lease_id":"`+id+`"}`)
	}

	for _, what := range []string{"renew", "release"} {
		if code, body := op(tok, what, theirs.ID); code != http.StatusNotFound || !strings.Contains(body, "No active claim with that ID") {
			t.Fatalf("%s another owner's claim: %d %s", what, code, body)
		}
	}
	if l, ok := app.Router.Leases.Get(theirs.ID, time.Now()); !ok || !l.Expires.Equal(theirs.Expires) {
		t.Fatal("another owner's claim was changed")
	}
	if code, body := op(tok, "renew", mine.ID); code != http.StatusOK {
		t.Fatalf("renew own claim: %d %s", code, body)
	}
	if l, _ := app.Router.Leases.Get(mine.ID, time.Now()); !l.Expires.After(mine.Expires) {
		t.Fatal("own claim not renewed")
	}

	// The list shows every claim, but the IDs of the owner's own (and
	// owner-less) claims only.
	code, body := call(t, "GET", srv.URL+"/api/v1/leases?repo=acme/app", tok, "")
	if code != http.StatusOK {
		t.Fatalf("leases: %d %s", code, body)
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) != 3 {
		t.Fatalf("leases: %v %s", err, body)
	}
	ids := map[string]any{}
	for _, l := range list {
		ids[l["agent"].(string)] = l["id"]
	}
	if ids["rival/b1"] != nil || ids["Octo/b2"] != mine.ID || ids["b3"] != bare.ID {
		t.Fatalf("IDs listed: %v", ids)
	}
	if strings.Contains(body, theirs.ID) {
		t.Fatal("another owner's claim ID is listed")
	}

	if code, body := op(tok, "release", bare.ID); code != http.StatusOK {
		t.Fatalf("release an owner-less claim: %d %s", code, body)
	}
	if code, body := op(tok, "release", mine.ID); code != http.StatusOK {
		t.Fatalf("release own claim: %d %s", code, body)
	}

	// The server-wide access key has no owner: it can't touch an owner's claim.
	app.APIToken = "shared"
	if code, _ := op("shared", "release", theirs.ID); code != http.StatusNotFound {
		t.Fatalf("server-wide access key releasing rival's claim: %d", code)
	}
	if code, body := call(t, "GET", srv.URL+"/api/v1/leases", "shared", ""); code != http.StatusOK || strings.Contains(body, theirs.ID) {
		t.Fatalf("server-wide access key's list: %d %s", code, body)
	}
}

// A claim made through the API is its token's: another token of the same
// repository and owner, or the server-wide access key, can't renew or release it,
// see its ID, or pick it up under the same agent name.
func TestAPIClaimsBelongToTheirToken(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.APIToken = "shared"
	now := time.Now()
	a, ca, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", now))
	b, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", now))
	code, body := call(t, "POST", srv.URL+"/api/v1/next", a, `{"repo":"acme/app","agent":"b1"}`)
	var res struct {
		Status string `json:"status"`
		Lease  struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != http.StatusOK || res.Status != "assigned" || res.Lease.ID == "" {
		t.Fatalf("next with key A: %d %s", code, body)
	}
	id := res.Lease.ID
	if strings.Contains(body, "token:") || strings.Contains(body, ca.Nonce) {
		t.Fatalf("who holds the claim is sent: %s", body)
	}
	if l, _ := app.Router.Leases.Get(id, time.Now()); l.Holder != "token:"+ca.Nonce {
		t.Fatalf("holder %q, want key A's", l.Holder)
	}
	op := func(token, what, id string) (int, string) {
		return call(t, "POST", srv.URL+"/api/v1/"+what, token, `{"lease_id":"`+id+`"}`)
	}
	for _, other := range []string{b, "shared"} {
		for _, what := range []string{"renew", "release"} {
			if code, body := op(other, what, id); code != http.StatusNotFound || !strings.Contains(body, "No active claim with that ID") {
				t.Fatalf("%s key A's claim with another token: %d %s", what, code, body)
			}
		}
		code, body := call(t, "GET", srv.URL+"/api/v1/leases?repo=acme/app", other, "")
		if code != http.StatusOK || !strings.Contains(body, `"agent": "b1"`) || strings.Contains(body, id) {
			t.Fatalf("another token's list: %d %s", code, body)
		}
	}
	// The same agent name with key B doesn't hand out key A's claim.
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", b, `{"repo":"acme/app","agent":"b1"}`); code != http.StatusOK || strings.Contains(body, id) {
		t.Fatalf("next with key B under the same name: %d %s", code, body)
	}
	if code, body := call(t, "POST", srv.URL+"/api/v1/claim", b, `{"repo":"acme/app","agent":"b1","task":"#6","paths":["web/x.html"]}`); code != http.StatusConflict || strings.Contains(body, id) {
		t.Fatalf("claim of key A's task with key B under the same name: %d %s", code, body)
	}
	if _, ok := app.Router.Leases.Get(id, time.Now()); !ok {
		t.Fatal("key A's claim is gone")
	}
	// Key A lists, renews and releases its own claim.
	if code, body := call(t, "GET", srv.URL+"/api/v1/leases?repo=acme/app", a, ""); code != http.StatusOK || !strings.Contains(body, id) {
		t.Fatalf("key A's list: %d %s", code, body)
	}
	if code, body := op(a, "renew", id); code != http.StatusOK || strings.Contains(body, "token:") {
		t.Fatalf("renew own claim: %d %s", code, body)
	}
	if code, body := op(a, "release", id); code != http.StatusOK {
		t.Fatalf("release own claim: %d %s", code, body)
	}
	// The server-wide access key's own claim is the server-wide access key's alone.
	code, body = call(t, "POST", srv.URL+"/api/v1/claim", "shared", `{"repo":"acme/app","agent":"s1","task":"hotfix","paths":["docs/x.md"]}`)
	if err := json.Unmarshal([]byte(body), &res); err != nil || code != http.StatusOK || res.Lease.ID == "" {
		t.Fatalf("claim with the server-wide access key: %d %s", code, body)
	}
	if code, _ := op(a, "release", res.Lease.ID); code != http.StatusNotFound {
		t.Fatalf("key A releasing the server-wide access key's claim: %d, want 404", code)
	}
	if code, _ := op("shared", "release", res.Lease.ID); code != http.StatusOK {
		t.Fatalf("server-wide access key releasing its own claim: %d", code)
	}
}

// After a release, the next decision reads the git host again, so a pull
// request opened just before the release shows up at once.
func TestAPIReleaseRefreshesRouterView(t *testing.T) {
	t.Parallel()

	var openPullReads atomic.Int64
	srv, app, done := countingAPIServer(t, "secret", &openPullReads)
	defer done()
	app.Router.CacheFor = time.Hour // reads are reused for the whole test
	_, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	leaseID := out["lease"].(map[string]any)["id"].(string)
	post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-2"}`) // warms the cache
	before := openPullReads.Load()
	post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-3"}`)
	if openPullReads.Load() != before {
		t.Fatalf("next read the open pull requests again within CacheFor; the cache is the premise of this test: check that route.Router.snapshot still reuses its reads for CacheFor")
	}
	if code, _ := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+leaseID+`"}`); code != 200 {
		t.Fatalf("release: %d", code)
	}
	post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-3"}`)
	if openPullReads.Load() == before {
		t.Fatalf("next after a release did not read the open pull requests again")
	}
}

// #1098: ending a start key gives back the claims it still holds (a
// second task its run took and never gave back), and only its own: another
// start key's claims stay. A start key ending another's gives back nothing.
func TestWorkEndReleasesTheKeysClaims(t *testing.T) {
	t.Parallel()

	srv, app, h, _ := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	wtok, w, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "rev", 5, now)
	app.Issued.Add(w, now)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	startKey := func() (string, string) {
		t.Helper()
		_, out := post(t, srv.URL+"/api/v1/work/start-key", wtok, `{"repo":"acme/app"}`)
		st, ok := out["token"].(string)
		id, _ := out["start_id"].(string)
		if !ok || id == "" {
			t.Fatalf("start key: %v", out)
		}
		return st, id
	}
	claim := func(key, agent, task, path string) {
		t.Helper()
		if code, out := post(t, srv.URL+"/api/v1/claim", key, `{"repo":"acme/app","agent":"`+agent+`","task":"`+task+`","paths":["`+path+`"]}`); code != http.StatusOK {
			t.Fatalf("claim %s: %d %v", task, code, out)
		}
	}
	held := func() []string {
		t.Helper()
		list, err := app.Router.Leases.ReadActive("acme/app", now)
		if err != nil {
			t.Fatal(err)
		}
		var tasks []string
		for _, l := range list {
			tasks = append(tasks, l.Task)
		}
		slices.Sort(tasks)
		return tasks
	}
	a, aID := startKey()
	b, bID := startKey()
	claim(a, "b-"+aID, "#9", "a.go")
	claim(a, "b-"+aID, "#10", "b.go")
	claim(b, "b-"+bID, "#11", "c.go")
	// b can't end a, so a's claims stay.
	post(t, srv.URL+"/api/v1/work/end", b, `{"token":"`+a+`"}`)
	if got := held(); !slices.Equal(got, []string{"#10", "#11", "#9"}) {
		t.Fatalf("claims after another start key's end: %v", got)
	}
	// The worker ends a: both of a's claims are given back, b's stays.
	if code, out := post(t, srv.URL+"/api/v1/work/end", wtok, `{"token":"`+a+`"}`); code != http.StatusOK {
		t.Fatalf("work/end: %d %v", code, out)
	}
	if got := held(); !slices.Equal(got, []string{"#11"}) {
		t.Fatalf("claims after work/end: %v", got)
	}
	// A start key ending itself gives back its own claims too.
	if code, out := post(t, srv.URL+"/api/v1/work/end", b, `{"token":"`+b+`"}`); code != http.StatusOK {
		t.Fatalf("work/end of itself: %d %v", code, out)
	}
	if got := held(); len(got) != 0 {
		t.Fatalf("claims after the start key ended itself: %v", got)
	}
}

// An access key for a repository that was replaced (another repository
// took its name) is refused with the replaced text and what to do next;
// while the repository's ID can't be read, or the token's isn't filled in
// yet, it is refused for now (503, Retry-After) with that text instead.
func TestAPITokenReplacedOrIDUnknownTexts(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	host := app.GitHub.Host()
	now := time.Now()
	tok, c, err := app.Tokens.MakeFor(agenttoken.Repo{Name: "acme/app", Host: host, ID: "42"}, "octo", 0, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	next := func(tok string) (int, string, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/next", strings.NewReader(`{"repo":"acme/app","agent":"a1"}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		msg, _ := out["error"].(string)
		return resp.StatusCode, resp.Header.Get("Retry-After"), msg
	}
	// ID unknown: refused until it is known, saying what to do.
	code, retry, msg := next(tok)
	if code != http.StatusServiceUnavailable || retry == "" || msg != "Mergepace can't read this repository's ID from the code host right now, so access keys for it aren't used. Check that the code host is reachable and try again." {
		t.Fatalf("ID unknown: %d Retry-After=%q %q", code, retry, msg)
	}
	// Replaced: refused, with the replaced text and the next step.
	h.set("acme/app", "43")
	code, _, msg = next(tok)
	if code != http.StatusUnauthorized || msg != agenttoken.ErrReplaced.Error()+" Make a new access key for it on the repository's Agents tab." {
		t.Fatalf("replaced: %d %q", code, msg)
	}
	// A token whose ID isn't filled in yet (made before IDs were kept).
	old, oc, err := app.Tokens.MakeFor(agenttoken.Repo{Name: "acme/app"}, "octo", 0, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(oc, now); err != nil {
		t.Fatal(err)
	}
	code, retry, msg = next(old)
	if code == http.StatusServiceUnavailable {
		if retry == "" || !strings.HasPrefix(msg, "This access key doesn't record which repository it is for yet") || !strings.HasSuffix(msg, "make a new access key on the repository's Agents tab.") {
			t.Fatalf("no ID recorded: %d Retry-After=%q %q", code, retry, msg)
		}
	} else if code != http.StatusOK {
		// Filled in from the code host at once is also fine.
		t.Fatalf("no ID recorded: %d %q", code, msg)
	}
}

// A docs task's claim that ends between the check and the release, after
// the task was closed: the answer still says released and closed, as the
// connector's does, not 404.
func TestAPIReleaseNoDocsNeededClaimEndedMeanwhile(t *testing.T) {
	t.Parallel()

	var reads atomic.Int64
	srv, app, done := countingAPIServer(t, "secret", &reads)
	defer done()
	var id string
	app.Router.Events = &events.Log{OnAdd: func(ev events.Event) {
		if ev.Kind == events.TaskClosed {
			app.Router.Leases.Release(id) // the claim ends just now
		}
	}}
	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-1","task":"mergepace:docs-40","paths":["docs/**"]}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("claim: %d %v", code, out)
	}
	id = out["lease"].(map[string]any)["id"].(string)
	code, out = post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`","reason":"no_docs_needed","why":"only tests changed"}`)
	if code != 200 || out["status"] != "released" || out["task"] != "closed" || out["reason"] != nil {
		t.Fatalf("release: %d %v, want 200 released, task closed", code, out)
	}
	// Without a reason, a claim that is gone is still 404.
	if code, _ := post(t, srv.URL+"/api/v1/release", "secret", `{"lease_id":"`+id+`"}`); code != http.StatusNotFound {
		t.Fatalf("release again: %d, want 404", code)
	}
}

// Claim paths with invisible or control characters, or naming the whole
// repository, are refused before anything is recorded: no claim and no
// agent seen. A leading "./" is trimmed.
func TestAPIClaimRefusesInvisiblePaths(t *testing.T) {
	t.Parallel()

	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	for name, p := range map[string]string{
		"bidi override":    "web/\u202eindex.html",
		"zero-width space": "web/index\u200b.html",
		"NUL":              "web/index\u0000.html",
		"whole repository": "**",
	} {
		b, _ := json.Marshal(map[string]any{"repo": "acme/app", "agent": "odd-1", "task": "fix-login", "paths": []string{"docs/a.md", p}})
		code, out := post(t, srv.URL+"/api/v1/claim", "secret", string(b))
		if code != http.StatusUnprocessableEntity || out["error"] != route.PathRule {
			t.Errorf("%s: %d %v, want 422 with the path rule", name, code, out)
		}
	}
	if got := app.Router.Leases.Active("acme/app", time.Now()); len(got) != 0 {
		t.Fatalf("a refused claim was saved: %+v", got)
	}
	if seen, _ := app.SeenAgents.Store.AgentsSeen(context.Background(), "acme/app"); len(seen) != 0 {
		t.Fatalf("a refused claim's agent was seen: %+v", seen)
	}

	code, out := post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"odd-1","task":"fix-login","paths":["./docs/a.md"]}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("claim with ./: %d %v", code, out)
	}
	if got := out["lease"].(map[string]any)["paths"].([]any); len(got) != 1 || got[0] != "docs/a.md" {
		t.Fatalf("paths %v, want [docs/a.md]", got)
	}
}

// A task name with control, format or invisible filler characters is
// refused before anything is recorded; accents, spaces and emoji pass.
func TestAPIClaimRefusesInvisibleTaskNames(t *testing.T) {
	t.Parallel()

	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	for name, task := range map[string]string{
		"zero-width space": "fix\u200blogin",
		"hangul filler":    "fix\u3164login",
		"halfwidth filler": "fix\uffa0login",
		"choseong filler":  "fix\u115flogin",
		"jungseong filler": "fix\u1160login",
		"NUL":              "fix\u0000login",
		"bidi override":    "fix\u202elogin",
	} {
		b, _ := json.Marshal(map[string]any{"repo": "acme/app", "agent": "odd-1", "task": task, "paths": []string{"docs/a.md"}})
		code, out := post(t, srv.URL+"/api/v1/claim", "secret", string(b))
		if code != http.StatusUnprocessableEntity || out["error"] != route.PlainTextRule {
			t.Errorf("%s: %d %v, want 422 with the plain text rule", name, code, out)
		}
	}
	if got := app.Router.Leases.Active("acme/app", time.Now()); len(got) != 0 {
		t.Fatalf("a refused claim was saved: %+v", got)
	}
	if seen, _ := app.SeenAgents.Store.AgentsSeen(context.Background(), "acme/app"); len(seen) != 0 {
		t.Fatalf("a refused claim's agent was seen: %+v", seen)
	}
	b, _ := json.Marshal(map[string]any{"repo": "acme/app", "agent": "odd-1", "task": "corriger l'accès 🚀", "paths": []string{"docs/a.md"}})
	if code, out := post(t, srv.URL+"/api/v1/claim", "secret", string(b)); code != 200 || out["status"] != "assigned" {
		t.Fatalf("ordinary name: %d %v", code, out)
	}
}

// A launcher start that asks the REST next_task and finds no task is
// recorded as a start_empty, as through the connector; one that gets a task
// records none (#3454).
func TestAPINextRecordsStartEmpty(t *testing.T) {
	t.Parallel()

	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	app.Events = &events.Log{}
	app.Events.UseClaims(savedClaims{})
	// Nothing is free in quiet hours: the start finds no task.
	app.Router.Usage = quietUsage{}
	const empty = "builder-1-s-7f3c01a9"
	code, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"`+empty+`"}`)
	if code != 200 || out["status"] != "wait" {
		t.Fatalf("next in quiet hours: %d %v", code, out)
	}
	if got := emptyStartEvents(app); len(got) != 1 || got[0].Agent != empty {
		t.Fatalf("start_empty after an empty answer: %+v", got)
	}
	// A start that is handed a task records none.
	app.Router.Usage = nil
	code, out = post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-2-s-8a1b02c3"}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("next with a task free: %d %v", code, out)
	}
	if got := emptyStartEvents(app); len(got) != 1 {
		t.Fatalf("start_empty after an assigned answer: %+v, want still one", got)
	}
}

// #2976: POST /api/v1/add-files adds files to the key's own claim only;
// another key's claim looks missing, and a reviewer's start key is
// refused, as for claim.
func TestAPIAddFiles(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	key := agentToken(t, app, "acme/app")
	code, body := call(t, "POST", srv.URL+"/api/v1/claim", key, `{"repo":"acme/app","agent":"a1","task":"#7","paths":["a.go"]}`)
	var claimed struct {
		Lease struct{ ID string } `json:"lease"`
	}
	if json.Unmarshal([]byte(body), &claimed); code != http.StatusOK || claimed.Lease.ID == "" {
		t.Fatalf("claim: %d %s", code, body)
	}
	id := claimed.Lease.ID
	if code, body := call(t, "POST", srv.URL+"/api/v1/add-files", key, `{"lease_id":"`+id+`","paths":["a_test.go"],"why":"its test"}`); code != http.StatusOK || !strings.Contains(body, `"status": "added"`) {
		t.Fatalf("own claim: %d %s", code, body)
	}
	if l, _ := app.Router.Leases.Get(id, time.Now()); !slices.Contains(l.Paths, "a_test.go") {
		t.Fatalf("not added: %v", l.Paths)
	}
	other := agentToken(t, app, "acme/app")
	if code, body := call(t, "POST", srv.URL+"/api/v1/add-files", other, `{"lease_id":"`+id+`","paths":["b.go"]}`); code != http.StatusNotFound || !strings.Contains(body, "No active claim of yours") {
		t.Fatalf("another key's claim: %d %s", code, body)
	}
	for name, b := range map[string]string{
		"no paths":       `{"lease_id":"` + id + `","paths":[]}`,
		"a bad path":     `{"lease_id":"` + id + `","paths":["../x"]}`,
		"a two-line why": `{"lease_id":"` + id + `","paths":["c.go"],"why":"a\nb"}`,
	} {
		if code, body := call(t, "POST", srv.URL+"/api/v1/add-files", key, b); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, code, body)
		}
	}
	now := time.Now()
	_, wc, _ := app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleReviewer, "octo", 1, now)
	app.Issued.Add(wc, now)
	rev, sc, _ := app.Tokens.MakeStart(wc, "acme/app", "s-00000000a1", now)
	app.Issued.Add(sc, now)
	if code, body := call(t, "POST", srv.URL+"/api/v1/add-files", rev, `{"lease_id":"`+id+`","paths":["d.go"]}`); code != http.StatusForbidden || !strings.Contains(body, "can't take tasks") {
		t.Fatalf("reviewer start key: %d %s", code, body)
	}
	if l, _ := app.Router.Leases.Get(id, time.Now()); slices.Contains(l.Paths, "b.go") || slices.Contains(l.Paths, "d.go") {
		t.Fatalf("a refused call added files: %v", l.Paths)
	}
}

// #3628: the preview of who starts next counts a start as the dispatcher
// does, held file included: a fix refused for a file another pull request
// holds waits for that pull request, it isn't a try.
func TestPreviewStartsCarryHeldFiles(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	fake := app.Launch.Store.(*fakeLaunchers)
	fake.starts = append(fake.starts,
		launcher.Start{ID: "s-00000000d1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 9, ReviewID: "r1", Task: "#3",
			At: now.Add(-3 * time.Minute), CalledIn: now.Add(-2 * time.Minute), Ended: now.Add(-time.Minute), HeldBy: 50, HeldFile: "docs/a.md"},
		launcher.Start{ID: "s-00000000d2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "changes", PR: 10, ReviewID: "r2", Task: "#4",
			At: now.Add(-3 * time.Minute), CalledIn: now.Add(-2 * time.Minute), Ended: now.Add(-time.Minute), HeldMain: true})
	got := app.previewStarts("acme/app", fake.starts)
	var held int
	for _, d := range got {
		if d.HeldBy != 0 || d.HeldFile != "" || d.HeldMain {
			held++
		}
	}
	if held != 2 {
		t.Fatalf("the preview's starts carry %d held ones, want 2: %+v", held, got)
	}
}

// A claim of a task on the list with no paths takes the task's own Paths
// (as the list holds them now), through the API: the answer lists them. A
// task on no list, or with no Paths line, still needs paths, and says why.
func TestAPIClaimWithoutPathsTakesTheListedPaths(t *testing.T) {
	t.Parallel()

	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	code, out := post(t, srv.URL+"/api/v1/next", "secret", `{"repo":"acme/app","agent":"builder-1"}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("next: %d %v", code, out)
	}
	// builder-1 holds #6 (web/**): builder-2 asks for it without paths and
	// is refused as a conflict over the task's own files.
	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-2","task":"6"}`)
	if code != http.StatusConflict || out["status"] != "conflict" {
		t.Fatalf("claim without paths: %d %v, want a conflict on the listed files", code, out)
	}
	if got := out["task"].(map[string]any)["paths"].([]any); len(got) != 1 || got[0] != "web/**" {
		t.Fatalf("paths %v, want the list's [web/**]", got)
	}
	// Not on the list: paths are needed.
	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-2","task":"hotfix"}`)
	if code != http.StatusUnprocessableEntity || out["error"] != noPathsRule {
		t.Fatalf("unlisted task: %d %v, want 422 with the paths rule", code, out)
	}
	// Sent paths work as before, and a refused one is still refused.
	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-2","task":"hotfix","paths":["docs/a.md"]}`)
	if code != 200 || out["status"] != "assigned" {
		t.Fatalf("claim with paths: %d %v", code, out)
	}
	code, out = post(t, srv.URL+"/api/v1/claim", "secret", `{"repo":"acme/app","agent":"builder-3","task":"hotfix-2","paths":["**"]}`)
	if code != http.StatusUnprocessableEntity || out["error"] != route.PathRule {
		t.Fatalf("whole repository: %d %v", code, out)
	}
	// What a list holds is what counts, never what the caller sent.
	if got, msg := app.claimPaths(context.Background(), "acme/app", "6", []string{"docs/**"}); msg != "" || !slices.Equal(got, []string{"docs/**"}) {
		t.Fatalf("sent paths: %v %q", got, msg)
	}
	if got, msg := app.claimPaths(context.Background(), "acme/app", "#6", nil); msg != "" || !slices.Equal(got, []string{"web/**"}) {
		t.Fatalf("listed paths: %v %q", got, msg)
	}
}

// A key that works on another repository gets the same refusal for a task
// on this repository's list and one that isn't, with no paths sent: it
// can't tell which task names exist here (#842).
func TestAPIClaimOutOfScopeKeyCannotTellListedTasks(t *testing.T) {
	t.Parallel()

	_, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	ask := func(task string) (int, string) {
		t.Helper()
		body := `{"repo":"acme/app","agent":"builder-2","task":"` + task + `"}`
		r := httptest.NewRequest(http.MethodPost, "/api/v1/claim", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), scopeKey{}, "acme/other"))
		rec := httptest.NewRecorder()
		app.apiClaim(rec, r)
		return rec.Code, rec.Body.String()
	}
	listedCode, listedBody := ask("6")
	unlistedCode, unlistedBody := ask("hotfix")
	if listedCode != http.StatusForbidden || unlistedCode != listedCode || unlistedBody != listedBody {
		t.Fatalf("listed: %d %s, unlisted: %d %s; want the same 403", listedCode, listedBody, unlistedCode, unlistedBody)
	}
}
