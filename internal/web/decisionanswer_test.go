package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// questionsSource is a task source listing the questions waiting, which a
// test can change between presses.
type questionsSource struct {
	route.TaskSource
	mu   sync.Mutex
	list []route.Question
}

func (*questionsSource) Name() string { return "github" }

func (q *questionsSource) Tasks(context.Context, string) ([]route.Task, error) { return nil, nil }

func (q *questionsSource) AskedSince(context.Context, string, string) ([]route.Question, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]route.Question(nil), q.list...), nil
}

func (q *questionsSource) set(list ...route.Question) {
	q.mu.Lock()
	q.list = list
	q.mu.Unlock()
}

// answerHost is the code host's adapter with AnswerAsPerson recorded (err
// refuses it, as GitHub does for a sign-in that may not write issues).
type answerHost struct {
	*github.Client
	mu    sync.Mutex
	calls []string // "number|body|label|login|token set"
	err   error
}

func (a *answerHost) AnswerAsPerson(_ context.Context, owner, name string, number int, body, label, login, token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, owner+"/"+name+"|"+strconv.Itoa(number)+"|"+body+"|"+label+"|"+login+"|"+boolWord(token != ""))
	return a.err
}

func (a *answerHost) took() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

func boolWord(b bool) string {
	if b {
		return "token"
	}
	return "no token"
}

// optionsLine is a planner's question with two options, the second
// recommended.
const optionsLine = "Needs a person: which way? Options: (1) keep it (2) drop it Recommended: (2)"

// answerSite is a signed-in site (as octo, with permission perm) whose
// repository has #448 waiting for an answer to line, decisions kept in a
// fake store and the code host's adapter recording answers.
func answerSite(t *testing.T, perm, line string) (*httptest.Server, *Server, *http.Client, *decisionsFake, *questionsSource, *answerHost) {
	t.Helper()
	srv, app, c, fake := decisionsSite(t, perm)
	qs := &questionsSource{}
	qs.set(route.Question{Ref: "#448", At: time.Now().Add(-3 * time.Hour), Line: "which way?", FullLine: line, URL: "https://github.com/acme/app/issues/448#issuecomment-1"})
	app.Router.TaskSources = []route.TaskSource{qs}
	host := &answerHost{Client: app.Router.Src.(*github.Client)}
	app.Router.Src = host
	return srv, app, c, fake, qs, host
}

// pressAnswer presses option n (with text) of ref's question, as htmx does.
func pressAnswer(t *testing.T, c *http.Client, srv *httptest.Server, ref string, n int, text string) (int, string) {
	t.Helper()
	form := url.Values{"ref": {ref}, "option": {strconv.Itoa(n)}, "text": {text}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+answerPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(b))
}

// needsYou is the Needs you part of the live cards.
func needsYou(t *testing.T, c *http.Client, srv *httptest.Server) string {
	t.Helper()
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	return html.UnescapeString(body)
}

// A question with options shows one button per option, the recommended one
// first and marked, to a person with write access; with read access the
// item is as before. Both see the link to the Decisions page.
func TestAnswerButtonsOnlyForWriteAccess(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _, _ := answerSite(t, "write", optionsLine)
	body := needsYou(t, c, srv)
	inOrder(t, body, "which way?", "Drop it (recommended)", "Keep it", "See all decisions")
	if !strings.Contains(body, `action="/r/acme/app/questions/answer"`) || !strings.Contains(body, `name="text" value="drop it"`) {
		t.Fatalf("no answer buttons for a writer:\n%s", body)
	}

	srv, _, c, _, _, _ = answerSite(t, "read", optionsLine)
	body = needsYou(t, c, srv)
	if !strings.Contains(body, "which way?") || !strings.Contains(body, "See all decisions") {
		t.Fatalf("the item is gone for a reader:\n%s", body)
	}
	if strings.Contains(body, "/questions/answer") || strings.Contains(body, "Recommended: drop it") {
		t.Fatalf("a reader sees answer buttons:\n%s", body)
	}
}

// Options that can't be read (a marker written twice) show no buttons, and
// a press for them records nothing.
func TestAnswerButtonsNotGuessed(t *testing.T) {
	t.Parallel()
	srv, app, c, fake, _, host := answerSite(t, "write", "Needs a person: q? Options: (1) like (2) above (2) b")
	body := needsYou(t, c, srv)
	if !strings.Contains(body, "above") || strings.Contains(body, "/questions/answer") {
		t.Fatalf("buttons guessed from options that can't be read:\n%s", body)
	}
	if code, msg := pressAnswer(t, c, srv, "#448", 1, "like"); code != http.StatusOK || !strings.Contains(msg, "changed since this page was drawn") {
		t.Fatalf("press: %d %q", code, msg)
	}
	if fake.count() != 0 || len(host.took()) != 0 || len(app.Events.Recent("acme/app", 10)) != 0 {
		t.Fatalf("a press on unreadable options changed something: %+v", fake.rows)
	}
}

