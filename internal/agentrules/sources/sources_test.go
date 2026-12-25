package sources_test

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
)

// A source that can only answer "isn't connected" is never readable, so no
// list offers it; only git and web need no connection.
func TestRegisteredSourcesNeedingAConnectionAreNotReadable(t *testing.T) {
	t.Parallel()
	noConnection := []string{"git", "web"}
	if len(sources.Default.Names()) <= len(noConnection) {
		t.Fatal("the connected sources aren't registered: the test would miss them")
	}
	for _, n := range sources.Default.Names() {
		src, _ := sources.Default.Lookup(n)
		_, isConn := src.(sources.Connectable)
		if !isConn && !slices.Contains(noConnection, n) {
			t.Errorf("%s needs a connection but doesn't say whether it has one: implement Connected()", n)
		}
		if isConn && sources.Readable(src) {
			t.Errorf("%s is registered with no connection, so it must not be readable", n)
		}
		if !isConn && !sources.Readable(src) {
			t.Errorf("%s needs no connection and must be readable", n)
		}
	}
	if !sources.Readable(&sources.Notion{Connection: func(context.Context) (integration.Connection, error) { return integration.Connection{}, nil }}) {
		t.Error("a source with a connection must be readable")
	}
}
