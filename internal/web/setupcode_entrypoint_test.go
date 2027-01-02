package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

func TestCheckWorkerImage(t *testing.T) {
	t.Parallel()

	for _, ok := range []string{"", " ", "mergepace-worker", "acme/mergepace-worker:latest", "ghcr.io/acme/mergepace-worker:1.2",
		"registry.example.com:5000/team/worker", "worker@sha256:" + strings.Repeat("a", 64), "a/b_c/d__e:v1.0-rc"} {
		if err := CheckWorkerImage(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"Acme/Worker", "worker; rm -rf /", "worker latest", "worker:$(id)", "-v /:/host", "worker:", "worker@sha256:abc", strings.Repeat("a", 256)} {
		if err := CheckWorkerImage(bad); err == nil {
			t.Errorf("%q: should be refused", bad)
		}
	}
	if got := (&Server{WorkerImage: "worker;id"}).workerImage(); got != "" {
		t.Errorf("a bad image must not reach the line, got %q", got)
	}
}

// #641: docs/worker-container.md shows the compose file people save, since
// they can't get it from the repository; it must stay the same as
// deploy/worker/compose.yaml.
func TestWorkerComposeInDocs(t *testing.T) {
	t.Parallel()

	file, err := os.ReadFile(filepath.Join("..", "..", "deploy", "worker", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "worker-container.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "\n```yaml\n")
	if !ok {
		t.Fatal("docs/worker-container.md has no ```yaml block with the compose file")
	}
	block, _, ok := strings.Cut(rest, "```\n")
	if !ok {
		t.Fatal("docs/worker-container.md: the ```yaml block isn't closed")
	}
	if block != string(file) {
		t.Errorf("the compose file in docs/worker-container.md differs from deploy/worker/compose.yaml: copy the file into the page again.\npage:\n%s\nfile:\n%s", block, file)
	}
}

// #641: the container sends each code to the server once, so --restart
// can't use up the server's tries for the address, even after the keys
// expire.
func TestEntrypointSendsACodeOnce(t *testing.T) {
	t.Parallel()

	t.Run("a failed code isn't sent again", func(t *testing.T) {
		r := newEntrypointRun(t)
		if got := r.run("fail", "--code", "BCDF-GHJK"); got != "setup --server https://mp.example.com/ --code BCDF-GHJK;waiting;" {
			t.Errorf("first start: %q", got)
		}
		if got := r.run("fail", "--code", "BCDF-GHJK"); got != "waiting;" {
			t.Errorf("restart: %q, want it to wait without sending the code", got)
		}
		if b, _ := os.ReadFile(filepath.Join(r.home, ".config", "mergepace", "code-used")); strings.Contains(string(b), "BCDF") {
			t.Errorf("the code itself is kept in the volume: %q", b)
		}
		if got := r.run("fail", "--code", "CDFG-HJKL"); got != "setup --server https://mp.example.com/ --code CDFG-HJKL;waiting;" {
			t.Errorf("a new code: %q, want it sent", got)
		}
	})
	t.Run("set up, then the keys expire", func(t *testing.T) {
		r := newEntrypointRun(t)
		if got := r.run("ok", "--code", "BCDF-GHJK"); got != "setup --server https://mp.example.com/ --code BCDF-GHJK;" {
			t.Errorf("first start: %q", got)
		}
		if got := r.run("ok", "--code", "BCDF-GHJK"); got != "work;" {
			t.Errorf("restart with working keys: %q, want the worker without the code", got)
		}
		if got := r.run("ok"); got != "work;" {
			t.Errorf("start without a code: %q", got)
		}
		key := filepath.Join(r.home, ".config", "mergepace", "worker-builder.json")
		b, err := os.ReadFile(key)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(key, []byte(strings.Replace(string(b), "2099-", "2020-", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := r.run("ok", "--code", "BCDF-GHJK"); got != "waiting;" {
			t.Errorf("restart with expired keys: %q, want it to wait without sending the old code", got)
		}
		if got := r.run("ok"); got != "waiting;" {
			t.Errorf("start without a code, keys expired: %q", got)
		}
		if got := r.run("ok", "--code", "CDFG-HJKL"); got != "setup --server https://mp.example.com/ --code CDFG-HJKL;" {
			t.Errorf("a new line after the keys expired: %q", got)
		}
	})
}

// #1391: the entrypoint installs the agent with the commands from
// mergepace's JSON answer when its check fails.
func TestEntrypointInstallsTheAgent(t *testing.T) {
	t.Parallel()

	r := newEntrypointRun(t)
	c := r.cmd("fail")
	c.Env = append(c.Env, "FAKE_INSTALL=1")
	os.Remove(r.log)
	if out, err := c.CombinedOutput(); !strings.Contains(string(out), "the agent is installed") {
		t.Fatalf("entrypoint: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(r.log); !strings.Contains(string(b), "installed\n") {
		t.Errorf("the install command didn't run: %q", b)
	}
}

// #1391: the image makes the agent users with --worker (no SUDO_USER by
// hand), and names its container as the docker run line does, so the
// worker's docker exec lines work as given.
func TestWorkerImageSetup(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "worker", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	file := string(b)
	if strings.Contains(file, "SUDO_USER") || !strings.Contains(file, "mergepace setup --agent-user mpagent --worker worker") {
		t.Error("Dockerfile: want mergepace setup --agent-user mpagent --worker worker, without SUDO_USER")
	}
	if !strings.Contains(file, "ENV MERGEPACE_CONTAINER=mergepace-worker ") || !strings.Contains(containerLine("img", "BCDF-GHJK"), "--name mergepace-worker ") {
		t.Error("the image's MERGEPACE_CONTAINER and the docker run line's --name differ")
	}
}

// #641: tini must signal only its child. With -g, setup (in the
// entrypoint's process group) gets docker stop's SIGTERM from tini as well
// as from the entrypoint, and the second one quits the worker before it
// gives its task back.
func TestEntrypointImageSignalsTheShellOnly(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "worker", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	var entry string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "ENTRYPOINT ") {
			entry = line
		}
	}
	if entry != `ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/mergepace-entrypoint"]` {
		t.Errorf("Dockerfile: %q, want tini without -g running the entrypoint", entry)
	}
}

// The line's steps, shown one by one, are its three commands (download,
// check, run) whatever the line's options: Steps splits the line at " && ",
// so a change to its shape shows here.
func TestSetupCodeSteps(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}, "service": {"1"}})
	_, page := get(t, c, srv.URL+"/cli/setup?repo=acme/app")
	m := regexp.MustCompile(`<ol class="steps">((?:<li><code>[^<]*</code></li>)*)</ol>`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no steps:\n%s", page)
	}
	steps := regexp.MustCompile(`<li><code>([^<]*)</code></li>`).FindAllStringSubmatch(m[1], -1)
	if len(steps) != 3 || !strings.HasPrefix(steps[0][1], "curl ") || !strings.HasPrefix(steps[1][1], "(sha256sum ") || !strings.HasPrefix(steps[2][1], "sh ") {
		t.Fatalf("steps %q: want curl, the check, sh", steps)
	}
	for _, service := range []bool{false, true} {
		for _, code := range []string{"", "BCDF-GHJK"} {
			if n := len(strings.Split(installCommand("https://mp.example.com", "a", code, service), " && ")); n != 3 {
				t.Errorf("service %v, code %q: %d steps, want 3", service, code, n)
			}
		}
	}
	// One line for every machine (#1886): no separate Mac line or hint.
	if strings.Contains(page, "On macOS") || strings.Contains(page, `id="mac-`) {
		t.Error("the page still shows a Mac line or hint")
	}
}

// #4127: a setup code made on one server copy is used, approved and
// collected on the others (as after a restart: nothing of it is in a
// copy's memory), once; the code and the keys waiting for the machine are
// sealed at rest, and the keys are gone once taken.
func TestSetupCodeAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	srvA, _ := sharedCopy(t, db, time.Now)
	srvB, _ := sharedCopy(t, db, time.Now)
	onA, _ := signIn(t, srvA, "good")
	onB := carry(t, onA, srvA, srvB)
	form := url.Values{"repo": {"acme/app"}, "role": {"builder", "reviewer"}, "tier": {"strong"}, "slots": {"2"}}

	code := makeSetupCode(t, onA, srvA.URL, form)
	if _, page := get(t, onB, srvB.URL+"/cli/setup"); !strings.Contains(page, code) {
		t.Fatal("a code made on A isn't shown on B")
	}
	sc, found := savedSetup(t, db, code)
	if !found || strings.Contains(string(sc.Code), code) || sc.ID == normalUserCode(code) {
		t.Fatalf("code not saved, or saved in the clear: %v %+v", found, sc)
	}

	st, out := post(t, srvB.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"build-box"}`)
	if st != http.StatusOK || out["request"] == nil {
		t.Fatalf("use on B: %d %v", st, out)
	}
	request := out["request"].(string)
	if _, out := post(t, srvA.URL+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`); out["error"] != "authorization_pending" {
		t.Fatalf("poll on A before Approve: %v", out)
	}
	if _, part := get(t, onA, srvA.URL+"/cli/setup/part"); !strings.Contains(part, "A machine named build-box") || !strings.Contains(part, "Approve?") {
		t.Fatalf("no Approve? on A:\n%s", part)
	}
	if resp, _ := postSetupForm(t, onB, srvB.URL, srvB.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve on B: %d", resp.StatusCode)
	}
	if resp, _ := postSetupForm(t, onA, srvA.URL, srvA.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("approved again on A: %d", resp.StatusCode)
	}
	if n := savedWorkerKeys(t, db, time.Now()); n != 2 {
		t.Fatalf("%d keys after Approve", n)
	}
	sc, _ = savedSetup(t, db, code)
	if sc.State != setupApproved || sc.Tokens == nil || strings.Contains(string(sc.Tokens), agenttoken.Prefix) {
		t.Fatalf("keys waiting not sealed: %+v", sc)
	}
	// A third copy, as after a deploy, hands the keys out, once.
	srvC, _ := sharedCopy(t, db, time.Now)
	st, out = post(t, srvC.URL+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`)
	if st != http.StatusOK || out["slots"].(float64) != 2 {
		t.Fatalf("keys on C: %d %v", st, out)
	}
	keys := out["keys"].([]any)
	if len(keys) != 2 || !strings.HasPrefix(keys[0].(map[string]any)["token"].(string), agenttoken.Prefix) {
		t.Fatalf("keys: %v", keys)
	}
	for _, srv := range []string{srvA.URL, srvB.URL, srvC.URL} {
		if _, out := post(t, srv+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`); out["error"] != "expired_token" {
			t.Fatalf("keys handed out twice: %v", out)
		}
	}
	if sc, _ = savedSetup(t, db, code); sc.State != setupDone || sc.Tokens != nil || sc.Request != "" {
		t.Fatalf("keys kept after they were taken: %+v", sc)
	}
	if st, _ := post(t, srvA.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"other"}`); st != http.StatusConflict {
		t.Fatalf("use after done: %d", st)
	}
	if _, page := get(t, onB, srvB.URL+"/cli/setup"); !strings.Contains(page, "build-box has its keys") {
		t.Fatalf("no done line on B:\n%s", page)
	}
	if n := savedWorkerKeys(t, db, time.Now()); n != 2 {
		t.Fatalf("%d keys after they were taken", n)
	}
}

// #4127: across copies, a second use cancels keys made but not taken, a
// no reaches the machine, keys never taken are cancelled when the code
// ends, and the tries from one address are counted over every copy.
func TestSetupCodeAcrossCopiesEnds(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	now := time.Now()
	clock := func() time.Time { return now }
	srvA, appA := sharedCopy(t, db, time.Now)
	srvB, appB := sharedCopy(t, db, time.Now)
	appA.Now, appB.Now = clock, clock
	onA, _ := signIn(t, srvA, "good")
	onB := carry(t, onA, srvA, srvB)
	form := url.Values{"repo": {"acme/app"}, "role": {"builder"}}

	// Approved on A, used again on B: the keys are cancelled.
	code := makeSetupCode(t, onA, srvA.URL, form)
	_, out := post(t, srvA.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"mine"}`)
	first := out["request"].(string)
	postSetupForm(t, onA, srvA.URL, srvA.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	if n := savedWorkerKeys(t, db, now); n != 1 {
		t.Fatalf("%d keys after Approve", n)
	}
	if st, _ := post(t, srvB.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"theirs"}`); st != http.StatusConflict {
		t.Fatalf("second use on B: %d", st)
	}
	if n := savedWorkerKeys(t, db, now); n != 0 {
		t.Fatalf("%d keys working after a second use", n)
	}
	if _, out := post(t, srvA.URL+"/api/v1/cli/setup/token", "", `{"request":"`+first+`"}`); out["error"] != "used_twice" {
		t.Fatalf("first machine after a second use: %v", out)
	}

	// No on B reaches the machine polling A.
	code = makeSetupCode(t, onA, srvA.URL, form)
	_, out = post(t, srvA.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"mine"}`)
	postSetupForm(t, onB, srvB.URL, srvB.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"deny"}})
	if _, out := post(t, srvA.URL+"/api/v1/cli/setup/token", "", `{"request":"`+out["request"].(string)+`"}`); out["error"] != "access_denied" {
		t.Fatalf("after no: %v", out)
	}

	// Approved and never taken: cancelled by the sweep once the code ends.
	code = makeSetupCode(t, onA, srvA.URL, form)
	post(t, srvA.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	postSetupForm(t, onB, srvB.URL, srvB.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	if n := savedWorkerKeys(t, db, now); n != 1 {
		t.Fatalf("%d keys after Approve", n)
	}
	now = now.Add(setupCodeFor)
	appB.sweepSignInsOnce(context.Background())
	if n := savedWorkerKeys(t, db, now); n != 0 {
		t.Fatalf("%d keys working after the code ended", n)
	}
	if _, found := savedSetup(t, db, code); found {
		t.Fatal("an ended code is still kept")
	}

	// Wrong codes sent to either copy count together; then even the right
	// code is refused.
	now = now.Add(setupCodeFor)
	code = makeSetupCode(t, onA, srvA.URL, form)
	for i := 0; i < setupTriesPerAddr; i++ {
		srv := srvA
		if i%2 == 1 {
			srv = srvB
		}
		post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"BBBB-BBBB"}`)
	}
	if st, _ := post(t, srvB.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`"}`); st != http.StatusTooManyRequests {
		t.Fatalf("past the limit across copies: %d", st)
	}
	// A person's codes are counted over every copy too.
	for i := 1; i < setupPerPerson; i++ {
		makeSetupCode(t, onB, srvB.URL, form)
	}
	if resp, _ := postSetupForm(t, onA, srvA.URL, srvA.URL+"/cli/setup", form); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("too many codes across copies: %d", resp.StatusCode)
	}
}

