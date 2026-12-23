package main

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/route/sources"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
)

// The server offers every registered tracker, and only those that take a
// connection.
func TestTrackersAreOffered(t *testing.T) {
	t.Parallel()
	var names []string
	for _, k := range connected.Kinds(&sources.Default) {
		names = append(names, k.Name())
		if c, ok := integration.Connectables().Lookup(k.Name()); !ok || c.Spec().Area != integration.AreaTaskSource {
			t.Errorf("a repository can't connect to %s", k.Name())
		}
	}
	for _, want := range []string{"clickup", "gitlab", "jira", "linear"} {
		if !slices.Contains(names, want) {
			t.Errorf("%s isn't offered: %v", want, names)
		}
	}
	if slices.Contains(names, "github") || slices.Contains(names, "builtin") {
		t.Errorf("offered with nothing to connect: %v", names)
	}
}
