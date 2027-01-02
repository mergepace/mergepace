package claudecode

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

const (
	token       = "sk-ant-oat01-test-token"
	testFireURL = "https://api.anthropic.com/v1/claude_code/routines/trig_0123abcDEF/fire"
)

var fixedNow = time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)

// resolver answers every lookup with one address.
type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// got is what the test server received.
type got struct {
	mu     sync.Mutex
	method string
	path   string
	body   []byte
	header http.Header
	n      int
}

// setup starts a TLS server answering with h, and a Kind that reaches it
// through the test-only BaseURL as https://example.com:<port> (its
// certificate's name): the loopback address is allowed only through
// safehttp's test-only option.
func setup(t *testing.T, h http.HandlerFunc) (*Kind, launcher.Launcher, *got) {
	t.Helper()
	g := &got{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		g.method, g.path, g.body, g.header = r.Method, r.URL.RequestURI(), b, r.Header.Clone()
		g.n++
		g.mu.Unlock()
		h(w, r)
	}))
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
		Now:     func() time.Time { return fixedNow },
		BaseURL: "https://example.com:" + u.Port(),
	}
	l := launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: testFireURL}
	return k, l, g
}

func request() launcher.Request {
	return launcher.Request{Repo: "acme/app", Role: launcher.RoleBuilder, Reason: "2 free tasks\nin acme/app.", StartID: "s-7f3c01a9b2"}
}

func TestKindBasics(t *testing.T) {
	k := &Kind{}
	if k.Name() != "claude_code_task" || !k.PastedSecret() || k.HourlyLimit() != 30 {
		t.Fatalf("Name %q, PastedSecret %v, HourlyLimit %d", k.Name(), k.PastedSecret(), k.HourlyLimit())
	}
	var r launcher.Registry
	r.Register(k) // the name is a valid kind name
}

// #1736: the kind's agent runs one provider's models, so its connections of
// one login share that provider's account for credits; the name has the
// fixed form a usage report's provider has.
func TestKindRunsOneProvider(t *testing.T) {
	t.Parallel()
	if p := launcher.ProviderOf(&Kind{}); !usage.ValidProvider(p) {
		t.Fatalf("provider %q", p)
	}
}

// #1537: the Agents page leads a run's line with "Claude Code, cloud", as
// the UI mockup words it.
func TestHowItRuns(t *testing.T) {
	t.Parallel()
	var k launcher.Kind = &Kind{}
	hr, ok := k.(launcher.HowItRunner)
	if !ok {
		t.Fatal("the kind has no short text")
	}
	if got := hr.HowItRuns(); got != "Claude Code, cloud" {
		t.Fatalf("HowItRuns %q, want %q", got, "Claude Code, cloud")
	}
}