// #4127: when the database can't save an Approve, the keys just made are
// cancelled (nobody gets them) and the person is told to try again; when
// it can't count a try, the code isn't used (fail closed).
func TestSetupCodeSavedFailsClosed(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	srv, app := sharedCopy(t, db, time.Now)
	f := &failSetupSave{DB: db}
	app.SignIns = func() SignInStore { return f }
	c, _ := signIn(t, srv, "good")
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	_, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	request := out["request"].(string)
	f.calls.Store(0)
	if resp, page := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(page, "Try again in a moment") {
		t.Fatalf("approve not saved: %d", resp.StatusCode)
	}
	if n := savedWorkerKeys(t, db, time.Now()); n != 0 {
		t.Fatalf("%d keys working though the Approve wasn't saved", n)
	}
	if _, out := post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+request+`"}`); out["error"] != "authorization_pending" {
		t.Fatalf("machine after an Approve not saved: %v", out)
	}

	app.SignIns = func() SignInStore { return &failSetupCount{DB: db} }
	if st, _ := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})+`","machine":"m"}`); st != http.StatusServiceUnavailable {
		t.Fatalf("try not counted: %d", st)
	}
}

// #4209: the save after the access checks has its own time limit, not
// what is left of the first read's, so slow GitHub can't cancel the keys.
func TestSetupCodeApproveSaveOwnTimeLimit(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	srv, app := sharedCopy(t, db, time.Now)
	f := &slowSetupSave{DB: db}
	app.SignIns = func() SignInStore { return f }
	c, _ := signIn(t, srv, "good")
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	f.mu.Lock()
	f.until = nil
	f.mu.Unlock()
	if resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve: %d", resp.StatusCode)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.until) != 2 || !f.until[1].After(f.until[0]) {
		t.Fatalf("the save should get its own time limit, later than the first read's: %v", f.until)
	}
	if n := savedWorkerKeys(t, db, time.Now()); n != 1 {
		t.Fatalf("%d keys after Approve", n)
	}
}

