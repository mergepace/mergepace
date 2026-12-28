package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// triageLabelHost answers the code host's "add labels" call for any issue of
// acme/app with refuse (0: 200), keeping each call as "#N labels-body";
// everything else goes to the site's host.
type triageLabelHost struct {
	mu     sync.Mutex
	adds   []string
	refuse int
	// text is the body of each issue as the code host reads it now (a
	// missing issue is 404); listed is the task list (labels=agent-ready),
	// "[]" when empty.
	text   map[int]string
	listed string
}

// setText makes the code host read issue's body as text from now on.
func (l *triageLabelHost) setText(issue int, text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text[issue] = text
}

// setListed makes the code host's task list answer listed from now on.
func (l *triageLabelHost) setListed(listed string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.listed = listed
}

// routes answers the task list (asked with the task label) and each
// issue whose text the host keeps.
func (l *triageLabelHost) routes(r *http.Request) githubtest.Routes {
	l.mu.Lock()
	defer l.mu.Unlock()
	rt := githubtest.Routes{}
	if strings.Contains(r.URL.Query().Get("labels"), "agent-ready") {
		rt["/repos/acme/app/issues"] = l.listed
	}
	for n, text := range l.text {
		body, _ := json.Marshal(text)
		rt["/repos/acme/app/issues/"+strconv.Itoa(n)] = fmt.Sprintf(`{"number":%d,"state":"open","body":%s,"updated_at":%q,"labels":[{"name":"agent-ready"}],"repository_url":"https://api.example/repos/acme/app"}`, n, body, triageIssueAt)
	}
	return rt
}

// triageIssueAt is when every issue's text last changed on the fake code
// host.
const triageIssueAt = "2026-12-01T10:00:00Z"

func (l *triageLabelHost) calls() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.adds...)
}

// triageSite is a signed-in site (as octo, with permission perm) whose
// notes are mem's: #12's summary holds markup and files, #13 is dismissed,
// #14's issue closed and #15 is a duplicate. The code host's label calls
// go to the returned triageLabelHost, which also reads the issues' texts
// (#12's is "Fix the login page.\nPaths: web/login.go") and lists the tasks the router reads.
// The router keeps approved task texts in the returned acceptTexts.
func triageSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *notesMem, *triageLabelHost) {
	srv, app, c, mem, lh, _ := triageSiteTexts(t, perm)
	return srv, app, c, mem, lh
}

