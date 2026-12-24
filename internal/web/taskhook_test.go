package web

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/integration/secret"
	signature "github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// fakeTaskHooks keeps task webhook secrets sealed in memory, as the
// database does.
type fakeTaskHooks struct {
	mu     sync.Mutex
	sealed map[string][]byte
	seen   map[string]time.Time
	fail   error // every call fails with it, when set
	// forgetFail is ForgetTaskHookRequest's answer, when set.
	forgetFail error
}

func newFakeTaskHooks() *fakeTaskHooks {
	return &fakeTaskHooks{sealed: map[string][]byte{}, seen: map[string]time.Time{}}
}

func (f *fakeTaskHooks) MakeTaskHookSecret(_ context.Context, repo string, s *secret.Sealer, _ time.Time) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.sealed[strings.ToLower(repo)]; ok {
		return "", false, nil
	}
	plain := strings.Repeat(strconv.Itoa(len(f.sealed)+1), 64)
	f.sealed[strings.ToLower(repo)] = s.Seal(store.TaskHookSealID(repo), plain)
	return plain, true, nil
}

func (f *fakeTaskHooks) RotateTaskHookSecret(_ context.Context, repo string, s *secret.Sealer, now time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	plain := strconv.FormatInt(now.UnixNano(), 16) + strings.Repeat("f", 48)
	f.sealed[strings.ToLower(repo)] = s.Seal(store.TaskHookSealID(repo), plain)
	return plain, nil
}

func (f *fakeTaskHooks) OpenTaskHookSecret(_ context.Context, repo string, s *secret.Sealer) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return "", false, f.fail
	}
	sealed, ok := f.sealed[strings.ToLower(repo)]
	if !ok {
		return "", false, nil
	}
	plain, err := s.Open(store.TaskHookSealID(repo), sealed)
	return plain, true, err
}

func (f *fakeTaskHooks) FirstTaskHookRequest(_ context.Context, repo, sig string, at, expired time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return false, f.fail
	}
	for k, t := range f.seen {
		if !t.After(expired) {
			delete(f.seen, k)
		}
	}
	k := strings.ToLower(repo) + " " + strings.ToLower(sig)
	if _, ok := f.seen[k]; ok {
		return false, nil
	}
	f.seen[k] = at
	return true, nil
}

func (f *fakeTaskHooks) ForgetTaskHookRequest(_ context.Context, repo, sig string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.forgetFail != nil {
		return f.forgetFail
	}
	delete(f.seen, strings.ToLower(repo)+" "+strings.ToLower(sig))
	return nil
}

// taskHookTest is a server with Mergepace's own list, the task webhook
// turned on for every repository, a sealing key and a clock the test
// moves, with acme/app's secret and its webhook's address.
type taskHookTest struct {
	app    *Server
	tasks  *fakeOwnTasks
	hooks  *fakeTaskHooks
	url    string
	secret string
	mu     sync.Mutex
	now    time.Time
}

func taskHookServer(t *testing.T) *taskHookTest {
	t.Helper()
	app, f, u, _ := ownTasksAPI(t)
	h := &taskHookTest{app: app, tasks: f, hooks: newFakeTaskHooks(), url: strings.TrimSuffix(u, "/api/v1/tasks") + "/api/v1/tasks/hook/acme/app",
		now: time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.TaskHooks = h.hooks
	app.Now = h.clock
	app.Router.Config.Tasks.Sources = []string{"github", "builtin", "hook"}
	plain, made, err := h.hooks.MakeTaskHookSecret(context.Background(), "acme/app", sealer, h.now)
	if err != nil || !made {
		t.Fatal(made, err)
	}
	h.secret = plain
	return h
}

func (h *taskHookTest) clock() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.now
}

