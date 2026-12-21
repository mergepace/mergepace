package web

import (
	"errors"
	"strings"
	"testing"
)

// askingCanMerge is askingSite (#42 closes #7, or is "Part of #7" when
// partOf) behind the API, and a call of can_merge on #42.
func askingCanMerge(t *testing.T, partOf bool) (func() map[string]any, func(asked []string, err error)) {
	t.Helper()
	app, _, set := askingSite(t, partOf)
	srv := serveApp(t, app)
	ask := func() map[string]any {
		t.Helper()
		code, out := canMerge(t, srv.URL, 42)
		if code != 200 {
			t.Fatalf("can_merge: %d %v", code, out)
		}
		return out
	}
	return ask, set
}

// can_merge doesn't allow a pull request while a task it closes waits for
// an answer to a question, naming the task and the label, as Mergepace's
// own merge waits then (#3436); once the label is removed it allows it
// again, with no other step.
func TestCanMergeWaitsForTheQuestion(t *testing.T) {
	t.Parallel()

	ask, set := askingCanMerge(t, false)
	if out := ask(); out["allowed"] != true {
		t.Fatalf("nothing asked: want allowed, got %v", out)
	}
	set([]string{"#7"}, nil)
	out := ask()
	if out["allowed"] != false || out["merge_with"] != nil {
		t.Fatalf("#7 waits for an answer: want not allowed and no merge_with, got %v", out)
	}
	why, _ := out["why"].(string)
	if !strings.HasPrefix(why, "Waits for the question on #7: answer it and remove the needs-answer label, or merge it yourself.") {
		t.Fatalf("why = %q", why)
	}
	if needs, _ := out["needs"].(string); !strings.Contains(needs, "#7") || !strings.Contains(needs, "needs-answer") {
		t.Fatalf("needs = %q, want the task and the label", needs)
	}
	set(nil, nil) // the label removed
	if out := ask(); out["allowed"] != true {
		t.Fatalf("label removed: want allowed, got %v", out)
	}
}

// When whether the task waits for an answer can't be read, can_merge
// doesn't allow it (fail closed) and says it can't read it right now.
func TestCanMergeQuestionUnreadable(t *testing.T) {
	t.Parallel()

	ask, set := askingCanMerge(t, false)
	set(nil, errors.New("no access to issues"))
	out := ask()
	if out["allowed"] != false || out["merge_with"] != nil {
		t.Fatalf("unreadable: want not allowed, got %v", out)
	}
	if why, _ := out["why"].(string); !strings.Contains(why, "can't read right now whether #7 waits for an answer") {
		t.Fatalf("why = %q", why)
	}
}

// Another task's question, or the question of a task the pull request is
// only "Part of", doesn't hold it.
func TestCanMergeOtherQuestionsDontHold(t *testing.T) {
	t.Parallel()

	ask, set := askingCanMerge(t, false)
	set([]string{"#8"}, nil)
	if out := ask(); out["allowed"] != true {
		t.Fatalf("#8 asked, #42 closes #7: want allowed, got %v", out)
	}
	ask, set = askingCanMerge(t, true)
	set([]string{"#7"}, nil)
	if out := ask(); out["allowed"] != true {
		t.Fatalf("Part of #7: want allowed, got %v", out)
	}
}
