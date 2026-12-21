package web

// Two server copies on one database (#918): what a browser or the CLI
// brings back to the other copy works there. Needs
// MERGEPACE_TEST_DATABASE_URL (CI sets it); skipped without it.

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// sharedDB opens a fresh database for the test (a copy of a migrated
// template), or skips.
func sharedDB(t *testing.T) *store.DB {
	t.Helper()
	return openShared(t, sharedURL(t))
}

// sharedURL makes a fresh database for the test (a copy of a migrated
// template) and returns its URL, or skips.
func sharedURL(t *testing.T) string {
	t.Helper()
	return testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
}

// openShared opens url for the test, closed when it ends: each call is
// one server copy's connection to it.
func openShared(t *testing.T, url string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// sharedCopy is one server copy with GitHub sign-in, access keys and its
// sign-ins in db. Sign-in's clock is now.
func sharedCopy(t *testing.T, db *store.DB, now func() time.Time) (*httptest.Server, *Server) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	gh := app.GitHub.BaseURL
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, gh)
	app.App.HTTP = app.GitHub.HTTP
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: srv.URL, GitHubURL: gh, APIURL: gh, HTTP: app.GitHub.HTTP, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.SignIns = func() SignInStore { return db }
	// The key list on db too, as cmd/mergepace sets it: sign-ins hand
	// out keys only the key list vouches for (#1860).
	if err := app.Issued.UseBackend(context.Background(), db.Keys(), now()); err != nil {
		t.Fatal(err)
	}
	a.UseDatabase(func() auth.Backend { return db }, app.Launch.Sealer)
	app.Auth = a
	mountApp(t, srv, app)
	return srv, app
}

