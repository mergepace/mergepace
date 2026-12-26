package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// suggestFake keeps suggestions in memory as store.DB does: open, gone or
// closed per comment, a newer one replacing an older one, at most
// store.MaxOpenSuggestions open.
type suggestFake struct {
	*decisionsFake
	smu   sync.Mutex
	sugg  map[int64]store.DecisionSuggestion
	state map[int64]string
}

func newSuggestFake() *suggestFake {
	return &suggestFake{decisionsFake: &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}},
		sugg: map[int64]store.DecisionSuggestion{}, state: map[int64]string{}}
}

func (f *suggestFake) SaveDecisionSuggestion(_ context.Context, s store.DecisionSuggestion) error {
	f.smu.Lock()
	defer f.smu.Unlock()
	if st, ok := f.state[s.CommentID]; ok && (st == "closed" || !f.sugg[s.CommentID].Updated.Before(s.Updated)) {
		return nil
	}
	f.sugg[s.CommentID], f.state[s.CommentID] = s, "open"
	var open []store.DecisionSuggestion
	for id, st := range f.state {
		if st == "open" {
			open = append(open, f.sugg[id])
		}
	}
	sort.Slice(open, func(i, j int) bool { return open[i].Created.After(open[j].Created) })
	for _, o := range open[min(len(open), store.MaxOpenSuggestions):] {
		delete(f.state, o.CommentID)
		delete(f.sugg, o.CommentID)
	}
	return nil
}

func (f *suggestFake) WithdrawDecisionSuggestion(_ context.Context, _ string, id int64, updated time.Time, mark bool) error {
	f.smu.Lock()
	defer f.smu.Unlock()
	st, ok := f.state[id]
	if (!ok && mark) || (ok && st != "closed" && !f.sugg[id].Updated.After(updated)) {
		f.sugg[id], f.state[id] = store.DecisionSuggestion{CommentID: id, Updated: updated}, "gone"
	}
	return nil
}

func (f *suggestFake) TakeDecisionSuggestion(_ context.Context, _ string, id int64) (store.DecisionSuggestion, bool, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.state[id] != "open" {
		return store.DecisionSuggestion{}, false, nil
	}
	f.state[id] = "closed"
	return f.sugg[id], true, nil
}

func (f *suggestFake) ReopenDecisionSuggestion(_ context.Context, s store.DecisionSuggestion) error {
	f.smu.Lock()
	defer f.smu.Unlock()
	if f.state[s.CommentID] == "closed" {
		f.state[s.CommentID] = "open"
	}
	return nil
}

