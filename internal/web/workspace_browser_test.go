package web

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// peopleWorkspaceLevels is the People site's levels with workspaces, so New
// workspace works there too.
type peopleWorkspaceLevels struct {
	*projectPageLevels
	*orgPageStore
}

// TestWorkspaceInviteJoinBrowser is the workspace design's browser test
// (docs/design/workspace, "Amendment (owner, 2026-12-23)": "a browser test
// makes a workspace, invites by link and by email, and joins";
// e2e/workspace.mjs). In a real browser, the owner of acme makes workspace
// Fabrikam with acme's code on New workspace, invites by link (cat opens it
// and joins) and by email, then bob joins through the link the email
// carries. It runs only with MERGEPACE_E2E=1 (e2e/README.md), and with a
// database (MERGEPACE_TEST_DATABASE_URL), which the People site keeps
// invites in.
func TestWorkspaceInviteJoinBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	o := &inviteOutbox{sent: map[string]notifier.Message{}}
	f := newOrgPageStore()
	// acme is in the workspace Mergepace made for it, which nobody set up:
	// New workspace takes it.
	f.add(workspaces.Workspace{ID: fabrikamAutoID, Name: "acme", Slug: "acme"}, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	ps := newPeopleSite(t, withOutbox(o, io.Discard), func(app *Server) {
		pl := unkept(app.levelsStore()).(*projectPageLevels)
		app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return peopleWorkspaceLevels{pl, f} })
	})
	base := ps.site.URL
	env := []string{"E2E_BASE=" + base, "E2E_OWNER=" + cookieLine(base, ps.browsers["owner"]), "E2E_CAT=" + cookieLine(base, ps.browsers["cat"]),
		"E2E_BOB=" + cookieLine(base, ps.browsers["bob"])}
	runE2E(t, "workspace.mjs", append(env, "E2E_PHASE=make")...)
	if got := f.linkedTo("github.com", "50"); got != fabrikamAutoID {
		t.Fatalf("acme is in %q, want the workspace it had, now Fabrikam", got)
	}
	m, sent := o.to("dan@example.com")
	if !sent {
		t.Fatal("the invite wasn't emailed")
	}
	_, link, ok := strings.Cut(m.Body, base+"/invite#")
	if !ok {
		t.Fatalf("the email has no invite link: %s", m.Body)
	}
	link, _, _ = strings.Cut(link, "\n")
	runE2E(t, "workspace.mjs", append(env, "E2E_PHASE=join", "E2E_LINK="+base+"/invite#"+strings.TrimSpace(link))...)

	// Both joined: each sees the workspace's People page, with a role.
	_, list := ps.call("owner", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	given := ""
	people, _ := list["people"].([]any)
	for _, g := range people {
		name, _ := g.(map[string]any)["name"].(string)
		given += " " + name
	}
	for _, login := range []string{"cat", "bob"} {
		if !strings.Contains(given+" ", " "+login+" ") {
			t.Errorf("%s has no role in Fabrikam: given%s", login, given)
		}
	}
}
