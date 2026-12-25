package gitlab

import (
	"context"
	"strconv"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.MemberRepos = (*Adapter)(nil)

// MemberRepos lists the projects where the token's person is a member who can
// read the code (Reporter or more; GitLab filters them), without those archived.
func (a *Adapter) MemberRepos(ctx context.Context) ([]string, error) {
	page, err := list[struct {
		ID int64 `json:"id"`
	}](ctx, a, "/projects"+query("membership", "true", "min_access_level", strconv.Itoa(levelReporter), "archived", "false", "simple", "true", "per_page", pageSize))
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(page.Items))
	for _, p := range page.Items {
		if p.ID > 0 {
			ids = append(ids, strconv.FormatInt(p.ID, 10))
		}
	}
	return ids, nil
}
