package operator

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	op "github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

func (f *fake) ReportOfCase(_ context.Context, id int64) (store.SavedReport, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reportsDown {
		return store.SavedReport{}, false, errDown
	}
	r, ok := f.reports[id]
	if !ok {
		return store.SavedReport{}, false, nil
	}
	out := *r
	out.Messages = append([]store.ReportMessage(nil), r.Messages...)
	return out, true, nil
}

func (f *fake) ReportTurns(_ context.Context, ids []int64) (map[int64]op.Turn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.turnsDown {
		return nil, errDown
	}
	out := map[int64]op.Turn{}
	for _, id := range ids {
		if r, ok := f.reports[id]; ok {
			out[id] = r.Turn
		}
	}
	return out, nil
}

// AddReportMessage is the store's, with its After rule: one at a time.
func (f *fake) AddReportMessage(_ context.Context, m store.NewReportMessage) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.reports[m.Case]
	if !ok {
		return 0, store.ErrNoReport
	}
	var newest int64
	if n := len(r.Messages); n > 0 {
		newest = r.Messages[n-1].ID
	}
	if m.FromTeam && newest != m.After {
		return 0, store.ErrReportMoved
	}
	f.lastMessage++
	r.Messages = append(r.Messages, store.ReportMessage{ID: f.lastMessage, FromTeam: m.FromTeam, By: m.By, Text: strings.TrimSpace(m.Text), At: m.At})
	r.Turn = op.TurnAfter(m.FromTeam)
	return f.lastMessage, nil
}

// reportText is what a person reads of a report's part of its case.
func reportText(rv *ReportView) string {
	var b strings.Builder
	fmt.Fprintf(&b, "report: %s | page %s | names %s | %s\n", rv.From, rv.Page, strings.Join(rv.Names, ","), rv.State)
	fmt.Fprintf(&b, "happened: %s\nexpected: %s\n", strings.Join(rv.Happened, " / "), strings.Join(rv.Expected, " / "))
	for _, m := range rv.Messages {
		fmt.Fprintf(&b, "message: %s: %s\n", m.Who, strings.Join(m.Lines, " / "))
	}
	if rv.Draft != "" {
		b.WriteString("draft: " + rv.Draft + "\n")
	}
	return b.String()
}

// withReports is twoCases with two reports: case 3 has no answer yet (it
// needs you), case 4 the team answered (waiting for them).
func withReports() *fake {
	f := twoCases()
	f.cases = append(f.cases,
		store.OperatorCase{ID: 3, Owner: "acme", Source: op.Report, Cause: "report:3", Opened: t0.Add(-3 * time.Hour), LastSeen: t0},
		store.OperatorCase{ID: 4, Owner: "acme", Source: op.Report, Cause: "report:4", Opened: t0.Add(-9 * time.Hour), LastSeen: t0})
	f.lastMessage = 20
	f.reports = map[int64]*store.SavedReport{
		3: {ReportFacts: op.ReportFacts{PersonID: 41, Login: "octo", Owner: "acme", Route: "/r/{owner}/{name}/work", Names: []string{"acme/secret-app", "#4"}},
			Case: 3, Happened: "It says <a href=\"https://evil.example\">click</a>\n![x](https://evil.example/p.png) **now**", Expected: "A list", Sent: t0.Add(-3 * time.Hour), Turn: op.OursTurn},
		4: {ReportFacts: op.ReportFacts{PersonID: 42, Login: "mona", Owner: "acme", Route: "/today"}, Case: 4, Happened: "x", Expected: "y", Sent: t0.Add(-9 * time.Hour),
			Turn: op.TheirsTurn, Messages: []store.ReportMessage{{ID: 20, FromTeam: true, By: "me", Text: "Which page?", At: t0.Add(-8 * time.Hour)}}},
	}
	return f
}

// The Cases list says whose turn each report is and puts what needs you
// first: a report waiting for its sender goes last, though it is the
// oldest (#862).
func TestCasesListPutsWhatNeedsYouFirst(t *testing.T) {
	t.Parallel()
	f := withReports()
	_, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin", nil)
	rows := strings.Split(body[strings.Index(body, "acme: work is stuck"):], "\n")
	want := []string{"acme: work is stuck", "Mergepace: A page failed", "acme sent a report. | Reports, opened 3 hours ago | Look at it (Needs you)", "acme sent a report. | Reports, opened 9 hours ago | Look at it (Waiting for them)"}
	for i, w := range want {
		if !strings.HasPrefix(rows[i], w) {
			t.Errorf("row %d: %q, want %q\n%s", i, rows[i], w, body)
		}
	}
	if !strings.Contains(rows[0], "[filled]") || strings.Count(body, "[filled]") != 1 || !strings.Contains(body, "\n3 cases need you.\n") {
		t.Errorf("one filled button, on the first row:\n%s", body)
	}
	// Whose turn can't be read: every report is listed as needing you.
	f.turnsDown = true
	_, _, body = do(t, "GET", site(t, f, true, "me").URL+"/admin", nil)
	if strings.Contains(body, "Waiting for them") || !strings.Contains(body, "acme sent a report. | Reports, opened 9 hours ago | Look at it\n") {
		t.Errorf("turns unread:\n%s", body)
	}
}