// send posts body to url with the headers sig and ts; an empty one is
// left out.
func (h *taskHookTest) send(t *testing.T, url, body, sig, ts string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if sig != "" {
		req.Header.Set("X-Mergepace-Signature", sig)
	}
	if ts != "" {
		req.Header.Set("X-Mergepace-Timestamp", ts)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// signed posts body signed with key at at.
// refuses sends each body, signed and a second after the one before, and
// fails the test for each one not refused as a bad request.
func (h *taskHookTest) refuses(t *testing.T, bodies map[string]string) {
	t.Helper()
	for name, body := range bodies {
		h.mu.Lock()
		h.now = h.now.Add(time.Second)
		h.mu.Unlock()
		if code, out := h.signed(t, h.secret, body, h.clock()); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
}

func (h *taskHookTest) signed(t *testing.T, key, body string, at time.Time) (int, string) {
	t.Helper()
	sig, ts := signature.SignAt([]byte(key), []byte(body), at)
	return h.send(t, h.url, body, sig, ts)
}

// A signed task is added to the repository's list, recorded as made by
// "webhook"; sent again with its ref it is updated; {"remove": ref}
// removes it.
func TestTaskHookAddsAndRemoves(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	code, body := h.signed(t, h.secret, `{"ref":"LIN-482","title":"Fix the login page","paths":["web/**"],"done_when":"Login works","priority":2}`, h.now)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	got := taskAnswer(t, body)
	if got.Status != "added" || got.Ref != "LIN-482" || got.Title != "Fix the login page" || got.Priority != 2 || got.Note != "" {
		t.Fatalf("add answered %+v", got)
	}
	if ev := taskEvents(h.app); len(ev) != 1 || ev[0].Kind != "task_added" || ev[0].Agent != "webhook" || ev[0].Repo != "acme/app" || ev[0].Task != "LIN-482" {
		t.Fatalf("events: %+v", ev)
	}
	code, body = h.signed(t, h.secret, `{"repo":"acme/app","ref":"LIN-482","title":"Fix the login page now"}`, h.now.Add(time.Second))
	if code != http.StatusOK || taskAnswer(t, body).Status != "updated" {
		t.Fatalf("update: %d %s", code, body)
	}
	code, body = h.signed(t, h.secret, `{"remove":"LIN-482"}`, h.now.Add(2*time.Second))
	if code != http.StatusOK || taskAnswer(t, body).Status != "removed" {
		t.Fatalf("remove: %d %s", code, body)
	}
	if ev := taskEvents(h.app); len(ev) != 3 || ev[2].Kind != "task_removed" || ev[2].Agent != "webhook" {
		t.Fatalf("events: %+v", ev)
	}
	if len(h.tasks.tasks) != 0 {
		t.Fatalf("left: %+v", h.tasks.tasks)
	}
	// Removing it again: no such task.
	if code, body := h.signed(t, h.secret, `{"remove":"LIN-482"}`, h.now.Add(3*time.Second)); code != http.StatusNotFound {
		t.Fatalf("remove again: %d %s", code, body)
	}
}

// A task goes through the same checks as the API's: a path that isn't
// valid is refused, not dropped, and nothing is added.
func TestTaskHookSameChecksAsTheAPI(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	h.refuses(t, map[string]string{
		"bad path":      `{"title":"x","paths":["../etc/passwd"]}`,
		"github ref":    `{"ref":"#12","title":"x"}`,
		"no title":      `{"ref":"LIN-1"}`,
		"unknown field": `{"title":"x","agent":"me"}`,
		"other repo":    `{"repo":"acme/other","title":"x"}`,
		"remove more":   `{"remove":"LIN-1","title":"x"}`,
		"remove empty":  `{"remove":" "}`,
		"not json":      `title=x`,
		"two values":    `{"title":"x"}{"title":"y"}`,
	})
	if len(h.tasks.tasks) != 0 {
		t.Fatalf("added: %+v", h.tasks.tasks)
	}
}

// Every request that doesn't carry a good, fresh signature of its exact
// body is refused before anything changes.
func TestTaskHookRefusesBadSignatures(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	body := `{"title":"Fix the login page"}`
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)
	wrongSig, _ := signature.SignAt([]byte("another secret"), []byte(body), h.now)
	staleSig, staleTS := signature.SignAt([]byte(h.secret), []byte(body), h.now.Add(-taskHookWindow-time.Second))
	futureSig, futureTS := signature.SignAt([]byte(h.secret), []byte(body), h.now.Add(taskHookWindow+time.Second))
	for name, c := range map[string]struct{ body, sig, ts string }{
		"wrong secret":       {body, wrongSig, ts},
		"no signature":       {body, "", ts},
		"no timestamp":       {body, sig, ""},
		"no headers":         {body, "", ""},
		"plain signature":    {body, signature.Sign([]byte(h.secret), []byte(body)), ts},
		"stale":              {body, staleSig, staleTS},
		"future":             {body, futureSig, futureTS},
		"timestamp changed":  {body, sig, strconv.FormatInt(h.now.Unix()+1, 10)},
		"body changed":       {`{"title":"Fix the login page!"}`, sig, ts},
		"signature not hex":  {body, "sha256=" + strings.Repeat("z", 64), ts},
		"timestamp not time": {body, sig, "soon"},
	} {
		if code, out := h.send(t, h.url, c.body, c.sig, c.ts); code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, code, out)
		}
	}
	if len(h.tasks.tasks) != 0 || len(taskEvents(h.app)) != 0 {
		t.Fatalf("something changed: %+v", h.tasks.tasks)
	}
	// The good one still works: the bad ones changed nothing.
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusCreated {
		t.Fatalf("good: %d %s", code, out)
	}
}

