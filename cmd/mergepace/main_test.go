package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
)

type addStartStore struct {
	dispatch.Store
	err error
}

func (a addStartStore) AddStart(context.Context, launcher.Start) error { return a.err }

// Issue #823: a saved start tells the web app, a refused one doesn't.
func TestCheckingStoreAddStartNotifies(t *testing.T) {
	var got []string
	c := checkingStore{Store: addStartStore{}, added: func(repo string) { got = append(got, repo) }}
	if err := c.AddStart(context.Background(), launcher.Start{Repo: "acme/app"}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("added called with %v, want [acme/app]", got)
	}
	c.Store = addStartStore{err: errors.New("taken")}
	if err := c.AddStart(context.Background(), launcher.Start{Repo: "acme/app"}); err == nil {
		t.Fatal("want the store's error")
	}
	if len(got) != 1 {
		t.Fatalf("added called on a failed save: %v", got)
	}
}

// The router's settings are those of the repository with its current ID
// (#1124): a replaced repository has the defaults, and while the ID can't
// be read none, with the error, so the router stops by itself (#1153).
// Without IDs, by name.
func TestRouterConfigRepoID(t *testing.T) {
	base := config.Default()
	prefs := &settings.Store{Base: base}
	id := "42"
	current := func(context.Context, string) (string, string) {
		if id == "" {
			return "", ""
		}
		return "github.com", id
	}
	prefs.CurrentID = current
	if _, _, err := prefs.Update("acme/app", func(st *settings.Settings) { st.Label = "mine" }); err != nil {
		t.Fatal(err)
	}
	cfgFor := routerConfig(prefs, true, current)
	if c, err := cfgFor("acme/app"); err != nil || c.Tasks.Label != "mine" {
		t.Fatalf("own: %q %v", c.Tasks.Label, err)
	}
	id = "43"
	if c, err := cfgFor("acme/app"); err != nil || c.Tasks.Label != base.Tasks.Label {
		t.Fatalf("replaced: %q %v, want the server's %q", c.Tasks.Label, err, base.Tasks.Label)
	}
	id = ""
	if _, err := cfgFor("acme/app"); !errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("ID unknown: %v, want ErrRepoIDUnknown", err)
	}
	if c, err := routerConfig(prefs, false, current)("acme/app"); err != nil || c.Tasks.Label != "mine" {
		t.Fatalf("without IDs: %q %v", c.Tasks.Label, err)
	}
}

