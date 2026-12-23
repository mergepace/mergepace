package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
)

// A skill's review is saved for its level alone, one open per skill name
// (a later change replaces it), read newest first, and closed once by a
// decision that goes in the level's audit; a second decision changes
// nothing.
func TestSkillReviews(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	read := func(level, at string) []SkillReview {
		t.Helper()
		got, err := db.SkillReviews(ctx, level, at)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	ask := func(r SkillReview) {
		t.Helper()
		if err := db.AskSkillReview(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	ask(SkillReview{Level: RefLevelRepository, At: "Acme/App", Name: "debugging", RefKey: "git acme/skills:debugging", Roles: []string{"builder"}, Change: SkillAdded, By: "octo", Made: t0})
	ask(SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "review", Change: SkillAdded, By: "octo", Made: t0.Add(time.Minute)})
	ask(SkillReview{Level: RefLevelOrganization, At: RefAt("acme", "github.com:5"), Name: "debugging", Change: SkillAdded, By: "hubot", Made: t0})
	got := read(RefLevelRepository, "acme/app")
	if len(got) != 2 || got[0].Name != "review" || got[1].Name != "debugging" || !slices.Equal(got[1].Roles, []string{"builder"}) || got[1].By != "octo" || got[0].Roles == nil {
		t.Fatalf("repository's reviews: %+v", got)
	}
	// A change to the same skill replaces its open review.
	ask(SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "debugging", Roles: []string{"reviewer"}, Change: SkillChanged, By: "hubot", Made: t0.Add(2 * time.Minute)})
	got = read(RefLevelRepository, "acme/app")
	if len(got) != 2 || got[0].Name != "debugging" || got[0].Change != SkillChanged || got[0].By != "hubot" || !slices.Equal(got[0].Roles, []string{"reviewer"}) {
		t.Fatalf("after a change: %+v", got)
	}
	if org := read(RefLevelOrganization, RefAt("acme", "github.com:5")); len(org) != 1 || org[0].By != "hubot" {
		t.Fatalf("organization's reviews: %+v", org)
	}
	if err := db.AskSkillReview(ctx, SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "x", Change: "deleted"}); err == nil {
		t.Fatal("an unknown change was saved")
	}
	if err := db.AskSkillReview(ctx, SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "x", Change: SkillAdded}); err == nil {
		t.Fatal("a review without the time it was made was saved")
	}

	level := levels.Ref{Kind: levels.Repo, ID: RepoKey("github.com", "9"), Name: "acme/app"}
	by := Who{ID: "1", Login: "admin"}
	id := got[0].ID
	if _, ok, err := db.DecideSkillReview(ctx, RefLevelRepository, "acme/app", id, SkillRemoved, Who{}, level, t0); err == nil || ok {
		t.Fatalf("a decision by nobody: %v, %v", ok, err)
	}
	if _, ok, err := db.DecideSkillReview(ctx, RefLevelRepository, "acme/web", id, SkillKept, by, level, t0); err != nil || ok {
		t.Fatalf("a decision at another repository closed it: %v, %v", ok, err)
	}
	r, ok, err := db.DecideSkillReview(ctx, RefLevelRepository, "acme/app", id, SkillRemoved, by, level, t0.Add(time.Hour))
	if err != nil || !ok || r.Name != "debugging" || r.Decided != SkillRemoved {
		t.Fatalf("decide: %+v, %v, %v", r, ok, err)
	}
	if _, ok, err := db.DecideSkillReview(ctx, RefLevelRepository, "acme/app", id, SkillKept, by, level, t0.Add(time.Hour)); err != nil || ok {
		t.Fatalf("deciding twice: %v, %v", ok, err)
	}
	if got := read(RefLevelRepository, "acme/app"); len(got) != 1 || got[0].Name != "review" {
		t.Fatalf("open after the decision: %+v", got)
	}
	audit, err := db.AuditFor(ctx, level, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit) != 1 || audit[0].What != AuditSkillRemoved || audit[0].By != by || audit[0].Summary != SkillDecidedSummary(r, SkillRemoved) {
		t.Fatalf("audit: %+v", audit)
	}
	// Once decided, a new change to the skill asks again.
	ask(SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "debugging", Change: SkillAccepted, By: "octo", Made: t0.Add(2 * time.Hour)})
	if got := read(RefLevelRepository, "acme/app"); len(got) != 2 || got[0].Change != SkillAccepted {
		t.Fatalf("asked again: %+v", got)
	}
}

// A level keeps at most MaxSkillReviews open reviews: the oldest go.
func TestSkillReviewsCapped(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	for i := range MaxSkillReviews + 2 {
		if err := db.AskSkillReview(ctx, SkillReview{Level: RefLevelRepository, At: "acme/app", Name: "s" + string(rune('a'+i%26)) + string(rune('a'+i/26)),
			Change: SkillAdded, Made: t0.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.SkillReviews(ctx, RefLevelRepository, "acme/app")
	if err != nil || len(got) != MaxSkillReviews || !got[0].Made.Equal(t0.Add(time.Duration(MaxSkillReviews+1)*time.Minute)) {
		t.Fatalf("capped: %d, %v", len(got), err)
	}
	if last := got[len(got)-1]; !last.Made.Equal(t0.Add(2 * time.Minute)) {
		t.Fatalf("oldest kept: %v, want the two oldest dropped", last.Made)
	}
}
