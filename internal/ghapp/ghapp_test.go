package ghapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

var testKey = func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}()

// fakeGitHub checks the app JWT and serves installations and tokens.
type fakeGitHub struct {
	t        *testing.T
	minted   atomic.Int32
	lookups  atomic.Int32
	appCalls atomic.Int32
	expires  time.Time
	repoAuth atomic.Value  // last Authorization header on a /repos/.../pulls call
	install  atomic.Int64  // acme/app's installation ID (default 42)
	hung     chan struct{} // receives a value when installation 99's request arrives
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app":
		f.checkJWT(auth)
		f.appCalls.Add(1)
		fmt.Fprint(w, `{"slug":"mergepace-test"}`)
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/installation":
		f.lookups.Add(1)
		f.checkJWT(auth)
		fmt.Fprintf(w, `{"id": %d}`, f.installID())
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/99/access_tokens":
		if f.hung != nil {
			f.hung <- struct{}{} // buffered: never blocks the hang
		}
		<-r.Context().Done() // GitHub hangs on this one
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
		f.checkJWT(auth)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	case r.Method == http.MethodPost && r.URL.Path == fmt.Sprintf("/app/installations/%d/access_tokens", f.installID()):
		f.checkJWT(auth)
		n := f.minted.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_%d", n), "expires_at": f.expires})
	case r.URL.Path == "/repos/acme/app/pulls":
		f.repoAuth.Store(auth)
		fmt.Fprint(w, `[]`)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitHub) installID() int64 {
	if id := f.install.Load(); id != 0 {
		return id
	}
	return 42
}

func (f *fakeGitHub) checkJWT(tok string) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		f.t.Errorf("not a JWT: %q", tok)
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		f.t.Errorf("bad JWT signature: %v", err)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(b, &claims)
	if claims.Iss != "7" || claims.Exp-claims.Iat > 600 || claims.Exp <= claims.Iat {
		f.t.Errorf("bad claims: %+v", claims)
	}
}

func setup(t *testing.T) (*App, *fakeGitHub, *httptest.Server, *time.Time) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	f := &fakeGitHub{t: t, expires: now.Add(time.Hour)}
	srv := githubtest.NewServer(t, f)
	t.Cleanup(srv.Close)
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Now = func() time.Time { return now }
	return a, f, srv, &now
}

func TestRepoTokenIsCachedUntilNearExpiry(t *testing.T) {
	a, f, _, now := setup(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		tok, err := a.RepoToken(ctx, "acme", "app")
		if err != nil || tok != "ghs_1" {
			t.Fatalf("got %q %v", tok, err)
		}
	}
	if f.minted.Load() != 1 || f.lookups.Load() != 1 {
		t.Fatalf("minted %d, looked up %d; want 1 and 1", f.minted.Load(), f.lookups.Load())
	}
	*now = now.Add(56 * time.Minute) // within 5 minutes of expiry
	if tok, _ := a.RepoToken(ctx, "acme", "app"); tok != "ghs_2" {
		t.Fatalf("near expiry got %q, want a new token", tok)
	}
}

func TestColdCacheMintsOnce(t *testing.T) {
	a, f, _, _ := setup(t)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.InstallationToken(context.Background(), 42); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if f.minted.Load() != 1 {
		t.Fatalf("minted %d tokens, want 1", f.minted.Load())
	}
}

func TestNotInstalled(t *testing.T) {
	a, _, _, _ := setup(t)
	if _, err := a.RepoToken(context.Background(), "other", "repo"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("got %v, want ErrNotInstalled", err)
	}
}

func TestForgetDropsCache(t *testing.T) {
	a, f, _, _ := setup(t)
	ctx := context.Background()
	a.RepoToken(ctx, "acme", "app")
	a.Forget(42)
	a.RepoToken(ctx, "acme", "app")
	if f.minted.Load() != 2 || f.lookups.Load() != 2 {
		t.Fatalf("minted %d, looked up %d; want 2 and 2", f.minted.Load(), f.lookups.Load())
	}
}