// The same signed request sent again within its window does nothing.
func TestTaskHookActsOnARequestOnce(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	body := `{"title":"Fix the login page"}`
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusCreated {
		t.Fatalf("first: %d %s", code, out)
	}
	h.mu.Lock()
	h.now = h.now.Add(time.Minute)
	h.mu.Unlock()
	for _, s := range []string{sig, "sha256=" + strings.ToUpper(strings.TrimPrefix(sig, "sha256="))} {
		if code, out := h.send(t, h.url, body, s, ts); code != http.StatusConflict {
			t.Fatalf("sent again: %d %s", code, out)
		}
	}
	if len(h.tasks.tasks) != 1 {
		t.Fatalf("tasks: %+v", h.tasks.tasks)
	}
}

// A request the list refused for a reason that goes away (its rate limit,
// the database) wasn't acted on: the same signed request sent again is,
// rather than answered 409. One refused for good (a ref that isn't there)
// stays acted on.
func TestTaskHookRetryAfterARefusalThatGoesAway(t *testing.T) {
	t.Parallel()
	setErr := func(h *taskHookTest, err error) {
		h.tasks.mu.Lock()
		h.tasks.err = err
		h.tasks.mu.Unlock()
	}
	for name, c := range map[string]struct {
		err  error
		code int
	}{
		"rate limit": {store.ErrOwnTaskRate, http.StatusTooManyRequests},
		"database":   {context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		h := taskHookServer(t)
		for _, body := range []string{`{"ref":"LIN-482","title":"Fix the login page"}`, `{"remove":"LIN-482"}`} {
			sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.clock())
			setErr(h, c.err)
			if code, out := h.send(t, h.url, body, sig, ts); code != c.code {
				t.Fatalf("%s, %s refused: %d %s", name, body, code, out)
			}
			setErr(h, nil)
			h.mu.Lock()
			h.now = h.now.Add(time.Minute)
			h.mu.Unlock()
			code, out := h.send(t, h.url, body, sig, ts)
			if code != http.StatusCreated && code != http.StatusOK {
				t.Fatalf("%s, %s sent again: %d %s", name, body, code, out)
			}
			if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusConflict {
				t.Fatalf("%s, %s sent a third time: %d %s", name, body, code, out)
			}
		}
		if len(h.tasks.tasks) != 0 {
			t.Fatalf("%s: left %+v", name, h.tasks.tasks)
		}
	}

	h := taskHookServer(t)
	body := `{"remove":"LIN-1"}`
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusNotFound {
		t.Fatalf("no such task: %d %s", code, out)
	}
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusConflict {
		t.Fatalf("refused for good, sent again: %d %s", code, out)
	}

	// The signature can't be forgotten: still acted on, so the answer
	// says to sign again, not to send the same request.
	body = `{"title":"Fix the login page"}`
	sig, ts = signature.SignAt([]byte(h.secret), []byte(body), h.now)
	setErr(h, store.ErrOwnTaskRate)
	h.hooks.mu.Lock()
	h.hooks.forgetFail = context.DeadlineExceeded
	h.hooks.mu.Unlock()
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusServiceUnavailable || !strings.Contains(out, "sign the request again") {
		t.Fatalf("can't forget: %d %s", code, out)
	}
	setErr(h, nil)
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusConflict {
		t.Fatalf("can't forget, sent again: %d %s", code, out)
	}
}

