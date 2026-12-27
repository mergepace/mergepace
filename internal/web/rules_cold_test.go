package web

import (
	"context"
	"net/http"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
)

// forgetKeptAccess drops the access answers kept in memory: with none, the
// Rules page has nothing to draw from (rulesFromSaved) and answers with the
// short page.
func forgetKeptAccess(app *Server) {
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
}

// heldHost holds every code host call until release is closed (or the
// caller gives up): a code host too slow for the page.
type heldHost struct {
	inner   http.RoundTripper
	release chan struct{}
	armed   chan struct{} // closed: hold calls from now on
}

func (h *heldHost) RoundTrip(r *http.Request) (*http.Response, error) {
	select {
	case <-h.armed:
		select {
		case <-h.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	default:
	}
	return h.inner.RoundTrip(r)
}

// Someone whose access isn't kept yet (or kept too long ago) is never
// offered Resume merging on a guess, and nothing is asked of the code host.
func TestKeptRolesNeverAsk(t *testing.T) {
	t.Parallel()

	_, app, h, _ := signedInMergeSite(t)
	h.mu.Lock()
	before := h.total
	h.mu.Unlock()
	who := access.Who{Login: "octo", AccountID: 1}
	lvl := access.Repo("acme/app")
	k := keptRoles{app}
	if _, err := k.Role(context.Background(), who, lvl, false); err == nil {
		t.Fatal("answered with nothing kept")
	}
	app.permMu.Lock()
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 1, "acme/app", false): {perm: "admin", at: app.Now()}})
	app.permMu.Unlock()
	if role, err := k.Role(context.Background(), who, lvl, false); err != nil || role != access.FromCodeHost("admin") {
		t.Fatalf("kept answer: %v %v", role, err)
	}
	app.permMu.Lock()
	app.perms.Put(permKey("octo", 1, "acme/app", false), permEntry{perm: "admin", at: app.Now().Add(-2 * permTTL)})
	app.permMu.Unlock()
	if _, err := k.Role(context.Background(), who, lvl, false); err == nil {
		t.Fatal("answered from an old answer")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total != before {
		t.Fatalf("%d code host calls", h.total-before)
	}
}
