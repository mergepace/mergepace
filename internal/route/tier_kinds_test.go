package route

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// sizedKind is a kind of work on for builders that asks for size.
func sizedKind(name, files, label, size string) reviewkinds.Kind {
	k := reviewkinds.Kind{Name: name, Text: "looks", Size: reviewkinds.SizeStandard,
		Builders: &reviewkinds.Builders{On: true, Text: "Told.", Size: size}}
	if files != "" {
		k.Files = []string{files}
	}
	if label != "" {
		k.Labels = []string{label}
	}
	return k
}

// A kind that asks for a size raises the tier of the tasks its files or
// labels call, and never lowers one; a kind off for builders, asking no
// size, or not calling the task changes nothing.
func TestKindsRaiseTaskTiers(t *testing.T) {
	t.Parallel()
	db := sizedKind("Database", "**/migrations/**", "", reviewkinds.SizeStrong)
	page := sizedKind("Design", "**/templates/**", "", reviewkinds.SizeStandard)
	bug := sizedKind("Bug fix", "", "bug", reviewkinds.SizeStrong)
	off := db
	off.Builders = &reviewkinds.Builders{Text: "Told.", Size: reviewkinds.SizeStrong}
	none := sizedKind("Tests", "**/*_test.go", "", "")
	tier := newTiers(nil, "", "").withKinds([]reviewkinds.Kind{db, page, bug})
	for _, c := range []struct {
		labels, paths []string
		want          string
	}{
		{nil, []string{"internal/store/migrations/0300_x.sql"}, TierStrong},    // standard raised to strong
		{[]string{"agent-light"}, []string{"db/migrations/1.sql"}, TierStrong}, // light raised to strong
		{nil, []string{"web/templates/a.html"}, TierStandard},                  // standard stays standard
		{[]string{"agent-light"}, []string{"web/templates/a.html"}, TierStandard},
		{nil, []string{"docs/templates/x.md"}, TierStandard},                     // docs (light) raised to standard
		{[]string{"agent-strong"}, []string{"web/templates/a.html"}, TierStrong}, // never lowered
		{[]string{"bug"}, []string{"internal/x.go"}, TierStrong},                 // called by a label
		{nil, []string{"internal/x.go"}, TierStandard},                           // no kind calls it
		{nil, []string{"docs/x.md"}, TierLight},
	} {
		if got := tier.of(c.labels, c.paths); got != c.want {
			t.Errorf("%v %v: %q, want %q", c.labels, c.paths, got, c.want)
		}
	}
	plain := newTiers(nil, "", "").withKinds([]reviewkinds.Kind{off, none})
	if got := plain.of(nil, []string{"db/migrations/1.sql", "x_test.go"}); got != TierStandard {
		t.Fatalf("a kind off for builders, or asking no size, raised the tier: %q", got)
	}
	if got := newTiers(nil, "", "").withKinds([]reviewkinds.Kind{page}).of([]string{"agent-strong"}, nil); got != TierStrong {
		t.Fatalf("a standard kind lowered a strong task: %q", got)
	}
}

// The router reads the kinds in force (Kinds): a kind that starts asking
// for a strong agent makes the cached list read again and the task strong,
// so a light agent is told to wait for a stronger one, as for any strong
// task.
func TestRouterTiersFromKinds(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.issues = []github.Issue{{Number: 7, Title: "Page change", Body: "Paths: internal/web/templates/a.html",
		Labels: []github.Label{{Name: "agent-ready"}}}}
	r := newRouter(t, f)
	var kinds []reviewkinds.Kind
	r.Kinds = func(context.Context, string) []reviewkinds.Kind { return kinds }
	if tier := tierOfNext(t, r); tier != TierStandard {
		t.Fatalf("before the kind: %q", tier)
	}
	if _, err := r.Leases.ReleaseTask("acme/app", "#7"); err != nil {
		t.Fatal(err)
	}
	kinds = []reviewkinds.Kind{sizedKind("Design", "**/templates/**", "", reviewkinds.SizeStrong)}
	standard := WithMaxTier(context.Background(), TierStandard)
	res, err := r.Next(standard, "acme/app", "builder-2")
	if err != nil || res.Status != Wait || !strings.Contains(res.Reason, "stronger agent") {
		t.Fatalf("a standard agent with a task a kind made strong: %+v, %v", res, err)
	}
	if tier := tierOfNext(t, r); tier != TierStrong {
		t.Fatalf("after the kind: %q", tier)
	}
}