// triageSiteTexts is triageSite with the router's approved task texts.
func triageSiteTexts(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *notesMem, *triageLabelHost, *acceptTexts) {
	t.Helper()
	h := &prHost{files: `[]`, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		statuses: `{"state":"pending","total_count":0}`}
	srv, app, c, _ := taskSiteOn(t, h, perm, `[]`, config.IdeasDecide)
	lh := &triageLabelHost{text: map[int]string{12: "Fix the login page.\nPaths: web/login.go"}, listed: `[]`}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rt := lh.routes(r); r.Method == http.MethodGet && rt[r.URL.Path] != "" {
			rt.ServeHTTP(w, r)
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/app/issues/"); ok && r.Method == http.MethodPost && strings.HasSuffix(rest, "/labels") {
			b, _ := io.ReadAll(r.Body)
			lh.mu.Lock()
			lh.adds = append(lh.adds, "#"+strings.TrimSuffix(rest, "/labels")+" "+string(b))
			refuse := lh.refuse
			lh.mu.Unlock()
			if refuse != 0 {
				http.Error(w, `{"message":"no"}`, refuse)
				return
			}
			io.WriteString(w, `[]`)
			return
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	texts := &acceptTexts{rows: map[string]route.TaskText{}}
	app.Router.Src, app.Router.TaskTexts = app.GitHub, texts
	mem := &notesMem{}
	t0 := time.Now().Add(-time.Hour)
	for i, n := range []store.TriageNote{
		{Issue: 12, Kind: "bug", Summary: `The <b>login</b> page <script>alert("x")</script> crashes.`, Files: []string{"web/<login>.go"}},
		{Issue: 13, Kind: "question", Summary: "Dismissed already.", DismissedAt: t0},
		{Issue: 14, Kind: "feature", Summary: "Its issue closed."},
		{Issue: 15, Kind: "duplicate", DuplicateOf: 3, Summary: "Same as another."},
	} {
		n.Repo, n.At = "acme/app", t0.Add(time.Duration(i)*time.Minute)
		mem.rows = append(mem.rows, n)
	}
	mem.issues = map[int]store.TriageIssue{14: {Closed: true, LabelKnown: true, At: t0}}
	app.TriageNotes = mem
	return srv, app, c, mem, lh, texts
}

// liveText is acme/app's live part as the viewer on c sees it, unescaped.
func liveText(t *testing.T, c *http.Client, srv *httptest.Server) (raw, text string) {
	t.Helper()
	_, body := get(t, c, srv.URL+"/r/acme/app/live")
	return body, html.UnescapeString(body)
}

const (
	triageLabelForm = `action="/r/acme/app/triage/label"`
	labelURL        = "/r/acme/app" + triageLabelPath
)

// #5833: a waiting note is a row in Today › Needs you, marked as outside
// text and not a decision, its summary and files escaped (never markup);
// a dismissed note and one whose issue closed show nothing. A person with
// write access gets Add the task label and Dismiss.
func TestTriageNotesInNeedsYou(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _ := triageSite(t, "write")
	raw, text := liveText(t, c, srv)
	for _, want := range []string{triageNotDecision, "Look at outside issue #12: a bug", "Look at outside issue #15: maybe a duplicate of #3",
		triageAbout, "Files it may touch: web/<login>.go", "Add the task label", "Dismiss"} {
		if !strings.Contains(text, want) {
			t.Errorf("the live part doesn't say %q", want)
		}
	}
	if !strings.Contains(raw, "&lt;script&gt;") || strings.Contains(raw, `<script>alert`) || strings.Contains(raw, "<b>login</b>") {
		t.Errorf("the summary isn't escaped:\n%s", raw)
	}
	if !strings.Contains(raw, triageLabelForm) || !strings.Contains(raw, `name="issue" value="12"`) {
		t.Errorf("no Add the task label for #12:\n%s", raw)
	}
	for _, gone := range []string{"Outside issue #13", "Outside issue #14", "Dismissed already", "Its issue closed"} {
		if strings.Contains(text, gone) {
			t.Errorf("the live part shows %q", gone)
		}
	}
}

// Add the task label adds the repository's task label, and only it, to
// the issue through the code host, then the row leaves; a note no longer
// waiting is refused with no write.
func TestTriageAddTheTaskLabel(t *testing.T) {
	t.Parallel()
	srv, _, c, mem, lh := triageSite(t, "write")
	code, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"12"}})
	if code != http.StatusOK {
		t.Fatalf("press: %d %s", code, body)
	}
	if got := lh.calls(); len(got) != 1 || got[0] != `#12 {"labels":["agent-ready"]}` {
		t.Fatalf("label calls: %q", got)
	}
	if !mem.issue(12).Labelled {
		t.Error("the label isn't saved on the note")
	}
	if strings.Contains(html.UnescapeString(body), "outside issue #12") {
		t.Error("the answer still shows #12")
	}
	for _, issue := range []string{"12", "13", "14", "99", "x", ""} {
		// Pressed from the page (htmx), a refusal answers the live part
		// with the reason on top.
		if _, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {issue}}); !strings.Contains(html.UnescapeString(body), triageGone) {
			t.Errorf("#%s not waiting: %s", issue, body)
		}
	}
	if got := lh.calls(); len(got) != 1 {
		t.Fatalf("label calls after refusals: %q", got)
	}
}

