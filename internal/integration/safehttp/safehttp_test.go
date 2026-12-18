package safehttp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestPublic(t *testing.T) {
	refused := []string{
		"10.0.0.1", "172.16.5.4", "192.168.1.1", // private
		"127.0.0.1", "127.255.255.254", "::1", // loopback
		"169.254.169.254", "fe80::1", // link-local
		"224.0.0.1", "239.1.2.3", "ff02::1", "ff05::2", "ff01::1", // multicast
		"0.0.0.0", "::", "0.1.2.3", // unspecified, "this network"
		"100.64.0.1", "100.127.255.254", // carrier-grade NAT
		"fc00::1", "fd12:3456::1", // unique local
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", // IPv4 inside IPv6
		"::127.0.0.1",                    // IPv4-compatible
		"64:ff9b::a00:1", "64:ff9b:1::1", // NAT64
		"2002:a00:1::1", "2001:0:a00:1::1", // 6to4, Teredo
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1", // documentation
		"198.18.0.1", "192.0.0.1", "240.0.0.1", "255.255.255.255", "100::1", "fec0::1",
		"192.88.99.1",                       // 6to4 relay anycast
		"::ffff:0:a00:1", "::ffff:0:7f00:1", // SIIT (IPv4-translated): not IPv4-mapped
		"::1:0:0:0:1", "1::1", "4000::1", "e000::1", // outside 2000::/3
		"3fff::1", "5f00::1", // documentation, segment routing
		"2001:2::1", "2001:10::1", "2001:20::1", // benchmarking, ORCHID, ORCHIDv2
	}
	for _, s := range refused {
		if Public(netip.MustParseAddr(s)) {
			t.Errorf("Public(%s) = true, want false", s)
		}
	}
	if Public(netip.Addr{}) {
		t.Error("the zero address counts as public")
	}
	if Public(netip.MustParseAddr("fe80::1%eth0")) {
		t.Error("an address with a zone counts as public")
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "140.82.112.3", "100.128.0.1", "::ffff:8.8.8.8", "2606:4700:4700::1111", "2a00:1450:4001::200e"} {
		if !Public(netip.MustParseAddr(s)) {
			t.Errorf("Public(%s) = false, want true", s)
		}
	}
}

// fakeResolver answers from a list, one answer per lookup (the last one
// repeats), and counts lookups.
type fakeResolver struct {
	mu      sync.Mutex
	answers [][]netip.Addr
	calls   int
}

func (f *fakeResolver) LookupNetIP(_ context.Context, _, _ string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls
	f.calls++
	if i >= len(f.answers) {
		i = len(f.answers) - 1
	}
	if i < 0 {
		return nil, errors.New("no such host")
	}
	return f.answers[i], nil
}

func (f *fakeResolver) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func addrs(ss ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// testServer starts a TLS server and a Client that trusts it and allows
// only its loopback address (the test-only option). The server's
// certificate is for example.com and 127.0.0.1.
func testServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Client, string) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	c := &Client{
		TLS:       &tls.Config{RootCAs: pool},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() },
	}
	return srv, c, u.Port()
}

