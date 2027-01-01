package stats

import "testing"

// Rule 19 (#868): shown for the file pattern in the most pull requests
// once one is in 3 or more, never below that; its numbers count pull
// requests (#2783).
func TestSuggestRepeatedFindings(t *testing.T) {
	t.Parallel()
	none(t, SuggestInput{RepeatedFindings: []RepeatedFinding{{Pattern: "internal/web/*.go", Reviews: 2}}})
	none(t, SuggestInput{RepeatedFindings: []RepeatedFinding{{Pattern: "", Reviews: 9}}})

	s := only(t, SuggestInput{RepeatedFindings: []RepeatedFinding{
		{Pattern: "docs/*.md", Reviews: 3},
		{Pattern: "internal/web/*.go", Reviews: 4},
		{Pattern: "cmd/*.go", Reviews: 2},
	}}, SuggestRepeatedFindings)
	if s.Sentence != "Reviewers asked for the same fix 4 times: make it one of the house rules." {
		t.Errorf("sentence %q", s.Sentence)
	}
	if s.Kind != KindAsk || s.Action() != ActionOpen || s.Anchor != AnchorHouseRules || s.Count != 4 {
		t.Errorf("suggestion %+v", s)
	}
	if s.Why != "Shown when reviews asked for changes on files of one kind in one folder (for example internal/web/*.go) in 3 or more pull requests in 14 days." {
		t.Errorf("why %q", s.Why)
	}
	want := []Number{{"Files", "internal/web/*.go"}, {"Pull requests where reviewers asked for it", "4"}, {"Other files asked for in 3 or more pull requests", "1"}}
	if len(s.Numbers) != len(want) {
		t.Fatalf("numbers %+v", s.Numbers)
	}
	for i := range want {
		if s.Numbers[i] != want[i] {
			t.Errorf("number %d = %+v, want %+v", i, s.Numbers[i], want[i])
		}
	}
}

// Today's "Make this a rule?" picks with rule 19's own rule (#1550): the
// pattern in the most pull requests at 3 or more; a pattern left out (Not
// now) gives the next one its place, and nothing below 3 ever qualifies.
func TestTopRepeatedFinding(t *testing.T) {
	t.Parallel()
	list := []RepeatedFinding{
		{Pattern: "docs/*.md", Reviews: 3, PRs: []int{9, 8, 7}},
		{Pattern: "internal/web/*.go", Reviews: 4, PRs: []int{6, 5, 4, 3}},
		{Pattern: "cmd/*.go", Reviews: 2},
	}
	top, others, ok := TopRepeatedFinding(list, nil)
	if !ok || top.Pattern != "internal/web/*.go" || others != 1 || len(top.PRs) != 4 {
		t.Fatalf("top %+v, others %d, ok %v", top, others, ok)
	}
	hidden := func(p string) bool { return p == "internal/web/*.go" }
	if top, others, ok = TopRepeatedFinding(list, hidden); !ok || top.Pattern != "docs/*.md" || others != 0 {
		t.Fatalf("with internal/web hidden: top %+v, others %d, ok %v", top, others, ok)
	}
	all := func(p string) bool { return p != "cmd/*.go" }
	if top, _, ok = TopRepeatedFinding(list, all); ok {
		t.Fatalf("only a pattern in 2 pull requests left, got %+v", top)
	}
}