func TestClientUsesInstallationToken(t *testing.T) {
	a, f, srv, _ := setup(t)
	c := &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: a.RepoToken}
	if _, err := c.OpenPulls(context.Background(), "acme", "app"); err != nil {
		t.Fatal(err)
	}
	if got := f.repoAuth.Load(); got != "ghs_1" {
		t.Fatalf("repo call used %v, want the installation token", got)
	}
}

func TestParseKey(t *testing.T) {
	pkcs1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey)})
	b, _ := x509.MarshalPKCS8PrivateKey(testKey)
	pkcs8 := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: b})
	for _, k := range [][]byte{pkcs1, pkcs8} {
		if _, err := ParseKey(k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ParseKey([]byte("nope")); err == nil {
		t.Fatal("accepted junk")
	}
}

// handlerTransport answers each request by calling h in the caller's
// goroutine, with no network, so the App can run inside a synctest bubble
// (a real connection is never durably blocked, so a bubble's clock could
// not move past it).
type handlerTransport struct{ h http.Handler }

func (ht handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	ht.h.ServeHTTP(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err // the caller gave up while the handler held the answer
	}
	return w.Result(), nil
}

// Runs on the bubble's fake clock (#6553): the deadlines below pass only
// once every goroutine is blocked, so installation 42 meets its own only if
// it never queues behind 99, however busy the runner.
func TestSlowInstallationDoesNotBlockOthers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
		f := &fakeGitHub{t: t, expires: now.Add(time.Hour), hung: make(chan struct{}, 1)}
		a := New(7, testKey, "https://github.invalid")
		a.HTTP = &http.Client{Transport: handlerTransport{f}}
		a.Now = func() time.Time { return now }
		hang, stop := context.WithCancel(context.Background())
		defer stop()
		go a.InstallationToken(hang, 99) // hangs until the test ends
		<-f.hung                         // installation 99 is now stuck at GitHub, holding its mint
		// Installation 42 must not queue behind 99: it gets its token before its deadline.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if _, err := a.InstallationToken(ctx, 42); err != nil {
			t.Fatalf("installation 42 was held up behind 99: %v", err)
		}
		// A second caller for the hanging installation honours its own deadline.
		short, cancel2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel2()
		if _, err := a.InstallationToken(short, 99); err == nil {
			t.Fatal("waiter for the hanging installation got a token; want its deadline error")
		}
	})
}

func TestReinstallHealsWithoutWebhook(t *testing.T) {
	a, f, _, now := setup(t)
	ctx := context.Background()
	if _, err := a.RepoToken(ctx, "acme", "app"); err != nil {
		t.Fatal(err)
	}
	// Uninstalled and reinstalled with a new ID; the cached token expires.
	f.install.Store(43)
	*now = now.Add(56 * time.Minute)
	tok, err := a.RepoToken(ctx, "acme", "app")
	if err != nil || tok == "" {
		t.Fatalf("got %q %v, want a token for the new installation", tok, err)
	}
	if f.lookups.Load() != 2 {
		t.Fatalf("looked up %d times, want 2", f.lookups.Load())
	}
}

func TestParseKeyWithEscapedNewlines(t *testing.T) {
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey)}))
	if _, err := ParseKey([]byte(strings.ReplaceAll(pemText, "\n", `\n`))); err != nil {
		t.Fatal(err)
	}
}

func TestSlugIsReadOnce(t *testing.T) {
	app, gh, _, _ := setup(t)
	for i := 0; i < 3; i++ {
		if got := app.Slug(context.Background()); got != "mergepace-test" {
			t.Fatalf("Slug = %q", got)
		}
	}
	if n := gh.appCalls.Load(); n != 1 {
		t.Errorf("GET /app called %d times, want 1", n)
	}
}

func TestSlugEmptyWhenGitHubFails(t *testing.T) {
	app, _, srv, _ := setup(t)
	srv.Close()
	if got := app.Slug(context.Background()); got != "" {
		t.Errorf("Slug = %q, want empty", got)
	}
}

