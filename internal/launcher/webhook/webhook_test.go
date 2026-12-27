package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/pipetest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/launcher"
)

const secret = "whsec_test_8f2c"

var fixedNow = time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)

// resolver answers every lookup with one address.
type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// got is what the test server received.
type got struct {
	mu     sync.Mutex
	body   []byte
	header http.Header
	n      int
}

// record answers with h after noting what the request held.
func (g *got) record(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.body, g.header = b, r.Header.Clone()
		g.n++
		g.mu.Unlock()
		h(w, r)
	}
}

// setupPipe is setup with no network: the server answers over an in-memory
// pipe, so the test can run in a synctest bubble (create it inside) and its
// time limits use fake time.
func setupPipe(t *testing.T, h http.HandlerFunc) (*Kind, launcher.Launcher, *got) {
	t.Helper()
	g := &got{}
	srv := pipetest.New(t, g.record(h))
	k := &Kind{
		HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Transport()},
		Now:  func() time.Time { return fixedNow },
	}
	l := launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: "https://example.com/hook"}
	return k, l, g
}

// setup starts a TLS server answering with h, and a Kind that reaches it
// as https://example.com:<port>/hook (its certificate's name): the
// loopback address is allowed only through safehttp's test-only option.
func setup(t *testing.T, h http.HandlerFunc) (*Kind, launcher.Launcher, *got) {
	t.Helper()
	g := &got{}
	srv := httptest.NewTLSServer(g.record(h))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	k := &Kind{
		HTTP: &safehttp.Client{
			TLS:       &tls.Config{RootCAs: pool},
			Resolver:  resolver{ap.Addr()},
			AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() },
		},
		Now: func() time.Time { return fixedNow },
	}
	l := launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: "https://example.com:" + u.Port() + "/hook"}
	return k, l, g
}

func request() launcher.Request {
	return launcher.Request{Repo: "acme/app", Role: launcher.RoleBuilder, Reason: "2 free tasks\nin acme/app.", StartID: "s-7f3c01a9b2"}
}

func TestKindBasics(t *testing.T) {
	k := &Kind{}
	if k.Name() != "webhook" || k.PastedSecret() || k.HourlyLimit() != 0 {
		t.Fatalf("Name %q, PastedSecret %v, HourlyLimit %d", k.Name(), k.PastedSecret(), k.HourlyLimit())
	}
}

func TestCheckURL(t *testing.T) {
	k := &Kind{}
	good := []string{
		"https://example.com/start",
		"https://hooks.example.com:8443/a/b?x=1",
		"https://8.8.8.8/hook",
		"https://[2606:4700:4700::1111]/hook",
		"HTTPS://example.com/start",
		"https://example.com:65535/start",
		"https://3com.example/start",
		"https://a1.example.co/start",
	}
	for _, u := range good {
		if err := k.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok", u, err)
		}
	}
	bad := map[string]string{
		"http://example.com/start":       "https://",
		"ftp://example.com/x":            "https://",
		"example.com/start":              "https://",
		"https:///start":                 "no host",
		"https://user:pw@example.com/x":  "user name",
		"https://example.com/x#frag":     "#part",
		"https://example.com/x#":         "#part",
		"https://127.0.0.1/hook":         "private or local",
		"https://10.0.0.8/hook":          "private or local",
		"https://[::1]/hook":             "private or local",
		"https://[::ffff:192.168.1.1]/x": "private or local",
		"https://100.64.1.1/x":           "private or local",
		"https://169.254.169.254/latest": "private or local",
		"https://localhost/hook":         "localhost",
		"https://api.localhost./hook":    "localhost",
		"https://example.com/a b":        "space",
		"https://example.com/a\nb":       "line break",
		"https://exa mple.com/":          "space",
		"https://example.com/%zz\x7f":    "invisible",
		"https://127.1/hook":             "short or unusual form",
		"https://2130706433/hook":        "short or unusual form",
		"https://0x7f.0.0.1/hook":        "short or unusual form",
		"https://0x7f000001/hook":        "short or unusual form",
		"https://10.1/hook":              "short or unusual form",
		"https://example.com:0/hook":     "port",
		"https://example.com:65536/hook": "port",
		"https://example.com:99999/hook": "port",
		"https://0xdead.example.com/x":   "short or unusual form",
		"https://a.0x0.example.com/x":    "short or unusual form",
		"https://0x.example.com/x":       "short or unusual form", // inet_aton reads "0x" as 0
	}
	for _, u := range []string{"https://0xide.example.com/hook", "https://0xbeefy.example.com/x"} {
		if err := k.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok: only a whole hex label looks like an address", u, err)
		}
	}
	for u, want := range bad {
		err := k.CheckURL(u)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckURL(%q) = %v, want an error about %q", u, err, want)
		}
	}
}