func post(t *testing.T, c *Client, rawURL string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, rawURL, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

func TestRefusedAddressesSendNothing(t *testing.T) {
	var hits atomic.Int32
	_, c, port := testServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	c.AllowAddr = nil // the real rule: loopback is refused
	for _, host := range []string{"127.0.0.1", "[::1]", "[::ffff:127.0.0.1]", "169.254.169.254", "10.0.0.1", "100.64.0.1", "0.0.0.0", "[::]", "[fe80::1%25eth0]"} {
		_, err := post(t, c, "https://"+host+":"+port+"/hook")
		var e *Error
		if !errors.Is(err, ErrBlocked) || !errors.As(err, &e) || e.Sent {
			t.Errorf("%s: err = %v, want ErrBlocked and nothing sent", host, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the server got %d requests", n)
	}
}

func TestHostResolvingToAPrivateAddress(t *testing.T) {
	var hits atomic.Int32
	_, c, port := testServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	cases := map[string][]netip.Addr{
		"private":             addrs("10.1.2.3"),
		"loopback":            addrs("127.0.0.1"),
		"mapped":              addrs("::ffff:192.168.0.1"),
		"public then private": addrs("8.8.8.8", "10.0.0.1"),
		"cloud metadata":      addrs("169.254.169.254"),
	}
	for name, answer := range cases {
		c.AllowAddr = nil
		c.Resolver = &fakeResolver{answers: [][]netip.Addr{answer}}
		_, err := post(t, c, "https://example.com:"+port+"/hook")
		if !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: err = %v, want ErrBlocked", name, err)
		} else if !strings.Contains(err.Error(), "example.com") || strings.Contains(err.Error(), "/hook") {
			t.Errorf("%s: message %q should name the host and never the path", name, err)
		}
		// The resolved address is never shown: on a shared server it would
		// reveal the server's own DNS answers.
		for _, a := range answer {
			if strings.Contains(err.Error(), a.String()) || strings.Contains(err.Error(), a.Unmap().String()) {
				t.Errorf("%s: message %q shows the resolved address %s", name, err, a)
			}
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the server got %d requests", n)
	}
}

func TestUnknownHost(t *testing.T) {
	c := &Client{Resolver: &fakeResolver{}}
	_, err := post(t, c, "https://nowhere.example/hook?token=s3cret")
	var e *Error
	if !errors.As(err, &e) || e.Sent || !strings.Contains(err.Error(), "Couldn't find the host nowhere.example") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}

// The dial uses the first lookup's answer: a second lookup that would
// point somewhere else is never made.
func TestDialUsesTheFirstAnswer(t *testing.T) {
	var gotHost string
	srv, c, port := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		io.WriteString(w, "ok")
	})
	ap := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "https://"))
	res := &fakeResolver{answers: [][]netip.Addr{{ap.Addr()}, addrs("10.9.9.9")}}
	c.Resolver = res
	resp, err := post(t, c, "https://example.com:"+port+"/hook")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("answer %d %q", resp.StatusCode, body)
	}
	if n := res.count(); n != 1 {
		t.Fatalf("%d lookups, want exactly 1", n)
	}
	if gotHost != "example.com:"+port {
		t.Fatalf("Host header %q, want the original host", gotHost)
	}
}

// A host whose first answer can't be reached (an IPv6 address on a server
// with no IPv6 route, say) is reached through its next checked answer.
func TestNextAnswerWhenTheFirstWontConnect(t *testing.T) {
	var calls atomic.Int32
	srv, c, port := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, "ok")
	})
	ap := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "https://"))
	// 127.0.0.2 is loopback but nothing listens there on this port: the
	// server is bound to 127.0.0.1 only.
	dead := netip.MustParseAddr("127.0.0.2")
	c.AllowAddr = func(a netip.Addr) bool { return a == ap.Addr() || a == dead }
	res := &fakeResolver{answers: [][]netip.Addr{{dead, ap.Addr()}}}
	c.Resolver = res
	resp, err := post(t, c, "https://example.com:"+port+"/hook")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "ok" {
		t.Fatalf("answer %d %q", resp.StatusCode, body)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("the server got %d requests, want 1", n)
	}
	if n := res.count(); n != 1 {
		t.Fatalf("%d lookups, want exactly 1", n)
	}
}

// An address that never answers (packets dropped, a broken AAAA record)
// uses only its share of the time limit, so the next address is still
// tried and reached.
func TestNextAnswerWhenTheFirstNeverAnswers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, base, l := pipeServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "ok")
		})
		loop := netip.MustParseAddr("127.0.0.1")
		silent := netip.MustParseAddr("127.0.0.2")
		c.AllowAddr = func(a netip.Addr) bool { return a == loop || a == silent }
		c.Resolver = &fakeResolver{answers: [][]netip.Addr{{silent, loop}}}
		c.Timeout = 2 * time.Second
		var waited atomic.Int64
		c.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			if strings.HasPrefix(address, silent.String()+":") {
				start := time.Now()
				<-ctx.Done() // never answers
				waited.Store(int64(time.Since(start)))
				return nil, ctx.Err()
			}
			return l.DialContext(ctx, network, address)
		}
		start := time.Now()
		resp, err := post(t, c, base+"/hook")
		if err != nil {
			t.Fatalf("err = %v, want the second address reached", err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "ok" {
			t.Fatalf("answer %d %q", resp.StatusCode, body)
		}
		// Two addresses and 2 seconds: the silent one gets about 1 second.
		if w := time.Duration(waited.Load()); w < 500*time.Millisecond || w > 1500*time.Millisecond {
			t.Fatalf("the silent address took %v, want about half the time limit", w)
		}
		if d := time.Since(start); d > 1900*time.Millisecond {
			t.Fatalf("the call took %v, want well under the 2 second limit", d)
		}
	})
}

