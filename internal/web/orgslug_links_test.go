package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// named puts the slug and name of the workspace the code account is linked
// to into c, as store.DB's chain reads carry them.
func (l *orgPageLevels) named(c *store.StoredChain, host, ownerID string) {
	o, _, _ := l.WorkspaceOfAccount(context.Background(), host, ownerID)
	c.Slug, c.Workspace = o.Slug, o.Name
}

func (l *orgPageLevels) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	c, err := l.pageLevels.ReadChain(ctx, r)
	l.named(&c, r.Host, r.OwnerID)
	return c, err
}

func (l *orgPageLevels) ReadOrgChain(ctx context.Context, host, ownerID, login string) (store.StoredChain, error) {
	c, err := l.pageLevels.ReadOrgChain(ctx, host, ownerID, login)
	l.named(&c, host, ownerID)
	return c, err
}

// Links to an organization's pages are built from its slug, never from the
// login of its code account, so after a rename another organization that
// takes the login as its slug is never opened by them (#5505).
func TestOrgLinksUseTheSlug(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	// Another organization holds "acme", the login of FABRIKAM's code account
	// (as it may once FABRIKAM's own slug has been renamed away from it).
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b2", Name: "Acme", Slug: "acme"})
	code, page := o.get("/w/fabrikam/projects")
	if code != http.StatusOK {
		t.Fatalf("/w/fabrikam/projects: %d %s", code, page)
	}
	if !strings.Contains(page, `action="/w/fabrikam/projects"`) || strings.Contains(page, `action="/w/acme/projects"`) {
		t.Errorf("the projects form isn't at the organization's slug:\n%s", page)
	}
	// The redirects that keep an address on the organization's slug.
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/o/fabrikam/settings", nil))
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if loc := w.Header().Get("Location"); strings.Contains(loc, "/w/acme") {
		t.Errorf("/o/fabrikam/settings goes to %q, want the slug's address", loc)
	}
}

// A repository's markers link to the level's page by the organization's
// slug; with no organization (no slug) the owner's login is the address.
func TestMarkerLinksUseTheSlug(t *testing.T) {
	t.Parallel()
	org := levels.Ref{Kind: levels.Org, ID: "github.com:50", Name: "acme"}
	if got := markerLinkAt("fabrikam", "acme/app", org, orgTabRules); got != "/w/fabrikam/rules" {
		t.Errorf("organization with a slug: %q", got)
	}
	if got := markerLinkAt("", "acme/app", org, orgTabRules); got != "/w/acme/rules" {
		t.Errorf("no organization: %q", got)
	}
	proj := levels.Ref{Kind: levels.Project, ID: "0190a1b2-0000-7000-8000-0000000000d0", Name: "Mobile"}
	if got := markerLinkAt("fabrikam", "acme/app", proj, orgTabHowMuch); got != "/w/fabrikam/p/"+proj.ID+"/team" {
		t.Errorf("project: %q", got)
	}
	m := repoMarkerAt("fabrikam", "acme/app", orgTabRules, levels.Ref{}, &org)
	if m.Link != "/w/fabrikam/rules" || !m.Locked {
		t.Errorf("lock marker: %+v", m)
	}
	if got := orgPageOf("", "acme"); got != "/w/acme" {
		t.Errorf("orgPageOf with no slug: %q", got)
	}
}
