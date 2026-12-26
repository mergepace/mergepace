package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Person is an account with access, as a list of people names it.
type Person struct {
	ID    int64
	Login string
	Admin bool // of the repository asked about
}

// personPages is how many pages of 100 people one list reads at most.
const personPages = 5

type personAnswer struct {
	ID          int64  `json:"id"`
	Login       string `json:"login"`
	Type        string `json:"type"`
	Permissions struct {
		Admin bool `json:"admin"`
	} `json:"permissions"`
}

// readPeople reads the pages of a list of accounts, bots left out. A longer list
// than personPages is cut: it is for a page to show, never a decision.
func readPeople(read func(page int, out *[]personAnswer) error) ([]Person, error) {
	var out []Person
	for page := 1; page <= personPages; page++ {
		var batch []personAnswer
		if err := read(page, &batch); err != nil {
			return nil, err
		}
		for _, u := range batch {
			if u.ID > 0 && u.Login != "" && !strings.EqualFold(u.Type, "Bot") && !strings.HasSuffix(u.Login, "[bot]") {
				out = append(out, Person{ID: u.ID, Login: u.Login, Admin: u.Permissions.Admin})
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// Writers are the people who can write to owner/name, from every source of
// access. It needs only the repository's Metadata: read permission.
func (c *Client) Writers(ctx context.Context, owner, name string) ([]Person, error) {
	ctx = asInstallation(ctx) // who has access: never a person's own view
	return readPeople(func(page int, out *[]personAnswer) error {
		return c.get(ctx, repoPath(owner, name)+fmt.Sprintf("/collaborators?affiliation=all&permission=push&per_page=100&page=%d", page), out)
	})
}

// OrgOwners are the owners of owner's organization, read with the token of
// owner/name, one of its repositories, and the App's organization permission
// "Members: read" (ErrNoMembersRead without it). A personal account isn't an
// organization: ErrNotOrg.
func (c *Client) OrgOwners(ctx context.Context, owner, name string) ([]Person, error) {
	ctx = asInstallation(ctx)
	all, err := readPeople(func(page int, out *[]personAnswer) error {
		return c.getForRepo(ctx, owner, name, "/orgs/"+url.PathEscape(owner)+fmt.Sprintf("/members?role=admin&per_page=100&page=%d", page), out)
	})
	var ge *Error
	if errors.As(err, &ge) {
		switch ge.Status {
		case http.StatusForbidden:
			return nil, ErrNoMembersRead
		case http.StatusNotFound:
			return nil, ErrNotOrg
		}
	}
	return all, err
}

// ErrNotOrg is OrgOwners' error for an account that is a person's.
var ErrNotOrg = errors.New("github: the account isn't an organization")