// One address's share is at most 3 seconds while others are left, and the
// last address gets all the time left.
func TestAttemptShare(t *testing.T) {
	deadline := time.Now().Add(10 * time.Second)
	for _, tc := range []struct {
		left     int
		min, max time.Duration
	}{
		{left: 2, min: 2900 * time.Millisecond, max: 3 * time.Second}, // capped
		{left: 4, min: 2400 * time.Millisecond, max: 2500 * time.Millisecond},
		{left: 1, min: 9 * time.Second, max: 10 * time.Second}, // the rest
	} {
		actx, acancel := attemptContext(context.Background(), deadline, tc.left)
		dl, ok := actx.Deadline()
		acancel()
		if !ok {
			t.Fatalf("left %d: no deadline", tc.left)
		}
		if d := time.Until(dl); d < tc.min || d > tc.max {
			t.Fatalf("left %d: share %v, want %v to %v", tc.left, d, tc.min, tc.max)
		}
	}
}

// When no answer connects, nothing was sent.
func TestNoAnswerConnects(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens there now
	c := &Client{
		AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() },
		Resolver:  &fakeResolver{answers: [][]netip.Addr{addrs("127.0.0.2", "127.0.0.1")}},
	}
	_, err = post(t, c, "https://example.com:"+strconv.Itoa(port)+"/hook")
	var e *Error
	if !errors.As(err, &e) || e.Sent || e.Timeout {
		t.Fatalf("err = %v, want nothing sent and no timeout", err)
	}
	if !strings.Contains(e.Error(), "Couldn't connect to example.com") {
		t.Fatalf("message %q", e.Error())
	}
}

func TestNoRedirects(t *testing.T) {
	var followed atomic.Int32
	srv, c, _ := testServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Add(1)
			return
		}
		code, _ := strconv.Atoi(r.URL.Query().Get("code"))
		http.Redirect(w, r, "/other", code)
	})
	for _, code := range []int{301, 302, 303, 307, 308} {
		_, err := post(t, c, srv.URL+"/hook?code="+strconv.Itoa(code))
		var e *Error
		if !errors.Is(err, ErrRedirect) || err.Error() != "The URL redirects; give the final address." || !errors.As(err, &e) {
			t.Errorf("%d: err = %v, want ErrRedirect", code, err)
		}
	}
	if followed.Load() != 0 {
		t.Fatal("a redirect was followed")
	}
}

func TestOnlyHTTPS(t *testing.T) {
	c := &Client{}
	for _, raw := range []string{"http://example.com/hook", "ftp://example.com/x"} {
		if _, err := post(t, c, raw); err == nil || !strings.Contains(err.Error(), "https://") {
			t.Errorf("%s: err = %v", raw, err)
		}
	}
	if _, err := post(t, c, "https://user:pw@example.com/hook"); err == nil || !strings.Contains(err.Error(), "user name") {
		t.Errorf("user info: err = %v", err)
	}
}

func TestTimeoutAfterSending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var got atomic.Int32
		c, base, _ := pipeServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			got.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
				// Abort so the client can never get a clean answer.
				panic(http.ErrAbortHandler)
			}
		})
		defer close(release)
		c.Timeout = 2 * time.Second
		start := time.Now()
		_, err := post(t, c, base+"/hook")
		var e *Error
		if !errors.As(err, &e) || !e.Sent || !e.Timeout {
			t.Fatalf("err = %#v, want a timeout after sending", err)
		}
		if d := time.Since(start); d != 2*time.Second { // fake time: exactly the limit
			t.Fatalf("the call took %v, want the 2 second time limit", d)
		}
		if got.Load() != 1 {
			t.Fatal("the server didn't get the request")
		}
	})
}

