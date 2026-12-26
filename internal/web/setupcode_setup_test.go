package web

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
)

// #1070: a code made on the screen, used by a machine, approved on the
// screen: one key per role, one setup group, write access checked fresh,
// and no key before Approve.
func TestSetupCode(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	if code, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); code != http.StatusOK || !strings.Contains(page, `value="acme/app" checked`) ||
		strings.Contains(page, `name="agent"`) || !strings.Contains(page, "Make the line to copy") {
		t.Fatalf("screen: %d\n%s", code, page)
	}
	if resp, page := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"repo": {"acme/app"}, "agent": {"claude"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, "build, review, or both") {
		t.Fatalf("no role: %d", resp.StatusCode)
	}
	if resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"repo": {"acme/app"}, "role": {"builder"}, "agent": {"nope"}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unknown agent: %d", resp.StatusCode)
	}
	// The service box is there and off; a code made without it shows a line without --service.
	if _, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); !strings.Contains(page, `name="service" value="1">`) || strings.Contains(page, `name="service" value="1" checked`) {
		t.Fatalf("service box:\n%s", page)
	}
	// The screen doesn't ask which agent (#1000): the machine picks it.
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder", "reviewer"}, "tier": {"standard", "strong"}, "slots": {"2"}})

	st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+strings.ToLower(code)+`","machine":"build-box-1"}`)
	if st != http.StatusOK || out["request"] == nil || out["interval"].(float64) != 3 {
		t.Fatalf("use: %d %v", st, out)
	}
	request := out["request"].(string)
	poll := func() (int, map[string]any) {
		return post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`)
	}
	if _, out := poll(); out["error"] != "authorization_pending" {
		t.Fatalf("before Approve: %v", out)
	}
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys before Approve", n)
	}
	if _, part := get(t, c, srv.URL+"/cli/setup/part"); !strings.Contains(part, "A machine named build-box-1") || !strings.Contains(part, "Approve?") {
		t.Fatalf("no confirmation:\n%s", part)
	}

	// Write access is checked again, fresh, on Approve.
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	forgetPerms(app)
	if resp, page := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, "write access") {
		t.Fatalf("approve without write: %d", resp.StatusCode)
	}
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys without write access", n)
	}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	forgetPerms(app)
	if resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve: %d", resp.StatusCode)
	}
	st, out = poll()
	// #2274: no agent named on the screen, so none is sent.
	if _, named := out["agent"]; st != http.StatusOK || named || out["slots"].(float64) != 2 {
		t.Fatalf("keys: %d %v", st, out)
	}
	if tiers := out["tiers"].([]any); len(tiers) != 2 || tiers[0] != "standard" || tiers[1] != "strong" {
		t.Fatalf("tiers: %v", tiers)
	}
	keys := out["keys"].([]any)
	if len(keys) != 2 {
		t.Fatalf("keys: %v", keys)
	}
	var group string
	for i, want := range []string{"builder", "reviewer"} {
		k := keys[i].(map[string]any)
		cl, err := app.Tokens.Check(k["token"].(string), now)
		if err != nil || k["role"] != want || cl.Role != want || cl.Kind != agenttoken.KindWorker || cl.Group == "" || (group != "" && cl.Group != group) {
			t.Fatalf("key %d: %v %+v %v", i, k, cl, err)
		}
		group = cl.Group
	}
	if n := liveWorkerKeys(app); n != 2 {
		t.Fatalf("%d keys after Approve", n)
	}
	// Once: a second poll gets nothing, a second use is refused.
	if _, out := poll(); out["error"] != "expired_token" {
		t.Fatalf("second take: %v", out)
	}
	if st, _ := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"other"}`); st != http.StatusConflict {
		t.Fatalf("use after done: %d", st)
	}
	if n := liveWorkerKeys(app); n != 2 {
		t.Fatalf("a use after done changed the keys: %d", n)
	}
	logged := 0
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.WorkerKeyMade && strings.Contains(e.Detail, "by setup code") && strings.Contains(e.Detail, "build-box-1") {
			logged++
		}
	}
	if logged != 2 {
		t.Fatalf("%d keys in the event log", logged)
	}
	if _, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); !strings.Contains(page, "build-box-1 has its keys") {
		t.Fatalf("no done line:\n%s", page)
	}
}

