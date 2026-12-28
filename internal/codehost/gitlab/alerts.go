package gitlab

import (
	"context"
	"errors"

	"github.com/mergepace/mergepace/internal/codehost"
)

var _ codehost.AlertReader = (*Adapter)(nil)

// OpenAlerts reads the project's vulnerability report: one that was detected
// or confirmed, and not dismissed or resolved since, is open. GitLab lists the
// closed ones too. It has the report on its Ultimate plan and shows it to
// people with at least the Developer role; to others it says there is none.
func (a *Adapter) OpenAlerts(ctx context.Context, repoID string) (int, error) {
	if !numeric(repoID) {
		return 0, codehost.ErrNotFound
	}
	found, err := list[struct {
		State string `json:"state"`
	}](ctx, a, "/projects/"+repoID+"/vulnerabilities"+query("per_page", pageSize))
	if errors.Is(err, codehost.ErrNotFound) {
		return 0, codehost.ErrUnsupported
	}
	if err != nil {
		return 0, err
	}
	for _, v := range found.Items {
		if v.State != "resolved" && v.State != "dismissed" { // a state it doesn't know counts as open
			return 1, nil
		}
	}
	if found.More {
		return 0, errors.New("GitLab lists more vulnerabilities than Mergepace reads, so it can't tell whether one is open")
	}
	return 0, nil
}