// An ID the database fills in for a key reaches the other server copies'
// memory through syncIDs, which reads only the keys changed since the last
// read (Registry.Refresh), not every key.
func TestSyncIDsReadsFilledKeys(t *testing.T) {
	url := freshDB(t)
	ctx := context.Background()
	now := time.Now()
	p1, _, app1 := newPersister(t, url)
	p2, _, app2 := newPersister(t, url)
	p1.load(ctx)
	p2.load(ctx)
	signer, _ := agenttoken.NewSigner("00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff")
	_, c, _ := signer.Make("acme/app", "octo", now)
	c.Host, c.RepoID = "", ""
	if err := app1.Issued.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if _, err := p1.db.FillRepoIDs(ctx, "github.com", func(context.Context, string) (string, error) { return "42", nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := p2.syncIDs(ctx, p2.db); err != nil {
		t.Fatal(err)
	}
	if got, ok := app2.Issued.Held(c.Nonce); !ok || got.Host != "github.com" || got.RepoID != "42" {
		t.Fatalf("the other copy holds %+v %v, want the filled-in ID", got, ok)
	}
}

// Before the database is open, the Setup checker's saved results answer
// "not open" (it then shows its own rows), never "nothing saved".
func TestSetupSavedBeforeTheDatabaseOpens(t *testing.T) {
	s := setupSaved{db: func() *store.DB { return nil }}
	ctx := context.Background()
	if err := s.SaveSetup(ctx, setupcheck.Result{Repo: "acme/app"}); !errors.Is(err, errDatabaseNotOpen) {
		t.Fatalf("save: %v", err)
	}
	if _, _, err := s.LoadSetup(ctx, "acme/app"); !errors.Is(err, errDatabaseNotOpen) {
		t.Fatalf("load: %v", err)
	}
	if _, err := s.LoadSetups(ctx, []string{"acme/app"}); !errors.Is(err, errDatabaseNotOpen) {
		t.Fatalf("load several: %v", err)
	}
	if err := s.KeepSetup(ctx, nil); !errors.Is(err, errDatabaseNotOpen) {
		t.Fatalf("keep: %v", err)
	}
}

// The server refuses to start on a worker image that isn't an image name,
// and starts without one or with a good one. It checks the value the
// server read (one read, #1419), not the variable again.
func TestCheckWorkerImage(t *testing.T) {
	t.Setenv("MERGEPACE_WORKER_IMAGE", "ghcr.io/acme/mergepace-worker:1.2")
	for _, ok := range []string{"", "ghcr.io/acme/mergepace-worker:1.2"} {
		if err := checkWorkerImage(&web.Server{WorkerImage: ok}); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	err := checkWorkerImage(&web.Server{WorkerImage: "worker;id"})
	if err == nil || !strings.Contains(err.Error(), "MERGEPACE_WORKER_IMAGE") {
		t.Errorf("a bad image should stop the server, got %v", err)
	}
}

// MERGEPACE_SHUTDOWN_SAVE raises the last save's time at shutdown; unset,
// it stays 2 s, and a value it can't use keeps a safe time with a warning
// (#1392).
func TestShutdownSaveWait(t *testing.T) {
	for _, c := range []struct {
		v    string
		want time.Duration
		warn bool
	}{
		{"", 2 * time.Second, false},
		{"  ", 2 * time.Second, false},
		{"20s", 20 * time.Second, false},
		{" 1m30s ", 90 * time.Second, false},
		{"20", 20 * time.Second, false},
		{"2s", 2 * time.Second, false},
		{"500ms", 2 * time.Second, true},
		{"0", 2 * time.Second, true},
		{"-5s", 2 * time.Second, true},
		{"soon", 2 * time.Second, true},
		{"2h", 5 * time.Minute, true},
	} {
		got, warn := shutdownSaveWait(c.v)
		if got != c.want || (warn != "") != c.warn {
			t.Errorf("%q: %v %q, want %v (warning %v)", c.v, got, warn, c.want, c.warn)
		}
		if warn != "" && !strings.Contains(warn, "MERGEPACE_SHUTDOWN_SAVE") {
			t.Errorf("%q: warning doesn't name the setting: %q", c.v, warn)
		}
	}
}

// replayHost is a code host with one repository for web.ReadFound.
type replayHost struct{ files map[string]string }

func (replayHost) GetRepo(context.Context, string, string) (github.Repo, error) {
	return github.Repo{FullName: "acme/app", DefaultBranch: "main"}, nil
}

func (replayHost) BranchHead(context.Context, string, string, string) (string, error) {
	return "c1", nil
}

func (h replayHost) TreePaths(context.Context, string, string, string) ([]string, bool, error) {
	paths := []string{"ledger/books.go", "api/gen/client.go"}
	for p := range h.files {
		paths = append(paths, p)
	}
	return paths, true, nil
}

func (replayHost) ListLabels(context.Context, string, string) ([]string, error) { return nil, nil }

func (h replayHost) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	b, ok := h.files[path]
	return []byte(b), ok, nil
}

// #1418 item 8: the replay joins the found entries as the server does,
// reading CODEOWNERS where GitHub does; with no host answer it adds none.
func TestReplayConfigJoinsFound(t *testing.T) {
	host := replayHost{files: map[string]string{
		".github/CODEOWNERS": "/ledger/ @acme/money\n",
		".gitattributes":     "api/gen/** linguist-generated\n",
	}}
	cfg := settings.JoinFound(config.Default(), web.ReadFound(context.Background(), host, "acme/app"), nil)
	if !slices.Contains(cfg.Merge.RiskyPaths(), "ledger/**") {
		t.Errorf("risky %v", cfg.Merge.RiskyPaths())
	}
	if !slices.ContainsFunc(cfg.Generated, func(p string) bool { return strings.HasPrefix(p, "api/gen") }) {
		t.Errorf("generated %v", cfg.Generated)
	}
	if base := config.Default(); slices.Contains(base.Merge.RiskyPaths(), "ledger/**") {
		t.Error("the settings it was given changed")
	}
}

// #1621: the usual true and false spellings work, and anything else stops
// the server with what to set.
func TestHostedFromEnv(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"": false, " ": false, "1": true, "true": true, "TRUE": true, "0": false, "false": false} {
		got, err := hostedFromEnv(v)
		if err != nil || got != want {
			t.Errorf("hostedFromEnv(%q) = %v, %v; want %v", v, got, err, want)
		}
	}
	_, err := hostedFromEnv("maybe")
	if err == nil || !strings.Contains(err.Error(), `MERGEPACE_HOSTED="maybe"`) || !strings.Contains(err.Error(), "set it to true") {
		t.Errorf("hostedFromEnv(maybe) = %v, want an error that says what to set", err)
	}
}

// MERGEPACE_BACKGROUND is read once at start: empty is always, an unknown
// value stops the start naming both choices, and requests needs a
// database (#4899).
func TestBackgroundFromEnv(t *testing.T) {
	t.Parallel()
	env := func(bg, db string) func(string) string {
		return func(k string) string {
			return map[string]string{"MERGEPACE_BACKGROUND": bg, "DATABASE_URL": db}[k]
		}
	}
	for _, c := range []struct {
		bg, db string
		want   duework.Mode
	}{
		{"", "", duework.Always},
		{"always", "", duework.Always},
		{" Requests ", "postgres://db/mergepace", duework.Requests},
	} {
		got, err := backgroundFromEnv(env(c.bg, c.db))
		if err != nil || got != c.want {
			t.Errorf("%q with database %q: %q, %v; want %q", c.bg, c.db, got, err, c.want)
		}
	}
	for _, c := range []struct{ bg, db, want string }{
		{"sometimes", "postgres://db/mergepace", `MERGEPACE_BACKGROUND is "sometimes": use always or requests`},
		{"requests", "", "set DATABASE_URL"},
		{"requests", " ", "set DATABASE_URL"},
	} {
		if _, err := backgroundFromEnv(env(c.bg, c.db)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q with database %q: %v; want an error saying %q", c.bg, c.db, err, c.want)
		}
	}
}

// Requests mode without a tick secret logs what to set; nothing else does.
func TestTickWarning(t *testing.T) {
	t.Parallel()
	if msg := tickWarning(duework.Requests, ""); !strings.Contains(msg, "Set MERGEPACE_TICK_SECRET") || !strings.Contains(msg, "/internal/tick") {
		t.Errorf("requests mode without a secret: %q, want what to set", msg)
	}
	for _, c := range []struct {
		mode   duework.Mode
		secret string
	}{{duework.Requests, "s"}, {duework.Always, ""}, {duework.Always, "s"}} {
		if msg := tickWarning(c.mode, c.secret); msg != "" {
			t.Errorf("%q with secret %q: warned %q", c.mode, c.secret, msg)
		}
	}
}

// Each server copy gets its own due-work holder name.
func TestDueHolder(t *testing.T) {
	t.Parallel()
	a, b := dueHolder(), dueHolder()
	if a == "" || a == b {
		t.Errorf("holders %q and %q aren't different", a, b)
	}
}

// #1697: access keys on without a database log one plain warning: every
// key stops working when the server restarts.
func TestWarnKeysWithoutDatabase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		keysOn bool
		url    string
		want   int
	}{
		{"keys on, no database", true, "", 1},
		{"keys on, database", true, "postgres://db/mergepace", 0},
		{"keys off, no database", false, "", 0},
	} {
		var buf bytes.Buffer
		warnKeysWithoutDatabase(slog.New(slog.NewTextHandler(&buf, nil)), tc.keysOn, tc.url)
		if got := strings.Count(buf.String(), "level=WARN"); got != tc.want {
			t.Errorf("%s: %d warnings, want %d: %s", tc.name, got, tc.want, buf.String())
		}
		if tc.want == 1 && !strings.Contains(buf.String(), "every key stops working when the server restarts. Set DATABASE_URL to keep them.") {
			t.Errorf("%s: warning doesn't say what happens and what to do: %s", tc.name, buf.String())
		}
	}
}

