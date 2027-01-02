package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/store"
)

var setupCodeRe = regexp.MustCompile(`Setup code <strong>([BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4})</strong>`)

// postSetupForm posts v to addr from the site itself, as the screen does.
func postSetupForm(t *testing.T, c *http.Client, origin, addr string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, addr, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// makeSetupCode makes a code on the screen with c and returns it as shown.
func makeSetupCode(t *testing.T, c *http.Client, site string, v url.Values) string {
	t.Helper()
	resp, _ := postSetupForm(t, c, site, site+"/cli/setup", v)
	// Never put in a link: the screen goes back to its own address.
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/cli/setup#setup-lines" {
		t.Fatalf("make: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, page := get(t, c, site+"/cli/setup")
	m := setupCodeRe.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no code on the page:\n%s", page)
	}
	return m[1]
}

// entrypointRun is a test volume and a fake mergepace for
// deploy/worker/entrypoint.sh (#641).
type entrypointRun struct {
	t    *testing.T
	home string
	bin  string
	log  string
}

func newEntrypointRun(t *testing.T) *entrypointRun {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the worker container's entrypoint runs on Linux")
	}
	for _, c := range []string{"sh", "sha256sum", "jq"} {
		if _, err := exec.LookPath(c); err != nil {
			t.Skipf("no %s here", c)
		}
	}
	dir := t.TempDir()
	r := &entrypointRun{t: t, home: filepath.Join(dir, "home"), bin: filepath.Join(dir, "bin"), log: filepath.Join(dir, "log")}
	for _, d := range []string{r.home, r.bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	realSleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep here")
	}
	// mergepace: logs setup and work calls. FAKE_SETUP says what setup
	// does: ok (saves a key), fail, or slow (runs until TERM, then gives
	// its task back; a second TERM kills it first). work --print --json
	// answers as the real one does (workInfo, cmd/mergepace/work_agent.go):
	// the keys work while the builder key hasn't expired (the test makes
	// it expire by changing its year).
	r.script("mergepace", `
log=`+shellQuote(r.log)+`
case "$*" in
"work --print --json")
	ok=false
	grep -qs '"expires": "2099-' "$HOME/.config/mergepace/worker-builder.json" && ok=true
	if [ -n "${FAKE_INSTALL:-}" ]; then
		printf '{"agent":"fake","check":"false","install":"echo installed >>%s","keys":[],"keys_work":%s}\n' "$log" "$ok"
	else
		printf '{"agent":"./fake-agent","keys":[],"keys_work":%s}\n' "$ok"
	fi
	exit 0 ;;
work*) echo work >>"$log"; exit 0 ;;
esac
echo "$*" >>"$log"
case "$FAKE_SETUP" in
ok)
	mkdir -p "$HOME/.config/mergepace"
	printf '{\n  "server": "https://mp.example.com",\n  "token": "t",\n  "role": "builder",\n  "expires": "2099-01-02T03:04:05.123456Z"\n}' >"$HOME/.config/mergepace/worker-builder.json"
	exit 0 ;;
slow)
	# Like signalContext: the first TERM starts the hand-back, and a
	# second one quits at once (the default action), before it's done.
	trap 'trap - TERM; `+shellQuote(realSleep)+` 0.3; echo gave-back >>"$log"; exit 0' TERM
	echo started >>"$log"
	i=0
	while [ $i -lt 200 ]; do `+shellQuote(realSleep)+` 0.05; i=$((i+1)); done
	exit 0 ;;
esac
echo "that code isn't valid" >&2
exit 1
`)
	// sleep: "sleep infinity" is where the container waits; the test
	// notes it instead.
	r.script("sleep", `
if [ "$1" = infinity ]; then echo waiting >>`+shellQuote(r.log)+`; exit 0; fi
exec `+shellQuote(realSleep)+` "$@"
`)
	return r
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }

func (r *entrypointRun) script(name, body string) {
	r.t.Helper()
	writeScript(r.t, filepath.Join(r.bin, name), "#!/bin/sh\n"+body)
}