// triageNext is what next_task hands builder-1 in acme/app now: the task,
// or "held" when #12 is skipped as edited after it was labelled.
func triageNext(t *testing.T, app *Server) string {
	t.Helper()
	res, err := app.Router.Next(context.Background(), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task != nil {
		return res.Task.Ref
	}
	for _, sk := range res.Skipped {
		if sk.Task == "#12" && sk.Kind == route.SkipEditedAfterLabel {
			return "held"
		}
	}
	t.Fatalf("next_task: %s %s %+v", res.Why, res.Reason, res.Skipped)
	return ""
}

// triageListed is the code host's task list holding #12 labelled, with
// body, changed at updated. Its author is listed as a member so that who
// added the label isn't read: only the text decides here.
func triageListed(body, updated string) string {
	b, _ := json.Marshal(body)
	return `[{"number":12,"title":"Login crashes","body":` + string(b) + `,"state":"open","labels":[{"name":"agent-ready"}],"author_association":"MEMBER","updated_at":"` + updated + `"}]`
}

// Add the task label saves the issue's text, read just before the label,
// as approved by the person who pressed (#6049): the label comes from the
// GitHub App, whose labeled event approves nothing. An outside author's
// edit after that read is then held, never handed out as the task; the
// text the person approved is handed out.
func TestTriageAddTheTaskLabelApprovesTheTextRead(t *testing.T) {
	t.Parallel()
	read := "Fix the login page.\nPaths: web/login.go"
	for _, edited := range []bool{false, true} {
		srv, app, c, _, lh, texts := triageSiteTexts(t, "write")
		// The task list the router reads after the press: the text read,
		// changed only by the label, or edited by the outside author
		// after the press read it.
		listed, want := triageListed(read, "2026-12-01T10:00:05Z"), "#12"
		if edited {
			listed, want = triageListed(read+" web/admin.go", "2026-12-01T10:00:09Z"), "held"
		}
		lh.setListed(listed)
		if code, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"12"}}); code != http.StatusOK {
			t.Fatalf("press: %d %s", code, body)
		}
		if got := texts.saved(); len(got) != 1 || got[0] != "#12 "+route.TextKey(read)+" octo" {
			t.Fatalf("approved: %q", got)
		}
		if got := triageNext(t, app); got != want {
			t.Errorf("edited %v: next_task hands out %q, want %q", edited, got, want)
		}
	}
}

// When the issue's text can't be read, or this server keeps no approved
// task texts, Add the task label is refused with what to do next, and
// nothing is labelled or approved (fail closed).
func TestTriageAddTheTaskLabelNeedsTheText(t *testing.T) {
	t.Parallel()
	srv, _, c, mem, lh, texts := triageSiteTexts(t, "write")
	// #15's note waits, but the code host can't read its issue.
	if _, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"15"}}); !strings.Contains(html.UnescapeString(body), triageTextProblem) {
		t.Errorf("unreadable issue: %s", body)
	}
	if len(lh.calls()) != 0 || len(texts.saved()) != 0 || mem.issue(15).Labelled {
		t.Errorf("unreadable issue: labelled %q, approved %q", lh.calls(), texts.saved())
	}

	srv, app, c, mem, lh, _ := triageSiteTexts(t, "write")
	app.Router.TaskTexts = nil
	if _, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"12"}}); !strings.Contains(html.UnescapeString(body), triageNoTexts) {
		t.Errorf("no task texts: %s", body)
	}
	if len(lh.calls()) != 0 || mem.issue(12).Labelled {
		t.Errorf("no task texts: labelled %q", lh.calls())
	}
}

