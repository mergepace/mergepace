package web

import (
	"net/http"
	"strings"
	"testing"
)

// Team draws at once and People fills in behind it: the page has a frame
// that asks for the part, and none of the people (who ask the code host).
func TestTeamDrawsPeopleBehindThePage(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	code, page := ps.page("owner", "GET", "/r/acme/app/team", nil)
	if code != http.StatusOK {
		t.Fatalf("team: %d %s", code, page)
	}
	mustHave(t, "page", page, `hx-get="/r/acme/app/agents/people"`, `id="people-title">People`, "Reading…")
	mustNot(t, "page", page, "The owners of acme on GitHub")

	_, body := teamWithPeople(ps, "owner")
	if !strings.Contains(body, "The owners of acme on GitHub") {
		t.Errorf("the part doesn't fill in the people:\n%s", body)
	}
	// Without script it goes to the page.
	if c, _ := ps.page("owner", "GET", "/r/acme/app/agents/people", nil); c != http.StatusSeeOther {
		t.Errorf("the part without script: %d, want a redirect to Team", c)
	}
}
