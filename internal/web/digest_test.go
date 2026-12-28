package web

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/secret"
	isign "github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
)

type digestResolver struct{ addr netip.Addr }

func (r digestResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// digestReceiver is the address digests are sent to: what it got.
type digestReceiver struct {
	mu     sync.Mutex
	bodies [][]byte
	sigs   []string
	url    string
	// arrived gets one signal per digest, so a test can wait for it.
	arrived chan struct{}
	// hold, when set, keeps each request open until it is closed; a request
	// whose sender gives up first records nothing (a receiver that never
	// answered).
	hold chan struct{}
}

func (d *digestReceiver) got() ([][]byte, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][]byte(nil), d.bodies...), append([]string(nil), d.sigs...)
}

// fakeOnce is an EventOnce in memory.
type fakeOnce struct {
	mu   sync.Mutex
	keys map[string]bool
	err  error
}

func (f *fakeOnce) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	if f.keys == nil {
		f.keys = map[string]bool{}
	}
	if f.keys[key] {
		return false, nil
	}
	f.keys[key] = true
	return true, nil
}

// digestSite is a signed-in site (octo, admin of acme/app) with the
// digest webhook, sending to a TLS receiver as
// https://example.com:<port>/digest, an in-memory store and a sealer.
func digestSite(t *testing.T) (srv *httptest.Server, app *Server, db *fakeConnections, c *http.Client, h *prHost, recv *digestReceiver) {
	t.Helper()
	srv, app, h, c = signedInMergeSite(t)
	recv = &digestReceiver{arrived: make(chan struct{}, 64)}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		recv.mu.Lock()
		hold := recv.hold
		recv.mu.Unlock()
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		recv.mu.Lock()
		recv.bodies, recv.sigs = append(recv.bodies, b), append(recv.sigs, r.Header.Get(digest.SignatureHeader))
		recv.mu.Unlock()
		select {
		case recv.arrived <- struct{}{}:
		default:
		}
	}))
	t.Cleanup(ts.Close)
	u, _ := url.Parse(ts.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	recv.url = "https://example.com:" + u.Port() + "/digest"
	// A send that runs out of time on a busy runner is recorded as today's
	// problem and not tried again that day, so give each call a minute, like
	// every other wait in these tests.
	hook := &digest.Webhook{Client: &integration.Client{Name: digest.Name, Retries: -1, Timeout: time.Minute, HTTP: &safehttp.Client{
		Timeout:   time.Minute,
		TLS:       &tls.Config{RootCAs: pool},
		Resolver:  digestResolver{ap.Addr()},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() },
	}}}
	app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(app.Connectables, hook)
	db = &fakeConnections{}
	app.Connections = db
	sealer, err := secret.NewSealer("digest test key: at least thirty-two characters long")
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.Log = slog.New(slog.DiscardHandler)
	return srv, app, db, c, h, recv
}

// digestOptions is Save on the digest's card: sent to recv at at, in zone.
func digestOptions(recv *digestReceiver, at, zone string) url.Values {
	return url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {at}, "option:time_zone": {zone}}
}

