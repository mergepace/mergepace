package web

import (
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Saving kinds of work through the settings API sets when each was turned on
// for builders (#1737): Mergepace's clock, never the time sent; a change of
// its text, size or files keeps it; off and on again sets a new one.
func TestKindsOnSinceIsMergepaces(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(t0.Unix())
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return time.Unix(clock.Load(), 0).UTC() }}
	h, fl := levelsAPIServer(t, app)
	const url = "/api/v1/levels/settings/kinds?repo=acme/app"
	version := 0.0
	put := func(name string, ks []reviewkinds.Kind) reviewkinds.Kind {
		t.Helper()
		code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, ks, version))
		if code != http.StatusOK {
			t.Fatalf("%s: %d %v", name, code, out)
		}
		version++
		fl.mu.Lock()
		saved, _ := fl.level(apiRepo).Level.Settings[levels.Kinds].Value.([]reviewkinds.Kind)
		fl.mu.Unlock()
		if len(saved) != 1 || saved[0].Builders == nil {
			t.Fatalf("%s saved %+v", name, saved)
		}
		return saved[0]
	}
	kind := func(on bool, text string, sent time.Time) []reviewkinds.Kind {
		return []reviewkinds.Kind{{Name: "Database", Files: []string{"**/*.sql"}, Text: "Locks", Size: reviewkinds.SizeStandard,
			Builders: &reviewkinds.Builders{On: on, Text: text, OnSince: sent}}}
	}
	forged := t0.AddDate(-1, 0, 0)

	if k := put("on", kind(true, "Add first", forged)); !k.Builders.OnSince.Equal(t0) {
		t.Fatalf("turned on: since %v, want Mergepace's %v", k.Builders.OnSince, t0)
	}
	clock.Add(3600)
	if k := put("text changed", kind(true, "Add first, remove later", time.Time{})); !k.Builders.OnSince.Equal(t0) {
		t.Fatalf("text changed: since %v, want it kept at %v", k.Builders.OnSince, t0)
	}
	if k := put("off", kind(false, "Add first", forged)); !k.Builders.OnSince.IsZero() {
		t.Fatalf("off: since %v, want none", k.Builders.OnSince)
	}
	clock.Add(3600)
	if k := put("on again", kind(true, "Add first", t0)); !k.Builders.OnSince.Equal(t0.Add(2 * time.Hour)) {
		t.Fatalf("on again: since %v, want %v", k.Builders.OnSince, t0.Add(2*time.Hour))
	}
}
