package web

import (
	"io"
	"net/http"
	"net/url"
	"testing"
)

// teamWithPeople is Team's page and its People part, which the page loads
// behind itself (team_peoplepart.go), as one body.
func teamWithPeople(ps *peopleSite, login string) (int, string) {
	ps.t.Helper()
	code, body := ps.page(login, "GET", "/r/acme/app/team", nil)
	if code != 200 {
		return code, body
	}
	req, _ := http.NewRequest(http.MethodGet, ps.site.URL+"/r/acme/app/agents/people", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "people")
	resp, err := ps.browsers[login].Do(req)
	if err != nil {
		ps.t.Fatal(err)
	}
	defer resp.Body.Close()
	part, _ := io.ReadAll(resp.Body)
	return code, body + string(part)
}

// A repository's Team page shows who has which role there and why: the
// code host's owners and a role given on the workspace, read-only, with a
// link to the workspace's People tab to change them. Roles are given on
// the workspace only (#808), so a project's People tab isn't linked.
func TestTeamPeopleSection(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)

	// Nobody has been given a role yet: the code host's owners and a plain
	// empty state.
	code, body := teamWithPeople(ps, "owner")
	if code != 200 {
		t.Fatalf("team: %d %s", code, body)
	}
	mustHave(t, "empty", body, `id="people-title">People`, "The owners of acme on GitHub", "Nobody has been given a role in Mergepace here yet.",
		`href="/w/acme/people"`)
	mustNot(t, "empty", body, `href="`+projectPage+`/people"`)

	if c, b := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"admin"}}); c != 200 {
		t.Fatalf("org grant: %d %s", c, b)
	}
	_, body = teamWithPeople(ps, "owner")
	mustHave(t, "grants", body, "ana", "granted by owner, at organization acme", "Admin", "Change who has a role at organization acme")
	mustNot(t, "grants", body, "Nobody has been given a role in Mergepace here yet.", `name="act" value="remove"`, "Give the role",
		"Change who has a role at project Mobile app")
}
