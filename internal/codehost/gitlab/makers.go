package gitlab

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// makersQuery asks for the account behind each commit of a merge request. Only
// GraphQL matches a commit's email address to an account.
const makersQuery = `query($project: ID!, $number: String!) { projects(ids: [$project]) { nodes { mergeRequest(iid: $number) {
	author { id username }
	commits(first: 100) { pageInfo { hasNextPage } nodes { author { id username } } }
	committers(first: 100) { pageInfo { hasNextPage } nodes { id username } }
} } } }`

type gqlUser struct {
	ID       string `json:"id"` // gid://gitlab/User/7
	Username string `json:"username"`
}

func (u *gqlUser) account() (codehost.Account, bool) {
	if u == nil {
		return codehost.Account{}, false
	}
	id := strings.TrimPrefix(u.ID, "gid://gitlab/User/")
	return codehost.Account{ID: id, Login: u.Username}, numeric(id) && u.Username != ""
}

type gqlPage struct {
	HasNextPage bool `json:"hasNextPage"`
}

// pushed is the note GitLab leaves under the name of who pushed commits.
var pushed = regexp.MustCompile(`^added [0-9]+ (new )?commits?\b`)

// Makers are who opened the merge request, wrote or committed each of its
// commits, and pushed to it since. A commit's account is told by its email
// address; one with an address nobody there has confirmed is ErrMakersUnknown,
// and so are more commits than are read and a server that can't answer this.
func (a *Adapter) Makers(ctx context.Context, repoID string, number int) ([]codehost.Account, error) {
	if !numeric(repoID) || number <= 0 {
		return nil, codehost.ErrNotFound
	}
	notes, err := a.notes(ctx, repoID, number)
	if err != nil && !errors.Is(err, errTooManyNotes) {
		return nil, err
	}
	known := err == nil
	var out []codehost.Account
	seen := map[string]bool{}
	add := func(acc codehost.Account, ok bool) {
		if ok && !seen[acc.ID] {
			seen[acc.ID], out = true, append(out, acc)
		}
		known = known && ok
	}
	for _, n := range notes {
		if n.System && pushed.MatchString(n.Body) {
			add(codehost.Account{ID: strconv.FormatInt(n.Author.ID, 10), Login: n.Author.Username}, n.Author.ID > 0 && n.Author.Username != "")
		}
	}
	var in = map[string]any{"query": makersQuery, "variables": map[string]string{"project": "gid://gitlab/Project/" + repoID, "number": strconv.Itoa(number)}}
	var got struct {
		Data struct {
			Projects struct {
				Nodes []struct {
					MergeRequest *struct {
						Author  *gqlUser `json:"author"`
						Commits struct {
							PageInfo gqlPage `json:"pageInfo"`
							Nodes    []struct {
								Author *gqlUser `json:"author"`
							} `json:"nodes"`
						} `json:"commits"`
						Committers struct {
							PageInfo gqlPage    `json:"pageInfo"`
							Nodes    []*gqlUser `json:"nodes"`
						} `json:"committers"`
					} `json:"mergeRequest"`
				} `json:"nodes"`
			} `json:"projects"`
		} `json:"data"`
	}
	if err := a.callURL(ctx, http.MethodPost, a.base+"/api/graphql", in, &got); err != nil {
		var e *integration.Error
		if errors.As(err, &e) && e.Status >= 400 && e.Status < 500 && e.Status != http.StatusTooManyRequests {
			return out, codehost.ErrMakersUnknown
		}
		return nil, err
	}
	nodes := got.Data.Projects.Nodes
	if len(nodes) != 1 || nodes[0].MergeRequest == nil || len(nodes[0].MergeRequest.Commits.Nodes) == 0 {
		return out, codehost.ErrMakersUnknown
	}
	m := nodes[0].MergeRequest
	add(m.Author.account())
	for _, c := range m.Commits.Nodes {
		add(c.Author.account())
	}
	for _, u := range m.Committers.Nodes {
		add(u.account())
	}
	if !known || m.Commits.PageInfo.HasNextPage || m.Committers.PageInfo.HasNextPage {
		return out, codehost.ErrMakersUnknown
	}
	return out, nil
}