// Pressing an option records the decision (audited), posts "Answer:" and
// removes the question label as the person; the item is gone. A second
// press finds the label gone, says so and records nothing.
func TestAnswerRecordsAndPostsAsThePerson(t *testing.T) {
	t.Parallel()
	srv, app, c, fake, qs, host := answerSite(t, "write", optionsLine)
	app.Now = func() time.Time { return time.Date(2026, 12, 22, 23, 30, 0, 0, time.UTC) }
	needsYou(t, c, srv) // the page the button is on
	code, body := pressAnswer(t, c, srv, "#448", 2, "drop it")
	if code != http.StatusOK {
		t.Fatalf("press: %d %q", code, body)
	}
	if fake.count() != 1 || fake.rows[0].Issue != 448 || fake.rows[0].Text != "drop it" || fake.rows[0].Who != "octo" {
		t.Fatalf("recorded %+v", fake.rows)
	}
	if got := host.took(); len(got) != 1 || got[0] != "acme/app|448|Answer (owner, 2026-12-22): drop it|needs-answer|octo|token" {
		t.Fatalf("answer calls: %q, want one as octo with their token", got)
	}
	if ev := app.Events.Recent("acme/app", 10); len(ev) != 1 || ev[0].Kind != events.SettingChanged || !strings.Contains(ev[0].Detail, "Decision recorded: drop it (answers #448)") {
		t.Fatalf("audit: %+v", ev)
	}
	if strings.Contains(body, "which way?") {
		t.Fatalf("the answered question is still listed:\n%s", body)
	}

	settleBackground(t, app) // the first press's own re-read ends before the label goes
	qs.set()                 // the label is gone now
	code, body = pressAnswer(t, c, srv, "#448", 2, "drop it")
	if code != http.StatusOK || !strings.Contains(body, "#448 no longer has the label needs-answer") || !strings.Contains(body, "Nothing new was recorded") {
		t.Fatalf("second press: %d %q", code, body)
	}
	if fake.count() != 1 || len(host.took()) != 0 {
		t.Fatalf("second press recorded or posted again: %+v", fake.rows)
	}
}

// When the person's sign-in may not write issues, the decision is
// recorded only and the item says to answer on the issue; pressing again
// records nothing new.
func TestAnswerWithoutIssueWrite(t *testing.T) {
	t.Parallel()
	srv, _, c, fake, _, host := answerSite(t, "write", optionsLine)
	host.err = &github.Error{Status: http.StatusForbidden, Body: "Resource not accessible by integration"}
	needsYou(t, c, srv)
	code, body := pressAnswer(t, c, srv, "#448", 1, "keep it")
	if code != http.StatusOK || fake.count() != 1 || fake.rows[0].Text != "keep it" {
		t.Fatalf("press: %d, recorded %+v", code, fake.rows)
	}
	if !strings.Contains(body, answerThere("needs-answer")) || !strings.Contains(body, "https://github.com/acme/app/issues/448#issuecomment-1") {
		t.Fatalf("no fallback line with the issue link:\n%s", body)
	}
	if len(host.took()) != 1 {
		t.Fatal("the answer wasn't tried as the person")
	}
	// The next refresh still says so, with no button to press again.
	if body := needsYou(t, c, srv); strings.Contains(body, answerPath) || !strings.Contains(body, answerRecorded("needs-answer")) {
		t.Fatalf("the next refresh forgot the answer:\n%s", body)
	}
	code, body = pressAnswer(t, c, srv, "#448", 1, "keep it")
	if code != http.StatusOK || fake.count() != 1 || !strings.Contains(body, "already recorded") {
		t.Fatalf("second press: %d %q, recorded %+v", code, body, fake.rows)
	}
}