func TestCheckWebhookSecret(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, secret string
		ok           bool
	}{
		{"unset: webhooks off", "", true},
		{"31 characters", strings.Repeat("ab", 15) + "c", false},
		{"one character repeated", strings.Repeat("x", 32), false},
		{"one character repeated, long", strings.Repeat("é", 64), false},
		{"64 hex characters", "3f9a1c07d2b85f364e9a1c07d2b85f363f9a1c07d2b85f364e9a1c07d2b85f36", true},
		{"32 characters of text", "correct horse battery staple ok!", true},
	} {
		err := checkWebhookSecret(tc.secret)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok %v", tc.name, err, tc.ok)
			continue
		}
		if err == nil {
			continue
		}
		msg := err.Error()
		want := "MERGEPACE_WEBHOOK_SECRET must be at least 32 characters; make one with: openssl rand -hex 32, and set the same value as the webhook secret in the GitHub App's settings"
		if msg != want {
			t.Errorf("%s: error = %q, want %q", tc.name, msg, want)
		}
		if strings.Contains(msg, tc.secret) {
			t.Errorf("%s: error contains the secret", tc.name)
		}
		// The fixed text names the minimum (32) itself; any other length
		// would come from the secret.
		for _, n := range []int{len(tc.secret), len([]rune(tc.secret))} {
			if n != minWebhookSecret && strings.Contains(msg, strconv.Itoa(n)) {
				t.Errorf("%s: error contains the secret's length %d", tc.name, n)
			}
		}
	}
}