func (f *suggestFake) DecisionSuggestions(_ context.Context, _ string, limit int) ([]store.DecisionSuggestion, error) {
	f.smu.Lock()
	defer f.smu.Unlock()
	var out []store.DecisionSuggestion
	for id, st := range f.state {
		if st == "open" {
			out = append(out, f.sugg[id])
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out[:min(len(out), limit)], nil
}

func (f *suggestFake) open() []store.DecisionSuggestion {
	l, _ := f.DecisionSuggestions(context.Background(), "acme/app", 1000)
	return l
}

func TestDecisionSuggested(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", decisions.MaxText+5)
	for _, tc := range []struct {
		body, text string
		cut, ok    bool
	}{
		{"Decision: Use Postgres", "Use Postgres", false, true},
		{"  \n DECISION:  keep it small \n", "keep it small", false, true},
		{"decision:x", "x", false, true},
		{"Decision:   ", "", false, false},
		{"We made a Decision: no", "", false, false},
		{"Decisions: no", "", false, false},
		{"Decision", "", false, false},
		{"Decision: " + long, strings.Repeat("é", decisions.MaxText), true, true},
	} {
		text, cut, ok := decisionSuggested(tc.body)
		if text != tc.text || cut != tc.cut || ok != tc.ok {
			t.Errorf("%.30q: %.30q %v %v, want %.30q %v %v", tc.body, text, cut, ok, tc.text, tc.cut, tc.ok)
		}
	}
}

// decSuggestSite is decisionsSite with suggestions kept in a fake store and
// webhooks signed with "s3cret". On its GitHub, octo has perm, rev and lead
// have write access, rando has none (404), and any other login can't be
// read; h.badPerm makes rev's or lead's lookup fail.
func decSuggestSite(t *testing.T, perm string) (*decSuggestSiteT, *suggestFake) {
	t.Helper()
	h := &prHost{files: `[]`, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		statuses: `{"state":"pending","total_count":0}`}
	srv, app, c, _ := taskSiteOn(t, h, perm, heldIssues, config.IdeasDecide)
	fake := newSuggestFake()
	app.Launch.Store = fake
	app.WebhookSecret = "s3cret"
	return &decSuggestSiteT{t: t, url: srv.URL, srv: srv, app: app, c: c, h: h}, fake
}

type decSuggestSiteT struct {
	t   *testing.T
	url string
	srv *httptest.Server
	app *Server
	c   *http.Client
	h   *prHost
}

// lookupsOf is how many times login's access was asked of GitHub.
func (s *decSuggestSiteT) lookupsOf(login string) int {
	s.h.mu.Lock()
	defer s.h.mu.Unlock()
	n := 0
	for _, l := range s.h.lookups {
		if l == login {
			n++
		}
	}
	return n
}

// comment delivers an issue_comment of action on issue 7 by author with
// body, updated at.
func (s *decSuggestSiteT) comment(action string, id int64, author, body string, at time.Time) {
	s.t.Helper()
	payload := fmt.Sprintf(`{"action":%q,"repository":{"full_name":"acme/app","default_branch":"main"},"issue":{"number":7,"state":"open"},
		"comment":{"id":%d,"body":%q,"html_url":"https://github.com/acme/app/issues/7#issuecomment-%d","user":{"login":%q},"created_at":%q,"updated_at":%q},"sender":{"login":%q}}`,
		action, id, body, id, author, at.Add(-time.Minute).UTC().Format(time.RFC3339), at.UTC().Format(time.RFC3339), author)
	if code := deliver(s.t, s.url, "issue_comment", payload, sign("s3cret", payload)); code >= 300 {
		s.t.Fatalf("delivery %s: %d", action, code)
	}
}

// A "Decision:" comment on the webhook makes one suggestion and records
// nothing; an edit replaces it, a delete removes it, an edit away from
// "Decision:" removes it, and other comments make none.
func TestWebhookSuggestsDecision(t *testing.T) {
	t.Parallel()
	s, fake := decSuggestSite(t, "write")
	now := time.Now()
	s.comment("created", 1, "octo", "  decision: Use Postgres", now)
	s.comment("created", 2, "octo", "Looks good to me", now)
	if got := fake.open(); len(got) != 1 || got[0].Text != "Use Postgres" || got[0].Author != "octo" || got[0].Issue != 7 || got[0].Repo != "acme/app" {
		t.Fatalf("suggested %+v", got)
	}
	if fake.count() != 0 {
		t.Fatalf("a comment was recorded as a decision: %+v", fake.rows)
	}
	s.comment("edited", 1, "octo", "Decision: Use Postgres 16", now.Add(time.Second))
	if got := fake.open(); len(got) != 1 || got[0].Text != "Use Postgres 16" {
		t.Fatalf("after edit %+v", got)
	}
	s.comment("edited", 1, "octo", "Never mind", now.Add(2*time.Second))
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("edited away, still listed %+v", got)
	}
	s.comment("created", 3, "octo", "Decision: Ship on Fridays", now)
	s.comment("deleted", 3, "octo", "Decision: Ship on Fridays", now)
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("deleted, still listed %+v", got)
	}
	// An old body sent again isn't listed.
	s.comment("created", 4, "octo", "Decision: old", now.Add(-4*24*time.Hour))
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("an old delivery was listed %+v", got)
	}
	if fake.count() != 0 {
		t.Fatalf("recorded %+v", fake.rows)
	}
}

