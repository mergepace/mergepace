package builderkinds

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

func kind(name, files, text string) reviewkinds.Kind {
	return reviewkinds.Kind{Name: name, Files: []string{files}, Text: "looks", Size: reviewkinds.SizeStandard,
		Builders: &reviewkinds.Builders{On: true, Text: text}}
}

var (
	dbKind   = kind("Database", "**/migrations/**", "Add first.")
	pageKind = kind("Design", "**/templates/**", "Use the design's words.")
	apiKind  = kind("API compatibility", "api/**", "Keep the old way.")
	testKind = kind("Tests", "**/*_test.go", "A test that fails.")
)

// A task is given the kinds its paths and labels call, at most 3, in the
// list's order, each with what builders are told; none on or none matching
// gives none.
func TestFor(t *testing.T) {
	t.Parallel()
	ks := []reviewkinds.Kind{dbKind, pageKind, apiKind, testKind}
	got := For(ks, reviewkinds.Task{Paths: []string{"web/templates/a.html", "store/migrations/1.sql"}}, "")
	if want := []Given{{"Database", "Add first."}, {"Design", "Use the design's words."}}; !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
	all := For(ks, reviewkinds.Task{Paths: []string{"web/templates/a.html", "store/migrations/1.sql", "api/x.go", "x_test.go"}}, "")
	if !slices.Equal(Names(all), []string{"Database", "Design", "API compatibility"}) {
		t.Fatalf("at most 3, in order: %v", Names(all))
	}
	off := dbKind
	off.Builders = &reviewkinds.Builders{Text: "Add first."}
	if got := For([]reviewkinds.Kind{off}, reviewkinds.Task{Paths: []string{"migrations/1.sql"}}, ""); got != nil {
		t.Fatalf("a kind off for builders is given: %v", got)
	}
	if got := For(ks, reviewkinds.Task{Paths: []string{"README.md"}}, ""); got != nil {
		t.Fatalf("no kind matches, yet %v", got)
	}
	if got := For(nil, reviewkinds.Task{Paths: []string{"migrations/1.sql"}}, ""); got != nil {
		t.Fatalf("no kinds in force, yet %v", got)
	}
}

// A fix is given the kind that asked for changes first, even past the cap
// of 3, then the others its pull request's files call, in order; a kind
// that asked but whose files the pull request doesn't change isn't given.
func TestForAskedFirst(t *testing.T) {
	t.Parallel()
	ks := []reviewkinds.Kind{dbKind, pageKind, apiKind, testKind}
	files := reviewkinds.Task{Paths: []string{"web/templates/a.html", "store/migrations/1.sql", "api/x.go", "x_test.go"}}
	if got := Names(For(ks, files, "tests")); !slices.Equal(got, []string{"Tests", "Database", "Design"}) {
		t.Fatalf("asked first: %v", got)
	}
	if got := Names(For(ks, reviewkinds.Task{Paths: []string{"api/x.go"}}, "Tests")); !slices.Equal(got, []string{"API compatibility"}) {
		t.Fatalf("a kind whose files didn't change: %v", got)
	}
	if got := Names(For(ks, files, "Nobody")); !slices.Equal(got, []string{"Database", "Design", "API compatibility"}) {
		t.Fatalf("an unknown kind changed the order: %v", got)
	}
	if ks[0].Name != "Database" || ks[3].Name != "Tests" {
		t.Fatal("For changed the list it was given")
	}
}

// Added files bring the kinds the claim lacks, while there is room; the
// ones it already has aren't given again, and saved isn't changed.
func TestAdd(t *testing.T) {
	t.Parallel()
	ks := []reviewkinds.Kind{dbKind, pageKind, apiKind, testKind}
	saved := []Given{{"Database", "The text when it was given."}}
	all, added := Add(saved, ks, []string{"store/migrations/2.sql", "web/templates/b.html"})
	if !slices.Equal(added, []Given{{"Design", "Use the design's words."}}) {
		t.Fatalf("added: %v", added)
	}
	if !slices.Equal(all, []Given{saved[0], added[0]}) || len(saved) != 1 {
		t.Fatalf("all: %v (saved %v)", all, saved)
	}
	all, added = Add(all, ks, []string{"api/x.go", "x_test.go"})
	if !slices.Equal(Names(added), []string{"API compatibility"}) || len(all) != reviewkinds.MaxForTask {
		t.Fatalf("past the cap: added %v, all %v", Names(added), Names(all))
	}
	if _, added := Add(nil, ks, []string{"README.md"}); added != nil {
		t.Fatalf("files no kind calls brought %v", added)
	}
}

