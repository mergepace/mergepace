package rulefolds

import "testing"

func TestOpen(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		jump, fold    string
		swapped, want bool
	}{
		{"", "safety", false, false},          // the plain load
		{"loaded", "safety", false, true},     // a save or a question, as a full page
		{"loaded", "safety", true, false},     // the same swapped in: script keeps the folds
		{"approvers", "safety", false, true},  // a link to a part in the fold
		{"approvers", "agents", false, false}, // not the others
		{"answers", "answers", false, true},   // who may merge
		{"answers", "safety", false, false},
		{"ci-statuses", "safety", false, false},
		{"planner", "safety", false, false}, // in More
	} {
		if got := Open(c.jump, c.fold, c.swapped); got != c.want {
			t.Errorf("Open(%q, %q, %v) = %v", c.jump, c.fold, c.swapped, got)
		}
	}
}

func TestMore(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		jump          string
		swapped, want bool
	}{
		{"", false, false}, {"loaded", false, false}, {"loaded", true, false},
		{"agents", false, true}, {"agents", true, false}, // its own fold
		{"answers", true, false},
		{"no-tests", false, true}, {"no-tests", true, true}, // in More
	} {
		if got := More(c.jump, c.swapped); got != c.want {
			t.Errorf("More(%q, %v) = %v", c.jump, c.swapped, got)
		}
	}
}

func TestSafety(t *testing.T) {
	t.Parallel()
	if got := Safety(30, nil); got != "At most 30 merges an hour" {
		t.Error(got)
	}
	if got := Safety(5, []string{"Agent checks before merging"}); got != "At most 5 merges an hour · Agent checks before merging" {
		t.Error(got)
	}
}
