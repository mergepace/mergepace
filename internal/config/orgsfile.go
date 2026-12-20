package config

import (
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// OrgEntry is one organization in the server file's orgs: list
// (docs/design/orgs, "Server file, API and MCP"):
//
//	orgs:
//	  - name: FABRIKAM
//	    slug: fabrikam            # optional: made from the name
//	    accounts:
//	      - owner: mergepace  # host: optional when hosts: lists one
//	    projects:
//	      - name: Mergepace
//	        repos: [mergepace/mergepace]
//
// Only the server's own file counts (ServerOrgs).
type OrgEntry struct {
	Name     string            `yaml:"name"`
	Slug     string            `yaml:"slug"`
	Accounts []OrgAccountEntry `yaml:"accounts"`
	Projects []OrgProjectEntry `yaml:"projects"`
}

// OrgAccountEntry is a code account an organization links: the host's ID
// as hosts: gives it (github.com, gitlab.example.com) and the owner's
// login there. Never its owner ID: Mergepace learns that from the host.
type OrgAccountEntry struct {
	Host  string `yaml:"host"`
	Owner string `yaml:"owner"`
}

// OrgProjectEntry is a project an organization holds: its name and its
// repositories as owner/name.
type OrgProjectEntry struct {
	Name  string   `yaml:"name"`
	Repos []string `yaml:"repos"`
}

// ServerOrgs is the server file's orgs:, checked (workspaces.CleanFile), each
// account's host filled in: left out, it is the one host hosts: lists
// (github.com when hosts: is left out); with several hosts it must be
// given. A host hosts: doesn't list is refused.
func (c Config) ServerOrgs() ([]workspaces.FileWorkspace, error) {
	if len(c.Orgs) == 0 {
		return nil, nil
	}
	hs := c.Hosts()
	ids := make([]string, len(hs))
	for i, h := range hs {
		ids[i] = h.ID
	}
	list := make([]workspaces.FileWorkspace, len(c.Orgs))
	for i, e := range c.Orgs {
		o := workspaces.FileWorkspace{Name: e.Name, Slug: e.Slug}
		for j, a := range e.Accounts {
			host := strings.TrimSpace(a.Host)
			switch {
			case host == "" && len(hs) == 1:
				host = hs[0].ID
			case host == "":
				return nil, fmt.Errorf("orgs: %s: account %d needs host: this server lists several hosts (%s), so name the one it is on", orgLabel(e, i), j+1, strings.Join(ids, ", "))
			default:
				h, ok := c.HostByID(host)
				if !ok {
					return nil, fmt.Errorf("orgs: %s: account %d: host %q isn't in hosts:. Use one of: %s", orgLabel(e, i), j+1, host, strings.Join(ids, ", "))
				}
				host = h.ID
			}
			o.Accounts = append(o.Accounts, workspaces.FileAccount{Host: host, Owner: a.Owner})
		}
		for _, p := range e.Projects {
			o.Projects = append(o.Projects, workspaces.FileProject{Name: p.Name, Repos: p.Repos})
		}
		list[i] = o
	}
	return workspaces.CleanFile(list)
}

// orgLabel names the i-th entry in a sentence: its name, else its place.
func orgLabel(e OrgEntry, i int) string {
	if n := strings.TrimSpace(e.Name); n != "" {
		return n
	}
	return fmt.Sprintf("organization %d", i+1)
}

func (c Config) validateOrgs() error {
	_, err := c.ServerOrgs()
	return err
}
