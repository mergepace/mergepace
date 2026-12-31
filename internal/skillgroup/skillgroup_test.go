package skillgroup

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// skillsAt are open reviews of added skills, all in one save by by at made.
func skillsAt(made time.Time, by string, names ...string) []store.SkillReview {
	var out []store.SkillReview
	for i, n := range names {
		out = append(out, store.SkillReview{ID: int64(i + 1), Name: n, RefKey: n, Roles: []string{"builder"}, Change: store.SkillAdded, By: by, Made: made})
	}
	return out
}

func roles(r []string) string { return r[0] + "s" }

func fixture() ([]store.SkillReview, func(store.SkillReview) bool) {
	at := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	rs := skillsAt(at, "octo", "a", "b", "scripty", "c")
	rs = append(rs, skillsAt(at.Add(time.Minute), "octo", "d")...)
	rs[4].ID = 5
	changed := skillsAt(at, "octo", "e")[0]
	changed.ID, changed.Change = 6, store.SkillChanged
	other := skillsAt(at, "hubot", "f")[0]
	other.ID = 7
	rs = append(rs, changed, other)
	return rs, func(r store.SkillReview) bool { return r.Name == "scripty" }
}

// Skills added in one save are one group; one that brings scripts, one
// changed or updated, and one added in another save are on their own.
func TestGroup(t *testing.T) {
	t.Parallel()
	rs, alone := fixture()
	var sizes []int
	for _, g := range Group(rs, alone) {
		sizes = append(sizes, len(g))
	}
	if want := []int{3, 1, 1, 1, 1}; !slices.Equal(sizes, want) {
		t.Fatalf("group sizes %v, want %v", sizes, want)
	}
	if g := Of(rs, alone, 4); len(g) != 3 || slices.ContainsFunc(g, func(x store.SkillReview) bool { return x.Name == "scripty" }) {
		t.Fatalf("group of c: %+v", g)
	}
	if g := Of(rs, alone, 3); g != nil {
		t.Fatalf("a skill with scripts is in a group: %+v", g)
	}
	if g := Of(rs, AllAlone, 1); g != nil {
		t.Fatalf("with every skill alone there is no group: %+v", g)
	}
	if got := Title(rs[:3], roles); got != "3 skills added for builders by octo" {
		t.Errorf("title %q", got)
	}
}

type refs struct {
	saved []store.StoredReference
	err   error
}

func (r refs) References(context.Context, string, string) ([]store.StoredReference, error) {
	return r.saved, r.err
}

// Alone fails closed: unread files, scripts, an unknown skill, no store and
// a read that fails all ask a skill on its own.
func TestAlone(t *testing.T) {
	t.Parallel()
	mk := func(name, pin, text string) store.StoredReference {
		ref := agentrules.Reference{Kind: agentrules.KindSkill, Address: "acme/s:" + name, Name: name}
		return store.StoredReference{Reference: ref, Pinned: agentrules.Pinned{Pin: pin, PinnedText: text}}
	}
	scripts := func(text string) []string {
		if text == "scripts" {
			return []string{"x.sh"}
		}
		return nil
	}
	ok, unread, scripty := mk("ok", "p", "plain"), mk("unread", "", "plain"), mk("scripty", "p", "scripts")
	alone, err := Alone(context.Background(), refs{saved: []store.StoredReference{ok, unread, scripty}}, "repository", "acme/app", scripts)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key  string
		want bool
	}{{ok.Reference.Key(), false}, {unread.Reference.Key(), true}, {scripty.Reference.Key(), true}, {"other", true}} {
		if got := alone(store.SkillReview{RefKey: c.key}); got != c.want {
			t.Errorf("alone(%q) = %v, want %v", c.key, got, c.want)
		}
	}
	for name, rr := range map[string]ReferenceReader{"no store": nil, "read fails": refs{err: errors.New("down")}} {
		alone, _ := Alone(context.Background(), rr, "repository", "acme/app", scripts)
		if !alone(store.SkillReview{RefKey: ok.Reference.Key()}) {
			t.Errorf("%s: a skill isn't asked on its own", name)
		}
	}
}

type decider struct {
	decided []int64
	failAt  int64
}

func (d *decider) DecideSkillReview(_ context.Context, _, _ string, id int64, _ string, _ store.Who, _ levels.Ref, _ time.Time) (store.SkillReview, bool, error) {
	if id == d.failAt {
		return store.SkillReview{}, false, errors.New("down")
	}
	d.decided = append(d.decided, id)
	return store.SkillReview{}, id != 2, nil // review 2 was closed by someone else
}

// Keep returns the reviews it closed, and stops at the first error.
func TestKeep(t *testing.T) {
	t.Parallel()
	rs := skillsAt(time.Now(), "octo", "a", "b", "c")
	d := &decider{}
	kept, err := Keep(context.Background(), d, rs, "repository", "acme/app", store.Who{}, levels.Ref{}, time.Now())
	if err != nil || len(kept) != 2 || kept[0].Name != "a" || kept[1].Name != "c" {
		t.Fatalf("kept %+v, %v", kept, err)
	}
	d = &decider{failAt: 2}
	kept, err = Keep(context.Background(), d, rs, "repository", "acme/app", store.Who{}, levels.Ref{}, time.Now())
	if err == nil || len(kept) != 1 || slices.Contains(d.decided, 3) {
		t.Fatalf("after an error: kept %+v, decided %v, %v", kept, d.decided, err)
	}
}