func TestNothingSentWhenTheConnectionFails(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close() // nothing listens there now
	c := &Client{AllowAddr: func(a netip.Addr) bool { return a.IsLoopback() }}
	_, err = post(t, c, "https://127.0.0.1:"+strconv.Itoa(port)+"/hook")
	var e *Error
	if !errors.As(err, &e) || e.Sent {
		t.Fatalf("err = %v, want nothing sent", err)
	}
}

// envProxy is the proxy the environment names for every test in this
// package (TestMain sets HTTPS_PROXY to it before any test runs, since
// net/http reads the environment's proxy once). It is an https:// proxy
// whose certificate (envProxyCert) is only for 127.0.0.1, not for the test
// servers' example.com, so a call through it checks the proxy's own name.
// It tunnels a CONNECT for any host to 127.0.0.1 on the same port, so a
// call to https://example.com:<port> through it reaches a local test
// server.
var (
	envProxy     *connectProxy
	envProxyCert *x509.Certificate
)

func TestMain(m *testing.M) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	if envProxyCert, err = x509.ParseCertificate(der); err != nil {
		panic(err)
	}
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	ln := tls.NewListener(inner, &tls.Config{Certificates: []tls.Certificate{cert}})
	envProxy = &connectProxy{ln: ln, local: true}
	go envProxy.accept()
	for k, v := range map[string]string{
		"HTTPS_PROXY": "https://" + ln.Addr().String(), "https_proxy": "https://" + ln.Addr().String(),
		"NO_PROXY": "", "no_proxy": "",
	} {
		os.Setenv(k, v)
	}
	code := m.Run()
	ln.Close()
	os.Exit(code)
}

// asked counts the CONNECTs the environment's proxy got for target.
func (p *connectProxy) asked(target string) int {
	targets, _ := p.seen()
	n := 0
	for _, t := range targets {
		if t == target {
			n++
		}
	}
	return n
}

// The default client never uses the environment's proxy: it connects to
// the checked address itself.
func TestEnvironmentProxyIgnored(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	_, c, port := testServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	c.Resolver = &fakeResolver{answers: [][]netip.Addr{addrs("127.0.0.1")}}
	resp, err := post(t, c, "https://example.com:"+port+"/hook")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if hits.Load() != 1 || envProxy.asked("example.com:"+port) != 0 {
		t.Fatalf("%d calls, %d through the environment's proxy; want 1 call, none through it", hits.Load(), envProxy.asked("example.com:"+port))
	}
}

// configuredServer is testServer for a ConfiguredHost client: it trusts
// the server and allows no address by the test-only option.
func configuredServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *Client, string) {
	t.Helper()
	srv, c, port := testServer(t, h)
	c.AllowAddr = nil
	c.ConfiguredHost = true
	return srv, c, port
}