// The page lists open suggestions; a writer confirms one (recorded as the
// person, audited, gone from the list) and dismisses another (nothing
// recorded).
func TestDecisionSuggestionConfirmAndDismiss(t *testing.T) {
	t.Parallel()
	s, fake := decSuggestSite(t, "write")
	now := time.Now()
	s.comment("created", 1, "rev", "Decision: Use Postgres", now)
	s.comment("created", 2, "rev", "Decision: <b>Ship</b> on Fridays", now.Add(time.Second))
	_, body := get(t, s.c, s.url+"/r/acme/app/knowledge?open=dec")
	for _, want := range []string{"To confirm", "Use Postgres", "rev on #7", ">Confirm<", ">Dismiss<", "https://github.com/acme/app/issues/7#issuecomment-1"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "<b>Ship</b>") {
		t.Error("comment text shown as markup")
	}
	code, loc, msg := postDecisions(t, s.c, s.srv, "/confirm", s.url, url.Values{"comment": {"1"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/knowledge?open=dec&done=recorded" {
		t.Fatalf("confirm: %d %q %q", code, loc, msg)
	}
	if fake.count() != 1 || fake.rows[0].Text != "Use Postgres" || fake.rows[0].Who != "octo" {
		t.Fatalf("recorded %+v", fake.rows)
	}
	if got := s.app.Events.Recent("acme/app", 10); len(got) != 1 || got[0].Agent != "octo" || !strings.Contains(got[0].Detail, "Decision recorded: Use Postgres") {
		t.Errorf("audit: %+v", got)
	}
	// Confirming it again records nothing more.
	if code, _, msg := postDecisions(t, s.c, s.srv, "/confirm", s.url, url.Values{"comment": {"1"}}); code != http.StatusConflict || !strings.Contains(msg, "already confirmed") {
		t.Errorf("confirm again: %d %q", code, msg)
	}
	code, loc, msg = postDecisions(t, s.c, s.srv, "/dismiss", s.url, url.Values{"comment": {"2"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/knowledge?open=dec&done=dismissed" {
		t.Fatalf("dismiss: %d %q %q", code, loc, msg)
	}
	if got := fake.open(); len(got) != 0 || fake.count() != 1 {
		t.Fatalf("after dismiss: open %+v, recorded %+v", got, fake.rows)
	}
	// A dismissed comment edited later isn't listed again.
	s.comment("edited", 2, "rev", "Decision: Ship on Mondays", now.Add(time.Minute))
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("dismissed came back %+v", got)
	}
	_, body = get(t, s.c, s.url+"/r/acme/app/knowledge?open=dec&done=dismissed")
	if strings.Contains(body, "To confirm") || !strings.Contains(body, "Suggestion dismissed") {
		t.Errorf("page after dismiss:\n%s", body)
	}
}

// Confirm and Dismiss are refused to a reader and to a cross-site post,
// and the reader sees no buttons; nothing is recorded or taken.
func TestDecisionSuggestionRefusals(t *testing.T) {
	t.Parallel()
	for _, perm := range []string{"read", "write"} {
		s, fake := decSuggestSite(t, perm)
		s.comment("created", 1, "rev", "Decision: Use Postgres", time.Now())
		origin := s.url
		if perm == "write" {
			origin = "https://evil.example"
		} else {
			_, body := get(t, s.c, s.url+"/r/acme/app/knowledge?open=dec")
			if !strings.Contains(body, "Use Postgres") || strings.Contains(body, ">Confirm<") || strings.Contains(body, ">Dismiss<") {
				t.Errorf("reader's page:\n%s", body)
			}
		}
		for _, path := range []string{"/confirm", "/dismiss"} {
			if code, _, _ := postDecisions(t, s.c, s.srv, path, origin, url.Values{"comment": {"1"}}); code != http.StatusForbidden {
				t.Errorf("%s %s: %d", perm, path, code)
			}
		}
		if fake.count() != 0 || len(fake.open()) != 1 {
			t.Errorf("%s: refused posts changed things: recorded %+v, open %+v", perm, fake.rows, fake.open())
		}
	}
}

// When recording fails, the suggestion is listed again.
func TestDecisionSuggestionConfirmFailsKeepsIt(t *testing.T) {
	t.Parallel()
	fake := newSuggestFake()
	s := decisionsServer(fake)
	ctx := context.Background()
	if err := fake.SaveDecisionSuggestion(ctx, store.DecisionSuggestion{Repo: "acme/app", CommentID: 1, Issue: 7, Text: "x", Created: s.Now(), Updated: s.Now()}); err != nil {
		t.Fatal(err)
	}
	fake.err = ErrNoDatabase
	if _, err := s.ConfirmSuggestion(ctx, "acme/app", 1, "octo"); err == nil {
		t.Fatal("confirmed with the database down")
	}
	if got := fake.open(); len(got) != 1 {
		t.Fatalf("not listed again: %+v", got)
	}
	if _, err := decisionsServer(&fakeLaunchers{saved: map[string]launcher.Launcher{}}).ConfirmSuggestion(ctx, "acme/app", 1, "octo"); err != ErrDecisionsNeedDatabase {
		t.Errorf("no store: %v", err)
	}
}

// Only a "Decision:" comment whose author has write access is suggested
// (#6069): none from an account without it, none when the access can't be
// read (fail closed), and a writer's known answer is asked of GitHub once.
// Other comments ask nothing.
func TestDecisionSuggestionOnlyFromWriters(t *testing.T) {
	t.Parallel()
	s, fake := decSuggestSite(t, "read")
	now := time.Now()
	s.comment("created", 1, "rando", "Decision: Push everything", now)
	s.comment("created", 2, "octo", "Decision: Readers decide too", now)
	s.comment("created", 3, "ghost", "Decision: Nobody knows me", now)
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("suggested from accounts without write access: %+v", got)
	}
	s.comment("created", 4, "rando", "Looks good to me", now)
	if n := s.lookupsOf("rando"); n != 1 {
		t.Errorf("rando's access asked %d times, want 1 (only for the Decision: comment)", n)
	}
	s.h.mu.Lock()
	s.h.badPerm = "lead"
	s.h.mu.Unlock()
	s.comment("created", 5, "lead", "Decision: Access unknown", now)
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("suggested while the author's access couldn't be read: %+v", got)
	}
	s.comment("created", 6, "rev", "Decision: Use Postgres", now)
	s.comment("created", 7, "rev", "Decision: Ship on Fridays", now.Add(time.Second))
	if got := fake.open(); len(got) != 2 || got[0].Author != "rev" || got[1].Author != "rev" {
		t.Fatalf("a writer's suggestions: %+v", got)
	}
	if n := s.lookupsOf("rev"); n != 1 {
		t.Errorf("rev's access asked %d times, want 1 (the answer is kept)", n)
	}
}

// A deleted comment is withdrawn whatever its last body says, even when
// the edit that took "Decision:" out was never delivered (#6084).
func TestWebhookDeleteWithdrawsWhateverTheBody(t *testing.T) {
	t.Parallel()
	s, fake := decSuggestSite(t, "write")
	now := time.Now()
	s.comment("created", 1, "octo", "Decision: Use Postgres", now)
	if len(fake.open()) != 1 {
		t.Fatalf("not suggested: %+v", fake.open())
	}
	// The edit to "Never mind" was missed; the delete arrives with it.
	s.comment("deleted", 1, "octo", "Never mind", now.Add(time.Minute))
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("deleted comment still listed %+v", got)
	}
	// A delete that arrives before the create keeps a later create out.
	s.comment("deleted", 2, "octo", "Never mind", now.Add(time.Minute))
	s.comment("created", 2, "octo", "Decision: Late", now)
	if got := fake.open(); len(got) != 0 {
		t.Fatalf("created after its delete: %+v", got)
	}
}

