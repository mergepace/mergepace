package dispatch

import "testing"

// A pull request whose description says "After: #N" gets no builder and no
// reviewer while #N is open, and says so with a waits_for_task hold; once
// it isn't in Facts.AfterPRs the usual rules apply again, the conflict
// start among them (#132).
func TestPullRequestWaitsForTask(t *testing.T) {
	t.Parallel()
	facts := func(waiting bool) Facts {
		f := base()
		if waiting {
			f.AfterPRs = map[int]string{9: "#129"}
		}
		f.WaitingReview = []PRHead{{PR: 9, Head: "aaa"}}
		f.Conflicts = []Conflict{{PR: 9, Head: "aaa", Task: "#103"}}
		return f
	}
	got := Decide(facts(true))
	if len(got.Starts) != 0 {
		t.Fatalf("starts %+v, want none while #9 waits for #129", got.Starts)
	}
	var holds []Hold
	for _, h := range got.Held {
		if h.Reason == HeldWaitsForTask {
			holds = append(holds, h)
		}
	}
	if len(holds) != 1 || holds[0].PR != 9 || holds[0].Why != WaitsForTaskWhy(9, "#129") {
		t.Fatalf("held %+v, want one waits_for_task hold for #9", got.Held)
	}
	got = Decide(facts(false))
	conflict := false
	for _, st := range got.Starts {
		conflict = conflict || st.Rule == RuleConflict
	}
	if !conflict {
		t.Errorf("starts %+v, want the conflict start once #129 is done", got.Starts)
	}
	for _, h := range got.Held {
		if h.Reason == HeldWaitsForTask {
			t.Errorf("held %+v once #129 is done", h)
		}
	}
}