func TestCheckURL(t *testing.T) {
	k := &Kind{BaseURL: "https://example.com"} // the test-only option never widens the check
	good := []string{
		testFireURL,
		"https://api.anthropic.com/v1/claude_code/routines/trig_a/fire",
		"https://api.anthropic.com/v1/claude_code/routines/trig_A-b_9/fire",
	}
	for _, u := range good {
		if err := k.CheckURL(u); err != nil {
			t.Errorf("CheckURL(%q) = %v, want nil", u, err)
		}
	}
	bad := map[string]string{
		"wrong host":       "https://api.anthropic.com.evil.example/v1/claude_code/routines/trig_a/fire",
		"other host":       "https://example.com/v1/claude_code/routines/trig_a/fire",
		"http":             "http://api.anthropic.com/v1/claude_code/routines/trig_a/fire",
		"extra path":       "https://api.anthropic.com/v1/claude_code/routines/trig_a/fire/more",
		"path before":      "https://api.anthropic.com/x/v1/claude_code/routines/trig_a/fire",
		"trailing slash":   "https://api.anthropic.com/v1/claude_code/routines/trig_a/fire/",
		"query":            "https://api.anthropic.com/v1/claude_code/routines/trig_a/fire?x=1",
		"empty query":      "https://api.anthropic.com/v1/claude_code/routines/trig_a/fire?",
		"fragment":         "https://api.anthropic.com/v1/claude_code/routines/trig_a/fire#x",
		"port":             "https://api.anthropic.com:443/v1/claude_code/routines/trig_a/fire",
		"user":             "https://u:p@api.anthropic.com/v1/claude_code/routines/trig_a/fire",
		"missing trig_":    "https://api.anthropic.com/v1/claude_code/routines/abc/fire",
		"bare trig_":       "https://api.anthropic.com/v1/claude_code/routines/trig_/fire",
		"dot in ID":        "https://api.anthropic.com/v1/claude_code/routines/trig_a.b/fire",
		"encoded slash":    "https://api.anthropic.com/v1/claude_code/routines/trig_a%2F..%2Fx/fire",
		"upper-case host":  "https://API.anthropic.com/v1/claude_code/routines/trig_a/fire",
		"leading space":    " " + testFireURL,
		"line break":       testFireURL + "\n",
		"empty":            "",
		"run, not fire":    "https://api.anthropic.com/v1/claude_code/routines/trig_a/run",
		"too long trigger": "https://api.anthropic.com/v1/claude_code/routines/trig_" + strings.Repeat("a", 101) + "/fire",
	}
	for name, u := range bad {
		err := k.CheckURL(u)
		if err == nil {
			t.Errorf("%s: CheckURL(%q) = nil, want refused", name, u)
			continue
		}
		if err.Error() != "Paste the Fire URL from the task's API trigger on claude.ai. It starts with https://api.anthropic.com/v1/claude_code/routines/." {
			t.Errorf("%s: message %q", name, err)
		}
	}
}