// Only a person with write access may add the label, asked fresh from
// GitHub: read access, an outage, a key and no sign-in are refused, each
// with what to do next, and nothing is written. A code host that refuses
// the write says to add the label on the issue.
func TestTriageAddTheTaskLabelRefused(t *testing.T) {
	t.Parallel()
	for perm, want := range map[string]string{
		"read":   "Only people with write access to acme/app can add the task label",
		"outage": "check your access with GitHub",
	} {
		srv, _, c, mem, lh := triageSite(t, perm)
		_, text := liveText(t, c, srv)
		if perm == "read" && (strings.Contains(text, "Add the task label") || !strings.Contains(text, triageNeedsWrite)) {
			t.Errorf("read access: the row offers the button or doesn't say who can:\n%s", text)
		}
		if _, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"12"}}); !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("%s: %s", perm, body)
		}
		if len(lh.calls()) != 0 || mem.issue(12).Labelled {
			t.Errorf("%s: written: %q", perm, lh.calls())
		}
	}

	srv, _, c, mem, lh := triageSite(t, "write")
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app"+triageLabelPath, strings.NewReader("issue=12"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer tok")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a key: %v %v", resp, err)
	}
	lh.mu.Lock()
	lh.refuse = http.StatusForbidden
	lh.mu.Unlock()
	if _, _, body := postHX(t, c, srv.URL, labelURL, url.Values{"issue": {"12"}}); !strings.Contains(html.UnescapeString(body), "it needs Issues: write") ||
		!strings.Contains(html.UnescapeString(body), "add the label agent-ready yourself") {
		t.Errorf("the code host refuses: %s", body)
	}
	if mem.issue(12).Labelled {
		t.Error("saved as labelled after the code host refused")
	}

	// No sign-in: no one may add it; the row says to add it on the issue.
	app := overviewServer(t)
	app.TriageNotes = &notesMem{rows: []store.TriageNote{{Repo: "acme/app", Issue: 12, Kind: "bug", Summary: "s", At: overviewNow}}}
	open := serveApp(t, app)
	if code, _, body := postHX(t, open.Client(), open.URL, labelURL, url.Values{"issue": {"12"}}); code != http.StatusForbidden || !strings.Contains(body, "needs sign-in with GitHub") {
		t.Errorf("without sign-in: %d %s", code, body)
	}
	if n := app.triageNeedFor(context.Background(), httptest.NewRequest(http.MethodGet, "/r/acme/app/live", nil), "acme/app"); n == nil || n.CanLabel || !n.CanDismiss || n.Note != triageNeedsSignIn {
		t.Errorf("without sign-in: %+v", n)
	}
}

// Dismiss hides the row for everyone, saved with who; again, or for a
// note that isn't there, it is refused. Read access may not; without
// sign-in, whoever opens the pages may.
func TestTriageDismiss(t *testing.T) {
	t.Parallel()
	srv, _, c, mem, lh := triageSite(t, "write")
	dismiss := "/r/acme/app" + triageDismissPath
	if code, _, body := postHX(t, c, srv.URL, dismiss, url.Values{"issue": {"15"}}); code != http.StatusOK || strings.Contains(body, "outside issue #15") {
		t.Fatalf("dismiss: %d %s", code, body)
	}
	for _, n := range mem.all() {
		if n.Issue == 15 && (n.DismissedAt.IsZero() || n.DismissedBy != "octo") {
			t.Errorf("dismissed: %+v", n)
		}
	}
	for _, issue := range []string{"15", "13", "99"} {
		if _, _, body := postHX(t, c, srv.URL, dismiss, url.Values{"issue": {issue}}); !strings.Contains(html.UnescapeString(body), triageGone) {
			t.Errorf("#%s again: %s", issue, body)
		}
	}
	if len(lh.calls()) != 0 {
		t.Errorf("dismiss wrote to the code host: %q", lh.calls())
	}
	// Everyone: another viewer's page doesn't show it either.
	if _, text := liveText(t, c, srv); strings.Contains(text, "outside issue #15") || !strings.Contains(text, "outside issue #12") {
		t.Errorf("after dismiss:\n%s", text)
	}

	srv, _, c, mem, _ = triageSite(t, "read")
	if _, _, body := postHX(t, c, srv.URL, dismiss, url.Values{"issue": {"12"}}); !strings.Contains(body, "can dismiss a triage note") {
		t.Errorf("read access: %s", body)
	}
	if n, _, _ := mem.TriageNotesWaiting(context.Background(), "acme/app", 10); len(n) != 2 {
		t.Errorf("read access dismissed one: %+v", n)
	}

	app := overviewServer(t)
	open := &notesMem{rows: []store.TriageNote{{Repo: "acme/app", Issue: 12, Kind: "bug", Summary: "s", At: overviewNow}}}
	app.TriageNotes = open
	site := serveApp(t, app)
	if code, _, body := postHX(t, site.Client(), site.URL, dismiss, url.Values{"issue": {"12"}}); code != http.StatusOK && code != http.StatusSeeOther {
		t.Errorf("without sign-in: %d %s", code, body)
	}
	if n := open.all(); n[0].DismissedAt.IsZero() || n[0].DismissedBy != "" {
		t.Errorf("without sign-in: %+v", n)
	}
}

