package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestSlotsLimitAndWake(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newSlots(2)
		first, second, third := s.tryAcquire(), s.tryAcquire(), s.tryAcquire()
		if !first || !second || third {
			t.Fatal("two slots should be free, then none")
		}
		done := make(chan bool, 1)
		go func() { done <- s.waitFree(context.Background()) }()
		synctest.Wait() // the waiter is blocked: every slot is busy
		select {
		case <-done:
			t.Fatal("waitFree returned with every slot busy")
		default:
		}
		s.release()
		if !<-done {
			t.Fatal("waitFree should return true once a slot frees")
		}
		ctx, cancel := context.WithCancel(context.Background())
		s.tryAcquire()
		cancel()
		if s.waitFree(ctx) {
			t.Fatal("waitFree should return false when ctx ends")
		}
		var nilSlots *slots
		if !nilSlots.tryAcquire() || !nilSlots.waitFree(context.Background()) {
			t.Fatal("a nil slots has no limit")
		}
	})
}

func TestWorkSettingsFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "work.json")
	os.WriteFile(p, []byte(`{"agent":"claude","slots":3,"dir":"/x"}`), 0o600)
	s, err := readWorkSettings(p)
	if err != nil || s.Agent != "claude" || s.Slots != 3 || s.Dir != "/x" {
		t.Fatalf("%+v %v", s, err)
	}
	os.WriteFile(p, []byte(`{"agnet":"claude"}`), 0o600)
	if _, err := readWorkSettings(p); err == nil || !strings.Contains(err.Error(), "Fix it or remove it") {
		t.Fatalf("an unknown field should be refused: %v", err)
	}
	if _, err := readWorkSettings(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Fatal("a missing file named with --settings is an error")
	}
	old := keyDir
	t.Cleanup(func() { keyDir = old })
	keyDir = func() (string, error) { return t.TempDir(), nil }
	if s, err := readWorkSettings(""); err != nil || s != (workSettings{}) {
		t.Fatalf("no default file means no settings: %+v %v", s, err)
	}
}

// Each start runs in its own fresh folder, removed after.
func TestWorkFreshFolderPerStart(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}, work: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	base := t.TempDir()
	var dirs []string
	w := newTestWorker(f, srv, "builder", func(ctx context.Context, _, _ []string, _ string, _ io.Writer) error {
		d, _ := ctx.Value(dirKey{}).(string)
		if _, err := os.Stat(d); err != nil || filepath.Dir(d) != base {
			t.Errorf("start folder %q: %v", d, err)
		}
		dirs = append(dirs, d)
		return nil
	})
	w.dir = base
	for i := 0; i < 2; i++ {
		if err := w.pass(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(dirs) != 2 || dirs[0] == dirs[1] {
		t.Fatalf("folders %v", dirs)
	}
	if left, _ := os.ReadDir(base); len(left) != 0 {
		t.Fatalf("folders left behind: %v", left)
	}
}

// With every slot busy the worker doesn't acknowledge an offer.
func TestWorkNoFreeSlotLeavesTheOffer(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	var mu sync.Mutex
	var acks int
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			io.WriteString(w, `{"start":{"start_id":"s-0000abcd","repo":"acme/app","tier":"standard"}}`)
		case "/api/v1/work/ack":
			mu.Lock()
			acks++
			mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","tier":"standard"}`)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", nil)
	w.slots = newSlots(1)
	w.slots.tryAcquire() // busy
	o, err := w.waitOffer(context.Background())
	if o != nil || err != nil || acks != 0 {
		t.Fatalf("offer %v err %v acks %d", o, err, acks)
	}
	w.slots.release()
	if o, err = w.waitOffer(context.Background()); o == nil || err != nil || acks != 1 || o.startID != "s-0000abcd" {
		t.Fatalf("offer %v err %v acks %d", o, err, acks)
	}
}