// #1810: a launcher on a private address the server's operator allows
// (outbound.allow) is accepted at save, as its calls would be; every other
// private address is still refused. Not parallel: it sets the server's
// outbound rules, which every Client without its own reads.
func TestCheckURLFollowsTheServersAllowList(t *testing.T) {
	o, err := safehttp.ParseOutbound([]string{"10.20.0.0/16", "fd00::5"}, "")
	if err != nil {
		t.Fatal(err)
	}
	safehttp.SetOutbound(o)
	t.Cleanup(func() { safehttp.SetOutbound(safehttp.Outbound{}) })

	k := &Kind{}
	for _, u := range []string{"https://10.20.3.4/hook", "https://[fd00::5]:8443/hook", "https://[::ffff:10.20.0.1]/x"} {
		if err := k.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok: the operator allows it", u, err)
		}
	}
	for _, u := range []string{"https://10.21.0.1/hook", "https://127.0.0.1/hook", "https://[fd00::6]/hook", "https://169.254.169.254/latest"} {
		err := k.CheckURL(u)
		if err == nil || !strings.Contains(err.Error(), "ask whoever runs this Mergepace server to allow it") {
			t.Errorf("CheckURL(%q) = %v, want refused with the next step", u, err)
		}
	}

	// Nothing set: exactly as before.
	safehttp.SetOutbound(safehttp.Outbound{})
	if err := k.CheckURL("https://10.20.3.4/hook"); err == nil {
		t.Error("a private address is accepted with no allow list")
	}
}

// #2745: a launcher at localhost is accepted at save only when the server's
// operator lists that name in outbound.allow, as its calls would allow it.
// Not parallel: it sets the server's outbound rules.
func TestCheckURLLocalhostFollowsTheServersAllowList(t *testing.T) {
	t.Cleanup(func() { safehttp.SetOutbound(safehttp.Outbound{}) })
	k := &Kind{}
	const refused = "The URL points to this computer (localhost); give a public address, or ask whoever runs this Mergepace server to allow it."

	// Nothing set: refused as before.
	safehttp.SetOutbound(safehttp.Outbound{})
	for _, u := range []string{"https://localhost/hook", "https://app.localhost:8443/hook"} {
		if err := k.CheckURL(u); err == nil || err.Error() != refused {
			t.Errorf("CheckURL(%q) = %v, want %q", u, err, refused)
		}
	}

	// An allow list without the name: still refused.
	o, err := safehttp.ParseOutbound([]string{"127.0.0.1", "10.0.0.0/8"}, "")
	if err != nil {
		t.Fatal(err)
	}
	safehttp.SetOutbound(o)
	if err := k.CheckURL("https://localhost/hook"); err == nil || err.Error() != refused {
		t.Errorf("CheckURL(localhost) = %v, want refused: only the address is listed, not the name", err)
	}

	// The name listed: that name is accepted, other .localhost names aren't.
	o, err = safehttp.ParseOutbound([]string{"localhost"}, "")
	if err != nil {
		t.Fatal(err)
	}
	safehttp.SetOutbound(o)
	for _, u := range []string{"https://localhost/hook", "https://LOCALHOST.:8443/hook"} {
		if err := k.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want ok: the operator lists localhost", u, err)
		}
	}
	if err := k.CheckURL("https://app.localhost/hook"); err == nil || err.Error() != refused {
		t.Errorf("CheckURL(app.localhost) = %v, want refused: only localhost is listed", err)
	}
}

