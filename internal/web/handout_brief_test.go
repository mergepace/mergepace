package web

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A "yours" hand-out carries a brief made from the changed files can_merge
// read and the cached tree; "taken" doesn't, and the code host is asked
// nothing (the reader fails the test when called).
func TestHandOutBrief(t *testing.T) {
	t.Parallel()

	app, _ := handoutApp(t)
	ctx := context.Background()
	h := &briefHost{t: t, paths: []string{"web/page.go", "web/page_test.go", "web/new.go", "README.md"}}
	if _, ok := app.trees().Tree(ctx, h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	h.off = true
	ans := waitingAnswer(8, "bbb111")
	ans.files = []string{"web/page.go", "web/new.go"}

	got := handOutAs(ctx, app, "octo/reviewer-s-00000000a1", false, ans)
	if got == nil || got.Status != handoutYours {
		t.Fatalf("first reviewer: %+v", got)
	}
	for _, want := range []string{"- web/page.go\n", "Tests beside the changed files that didn't change:\n- web/page_test.go\n"} {
		if !strings.Contains(got.Brief, want) {
			t.Errorf("brief lacks %q:\n%s", want, got.Brief)
		}
	}
	if strings.Contains(got.Brief, "README.md") {
		t.Errorf("brief names an unchanged file:\n%s", got.Brief)
	}
	other := handOutAs(ctx, app, "octo/reviewer-s-00000000a2", false, ans)
	if other == nil || other.Status != handoutTaken || other.Brief != "" {
		t.Fatalf("second reviewer: %+v", other)
	}
}
