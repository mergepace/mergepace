package web

import "testing"

// A change only other people can approve isn't counted for the person: it
// stands as waiting for others, with who can (#1810).
func TestListItemWaitingForOthers(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "o/r"}
	r := d.pullRow(overviewPull{Number: 7, Short: true, Can: 1, Link: "https://example.test/7"})
	if r.Pill == nil || r.Pill.Text != waitingPill || r.Line != "Only 1 other person can approve it." {
		t.Fatalf("row %+v line %q", r.Pill, r.Line)
	}
	if it := listItem("o/r", r); it.Others == "" {
		t.Error("not waiting for others")
	}
	r = d.pullRow(overviewPull{Number: 8, Short: true, Can: 0})
	if it := listItem("o/r", r); it.Others != "" {
		t.Errorf("nobody can approve, so the person has to act: %q", it.Others)
	}
}

// A question is listed as one, whatever it holds up.
func TestListItemQuestionAsks(t *testing.T) {
	t.Parallel()
	if it := listItem("o/r", uiRow{Title: "q", Reply: &uiReply{}}); !it.Asks {
		t.Error("a question with a box isn't marked")
	}
	if it := listItem("o/r", uiRow{Title: "x"}); it.Asks {
		t.Error("a plain row is marked as a question")
	}
}
