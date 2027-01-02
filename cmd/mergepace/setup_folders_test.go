package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// setupAnswerFor is a server's answer to an approved code: one key per
// role for repo, and the agent.
func setupAnswerFor(agent, repo string, roles ...string) string {
	exp := time.Now().Add(90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	var keys []string
	for _, r := range roles {
		keys = append(keys, `{"token":"mpt_`+r+`_`+strings.ReplaceAll(repo, "/", "_")+`","role":"`+r+`","repos":["`+repo+`"],"login":"octo","expires":"`+exp+`"}`)
	}
	return `{"keys":[` + strings.Join(keys, ",") + `],"agent":"` + agent + `","tiers":["standard"],"slots":1}`
}

// filesUnder is every file under dir but the setups folder, with its
// bytes: the first setup as it is on disk.
func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == setupsFolder {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			b, _ := os.ReadFile(p)
			out[p] = string(b)
		}
		return nil
	})
	return out
}

// useCode runs the line with code against the server f, on a server
// that gives answer. It returns what setup said and the folder the worker
// started in.
func useCode(t *testing.T, u *url.URL, code string, finish func() error, service bool) (string, string, error) {
	t.Helper()
	var out strings.Builder
	var started string
	run := func() error {
		started, _ = setupKeyDir()
		return finish()
	}
	err := setupWithCode(context.Background(), u, code, "box", &out, func(time.Duration) {}, run, service)
	return out.String(), started, err
}

// #1899: a new line on a computer that already runs an agent is used: the
// setup there stays byte for byte, the new one gets its own private
// folder, and it is the one that starts. The same repositories, roles and
// agent take the place of that setup; the line used before starts its
// setup without the server.
func TestSetupSecondCodeAddsSetup(t *testing.T) {
	root, starts := withKeyDir(t)
	first := &fakeSetupServer{code: "AAAA-AAAA", answer: setupAnswerFor("claude", "acme/shop", "builder")}
	u := first.start(t)
	if _, started, err := useCode(t, u, "AAAA-AAAA", startWorker, false); err != nil || started != root {
		t.Fatalf("first setup: started in %q, %v", started, err)
	}
	before := filesUnder(t, root)
	if len(before) != 3 { // the key, work.json, setup-code
		t.Fatalf("first setup's files: %v", slices.Collect(maps.Keys(before)))
	}

	// The same server, a new code for another repository and agent.
	first.code, first.answer, first.polls = "BBBB-BBBB", setupAnswerFor("codex", "acme/app", "builder"), 0
	out, started, err := useCode(t, u, "BBBB-BBBB", startWorker, false)
	if err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(root, setupsFolder, "acme-app-builder-codex")
	if started != second || *starts != 2 {
		t.Fatalf("started in %q (%d starts), want %q", started, *starts, second)
	}
	if !strings.Contains(out, "Added Codex as a builder for acme/app. Claude Code for acme/shop on this computer stays as it was.") {
		t.Fatalf("output:\n%s", out)
	}
	if after := filesUnder(t, root); !maps.Equal(before, after) {
		t.Fatalf("the first setup changed:\nbefore %v\nafter  %v", before, after)
	}
	k, _, err := readKeyAt(filepath.Join(second, "worker-builder.json"))
	if err != nil || k.Token != "mpt_builder_acme_app" || k.Server != u.String() {
		t.Fatalf("second key: %+v %v", k, err)
	}
	cfg, err := readWorkSettings(filepath.Join(second, "work.json"))
	if err != nil || cfg.Agent != "codex" {
		t.Fatalf("second settings: %+v %v", cfg, err)
	}
	hash, _ := os.ReadFile(filepath.Join(second, setupCodeFile))
	if strings.Contains(string(hash), "BBBB") || strings.TrimSpace(string(hash)) != codeHash(u, "BBBB-BBBB") {
		t.Fatalf("setup-code holds %q", hash)
	}
	for _, p := range []string{filepath.Join(root, setupsFolder), second} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	for _, f := range []string{"worker-builder.json", "work.json", setupCodeFile} {
		if fi, err := os.Stat(filepath.Join(second, f)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, fi.Mode(), err)
		}
	}

	// The same repositories, roles and agent: it takes that one's place.
	first.code, first.polls = "CCCC-CCCC", 0
	first.answer = strings.Replace(setupAnswerFor("codex", "acme/app", "builder"), "mpt_builder_acme_app", "mpt_new", 1)
	out, started, err = useCode(t, u, "CCCC-CCCC", startWorker, false)
	if err != nil || started != second || !strings.Contains(out, "Set Codex up again as a builder for acme/app") {
		t.Fatalf("replace: started in %q, %v\n%s", started, err, out)
	}
	if list := listSetups(); len(list) != 2 {
		t.Fatalf("setups: %+v", list)
	}
	if k, _, _ := readKeyAt(filepath.Join(second, "worker-builder.json")); k.Token != "mpt_new" {
		t.Fatalf("replaced key: %+v", k)
	}
	if after := filesUnder(t, root); !maps.Equal(before, after) {
		t.Fatal("the first setup changed")
	}

	// The line used before starts its setup, without using the code.
	uses := first.uses
	out, started, err = useCode(t, u, "CCCC-CCCC", startWorker, false)
	if err != nil || started != second || first.uses != uses || !strings.Contains(out, "used this line before") {
		t.Fatalf("again: started in %q, uses %d→%d, %v\n%s", started, uses, first.uses, err, out)
	}
	_, started, err = useCode(t, u, "AAAA-AAAA", startWorker, false)
	if err != nil || started != root || first.uses != uses {
		t.Fatalf("first line again: started in %q, %v", started, err)
	}
}