// carry is a browser holding c's cookies for from, sent to to instead.
func carry(t *testing.T, c *http.Client, from, to *httptest.Server) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	fu, _ := url.Parse(from.URL)
	tu, _ := url.Parse(to.URL)
	jar.SetCookies(tu, c.Jar.Cookies(fu))
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestSignInsAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	var skew time.Duration // how far copy A's sign-in clock is ahead
	srvA, appA := sharedCopy(t, db, func() time.Time { return time.Now().Add(skew) })
	srvB, appB := sharedCopy(t, db, time.Now)

	// Signed in on A, the same browser is signed in on B.
	onA, _ := signIn(t, srvA, "good")
	onB := carry(t, onA, srvA, srvB)
	if st, page := get(t, onB, srvB.URL+"/cli/device"); st != http.StatusOK || !strings.Contains(page, "Only enter a code") {
		t.Fatalf("signed in on A, not on B: %d", st)
	}

	// A device code asked for on A, approved on B, collected on A.
	st, out := post(t, srvA.URL+"/api/v1/cli/device", "", `{"machine":"box"}`)
	if st != http.StatusOK {
		t.Fatalf("device start: %d %v", st, out)
	}
	user, device := out["user_code"].(string), out["device_code"].(string)
	send := func(c *http.Client, srv *httptest.Server, v url.Values) (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/device", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, page := send(onB, srvB, url.Values{"user_code": {user}}); code != http.StatusOK || !strings.Contains(page, "box") {
		t.Fatalf("code from A not found on B: %d", code)
	}
	if st, out := post(t, srvB.URL+"/api/v1/cli/device/token", "", `{"device_code":"`+device+`"}`); out["error"] != "authorization_pending" {
		t.Fatalf("poll on B before approval: %d %v", st, out)
	}
	if code, page := send(onB, srvB, url.Values{"user_code": {user}, "approve": {"1"}, "role": {"builder"}, "repo": {"acme/app"}}); code != http.StatusOK || !strings.Contains(page, "Approved") {
		t.Fatalf("approve on B: %d %s", code, page)
	}
	if code, _ := send(onA, srvA, url.Values{"user_code": {user}, "approve": {"1"}, "role": {"builder"}, "repo": {"acme/app"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("a code approved on B approved again on A: %d", code)
	}
	appA.Now = func() time.Time { return time.Now().Add(time.Minute) } // past the polling interval
	if st, out := post(t, srvA.URL+"/api/v1/cli/device/token", "", `{"device_code":"`+device+`"}`); st != http.StatusOK || !strings.HasPrefix(fmt.Sprint(out["token"]), agenttoken.Prefix) {
		t.Fatalf("key on A: %d %v", st, out)
	}
	appB.Now = appA.Now
	if _, out := post(t, srvB.URL+"/api/v1/cli/device/token", "", `{"device_code":"`+device+`"}`); out["error"] != "expired_token" {
		t.Fatalf("the key went out twice: %v", out)
	}
	// The note shows on the person's next page, on either copy, once.
	if _, page := get(t, onA, srvA.URL+"/"); !strings.Contains(page, "access key was made with a code") {
		t.Fatal("no note on A for a key approved on B")
	}
	if _, page := get(t, onB, srvB.URL+"/"); strings.Contains(page, "access key was made with a code") {
		t.Fatal("note shown twice")
	}
	appA.Now, appB.Now = time.Now, time.Now

	// A mergepace login approved on A, collected on B, once.
	now := time.Now()
	tok, cl, _ := appA.Tokens.MakeWorker([]string{"acme/app"}, "builder", "octo", 1, now)
	appA.Issued.Add(cl, now)
	verifier := strings.Repeat("v", 43)
	code, err := appA.keepCLICode([]string{tok}, pkce(verifier), now)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"code":"` + code + `","verifier":"` + verifier + `"}`
	if st, out := post(t, srvB.URL+"/api/v1/cli/exchange", "", body); st != http.StatusOK || out["token"] != tok {
		t.Fatalf("exchange on B: %d %v", st, out)
	}
	if st, _ := post(t, srvA.URL+"/api/v1/cli/exchange", "", body); st != http.StatusBadRequest {
		t.Fatalf("a code used on B worked again on A: %d", st)
	}

	// A new key made on A is shown once, on B.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, srvA.URL+"/", nil)
	appA.keepNewKey(rec, req, newKey{Token: tok, Expires: now.Add(time.Hour), Repo: "acme/app"})
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == newKeyCookie {
			cookie = c
		}
	}
	take := func(app *Server) (bool, bool) {
		r := httptest.NewRequest(http.MethodGet, "/r/acme/app/team", nil)
		r.AddCookie(cookie)
		k, ok, gone, _ := app.takeNewKey(httptest.NewRecorder(), r, "acme/app")
		return ok && k.Token == tok, gone
	}
	if ok, _ := take(appB); !ok {
		t.Fatal("a key made on A isn't shown on B")
	}
	if ok, gone := take(appA); ok || !gone {
		t.Fatalf("shown twice: ok %v gone %v", ok, gone)
	}

	// Signing out on B ends the session on A (once A reads it again), and
	// a restart (a new copy) keeps sessions: sign in again, then a new
	// copy C knows the browser.
	req, _ = http.NewRequest(http.MethodPost, srvB.URL+"/logout", nil)
	req.Header.Set("Origin", srvB.URL)
	if resp, err := onB.Do(req); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	skew = time.Minute // past the time A reads a session again
	if st, _ := get(t, onA, srvA.URL+"/cli/device"); st == http.StatusOK {
		t.Fatal("signed out on B, still signed in on A")
	}
	again, _ := signIn(t, srvA, "good")
	srvC, _ := sharedCopy(t, db, time.Now)
	if st, _ := get(t, carry(t, again, srvA, srvC), srvC.URL+"/cli/device"); st != http.StatusOK {
		t.Fatalf("a new copy signs the browser out: %d", st)
	}
}

// Web password sessions and wrong tries hold over every copy.
func TestPasswordAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	copyWith := func() (*httptest.Server, *Server) {
		srv, app, _ := mergeSite(t)
		app.UIToken = "s3cret"
		app.Launch.Sealer, _ = secret.NewSealer(testKey)
		app.SignIns = func() SignInStore { return db }
		mountApp(t, srv, app)
		return srv, app
	}
	srvA, _ := copyWith()
	srvB, _ := copyWith()
	c := noFollow()
	form := func(srv *httptest.Server, pw string) int {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/login", strings.NewReader(url.Values{"password": {pw}}.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := form(srvA, "s3cret"); st != http.StatusSeeOther {
		t.Fatalf("sign in on A: %d", st)
	}
	onB := carry(t, c, srvA, srvB)
	page := func(c *http.Client, srv *httptest.Server) int {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.Header.Set("Accept", "text/html")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := page(onB, srvB); st != http.StatusOK {
		t.Fatalf("signed in on A, not on B: %d", st)
	}
	// The database keeps nothing the password can be guessed from offline.
	au, _ := url.Parse(srvA.URL)
	for _, ck := range c.Jar.Cookies(au) {
		pw, _, found, err := db.PasswordSession(context.Background(), signInHash(ck.Value), time.Now())
		if err != nil || !found {
			t.Fatalf("password session not in the database: %v %v", found, err)
		}
		if plain := sha256.Sum256([]byte("s3cret")); string(pw) == string(plain[:]) {
			t.Fatal("the database keeps sha256 of the password")
		}
	}
	// Wrong tries on A and B count together.
	for i := 0; i < pwMaxTries-1; i++ {
		srv := srvA
		if i%2 == 1 {
			srv = srvB
		}
		if st := form(srv, "wrong"); st != http.StatusUnauthorized {
			t.Fatalf("wrong try %d: %d", i, st)
		}
	}
	if st := form(srvB, "wrong"); st != http.StatusTooManyRequests {
		t.Fatalf("the limit didn't hold over both copies: %d", st)
	}
}

// Wrong codes sent at once can't pass the per-address limit, with or
// without a database; with one, right codes don't use it up.
func TestDeviceWrongCodesInParallel(t *testing.T) {
	t.Parallel()

	type copies struct {
		srvs []*httptest.Server
		c    *http.Client
	}
	memory := func(t *testing.T) copies {
		srv, app, _, c := signedInMergeSite(t)
		app.Tokens, _ = agenttoken.NewSigner(testKey)
		return copies{[]*httptest.Server{srv}, c}
	}
	shared := func(t *testing.T) copies {
		db := sharedDB(t)
		srvA, _ := sharedCopy(t, db, time.Now)
		srvB, _ := sharedCopy(t, db, time.Now)
		onA, _ := signIn(t, srvA, "good")
		return copies{[]*httptest.Server{srvA, srvB}, onA}
	}
	for name, open := range map[string]func(*testing.T) copies{"memory": memory, "database": shared} {
		t.Run(name, func(t *testing.T) {
			cs := open(t)
			send := func(srv *httptest.Server, code string) int {
				c := carry(t, cs.c, cs.srvs[0], srv)
				req, _ := http.NewRequest(http.MethodPost, srv.URL+"/cli/device", strings.NewReader(url.Values{"user_code": {code}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Origin", srv.URL)
				resp, err := c.Do(req)
				if err != nil {
					t.Error(err)
					return 0
				}
				resp.Body.Close()
				return resp.StatusCode
			}
			if name == "database" {
				_, out := post(t, cs.srvs[0].URL+"/api/v1/cli/device", "", `{"machine":"box"}`)
				user, _ := out["user_code"].(string)
				for i := 0; i <= deviceTriesPerAddr; i++ {
					if st := send(cs.srvs[i%2], user); st != http.StatusOK {
						t.Fatalf("right code %d: %d", i, st)
					}
				}
			}
			var mu sync.Mutex
			var wg sync.WaitGroup
			got := map[int]int{}
			for i := 0; i < 3*deviceTriesPerAddr; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					st := send(cs.srvs[i%len(cs.srvs)], "BBBBBBBB")
					mu.Lock()
					got[st]++
					mu.Unlock()
				}(i)
			}
			wg.Wait()
			if got[http.StatusUnprocessableEntity] > deviceTriesPerAddr || got[http.StatusUnprocessableEntity]+got[http.StatusTooManyRequests] != 3*deviceTriesPerAddr {
				t.Fatalf("parallel wrong codes passed the limit of %d: %v", deviceTriesPerAddr, got)
			}
		})
	}
}

// pwStore keeps password sessions in memory; delFail makes their delete
// fail. Other SignInStore calls aren't used.
type pwStore struct {
	SignInStore
	mu      sync.Mutex
	rows    map[string]pwRow
	delFail bool
	// readFail makes reading a session fail; triesErr is what counting a
	// try answers.
	readFail bool
	triesErr error
}

type pwRow struct {
	pw      []byte
	expires time.Time
}

func (p *pwStore) SavePasswordSession(_ context.Context, id string, pw []byte, expires time.Time, _ int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rows[id] = pwRow{pw, expires}
	return nil
}

func (p *pwStore) PasswordSession(_ context.Context, id string, now time.Time) ([]byte, time.Time, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.readFail {
		return nil, time.Time{}, false, fmt.Errorf("down")
	}
	r, ok := p.rows[id]
	return r.pw, r.expires, ok && now.Before(r.expires), nil
}

func (p *pwStore) DeletePasswordSession(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.delFail {
		return fmt.Errorf("down")
	}
	delete(p.rows, id)
	return nil
}

func (p *pwStore) UpdatePasswordTries(_ context.Context, _ string, _ int, fn func(t *store.PasswordTries) bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.triesErr != nil {
		return p.triesErr
	}
	fn(&store.PasswordTries{})
	return nil
}

// Signing out of a password session never reports success while the
// session goes on working in the database: when the delete fails or the
// database isn't connected, the answer is 503 and the cookie stays, and
// signing in again over it is refused the same way.
func TestPasswordLogoutFailsClosed(t *testing.T) {
	t.Parallel()

	db := &pwStore{rows: map[string]pwRow{}}
	connected := true
	var mu sync.Mutex
	copyWith := func() *httptest.Server {
		srv, app, _ := mergeSite(t)
		app.UIToken = "s3cret"
		app.Launch.Sealer, _ = secret.NewSealer(testKey)
		app.SignIns = func() SignInStore {
			mu.Lock()
			defer mu.Unlock()
			if !connected {
				return nil
			}
			return db
		}
		mountApp(t, srv, app)
		return srv
	}
	srvA, srvB := copyWith(), copyWith()
	c := noFollow()
	post := func(c *http.Client, srv *httptest.Server, path string, form url.Values) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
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
	page := func(c *http.Client, srv *httptest.Server) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
		req.Header.Set("Accept", "text/html")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if st := post(c, srvA, "/login", url.Values{"password": {"s3cret"}}).StatusCode; st != http.StatusSeeOther {
		t.Fatalf("sign in: %d", st)
	}
	stolen := carry(t, c, srvA, srvB) // a copy of the cookie
	refused := func(why string) {
		t.Helper()
		resp := post(c, srvA, "/logout", nil)
		if resp.StatusCode != http.StatusServiceUnavailable || len(resp.Cookies()) != 0 {
			t.Fatalf("%s: sign-out answered %d, cookies %v", why, resp.StatusCode, resp.Cookies())
		}
	}
	db.mu.Lock()
	db.delFail = true
	db.mu.Unlock()
	refused("delete fails")
	if resp := post(c, srvA, "/login", url.Values{"password": {"s3cret"}}); resp.StatusCode != http.StatusServiceUnavailable || len(resp.Cookies()) != 0 {
		t.Fatalf("signing in again over a session that can't be ended: %d", resp.StatusCode)
	}
	db.mu.Lock()
	db.delFail = false
	db.mu.Unlock()
	mu.Lock()
	connected = false
	mu.Unlock()
	refused("database not connected")
	mu.Lock()
	connected = true
	mu.Unlock()
	if st := page(c, srvA); st != http.StatusOK {
		t.Fatalf("a refused sign-out ended the session here: %d", st)
	}

	if resp := post(c, srvA, "/logout", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("sign-out: %d", resp.StatusCode)
	}
	if st := page(stolen, srvB); st == http.StatusOK {
		t.Fatal("the old cookie still works on another copy after signing out")
	}
	if st := page(stolen, srvA); st == http.StatusOK {
		t.Fatal("the old cookie still works after signing out")
	}
}

// pwSharedServer is pwServer with its sign-ins in db.
func pwSharedServer(t *testing.T, db SignInStore) (*Server, *httptest.Server, *fakeClock) {
	t.Helper()
	app, srv, clock := pwServer(t)
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.SignIns = func() SignInStore { return db }
	return app, srv, clock
}

// A password try that can't be counted in the database is refused, right
// or wrong, never counted on this copy alone (that would multiply the
// limit by the number of copies), and the page says what to do next. An
// address past the database's limit on addresses waits (#1258).
func TestPasswordTriesFailClosed(t *testing.T) {
	t.Parallel()

	db := &pwStore{rows: map[string]pwRow{}, triesErr: errors.New("down")}
	app, srv, _ := pwSharedServer(t, db)
	for _, pw := range []string{"wrong", "pw"} {
		resp, body := typePassword(t, noFollow(), srv, pw, "")
		if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Try again in a minute") {
			t.Fatalf("%q with the database down: %d %s", pw, resp.StatusCode, body)
		}
	}
	if len(app.pwTries) != 0 {
		t.Fatalf("tries counted on this copy alone: %v", app.pwTries)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/", nil)
	req.SetBasicAuth("", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a script's password with the database down: %d", resp.StatusCode)
	}
	db.mu.Lock()
	db.triesErr = store.ErrFull
	db.mu.Unlock()
	if resp, _ := typePassword(t, noFollow(), srv, "wrong", ""); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a new address past the limit: %d, want to wait", resp.StatusCode)
	}
	db.mu.Lock()
	db.triesErr = nil
	db.mu.Unlock()
	if resp, _ := typePassword(t, noFollow(), srv, "pw", ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("once the database answers: %d", resp.StatusCode)
	}
}

// pwRequest is a request carrying the password session cookie id.
func pwRequest(id string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: "mp_pw", Value: id})
	return r
}

// A saved password session goes on working while the database doesn't
// answer only for auth.OutageMax after it was last confirmed there; once
// the database answers, it works again (#1258).
func TestPasswordSessionRefusedAfterLongOutage(t *testing.T) {
	t.Parallel()

	db := &pwStore{rows: map[string]pwRow{}}
	app, srv, clock := pwSharedServer(t, db)
	resp, _ := typePassword(t, noFollow(), srv, "pw", "")
	id := pwCookie(resp).Value
	db.mu.Lock()
	db.readFail = true
	db.mu.Unlock()
	clock.Add(auth.OutageMax - time.Second)
	if !app.pwSignedIn(pwRequest(id)) {
		t.Fatal("a short outage signed the person out")
	}
	clock.Add(2 * time.Second)
	if app.pwSignedIn(pwRequest(id)) {
		t.Fatal("a session unconfirmed for longer than OutageMax still works")
	}
	db.mu.Lock()
	db.readFail = false
	db.mu.Unlock()
	if !app.pwSignedIn(pwRequest(id)) {
		t.Fatal("once the database answers, the session doesn't work again")
	}
}

// endingPw is pwStore whose session read fails, after shortening the
// session kept in memory to end before now (as if it ended while the
// database was read).
type endingPw struct {
	*pwStore
	app *Server
}

func (e *endingPw) PasswordSession(ctx context.Context, id string, now time.Time) ([]byte, time.Time, bool, error) {
	e.app.pwMu.Lock()
	for k, sess := range e.app.pwSessions {
		sess.expires = now.Add(-time.Second)
		e.app.pwSessions[k] = sess
	}
	e.app.pwMu.Unlock()
	return nil, time.Time{}, false, errors.New("down")
}

// While the database doesn't answer, the session is judged as it is kept
// now, not as it was before the read: one that has ended meanwhile is
// refused (#1376).
func TestPasswordSessionEndedDuringOutage(t *testing.T) {
	t.Parallel()

	db := &pwStore{rows: map[string]pwRow{}}
	app, srv, clock := pwSharedServer(t, db)
	resp, _ := typePassword(t, noFollow(), srv, "pw", "")
	id := pwCookie(resp).Value
	clock.Add(pwRecheck + time.Second) // read from the database again
	app.SignIns = func() SignInStore { return &endingPw{pwStore: db, app: app} }
	if app.pwSignedIn(pwRequest(id)) {
		t.Fatal("a session that ended while the database was read still works")
	}
}

// blockingPw is pwStore whose session read tells read once it has read
// the row, then waits for release before answering.
type blockingPw struct {
	*pwStore
	read, release chan struct{}
}

func (b *blockingPw) PasswordSession(ctx context.Context, id string, now time.Time) ([]byte, time.Time, bool, error) {
	pw, exp, ok, err := b.pwStore.PasswordSession(ctx, id, now)
	if b.read != nil {
		b.read <- struct{}{}
		<-b.release
	}
	return pw, exp, ok, err
}

// A read of the database that started before a sign-out on the same copy
// doesn't put the password session back in memory (#1258).
func TestPasswordSignOutDuringReadStaysOut(t *testing.T) {
	t.Parallel()

	inner := &pwStore{rows: map[string]pwRow{}}
	db := &blockingPw{pwStore: inner}
	app, srv, clock := pwSharedServer(t, db)
	resp, _ := typePassword(t, noFollow(), srv, "pw", "")
	id := pwCookie(resp).Value
	clock.Add(pwRecheck + time.Second) // the next visit reads the database
	db.read, db.release = make(chan struct{}), make(chan struct{})
	got := make(chan bool)
	go func() { got <- app.pwSignedIn(pwRequest(id)) }()
	<-db.read // the row is read: the session was still there
	if !app.pwEnd(httptest.NewRecorder(), pwRequest(id)) {
		t.Fatal("sign-out refused")
	}
	close(db.release)
	if <-got {
		t.Fatal("a read from before the sign-out answered signed in")
	}
	db.read = nil
	app.pwMu.Lock()
	_, kept := app.pwSessions[id]
	app.pwMu.Unlock()
	if kept {
		t.Fatal("a read from before the sign-out put the session back in memory")
	}
}

// deviceStore keeps device code asks for TestDeviceAskGivenBack; making a
// code fails with startErr.
type deviceStore struct {
	SignInStore
	mu       sync.Mutex
	asks     int
	startErr error
}

func (d *deviceStore) AddDeviceCount(_ context.Context, kind, _ string, limit, _ int, _, _ time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if kind != deviceAsk || d.asks >= limit {
		return false, nil
	}
	d.asks++
	return true, nil
}

func (d *deviceStore) DropDeviceCount(_ context.Context, kind, _ string, _ time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if kind == deviceAsk && d.asks > 0 {
		d.asks--
	}
	return nil
}

func (d *deviceStore) StartDevice(context.Context, store.DeviceCode, int, time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return false, d.startErr
}

// An ask for a device code counts only once the code is made: when making
// it fails, the ask is given back, so failures don't use up the limit
// (#1258).
func TestDeviceAskGivenBack(t *testing.T) {
	t.Parallel()

	db := &deviceStore{startErr: errors.New("down")}
	_, app := connectorApp(t, "write")
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.SignIns = func() SignInStore { return db }
	ask := func() int {
		w := httptest.NewRecorder()
		app.apiDeviceStart(w, httptest.NewRequest(http.MethodPost, "/api/v1/device/start", strings.NewReader(`{}`)))
		return w.Code
	}
	for range deviceAsksPerAddr + 2 {
		if code := ask(); code != http.StatusServiceUnavailable {
			t.Fatalf("making a code fails: %d, want 503", code)
		}
	}
	if db.asks != 0 {
		t.Fatalf("%d asks counted for codes never made", db.asks)
	}
	db.mu.Lock()
	db.startErr = nil
	db.mu.Unlock()
	if code := ask(); code != http.StatusOK {
		t.Fatalf("once codes can be made: %d", code)
	}
	if db.asks != 1 {
		t.Fatalf("a code made: %d asks counted, want 1", db.asks)
	}
}

// newKeyStore answers GetNewKey with err.
type newKeyStore struct {
	SignInStore
	err error
}

func (n *newKeyStore) GetNewKey(context.Context, string) (store.NewKey, bool, error) {
	return store.NewKey{}, false, n.err
}

func (n *newKeyStore) TakeDeviceNotices(context.Context, string) ([]string, error) {
	return nil, n.err
}

func (n *newKeyStore) SetupCodes(context.Context, string, time.Time) ([]store.SetupCode, error) {
	return nil, n.err
}

// While the database that keeps a key just made doesn't answer, the
// Agents tab neither says it is gone nor clears its cookie, so the next
// visit shows it once the database answers (#1258).
func TestNewKeyKeptWhileDatabaseDown(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.SignIns = func() SignInStore { return &newKeyStore{err: errors.New("down")} }
	r := httptest.NewRequest(http.MethodGet, "/repos/acme/app/agents", nil)
	r.AddCookie(&http.Cookie{Name: newKeyCookie, Value: "waiting"})
	w := httptest.NewRecorder()
	if _, ok, gone, err := app.takeNewKey(w, r, "acme/app"); ok || gone || err == nil {
		t.Fatalf("database down: shown %v, gone %v, err %v; want neither, and an error", ok, gone, err)
	}
	if c := w.Result().Cookies(); len(c) != 0 {
		t.Fatalf("database down: cookies %v, want the key's cookie kept", c)
	}
	// Not there (the database answered): gone, and the cookie is cleared.
	app.SignIns = func() SignInStore { return &newKeyStore{} }
	w = httptest.NewRecorder()
	if _, ok, gone, err := app.takeNewKey(w, r, "acme/app"); ok || !gone || err != nil {
		t.Fatalf("not kept anywhere: shown %v, gone %v, err %v; want gone", ok, gone, err)
	}
}

// deleteFailStore has the key waiting under "waiting" but can't remove it.
type deleteFailStore struct {
	SignInStore
	key store.NewKey
}

func (d *deleteFailStore) GetNewKey(context.Context, string) (store.NewKey, bool, error) {
	return d.key, true, nil
}

func (d *deleteFailStore) DeleteNewKey(context.Context, string) (bool, error) {
	return false, errors.New("down")
}

// A key that was read but couldn't be removed (the database went down in
// between) isn't shown and isn't taken for gone: its cookie stays, so the
// next visit shows it once the database answers (#1376).
func TestNewKeyKeptWhenRemoveFails(t *testing.T) {
	t.Parallel()

	_, app := connectorApp(t, "write")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	h := signInHash("waiting")
	db := &deleteFailStore{key: store.NewKey{ID: h, Token: app.Launch.Sealer.Seal(newKeySealID(h), "mp_key"), Repo: "acme/app", Made: app.Now()}}
	app.SignIns = func() SignInStore { return db }
	r := httptest.NewRequest(http.MethodGet, "/repos/acme/app/agents", nil)
	r.AddCookie(&http.Cookie{Name: newKeyCookie, Value: "waiting"})
	w := httptest.NewRecorder()
	if _, ok, gone, err := app.takeNewKey(w, r, "acme/app"); ok || gone || err == nil {
		t.Fatalf("remove failed: shown %v, gone %v, err %v; want neither, and an error", ok, gone, err)
	}
	if c := w.Result().Cookies(); len(c) != 0 {
		t.Fatalf("remove failed: cookies %v, want the key's cookie kept", c)
	}
}

// While the database that keeps a key just made doesn't answer, the
// Agents tab says so and what to do (#1328).
func TestAgentsTabSaysNewKeyUnreadable(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	withPermission(t, app, "write")
	c, _ := signIn(t, site, "good")
	app.Launch.Sealer, _ = secret.NewSealer(testKey)
	app.SignIns = func() SignInStore { return &newKeyStore{err: errors.New("down")} }
	u, _ := url.Parse(site.URL + "/r/acme/app/team")
	c.Jar.SetCookies(u, []*http.Cookie{{Name: newKeyCookie, Value: "waiting", Path: "/r/acme/app/team"}})
	_, page := get(t, c, u.String())
	if !strings.Contains(page, "Couldn&#39;t read the key you just made. Reload in a minute.") {
		t.Fatalf("database down: the Agents tab doesn't say the key couldn't be read:\n%s", page)
	}
}