// A configured host may be a private address (a self-hosted git host
// on a private network); the default client still refuses it and sends
// nothing.
func TestConfiguredHostReachesAPrivateAddress(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv, c, _ := configuredServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	resp, err := post(t, c, srv.URL+"/api/v3/user")
	if err != nil {
		t.Fatalf("a configured host on a private address: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatalf("the server got %d calls, want 1", hits.Load())
	}
	def := &Client{TLS: c.TLS}
	if _, err := post(t, def, srv.URL+"/api/v3/user"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("the default client: err = %v, want ErrBlocked", err)
	}
	named := &Client{TLS: c.TLS, Resolver: &fakeResolver{answers: [][]netip.Addr{addrs("127.0.0.1")}}}
	u, _ := url.Parse(srv.URL)
	if _, err := post(t, named, "https://example.com:"+u.Port()+"/x"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("the default client, by a name: err = %v, want ErrBlocked", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("the default client reached the private address (%d calls)", hits.Load())
	}
}

// A configured host goes through the proxy the environment names, asked
// for the host by name as http.DefaultTransport asks; the default client
// ignores that proxy (TestEnvironmentProxyIgnored).
func TestConfiguredHostUsesTheEnvironmentProxy(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	_, c, port := configuredServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	c.TLS.RootCAs.AddCert(envProxyCert)
	resp, err := post(t, c, "https://example.com:"+port+"/hook")
	if err != nil {
		t.Fatalf("through the environment's proxy: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 1 || envProxy.asked("example.com:"+port) != 1 {
		t.Fatalf("%d calls, %d through the environment's proxy; want 1 through it", hits.Load(), envProxy.asked("example.com:"+port))
	}
	// outbound.proxy is the operator's proxy for typed-in addresses, not
	// for configured hosts.
	op := startProxy(t, false)
	o, err := ParseOutbound(nil, "http://"+op.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// A new client: the first one keeps its connection (and its proxy).
	c = &Client{TLS: c.TLS, ConfiguredHost: true, Outbound: &o}
	resp, err = post(t, c, "https://example.com:"+port+"/hook")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, _ := op.seen(); len(got) != 0 || envProxy.asked("example.com:"+port) != 2 {
		t.Fatalf("outbound.proxy was asked for %q; want the environment's proxy only", got)
	}
}

// A configured host still gets no redirects followed, keeps https:// only,
// and its errors hold no path, query or secret.
func TestConfiguredHostKeepsTheOtherRules(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	srv, c, _ := configuredServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Add(1)
			return
		}
		http.Redirect(w, r, "/other", http.StatusFound)
	})
	c.TLS.RootCAs.AddCert(envProxyCert)
	if _, err := post(t, c, srv.URL+"/hook"); !errors.Is(err, ErrRedirect) || followed.Load() != 0 {
		t.Fatalf("a redirect: err = %v, %d followed", err, followed.Load())
	}
	if _, err := post(t, c, "http://127.0.0.1:1/hook"); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Fatalf("http://: err = %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close() // nothing listens there now
	for _, raw := range []string{
		"https://127.0.0.1:" + closed + "/repos/o/r?access_token=s3cret",   // direct
		"https://example.com:" + closed + "/repos/o/r?access_token=s3cret", // through the environment's proxy
	} {
		_, err := post(t, c, raw)
		var e *Error
		if !errors.As(err, &e) || e.Sent {
			t.Fatalf("%s: err = %v, want nothing sent", raw, err)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			t.Fatalf("the error chain holds a *url.Error: %v", ue)
		}
		for e := error(err); e != nil; e = errors.Unwrap(e) {
			if strings.Contains(e.Error(), "s3cret") || strings.Contains(e.Error(), "/repos") {
				t.Fatalf("an error in the chain shows the URL: %q", e.Error())
			}
		}
	}
}

func TestSlowBodyIsCutAtTheTimeLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, base, _ := pipeServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			for {
				if _, err := io.WriteString(w, "x"); err != nil {
					// The body must never end cleanly: a normal return would
					// write the closing chunk, which the client could read as
					// a clean end.
					panic(http.ErrAbortHandler)
				}
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					panic(http.ErrAbortHandler)
				case <-time.After(20 * time.Millisecond):
				}
			}
		})
		c.Timeout = 2 * time.Second
		start := time.Now()
		resp, err := post(t, c, base+"/hook")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if err == nil {
			t.Fatal("reading a body that never ends returned no error")
		}
		if d := time.Since(start); d != 2*time.Second { // fake time: exactly the limit
			t.Fatalf("the body was read for %s; want the 2 second time limit", d)
		}
	})
}

// The error chain never holds net/http's *url.Error, whose message has the
// full URL and its query.
func TestErrorNeverHoldsTheURL(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		c, base, _ := pipeServer(t, func(w http.ResponseWriter, r *http.Request) {
			io.ReadAll(r.Body)
			select {
			case <-release:
			case <-r.Context().Done():
				// Abort so the client can never get a clean answer.
				panic(http.ErrAbortHandler)
			}
		})
		defer close(release)
		c.Timeout = 200 * time.Millisecond
		_, err := post(t, c, base+"/hook?token=s3cret")
		if err == nil {
			t.Fatal("want an error")
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			t.Fatalf("the error chain holds a *url.Error: %v", ue)
		}
		for e := err; e != nil; e = errors.Unwrap(e) {
			if strings.Contains(e.Error(), "s3cret") || strings.Contains(e.Error(), "/hook") {
				t.Fatalf("an error in the chain shows the URL: %q", e.Error())
			}
		}
	})
}

