package web

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// noTrials is a learn.Store with no trial.
type noTrials struct{ learn.Store }

func (noTrials) Open(context.Context, string) (learn.Trial, bool, error) {
	return learn.Trial{}, false, nil
}
func (noTrials) Results(context.Context, string, int) ([]learn.Trial, error) { return nil, nil }

// The trial job works for a quiet repository, whose ID or owner isn't kept
// in memory, and for one whose saved settings are another repository's or
// record no ID: each run failed, so after 5 the job counted as broken
// (#1012). None of them asks the code host.
func TestLearningJobWithoutAKeptID(t *testing.T) {
	t.Parallel()
	kept := func(t *testing.T, x *applySite, id string) {
		x.app.RepoIDs = &github.RepoIDs{Now: x.app.Now, Fetch: func(context.Context, string, string) (string, error) { return id, nil }}
		if _, err := x.app.RepoIDs.Current(t.Context(), "acme/app"); err != nil {
			t.Fatal(err)
		}
	}
	saved := func(t *testing.T, x *applySite, host, id string) {
		st := settings.From("acme/app", x.app.Config)
		st.Host, st.RepoID = host, id
		if n, _ := x.app.Settings.Restore([]settings.Settings{st}); n != 1 {
			t.Fatal("the saved settings weren't taken")
		}
	}
	for name, c := range map[string]struct {
		set     func(t *testing.T, x *applySite)
		unknown bool
	}{
		"the ID isn't kept": {func(t *testing.T, x *applySite) {
			x.app.levelsRepoOf = nil
			x.app.RepoIDs = &github.RepoIDs{Now: x.app.Now, Fetch: func(context.Context, string, string) (string, error) {
				t.Error("the trial job read a repository's ID from the code host")
				return "", errors.New("down")
			}}
		}, true},
		"the owner isn't kept": {func(t *testing.T, x *applySite) {
			kept(t, x, "9")
			x.app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
				return store.Repository{}, settings.ErrRepoIDUnknown
			}
		}, true},
		"settings without an ID": {func(t *testing.T, x *applySite) {
			kept(t, x, "9")
			saved(t, x, "", "")
		}, true},
		"settings of the repository it replaced": {func(t *testing.T, x *applySite) {
			kept(t, x, "9")
			saved(t, x, x.app.GitHub.Host(), "4")
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			x, src := newLearnSite(t)
			x.app.Usage = newFakeStats()
			c.set(t, x)
			r := &runner.Runner{Store: noTrials{}, Source: src}
			if next, err := r.Run(t.Context(), "acme/app", x.now); err != nil || !next.Equal(x.now.Add(runner.IdleEvery)) {
				t.Fatalf("next %v, %v; want %v and no error", next, err, x.now.Add(runner.IdleEvery))
			}
			for what, read := range map[string]func(context.Context) error{
				"number": func(ctx context.Context) error { _, err := src.Facts(ctx, "acme/app", reviewers, x.now); return err },
				"text": func(ctx context.Context) error {
					_, err := src.TextFacts(ctx, "acme/app", runner.RoleBuilder, x.now)
					return err
				},
			} {
				if err := read(t.Context()); errors.Is(err, runner.ErrNotKnown) != c.unknown || (err != nil) != c.unknown {
					t.Errorf("%s facts gave %v; want not known: %v", what, err, c.unknown)
				}
			}
		})
	}
}

// A level that really can't be read is still a failure (#1012).
func TestLearningJobStillFailsOnABadRead(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	x.app.Usage = newFakeStats()
	x.app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{}, errors.New("the database is away")
	}
	r := &runner.Runner{Store: noTrials{}, Source: src}
	if next, err := r.Run(t.Context(), "acme/app", x.now); err == nil {
		t.Fatalf("no error, next %v", next)
	}
}