func TestBodyAndSignature(t *testing.T) {
	k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
	out, err := k.Start(context.Background(), l, secret, request())
	if err != nil || out.Result != launcher.ResultSent {
		t.Fatalf("Start: %+v %v", out, err)
	}
	if !strings.Contains(out.Detail, "202") {
		t.Errorf("Detail %q should say 202", out.Detail)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	want := `{"repo":"acme/app","role":"builder","reason":"2 free tasks in acme/app.","start_id":"s-7f3c01a9b2","sent_at":"2026-11-01T07:30:00Z"}`
	if string(g.body) != want {
		t.Fatalf("body\n got %s\nwant %s", g.body, want)
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(g.body)
	if sig := g.header.Get("X-Mergepace-Signature"); sig != "sha256="+hex.EncodeToString(m.Sum(nil)) {
		t.Fatalf("signature %q doesn't match a fresh HMAC of the body", sig)
	}
	if ct := g.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type %q", ct)
	}
	if ua := g.header.Get("User-Agent"); !strings.Contains(ua, "Mergepace") {
		t.Errorf("User-Agent %q should name Mergepace", ua)
	}
	if strings.Contains(g.header.Get("X-Mergepace-Signature"), secret) || strings.Contains(string(g.body), secret) {
		t.Fatal("the secret itself was sent")
	}
}

// #2436: every role the launcher package knows is sent, planner included,
// not only builder and reviewer.
func TestEveryKnownRoleIsSent(t *testing.T) {
	t.Parallel()
	for _, role := range []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner} {
		k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
		l.Role = role
		req := request()
		req.Role = role
		out, err := k.Start(context.Background(), l, secret, req)
		if err != nil || out.Result != launcher.ResultSent {
			t.Fatalf("%s: Start = %+v, %v", role, out, err)
		}
		g.mu.Lock()
		body := string(g.body)
		g.mu.Unlock()
		if !strings.Contains(body, `"role":"`+string(role)+`"`) {
			t.Fatalf("%s: body %s", role, body)
		}
	}
}

func TestTaskAndPROnlyWhenSet(t *testing.T) {
	k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) {})
	req := request()
	req.Role = launcher.RoleReviewer
	req.Task, req.PR = "#42", 117
	if out, err := k.Start(context.Background(), l, secret, req); err != nil || out.Result != launcher.ResultSent {
		t.Fatalf("Start: %+v %v", out, err)
	}
	g.mu.Lock()
	body := g.body
	g.mu.Unlock()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if m["role"] != "reviewer" || m["task"] != "#42" || m["pr"] != float64(117) {
		t.Fatalf("body %s", body)
	}
	if Sign(secret, body) != g.header.Get("X-Mergepace-Signature") {
		t.Fatal("Sign doesn't match the header")
	}

	// Without them, the keys aren't there at all.
	if _, err := k.Start(context.Background(), l, secret, request()); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	body = g.body
	g.mu.Unlock()
	m = nil
	json.Unmarshal(body, &m)
	if _, ok := m["task"]; ok {
		t.Errorf("task sent when not set: %s", body)
	}
	if _, ok := m["pr"]; ok {
		t.Errorf("pr sent when not set: %s", body)
	}
}