// A wait asks for one start per free slot and takes every offer it gets.
func TestWaitOffersAsksForFreeSlots(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	var mu sync.Mutex
	var asked string
	var acked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/work/wait":
			mu.Lock()
			asked = r.URL.Query().Get("slots")
			mu.Unlock()
			io.WriteString(w, `{"start":{"start_id":"s-0000abcd","repo":"acme/app","tier":"standard"},"starts":[{"start_id":"s-0000abcd","repo":"acme/app","tier":"standard"},{"start_id":"s-0000abce","repo":"acme/app","tier":"standard"}]}`)
		case "/api/v1/work/ack":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			acked = append(acked, body["start_id"])
			mu.Unlock()
			io.WriteString(w, `{"token":"mpt_START","tier":"standard"}`)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", nil)
	w.slots = newSlots(3)
	w.slots.tryAcquire() // one busy: two free
	offers, err := w.waitOffers(context.Background())
	if err != nil || len(offers) != 2 || asked != "2" || len(acked) != 2 {
		t.Fatalf("offers %v err %v asked %q acked %v", offers, err, asked, acked)
	}
	if w.slots.used != 3 {
		t.Fatalf("slots used %d, want 3", w.slots.used)
	}
}

// gitRepo makes an empty git repository at dir, or skips the test when git
// isn't installed.
func gitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git isn't installed")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
}

// --clone clones the repository into the start's folder.
func TestStartDirClones(t *testing.T) {
	src := t.TempDir()
	gitRepo(t, filepath.Join(src, "acme", "app"))
	base := t.TempDir()
	w := &workCmd{dir: base, clone: filepath.Join(src, "{repo}")}
	dir, err := w.startDir(context.Background(), "acme/app", "s-0000abcd")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != base {
		t.Fatalf("folder %q isn't in %q", dir, base)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("no clone in the start's folder: %v", err)
	}
	// A repository that can't be cloned leaves no folder behind.
	if _, err := w.startDir(context.Background(), "acme/none", "s-0000abce"); err == nil || !strings.Contains(err.Error(), "Check --clone") {
		t.Fatalf("a missing repository: %v", err)
	}
	if left, _ := os.ReadDir(base); len(left) != 1 {
		t.Fatalf("folders %v, want only the first clone's", left)
	}
}

