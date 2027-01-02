package needslist

import "testing"

// Questions come after what holds up work and before "When you have time";
// what only others can do stands last and isn't counted (#1810).
func TestGroupsQuestionsAndOthers(t *testing.T) {
	t.Parallel()
	l := New([]Item{
		{ID: "a", Repo: "o/r", Title: "later"},
		{ID: "q", Repo: "o/r", Title: "question", Asks: true},
		{ID: "h", Repo: "o/r", Title: "holds", Holds: 2},
		{ID: "w", Repo: "o/r", Title: "wait", Others: "Only 1 other person can approve it."},
	})
	if l.Count() != 3 || l.ByRepo()["o/r"] != 3 {
		t.Fatalf("count %d by repo %v", l.Count(), l.ByRepo())
	}
	gs := l.Groups([]string{"o/r"})
	if len(gs) != 2 || !gs[1].Others || gs[1].Name != WaitingTitle || len(gs[1].Items) != 1 {
		t.Fatalf("groups %+v", gs)
	}
	g := gs[0]
	ids := func(items []Item) string {
		s := ""
		for _, it := range items {
			s += it.ID
		}
		return s
	}
	if ids(g.Now()) != "h" || ids(g.Questions()) != "q" || ids(g.Later()) != "a" {
		t.Errorf("now %s questions %s later %s", ids(g.Now()), ids(g.Questions()), ids(g.Later()))
	}
}