// pressDigest posts the digest's form.
func pressDigest(t *testing.T, c *http.Client, srv *httptest.Server, origin string, v url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/digest/settings", strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// An admin turns the digest on under What reaches you: the time zone is a
// choice the browser preselects, the signing secret is shown once, a test
// goes out signed, and Stop sending removes it. Others are refused.
func TestDigestSettings(t *testing.T) {
	t.Parallel()
	srv, app, db, c, h, recv := digestSite(t)
	_, page := get(t, c, srv.URL+"/settings?repo=acme/app&open=told")
	for _, want := range []string{`id="digest"`, `digest/settings" data-browser-zone>`, `name="option:time_zone"`, `<option selected>20:30</option>`, "Start sending"} {
		if !strings.Contains(page, want) {
			t.Fatalf("What reaches you lacks %s", want)
		}
	}
	if !strings.Contains(timeScript, `form[data-browser-zone] select[name='option:time_zone']`) {
		t.Error("the page script doesn't pick the browser's time zone")
	}
	// Another site can't press it.
	if code, _ := pressDigest(t, c, srv, "https://evil.example", url.Values{"action": {"save"}}); code != http.StatusForbidden {
		t.Errorf("cross-site: %d", code)
	}
	// An address that isn't public is refused, nothing saved.
	code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {"https://10.0.0.1/x"}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "private or local address") || len(db.rows) != 0 {
		t.Fatalf("private address: %d, %d saved", code, len(db.rows))
	}
	code, body = pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"08:00"}, "option:time_zone": {"Europe/Paris"}})
	if code != http.StatusOK || !strings.Contains(body, "Mergepace shows it only this once") || !strings.Contains(body, `id="digest-secret"`) {
		t.Fatalf("save: %d %s", code, body)
	}
	conn := db.only(t)
	if conn.Options[digest.OptionAt] != "08:00" || conn.Options[digest.OptionZone] != "Europe/Paris" || conn.AddedBy != "octo" {
		t.Errorf("saved: %+v", conn.Options)
	}
	plain, err := app.Launch.Sealer.Open(conn.ID, conn.SealedSecret)
	if err != nil {
		t.Fatal(err)
	}
	var secrets map[string]string
	_ = json.Unmarshal([]byte(plain), &secrets)
	signing := secrets[digest.SecretKey]
	if len(signing) != 64 || !strings.Contains(body, signing) {
		t.Fatalf("the signing secret isn't shown once")
	}
	if _, again := get(t, c, srv.URL+"/settings?repo=acme/app&open=told"); strings.Contains(again, signing) || strings.Contains(again, `digest/settings" data-browser-zone`) || !strings.Contains(again, "<option selected>Europe/Paris</option>") {
		t.Errorf("the secret shows again (%v), browser zone (%v), saved zone shown (%v)", strings.Contains(again, signing), strings.Contains(again, `digest/settings" data-browser-zone`), strings.Contains(again, "<option selected>Europe/Paris</option>"))
	}
	if code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"test"}}); code != http.StatusOK || !strings.Contains(body, "Sent a test message; the address answered 200.") {
		t.Fatalf("test: %d %s", code, body)
	}
	bodies, sigs := recv.got()
	if len(bodies) != 1 || !isign.Verify([]byte(signing), bodies[0], sigs[0]) || !strings.Contains(string(bodies[0]), `"kind":"test"`) {
		t.Fatalf("the test message: %q %q", bodies, sigs)
	}
	setOcto := func(v string) {
		h.mu.Lock()
		h.octo = v
		h.mu.Unlock()
	}
	// Someone with write access only is refused.
	setOcto("write")
	remove := func(want string, kept int) {
		t.Helper()
		if code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"remove"}}); code != http.StatusOK || !strings.Contains(body, want) || len(db.rows) != kept {
			t.Errorf("remove (%q): %d, %d kept, want %d", want, code, len(db.rows), kept)
		}
	}
	remove("Only the admins of acme/app", 1)
	setOcto("")
	remove("The daily message is off", 0)
	if code, _ := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"other"}}); code != http.StatusBadRequest {
		t.Errorf("an unknown action: %d", code)
	}
}