// A failed read of the slug is not repeated for a minute, then tried again.
func TestSlugFailureIsRemembered(t *testing.T) {
	var calls atomic.Int32
	var down atomic.Bool
	down.Store(true)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if down.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"slug":"mergepace-test"}`)
	}))
	defer srv.Close()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Now = func() time.Time { return now }
	ctx := context.Background()
	if got := a.Slug(ctx); got != "" {
		t.Fatalf("Slug = %q, want empty while GitHub fails", got)
	}
	first := calls.Load()
	if first == 0 {
		t.Fatal("GitHub was not asked")
	}
	now = now.Add(30 * time.Second)
	if got := a.Slug(ctx); got != "" || calls.Load() != first {
		t.Fatalf("Slug = %q after %d calls (was %d): a failure must not be repeated within a minute", got, calls.Load(), first)
	}
	down.Store(false)
	now = now.Add(31 * time.Second)
	if got := a.Slug(ctx); got != "mergepace-test" {
		t.Fatalf("Slug = %q after the minute, want mergepace-test", got)
	}
}

// listServer serves one installation (acme, ID 42) with one repository. When
// limited is set, the repository list answers 403 with no calls left.
type listServer struct {
	jwtCalls, listCalls atomic.Int32
	limited             atomic.Bool
	noLogin             atomic.Bool // the installation's account has no login
}

func (l *listServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/app/installations":
		l.jwtCalls.Add(1)
		if l.noLogin.Load() {
			fmt.Fprint(w, `[{"id":42,"account":{}}]`)
			return
		}
		fmt.Fprint(w, `[{"id":42,"account":{"login":"Acme"}}]`)
	case "/app/installations/42/access_tokens":
		l.jwtCalls.Add(1)
		fmt.Fprintf(w, `{"token":"ghs_1","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	case "/installation/repositories":
		l.listCalls.Add(1)
		if l.limited.Load() {
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "4000")
		w.Header().Set("X-RateLimit-Limit", "5000")
		fmt.Fprint(w, `{"repositories":[{"full_name":"Acme/app"}]}`)
	default:
		http.NotFound(w, r)
	}
}

func usageOf(c *github.Client, name string) map[string]int {
	for _, u := range c.Usage() {
		if u.Installation == name {
			return u.Calls
		}
	}
	return nil
}

// Installed-repository calls count against the installation as caller
// "app"; the App's JWT calls count apart, under "app-jwt".
func TestInstalledReposAreCounted(t *testing.T) {
	l := &listServer{}
	srv := githubtest.NewServer(t, l)
	t.Cleanup(srv.Close)
	now := time.Now()
	c := &github.Client{Now: func() time.Time { return now }}
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Limits = c
	repos, err := a.InstalledRepos(context.Background())
	if err != nil || len(repos) != 1 {
		t.Fatalf("got %v, %v", repos, err)
	}
	if got := usageOf(c, "acme")["app"]; got != 1 {
		t.Errorf("installation acme: app calls = %d, want 1", got)
	}
	if got := usageOf(c, "app-jwt")["app"]; got != 2 { // list installations + mint a token
		t.Errorf("app-jwt: app calls = %d, want 2", got)
	}
}

// A used-up installation limit makes the next installed-repository call
// fail at once, with the same RateLimitError, and no call is sent.
func TestInstalledReposFailFastWhileLimited(t *testing.T) {
	l := &listServer{}
	l.limited.Store(true)
	srv := githubtest.NewServer(t, l)
	t.Cleanup(srv.Close)
	now := time.Now()
	c := &github.Client{Now: func() time.Time { return now }, RepoToken: func(context.Context, string, string) (string, error) { return "x", nil }}
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Limits = c
	_, err := a.listInstalled(context.Background())
	var rl *github.RateLimitError
	if !errors.As(err, &rl) || !rl.Sent {
		t.Fatalf("first call: got %v, want a sent *RateLimitError", err)
	}
	sent := l.listCalls.Load()
	_, err = a.listInstalled(context.Background())
	if !errors.As(err, &rl) || rl.Sent {
		t.Fatalf("second call: got %v, want a *RateLimitError not sent", err)
	}
	if l.listCalls.Load() != sent {
		t.Errorf("a call was sent while the limit was in force")
	}
	if c.Limited("acme", "app") == nil {
		t.Error("the client doesn't see the installation's limit")
	}
}