// #4209: when the saved codes can't be read, the screen says so instead of
// looking as if the codes were gone.
func TestSetupCodeReadFailedShowsLine(t *testing.T) {
	t.Parallel()

	const line = "Couldn't load your setup codes. Refresh in a moment."
	db := sharedDB(t)
	srv, app := sharedCopy(t, db, time.Now)
	c, _ := signIn(t, srv, "good")
	makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	if _, page := get(t, c, srv.URL+"/cli/setup/part"); strings.Contains(page, line) {
		t.Fatalf("line shown though the read worked:\n%s", page)
	}
	app.SignIns = func() SignInStore { return &failReadSetupCodes{DB: db} }
	for _, path := range []string{"/cli/setup/part", "/cli/setup"} {
		if _, page := get(t, c, srv.URL+path); !strings.Contains(html.UnescapeString(page), line) {
			t.Fatalf("%s: no line when the read failed:\n%s", path, page)
		}
	}
}

// #4127: with a database but no MERGEPACE_TOKEN_KEY to seal them, setup
// codes stay in memory as before: the database is never asked.
func TestSetupCodeNoSealerStaysInMemory(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.SignIns = func() SignInStore { return panicSignIns{} }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}})
	_, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+code+`","machine":"m"}`)
	postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {code}, "do": {"approve"}})
	if st, out := post(t, srv.URL+"/api/v1/cli/setup/token", "", `{"request":"`+out["request"].(string)+`"}`); st != http.StatusOK || len(out["keys"].([]any)) != 1 {
		t.Fatalf("keys: %d %v", st, out)
	}
}
