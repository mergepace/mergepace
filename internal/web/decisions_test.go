package web

import (
	"context"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// decisionsFake keeps decisions in memory as store.DB does; err makes
// every call fail with it.
type decisionsFake struct {
	*fakeLaunchers
	mu   sync.Mutex
	rows []decisions.Decision
	err  error
}

func (f *decisionsFake) SaveDecision(_ context.Context, d decisions.Decision) (decisions.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return decisions.Decision{}, f.err
	}
	d.ID = int64(len(f.rows) + 1)
	f.rows = append(f.rows, d)
	return d, nil
}

func (f *decisionsFake) StrikeDecision(_ context.Context, repo string, id int64, who string, when time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	for i, d := range f.rows {
		if d.ID == id && d.Repo == repo && d.Struck == nil {
			f.rows[i] = d.Strike(who, when)
			return true, nil
		}
	}
	return false, nil
}

func (f *decisionsFake) Decisions(_ context.Context, repo string, limit int) ([]decisions.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []decisions.Decision
	for i := len(f.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if f.rows[i].Repo == repo {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func decisionsServer(store LauncherStore) *Server {
	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	s := &Server{Now: func() time.Time { return now }}
	s.Launch.Store = store
	return s
}

func TestRecordDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	s := decisionsServer(fake)
	d, err := s.RecordDecision(ctx, "acme/app", 12, "  Use Postgres  ", "alex")
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != 1 || d.Text != "Use Postgres" || d.Issue != 12 || d.Who != "alex" || !d.When.Equal(s.Now()) {
		t.Errorf("recorded %+v", d)
	}
	// Text the rules refuse never reaches the store.
	for _, text := range []string{" ", strings.Repeat("a", decisions.MaxText+1)} {
		if _, err := s.RecordDecision(ctx, "acme/app", 0, text, "alex"); !errors.Is(err, decisions.ErrEmpty) && !errors.Is(err, decisions.ErrTooLong) {
			t.Errorf("text of %d characters: err = %v", len(text), err)
		}
	}
	_, err = s.RecordDecision(ctx, "acme/app", 0, "Deploy with ghp_"+strings.Repeat("a1", 18), "alex")
	if !errors.Is(err, decisions.ErrSecret) || decisionCode(err) != http.StatusUnprocessableEntity || decisionProblem(err) != agentrules.SecretRefusal {
		t.Errorf("a decision with a key: %v, code %d, says %q", err, decisionCode(err), decisionProblem(err))
	}
	if err := s.StrikeDecision(ctx, "acme/app", d.ID, "octo"); err != nil {
		t.Fatal(err)
	}
	if err := s.StrikeDecision(ctx, "acme/app", d.ID, "octo"); !errors.Is(err, ErrDecisionNotFound) {
		t.Errorf("strike again: err = %v, want ErrDecisionNotFound", err)
	}
	list, err := s.RepoDecisions(ctx, "acme/app", 10)
	if err != nil || len(list) != 1 || list[0].Label() != "no longer true since 2026-11-28" {
		t.Errorf("list = %+v, %v", list, err)
	}
}

// Without a database, recording, striking and listing are refused with
// the plain message that says decisions need one; a store with no
// decisions part refuses the same way.
func TestDecisionsNeedADatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, store := range map[string]LauncherStore{
		"database not reached": &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, err: ErrNoDatabase},
		"no decisions store":   &fakeLaunchers{saved: map[string]launcher.Launcher{}},
	} {
		s := decisionsServer(store)
		if _, err := s.RecordDecision(ctx, "acme/app", 0, "x", "alex"); !errors.Is(err, ErrDecisionsNeedDatabase) {
			t.Errorf("%s: record err = %v", name, err)
		}
		if err := s.StrikeDecision(ctx, "acme/app", 1, "alex"); !errors.Is(err, ErrDecisionsNeedDatabase) {
			t.Errorf("%s: strike err = %v", name, err)
		}
		if _, err := s.RepoDecisions(ctx, "acme/app", 10); !errors.Is(err, ErrDecisionsNeedDatabase) {
			t.Errorf("%s: list err = %v", name, err)
		}
	}
	if !strings.Contains(ErrDecisionsNeedDatabase.Error(), "DATABASE_URL") {
		t.Errorf("the message doesn't say what to do: %q", ErrDecisionsNeedDatabase)
	}
	// Another failure is kept as it is.
	other := errors.New("disk full")
	s := decisionsServer(&decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, err: other})
	if _, err := s.RecordDecision(ctx, "acme/app", 0, "x", "alex"); !errors.Is(err, other) {
		t.Errorf("other failure: err = %v", err)
	}
}