// An installation whose account has no login is still listed, and its calls
// are counted under its ID, not under an empty name.
func TestInstalledReposWithoutLogin(t *testing.T) {
	l := &listServer{}
	l.noLogin.Store(true)
	srv := githubtest.NewServer(t, l)
	t.Cleanup(srv.Close)
	now := time.Now()
	c := &github.Client{Now: func() time.Time { return now }}
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Limits = c
	repos, err := a.InstalledRepos(context.Background())
	if err != nil || len(repos) != 1 {
		t.Fatalf("got %v, %v", repos, err)
	}
	if got := usageOf(c, "#42")["app"]; got != 1 {
		t.Errorf("installation #42: app calls = %d, want 1 (usage %+v)", got, c.Usage())
	}
	if got := usageOf(c, ""); got != nil {
		t.Errorf("calls counted under an empty installation name: %v", got)
	}
}

// With Limits set, a 404 for a repository's installation still means
// ErrNotInstalled, and is counted.
func TestCountedNotInstalled(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	c := &github.Client{Now: func() time.Time { return now }}
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Limits = c
	if _, err := a.Installation(context.Background(), "acme", "app"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("got %v, want ErrNotInstalled", err)
	}
	if got := usageOf(c, "app-jwt")["app"]; got != 1 {
		t.Errorf("app-jwt: app calls = %d, want 1", got)
	}
}

// An answer over 1 MiB is cut there and fails to decode, counted or not,
// rather than being read in full.
func TestCallBodyCap(t *testing.T) {
	big := `{"slug":"` + strings.Repeat("a", 1<<20) + `"}`
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, big)
	}))
	t.Cleanup(srv.Close)
	for _, counted := range []bool{false, true} {
		a := New(7, testKey, srv.URL)
		a.HTTP = githubtest.HTTP(srv)
		if counted {
			now := time.Now()
			a.Limits = &github.Client{Now: func() time.Time { return now }}
		}
		var out struct {
			Slug string `json:"slug"`
		}
		if _, err := a.call(context.Background(), http.MethodGet, "/app", &out); err == nil {
			t.Errorf("counted=%v: a body over 1 MiB decoded (slug %d bytes)", counted, len(out.Slug))
		}
	}
}

func TestWebBase(t *testing.T) {
	for api, want := range map[string]string{
		"https://api.github.com":          "https://github.com",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com",
		"":                                "",
		"ftp://x":                         "",
	} {
		if got := (&App{BaseURL: api}).WebBase(); got != want {
			t.Errorf("WebBase(%q) = %q, want %q", api, got, want)
		}
	}
}

// failingTransport fails every request without an answer.
type failingTransport struct{ calls atomic.Int32 }

func (f *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.calls.Add(1)
	return nil, errors.New("connection refused")
}

// The App's own calls take a place in flight, and a request that fails
// frees its place: more failed calls than there are places are all sent.
func TestAppCallsFreeTheirPlace(t *testing.T) {
	atOnce := int(github.WriteHoldShare * github.SecondaryAtOnce)
	now := time.Now()
	tr := &failingTransport{}
	a := New(7, testKey, "https://github.invalid")
	a.HTTP = &http.Client{Transport: tr}
	a.Limits = &github.Client{Now: func() time.Time { return now }}
	for i := range atOnce + 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out any
		_, err := a.call(ctx, http.MethodGet, "/app", &out)
		err2 := a.getAs(ctx, "acme", "ghs_1", "/installation/repositories", &out)
		cancel()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err2, context.DeadlineExceeded) {
			t.Fatalf("call %d waited for a place: a failed request kept its own", i+1)
		}
	}
	if got, want := int(tr.calls.Load()), 2*(atOnce+5); got != want {
		t.Fatalf("%d requests sent, want %d", got, want)
	}
}

