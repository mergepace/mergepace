package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	t.Parallel()
	mod := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, c := range []struct {
		name, set string
		info      *debug.BuildInfo
		want      string
	}{
		{"go install uses the module version", "unknown", mod("v0.1.1"), "v0.1.1"},
		{"empty flag uses the module version", "", mod("v0.1.1"), "v0.1.1"},
		{"ldflags wins", "v9.9.9", mod("v0.1.1"), "v9.9.9"},
		{"checkout build is unknown", "unknown", mod("(devel)"), "unknown"},
		{"no version is unknown", "unknown", mod(""), "unknown"},
		{"no build info is unknown", "unknown", nil, "unknown"},
	} {
		if got := resolveVersion(c.set, c.info); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
