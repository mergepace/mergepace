package web

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// #5856: the bell counts the items only this viewer sees (the finished
// token-key rotation, GitHub calls running low), so it shows the same
// number as Today › Needs you.
func TestViewerItems(t *testing.T) {
	t.Parallel()
	reset := time.Date(2026, 12, 5, 17, 0, 0, 0, time.UTC)
	now := reset.Add(-20 * time.Minute)
	use := github.HourUse{Calls: map[string]int{"page": 3600}, Limit: 5000, Remaining: 1400, Reset: reset}
	r := httptest.NewRequest("GET", "/", nil)
	repos := []string{"acme/app", "acme/web"}
	ctx := context.Background()

	s := &Server{Router: &route.Router{Src: useSource{use: use}}, Now: func() time.Time { return now }}
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 1 {
		t.Fatalf("calls low on one installation: %d, want 1 (the same text counts once)", n)
	}
	s.RotationLeft = func() string { return "MERGEPACE_TOKEN_KEY_OLD" }
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 2 {
		t.Fatalf("with a finished rotation: %d, want 2", n)
	}
	s.RotationLeft = func() string { return "" }
	s.Router = &route.Router{Src: useSource{use: github.HourUse{Limit: 5000, Remaining: 4000, Reset: reset}}}
	if n := needslist.New(viewerItems(ctx, s, r, repos)).Count(); n != 0 {
		t.Fatalf("nothing to show: %d, want 0", n)
	}
}