// A report's case shows the words, the page, the names they agreed to
// send and the messages, the operator's own login only to operators.
func TestReportCaseShowsWhatTheySent(t *testing.T) {
	t.Parallel()
	s := site(t, withReports(), true, "me")
	_, _, body := do(t, "GET", s.URL+"/admin/case/4", nil)
	for _, w := range []string{
		"acme sent a report. Waiting for them.",
		"report: Sent by mona, in acme, 9 hours ago. | page /today | names  | Waiting for them.",
		"message: me, for Mergepace's team: Which page?",
		"They sent the report | From /today.",
		"me answered, for Mergepace's team |",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("no %q:\n%s", w, body)
		}
	}
	_, _, body = do(t, "GET", s.URL+"/admin/case/3", nil)
	if !strings.Contains(body, "names acme/secret-app,#4 | Needs you.") || !strings.Contains(body, "happened: It says <a href") || !strings.Contains(body, " / ![x]") {
		t.Errorf("case 3:\n%s", body)
	}
	// A report that can't be read still shows its case, and says so.
	f := withReports()
	f.reportsDown = true
	code, _, body := do(t, "GET", site(t, f, true, "me").URL+"/admin/case/3", nil)
	if code != http.StatusOK || !strings.Contains(body, "couldn't read this report's words") || strings.Contains(body, "report:") {
		t.Errorf("unread report: %d\n%s", code, body)
	}
}

// The words of a report are text only in the page: a link, a picture or
// formatting in them is shown as its characters, never made to work.
func TestReportWordsAreTextOnly(t *testing.T) {
	t.Parallel()
	tpl := template.Must(template.New("").Parse(`{{range .Happened}}<p>{{.}}</p>{{end}}`))
	h := &handler{Deps{Now: func() time.Time { return t0 }}}
	rv := h.reportView(*withReports().reports[3])
	var b strings.Builder
	if err := tpl.Execute(&b, rv); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if strings.Contains(got, "<a ") || strings.Contains(got, "<img") || strings.Contains(got, "<strong") || !strings.Contains(got, "&lt;a href=") ||
		!strings.Contains(got, "<p>![x](https://evil.example/p.png) **now**</p>") {
		t.Errorf("drawn as %s", got)
	}
}

// Send answer adds the answer, logs it without its words, tells the
// person once, and a second press sends nothing (#862).
func TestSendAnswer(t *testing.T) {
	t.Parallel()
	f := withReports()
	var mu sync.Mutex
	var told []string
	s := siteWith(t, f, true, "me", func(d *Deps) {
		d.Answered = func(_ context.Context, person, caseID, msg int64) error {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, fmt.Sprint(person, caseID, msg))
			return nil
		}
	})
	form := url.Values{"text": {"  Open Work, then press Retry.\nIt should list them.  "}, "after": {"0"}}
	code, loc, _ := do(t, "POST", s.URL+"/admin/case/3/answer", form)
	if code != http.StatusSeeOther || loc != "/admin/case/3?done=sent" {
		t.Fatalf("send: %d %q", code, loc)
	}
	// The second press of the same form: sent already, nothing more.
	code, _, body := do(t, "POST", s.URL+"/admin/case/3/answer", form)
	if code != http.StatusOK || !strings.Contains(body, msgSentAlready) {
		t.Errorf("second press: %d\n%s", code, body)
	}
	rep, _, _ := f.ReportOfCase(context.Background(), 3)
	if len(rep.Messages) != 1 || rep.Messages[0].By != "me" || !rep.Messages[0].FromTeam || rep.Turn != op.TheirsTurn {
		t.Errorf("messages %+v", rep.Messages)
	}
	if len(told) != 1 || told[0] != "41 3 21" {
		t.Errorf("told %v, want the sender once", told)
	}
	acts := f.logged()
	if want := (store.OperatorAct{At: t0, By: "me", Owner: "acme", What: "Answered a report", Case: 3}); len(acts) != 1 || acts[0] != want {
		t.Errorf("log %+v, want %+v", acts, want)
	}
	for _, a := range acts {
		if strings.Contains(fmt.Sprintf("%+v", a), "Retry") {
			t.Errorf("the answer's words are in the log: %+v", a)
		}
	}
	_, _, body = do(t, "GET", s.URL+"/admin/case/3?done=sent", nil)
	if !strings.Contains(body, msgSent) || !strings.Contains(body, "Waiting for them.") {
		t.Errorf("after sending:\n%s", body)
	}
	// It moves to the end of the Cases list.
	_, _, body = do(t, "GET", s.URL+"/admin", nil)
	if !strings.Contains(body, "opened 3 hours ago | Look at it (Waiting for them)") {
		t.Errorf("list:\n%s", body)
	}
}

