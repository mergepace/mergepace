package web

import (
	"net/http"
	"testing"
	"time"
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