// #1899: a code that is wrong or used, or a server that can't be reached,
// starts nothing and changes nothing; only the line this computer used
// before starts without the server.
func TestSetupSecondCodeRefused(t *testing.T) {
	root, starts := withKeyDir(t)
	f := &fakeSetupServer{code: "AAAA-AAAA", answer: setupAnswerFor("claude", "acme/shop", "builder")}
	u := f.start(t)
	if _, _, err := useCode(t, u, "AAAA-AAAA", startWorker, false); err != nil {
		t.Fatal(err)
	}
	before := filesUnder(t, root)
	for _, c := range []struct{ name, code, answer, want string }{
		{"wrong", "ZZZZ-ZZZZ", "", "This setup code is wrong."},
		{"used", "AAAA-BBBB", `{"error":"used_twice","error_description":"This code was used twice. Make a new one."}`, "used twice"},
	} {
		f.code, f.answer, f.status, f.polls = "AAAA-BBBB", c.answer, http.StatusBadRequest, 0
		_, _, err := useCode(t, u, c.code, startWorker, false)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	if *starts != 1 || !maps.Equal(before, filesUnder(t, root)) {
		t.Fatalf("a refused code started (%d) or changed something", *starts)
	}
	if _, err := os.Stat(filepath.Join(root, setupsFolder)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused code made a folder: %v", err)
	}

	down := httptest.NewServer(http.NotFoundHandler())
	du, _ := url.Parse(down.URL)
	down.Close()
	if _, _, err := useCode(t, du, "AAAA-AAAA", startWorker, false); err == nil || !strings.Contains(err.Error(), "make a new one") || *starts != 1 {
		t.Fatalf("unreachable server: %v, %d starts", err, *starts)
	}
	// The same server and line as before: no call needed.
	f.status = http.StatusInternalServerError
	if _, started, err := useCode(t, u, "AAAA-AAAA", startWorker, false); err != nil || started != root || *starts != 2 {
		t.Fatalf("line used before: %q %v", started, err)
	}
}

// #1899: --service on a computer that already has a setup says so before
// the code is used, and the new setup runs in this window.
func TestSetupSecondCodeService(t *testing.T) {
	_, starts := withKeyDir(t)
	f := &fakeSetupServer{code: "AAAA-AAAA", answer: setupAnswerFor("claude", "acme/shop", "builder")}
	u := f.start(t)
	services := 0
	service := func() error { services++; return nil }
	if _, _, err := useCode(t, u, "AAAA-AAAA", service, true); err != nil || services != 1 {
		t.Fatalf("first setup as a service: %d, %v", services, err)
	}
	f.code, f.answer, f.polls = "BBBB-BBBB", setupAnswerFor("codex", "acme/app", "reviewer"), 0
	out, _, err := useCode(t, u, "BBBB-BBBB", service, true)
	if err != nil || services != 1 || *starts != 1 {
		t.Fatalf("second: %d services, %d starts, %v", services, *starts, err)
	}
	said, used := strings.Index(out, "runs in this window for now"), strings.Index(out, "press Approve")
	if said < 0 || used < 0 || said > used {
		t.Fatalf("not said before the code was used:\n%s", out)
	}
	// The second line again: still no service for it.
	if out, _, err := useCode(t, u, "BBBB-BBBB", service, true); err != nil || services != 1 || *starts != 2 || !strings.Contains(out, "runs in this window") {
		t.Fatalf("second again: %d services, %d starts, %v\n%s", services, *starts, err, out)
	}
	// The first line again: its service, as before.
	if _, _, err := useCode(t, u, "AAAA-AAAA", service, true); err != nil || services != 2 {
		t.Fatalf("first again: %d services, %v", services, err)
	}
}

// #1899: mergepace work and logout with several setups say which there
// are and how to pick one; without a terminal work starts the first.
func TestChooseSetup(t *testing.T) {
	root, _ := withKeyDir(t)
	unpick := keepSetupPick()
	if err := chooseSetup("", "work", true); err != nil || pickedSetup.sub != "" {
		t.Fatalf("no setup: %+v %v", pickedSetup, err)
	}
	k := workerKey{Server: "https://mp.example.com", Token: "t", Role: "builder", Repos: []string{"acme/shop"}, Expires: time.Now().Add(time.Hour)}
	if _, err := saveKey(k); err != nil {
		t.Fatal(err)
	}
	usePickedSetup(setupEntry{sub: "acme-app-reviewer-codex"})
	k.Role, k.Repos = "reviewer", []string{"acme/app"}
	if _, err := saveKey(k); err != nil {
		t.Fatal(err)
	}
	if _, err := setWorkSettings(func(c *workSettings) { c.Agent = "codex" }); err != nil {
		t.Fatal(err)
	}
	unpick()
	if _, err := os.Stat(filepath.Join(root, "work.json")); err == nil {
		t.Fatal("the second setup's settings went to the first")
	}

	err := chooseSetup("", "work", true)
	if err == nil || !strings.Contains(err.Error(), "2 setups: acme-shop-builder (The worker for acme/shop) and acme-app-reviewer-codex (Codex for acme/app)") ||
		!strings.Contains(err.Error(), "mergepace work --setup <name>") {
		t.Fatalf("asking: %v", err)
	}
	if err := chooseSetup("", "work", false); err != nil || pickedSetup.sub != "" || !pickedSetup.chosen {
		t.Fatalf("no terminal: %+v %v", pickedSetup, err)
	}
	unpick()
	if err := chooseSetup("ACME-APP-REVIEWER-CODEX", "work", true); err != nil || pickedSetup.sub != "acme-app-reviewer-codex" {
		t.Fatalf("named: %+v %v", pickedSetup, err)
	}
	if k, _, err := readKey("reviewer"); err != nil || k.Repos[0] != "acme/app" {
		t.Fatalf("picked setup's key: %+v %v", k, err)
	}
	unpick()
	if err := chooseSetup("nope", "logout", true); err == nil || !strings.Contains(err.Error(), "mergepace logout --setup <name>") {
		t.Fatalf("unknown name: %v", err)
	}
}

// #1899: logout with several setups asks which one, and signs out only
// the one named.
func TestLogoutSeveralSetups(t *testing.T) {
	var cancelled []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancelled = append(cancelled, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	root, _ := withKeyDir(t)
	unpick := keepSetupPick()
	k := workerKey{Server: srv.URL, Token: "mpt_first", Role: "builder", Repos: []string{"acme/shop"}, Expires: time.Now().Add(time.Hour)}
	saveKey(k)
	usePickedSetup(setupEntry{sub: "acme-app-builder"})
	k.Token, k.Repos = "mpt_second", []string{"acme/app"}
	saveKey(k)
	unpick()
	if err := runLogout(nil); err == nil || !strings.Contains(err.Error(), "mergepace logout --setup <name>") || len(cancelled) != 0 {
		t.Fatalf("no setup named: %v, %v", err, cancelled)
	}
	if err := runLogout([]string{"--setup", "acme-app-builder"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cancelled, []string{"Bearer mpt_second"}) {
		t.Fatalf("cancelled %v", cancelled)
	}
	if _, err := os.Stat(filepath.Join(root, "worker-builder.json")); err != nil {
		t.Fatal("the first setup was signed out")
	}
}

// #1899: the agent users' check covers every setup's keys, not only the
// one that runs.
func TestWorkerSecretsEverySetup(t *testing.T) {
	root, _ := withKeyDir(t)
	usePickedSetup(setupEntry{sub: "acme-app-builder-codex"})
	os.MkdirAll(filepath.Join(root, setupsFolder, "acme-app-builder-codex"), 0o700)
	os.MkdirAll(filepath.Join(root, setupsFolder, "acme-web-reviewer"), 0o700)
	got := workerSecrets()
	for _, want := range []string{root, filepath.Join(root, "worker-builder.json"), filepath.Join(root, setupsFolder),
		filepath.Join(root, setupsFolder, "acme-app-builder-codex", "worker-planner.json"),
		filepath.Join(root, setupsFolder, "acme-web-reviewer"), filepath.Join(root, setupsFolder, "acme-web-reviewer", "worker-reviewer.json")} {
		if !slices.Contains(got, want) {
			t.Fatalf("%s isn't checked: %v", want, got)
		}
	}
}

// #1899: a setup's name comes from the server's answer: only letters,
// digits and single hyphens reach the path, and a name that is taken
// gets a number.
func TestSetupNameFor(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f    setupFacts
		want string
	}{
		{setupFacts{repos: []string{"Acme/App"}, roles: []string{"builder"}, agent: "codex"}, "acme-app-builder-codex"},
		{setupFacts{repos: []string{"../../etc/x", "a/b"}, roles: []string{"builder", "reviewer"}}, "etc-x-a-b-builder-reviewer"},
		{setupFacts{repos: []string{"/.."}}, "setup"},
		{setupFacts{repos: []string{strings.Repeat("a/", 40)}}, strings.TrimRight(strings.Repeat("a-", 24), "-")},
	} {
		got := setupNameFor(c.f)
		if got != c.want || !okSetupName.MatchString(got) {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
	if got := defaultWorkerName("box", ""); got != "worker-box" {
		t.Fatal(got)
	}
	if got := defaultWorkerName("box", "acme-app-builder-codex"); got != "worker-box-acme-app-builder-codex" {
		t.Fatal(got)
	}
}