// An answer written before their newer message isn't sent: it stays in
// the box, with their message to read first.
func TestSendAnswerAfterTheyWroteAgain(t *testing.T) {
	t.Parallel()
	f := withReports()
	if _, err := f.AddReportMessage(context.Background(), store.NewReportMessage{Case: 4, Person: 42, Text: "The Today page", At: t0}); err != nil {
		t.Fatal(err)
	}
	s := site(t, f, true, "me")
	code, _, body := do(t, "POST", s.URL+"/admin/case/4/answer", url.Values{"text": {"Thanks!"}, "after": {"20"}})
	if code != http.StatusConflict || !strings.Contains(body, msgTheyWrote) || !strings.Contains(body, "draft: Thanks!") || !strings.Contains(body, "message: mona: The Today page") {
		t.Errorf("%d\n%s", code, body)
	}
	if len(f.logged()) != 0 {
		t.Error("a refused answer was logged")
	}
}

// Only a person signed in on the page sends: with no sign-in (a key, the
// API or an agent has none here) nothing is sent and nothing logged. An
// empty answer, a case that is no report, and anyone who doesn't run the
// server send nothing either.
func TestSendAnswerRefusals(t *testing.T) {
	t.Parallel()
	f := withReports()
	told := 0
	tune := func(d *Deps) {
		d.Answered = func(context.Context, int64, int64, int64) error { told++; return nil }
	}
	good := url.Values{"text": {"Hello"}, "after": {"0"}}
	code, _, body := do(t, "POST", siteWith(t, f, true, "", tune).URL+"/admin/case/3/answer", good)
	if code != http.StatusForbidden || !strings.Contains(body, msgSendSignIn) || !strings.Contains(body, "draft: Hello") {
		t.Errorf("signed out: %d\n%s", code, body)
	}
	if code, _, _ := do(t, "POST", siteWith(t, f, false, "someone", tune).URL+"/admin/case/3/answer", good); code != http.StatusNotFound {
		t.Errorf("not an operator: %d", code)
	}
	s := siteWith(t, f, true, "me", tune)
	if code, _, body := do(t, "POST", s.URL+"/admin/case/3/answer", url.Values{"text": {"   "}}); code != http.StatusBadRequest || !strings.Contains(body, "Write your message, then send it again.") {
		t.Errorf("empty: %d\n%s", code, body)
	}
	if code, _, _ := do(t, "POST", s.URL+"/admin/case/2/answer", good); code != http.StatusNotFound {
		t.Errorf("no report: %d", code)
	}
	f.reportsDown = true
	if code, _, body := do(t, "POST", s.URL+"/admin/case/3/answer", good); code != http.StatusServiceUnavailable || !strings.Contains(body, msgSendReadFail) {
		t.Errorf("down: %d\n%s", code, body)
	}
	f.reportsDown = false
	if rep, _, _ := f.ReportOfCase(context.Background(), 3); len(rep.Messages) != 0 || len(f.logged()) != 0 || told != 0 {
		t.Errorf("a refusal sent something: %+v, %d log lines, told %d", rep.Messages, len(f.logged()), told)
	}
}

// A report sent without names has no owner: it reads as someone's, never as
// Mergepace's own, on the Cases list and on its case (#1285).
func TestReportWithoutNamesIsSomeones(t *testing.T) {
	t.Parallel()
	f := withReports()
	f.cases[len(f.cases)-1].Owner = ""
	f.reports[4].Owner = ""
	s := site(t, f, true, "me")
	for _, path := range []string{"/admin", "/admin/case/4"} {
		_, _, body := do(t, "GET", s.URL+path, nil)
		if !strings.Contains(body, "Someone sent a report.") || strings.Contains(body, "Mergepace sent a report") {
			t.Errorf("%s:\n%s", path, body)
		}
	}
}
