// Package githubissues is the task source for GitHub issues: an adapter
// that registers itself in sources.Default. The server imports it for that.
package githubissues

import (
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

func init() { sources.Default.Register(Source()) }

// Source is the task source for open GitHub issues with the task label. Its
// labels, and the code host it reads, are the repository's settings, which
// the router fills in as it does today (route.Router.sources), so it takes
// no options of its own.
func Source() sources.Source {
	return sources.Source{
		Spec: integration.Spec{
			Name:  config.SourceGitHub,
			Title: "GitHub issues",
			Area:  integration.AreaTaskSource,
			Docs:  "docs/tasks.md",
		},
		Ref:      taskhelp.MustPattern(route.GitHubRefPattern),
		Examples: []string{"#12", "#123456789"},
		New: func(opts, secrets map[string]string, _ *integration.Client) (route.TaskSource, error) {
			if err := sources.NoOptions(config.SourceGitHub, opts, secrets); err != nil {
				return nil, err
			}
			return route.GitHubIssues{}, nil
		},
	}
}