func TestAnswers(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		result  launcher.Result
		wait    time.Duration
		detail  string
	}{
		{"200", func(w http.ResponseWriter, r *http.Request) {}, launcher.ResultSent, 0, "200"},
		{"204", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }, launcher.ResultSent, 0, "204"},
		{"429 with seconds", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
		}, launcher.ResultLimited, 2 * time.Minute, "waits 2 minutes before"},
		{"429 with a date", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", fixedNow.Add(10*time.Minute).Format(http.TimeFormat))
			w.WriteHeader(429)
		}, launcher.ResultLimited, 10 * time.Minute, "waits 10 minutes before"},
		{"429 with a rate-limit reset", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(fixedNow.Add(5*time.Minute).Unix(), 10))
			w.WriteHeader(429)
		}, launcher.ResultLimited, 5 * time.Minute, "waits 5 minutes before"},
		{"429 without Retry-After", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }, launcher.ResultLimited, time.Hour, "answered 429 (too many starts); Mergepace waits 1 hour before"},
		{"429 with nonsense", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "soon")
			w.WriteHeader(429)
		}, launcher.ResultLimited, time.Hour, "429"},
		{"429 for a year", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "31536000")
			w.WriteHeader(429)
		}, launcher.ResultLimited, 24 * time.Hour, "waits 24 hours before"},
		{"500", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, "BODY-WITH-DETAILS")
		}, launcher.ResultFailed, 0, "500"},
		{"500 with a reason", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, `{"error":"queue_full"}`)
		}, launcher.ResultFailed, 0, "answered 500 (queue_full)."},
		{"401", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }, launcher.ResultFailed, 0, "signing secret"},
		{"404", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }, launcher.ResultFailed, 0, "404"},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.net/elsewhere", http.StatusFound)
		}, launcher.ResultFailed, 0, "The URL redirects; give the final address."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, l, g := setup(t, c.handler)
			out, _ := k.Start(context.Background(), l, secret, request())
			if out.Result != c.result || out.RetryAfter != c.wait || !strings.Contains(out.Detail, c.detail) {
				t.Fatalf("got %+v, want %s wait %s detail containing %q", out, c.result, c.wait, c.detail)
			}
			if strings.Contains(out.Detail, "BODY-WITH-DETAILS") || strings.Contains(out.Detail, "/hook") {
				t.Fatalf("Detail shows the answer's body or the URL's path: %q", out.Detail)
			}
			g.mu.Lock()
			n := g.n
			g.mu.Unlock()
			if n != 1 {
				t.Fatalf("the server got %d requests, want 1", n)
			}
		})
	}
}

// A 2xx answer with a body far over 4 KB, or one that never ends, is still
// sent, promptly: with the kind's own client (no Client set, as here), only
// the first 4 KB (maxBody) are read. A Client passed in reads up to its own
// MaxBody.
func TestLongAnswerBodyIsSentPromptly(t *testing.T) {
	for _, endless := range []bool{false, true} {
		release := make(chan struct{})
		k, l, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			chunk := []byte(strings.Repeat("x", 1<<10))
			for i := 0; endless || i < 1<<10; i++ { // 1 MB, or never ending
				if _, err := w.Write(chunk); err != nil {
					panic(http.ErrAbortHandler)
				}
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				select {
				case <-release:
					panic(http.ErrAbortHandler)
				case <-r.Context().Done():
					panic(http.ErrAbortHandler)
				default:
				}
			}
		})
		k.HTTP.Timeout = 5 * time.Second
		start := time.Now()
		out, err := k.Start(context.Background(), l, secret, request())
		took := time.Since(start)
		close(release)
		if err != nil || out.Result != launcher.ResultSent {
			t.Fatalf("endless %v: got %+v %v, want sent", endless, out, err)
		}
		if took > 2*time.Second {
			t.Fatalf("endless %v: Start took %v, want it to stop reading after 4 KB (its own client's maxBody)", endless, took)
		}
	}
}

func TestTimeoutIsPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		k, l, _ := setupPipe(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
				// Abort so the client can never get a clean answer.
				panic(http.ErrAbortHandler)
			}
		})
		defer close(release)
		k.HTTP.Timeout = 300 * time.Millisecond
		out, err := k.Start(context.Background(), l, secret, request())
		if out.Result != launcher.ResultPending || err == nil || !strings.Contains(out.Detail, "may have started") {
			t.Fatalf("got %+v %v, want pending", out, err)
		}
	})
}

// The time in Detail is the one that ran out: the caller's deadline when it
// is shorter than the client's limit, written in words.
func TestTimeoutNamesTheCallersShorterDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		k, l, _ := setupPipe(t, func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			panic(http.ErrAbortHandler) // never a clean answer after the client gives up
		})
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		out, err := k.Start(ctx, l, secret, request())
		if out.Result != launcher.ResultPending || err == nil || !strings.Contains(out.Detail, "didn't answer within 1 second;") {
			t.Fatalf("got %+v %v, want pending within 1 second", out, err)
		}
	})
}