// The digest page and the JSON answer show the same facts; the account
// digest needs a person's own key.
func TestDigestPageAndAPI(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	withMyRepos(t, app)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until, TasksReady: 3,
			Merged: []digest.Pull{{Number: 7, Title: "fix <b>login</b>", MergedAt: until.Add(-time.Hour)}}, Stuck: []digest.Line{{Text: "PR #8: review not started"}},
			QuestionsWaiting: 2, Deploy: &digest.Deploy{Minutes: 130},
			NewAgents: []string{"octo/<b>b1</b>"}, WaitingAgents: 1, AgentsLink: "https://mp.example/r/acme/app/agents",
			Improvements: &digest.Improvements{Ideas: 4, Accepted: 2, NotTaken: 1, Best: []digest.Idea{{Number: 31, Title: "faster <i>starts</i>"}}}}
	}
	// The first load shows the frame at once; the part fills it in.
	code, page := get(t, c, srv.URL+"/r/acme/app/digest")
	if code != http.StatusOK || !strings.Contains(page, "Loading…") || !strings.Contains(page, `hx-get="/r/acme/app/digest/part"`) || strings.Contains(page, "Tasks ready") {
		t.Fatalf("first load: %d %s", code, page)
	}
	code, page = getHX(t, c, srv.URL+"/r/acme/app/digest/part")
	// An idea is an issue, so it links to the issue's page.
	const bestLink = `/acme/app/issues/31" rel="noopener noreferrer">#31</a>`
	if strings.Contains(page, "hx-get") || strings.Contains(page, "<html") || strings.Contains(page, "Updated") {
		t.Errorf("the part should be the newest digest alone: %s", page)
	}
	for _, want := range []string{"Questions waiting: 2", "New agents: 1 new agent: octo/&lt;b&gt;b1&lt;/b&gt;; 1 waits to be accepted", `<a href="https://mp.example/r/acme/app/agents">Accept them on the Agents tab</a>`, "Deploy: not deployed for 2 h", "Improvements: 4 ideas, 2 accepted, 1 not taken", bestLink, "faster &lt;i&gt;starts&lt;/i&gt;"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q: %s", want, page)
		}
	}
	if strings.Contains(page, "security findings") || strings.Contains(page, "Usage guard") {
		t.Errorf("page has a line nothing is known for: %s", page)
	}
	if code != http.StatusOK || !strings.Contains(page, "Merged: 1") || !strings.Contains(page, "fix &lt;b&gt;login&lt;/b&gt;") || !strings.Contains(page, "PR #8: review not started") || !strings.Contains(page, "Tasks ready: 3") {
		t.Fatalf("page: %d %s", code, page)
	}
	// Now the page shows the digest it kept at once, saying when it was built.
	if code, page := get(t, c, srv.URL+"/r/acme/app/digest"); code != http.StatusOK || !strings.Contains(page, "Tasks ready: 3") || !strings.Contains(page, "Updated <time") || !strings.Contains(page, bestLink) || strings.Contains(page, "Loading…") {
		t.Errorf("page from the kept digest: %d %s", code, page)
	}
	if code, page := get(t, c, srv.URL+"/settings?digest=1&open=told"); code != http.StatusOK || !strings.Contains(page, "Your digest") || !strings.Contains(page, `hx-get="/account/digest/part"`) {
		t.Errorf("account page: %d", code)
	}
	if code, page := getHX(t, c, srv.URL+"/account/digest/part"); code != http.StatusOK || !strings.Contains(page, "Tasks ready: 3") {
		t.Errorf("account part: %d %s", code, page)
	}
	// Without script, the page's link opens the newest digest as a page.
	if code, page := get(t, c, srv.URL+"/r/acme/app/digest/part"); code != http.StatusOK || !strings.Contains(page, "<html") || !strings.Contains(page, "Tasks ready: 3") {
		t.Errorf("part without script: %d %s", code, page)
	}
	call := func(path string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+app.APIToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := call("/api/v1/digest?repo=acme/app")
	var d digest.Digest
	if code != http.StatusOK || json.Unmarshal([]byte(body), &d) != nil || d.Merged.Count != 1 || d.TasksReady != 3 || len(d.Stuck) != 1 {
		t.Fatalf("API: %d %s", code, body)
	}
	if code, _ := call("/api/v1/digest?repo=nope"); code != http.StatusUnprocessableEntity {
		t.Errorf("bad repo: %d", code)
	}
	if code, body := call("/api/v1/digest"); code != http.StatusForbidden || !strings.Contains(body, "a person's own") {
		t.Errorf("the server-wide key's account digest: %d %s", code, body)
	}
}

// myReposHost answers the signed-in person's repositories (acme/app)
// in front of the code host fake, for the account digest.
type myReposHost struct{ base http.RoundTripper }