func TestHeadersAndBody(t *testing.T) {
	k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"type":"routine_fire","claude_code_session_id":"session_01ABCdef","claude_code_session_url":"https://claude.ai/code/session_01ABCdef"}`)
	})
	out, err := k.Start(context.Background(), l, token, request())
	if err != nil || out.Result != launcher.ResultSent {
		t.Fatalf("got %+v %v, want sent", out, err)
	}
	if out.RunID != "session_01ABCdef" {
		t.Fatalf("RunID %q", out.RunID)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.method != http.MethodPost || g.path != "/v1/claude_code/routines/trig_0123abcDEF/fire" {
		t.Fatalf("%s %s", g.method, g.path)
	}
	want := map[string]string{
		"Authorization":     "Bearer " + token,
		"Anthropic-Beta":    "experimental-cc-routine-2026-04-01",
		"Anthropic-Version": "2023-06-01",
		"Content-Type":      "application/json",
	}
	for h, v := range want {
		if got := g.header.Values(h); len(got) != 1 || got[0] != v {
			t.Errorf("header %s = %q, want %q", h, got, v)
		}
	}
	if string(g.body) != `{"text":"2 free tasks in acme/app. Start ID: s-7f3c01a9b2."}` {
		t.Fatalf("body %s", g.body)
	}
	if strings.Contains(out.Detail, token) || strings.Contains(out.Detail, "session_") {
		t.Fatalf("Detail shows the token or the answer: %q", out.Detail)
	}
}

// With no reason, the text is only the start ID; a long reason is cut by
// CleanReason before the start ID, which is always there.
func TestFireText(t *testing.T) {
	if got := fireText(launcher.Request{StartID: "s-1"}); got != "Start ID: s-1." {
		t.Fatalf("got %q", got)
	}
	long := fireText(launcher.Request{Reason: strings.Repeat("a", 1000), StartID: "s-1"})
	if !strings.HasSuffix(long, " Start ID: s-1.") || len(long) != launcher.MaxReason+len(" Start ID: s-1.") {
		t.Fatalf("got %d bytes: %q…", len(long), long[len(long)-20:])
	}
	var b struct{ Text string }
	raw, _ := json.Marshal(body{Text: fireText(launcher.Request{Reason: "say \"hi\"\t<now>", StartID: "s-1"})})
	if json.Unmarshal(raw, &b) != nil || b.Text != `say "hi" <now> Start ID: s-1.` {
		t.Fatalf("got %s", raw)
	}
}

func TestAnswers(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		result  launcher.Result
		wait    time.Duration
		runID   string
		detail  string
	}{
		{"200 with a session", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"claude_code_session_id":"session_01X"}`)
		}, launcher.ResultSent, 0, "session_01X", "200"},
		{"200 without a body", func(w http.ResponseWriter, r *http.Request) {}, launcher.ResultSent, 0, "", "200"},
		{"200 with an odd session ID", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"claude_code_session_id":"<script>"}`)
		}, launcher.ResultSent, 0, "", "200"},
		{"429 with seconds", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
		}, launcher.ResultLimited, 2 * time.Minute, "", "waits 2 minutes before"},
		{"429 with a date", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", fixedNow.Add(10*time.Minute).Format(http.TimeFormat))
			w.WriteHeader(429)
		}, launcher.ResultLimited, 10 * time.Minute, "", "waits 10 minutes before"},
		{"429 without Retry-After", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) },
			launcher.ResultLimited, time.Hour, "", "answered 429 (too many starts this hour); Mergepace waits 1 hour before"},
		{"429 with nonsense", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "soon")
			w.WriteHeader(429)
		}, launcher.ResultLimited, time.Hour, "", "429"},
		{"429 for a year", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "31536000")
			w.WriteHeader(429)
		}, launcher.ResultLimited, 24 * time.Hour, "", "waits 24 hours before"},
		{"401", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"BODY-WITH-DETAILS"}`)
		}, launcher.ResultFailed, 0, "", "The token was refused; it may have been regenerated on claude.ai. Paste the new one."},
		{"403", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
			launcher.ResultFailed, 0, "", "The token was refused; it may have been regenerated on claude.ai. Paste the new one."},
		{"500", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, "BODY-WITH-DETAILS")
		}, launcher.ResultFailed, 0, "", "Claude Code answered 500."},
		{"500 with a reason", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			io.WriteString(w, `{"error":{"type":"overloaded_error","message":"x"}}`)
		}, launcher.ResultFailed, 0, "", "Claude Code answered 500 (overloaded_error)."},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.net/elsewhere", http.StatusFound)
		}, launcher.ResultFailed, 0, "", "The URL redirects; give the final address."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			k, l, g := setup(t, c.handler)
			out, _ := k.Start(context.Background(), l, token, request())
			if out.Result != c.result || out.RetryAfter != c.wait || out.RunID != c.runID || !strings.Contains(out.Detail, c.detail) {
				t.Fatalf("got %+v, want %s wait %s run %q detail containing %q", out, c.result, c.wait, c.runID, c.detail)
			}
			if strings.Contains(out.Detail, "BODY-WITH-DETAILS") || strings.Contains(out.Detail, "trig_") || strings.Contains(out.Detail, token) {
				t.Fatalf("Detail shows the answer's body, the trigger or the token: %q", out.Detail)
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

// expiring is a context the test lets run out by hand, so the limit passes
// only after the server has the request: "sent" is then a fact, not a race
// with the real clock.
type expiring struct {
	context.Context
	done chan struct{}
}

func (c *expiring) Done() <-chan struct{} { return c.done }

func (c *expiring) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestTimeoutIsPending(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	arrived := make(chan struct{})
	k, l, _ := setup(t, func(w http.ResponseWriter, r *http.Request) {
		close(arrived) // the request is in; now hold the answer
		select {
		case <-release:
		case <-r.Context().Done():
			panic(http.ErrAbortHandler) // never a clean answer
		}
	})
	defer close(release)
	k.HTTP.Timeout = time.Minute // never reached: the test ends the call itself
	ctx := &expiring{Context: context.Background(), done: make(chan struct{})}
	go func() {
		<-arrived
		close(ctx.done)
	}()
	out, err := k.Start(ctx, l, token, request())
	if out.Result != launcher.ResultPending || err == nil || !strings.Contains(out.Detail, "may have started") {
		t.Fatalf("got %+v %v, want pending", out, err)
	}
	if strings.Contains(out.Detail, token) || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "trig_") {
		t.Fatalf("the token or trigger shows: %q / %v", out.Detail, err)
	}
}

