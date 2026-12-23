package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/label"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// labelKind is the issue label kind. The server gives it labelHost before
// it serves; until then it starts nothing.
var labelKind = &label.Kind{}

// labelHost is the label kind's Host on GitHub: the router picks and claims
// the task, and the GitHub client adds the label.
type labelHost struct {
	router *route.Router
	gh     interface {
		AddIssueLabel(ctx context.Context, owner, name string, number int, label string) error
	}
	leases *lease.Store
}

var _ label.Host = labelHost{}

// Assign gives agent its next task, as next_task would, and says which
// issue to label. A task that isn't a GitHub issue (another task source's)
// can't be labelled: its claim is given back and nothing is assigned.
func (h labelHost) Assign(ctx context.Context, repo, agent string) (label.Assigned, bool, error) {
	res, err := h.router.Next(ctx, repo, agent)
	if err != nil {
		return label.Assigned{}, false, err
	}
	if res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
		return label.Assigned{}, false, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(res.Task.Ref, "#"))
	if !strings.HasPrefix(res.Task.Ref, "#") || err != nil || n < 1 {
		h.Release(res.Lease.ID)
		return label.Assigned{}, false, nil
	}
	return label.Assigned{Ref: res.Task.Ref, Issue: n, LeaseID: res.Lease.ID}, true, nil
}

// Release gives the claim back.
func (h labelHost) Release(leaseID string) { _ = h.leases.Release(leaseID) }

// AddLabel adds the label through the GitHub client. A 403 or 404 is
// label.ErrNoAccess (Issues: write isn't granted).
func (h labelHost) AddLabel(ctx context.Context, repo string, issue int, name string) error {
	owner, repoName, _ := strings.Cut(repo, "/")
	err := h.gh.AddIssueLabel(ctx, owner, repoName, issue, name)
	var ge *github.Error
	if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) {
		return label.ErrNoAccess
	}
	return err
}

// launcherLabels is repo's label launchers' labels, for route.Router's
// LauncherLabels: from the launchers of repo that exist (paused and broken
// ones too: the label is still on its issues).
func launcherLabels(list func(repo string) []launcher.Launcher) func(repo string) []string {
	return func(repo string) []string {
		var out []string
		for _, l := range list(repo) {
			if l.Kind == launcher.KindIssueLabel {
				out = append(out, l.URL)
			}
		}
		return out
	}
}