// Closing an outside issue, or adding the task label to it, is saved from
// the issue event and the row leaves; reopening or taking the label off
// brings it back; an older delivery changes nothing, and an issue whose
// author has write access, or a delivery with no time, saves nothing.
func TestTriageNoteLeavesOnIssueEvents(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	mem := &notesMem{}
	app.TriageNotes = mem
	now := time.Now()
	labelled := func(action string, n int, labels string, at time.Time) string {
		return `{"action":"` + action + `","repository":{"full_name":"acme/app","default_branch":"main"},"label":{"name":"agent-ready"},` +
			`"issue":{"number":` + strconv.Itoa(n) + `,"state":"open","author_association":"NONE","updated_at":"` + stamp(at) + `","labels":[` + labels + `]}}`
	}
	deliverOK(t, srv.URL, "issues", outsideIssueHook("closed", 20, "NONE", `"state":"closed",`, now))
	if st := mem.issue(20); !st.Closed || !st.LabelKnown || st.Labelled {
		t.Errorf("closed: %+v", st)
	}
	deliverOK(t, srv.URL, "issues", outsideIssueHook("reopened", 20, "NONE", "", now.Add(-time.Minute))) // older
	if !mem.issue(20).Closed {
		t.Error("an older delivery reopened it")
	}
	deliverOK(t, srv.URL, "issues", outsideIssueHook("reopened", 20, "NONE", "", now.Add(time.Minute)))
	if mem.issue(20).Closed {
		t.Error("reopened: still closed")
	}
	deliverOK(t, srv.URL, "issues", labelled("labeled", 21, `{"name":"Agent-Ready"}`, now))
	if !mem.issue(21).Labelled {
		t.Error("labelled: not saved")
	}
	deliverOK(t, srv.URL, "issues", labelled("unlabeled", 21, `{"name":"bug"}`, now.Add(time.Minute)))
	if mem.issue(21).Labelled {
		t.Error("unlabelled: still labelled")
	}
	deliverOK(t, srv.URL, "issues", outsideIssueHook("deleted", 22, "NONE", "", now))
	if !mem.issue(22).Closed {
		t.Error("deleted: not gone")
	}
	deliverOK(t, srv.URL, "issues", outsideIssueHook("closed", 30, "MEMBER", `"state":"closed",`, now))
	deliverOK(t, srv.URL, "issues", strings.Replace(outsideIssueHook("closed", 31, "NONE", `"state":"closed",`, now), `"updated_at":"`+stamp(now)+`",`, "", 1))
	if st := mem.issue(30); st != (store.TriageIssue{}) {
		t.Errorf("an author with write access: %+v", st)
	}
	if st := mem.issue(31); st != (store.TriageIssue{}) {
		t.Errorf("no time: %+v", st)
	}

	// An author who got write access after the note came: the close still
	// saves, so the row leaves.
	mem.rows = append(mem.rows, store.TriageNote{Repo: "acme/app", Issue: 32, Summary: "s", Kind: "task", At: now})
	deliverOK(t, srv.URL, "issues", outsideIssueHook("closed", 32, "COLLABORATOR", `"state":"closed",`, now))
	if st := mem.issue(32); !st.Closed {
		t.Errorf("a note's issue closed after its author got write access: %+v", st)
	}

	// The save fails: the delivery asks to be sent again.
	mem.mu.Lock()
	mem.err = errors.New("db down")
	mem.mu.Unlock()
	body := outsideIssueHook("closed", 23, "NONE", `"state":"closed",`, now)
	if code := deliver(t, srv.URL, "issues", body, sign("s3cret", body)); code != http.StatusServiceUnavailable {
		t.Errorf("save fails: %d", code)
	}
}