// Nothing is sent without a token, a good URL and a start ID.
func TestNothingSentWithoutAGoodSetup(t *testing.T) {
	for name, c := range map[string]struct {
		url    string
		secret string
		req    launcher.Request
		detail string
	}{
		"no token":         {testFireURL, "", request(), "no token"},
		"token with a \\n": {testFireURL, token + "\n", request(), "paste it again on one line"},
		"bad URL":          {"https://example.com/v1/claude_code/routines/trig_a/fire", token, request(), "Paste the Fire URL"},
		"no start ID":      {testFireURL, token, launcher.Request{Repo: "acme/app", Role: launcher.RoleBuilder}, "start ID"},
	} {
		t.Run(name, func(t *testing.T) {
			k, l, g := setup(t, func(w http.ResponseWriter, r *http.Request) {})
			l.URL = c.url
			out, err := k.Start(context.Background(), l, c.secret, c.req)
			if out.Result != launcher.ResultFailed || err == nil || !strings.Contains(out.Detail, c.detail) {
				t.Fatalf("got %+v %v", out, err)
			}
			if strings.Contains(out.Detail, token) {
				t.Fatalf("Detail shows the token: %q", out.Detail)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.n != 0 {
				t.Fatalf("sent %d requests", g.n)
			}
		})
	}
}

// Without the test-only BaseURL, the call goes to the Fire URL itself:
// here api.anthropic.com resolves to a private address, which safehttp
// refuses before anything is sent.
func TestRealHostByDefault(t *testing.T) {
	k := &Kind{HTTP: &safehttp.Client{Resolver: resolver{netip.MustParseAddr("10.0.0.1")}}}
	l := launcher.Launcher{ID: "l-1", Repo: "acme/app", Kind: Name, Role: launcher.RoleBuilder, URL: testFireURL}
	out, err := k.Start(context.Background(), l, token, request())
	if out.Result != launcher.ResultFailed || !errors.Is(err, safehttp.ErrBlocked) {
		t.Fatalf("got %+v %v, want failed: blocked", out, err)
	}
}

func TestRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"":         time.Hour,
		"0":        time.Hour,
		"-5":       time.Hour,
		"90":       90 * time.Second,
		"99999999": 24 * time.Hour,
		fixedNow.Add(-time.Minute).Format(http.TimeFormat):     time.Hour,
		fixedNow.Add(30 * time.Minute).Format(http.TimeFormat): 30 * time.Minute,
	} {
		if got := retryAfter(http.Header{"Retry-After": {v}}, fixedNow); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", v, got, want)
		}
	}
}

// The kind describes itself on the integrations base.
func TestSpec(t *testing.T) {
	k := &Kind{}
	s := k.Spec()
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Name != k.Name() || s.Area != integration.AreaLauncher || s.Docs != "docs/launchers/claude-code.md" {
		t.Fatalf("spec %+v", s)
	}
	if len(s.Secrets) != 1 || s.Secrets[0].Made || !k.PastedSecret() {
		t.Fatalf("the token is pasted: %+v", s.Secrets)
	}
	if !reflect.DeepEqual(s.InstructionFiles, []string{"CLAUDE.md"}) {
		t.Fatalf("instruction files %q, want CLAUDE.md", s.InstructionFiles)
	}
	good := "https://api.anthropic.com/v1/claude_code/routines/trig_0123abcDEF/fire"
	if len(s.Options) != 1 || s.Options[0].Validate(good) != nil || s.Options[0].Validate("https://example.com/fire") == nil {
		t.Fatalf("the URL option checks like CheckURL: %+v", s.Options)
	}
}

// #2990: the kind starts the routine the Agents page leads with, and its
// Spec gives that page's form: the Fire URL (checked by CheckURL) and the
// token, pasted.
func TestRoutineForm(t *testing.T) {
	t.Parallel()

	k := &Kind{}
	if !k.Routine() {
		t.Fatal("Routine is false")
	}
	sp := k.Spec()
	if len(sp.Options) != 1 || sp.Options[0].Key != "url" || sp.Options[0].Label != "Fire URL" || sp.Options[0].Kind != integration.OptionURL || sp.Options[0].Validate == nil {
		t.Fatalf("options %+v", sp.Options)
	}
	if sp.Options[0].Validate("https://evil.example/fire") == nil || sp.Options[0].Validate("https://api.anthropic.com/v1/claude_code/routines/trig_1/fire") != nil {
		t.Error("the Fire URL field doesn't check the pattern")
	}
	if len(sp.Secrets) != 1 || sp.Secrets[0].Key != "token" || sp.Secrets[0].Label != "Token" {
		t.Fatalf("secrets %+v", sp.Secrets)
	}
}

