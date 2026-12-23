package sources

import (
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// Kind makes the Source of a task source whose constructor takes the
// integration client it calls through: the client is named as the Spec
// names the source and titled as its Spec does.
func Kind(spec integration.Spec, ref taskhelp.Pattern, examples []string,
	build func(opts, secrets map[string]string, c *integration.Client) (route.TaskSource, error)) Source {
	return Source{
		Spec:     spec,
		Ref:      ref,
		Examples: examples,
		New: func(opts, secrets map[string]string) (route.TaskSource, error) {
			return build(opts, secrets, &integration.Client{Name: spec.Name, Title: spec.Title})
		},
	}
}
