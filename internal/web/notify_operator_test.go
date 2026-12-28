package web

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notify"
)

// operatorSends is emailchoice's memory plus the answer to "who are the
// operators who signed in" (store.DB.OperatorPeople), for tests.
type operatorSends struct {
	*emailchoice.MemorySends
	people []int64
}

func (o operatorSends) OperatorPeople(context.Context, []string, time.Time) ([]int64, error) {
	return o.people, nil
}

// An operator who chose "what needs me" gets the email about a new case,
// which names no repository; a person who isn't an operator gets none, even
// with the notification in their list.
func TestChosenEmailsForOperatorCases(t *testing.T) {
	t.Parallel()
	srv, app, c, fake := emailChoiceSite(t)
	_ = srv
	_ = c
	st := &emailchoice.MemorySends{}
	notes := notify.NewMemory()
	sends := operatorSends{MemorySends: st, people: []int64{1}}
	app.Notify = struct {
		*notify.Memory
		emailchoice.Store
		emailchoice.Sends
		operatorNow
	}{notes, st, sends, sends}
	app.ServerAdmins = []string{"octo"}
	ctx := context.Background()
	chose := app.Now().Add(-time.Hour)
	for _, p := range []int64{1, 2} {
		addr := "p" + string(rune('0'+p)) + "@example.com"
		if err := errors.Join(st.AskEmailAddress(ctx, p, addr, "h"+addr, chose), st.ConfirmEmailAddress(ctx, p, "h"+addr, chose)); err != nil {
			t.Fatal(err)
		}
		if err := st.SetEmailChoice(ctx, p, emailchoice.Needs, chose); err != nil {
			t.Fatal(err)
		}
		it := notify.Item{Person: p, Kind: notify.KindOperatorCase, Key: "operator_case:7", Text: "A new case needs you.",
			Link: "https://m.example.com/admin/case/7", At: app.Now().Add(-10 * time.Minute)}
		if n, err := notes.AddItems(ctx, []notify.Item{it}); err != nil || n != 1 {
			t.Fatalf("person %d: %d %v", p, n, err)
		}
	}
	for range 2 {
		sendChosenEmails(ctx, app)
		settleBackground(t, app)
	}
	msgs, _, _ := fake.Seen()
	tos := fake.Recipients()
	if len(msgs) != 1 {
		t.Fatalf("%d emails, want one (the operator's): %v", len(msgs), tos)
	}
	if len(tos) != 1 || !strings.Contains(tos[0], "p1@example.com") {
		t.Errorf("sent to %v, want only the operator", tos)
	}
	if !strings.Contains(msgs[0], "A new case needs you.") || !strings.Contains(msgs[0], "/admin/case/7") || strings.Contains(msgs[0], " in \n") {
		t.Errorf("the email:\n%s", msgs[0])
	}
}

// The Notifications page gives a case a button to open it, and asks the
// code host about no repository for it.
func TestNoteRowsForAnOperatorCase(t *testing.T) {
	t.Parallel()
	rows := noteRows([]notify.Item{{Kind: notify.KindOperatorCase, Text: "A new case needs you.", Link: "/admin/case/7"}, {Kind: notify.KindOperatorCase}}, nil, time.Now())
	if rows[0].Home != "/admin/case/7" || rows[0].Label != "Open the case" || rows[1].Home != "/admin" {
		t.Errorf("rows %+v", rows)
	}
	full := noteRows([]notify.Item{notify.NewOrgsFullDraft(10, time.Now(), "https://m.example.com").Item}, nil, time.Now())
	if full[0].Home != "https://m.example.com/admin/workspaces" || full[0].Label != "See the workspaces" {
		t.Errorf("the day's new workspaces are in: %+v", full[0])
	}
}

// The team's answer to a report opens the person's report, never a
// repository's page (#862).
func TestNoteRowsForAReportAnswer(t *testing.T) {
	t.Parallel()
	rows := noteRows([]notify.Item{notify.ReportAnswerDraft(12, 3, "").Item, {Kind: notify.KindReportAnswer}}, nil, time.Now())
	if rows[0].Home != "/support/12" || rows[0].Label != "Read the answer" || rows[1].Home != "/support" {
		t.Errorf("rows %+v", rows)
	}
}
