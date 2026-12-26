package web

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The train goes in the merge line's order (#1166): a security fix first,
// then the one that unblocks more tasks; with nothing known, oldest first.
func TestTrainLineOrder(t *testing.T) {
	t.Parallel()
	order := func(line lineFacts) []int {
		app, _, mem, _ := trainSite(t)
		app.train().line = func(context.Context, string) lineFacts { return line }
		ready(app, 1, 2)
		var got []int
		for _, p := range running(t, mem).Pulls {
			got = append(got, p.PR)
		}
		return got
	}
	if got := order(lineFacts{waiting: map[int]int{2: 3}}); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("#2 unblocks tasks and should go first: %v", got)
	}
	if got := order(lineFacts{waiting: map[int]int{1: 3}, security: map[int]bool{2: true}}); !slices.Equal(got, []int{2, 1}) {
		t.Errorf("security fix #2 should go first: %v", got)
	}
	if got := order(lineFacts{}); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("nothing known keeps the order: %v", got)
	}
}

func TestTrainLineSaysWhoGoesFirst(t *testing.T) {
	t.Parallel()
	app, _, _, _ := trainSite(t)
	ctx := context.Background()
	app.trainBusy("acme/app") // another copy builds meanwhile
	ready(app, 1, 2)
	app.train().line = func(context.Context, string) lineFacts { return lineFacts{waiting: map[int]int{2: 3}} }
	if got := app.trainLine(ctx, "acme/app"); !strings.Contains(got, " #2 goes first: 3 tasks wait for it.") {
		t.Errorf("holder: %q", got)
	}
	app.train().line = func(context.Context, string) lineFacts { return lineFacts{security: map[int]bool{2: true}} }
	if got := app.trainLine(ctx, "acme/app"); !strings.Contains(got, " #2 goes first: security fix.") {
		t.Errorf("security: %q", got)
	}
	app.train().line = func(context.Context, string) lineFacts { return lineFacts{waiting: map[int]int{1: 1}} }
	if got := app.trainLine(ctx, "acme/app"); strings.Contains(got, "goes first") {
		t.Errorf("the oldest already goes first: %q", got)
	}
	app.train().line = func(context.Context, string) lineFacts { return lineFacts{} }
	if got := app.trainLine(ctx, "acme/app"); strings.Contains(got, "goes first") {
		t.Errorf("no holds: %q", got)
	}
}