// Something that isn't owner/name (including a name starting with "-", which
// git would read as an option) isn't cloned at all.
func TestStartDirCloneAddressIsNeverAnOption(t *testing.T) {
	src := t.TempDir()
	t.Chdir(src)
	gitRepo(t, filepath.Join(src, "acme", "app"))
	base := t.TempDir()
	w := &workCmd{dir: base, clone: "{repo}"}
	dir, err := w.startDir(context.Background(), "acme/app", "s-0000abcd")
	if err != nil {
		t.Fatalf("a valid owner/name should be cloned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("no clone: %v", err)
	}
	for _, repo := range []string{"-o/app", "--upload-pack=x", "acme", "acme/app/x", "/app", "acme/"} {
		if _, err := w.startDir(context.Background(), repo, "s-0000abce"); err == nil || !strings.Contains(err.Error(), "isn't a repository name") {
			t.Errorf("%q: %v", repo, err)
		}
	}
	if left, _ := os.ReadDir(base); len(left) != 1 {
		t.Fatalf("folders %v, want only the first clone's", left)
	}
}

// A start-up sweep removes only old folders startDir made.
func TestSweepStartDirs(t *testing.T) {
	base := t.TempDir()
	now := time.Now()
	old := now.Add(-staleStartDir - time.Minute)
	mk := func(name string, dir bool, mod time.Time) {
		p := filepath.Join(base, name)
		if dir {
			os.MkdirAll(filepath.Join(p, "sub"), 0o700)
			os.WriteFile(filepath.Join(p, "sub", "f"), []byte("x"), 0o600)
		} else {
			os.WriteFile(p, []byte("x"), 0o600)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	mk("s-0a1b2c3d4e-123456", true, old)      // left by a killed worker: removed
	mk("s-0a1b2c3d4e-654321", true, now)      // a start running now: kept
	mk("s-0a1b2c3d4e-777", false, old)        // a file: kept
	mk("notes", true, old)                    // a person's folder: kept
	mk("s-0a1b2c3d4e-12x", true, old)         // not a start's name: kept
	mk("s-NOTHEX-123", true, old)             // not a start ID: kept
	mk(startDirPrefix("s-ff")+"9", true, old) // removed
	if n := sweepStartDirs(base, now); n != 2 {
		t.Fatalf("removed %d, want 2", n)
	}
	var left []string
	entries, _ := os.ReadDir(base)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{"notes", "s-0a1b2c3d4e-12x", "s-0a1b2c3d4e-654321", "s-0a1b2c3d4e-777", "s-NOTHEX-123"}
	if strings.Join(left, " ") != strings.Join(want, " ") {
		t.Fatalf("left %v, want %v", left, want)
	}
	if n := sweepStartDirs(filepath.Join(base, "none"), now); n != 0 {
		t.Fatalf("a missing folder: %d", n)
	}
}

// --slots out of range is refused, and a flag wins over the settings file.
func TestRunWorkSlots(t *testing.T) {
	withKeyDir(t)
	checkAgent = installedOnly() // no agent installed: the error names the flag
	oldI := workInteractive
	t.Cleanup(func() { workInteractive = oldI })
	workInteractive = func() bool { return true }
	p := filepath.Join(t.TempDir(), "work.json")
	os.WriteFile(p, []byte(`{"slots":99}`), 0o600)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--slots", "9"}, "--slots must be from 1 to 8"},
		{[]string{"--slots", "-1"}, "--slots must be from 1 to 8"},
		{[]string{"--settings", p}, "--slots must be from 1 to 8"},
		// The flag's 2 wins over the file's 99: the next check is reached.
		{[]string{"--settings", p, "--slots", "2"}, "say which agent to run"},
	} {
		err := runWork(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
}

// A 503 with a Retry-After is a "busy, try again" answer: waitOffers
// reports it, and serve (not waitOffers) does the pausing.
func TestWaitOffersBusyAnswersRetryLater(t *testing.T) {
	f := &fakeWork{auth: map[string]string{}}
	h := f.handler(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/work/wait" {
			w.Header().Set("Retry-After", "300")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	w := newTestWorker(f, srv, "builder", nil)
	offers, err := w.waitOffers(context.Background())
	var rl *retryLater
	if offers != nil || !errors.As(err, &rl) || rl.d != 300*time.Second || !rl.grow {
		t.Fatalf("offers %v err %v", offers, err)
	}
}

// #2274: with no agent named, mergepace work runs the one installed here;
// with none installed, someone at a terminal (or --once, --poll) is told
// what to type, and a service runs the first agent and waits for it.
func TestWorkFindsInstalledAgent(t *testing.T) {
	withKeyDir(t)
	oldI := workInteractive
	t.Cleanup(func() { workInteractive = oldI })
	workInteractive = func() bool { return false }
	checkAgent = installedOnly("codex")
	if err := runWork([]string{"--print"}); err != nil {
		t.Fatalf("installed codex, --print: %v", err)
	}
	for _, c := range []struct {
		name, installed string
		terminal, exits bool
		want            string
	}{
		{"one", "codex", true, false, "codex"},
		{"several, no terminal", "claude codex", false, false, "claude"},
		{"none, terminal", "", true, false, ""},
		{"none, --once", "", false, true, ""},
		{"none, service", "", false, false, "claude"},
	} {
		checkAgent = installedOnly(strings.Fields(c.installed)...)
		if got := findAgent(context.Background(), c.terminal, c.exits); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	checkAgent = installedOnly()
	workInteractive = func() bool { return true }
	if err := runWork([]string{"--print"}); err == nil || !strings.Contains(err.Error(), "say which agent to run") {
		t.Fatalf("none installed at a terminal: %v", err)
	}
}
