package sources_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

func TestKindNamesTheClientAsTheSpec(t *testing.T) {
	t.Parallel()
	spec := integration.Spec{Name: "demo", Title: "Demo", Area: integration.AreaTaskSource}
	var got *integration.Client
	s := sources.Kind(spec, taskhelp.MustPattern(`^DEMO-[0-9]+$`), []string{"DEMO-1"},
		func(_, _ map[string]string, c *integration.Client) (route.TaskSource, error) {
			got = c
			return nil, nil
		})
	if s.Name() != "demo" || len(s.Examples) != 1 || !s.Ref.Owns("DEMO-1") {
		t.Fatalf("source %+v: want the spec, ref and examples given", s)
	}
	if _, err := s.New(nil, nil); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Name != "demo" || got.Title != "Demo" {
		t.Fatalf("client %+v: want one named and titled as the spec", got)
	}
}