// decisionsSite is a signed-in site (as octo, with permission perm) whose
// decisions are kept in a fake store.
func decisionsSite(t *testing.T, perm string) (*httptest.Server, *Server, *http.Client, *decisionsFake) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	fake := &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	app.Launch.Store = fake
	return srv, app, c, fake
}

// postDecisions posts form to path under /r/acme/app/decisions from origin.
func postDecisions(t *testing.T, c *http.Client, srv *httptest.Server, path, origin string, form url.Values) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/decisions"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), html.UnescapeString(string(b))
}

func (f *decisionsFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows)
}

func TestDecisionsPageRecordAndStrike(t *testing.T) {
	t.Parallel()
	srv, app, c, fake := decisionsSite(t, "write")
	_, body := get(t, c, srv.URL+"/r/acme/app/knowledge?open=dec")
	if !strings.Contains(body, "What was decided?") || !strings.Contains(body, "None recorded yet.") {
		t.Fatalf("empty page for a writer:\n%s", body)
	}
	code, loc, msg := postDecisions(t, c, srv, "", srv.URL, url.Values{"text": {"  Use Postgres  "}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/knowledge?open=dec&done=recorded" {
		t.Fatalf("record: %d %q %q", code, loc, msg)
	}
	if fake.count() != 1 || fake.rows[0].Text != "Use Postgres" || fake.rows[0].Who != "octo" {
		t.Fatalf("saved %+v", fake.rows)
	}
	_, body = get(t, c, srv.URL+loc)
	if !strings.Contains(body, "Use Postgres") || !strings.Contains(body, "octo") || !strings.Contains(body, "No longer true") || !strings.Contains(body, "Decision recorded.") {
		t.Fatalf("list after record:\n%s", body)
	}
	if got := app.Events.Recent("acme/app", 10); len(got) != 1 || got[0].Kind != events.SettingChanged || got[0].Agent != "octo" || !strings.Contains(got[0].Detail, "Decision recorded: Use Postgres") {
		t.Errorf("audit events: %+v", got)
	}
	code, loc, msg = postDecisions(t, c, srv, "/strike", srv.URL, url.Values{"id": {"1"}})
	if code != http.StatusSeeOther || loc != "/r/acme/app/knowledge?open=dec&done=struck" {
		t.Fatalf("strike: %d %q %q", code, loc, msg)
	}
	_, body = get(t, c, srv.URL+"/r/acme/app/knowledge?open=dec")
	if !strings.Contains(body, "no longer true since 2026-") && !strings.Contains(body, "no longer true since ") || strings.Contains(body, ">No longer true<") {
		t.Fatalf("struck decision should be marked replaced, with no Strike:\n%s", body)
	}
	if got := app.Events.Recent("acme/app", 10); len(got) != 2 || !strings.Contains(got[0].Detail+got[1].Detail, "Decision struck") {
		t.Errorf("strike not audited: %+v", got)
	}
	// Striking it again says so, and records nothing more.
	if code, _, msg = postDecisions(t, c, srv, "/strike", srv.URL, url.Values{"id": {"1"}}); code != http.StatusConflict || !strings.Contains(msg, "already replaced") {
		t.Errorf("strike again: %d %q", code, msg)
	}
}

func TestDecisionsPageRefusals(t *testing.T) {
	t.Parallel()
	srv, app, c, fake := decisionsSite(t, "write")
	fake.rows = []decisions.Decision{{ID: 1, Repo: "acme/app", Text: "Keep it", Who: "alex", When: time.Now()}}
	for _, tc := range []struct {
		name, path, origin string
		form               url.Values
		code               int
		says               string
	}{
		{"cross-site record", "", "https://evil.example", url.Values{"text": {"x"}}, http.StatusForbidden, ""},
		{"cross-site strike", "/strike", "https://evil.example", url.Values{"id": {"1"}}, http.StatusForbidden, ""},
		{"empty text", "", srv.URL, url.Values{"text": {"  "}}, http.StatusUnprocessableEntity, "rite what was decided"},
		{"too long", "", srv.URL, url.Values{"text": {strings.Repeat("a", decisions.MaxText+1)}}, http.StatusUnprocessableEntity, "at most 1000 characters"},
		{"issue not waiting", "", srv.URL, url.Values{"text": {"x"}, "issue": {"77"}}, http.StatusUnprocessableEntity, "isn't waiting for an answer"},
		{"no decision to strike", "/strike", srv.URL, url.Values{"id": {"abc"}}, http.StatusBadRequest, "didn't know which"},
	} {
		code, _, msg := postDecisions(t, c, srv, tc.path, tc.origin, tc.form)
		if code != tc.code || !strings.Contains(msg, tc.says) {
			t.Errorf("%s: %d %q, want %d %q", tc.name, code, msg, tc.code, tc.says)
		}
	}
	// A key, not a person.
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/decisions", strings.NewReader("text=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	req.Header.Set("Authorization", "Bearer tok")
	if resp, err := c.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a key: %v %v", resp, err)
	}
	// Without sign-in at all.
	plain := noFollowT(t)
	if code, _, _ := postDecisions(t, plain, srv, "", srv.URL, url.Values{"text": {"x"}}); code == http.StatusSeeOther || code == http.StatusOK {
		t.Errorf("signed out: %d", code)
	}
	// No database: the page says so, nothing is recorded.
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	if code, _, msg := postDecisions(t, c, srv, "", srv.URL, url.Values{"text": {"x"}}); code != http.StatusServiceUnavailable || !strings.Contains(msg, "DATABASE_URL") {
		t.Errorf("no database: %d %q", code, msg)
	}
	if fake.count() != 1 || fake.rows[0].Struck != nil {
		t.Errorf("refused posts changed the list: %+v", fake.rows)
	}
	if got := app.Events.Recent("acme/app", 10); len(got) != 0 {
		t.Errorf("refused posts were audited: %+v", got)
	}
}