// Rotating the secret stops the old one at once.
func TestTaskHookRotate(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	rotated, err := h.hooks.RotateTaskHookSecret(context.Background(), "acme/app", h.app.Launch.Sealer, h.now)
	if err != nil {
		t.Fatal(err)
	}
	if code, out := h.signed(t, h.secret, `{"title":"old"}`, h.now); code != http.StatusUnauthorized {
		t.Fatalf("old secret: %d %s", code, out)
	}
	if code, out := h.signed(t, rotated, `{"title":"new"}`, h.now); code != http.StatusCreated {
		t.Fatalf("new secret: %d %s", code, out)
	}
}

// While the repository's Sources hasn't "hook", or it has no secret, or
// its settings can't be read, the address answers as one that doesn't
// exist, saying nothing about the repository.
func TestTaskHookOffIsNotFound(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	body := `{"title":"x"}`
	code, missing := h.send(t, strings.TrimSuffix(h.url, "/api/v1/tasks/hook/acme/app")+"/api/v1/nothing-here", body, "", "")
	if code != http.StatusNotFound {
		t.Fatalf("an address that doesn't exist: %d", code)
	}
	// No secret made for this one.
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)
	if code, out := h.send(t, strings.Replace(h.url, "acme/app", "acme/other", 1), body, sig, ts); code != http.StatusNotFound || out != missing {
		t.Fatalf("no secret: %d %s", code, out)
	}
	if code, out := h.send(t, strings.Replace(h.url, "acme/app", "acme/bad%20name", 1), body, sig, ts); code != http.StatusNotFound || out != missing {
		t.Fatalf("not a repository: %d %s", code, out)
	}
	h.app.Router.Config.Tasks.Sources = []string{"github", "builtin"}
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusNotFound || out != missing {
		t.Fatalf("hook off: %d %s", code, out)
	}
	if len(h.tasks.tasks) != 0 {
		t.Fatalf("added: %+v", h.tasks.tasks)
	}
}

// Without a sealing key, or a database, the address says what to set
// (503) and lets nothing in; a secret sealed under another key isn't
// opened.
func TestTaskHookServerNotReady(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	body := `{"title":"x"}`
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)

	other, err := secret.NewSealer("f1e2d3c4b5a69788f1e2d3c4b5a69788f1e2d3c4b5a69788f1e2d3c4b5a69780")
	if err != nil {
		t.Fatal(err)
	}
	keep := h.app.Launch.Sealer
	h.app.Launch.Sealer = other
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusServiceUnavailable || !strings.Contains(out, "Make a new secret") {
		t.Fatalf("another key: %d %s", code, out)
	}
	h.app.Launch.Sealer = nil
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusServiceUnavailable || !strings.Contains(out, "MERGEPACE_TOKEN_KEY") {
		t.Fatalf("no key: %d %s", code, out)
	}
	h.app.Launch.Sealer = keep
	h.hooks.fail = context.DeadlineExceeded
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusServiceUnavailable {
		t.Fatalf("database down: %d %s", code, out)
	}
	h.hooks.fail = nil
	h.app.TaskHooks = nil
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusServiceUnavailable || !strings.Contains(out, "DATABASE_URL") {
		t.Fatalf("no database: %d %s", code, out)
	}
	if len(h.tasks.tasks) != 0 {
		t.Fatalf("added: %+v", h.tasks.tasks)
	}
}

