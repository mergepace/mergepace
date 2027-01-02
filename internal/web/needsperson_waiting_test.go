package web

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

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

// The Needs you page lists what only others can do as one plain list under
// "Waiting for others": no Now, Questions or "When you have time" headings,
// each item's own line, and not counted in its group (#1810).
func TestNeedsPageWaitingForOthersIsOnePlainList(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "o/r"}
	row := d.pullRow(overviewPull{Number: 7, Short: true, Can: 1, Link: "https://example.test/7"})
	if row.Title != "Approval of" {
		t.Fatalf("title %q", row.Title)
	}
	list := needslist.New([]needslist.Item{listItem("o/r", row)})
	groups := list.Groups([]string{"o/r"})
	page := pageData{Notes: &notesPage{Groups: groups, Answer: noteAnswer(list.Count())}}
	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := app.pageTemplates("needs").ExecuteTemplate(&b, "notes", page); err != nil {
		t.Fatal(err)
	}
	body := b.String()
	wantAll(t, body, ">Waiting for others</h2>", "Approval of", "Only 1 other person can approve it.", `data-needs="0"`)
	for _, no := range []string{needslist.LaterTitle, needslist.QuestionsTitle, `class="needs-later"`} {
		if strings.Contains(body, no) {
			t.Errorf("the waiting list has %q:\n%s", no, body)
		}
	}
	row = d.pullRow(overviewPull{Number: 9, Short: true, Can: 3})
	if row.Line != "Only 3 other people can approve it." {
		t.Errorf("line %q", row.Line)
	}
}

// A change only others can approve isn't counted on Today's answer card.
func TestTodayAnswerIgnoresWaitingForOthers(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "o/r", Top: &overviewCard{Tone: "ok", Title: "Nothing needs you", Facts: factsYes}}
	d.Over.ForYou = []overviewPull{{Number: 7, Short: true, Can: 1, Link: "https://example.test/7"}}
	if a := d.Answer(); a.Title != "Nothing needs you" {
		t.Errorf("answer = %q", a.Title)
	}
}