// The App's calls with an installation token are capped in flight, sharing
// the installation's places: one over the cap waits for a place.
// Runs in a synctest bubble with an in-process fake: synctest.Wait returns
// once every call is either at the fake or waiting for a place, so the count
// at the fake is exact, however busy the runner.
func TestAppCallsCappedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		atOnce := int(github.WriteHoldShare * github.SecondaryAtOnce)
		arrived := make(chan struct{}, atOnce+1)
		unblock := make(chan struct{})
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			arrived <- struct{}{}
			<-unblock
			fmt.Fprint(w, `{"repositories":[]}`)
		})
		now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
		a := New(7, testKey, "https://github.invalid")
		a.HTTP = &http.Client{Transport: handlerTransport{h}}
		a.Limits = &github.Client{Now: func() time.Time { return now },
			RepoToken: func(context.Context, string, string) (string, error) { return "ghs_1", nil }}
		done := make(chan error, atOnce+1)
		for range atOnce + 1 {
			go func() {
				var out any
				done <- a.getAs(context.Background(), "acme", "ghs_1", "/installation/repositories", &out)
			}()
		}
		synctest.Wait()
		if n := len(arrived); n != atOnce {
			t.Fatalf("%d requests in flight at once, want %d", n, atOnce)
		}
		if _, held := a.Limits.NewWorkHeldUntil("acme", "app"); !held {
			t.Error("new work isn't held while the App's calls wait for a place")
		}
		close(unblock)
		for range atOnce + 1 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	})
}

// repoTokenServer is installation 42 on every acme repository. It records
// each token request's body and hands out ghs_1, ghs_2, ... in order. A
// token for a repository named in unreachable answers 422, as GitHub does
// for a repository the installation no longer reaches.
type repoTokenServer struct {
	t           *testing.T
	expires     time.Time
	mu          sync.Mutex
	bodies      []string // each token request's body, in order
	unreachable map[string]bool
	gone        int    // the status unreachable answers; 0 is 422
	goneMsg     string // and its message, when set
	minted      atomic.Int32
	lookups     atomic.Int32
	slow        chan struct{} // when set, token requests wait for it to close
}

func (s *repoTokenServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/") && strings.HasSuffix(r.URL.Path, "/installation"):
		s.lookups.Add(1)
		fmt.Fprint(w, `{"id":42}`)
	case r.Method == http.MethodPost && r.URL.Path == "/app/installations/42/access_tokens":
		b, _ := io.ReadAll(r.Body)
		if len(b) > 0 && r.Header.Get("Content-Type") != "application/json" {
			s.t.Errorf("token request body sent as %q", r.Header.Get("Content-Type"))
		}
		var req struct {
			Repositories []string `json:"repositories"`
		}
		json.Unmarshal(b, &req)
		s.mu.Lock()
		s.bodies = append(s.bodies, string(b))
		gone := len(req.Repositories) == 1 && s.unreachable[req.Repositories[0]]
		slow, expires := s.slow, s.expires
		s.mu.Unlock()
		if slow != nil {
			<-slow
		}
		if gone {
			code, msg := s.gone, s.goneMsg
			if code == 0 {
				code = http.StatusUnprocessableEntity
			}
			if msg == "" {
				msg = "There is at least one repository that does not exist or is not accessible to the parent installation."
			}
			http.Error(w, `{"message":"`+msg+`"}`, code)
			return
		}
		n := s.minted.Add(1)
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs_%d", n), "expires_at": expires})
	case r.URL.Path == "/app/installations":
		fmt.Fprint(w, `[{"id":42,"account":{"login":"acme"}}]`)
	case r.URL.Path == "/installation/repositories":
		fmt.Fprint(w, `{"repositories":[{"full_name":"acme/a"},{"full_name":"acme/b"}]}`)
	default:
		http.NotFound(w, r)
	}
}

func (s *repoTokenServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.bodies...)
}

func repoTokenSetup(t *testing.T) (*App, *repoTokenServer, *time.Time) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	s := &repoTokenServer{t: t, expires: now.Add(time.Hour)}
	srv := githubtest.NewServer(t, s)
	t.Cleanup(srv.Close)
	a := New(7, testKey, srv.URL)
	a.HTTP = githubtest.HTTP(srv)
	a.Now = func() time.Time { return now }
	return a, s, &now
}