// A redirect's status and Location are on the error (never in its
// message), so a configured host's client may follow it itself; nothing
// is followed here, for any client.
func TestRedirectStatusAndLocation(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	h := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			followed.Add(1)
			return
		}
		w.Header().Set("Location", "/other?token=s3cret")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	srv, plain, _ := testServer(t, h)
	csrv, configured, _ := configuredServer(t, h)
	for name, tc := range map[string]struct {
		c   *Client
		url string
	}{"default": {plain, srv.URL}, "configured host": {configured, csrv.URL}} {
		_, err := post(t, tc.c, tc.url+"/hook")
		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrRedirect) || e.Status != http.StatusTemporaryRedirect || e.Location != "/other?token=s3cret" || !e.Sent {
			t.Fatalf("%s: err = %v (%+v), want the 307 and its Location", name, err, e)
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "/other") {
			t.Fatalf("%s: the message shows the Location: %q", name, err.Error())
		}
	}
	if followed.Load() != 0 {
		t.Fatal("a redirect was followed")
	}
}

// A 304 Not Modified is an answer to a conditional read, not a redirect.
func TestNotModifiedIsAnAnswer(t *testing.T) {
	t.Parallel()
	srv, c, _ := configuredServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	})
	resp, err := post(t, c, srv.URL+"/x")
	if err != nil || resp.StatusCode != http.StatusNotModified {
		t.Fatalf("a 304: %v, want the answer", err)
	}
	resp.Body.Close()
}

// The test-only Transport works only with ConfiguredHost: a client for
// typed-in addresses refuses every call while it is set, and sends nothing.
func TestTransportOnlyForAConfiguredHost(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv, c, _ := testServer(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })
	c.Transport = srv.Client().Transport
	if _, err := post(t, c, srv.URL+"/x"); err == nil || hits.Load() != 0 {
		t.Fatalf("a replaced transport without ConfiguredHost: err = %v, %d calls; want refused, none sent", err, hits.Load())
	}
	c.ConfiguredHost, c.AllowAddr, c.TLS = true, nil, nil // trust comes from the transport now
	resp, err := post(t, c, srv.URL+"/x")
	if err != nil || hits.Load() != 1 {
		t.Fatalf("with ConfiguredHost: err = %v, %d calls", err, hits.Load())
	}
	resp.Body.Close()
	if _, err := post(t, c, "http://"+strings.TrimPrefix(srv.URL, "https://")+"/x"); err == nil || hits.Load() != 1 {
		t.Fatalf("http:// through a replaced transport: err = %v, %d calls; want refused", err, hits.Load())
	}
}

// A configured host's client reuses its connection; a client without
// ConfiguredHost opens a new one for every call. The idle pool is bounded.
func TestConfiguredHostReusesConnections(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{true, false} {
		var conns atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "ok")
		}))
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				conns.Add(1)
			}
		}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		ap := netip.MustParseAddrPort(strings.TrimPrefix(srv.URL, "https://"))
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		c := &Client{TLS: &tls.Config{RootCAs: pool}, ConfiguredHost: configured}
		if !configured {
			c.AllowAddr = func(a netip.Addr) bool { return a == ap.Addr() }
		}
		for i := 0; i < 2; i++ {
			resp, err := post(t, c, srv.URL+"/x")
			if err != nil {
				t.Fatalf("configured=%v call %d: %v", configured, i, err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		// A configured host reuses one connection. Another client opens its
		// own connection for each call, so it has at least 2. The count can
		// be higher on a busy runner (a dial retried or raced), so only the
		// reuse itself is asserted, not an exact number.
		if got := conns.Load(); configured && got != 1 {
			t.Fatalf("configured=%v: %d connections for 2 calls, want 1", configured, got)
		} else if !configured && got < 2 {
			t.Fatalf("configured=%v: %d connections for 2 calls, want at least 2", configured, got)
		}
		if configured {
			if c.shared.MaxIdleConnsPerHost <= 0 || c.shared.IdleConnTimeout <= 0 {
				t.Fatalf("the idle pool isn't bounded: %d per host, %v", c.shared.MaxIdleConnsPerHost, c.shared.IdleConnTimeout)
			}
		} else if c.shared != nil {
			t.Fatal("a client without ConfiguredHost made a shared transport")
		}
	}
}