// writeScript writes an executable script to path so it can be run at once.
// It's written under a temporary name, closed, then renamed into place:
// a parallel test's fork can still hold the descriptor of a file written
// in place, and running that file then fails with "text file busy" (#3598).
func writeScript(t *testing.T, path, content string) {
	t.Helper()
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func (r *entrypointRun) cmd(setup string, args ...string) *exec.Cmd {
	c := exec.Command("sh", append([]string{filepath.Join("..", "..", "deploy", "worker", "entrypoint.sh")}, args...)...)
	c.Env = []string{"HOME=" + r.home, "PATH=" + r.bin + ":" + os.Getenv("PATH"), "MERGEPACE_URL=https://mp.example.com/", "FAKE_SETUP=" + setup}
	return c
}

// run starts the container once and returns what the fake logged.
func (r *entrypointRun) run(setup string, args ...string) string {
	r.t.Helper()
	os.Remove(r.log)
	out, err := r.cmd(setup, args...).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "failed") {
		r.t.Logf("entrypoint: %v\n%s", err, out)
	}
	b, _ := os.ReadFile(r.log)
	return strings.ReplaceAll(string(b), "\n", ";")
}

// #641: docker stop while setup runs the worker reaches the worker, and
// the container ends only once it has given its task back.
func TestEntrypointStopWaitsForTheWorker(t *testing.T) {
	t.Parallel()

	r := newEntrypointRun(t)
	c := r.cmd("slow", "--code", "BCDF-GHJK")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Process.Kill()
	waitUntil(t, "setup to start", func() bool {
		b, _ := os.ReadFile(r.log)
		return strings.Contains(string(b), "started")
	})
	// Only the entrypoint gets it, as from the shipped ENTRYPOINT (tini
	// without -g, TestEntrypointImageSignalsTheShellOnly): it must pass it
	// on, once.
	if err := c.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the entrypoint didn't end after docker stop")
	}
	b, _ := os.ReadFile(r.log)
	if !strings.Contains(string(b), "gave-back") {
		t.Errorf("the container ended before the worker gave its task back: %q", b)
	}
	if strings.Contains(string(b), "waiting") {
		t.Errorf("a stop was taken for a failed code: %q", b)
	}
}

// savedSetup reads the saved setup code shown as code, as kept.
func savedSetup(t *testing.T, db *store.DB, code string) (store.SetupCode, bool) {
	t.Helper()
	var got store.SetupCode
	found, err := db.UpdateSetupCode(context.Background(), signInHash(normalUserCode(code)), time.Now(), func(c *store.SetupCode) bool {
		got = *c
		return false
	})
	if err != nil {
		t.Fatal(err)
	}
	return got, found
}

// savedWorkerKeys counts the worker keys working as the key list in db
// says: as a copy started now sees them.
func savedWorkerKeys(t *testing.T, db *store.DB, now time.Time) int {
	t.Helper()
	var r agenttoken.Registry
	if err := r.UseBackend(context.Background(), db.Keys(), now); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, k := range r.Live(now) {
		if k.Kind == agenttoken.KindWorker {
			n++
		}
	}
	return n
}

// failSetupSave is a database that fails to save an Approve.
type failSetupSave struct {
	*store.DB
	calls atomic.Int32
}

func (f *failSetupSave) UpdateSetupCode(ctx context.Context, id string, now time.Time, fn func(c *store.SetupCode) bool) (bool, error) {
	if f.calls.Add(1) == 2 { // the Approve's save
		return false, errors.New("database away")
	}
	return f.DB.UpdateSetupCode(ctx, id, now, fn)
}

// slowSetupSave records the time limit each save of a setup code got.
type slowSetupSave struct {
	*store.DB
	mu    sync.Mutex
	until []time.Time
}

func (f *slowSetupSave) UpdateSetupCode(ctx context.Context, id string, now time.Time, fn func(c *store.SetupCode) bool) (bool, error) {
	d, _ := ctx.Deadline()
	f.mu.Lock()
	f.until = append(f.until, d)
	f.mu.Unlock()
	return f.DB.UpdateSetupCode(ctx, id, now, fn)
}

// failReadSetupCodes is a database that can't list setup codes.
type failReadSetupCodes struct{ *store.DB }

func (f *failReadSetupCodes) SetupCodes(context.Context, string, time.Time) ([]store.SetupCode, error) {
	return nil, errors.New("database away")
}

// failSetupCount is a database that can't count tries.
type failSetupCount struct{ *store.DB }

func (f *failSetupCount) AddDeviceCount(context.Context, string, string, int, int, time.Time, time.Time) (bool, error) {
	return false, errors.New("database away")
}

// panicSignIns fails the test's server if it is asked anything.
type panicSignIns struct{ SignInStore }
