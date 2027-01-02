package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
)

func TestShownAddress(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, addr, viewer, want string }{
		{"public v4", "203.0.113.7", "", "203.0.113.7"},
		{"public v6 prefix", "2001:db8:1:2::/64", "", "2001:db8:1:2::/64"},
		{"link-local hidden", "169.254.1.2", "203.0.113.7", ""},
		{"private hidden", "10.0.0.5", "", ""},
		{"private hidden from public viewer", "192.168.1.4", "198.51.100.2", ""},
		{"loopback hidden", "127.0.0.1", "", ""},
		{"shared hosting space hidden", "100.64.3.2", "", ""},
		{"v6 unique local hidden", "fd00::/64", "", ""},
		{"none", "", "10.0.0.1", ""},
		{"unreadable", "unknown", "10.0.0.1", ""},
		{"private shown inside a private network", "10.0.0.5", "192.168.0.9", "10.0.0.5"},
		{"private shown to loopback viewer", "10.0.0.5", "127.0.0.1", "10.0.0.5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := shownAddress(c.addr, c.viewer); got != c.want {
				t.Fatalf("shownAddress(%q, %q) = %q, want %q", c.addr, c.viewer, got, c.want)
			}
		})
	}
}

func TestShownAddressSuffixes(t *testing.T) {
	t.Parallel()
	if fromSuffix("") != "" || fromDetail("") != "" {
		t.Fatal("an empty address must add nothing")
	}
	if got := fromSuffix("203.0.113.7"); got != " (from 203.0.113.7)" {
		t.Fatalf("fromSuffix = %q", got)
	}
	if got := fromDetail("203.0.113.7"); got != ", from 203.0.113.7" {
		t.Fatalf("fromDetail = %q", got)
	}
}

// The setup code page shows the address of a machine only when Mergepace
// knows it (#1905), and the address kept for counting tries is unchanged.
func TestShownAddressSetupRows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, from, remote, want string }{
		{"hosting address hidden", "169.254.8.1", "203.0.113.9:1234", ""},
		{"public shown", "203.0.113.7", "203.0.113.9:1234", "203.0.113.7"},
		{"private shown inside a private network", "10.0.0.5", "192.168.0.9:1234", "10.0.0.5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := &Server{Now: func() time.Time { return time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC) }}
			s.setupCodes.byCode = map[string]*setupReq{"k": {owner: "me", code: "BCDFGHJK", state: setupUsed, from: c.from, expires: time.Date(2027, 1, 2, 6, 0, 0, 0, time.UTC)}}
			r, _ := http.NewRequest("GET", "/cli/setup", nil)
			r.RemoteAddr = c.remote
			rows, _ := s.setupRows(r, "me")
			if len(rows) != 1 || rows[0].From != c.want {
				t.Fatalf("rows %+v, want From %q", rows, c.want)
			}
			if got := s.setupCodes.byCode["k"].from; got != c.from {
				t.Fatalf("kept address %q, want %q", got, c.from)
			}
		})
	}
}