// memStore is a Store in memory; down makes every call fail.
type memStore struct {
	kept map[string][]Given
	down bool
}

func (m *memStore) SaveClaimKinds(_ context.Context, repo, lease string, kinds []Given) error {
	if m.down {
		return errors.New("down")
	}
	m.kept[repo+" "+lease] = slices.Clone(kinds)
	return nil
}

func (m *memStore) ClaimKinds(_ context.Context, repo, lease string) ([]Given, bool, error) {
	if m.down {
		return nil, false, errors.New("down")
	}
	k, ok := m.kept[repo+" "+lease]
	return k, ok, nil
}

// A claim keeps what it was given while the kinds change; added files add
// to what it keeps; kinds that can't be read give none and keep nothing;
// a store that can't be read gives the kinds without writing over it.
func TestClaims(t *testing.T) {
	t.Parallel()
	ks := []reviewkinds.Kind{dbKind, pageKind}
	st := &memStore{kept: map[string][]Given{}}
	cs := Claims{InForce: func(string) ([]reviewkinds.Kind, error) { return ks, nil }, Store: st, Log: slog.New(slog.DiscardHandler)}
	c := Claim{Repo: "acme/app", ID: "l1", Paths: []string{"db/migrations/1.sql"}}
	if got := cs.Assigned(context.Background(), c, nil); !slices.Equal(Names(got), []string{"Database"}) {
		t.Fatalf("assigned: %v", got)
	}
	ks = []reviewkinds.Kind{kind("Database", "**/migrations/**", "Changed."), pageKind}
	if got := cs.Assigned(context.Background(), c, nil); got[0].Text != "Add first." {
		t.Fatalf("a changed kind changed the claim: %v", got)
	}
	if got := cs.Added(context.Background(), c, []string{"web/templates/a.html"}); !slices.Equal(Names(got), []string{"Design"}) {
		t.Fatalf("added: %v", got)
	}
	if k := st.kept["acme/app l1"]; !slices.Equal(Names(k), []string{"Database", "Design"}) || k[0].Text != "Add first." {
		t.Fatalf("kept: %v", k)
	}

	labels := Claims{InForce: cs.InForce, Log: cs.Log}
	bug := reviewkinds.BuilderOnly("bug", "")
	labels.InForce = func(string) ([]reviewkinds.Kind, error) { return bug, nil }
	if got := labels.Assigned(context.Background(), Claim{Repo: "acme/app", ID: "l2", Paths: []string{"x.go"}}, []string{"bug"}); !slices.Equal(Names(got), []string{"Bug fix"}) {
		t.Fatalf("a label's kind, with no store: %v", got)
	}

	unread := Claims{InForce: func(string) ([]reviewkinds.Kind, error) { return nil, errors.New("settings down") }, Store: st, Log: cs.Log}
	if got := unread.Assigned(context.Background(), Claim{Repo: "acme/app", ID: "l3", Paths: c.Paths}, nil); got != nil {
		t.Fatalf("unread kinds gave %v", got)
	}
	if _, ok := st.kept["acme/app l3"]; ok {
		t.Fatal("unread kinds were kept as none")
	}

	st.down = true
	if got := cs.Assigned(context.Background(), Claim{Repo: "acme/app", ID: "l1", Paths: []string{"web/templates/b.html"}}, nil); !slices.Equal(Names(got), []string{"Design"}) {
		t.Fatalf("with the store down: %v", got)
	}
	st.down = false
	if k := st.kept["acme/app l1"]; len(k) != 2 {
		t.Fatalf("what was kept was written over: %v", k)
	}
}