// A refused connection is failed: nothing was sent, so starting again is
// safe.
func TestRefusedConnectionIsFailed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close() // nothing listens there now
	k := &Kind{HTTP: &safehttp.Client{
		Resolver:  resolver{netip.MustParseAddr("127.0.0.1")},
		AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() },
	}}
	l := launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: "https://example.com:" + strconv.Itoa(port) + "/hook"}
	out, err := k.Start(context.Background(), l, secret, request())
	var se *safehttp.Error
	if out.Result != launcher.ResultFailed || !errors.As(err, &se) || se.Sent {
		t.Fatalf("got %+v %v, want failed with nothing sent", out, err)
	}
	if !strings.Contains(out.Detail, "nothing was sent") {
		t.Fatalf("Detail %q should say nothing was sent", out.Detail)
	}
}

// A caller that gives up after the webhook received the request gets
// pending: the agent may have started.
func TestCancelledAfterSendingIsPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		arrived := make(chan struct{})
		var once sync.Once
		k, l, g := setupPipe(t, func(w http.ResponseWriter, r *http.Request) {
			once.Do(func() { close(arrived) })
			<-r.Context().Done()
			panic(http.ErrAbortHandler) // never a clean answer after the client gives up
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			<-arrived
			// The webhook has the whole body: once every goroutine is
			// blocked the client has noted that it finished writing; give up.
			synctest.Wait()
			cancel()
		}()
		out, err := k.Start(ctx, l, secret, request())
		if out.Result != launcher.ResultPending || err == nil || !strings.Contains(out.Detail, "may have started") {
			t.Fatalf("got %+v %v, want pending", out, err)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.n != 1 {
			t.Fatalf("the server got %d requests, want 1", g.n)
		}
	})
}

func TestInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		300 * time.Millisecond:                "less than a second",
		time.Second:                           "1 second",
		10 * time.Second:                      "10 seconds",
		1200 * time.Millisecond:               "1 second",
		2 * time.Minute:                       "2 minutes",
		time.Hour:                             "1 hour",
		90 * time.Minute:                      "1 hour 30 minutes",
		24 * time.Hour:                        "24 hours",
		time.Hour + time.Minute + time.Second: "1 hour 1 minute 1 second",
	} {
		if got := inWords(d); got != want {
			t.Errorf("inWords(%s) = %q, want %q", d, got, want)
		}
	}
}

// A connection closed after the webhook read the whole request is pending:
// the agent may have started, so it must not be started again.
func TestConnectionClosedAfterSendingIsPending(t *testing.T) {
	k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close()
	})
	for i := 0; i < 20; i++ {
		out, err := k.Start(context.Background(), l, secret, request())
		if out.Result != launcher.ResultPending || err == nil || !strings.Contains(out.Detail, "may have started") {
			t.Fatalf("try %d: got %+v %v, want pending", i, out, err)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n != 20 {
		t.Fatalf("the server got %d requests, want 20 (one per start, no retries)", g.n)
	}
}

func TestNothingSentWithoutAGoodSetup(t *testing.T) {
	k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) {})
	if out, err := k.Start(context.Background(), l, "", request()); out.Result != launcher.ResultFailed || err == nil {
		t.Errorf("no secret: %+v %v", out, err)
	}
	bad := l
	bad.URL = "http://example.com/hook"
	if out, err := k.Start(context.Background(), bad, secret, request()); out.Result != launcher.ResultFailed || err == nil {
		t.Errorf("http URL: %+v %v", out, err)
	}
	req := request()
	req.StartID = ""
	if out, err := k.Start(context.Background(), l, secret, req); out.Result != launcher.ResultFailed || err == nil {
		t.Errorf("no start ID: %+v %v", out, err)
	}
	for _, role := range []launcher.Role{"", "admin"} {
		req := request()
		req.Role = role
		if out, err := k.Start(context.Background(), l, secret, req); out.Result != launcher.ResultFailed || err == nil {
			t.Errorf("role %q: %+v %v", role, out, err)
		}
	}
	// A host that resolves to a private address is refused before sending.
	k.HTTP.AllowAddr = nil
	out, err := k.Start(context.Background(), l, secret, request())
	if out.Result != launcher.ResultFailed || !errors.Is(err, safehttp.ErrBlocked) {
		t.Errorf("private address: %+v %v", out, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n != 0 {
		t.Fatalf("the server got %d requests", g.n)
	}
}

func TestRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"":     time.Hour,
		"0":    time.Hour,
		"-5":   time.Hour,
		"1":    time.Second,
		"3600": time.Hour,
		fixedNow.Add(-time.Minute).Format(http.TimeFormat): time.Hour,
	} {
		if got := retryAfter(http.Header{"Retry-After": {v}}, fixedNow); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", v, got, want)
		}
	}
}