// #2477: with the planner setting on, Add agents offers the planner role,
// and Approve makes a planner key in the same setup group as the others.
// With it off, the choice isn't shown, and a code or an Approve with the
// planner is refused with what to do (fail closed), making no key.
func TestSetupCodePlanner(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	planner := func(level string) {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Planner = level }); err != nil {
			t.Fatal(err)
		}
	}
	const box = `name="role" value="planner"`
	const off = "The planner is off in acme/app. Turn it on in Agents › Planner"

	// Off: not offered (here and on /cli/setup), and refused when sent anyway.
	if _, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); strings.Contains(page, box) {
		t.Fatalf("/cli/setup offers Plan with the planner off:\n%s", page)
	}
	if _, page := getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(page, "Make the line to copy") || strings.Contains(page, box) {
		t.Fatalf("planner off, but offered (or no form):\n%s", page)
	}
	if resp, page := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"repo": {"acme/app"}, "role": {"builder", "planner"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, off) {
		t.Fatalf("planner off: %d\n%s", resp.StatusCode, page)
	}

	// On: offered, and the machine gets three keys in one group.
	planner(config.PlannerQuestions)
	if _, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); !strings.Contains(page, box+`> Plan: answer builders' questions`) || strings.Contains(page, box+` checked`) {
		t.Fatalf("/cli/setup with the planner on: Plan missing or ticked:\n%s", page)
	}
	// A refused form (no repository) comes back with Plan still ticked.
	if resp, page := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"role": {"builder", "planner"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, box+` checked`) {
		t.Fatalf("refused form lost the Plan tick: %d\n%s", resp.StatusCode, page)
	}
	if _, page := getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(page, box+`> Plan: answer builders' questions`) {
		t.Fatalf("planner on, but not offered:\n%s", page)
	}
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder", "reviewer", "planner"}})
	st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"plan-box"}`)
	if st != http.StatusOK {
		t.Fatalf("use: %d %v", st, out)
	}
	request := out["request"].(string)
	approve := func() (*http.Response, string) {
		return postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	}

	// Turned off between the code and Approve: checked fresh, nothing made.
	planner(config.PlannerOff)
	if resp, page := approve(); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, off) || liveWorkerKeys(app) != 0 {
		t.Fatalf("approve with the planner off: %d, %d keys\n%s", resp.StatusCode, liveWorkerKeys(app), page)
	}
	planner(config.PlannerQuestions)
	if resp, _ := approve(); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve: %d", resp.StatusCode)
	}
	st, out = post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`)
	if st != http.StatusOK {
		t.Fatalf("keys: %d %v", st, out)
	}
	keys := out["keys"].([]any)
	if len(keys) != 3 {
		t.Fatalf("keys: %v", keys)
	}
	var group string
	for i, want := range []string{"builder", "reviewer", "planner"} {
		k := keys[i].(map[string]any)
		cl, err := app.Tokens.Check(k["token"].(string), now)
		if err != nil || k["role"] != want || cl.Role != want || cl.Kind != agenttoken.KindWorker || cl.Group == "" || (group != "" && cl.Group != group) {
			t.Fatalf("key %d: %v %+v %v", i, k, cl, err)
		}
		group = cl.Group
	}
}

// #1070: only the first use counts; a second one cancels the request, and
// any keys made but not taken yet. Saying no gives the machine nothing.
// #1139: the box adds --service to the line the screen shows, and only then.
func TestSetupCodeServiceBox(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	line := func(v url.Values) string {
		makeSetupCode(t, c, srv.URL, v)
		_, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app")
		return page
	}
	if page := line(url.Values{"repo": {"acme/app"}, "role": {"builder"}}); strings.Contains(page, "--service") {
		t.Errorf("box off, but the line has --service:\n%s", page)
	}
	if page := line(url.Values{"repo": {"acme/app"}, "role": {"builder"}, "service": {"1"}}); !strings.Contains(page, " --service</textarea>") {
		t.Errorf("box on, but the line has no --service:\n%s", page)
	}
}

func TestSetupCodeUsedTwice(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	form := url.Values{"repo": {"acme/app"}, "role": {"builder"}, "agent": {"claude"}}

	code := makeSetupCode(t, c, srv.URL, form)
	_, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"mine"}`)
	first := out["request"].(string)
	if st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"theirs"}`); st != http.StatusConflict || !strings.Contains(out["error"].(string), "used twice") {
		t.Fatalf("second use: %d %v", st, out)
	}
	if _, out := post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+first+`"}`); out["error"] != "used_twice" {
		t.Fatalf("first machine after a second use: %v", out)
	}
	if resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("approve after a second use: %d", resp.StatusCode)
	}
	if _, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app"); !strings.Contains(page, "This code was used twice; nothing was approved. Make a new one.") {
		t.Fatalf("screen after a second use:\n%s", page)
	}
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys", n)
	}

	// Approved, not taken yet, then used again: the keys are cancelled.
	code = makeSetupCode(t, c, srv.URL, form)
	_, out = post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"mine"}`)
	first = out["request"].(string)
	postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	if n := liveWorkerKeys(app); n != 1 {
		t.Fatalf("%d keys after Approve", n)
	}
	post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"theirs"}`)
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys working after a second use", n)
	}
	if st, out := post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+first+`"}`); st == http.StatusOK || out["keys"] != nil {
		t.Fatalf("keys handed out after a second use: %d %v", st, out)
	}

	// No: the machine is told, nothing is made.
	code = makeSetupCode(t, c, srv.URL, form)
	_, out = post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"mine"}`)
	postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"deny"}})
	if _, out := post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+out["request"].(string)+`"}`); out["error"] != "access_denied" {
		t.Fatalf("after no: %v", out)
	}
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys after no", n)
	}
}

