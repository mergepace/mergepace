package sourcetest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/route"
)

type oneAddr struct{ addr netip.Addr }

func (r oneAddr) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// Serve starts h as a tracker and returns a client that reaches it, and the
// https:// address to give the source ("https://example.com:<port>").
func Serve(t *testing.T, h http.Handler) (*integration.Client, string) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: oneAddr{ap.Addr()}, AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	return &integration.Client{Name: "tracker", Title: "Tracker", HTTP: hc}, "https://example.com:" + u.Port()
}

// ReadTitles is a Fixture's Calls for src: it reads the tasks and answers
// their titles.
func ReadTitles(src route.TaskSource) integrationtest.Call {
	return func(ctx context.Context) (string, error) {
		tasks, err := src.Tasks(ctx, "acme/app")
		out := make([]string, len(tasks))
		for i := range tasks {
			out[i] = tasks[i].Title
		}
		return strings.Join(out, ", "), err
	}
}