// asAddr sends a request that the server sees as coming from addr (through
// the test server's client address header), with a form body when v is set.
func asAddr(t *testing.T, c *http.Client, method, target, origin, addr string, v url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	if v != nil {
		body = strings.NewReader(v.Encode())
	}
	req, _ := http.NewRequest(method, target, body)
	req.Header.Set("X-Test-Addr", addr)
	if v != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var shownCases = []struct {
	name, machine, viewer string
	shown                 bool
}{
	{"hosting address hidden from a public viewer", "169.254.8.1", "203.0.113.9", false},
	{"public address shown", "203.0.113.7", "203.0.113.9", true},
	{"private address shown inside a private network", "10.0.0.5", "192.168.0.9", true},
	{"no address at all", "", "203.0.113.9", false},
}

// #1905: the --code approve page, its notice and its event say where the
// machine is only when Mergepace knows.
func TestShownAddressDeviceFlow(t *testing.T) {
	t.Parallel()
	for _, tc := range shownCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, c := signedInMergeSite(t)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			app.ClientIPHeader = "X-Test-Addr"
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/cli/device", strings.NewReader(`{"machine":"build-box-1"}`))
			req.Header.Set("X-Test-Addr", tc.machine)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&out)
			resp.Body.Close()
			user, _ := out["user_code"].(string)
			if user == "" {
				t.Fatalf("start: %v", out)
			}
			form := func(approve bool) string {
				v := url.Values{"user_code": {user}}
				if approve {
					v.Set("approve", "1")
					v.Set("role", "builder")
					v.Set("repo", "acme/app")
				}
				code, page := asAddr(t, c, http.MethodPost, srv.URL+"/cli/device", srv.URL, tc.viewer, v)
				if code != http.StatusOK {
					t.Fatalf("status %d\n%s", code, page)
				}
				return page
			}
			if page := form(false); strings.Contains(page, "<dt>From</dt>") != tc.shown || (tc.shown && !strings.Contains(page, tc.machine)) {
				t.Fatalf("From row shown=%v, want %v:\n%s", strings.Contains(page, "<dt>From</dt>"), tc.shown, page)
			}
			if page := form(true); !strings.Contains(page, "Approved") {
				t.Fatalf("approve:\n%s", page)
			}
			_, page := get(t, c, srv.URL+"/")
			if !strings.Contains(page, "access key was made with a code for &#34;build-box-1&#34;") || strings.Contains(page, "(from ") != tc.shown {
				t.Fatalf("notice, address shown want %v:\n%s", tc.shown, page)
			}
			if !tc.shown && !strings.Contains(page, "&#34;build-box-1&#34; at ") {
				t.Fatalf("notice has a gap:\n%s", page)
			}
			checkKeyEvent(t, app, "by device code", tc.machine, tc.shown)
		})
	}
}

// #1905: the setup-code confirmation and its event, the same way.
func TestShownAddressSetupFlow(t *testing.T) {
	t.Parallel()
	for _, tc := range shownCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c := signedInMergeSite(t)
			app.Tokens, _ = agenttoken.NewSigner(testKey)
			app.ClientIPHeader = "X-Test-Addr"
			h.mu.Lock()
			h.perm = "write"
			h.mu.Unlock()
			forgetPerms(app)
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			code := makeSetupCode(t, c, srv.URL, url.Values{"repo": {"acme/app"}, "role": {"builder"}, "tier": {"standard"}, "slots": {"1"}})
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/cli/setup", strings.NewReader(`{"code":"`+code+`","machine":"build-box-1"}`))
			req.Header.Set("X-Test-Addr", tc.machine)
			resp, err := http.DefaultClient.Do(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("use: %v %v", resp, err)
			}
			resp.Body.Close()
			_, part := asAddr(t, c, http.MethodGet, srv.URL+"/cli/setup/part", "", tc.viewer, nil)
			if !strings.Contains(part, "A machine named build-box-1") || !strings.Contains(part, "Approve?") {
				t.Fatalf("no confirmation:\n%s", part)
			}
			if tc.shown {
				if !strings.Contains(part, "("+tc.machine+",") || !strings.Contains(part, "used your code") {
					t.Fatalf("address missing:\n%s", part)
				}
			} else if !strings.Contains(part, "build-box-1 used your code") || !strings.Contains(part, " at ") || strings.Contains(part, "build-box-1 (") {
				t.Fatalf("hidden wording wrong:\n%s", part)
			}
			if code, _ := asAddr(t, c, http.MethodPost, srv.URL+"/cli/setup/approve", srv.URL, tc.viewer, url.Values{"code": {code}, "do": {"approve"}}); code != http.StatusSeeOther {
				t.Fatalf("approve: %d", code)
			}
			checkKeyEvent(t, app, "by setup code", tc.machine, tc.shown)
		})
	}
}

// checkKeyEvent checks the access-key event made "by device code" or "by
// setup code": it names the machine's address only when it was shown.
func checkKeyEvent(t *testing.T, app *Server, by, addr string, shown bool) {
	t.Helper()
	want := "(machine \"build-box-1\")"
	if shown {
		want = "(machine \"build-box-1\", from " + addr + ")"
	}
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.WorkerKeyMade && strings.Contains(e.Detail, by) {
			if !strings.HasSuffix(e.Detail, want) {
				t.Fatalf("event %q, want suffix %q", e.Detail, want)
			}
			return
		}
	}
	t.Fatal("no event")
}