func (h myReposHost) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	switch r.URL.Path {
	case "/user/installations":
		body = `{"installations":[{"id":7}]}`
	case "/user/installations/7/repositories":
		body = `{"repositories":[{"full_name":"acme/app"}]}`
	default:
		return h.base.RoundTrip(r)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// withMyRepos makes acme/app the signed-in person's one repository.
func withMyRepos(t *testing.T, app *Server) {
	t.Helper()
	base := app.GitHub.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	app.GitHub.HTTP.Transport = myReposHost{base: base}
}

// getHX gets u as the page's script does.
func getHX(t *testing.T, c *http.Client, u string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// With a code host that stalls, both digest pages show at once: "Loading…"
// the first time, the last digest built after that. The part fills them
// in when the reads answer (#3175).
func TestDigestPagesDontWait(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	withMyRepos(t, app)
	release := make(chan struct{})
	var mu sync.Mutex
	calls, tasks := 0, 1
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		mu.Lock()
		calls++
		n := tasks
		mu.Unlock()
		<-release
		return digest.Facts{Repo: repo, Since: since, Until: until, TasksReady: n}
	}
	done := func() int { mu.Lock(); defer mu.Unlock(); return calls }
	for _, path := range []string{"/r/acme/app/digest", "/settings?digest=1&open=told"} {
		code, page := get(t, c, srv.URL+path)
		if code != http.StatusOK || !strings.Contains(page, "Loading…") || !strings.Contains(page, "acme/app") || strings.Contains(page, "Tasks ready") {
			t.Errorf("%s while the code host stalls: %d %s", path, code, page)
		}
	}
	if n := done(); n != 0 {
		t.Fatalf("the pages read the code host %d times, want none", n)
	}
	got := make(chan string, 1)
	go func() { _, page := getHX(t, c, srv.URL+"/r/acme/app/digest/part"); got <- page }()
	waitUntil(t, "the part to be reading", func() bool { return done() != 0 })
	close(release)
	if page := <-got; !strings.Contains(page, "Tasks ready: 1") {
		t.Fatalf("part: %s", page)
	}
	// Later loads show the kept digest at once, then the part the newest.
	mu.Lock()
	tasks = 2
	mu.Unlock()
	for _, path := range []string{"/r/acme/app/digest", "/settings?digest=1&open=told"} {
		before := done()
		if code, page := get(t, c, srv.URL+path); code != http.StatusOK || !strings.Contains(page, "Tasks ready: 1") || !strings.Contains(page, "Updated") || strings.Contains(page, "Loading…") {
			t.Errorf("%s from the kept digest: %d %s", path, code, page)
		}
		if done() != before {
			t.Errorf("%s read the code host", path)
		}
	}
	if _, page := getHX(t, c, srv.URL+"/account/digest/part"); !strings.Contains(page, "Tasks ready: 2") {
		t.Errorf("account part: %s", page)
	}
	if _, page := get(t, c, srv.URL+"/r/acme/app/digest"); !strings.Contains(page, "Tasks ready: 2") {
		t.Errorf("the account part should keep its digests too: %s", page)
	}
}

// The parts check access as the pages do: a person without access to a
// repository gets nothing of its kept digest, and without sign-in no
// account digest.
func TestDigestPartsAccess(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	withMyRepos(t, app)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until, TasksReady: 41}
	}
	now := time.Now()
	app.digests.keep(digest.Digest{Repo: "other/secret", Until: now, TasksReady: 42})
	app.digests.keep(digest.Digest{Repo: "acme/app", Until: now, TasksReady: 43})
	for _, path := range []string{"/r/other/secret/digest", "/r/other/secret/digest/part"} {
		for _, get := range []func(*testing.T, *http.Client, string) (int, string){get, getHX} {
			if code, page := get(t, c, srv.URL+path); code != http.StatusNotFound || strings.Contains(page, "Tasks ready") {
				t.Errorf("%s without access: %d %s", path, code, page)
			}
		}
	}
	if _, page := getHX(t, c, srv.URL+"/account/digest/part"); strings.Contains(page, "other/secret") || strings.Contains(page, "Tasks ready: 42") {
		t.Errorf("the account part shows a repository the person can't see: %s", page)
	}
	stranger := noFollow()
	for _, path := range []string{"/r/acme/app/digest/part", "/account/digest/part", "/settings?digest=1&open=told"} {
		if code, page := getHX(t, stranger, srv.URL+path); code == http.StatusOK || strings.Contains(page, "Tasks ready") {
			t.Errorf("%s signed out: %d %s", path, code, page)
		}
	}
}

// A person's worker key reads the digest of the repositories it serves
// only, and its account digest covers just those.
func TestDigestAPIKeys(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := digestSite(t)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until}
	}
	call := func(c agenttoken.Claims, query string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/digest"+query, nil)
		req = req.WithContext(context.WithValue(req.Context(), keyClaimsKey{}, c))
		rec := httptest.NewRecorder()
		app.apiDigest(rec, req)
		return rec.Code, rec.Body.String()
	}
	worker := agenttoken.Claims{Kind: agenttoken.KindWorker, ID: 1, Repos: []string{"acme/app"}}
	if code, body := call(worker, "?repo=acme/app"); code != http.StatusOK || !strings.Contains(body, `"repo": "acme/app"`) {
		t.Errorf("its own repository: %d %s", code, body)
	}
	if code, _ := call(worker, "?repo=acme/other"); code != http.StatusForbidden {
		t.Errorf("another repository: %d", code)
	}
	code, body := call(worker, "")
	var a digest.Account
	if code != http.StatusOK || json.Unmarshal([]byte(body), &a) != nil || len(a.Repos) != 1 || a.Repos[0].Repo != "acme/app" {
		t.Errorf("account digest: %d %s", code, body)
	}
	if code, _ := call(agenttoken.Claims{Kind: agenttoken.KindWorker, ID: 1, Repos: []string{"acme/app"}, Owned: true}, ""); code != http.StatusForbidden {
		t.Errorf("a repository's own key: %d", code)
	}
}