// An address that keeps sending bad signatures is refused for a while,
// before its body is read.
func TestTaskHookBadSendersAreSlowedDown(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	body := `{"title":"x"}`
	wrong, ts := signature.SignAt([]byte("guess"), []byte(body), h.now)
	last := 0
	for range rateFails + 2 {
		last, _ = h.send(t, h.url, body, wrong, ts)
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("after %d bad signatures: %d", rateFails+2, last)
	}
	sig, ts := signature.SignAt([]byte(h.secret), []byte(body), h.now)
	code, out := h.send(t, h.url, body, sig, ts)
	var e map[string]string
	_ = json.Unmarshal([]byte(out), &e)
	if code != http.StatusTooManyRequests || !strings.Contains(e["error"], "bad signature") {
		t.Fatalf("blocked address: %d %s", code, out)
	}
}

var _ TaskHookStore = (*fakeTaskHooks)(nil)

// With organization keys on, the task webhook's secret is sealed with the
// repository's organization's key, made and rotated alike, and the
// webhook accepts a request signed with it. Once that key is deleted (its
// organization's data deleted) the secret is gone: the webhook answers as
// for a repository with none, saying nothing of the key.
func TestTaskHookOrgKey(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	ctx := context.Background()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	hosted, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	hosted.UseOrgKeys(db, true)
	h.app.Launch.Sealer, h.app.TaskHooks = hosted, db
	onOrgKey := func(what string) {
		t.Helper()
		var sealed []byte
		if err := conn.QueryRow(ctx, `SELECT secret FROM task_hook_secrets WHERE id = 'acme/app'`).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		id, _, found, err := db.OrgKey(ctx, "acme")
		if err != nil || !found {
			t.Fatalf("%s: acme has no key: %v", what, err)
		}
		if len(sealed) < 1+secret.KeyIDSize || sealed[0] != 2 || hex.EncodeToString(sealed[1:1+secret.KeyIDSize]) != id {
			t.Fatalf("%s: not sealed with acme's key", what)
		}
	}
	plain, made, err := db.MakeTaskHookSecret(ctx, "Acme/App", hosted, h.now)
	if err != nil || !made {
		t.Fatal(made, err)
	}
	onOrgKey("made")
	if code, out := h.signed(t, plain, `{"title":"made"}`, h.now); code != http.StatusCreated {
		t.Fatalf("made secret: %d %s", code, out)
	}
	rotated, err := db.RotateTaskHookSecret(ctx, "acme/app", hosted, h.now)
	if err != nil {
		t.Fatal(err)
	}
	onOrgKey("rotated")
	if code, out := h.signed(t, rotated, `{"title":"rotated"}`, h.now); code != http.StatusCreated {
		t.Fatalf("rotated secret: %d %s", code, out)
	}
	noneCode, none := h.send(t, strings.TrimSuffix(h.url, "/acme/app")+"/acme/none", `{"title":"x"}`, "sha256="+strings.Repeat("0", 64), strconv.FormatInt(h.now.Unix(), 10))
	if noneCode != http.StatusNotFound {
		t.Fatalf("a repository with no secret: %d %s", noneCode, none)
	}
	if _, err := conn.Exec(ctx, `DELETE FROM org_keys WHERE org = 'acme'`); err != nil {
		t.Fatal(err)
	}
	// The sealer still has the key in memory: it doesn't count.
	code, out := h.signed(t, rotated, `{"title":"after"}`, h.now)
	if code != http.StatusNotFound || out != none {
		t.Fatalf("after the key was deleted: %d %s; want %s", code, out, none)
	}
	if strings.Contains(out, rotated) || strings.Contains(strings.ToLower(out), "key") {
		t.Fatalf("the answer tells of the secret or its key: %s", out)
	}
}