// The kind describes itself on the integrations base, and its signature
// is the shared one.
func TestSpec(t *testing.T) {
	k := &Kind{}
	s := k.Spec()
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Name != k.Name() || s.Area != integration.AreaLauncher || s.Docs != "docs/launchers/webhook.md" {
		t.Fatalf("spec %+v", s)
	}
	if len(s.Secrets) != 1 || !s.Secrets[0].Made || k.PastedSecret() {
		t.Fatalf("the signing secret is made by Mergepace: %+v", s.Secrets)
	}
	if len(s.Options) != 1 || s.Options[0].Validate("https://example.com/start") != nil || s.Options[0].Validate("https://127.0.0.1/") == nil {
		t.Fatalf("the URL option checks like CheckURL: %+v", s.Options)
	}
	if got := Sign("s3cret", []byte("{}")); got != sign.Sign([]byte("s3cret"), []byte("{}")) {
		t.Fatalf("Sign = %s, not the shared signature", got)
	}
}

// The Spec lists the webhook's steps (docs/design/ui, "Add an agent",
// other ways): the address, the roles, the secret shown once, the test.
func TestSteps(t *testing.T) {
	t.Parallel()
	st := (&Kind{}).Spec().Steps
	if len(st) != 4 {
		t.Fatalf("%d steps, want 4: %+v", len(st), st)
	}
	if strings.Join(st[0].Fills, ",") != "url" {
		t.Errorf("step 1 fills the address: %+v", st[0])
	}
	if len(st[1].Picks) != 1 || st[1].Picks[0] != integration.PickRoles {
		t.Errorf("step 2 picks the roles: %+v", st[1])
	}
	if st[2].ShowsOnce != "signing_secret" || st[2].Copy != "" {
		t.Errorf("step 3 shows the signing secret once and offers nothing else to copy: %+v", st[2])
	}
	if st[3].Test == nil || st[3].Test.Failed == "" || st[3].Test.NoCallBack == "" {
		t.Errorf("step 4 tests: %+v", st[3])
	}
}

// #4849: the launcher's URL goes through the shared public https check, and
// each refusal names the URL, gives the launcher's example and says what to
// do next, as a sentence.
func TestCheckURLSaysWhatToDoNext(t *testing.T) {
	t.Parallel()
	k := &Kind{}
	for raw, want := range map[string]string{
		"http://example.com/start":   "Give the full https:// address, e.g. https://example.com/start.",
		"https:///start":             "The URL has no host name; give the full https:// address, e.g. https://example.com/start.",
		"https://10.0.0.8/hook":      "The URL points to a private or local address (10.0.0.8); give a public address, or ask whoever runs this Mergepace server to allow it.",
		"https://u:p@example.com/x":  "Take the user name and password out of the URL, so it reads like https://example.com/start.",
		"https://example.com:0/hook": "The URL's port must be a number from 1 to 65535; check the part after the colon.",
	} {
		if err := k.CheckURL(raw); err == nil || err.Error() != want {
			t.Errorf("CheckURL(%q) = %v, want %q", raw, err, want)
		}
	}
}