// Read access shows the list as text, with who can record: no form and no
// Strike button (never a greyed-out one).
func TestDecisionsPageReadOnly(t *testing.T) {
	t.Parallel()
	srv, _, c, fake := decisionsSite(t, "read")
	fake.rows = []decisions.Decision{
		{ID: 1, Repo: "acme/app", Text: "Keep it", Who: "alex", When: time.Now()},
		{ID: 2, Repo: "acme/app", Text: "Old way", Who: "alex", When: time.Now().Add(-time.Hour), Struck: &decisions.Strike{Who: "alex", When: time.Now()}},
	}
	_, body := get(t, c, srv.URL+"/r/acme/app/knowledge?open=dec")
	for _, want := range []string{"Keep it", "Old way", "no longer true since ", "Only people with write access to acme/app"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q:\n%s", want, body)
		}
	}
	for _, not := range []string{"What was decided?", ">No longer true<", "<textarea", "disabled"} {
		if strings.Contains(body, not) {
			t.Errorf("a reader sees %q", not)
		}
	}
	if code, _, _ := postDecisions(t, c, srv, "", srv.URL, url.Values{"text": {"x"}}); code != http.StatusForbidden {
		t.Errorf("a reader recording: %d", code)
	}
	if code, _, _ := postDecisions(t, c, srv, "/strike", srv.URL, url.Values{"id": {"1"}}); code != http.StatusForbidden {
		t.Errorf("a reader striking: %d", code)
	}
	if fake.count() != 2 || fake.rows[0].Struck != nil {
		t.Errorf("a reader changed the list: %+v", fake.rows)
	}
}

func TestShownDecisionDropsMarksOnlyOnThePage(t *testing.T) {
	t.Parallel()
	saved := "Keep `both`, re-run only when it is on (my recommendation);"
	if got, want := shownDecision(saved), "Keep both, re-run only when it is on"; got != want {
		t.Errorf("shownDecision = %q, want %q", got, want)
	}
	row := decisionRow(decisionsPath("o/r")+"/strike", decisions.Decision{ID: 1, Text: saved, Who: "w"}, false, nil)
	if row.Title != "Keep both, re-run only when it is on" {
		t.Errorf("row title = %q", row.Title)
	}
	if saved != "Keep `both`, re-run only when it is on (my recommendation);" {
		t.Error("saved text changed")
	}
}

// #1752: a move is a line of its own in the history, leading back to the
// Decisions panel; a workspace's decision moved from a repository doesn't
// show that repository's issue number.
func TestDecisionMovedHistoryAndRow(t *testing.T) {
	t.Parallel()
	got := changesOf(decisionMovedName + ": Use Postgres (to everyone in Acme)")
	if len(got) != 1 || got[0].What != decisionMovedName || got[0].Change != "Use Postgres (to everyone in Acme)" {
		t.Fatalf("history line: %+v", got)
	}
	if unsavedMoves[decisionMovedName] != "/knowledge?open=dec" {
		t.Fatalf("leads to %q", unsavedMoves[decisionMovedName])
	}
	d := decisions.Decision{ID: 1, Issue: 4, Text: "Use Postgres", Who: "w"}
	if row := decisionRow("/strike", d, false, nil); !strings.Contains(string(row.LineHTML), "answers #4") {
		t.Errorf("a repository's: %q", row.LineHTML)
	}
	d.Workspace = "0192f0a0-0000-7000-8000-0000000000b1"
	if row := decisionRow("/strike", d, false, nil); strings.Contains(string(row.LineHTML), "#4") {
		t.Errorf("a workspace's: %q", row.LineHTML)
	}
}
