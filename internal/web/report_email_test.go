package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/operator"
)

// answerEmailDB is the operator's database with claims that hold and a log
// that keeps its lines by case, so a case can say its answer's email
// didn't go.
type answerEmailDB struct {
	*fakeOperatorDB
	mu   sync.Mutex
	once map[string]bool
	acts map[int64][]store.OperatorAct
}

func (f *answerEmailDB) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	first := !f.once[repo+" "+key]
	f.once[repo+" "+key] = true
	return first, nil
}

func (f *answerEmailDB) LogOperatorAct(_ context.Context, a store.OperatorAct) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts[a.Case] = append(f.acts[a.Case], a)
	return int64(len(f.acts[a.Case])), nil
}

// caseActs are the log's lines about case id, oldest first.
func (f *answerEmailDB) caseActs(id int64) []store.OperatorAct {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.acts[id])
}

func (f *answerEmailDB) OperatorCaseAct(_ context.Context, id int64, what string) (store.OperatorAct, bool, error) {
	for _, a := range slices.Backward(f.caseActs(id)) {
		if a.What == what {
			return a, true, nil
		}
	}
	return store.OperatorAct{}, false, nil
}

// answerOutbox is a mail server that keeps each email, or refuses them all.
type answerOutbox struct {
	notifier.Notifier
	mu     sync.Mutex
	refuse bool
	to     []string
	sent   []notifier.Message
}

func (o *answerOutbox) On() bool { return true }

func (o *answerOutbox) Send(_ context.Context, to string, m notifier.Message) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refuse {
		return errors.New("550 " + to + ": mailbox unavailable")
	}
	o.to, o.sent = append(o.to, to), append(o.sent, m)
	return nil
}

func (o *answerOutbox) emails() ([]string, []notifier.Message) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.to...), append([]notifier.Message(nil), o.sent...)
}

// answerEmailSite is the operator's report site (case 9, mona's, person
// 77) whose mail server is mail, with mona's choice c and, when confirm,
// mona@example.com confirmed, and the server's log in logs.
func answerEmailSite(t *testing.T, c emailchoice.Choice, confirm bool) (*Server, string, *http.Client, *answerEmailDB, *answerOutbox, *lockedBuffer) {
	t.Helper()
	app, site, client, base := operatorReportSite(t, "/today", "It stopped")
	choices := &emailchoice.Memory{}
	ctx, now := context.Background(), app.Now()
	if err := choices.AskEmailAddress(ctx, 77, "mona@example.com", "h", now); err != nil {
		t.Fatal(err)
	}
	if confirm {
		if err := choices.ConfirmEmailAddress(ctx, 77, "h", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := choices.SetEmailChoice(ctx, 77, c, now); err != nil {
		t.Fatal(err)
	}
	notes := notify.NewMemory()
	app.Notify = struct {
		*notify.Memory
		emailchoice.Store
	}{notes, choices}
	mail := &answerOutbox{}
	app.AlertEmail = &AlertEmail{Notifier: mail}
	db := &answerEmailDB{fakeOperatorDB: base, once: map[string]bool{}, acts: map[int64][]store.OperatorAct{}}
	app.Launch.Store = db
	logs := &lockedBuffer{}
	app.Log = slog.New(slog.NewTextHandler(logs, nil))
	return app, site.URL, client, db, mail, logs
}

const answerWords = "Open Work, then press Retry."

func sendAnswer(t *testing.T, app *Server, site string, c *http.Client) {
	t.Helper()
	resp, body := hxPost(t, c, site, "/admin/case/9/answer", url.Values{"text": {answerWords}, "after": {"0"}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Answer sent.") {
		t.Fatalf("send: %d\n%s", resp.StatusCode, body)
	}
	settleBackground(t, app)
}

// #864: the answer goes by email to the address mona confirmed, once,
// however many presses or server copies send it, with a link to her report.
func TestReportAnswerGoesByEmail(t *testing.T) {
	t.Parallel()
	app, site, c, db, mail, logs := answerEmailSite(t, emailchoice.Needs, true)
	sendAnswer(t, app, site, c)
	if _, sent := mail.emails(); len(sent) != 1 {
		t.Fatalf("sending the answer: %d emails", len(sent))
	}
	hxPost(t, c, site, "/admin/case/9/answer", url.Values{"text": {answerWords}, "after": {"0"}})
	r, _, _ := db.ReportOfCase(context.Background(), 9)
	emailReportAnswer(context.Background(), app, 77, 9, r.Messages[0].ID, "https://elsewhere.example/support/9") // another copy
	settleBackground(t, app)
	to, sent := mail.emails()
	if len(sent) != 1 || to[0] != "mona@example.com" {
		t.Fatalf("%d emails, to %q", len(sent), to)
	}
	if !strings.Contains(sent[0].Body, answerWords+"\nOpen it: ") || !strings.Contains(sent[0].Body, "/support/9\n") || strings.Contains(sent[0].Body, "octo") || strings.Contains(sent[0].Body, "acme") {
		t.Errorf("the email:\n%s", sent[0].Body)
	}
	if acts := db.caseActs(9); len(acts) != 1 || acts[0].What != "Answered a report" {
		t.Errorf("the log: %+v", db.caseActs(9))
	}
	if l := logs.String(); strings.Contains(l, "mona@example.com") || strings.Contains(l, answerWords) {
		t.Errorf("the server's log:\n%s", l)
	}
}

// Nothing chosen, or no confirmed address: no email, and the answer shows
// in the app as before.
func TestReportAnswerNoEmailUnlessChosen(t *testing.T) {
	t.Parallel()
	for name, rig := range map[string]struct {
		c       emailchoice.Choice
		confirm bool
	}{"nothing": {emailchoice.Nothing, true}, "not confirmed": {emailchoice.Digest, false}} {
		app, site, c, db, mail, _ := answerEmailSite(t, rig.c, rig.confirm)
		sendAnswer(t, app, site, c)
		if _, sent := mail.emails(); len(sent) != 0 {
			t.Errorf("%s: %d emails", name, len(sent))
		}
		items, err := app.Notify.Items(context.Background(), 77, time.Time{}, 10)
		if err != nil || len(items) != 1 || items[0].Kind != notify.KindReportAnswer {
			t.Errorf("%s: the app: %+v %v", name, items, err)
		}
		if _, found, _ := db.OperatorCaseAct(context.Background(), 9, operator.AnswerEmailAct); found {
			t.Errorf("%s: the case says the email didn't go", name)
		}
	}
}

// A failed email loses nothing: the answer is sent and shown, the case
// says the email didn't go, and the log has neither the address nor the
// words.
func TestReportAnswerEmailThatFails(t *testing.T) {
	t.Parallel()
	app, site, c, _, mail, logs := answerEmailSite(t, emailchoice.Needs, true)
	mail.refuse = true
	sendAnswer(t, app, site, c)
	if items, _ := app.Notify.Items(context.Background(), 77, time.Time{}, 10); len(items) != 1 {
		t.Errorf("the app: %+v", items)
	}
	_, page := get(t, c, site+"/admin/case/9")
	if !strings.Contains(page, "The answer&#39;s email didn&#39;t go") && !strings.Contains(page, "The answer's email didn't go") || !strings.Contains(page, answerWords) {
		t.Errorf("the case:\n%s", page)
	}
	if l := logs.String(); !strings.Contains(l, "its email didn't go") || strings.Contains(l, "mona@example.com") || strings.Contains(l, answerWords) {
		t.Errorf("the server's log:\n%s", l)
	}
}
