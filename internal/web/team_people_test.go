package web

import (
	"net/url"
	"testing"
)

// A repository's Team page shows who has which role there and why: the
// code host's owners and a role given on the workspace, read-only, with a
// link to the workspace's People tab to change them. Roles are given on
// the workspace only (#808), so a project's People tab isn't linked.
func TestTeamPeopleSection(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	const team = "/r/acme/app/team"

	// Nobody has been given a role yet: the code host's owners and a plain
	// empty state.
	code, body := ps.page("owner", "GET", team, nil)
	if code != 200 {
		t.Fatalf("team: %d %s", code, body)
	}
	mustHave(t, "empty", body, `id="people-title">People`, "The owners of acme on GitHub", "Nobody has been given a role in Mergepace here yet.",
		`href="/w/acme/people"`)
	mustNot(t, "empty", body, `href="`+projectPage+`/people"`)

	if c, b := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"admin"}}); c != 200 {
		t.Fatalf("org grant: %d %s", c, b)
	}
	_, body = ps.page("owner", "GET", team, nil)
	mustHave(t, "grants", body, "ana", "granted by owner, at organization acme", "Admin", "Change who has a role at organization acme")
	mustNot(t, "grants", body, "Nobody has been given a role in Mergepace here yet.", `name="act" value="remove"`, "Give the role",
		"Change who has a role at project Mobile app")
}