// #1070: a code ends after 10 minutes (with any keys not taken); tries per
// address are limited, wrong codes included; a cross-site form is refused.
func TestSetupCodeLimits(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	form := url.Values{"repo": {"acme/app"}, "role": {"builder"}, "agent": {"claude"}}

	if resp, _ := postSetupForm(t, c, "https://evil.example", srv.URL+"/cli/setup", form); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site: %d", resp.StatusCode)
	}
	code := makeSetupCode(t, c, srv.URL, form)
	now = now.Add(setupCodeFor)
	if st, _ := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`"}`); st != http.StatusBadRequest {
		t.Fatalf("after 10 minutes: %d", st)
	}

	// Approved and never taken: cancelled when the code ends.
	code = makeSetupCode(t, c, srv.URL, form)
	post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	if n := liveWorkerKeys(app); n != 1 {
		t.Fatalf("%d keys after Approve", n)
	}
	now = now.Add(setupCodeFor)
	get(t, c, srv.URL+"/cli/setup/part")
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys working after the code ended", n)
	}

	// A person keeps at most setupPerPerson codes at once.
	for i := 0; i < setupPerPerson; i++ {
		makeSetupCode(t, c, srv.URL, form)
	}
	if resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", form); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("too many codes: %d", resp.StatusCode)
	}

	now = now.Add(setupCodeFor)
	code = makeSetupCode(t, c, srv.URL, form)
	for i := 0; i < setupTriesPerAddr; i++ {
		post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"BBBB-BBBB"}`)
	}
	// Even the right code is refused once the address used up its tries.
	if st, _ := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`"}`); st != http.StatusTooManyRequests {
		t.Fatalf("past the limit: %d", st)
	}
}

// #1070: without sign-in, a code belongs to the browser that made it:
// another browser neither sees it nor can approve it.
func TestSetupCodeOnlyItsMaker(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	browser := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	mine, theirs := browser(), browser()
	code := makeSetupCode(t, mine, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}, "agent": {"claude"}})
	post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	if _, page := get(t, theirs, srv.URL+"/cli/setup"); strings.Contains(page, code) || strings.Contains(page, "Approve?") {
		t.Fatal("another browser sees the code")
	}
	if resp, _ := postSetupForm(t, theirs, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("another browser approves: %d", resp.StatusCode)
	}
	if n := liveWorkerKeys(app); n != 0 {
		t.Fatalf("%d keys", n)
	}
	if resp, _ := postSetupForm(t, mine, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("its maker approves: %d", resp.StatusCode)
	}
	if n := liveWorkerKeys(app); n != 1 {
		t.Fatalf("%d keys", n)
	}
}

// #641: with MERGEPACE_WORKER_IMAGE set, the screen gives the docker run
// line for the image with the code filled in, and keeps the install line
// under "Without a container"; without it, the container choice is hidden.
func TestSetupCodeContainerLine(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	form := url.Values{"repo": {"acme/app"}, "role": {"builder"}}

	app.WorkerImage = ""
	makeSetupCode(t, c, srv.URL, form)
	_, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	if strings.Contains(page, "docker run") || strings.Contains(page, "Without a container") {
		t.Errorf("no image set, but the screen offers the container:\n%s", page)
	}
	if !strings.Contains(page, `data-copy="line-0" class="primary"`) {
		t.Errorf("no image set: the install line's Copy should be the filled button:\n%s", page)
	}

	app.WorkerImage = "ghcr.io/acme/mergepace-worker:1.2"
	code := makeSetupCode(t, c, srv.URL, form)
	_, page = get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	want := "docker run -d --name mergepace-worker --restart unless-stopped -v mergepace-worker:/home/worker ghcr.io/acme/mergepace-worker:1.2 --code " + code + "</textarea>"
	if !strings.Contains(page, want) {
		t.Fatalf("no container line %q:\n%s", want, page)
	}
	if !strings.Contains(page, `data-copy="box-0" class="primary"`) || strings.Contains(page, `data-copy="line-0" class="primary"`) {
		t.Errorf("the container line's Copy should be the one filled button:\n%s", page)
	}
	if !strings.Contains(page, "Without a container") || !strings.Contains(page, "/install -o mergepace-install.sh") {
		t.Errorf("the install line should stay, folded under Without a container:\n%s", page)
	}
	// No docs address set: the screen says the network is open, with no
	// link (the project's docs aren't public, #1881).
	if !strings.Contains(page, "can reach any address on the network unless you limit it.") || strings.Contains(page, "worker-container.md") {
		t.Errorf("no docs address: the screen should say the network is open, with no link:\n%s", page)
	}
	app.DocsBase = "https://docs.example.com/mergepace/"
	_, page = get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	if !strings.Contains(page, `href="https://docs.example.com/mergepace/worker-container.md" rel="noopener noreferrer"`) {
		t.Errorf("with a docs address, the screen should link how to limit it, with rel=noopener noreferrer:\n%s", page)
	}
	// The part the screen reloads every few seconds shows the same.
	if _, part := get(t, c, srv.URL+"/cli/setup/part"); !strings.Contains(part, want) {
		t.Errorf("the reloaded part has no container line:\n%s", part)
	}
}