// MERGEPACE_WEBHOOK_SECRET_OLD has the same length check as the current
// secret, and is refused without a current one; each refusal says what to
// do and never contains a secret.
func TestCheckOldWebhookSecret(t *testing.T) {
	t.Parallel()
	current := "3f9a1c07d2b85f364e9a1c07d2b85f363f9a1c07d2b85f364e9a1c07d2b85f36"
	old := "9b1d4e7a0c3f62855b1d4e7a0c3f62859b1d4e7a0c3f62855b1d4e7a0c3f6285"
	for _, tc := range []struct {
		name, current, old string
		want               string // "" when ok
	}{
		{"no rotation", current, "", ""},
		{"no rotation, webhooks off", "", "", ""},
		{"rotation", current, old, ""},
		{"too short", current, strings.Repeat("ab", 15) + "c", "MERGEPACE_WEBHOOK_SECRET_OLD must be at least 32 characters: set it to the webhook secret the GitHub App used before, or remove it once the App's settings have the new one"},
		{"one character repeated", current, strings.Repeat("x", 40), "MERGEPACE_WEBHOOK_SECRET_OLD must be at least 32 characters: set it to the webhook secret the GitHub App used before, or remove it once the App's settings have the new one"},
		{"old without current", "", old, "MERGEPACE_WEBHOOK_SECRET_OLD is set but MERGEPACE_WEBHOOK_SECRET isn't: set MERGEPACE_WEBHOOK_SECRET to the new webhook secret, or remove MERGEPACE_WEBHOOK_SECRET_OLD"},
	} {
		err := checkOldWebhookSecret(tc.current, tc.old)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: err = %v, want ok", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: ok, want %q", tc.name, tc.want)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("%s: error = %q, want %q", tc.name, err.Error(), tc.want)
		}
		if strings.Contains(err.Error(), tc.old) || (tc.current != "" && strings.Contains(err.Error(), tc.current)) {
			t.Errorf("%s: error contains a secret", tc.name)
		}
	}
}

// serve listens on --addr, else ADDR, else :PORT, else this computer only;
// its help shows that one default, not a second one from the flag.
func TestListenAddr(t *testing.T) {
	t.Parallel()
	cases := []struct{ flag, addrEnv, port, want string }{
		{"", "", "", "127.0.0.1:8080"},
		{"", "", "9000", ":9000"},
		{"", "0.0.0.0:7000", "9000", "0.0.0.0:7000"},
		{"127.0.0.1:8080", "", "9000", "127.0.0.1:8080"}, // said on purpose: kept
		{":8443", "0.0.0.0:7000", "9000", ":8443"},
	}
	for _, c := range cases {
		if got := listenAddr(c.flag, c.addrEnv, c.port); got != c.want {
			t.Errorf("listenAddr(%q, %q, %q) = %q, want %q", c.flag, c.addrEnv, c.port, got, c.want)
		}
	}
	src := readSource(t, "main.go")
	if !strings.Contains(src, `fs.String("addr", "", `) {
		t.Error(`serve's --addr should have no flag default ("" ), so its help shows one default`)
	}
	if !strings.Contains(src, `fs.String("state", "", `) {
		t.Error(`serve's --state should have no flag default (""), so its help shows one default`)
	}
}

// --state "" given on purpose means no state file; left out, it's MERGEPACE_STATE.
func TestStateFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		given     bool
		flag, env string
		want      string
	}{
		{false, "", "/var/m.json", "/var/m.json"},
		{true, "", "/var/m.json", ""},
		{true, "/tmp/s.json", "/var/m.json", "/tmp/s.json"},
		{false, "", "", ""},
	}
	for _, c := range cases {
		if got := stateFile(c.given, c.flag, c.env); got != c.want {
			t.Errorf("stateFile(%v, %q, %q) = %q, want %q", c.given, c.flag, c.env, got, c.want)
		}
	}
	if !strings.Contains(readSource(t, "main.go"), `f.Name == "state"`) {
		t.Error("runServe should check whether --state was given (fs.Visit)")
	}
}

// The help's role lists name every role, planner included.
func TestUsageNamesThePlanner(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"mergepace login [--server URL] [--role builder|reviewer|both|planner]",
		"mergepace logout [--role builder|reviewer|planner]",
		"<name>-builder, <name>-reviewer and <name>-planner",
	} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage is missing %q", want)
		}
	}
	if strings.Count(usage, "--addr") != 2 || !strings.Contains(usage, "serve's --addr defaults to ADDR (or PORT)") {
		t.Error("usage should give serve's --addr default once")
	}
}

// The code host adapter answers one way for a repository that isn't there,
// one the token can't read and a refused token: replay's error still says
// what to check, token included.
func TestReplayErrorNotFound(t *testing.T) {
	t.Parallel()
	err := replayError("acme/app", true, codehost.ErrNotFound)
	if err == nil || !strings.Contains(err.Error(), "Can't read acme/app") || !strings.Contains(err.Error(), "GITHUB_TOKEN") {
		t.Fatalf("replayError = %v", err)
	}
}
