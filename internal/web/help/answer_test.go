package help

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/operator"
)

func (s *site) post(t *testing.T, path string, form url.Values) (*httptest.ResponseRecorder, *View) {
	t.Helper()
	s.mu.Lock()
	s.last = nil
	s.mu.Unlock()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec, s.last
}

// An answer goes to the case, and the page then says it was sent.
func TestAnswerIsSent(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	rec, _ := s.post(t, "/support/1", url.Values{"message": {"It still fails.\nSee above."}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/support/1?answered=1" {
		t.Fatalf("code %d, location %q", rec.Code, rec.Header().Get("Location"))
	}
	got := s.db.Kept()[0].Messages
	if len(got) != 1 || got[0].FromTeam || got[0].Text != "It still fails.\nSee above." {
		t.Fatalf("kept %+v", got)
	}
	_, v := s.get(t, "/support/1?answered=1")
	if v.Notice != "Sent. We'll answer here." {
		t.Errorf("notice %q", v.Notice)
	}
	s.hx = true
	rec, _ = s.post(t, "/support/1", url.Values{"message": {"Again"}})
	if rec.Header().Get("HX-Redirect") != "/support/1?answered=1" {
		t.Errorf("htmx press: %v", rec.Header())
	}
}

// Someone else's report, or none, is "not found", and nothing is kept.
func TestAnswerOnAnotherPersonsReport(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	s.who = me + 1
	for _, p := range []string{"/support/1", "/support/1/solved", "/support/9"} {
		if rec, _ := s.post(t, p, url.Values{"message": {"hi"}}); rec.Code != http.StatusNotFound {
			t.Errorf("%s: code %d, want 404", p, rec.Code)
		}
	}
	if rec, _ := s.get(t, "/support/1/live"); rec.Code != http.StatusNotFound {
		t.Errorf("live: code %d, want 404", rec.Code)
	}
	if len(s.db.Kept()[0].Messages) != 0 || !s.db.Kept()[0].Open() {
		t.Errorf("changed someone else's report: %+v", s.db.Kept()[0])
	}
}

// An empty answer is refused and says what to do.
func TestAnswerEmptyAndFailing(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	rec, v := s.post(t, "/support/1", url.Values{"message": {"  "}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(v.Problem, "Write your answer") {
		t.Fatalf("code %d, problem %q", rec.Code, v.Problem)
	}
	s.db.MessageErr = http.ErrAbortHandler
	rec, v = s.post(t, "/support/1", url.Values{"message": {"hello"}})
	if rec.Code != http.StatusServiceUnavailable || v.Report.Draft != "hello" || !strings.Contains(v.Problem, "still here") {
		t.Fatalf("code %d, draft %q, problem %q", rec.Code, v.Report.Draft, v.Problem)
	}
}

// "It's solved" closes at once; the page says writing opens it again,
// before the person writes; writing again opens it.
func TestSolvedClosesAndWritingOpensAgain(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	rec, _ := s.post(t, "/support/1/solved", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/support/1?solved=1" || s.db.Kept()[0].Open() {
		t.Fatalf("code %d, location %q, kept %+v", rec.Code, rec.Header().Get("Location"), s.db.Kept()[0])
	}
	_, v := s.get(t, "/support/1?solved=1")
	if !v.Report.Closed || !strings.Contains(v.Report.Reopen, "opens it again") || !strings.Contains(v.Notice, "opens again") || v.Report.State.Text != "Closed" {
		t.Fatalf("closed page: %+v notice %q", v.Report, v.Notice)
	}
	// Pressing it again changes nothing and doesn't fail.
	if rec, _ = s.post(t, "/support/1/solved", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("again: code %d", rec.Code)
	}
	s.post(t, "/support/1", url.Values{"message": {"It came back."}})
	_, v = s.get(t, "/support/1")
	if v.Report.Closed || v.Report.Reopen != "" || !s.db.Kept()[0].Open() {
		t.Errorf("not open again: %+v", v.Report)
	}
}

// Past the day's limit the page says when to write again and keeps the
// text; later it works.
func TestAnswerDayLimit(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	for i := 0; i < operator.MessagesADay; i++ {
		if rec, _ := s.post(t, "/support/1", url.Values{"message": {"m"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("message %d: code %d", i, rec.Code)
		}
	}
	rec, v := s.post(t, "/support/1", url.Values{"message": {"my long text"}})
	again := t0.Add(operator.SendDay).UTC().Format("15:04 UTC on 2 January")
	if rec.Code != http.StatusTooManyRequests || v.Report.Draft != "my long text" || !strings.Contains(v.Problem, "You can send again at "+again) {
		t.Fatalf("code %d, draft %q, problem %q", rec.Code, v.Report.Draft, v.Problem)
	}
	if n := len(s.db.Kept()[0].Messages); n != operator.MessagesADay {
		t.Errorf("kept %d messages", n)
	}
}

// The live part is only the state and answers, and shows a new answer.
func TestLivePartShowsNewAnswer(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.send(t, report("/settings", false))
	_, v := s.get(t, "/support/1/live")
	if v.Page != PageLive || len(v.Report.Messages) != 0 {
		t.Fatalf("view %+v", v)
	}
	s.db.TeamAnswers(1, "Fixed in the next version.", t0)
	_, v = s.get(t, "/support/1/live")
	if len(v.Report.Messages) != 1 || v.Report.Messages[0].Who != teamName || !strings.HasPrefix(v.Report.State.Text, "Your turn") {
		t.Fatalf("view %+v", v.Report)
	}
}