// Only a person with write access may press; a key, another site or a
// reader changes nothing.
func TestAnswerRefusals(t *testing.T) {
	t.Parallel()
	srv, _, c, fake, _, host := answerSite(t, "read", optionsLine)
	if code, msg := pressAnswer(t, c, srv, "#448", 2, "drop it"); code != http.StatusOK || !strings.Contains(msg, "Only people with write access") {
		t.Errorf("reader: %d %q", code, msg)
	}
	form := url.Values{"ref": {"#448"}, "option": {"2"}, "text": {"drop it"}}.Encode()
	for name, set := range map[string]func(*http.Request){
		"cross-site": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"key":        func(r *http.Request) { r.Header.Set("Origin", srv.URL); r.Header.Set("Authorization", "Bearer tok") },
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+answerPath, strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		set(req)
		resp, err := c.Do(req)
		if err != nil || resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %v %v", name, resp, err)
		}
	}
	if fake.count() != 0 || len(host.took()) != 0 {
		t.Fatalf("a refused press changed something: %+v", fake.rows)
	}
}

// Without script, a press that couldn't be posted as the person lands on
// the Decisions page, which says to answer on the issue.
func TestAnswerWithoutScript(t *testing.T) {
	t.Parallel()
	srv, _, c, fake, _, host := answerSite(t, "write", optionsLine)
	host.err = &github.Error{Status: http.StatusForbidden}
	needsYou(t, c, srv)
	form := url.Values{"ref": {"#448"}, "option": {"1"}, "text": {"keep it"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+answerPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	nf := *c
	nf.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := nf.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || loc != "/r/acme/app/knowledge?open=dec&done=answer&issue=448" || fake.count() != 1 {
		t.Fatalf("press: %d %q, recorded %+v", resp.StatusCode, loc, fake.rows)
	}
	_, body := get(t, c, srv.URL+loc)
	if !strings.Contains(html.UnescapeString(body), "Decision recorded. Answer on #448 and remove the label needs-answer to hand the task out again.") {
		t.Fatalf("no notice:\n%s", body)
	}
}

// The question itself is above its answers, whole and as text only, on Today
// and on the task's page, also for someone who can't answer it; cards saved
// before it was kept show the line cut short.
func TestQuestionIsAboveItsAnswers(t *testing.T) {
	t.Parallel()
	asks := "Where should a repository's file be refused, and who <b>sees</b> it? The design names only the server's file, and nothing says where a refusal goes."
	line := "Needs a person: " + asks + " Options: (1) keep it (2) drop it Recommended: (2)"
	escaped := html.EscapeString(asks)
	for _, perm := range []string{"write", "read"} {
		srv, _, c, _, _, _ := answerSite(t, perm, line)
		_, live := get(t, c, srv.URL+"/r/acme/app/live")
		inOrder(t, live, "Answer the question on #448", escaped, "Waiting since", "See all decisions")
		if perm == "write" {
			inOrder(t, live, escaped, "Drop it (recommended)")
		}
		if strings.Count(live, escaped) != 1 {
			t.Errorf("%s: the question shows %d times", perm, strings.Count(live, escaped))
		}
		_, page := get(t, c, srv.URL+"/r/acme/app/task/%23448")
		if !strings.Contains(page, escaped) {
			t.Errorf("%s: the task page cuts the question", perm)
		}
	}
	old := liveData{Repo: "acme/app"}.stuckRow(0, stuckLine{Item: stuck.Item{Kind: stuck.NeedsAnswer, Ref: "#9", Why: "#9 has waited 3 h for an answer: Move them or <i>freeze</i> them?"}})
	if old.Line != "Move them or <i>freeze</i> them?" {
		t.Errorf("older card's question: %q", old.Line)
	}
	if none := (liveData{Repo: "acme/app"}).stuckRow(0, stuckLine{Item: stuck.Item{Kind: stuck.NeedsAnswer, Ref: "#9", Since: time.Now(), Why: "#9 has waited 3 h for an answer to a question."}}); !strings.HasPrefix(string(none.LineHTML), "Waiting since") {
		t.Errorf("no question read: %q", none.LineHTML)
	}
}

// An answer too long for a button has a short one, with the whole answer
// beside it.
func TestLongAnswersStandBesideShortButtons(t *testing.T) {
	t.Parallel()
	long := "Keep the file and warn everyone who opens it"
	d := liveData{Repo: "acme/app"}
	got := d.answerButtons(stuckLine{Item: stuck.Item{Ref: "#9"}, Options: []string{"Drop it", long}, Recommended: 2})
	if len(got) != 2 || got[0].Label != "Choose 2 (recommended)" || got[0].Beside != long || got[1].Label != "Choose 1" || got[1].Beside != "Drop it" {
		t.Fatalf("buttons %+v %+v", got[0], got[1])
	}
	inOrder(t, renderPart(t, "ui-answer", got[0]), ">Choose 2 (recommended)</button>", "<span>"+long+"</span>")
}