// After the repository is renamed or moved to another owner, its secret
// (sealed for the old name) lets nothing in at either address: the old
// one answers as for a repository with none, the new one says to make a
// new secret. A new secret then works at the new address, and a bad
// signature there still answers 401.
func TestTaskHookAfterRename(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	ctx := context.Background()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	hosted, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	hosted.UseOrgKeys(db, true)
	h.app.Launch.Sealer, h.app.TaskHooks = hosted, db
	st := settings.Settings{Repo: "acme/app", Host: "github.com", RepoID: "42", Label: "ready", MinAgents: 1, MaxAgents: 3, TargetMergeHours: 1, ClaimMinutes: 30, UpdatedAt: h.now}
	if err := db.SaveSettings(ctx, []settings.Settings{st}); err != nil {
		t.Fatal(err)
	}
	old, made, err := db.MakeTaskHookSecret(ctx, "acme/app", hosted, h.now)
	if err != nil || !made {
		t.Fatal(made, err)
	}
	if code, out := h.signed(t, old, `{"title":"before"}`, h.now); code != http.StatusCreated {
		t.Fatalf("before the move: %d %s", code, out)
	}
	if _, err := db.RenameRepo(ctx, "github.com", "42", "NewOrg/App"); err != nil {
		t.Fatal(err)
	}
	added := len(h.tasks.tasks)
	newURL := strings.Replace(h.url, "/acme/app", "/NewOrg/App", 1)
	body := `{"title":"after"}`
	sig, ts := signature.SignAt([]byte(old), []byte(body), h.now)
	code, out := h.send(t, newURL, body, sig, ts)
	if code != http.StatusServiceUnavailable || !strings.Contains(out, "renamed or moved") || !strings.Contains(out, "Make a new secret") {
		t.Fatalf("new address, old secret: %d %s; want 503 saying to make a new secret", code, out)
	}
	if strings.Contains(out, old) {
		t.Fatal("the answer shows the secret")
	}
	_, none := h.send(t, strings.Replace(h.url, "/acme/app", "/acme/none", 1), body, sig, ts)
	if code, out := h.send(t, h.url, body, sig, ts); code != http.StatusNotFound || out != none {
		t.Fatalf("old address: %d %s; want %s", code, out, none)
	}
	if len(h.tasks.tasks) != added {
		t.Fatalf("a task was added with the old secret: %+v", h.tasks.tasks)
	}
	fresh, made, err := db.MakeTaskHookSecret(ctx, "neworg/app", hosted, h.now)
	if err != nil || !made {
		t.Fatalf("make a new secret: made %v, %v", made, err)
	}
	wrong, ts := signature.SignAt([]byte(old), []byte(body), h.now.Add(time.Second))
	if code, out := h.send(t, newURL, body, wrong, ts); code != http.StatusUnauthorized {
		t.Fatalf("new address, old secret, after a new one was made: %d %s", code, out)
	}
	sig, ts = signature.SignAt([]byte(fresh), []byte(body), h.now)
	if code, out := h.send(t, newURL, body, sig, ts); code != http.StatusCreated {
		t.Fatalf("new address, new secret: %d %s", code, out)
	}
}

// The webhook takes the fields of the one task format too, checked as the
// API checks them (#624).
func TestTaskHookEveryField(t *testing.T) {
	t.Parallel()
	h := taskHookServer(t)
	code, body := h.signed(t, h.secret, `{"ref":"LIN-9","title":"Export","what":"Export it.","after":["LIN-8"],"how_to_check":"go test ./api","not_in_task":"The page.","design":"tasks design"}`, h.now)
	got := taskAnswer(t, body)
	if code != http.StatusCreated || got.What != "Export it." || !slices.Equal(got.After, []string{"LIN-8"}) || got.HowToCheck != "go test ./api" || got.NotInTask != "The page." || got.Design != "tasks design" {
		t.Fatalf("add: %d %s", code, body)
	}
	h.refuses(t, map[string]string{
		"files in what": `{"title":"x","what":"Paths: a.go"}`,
		"remove more":   `{"remove":"LIN-9","what":"x"}`,
	})
	if len(h.tasks.tasks) != 1 {
		t.Fatalf("tasks: %+v", h.tasks.tasks)
	}
}