// The digest counts what Today counts (#5650): Needs you is Today's own
// number, Tasks ready is Today's, the lines use Today's plain words, and
// the page links back to Today.
func TestDigestMatchesToday(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Ready: 4,
		Held: []heldRow{{Ref: "#9", Title: "t", Why: "its Paths line can't be read"}},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: "waiting_not_task", Ref: "#7", Why: "#7 isn't a task yet: add the task label."}}, {Item: stuck.Item{Kind: "needs_answer", Ref: "#8", Why: "#8 has a question for you."}},
			// Tests that fail at random hold no work: neither list has them.
			{Item: stuck.Item{Kind: stuck.FlakyTest, Ref: "TestRace", Why: "why", Copy: "task"}}, {Item: stuck.Item{Kind: stuck.FlakyTest, Ref: "TestB", Why: "why", Fix: "Being fixed: #4"}, OnIt: true}},
	}
	d.Over.ForYou = []overviewPull{{Number: 5, Link: "https://example.test/5", Needs: "waits for your approval"}}
	d.Waiting = len(d.Over.ForYou) + d.heldItem() + len(d.Reached) + d.stuckNeedsYou()
	_, app, _, _, _, _ := digestSite(t)
	stuckNow, needs := app.digestLines("acme/app", d)
	if len(needs) != d.Waiting || len(stuckNow) != 2 {
		t.Fatalf("Needs you has %d lines, Today counts %d; stuck %d", len(needs), d.Waiting, len(stuckNow))
	}
	for _, l := range append(stuckNow, needs...) {
		if strings.Contains(l.Text, "waiting_not_task") || strings.Contains(l.Text, "needs_answer") || strings.Contains(l.Text, "waiting not task") || strings.Contains(l.Text, "needs answer") {
			t.Errorf("raw code on a line: %q", l.Text)
		}
	}
}

// The digest's numbers come from the cards Today shows, read the same way.
func TestDigestFactsUseTodayCards(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := digestSite(t)
	now := time.Date(2026, 11, 17, 20, 30, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	ctx := context.Background()
	f := app.digestFacts(ctx, "acme/app", now.Add(-24*time.Hour), now, false, false)
	d, ok := app.digestCards(ctx, "acme/app")
	if !ok {
		t.Fatalf("no cards; unread %v", f.Unread)
	}
	if f.TasksReady != d.Ready || len(f.NeedsYou) != d.Waiting {
		t.Errorf("digest says %d ready and %d needing you, Today %d and %d", f.TasksReady, len(f.NeedsYou), d.Ready, d.Waiting)
	}
}

func TestDigestPageLinksBackToToday(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	withMyRepos(t, app)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until}
	}
	if code, page := get(t, c, srv.URL+"/r/acme/app/digest"); code != http.StatusOK || !strings.Contains(page, `<a href="/r/acme/app">Back to acme/app Today</a>`) {
		t.Errorf("no way back: %d %s", code, page)
	}
}

// The digest page says "1 idea", shows the short version and no
// suggestion line that leads nowhere (#542).
func TestDigestPageLinesLeadSomewhere(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := digestSite(t)
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until, Running: "0123456789abcdef0123456789abcdef01234567",
			Improvements: &digest.Improvements{Ideas: 1},
			Week: &digest.Week{Numbers: []stats.WeekRow{{Label: "Pull requests merged", This: "6", Last: "4"}},
				Suggestions: []digest.WeekSuggestion{{Sentence: "Turn on routing.", Action: stats.NotAvailable}}}}
	}
	code, page := getHX(t, c, srv.URL+"/r/acme/app/digest/part")
	if code != http.StatusOK || !strings.Contains(page, "Turn on routing.") {
		t.Fatalf("page: %d %s", code, page)
	}
	if !strings.Contains(page, "Improvements: 1 idea, 0 accepted, 0 not taken") || strings.Contains(page, "1 ideas") {
		t.Errorf("page should say 1 idea: %s", page)
	}
	if strings.Contains(page, stats.NotAvailable) {
		t.Errorf("page shows a line that leads nowhere: %s", page)
	}
	if !strings.Contains(page, "Mergepace version: <code>0123456</code>") {
		t.Errorf("page should show the short version: %s", page)
	}
}
