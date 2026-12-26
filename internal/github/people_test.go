package github

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// Who can write to a repository and who owns its organization, by account ID,
// without bots.
func TestPeopleWithAccess(t *testing.T) {
	t.Parallel()
	var asked []string
	refuse := 0
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.RequestURI())
		if refuse != 0 {
			http.Error(w, "{}", refuse)
			return
		}
		fmt.Fprint(w, `[{"id":1,"login":"ann","type":"User","permissions":{"admin":true}},{"id":2,"login":"ci[bot]","type":"Bot"},{"id":3,"login":"bob","type":"User"}]`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
	want := []Person{{ID: 1, Login: "ann", Admin: true}, {ID: 3, Login: "bob"}}
	if got, err := c.Writers(t.Context(), "acme", "app"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("writers %+v, %v", got, err)
	}
	if got, err := c.OrgOwners(t.Context(), "acme", "app"); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("owners %+v, %v", got, err)
	}
	if want := []string{"/repos/acme/app/collaborators?affiliation=all&permission=push&per_page=100&page=1", "/orgs/acme/members?role=admin&per_page=100&page=1"}; !reflect.DeepEqual(asked, want) {
		t.Errorf("asked %q", asked)
	}
	for status, want := range map[int]error{403: ErrNoMembersRead, 404: ErrNotOrg} {
		refuse = status
		if _, err := c.OrgOwners(t.Context(), "acme", "app"); !errors.Is(err, want) {
			t.Errorf("owners refused with %d: %v, want %v", status, err, want)
		}
	}
}
