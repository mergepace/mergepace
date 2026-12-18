package safehttp

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"testing"

	"github.com/mergepace/mergepace/internal/integration/pipetest"
)

// pipeServer is testServer with no network: the handler answers over an
// in-memory pipe, so a test can run in a synctest bubble, where the time
// limits and waits use fake time. Create it inside the bubble. The URL is
// https://example.com and the client trusts the server's certificate.
func pipeServer(t *testing.T, h http.HandlerFunc) (*Client, string, *pipetest.Server) {
	t.Helper()
	s := pipetest.New(t, h)
	loop := netip.MustParseAddr("127.0.0.1")
	c := &Client{
		TLS:       &tls.Config{RootCAs: s.RootCAs()},
		Resolver:  &fakeResolver{answers: [][]netip.Addr{{loop}}},
		AllowAddr: func(a netip.Addr) bool { return a == loop },
	}
	c.dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		return s.DialContext(ctx, network, address)
	}
	return c, "https://example.com", s
}