func TestRepoTokenIsForThatRepositoryOnly(t *testing.T) {
	t.Parallel()
	a, s, _ := repoTokenSetup(t)
	ctx := context.Background()
	ta, err := a.RepoToken(ctx, "o", "a")
	if err == nil {
		t.Fatalf("o/a isn't installed, got token %q", ta)
	}
	if ta, err = a.RepoToken(ctx, "acme", "a"); err != nil {
		t.Fatal(err)
	}
	tb, err := a.RepoToken(ctx, "acme", "b")
	if err != nil {
		t.Fatal(err)
	}
	if ta == tb {
		t.Fatalf("acme/a and acme/b share token %q", ta)
	}
	want := []string{`{"repositories":["a"]}`, `{"repositories":["b"]}`}
	if got := s.sent(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("token requests %q, want %q", got, want)
	}
	// Each is reused; the case of the name doesn't matter.
	if again, _ := a.RepoToken(ctx, "Acme", "A"); again != ta || s.minted.Load() != 2 {
		t.Fatalf("got %q after %d mints, want %q reused", again, s.minted.Load(), ta)
	}
}

func TestRepoTokenMintsOnceUntilNearExpiry(t *testing.T) {
	t.Parallel()
	a, s, now := repoTokenSetup(t)
	ctx := context.Background()
	if _, err := a.RepoToken(ctx, "acme", "a"); err != nil { // the lookup is cached
		t.Fatal(err)
	}
	*now = now.Add(56 * time.Minute) // within 5 minutes of expiry
	release := make(chan struct{})
	s.mu.Lock()
	s.expires = now.Add(time.Hour)
	s.slow = release
	s.mu.Unlock()
	// Release the mint only once every caller is in: one mints, the other
	// nine wait for it (no sleep, so a slow runner can't let one in late).
	waiting := make(chan struct{}, 10)
	a.tokenStep = func(step string) {
		if step == "wait" {
			waiting <- struct{}{}
		}
	}
	var wg sync.WaitGroup
	toks := make([]string, 10)
	for i := range toks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := a.RepoToken(ctx, "acme", "a")
			if err != nil {
				t.Error(err)
			}
			toks[i] = tok
		}()
	}
	for range len(toks) - 1 {
		<-waiting
	}
	close(release)
	wg.Wait()
	for _, tok := range toks {
		if tok != "ghs_2" {
			t.Fatalf("got tokens %q, want all ghs_2", toks)
		}
	}
	for i := 0; i < 3; i++ {
		a.RepoToken(ctx, "acme", "a")
	}
	if got := s.minted.Load(); got != 2 {
		t.Fatalf("minted %d tokens, want 2 (one, then one near expiry)", got)
	}
}

// A caller that found no usable token just as another caller's mint
// finished uses that mint's token rather than minting again (#6502).
func TestRepoTokenLateCallerReusesFinishedMint(t *testing.T) {
	t.Parallel()
	a, s, now := repoTokenSetup(t)
	ctx := context.Background()
	if _, err := a.RepoToken(ctx, "acme", "a"); err != nil { // ghs_1; the lookup is cached
		t.Fatal(err)
	}
	*now = now.Add(56 * time.Minute) // within 5 minutes of expiry
	s.mu.Lock()
	s.expires = now.Add(time.Hour)
	s.mu.Unlock()
	// The late caller stops right after finding no usable token.
	var misses atomic.Int32
	parked, gate := make(chan struct{}), make(chan struct{})
	a.tokenStep = func(step string) {
		if step == "miss" && misses.Add(1) == 1 {
			close(parked)
			<-gate
		}
	}
	late := make(chan string, 1)
	go func() {
		tok, err := a.RepoToken(ctx, "acme", "a")
		if err != nil {
			t.Error(err)
		}
		late <- tok
	}()
	<-parked
	first, err := a.RepoToken(ctx, "acme", "a") // mints ghs_2 and keeps it
	if err != nil {
		t.Fatal(err)
	}
	close(gate)
	if got := <-late; got != first || first != "ghs_2" {
		t.Fatalf("late caller got %q, first %q; want both ghs_2", got, first)
	}
	if got := s.minted.Load(); got != 2 {
		t.Fatalf("minted %d tokens, want 2 (the late caller mints none)", got)
	}
}

