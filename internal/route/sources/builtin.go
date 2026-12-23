package sources

import (
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

func init() { Default.Register(Builtin()) }

// Builtin is the task source for Mergepace's own task list. Its tasks live
// in Mergepace's database, which the server gives it when it wires the
// router, so it takes no options of its own; until then every call says the
// list isn't available.
func Builtin() Source {
	return Source{
		Spec: integration.Spec{
			Name:  config.SourceBuiltin,
			Title: "Mergepace's task list",
			Area:  integration.AreaTaskSource,
			Docs:  "docs/tasks.md",
		},
		Ref:      taskhelp.MustPattern(route.BuiltinRefPattern),
		Examples: []string{"mp-1a2b3c", "docs"},
		New: func(opts, secrets map[string]string, _ *integration.Client) (route.TaskSource, error) {
			if err := NoOptions(config.SourceBuiltin, opts, secrets); err != nil {
				return nil, err
			}
			return &route.Builtin{}, nil
		},
	}
}
