package config

import (
	"strings"
	"testing"
)

// A valid orgs: block: hosts left out fall to the one host listed,
// logins and paths are read in lower case, the slug comes from the name.
func TestServerOrgsValid(t *testing.T) {
	t.Parallel()
	c, err := hostsParse(`orgs:
  - name: FABRIKAM
    accounts:
      - owner: Mergepace
      - host: GitHub.com
        owner: octo-owner
    projects:
      - name: Mergepace
        repos: [mergepace/mergepace, Mergepace/Site]
      - name: Empty
  - name: Acme Labs
    slug: acme
    accounts:
      - owner: acme
`)
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.ServerOrgs()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Slug != "fabrikam" || list[1].Slug != "acme" {
		t.Fatalf("%+v", list)
	}
	a := list[0].Accounts
	if len(a) != 2 || a[0].Host != "github.com" || a[0].Owner != "mergepace" || a[1].Host != "github.com" || a[1].Owner != "octo-owner" {
		t.Fatalf("accounts %+v", a)
	}
	p := list[0].Projects
	if len(p) != 2 || p[0].Name != "Mergepace" || strings.Join(p[0].Repos, ",") != "mergepace/mergepace,mergepace/site" || len(p[1].Repos) != 0 {
		t.Fatalf("projects %+v", p)
	}
	// No orgs: is none.
	if list, err := Default().ServerOrgs(); err != nil || list != nil {
		t.Fatalf("%v %v", list, err)
	}
}

// Refused at load, with a sentence naming what to change.
func TestServerOrgsRefused(t *testing.T) {
	t.Parallel()
	gl := "hosts:\n  - kind: github\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    secret_env: S\n"
	for _, tc := range []struct{ name, body, want string }{
		{"account in two organizations", "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n  - name: B\n    accounts: [{owner: Acme}]\n",
			"account acme on github.com is listed under A and B"},
		{"repository from an account not linked", "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n    projects: [{name: P, repos: [beta/app]}]\n",
			"repository beta/app is from account beta, which isn't connected to A"},
		{"repository from another organization's account", "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n  - name: B\n    accounts: [{owner: beta}]\n    projects: [{name: P, repos: [acme/app]}]\n",
			"which isn't connected to B (it is listed under A)"},
		{"host left out with several hosts", gl + "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n",
			"account 1 needs host: this server lists several hosts (github.com, gl.example.com)"},
		{"host not listed", "orgs:\n  - name: A\n    accounts: [{host: gitlab.com, owner: acme}]\n",
			`host "gitlab.com" isn't in hosts:`},
		{"an owner ID instead", "orgs:\n  - name: A\n    accounts: [{owner: acme, owner_id: 5}]\n", "owner_id"},
		{"same name", "orgs:\n  - name: A\n  - name: a\n", "are the same name"},
		{"same slug", "orgs:\n  - name: A b\n  - name: A-B\n", "both have the address a-b"},
		{"no name", "orgs:\n  - accounts: [{owner: acme}]\n", "workspace 1: A workspace needs a name"},
		{"repository twice", "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n    projects:\n      - {name: P, repos: [acme/app]}\n      - {name: Q, repos: [acme/app]}\n",
			"repository acme/app is listed in A, project P and in A, project Q"},
		{"not a path", "orgs:\n  - name: A\n    accounts: [{owner: acme}]\n    projects: [{name: P, repos: [app]}]\n", "isn't a repository path"},
		{"project twice", "orgs:\n  - name: A\n    projects: [{name: P}, {name: p}]\n", "lists project p twice"},
	} {
		_, err := hostsParse(tc.body)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}
