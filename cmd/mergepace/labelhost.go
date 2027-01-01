package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/label"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web"
)

// labelKind is the issue label kind. serve gives it labelHost before it
// serves (connectLabelKind); until then it starts nothing.
var labelKind = &label.Kind{}

// connectLabelKind gives the label kind its host: the server's router and
// claims pick and claim the task, gh adds the label, and app (nil without
// the GitHub App) tells before a launcher is added whether its
// installation may write issues. Call it once, before serving, as
// connectStartEvent.
func connectLabelKind(router *route.Router, leases *lease.Store, gh labeler, app *ghapp.App) {
	labelKind.Host = labelHost{router: router, gh: gh, leases: leases, canLabel: appCanLabel(app)}
}

// appCanLabel is whether app's installation on a repository has Issues:
// write (from its saved installation, read again when it expires); nil
// without the App: a token's own rights can't be read before a write, so
// the first start tells.
func appCanLabel(app *ghapp.App) func(ctx context.Context, repo string) (bool, error) {
	if app == nil {
		return nil
	}
	return func(ctx context.Context, repo string) (bool, error) {
		owner, name, _ := strings.Cut(repo, "/")
		a, err := app.Access(ctx, owner, name)
		if err != nil {
			return false, err
		}
		return a.Allows("issues"), nil
	}
}

// labeler adds a label to an issue: the GitHub client.
type labeler interface {
	AddIssueLabel(ctx context.Context, owner, name string, number int, label string) error
}

// labelHost is the label kind's Host on GitHub: the router picks and claims
// the task, and the GitHub client adds the label.
type labelHost struct {
	router *route.Router
	gh     labeler
	leases *lease.Store
	// canLabel, when set, says whether Mergepace may add labels on a
	// repository (label.AccessChecker).
	canLabel func(ctx context.Context, repo string) (bool, error)
}

var (
	_ label.Host          = labelHost{}
	_ label.AccessChecker = labelHost{}
)

// CanLabel is canLabel's answer; true when it isn't set (the first start
// then tells).
func (h labelHost) CanLabel(ctx context.Context, repo string) (bool, error) {
	if h.canLabel == nil {
		return true, nil
	}
	return h.canLabel(ctx, repo)
}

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

// labelsKeep is how long a repository's label launchers' labels are kept
// before the launcher store is read again: a launcher added or removed
// counts within a minute. labelsMax caps the repositories kept, at most
// labelsShare of them one owner's, so one organization never pushes out
// another's.
const (
	labelsKeep  = time.Minute
	labelsMax   = 2000
	labelsShare = 500
	labelsRead  = 5 * time.Second
)

// keptLabels is one repository's labels and when they were read.
type keptLabels struct {
	labels []string
	at     time.Time
}

// launcherLabels is repo's label launchers' labels, for route.Router's
// LauncherLabels: from the launchers of repo that exist (paused and broken
// ones too: the label is still on its issues, but not one whose agent has
// closed, as nobody works on those), read through read and kept
// for labelsKeep. While read fails, the labels last read are kept (the
// router's settings read doesn't wait on it again), and with none read yet
// there are none to add. nil read adds none.
func launcherLabels(read func(ctx context.Context, repo string) ([]launcher.Launcher, error), now func() time.Time, log *slog.Logger) func(repo string) []string {
	kept := listcache.NewLRU[string, keptLabels](labelsMax, labelsShare, func(repo string) string {
		owner, _, _ := strings.Cut(repo, "/")
		return owner
	})
	return func(repo string) []string {
		if read == nil {
			return nil
		}
		key := strings.ToLower(repo)
		t := now()
		got, ok := kept.Get(key)
		if ok && t.Sub(got.at) < labelsKeep && !t.Before(got.at) {
			return got.labels
		}
		ctx, cancel := context.WithTimeout(context.Background(), labelsRead)
		ls, err := read(ctx, repo)
		cancel()
		if err != nil {
			if log != nil {
				log.Warn("reading the label launchers", "repo", repo, "err", err)
			}
			// Asked again after labelsKeep, not on every settings read.
			kept.Put(key, keptLabels{labels: got.labels, at: t})
			return got.labels
		}
		var out []string
		for _, l := range ls {
			if l.Kind == launcher.KindIssueLabel && label.Closed(l.URL) == "" {
				out = append(out, l.URL)
			}
		}
		kept.Put(key, keptLabels{labels: out, at: t})
		return out
	}
}

// storeLaunchers reads a repository's own launchers from app's launcher
// store, which the database sets before serving: none without one.
func storeLaunchers(app *web.Server) func(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	return func(ctx context.Context, repo string) ([]launcher.Launcher, error) {
		if app.Launch.Store == nil {
			return nil, nil
		}
		return app.Launch.Store.RepoLaunchers(ctx, repo)
	}
}