// A row says Confirm answers the issue only when it will, and only to a
// person who sees Confirm.
func TestSuggestionRowSaysWhenConfirmAnswers(t *testing.T) {
	t.Parallel()
	sg := store.DecisionSuggestion{CommentID: 5, Issue: 7, Author: "rev", Text: "Use Postgres", URL: "https://github.com/acme/app/issues/7#issuecomment-5"}
	for _, c := range []struct {
		canWrite, answers bool
		want              bool
	}{{true, true, true}, {true, false, false}, {false, true, false}} {
		row := suggestionRow("acme/app", sg, c.canWrite, c.answers)
		got := strings.Contains(string(row.LineHTML), "Confirm answers #7")
		if got != c.want {
			t.Errorf("canWrite=%v answers=%v: line %q", c.canWrite, c.answers, row.LineHTML)
		}
		if !strings.Contains(string(row.LineHTML), "rev on #7") {
			t.Errorf("line lacks who and where: %q", row.LineHTML)
		}
	}
}

func TestSuggestionPreview(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 100)
	for _, c := range []struct{ in, want string }{
		{"Use Postgres", "Use Postgres"},
		{"First line\nsecond line", "First line…"},
		{"First line\n  \n", "First line"},
	} {
		if got := suggestionPreview(c.in); got != c.want {
			t.Errorf("preview(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	got := suggestionPreview(long)
	if !strings.HasSuffix(got, "word…") || len([]rune(got)) > suggestionPreviewLen+1 {
		t.Errorf("long preview %q (%d runes)", got, len([]rune(got)))
	}
	if got := suggestionPreview(strings.Repeat("x", 500)); len([]rune(got)) != suggestionPreviewLen+1 {
		t.Errorf("unbroken preview has %d runes", len([]rune(got)))
	}
}

// A long suggestion shows a short preview, and Confirm records all of it.
func TestLongSuggestionPreviewAndConfirm(t *testing.T) {
	t.Parallel()
	s, fake := decSuggestSite(t, "write")
	full := strings.Repeat("alpha ", 120) + "omega"
	s.comment("created", 1, "octo", "Decision: "+full, time.Now())
	_, body := get(t, s.c, s.url+"/r/acme/app/knowledge?open=dec")
	if strings.Contains(body, "omega") || !strings.Contains(body, "alpha") {
		t.Errorf("row doesn't show a short preview:\n%s", body)
	}
	code, _, msg := postDecisions(t, s.c, s.srv, "/confirm", s.url, url.Values{"comment": {"1"}})
	if code != http.StatusSeeOther {
		t.Fatalf("confirm: %d %q", code, msg)
	}
	if fake.count() != 1 || fake.rows[0].Text != strings.TrimSpace(full) {
		t.Fatalf("recorded %+v", fake.rows)
	}
}