// The Spec lists the design's 4 steps of "Add an agent" (docs/design/ui,
// "Layout (amendment, 2026-11-20)"), ending with Save and test and its 4
// results.
func TestTagline(t *testing.T) {
	t.Parallel()
	if got := (&Kind{}).Spec().Tagline; got != "Claude Code in the cloud" {
		t.Errorf("tagline %q", got)
	}
}

func TestSteps(t *testing.T) {
	t.Parallel()
	st := (&Kind{}).Spec().Steps
	if len(st) != 4 {
		t.Fatalf("%d steps, want 4: %+v", len(st), st)
	}
	if st[0].Status != integration.StatusConnector || st[0].Copy != integration.CopyConnectorAddress ||
		!strings.Contains(st[0].Text, "Settings, Connectors, Add custom connector") || st[0].Open == nil || !strings.HasPrefix(st[0].Open.URL, "https://claude.ai/") {
		t.Errorf("step 1 shows the connector, says where to add it and copies its address: %+v", st[0])
	}
	if st[1].Copy != integration.CopyPrompt || st[1].CopyLabel != "Copy the prompt" || st[1].Open == nil || !strings.HasPrefix(st[1].Open.URL, "https://claude.ai/") {
		t.Errorf("step 2 copies the prompt and opens claude.ai: %+v", st[1])
	}
	acts := st[1].Acts
	if len(acts) != 6 {
		t.Fatalf("step 2 has %d acts, want 6: %q", len(acts), acts)
	}
	if acts[1] != "Trigger: pick API." || acts[2] != "Repository: pick {repo}. Without it the runs can't work." || acts[3] != "Connectors, under Advanced settings: keep only Mergepace." {
		t.Errorf("the trigger, the repository and the connectors are lines of their own, in claude.ai's order: %q", acts)
	}
	if last := acts[4]; !strings.HasPrefix(last, "Press Create.") || strings.Index(last, "Copy the token now. claude.ai shows it once.") < 0 || !strings.Contains(last, "Regenerate") {
		t.Errorf("the token act warns before the press and says what to do when it is lost: %q", last)
	}
	for _, a := range acts {
		if strings.Contains(strings.ToLower(a), "schedule") {
			t.Errorf("no schedule is mentioned: %q", a)
		}
	}
	if strings.Join(st[2].Fills, ",") != "url,token" || st[2].Title != "Paste its Fire URL and token" {
		t.Errorf("step 3 fills the Fire URL and the token: %+v", st[2])
	}
	want := integration.TestTexts{
		Testing:    "Testing…",
		Connected:  "Connected",
		Failed:     "Test failed: Claude Code refused the Fire URL or token",
		NoCallBack: "No call-back after 5 min: check the prompt and the connector",
	}
	if st[3].Title != "Save and test" || st[3].Test == nil || *st[3].Test != want {
		t.Errorf("step 4: %+v, test %+v, want Save and test with %+v", st[3], st[3].Test, want)
	}
	if err := (&Kind{}).Spec().Check(); err != nil {
		t.Error(err)
	}
}

// A run that couldn't open the code is told apart in this kind's own words:
// where on claude.ai the routine gets its repository.
func TestNoCodeFix(t *testing.T) {
	t.Parallel()
	got := launcher.ReasonFor(&Kind{}, launcher.NoCodeReason)
	if !strings.HasPrefix(got, "Its runs call Mergepace but can't open the repository's code. Fix: on claude.ai") || !strings.Contains(got, "Save changes") {
		t.Errorf("reason %q", got)
	}
	if got := launcher.ReasonFor(&Kind{}, launcher.BrokenReason); got != launcher.BrokenReason {
		t.Errorf("another reason became %q", got)
	}
}