func TestForgetDropsRepoTokens(t *testing.T) {
	t.Parallel()
	a, s, _ := repoTokenSetup(t)
	ctx := context.Background()
	mint := func(name string) {
		t.Helper()
		if _, err := a.RepoToken(ctx, "acme", name); err != nil {
			t.Fatal(err)
		}
	}
	mint("a")
	mint("b")
	a.Forget(42)
	mint("a")
	mint("b")
	if got := s.minted.Load(); got != 4 {
		t.Fatalf("after Forget minted %d, want 4", got)
	}
	a.ForgetRepo("acme", "a")
	mint("a")
	mint("b")
	if got := s.minted.Load(); got != 5 {
		t.Fatalf("after ForgetRepo minted %d, want 5 (acme/a only)", got)
	}
	a.Recheck("ACME", "B")
	mint("a")
	mint("b")
	if got := s.minted.Load(); got != 6 {
		t.Fatalf("after Recheck minted %d, want 6 (acme/b only)", got)
	}
}

func TestRepoTokenGoneFromInstallation(t *testing.T) {
	t.Parallel()
	a, s, _ := repoTokenSetup(t)
	s.unreachable = map[string]bool{"a": true}
	if tok, err := a.RepoToken(context.Background(), "acme", "a"); err == nil || tok != "" {
		t.Fatalf("got %q %v, want an error and no token", tok, err)
	}
	// Looked up again once, and no installation-wide token as a fallback.
	if s.lookups.Load() != 2 || len(s.sent()) != 2 {
		t.Fatalf("looked up %d, asked for %q", s.lookups.Load(), s.sent())
	}
	for _, b := range s.sent() {
		if b != `{"repositories":["a"]}` {
			t.Fatalf("asked for %q", b)
		}
	}
}

// #1819 item 4: a 403 for one repository (as GitHub Enterprise Server may
// answer where github.com answers 422) is handled as 422: looked up again
// once, then no token, and never an installation-wide one. A rate limit's
// 403 is returned as it is, with no second call.
func TestRepoToken403(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, msg       string
		lookups, tokens int
	}{
		{"not reached", "Resource not accessible by integration", 2, 2},
		{"rate limit", "You have exceeded a secondary rate limit.", 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, s, _ := repoTokenSetup(t)
			s.unreachable, s.gone, s.goneMsg = map[string]bool{"a": true}, http.StatusForbidden, c.msg
			if tok, err := a.RepoToken(context.Background(), "acme", "a"); err == nil || tok != "" {
				t.Fatalf("got %q %v, want an error and no token", tok, err)
			}
			if int(s.lookups.Load()) != c.lookups || len(s.sent()) != c.tokens {
				t.Fatalf("looked up %d, asked for %q; want %d lookups, %d token requests", s.lookups.Load(), s.sent(), c.lookups, c.tokens)
			}
			for _, b := range s.sent() {
				if b != `{"repositories":["a"]}` {
					t.Fatalf("asked for %q", b)
				}
			}
		})
	}
}

func TestListingUsesInstallationWideToken(t *testing.T) {
	t.Parallel()
	a, s, _ := repoTokenSetup(t)
	ctx := context.Background()
	repos, err := a.InstalledRepos(ctx)
	if err != nil || len(repos) != 2 {
		t.Fatalf("got %v %v", repos, err)
	}
	wide, err := a.InstallationToken(ctx, 42) // cached from the listing
	if err != nil {
		t.Fatal(err)
	}
	tok, err := a.RepoToken(ctx, "acme", "a")
	if err != nil {
		t.Fatal(err)
	}
	if tok == wide {
		t.Fatalf("RepoToken returned the installation-wide token %q", tok)
	}
	if got := s.sent(); len(got) != 2 || got[0] != "" || got[1] != `{"repositories":["a"]}` {
		t.Fatalf("token requests %q, want an empty body for the listing, then acme/a's", got)
	}
}
