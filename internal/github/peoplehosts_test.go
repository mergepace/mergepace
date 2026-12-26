package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/hostpeople"
)

type awayRepo []string

func (a awayRepo) Writers(context.Context) ([]string, error) { return a, nil }

// Each account's repositories are asked of their own host, and nobody of one
// host is taken for someone of another.
func TestPeopleHosts(t *testing.T) {
	t.Parallel()
	owners := http.StatusOK
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orgs/acme/members":
			if owners != http.StatusOK {
				http.Error(w, "{}", owners)
				return
			}
			fmt.Fprint(w, `[{"id":1,"login":"ana"}]`)
		case "/repos/acme/app/collaborators":
			fmt.Fprint(w, `[{"id":1,"login":"ana","permissions":{"admin":true}},{"id":2,"login":"sam"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	h := PeopleHosts{
		Names:  func(context.Context) ([]string, error) { return []string{"acme/app", "gitlab.example:beta/api"}, nil },
		IsMain: func(host string) bool { return host == "github.com" },
		Main:   &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)},
		Away: func(repo string) PeopleAway {
			if strings.Contains(repo, ":") {
				return awayRepo{"Ana"}
			}
			return nil
		},
	}
	acme := hostpeople.Account{Host: "github.com", OwnerID: "50", Login: "acme"}
	beta := hostpeople.Account{Host: "gitlab.example", OwnerID: "50", Login: "gitlab.example:beta"}
	lines := func(l hostpeople.List) string {
		var out []string
		for _, p := range l.People {
			out = append(out, p.Login+": "+p.Line("Host"))
		}
		return strings.Join(out, "\n")
	}
	read := func(want string, unread ...string) {
		t.Helper()
		l, err := hostpeople.Read(t.Context(), h, []hostpeople.Account{acme, beta})
		if got := lines(l); err != nil || got != want || !slices.Equal(l.Unread, unread) {
			t.Errorf("%v, unread %v:\n%s\nwant\n%s", err, l.Unread, got, want)
		}
	}
	read("ana: owner of acme on Host\nAna: can write to 1 repository on Host\nsam: can write to 1 repository on Host", beta.Login)
	owners = http.StatusForbidden
	read("ana: admin of 1 repository on Host\nAna: can write to 1 repository on Host\nsam: can write to 1 repository on Host", "acme", beta.Login)
	owners = http.StatusNotFound // a person's own account
	read("acme: owner of acme on Host\nana: admin of 1 repository on Host\nAna: can write to 1 repository on Host\nsam: can write to 1 repository on Host", beta.Login)

	h.Main = nil
	if _, err := h.Writers(t.Context(), "acme/app"); !errors.Is(err, errNoReader) {
		t.Errorf("no reader: %v", err)
	}
}
