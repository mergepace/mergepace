package route

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

func TestNextNoSourceOn(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.Config.Tasks.Sources = []string{}
	res := next(t, r, "builder-1")
	if res.Status != Empty || res.Why != NoFreeTask || res.Task != nil {
		t.Fatalf("got %+v, want empty", res)
	}
	const want = "No task sources are on for this repository; turn one on in Rules"
	if res.Reason != want {
		t.Fatalf("reason %q, want %q", res.Reason, want)
	}
}

func TestNextGitHubOnOrDefault(t *testing.T) {
	t.Parallel()
	for name, srcs := range map[string][]string{"default": nil, "github": {config.SourceGitHub}, "github and builtin": {config.SourceGitHub, config.SourceBuiltin}} {
		r := newRouter(t, baseFake())
		r.Config.Tasks.Sources = srcs
		if res := next(t, r, "builder-1"); res.Status != Assigned {
			t.Errorf("%s: got %+v, want assigned", name, res)
		}
	}
}

// Only the sources turned on are asked, once Sources is set.
func TestSourcesAskedOnlyWhenOn(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{listSource{name: "github"}, listSource{name: "builtin"}}
	if got := len(r.sources("acme/app", r.Config)); got != 2 {
		t.Fatalf("Sources unset: %d sources, want both", got)
	}
	cfg := r.Config
	cfg.Tasks.Sources = []string{config.SourceBuiltin}
	if got := r.sources("acme/app", cfg); len(got) != 1 || got[0].Name() != "builtin" {
		t.Fatalf("got %v, want builtin only", got)
	}
}
