package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/recovery"
)

// vagueIssue is #57: no Paths line, its text names nothing, and it has a
// label that says what it is about.
const vagueIssue = `[{"number":57,"title":"SECRET TITLE","body":"Make it nicer.","author_association":"MEMBER","labels":[{"name":"agent-ready"},{"name":"billing"}]}]`

// taskFilesSite is suggestSite with vagueIssue, saved merges and asker as
// the hosted helper.
func taskFilesSite(t *testing.T, issues, perm string, asker *fakeAsker) (*httptest.Server, *Server, *http.Client, *keptBook) {
	t.Helper()
	srv, app, c, book := suggestSiteIssues(t, perm, config.IdeasAsk, issues, true)
	cfg := config.Default()
	cfg.Ideas = config.IdeasAsk
	cfg.Recovery.Helper = string(recovery.HelperHosted)
	app.Settings.Base = cfg
	app.Recovery = Recovery{Store: &fakeRecoveryStore{}, Hosted: asker, Uses: helperuse.Keeper{Store: &helperuse.Memory{}}}
	app.MergedFiles = historyMerges{merges: []pathsuggest.Merge{{Number: 9, Files: []string{"web/page.go", "web/other.go", "gone.go"}}}}
	return srv, app, c, book
}

// askedCard reads Up next until the helper was asked, then again as the
// cards are after it answered.
func askedCard(t *testing.T, srv *httptest.Server, app *Server, c *http.Client) string {
	t.Helper()
	upNext(t, c, srv)
	app.waitBackground()
	seedCards(app, computed(t, app))
	return upNext(t, c, srv)
}

func computed(t *testing.T, app *Server) liveData {
	t.Helper()
	d, unreadable := app.computeLive(context.Background(), "acme/app")
	if unreadable {
		t.Fatal("the repository can't be read")
	}
	app.waitBackground()
	return d
}

// A task whose text names nothing shows the helper's files, named as its
// suggestion, with Use these and Skip; the case holds no text of the task
// and no steering label or file that is gone; Use these keeps the files and
// decides the suggestion (#160).
func TestHelperFilesShownAndUsed(t *testing.T) {
	t.Parallel()

	asker := &fakeAsker{answer: "web/other.go\nmade/up.go\nweb/page.go"}
	srv, app, c, book := taskFilesSite(t, vagueIssue, "write", asker)
	card := askedCard(t, srv, app, c)
	if row, _, _ := strings.Cut(card, "<details"); !strings.Contains(row, "Files suggested by the test model: web/other.go, web/page.go") || !strings.Contains(card, "Use these") || !strings.Contains(card, `name="skip" value="1"`) {
		t.Fatalf("Up next lacks the helper's files:\n%s", card)
	}
	if len(asker.asked) != 1 {
		t.Fatalf("asked %d times", len(asker.asked))
	}
	q := asker.asked[0]
	if !strings.Contains(q, "Task #57") || !strings.Contains(q, "Labels: billing\n") || !strings.Contains(q, "- web/page.go, web/other.go\n") {
		t.Fatalf("the case lacks the facts:\n%s", q)
	}
	for _, no := range []string{"SECRET", "nicer", "agent-ready", "gone.go"} {
		if strings.Contains(q, no) {
			t.Errorf("the case holds %q:\n%s", no, q)
		}
	}
	if code, _ := postUseFiles(t, c, srv, srv.URL, url.Values{"task": {"#57"}, "file": {"web/page.go"}}); code != http.StatusConflict {
		t.Fatalf("other files than shown: %d", code)
	}
	if code, _ := postUseFiles(t, c, srv, srv.URL, url.Values{"task": {"#57"}, "file": {"web/other.go", "web/page.go"}}); code != http.StatusSeeOther {
		t.Fatalf("use these: %d", code)
	}
	if got := book.saved()["#57"]; got != "web/other.go, web/page.go by octo" {
		t.Fatalf("saved %q", got)
	}
	if rows, _ := app.Recovery.Uses.Store.Suggestions(context.Background(), "acme/app", helperuse.TaskFiles, helperuse.StateApplied, 9); len(rows) != 1 || rows[0].DecidedBy != "octo" {
		t.Fatalf("applied: %+v", rows)
	}
}

// The cards are read again as soon as the helper's files are saved, so open
// pages show them without waiting for the next read (#632).
func TestHelperFilesShowOnceSaved(t *testing.T) {
	t.Parallel()

	_, app, _, _ := taskFilesSite(t, vagueIssue, "write", &fakeAsker{answer: "web/page.go"})
	app.waitBackground()
	app.WaitLiveReads()
	seedCards(app, liveData{Repo: "acme/app"}) // a page is open on them
	if d := computed(t, app); len(d.SuggestedFiles(0)) != 0 {
		t.Fatalf("suggested before the helper answered: %v", d.Suggested)
	}
	app.WaitLiveReads()
	if got := cardsOf(app, "acme/app").SuggestedFiles(0); !slices.Equal(got, []string{"web/page.go"}) {
		t.Fatalf("after the answer the cards show %v", got)
	}
}

// Skip takes the suggestion away for good, on every server copy: nothing is
// kept for the task and the helper isn't asked again.
func TestHelperFilesSkipped(t *testing.T) {
	t.Parallel()

	asker := &fakeAsker{answer: "web/page.go"}
	srv, app, c, book := taskFilesSite(t, vagueIssue, "write", asker)
	askedCard(t, srv, app, c)
	skip := url.Values{"task": {"#57"}, "skip": {"1"}}
	if code, _ := postUseFiles(t, c, srv, srv.URL, skip); code != http.StatusSeeOther {
		t.Fatalf("skip: %d", code)
	}
	if code, _ := postUseFiles(t, c, srv, srv.URL, skip); code != http.StatusConflict {
		t.Fatalf("skip twice: %d", code)
	}
	app.recoveryMem = nil // another copy: nothing in memory, the same database
	d := computed(t, app)
	if d.Suggested != nil || len(asker.asked) != 1 || len(book.saved()) != 0 {
		t.Fatalf("after Skip: %v, asked %d times, kept %v", d.Suggested, len(asker.asked), book.saved())
	}
}

// Only someone with write access may skip or use the helper's files.
func TestHelperFilesNeedWriteAccess(t *testing.T) {
	t.Parallel()

	srv, app, c, book := taskFilesSite(t, vagueIssue, "read", &fakeAsker{answer: "web/page.go"})
	card := askedCard(t, srv, app, c)
	if strings.Contains(card, "Use these") || strings.Contains(card, `name="skip"`) {
		t.Fatalf("a reader sees the buttons:\n%s", card)
	}
	for _, f := range []url.Values{{"task": {"#57"}, "skip": {"1"}}, {"task": {"#57"}, "file": {"web/page.go"}}} {
		if code, _ := postUseFiles(t, c, srv, srv.URL, f); code != http.StatusForbidden {
			t.Fatalf("%v: %d", f, code)
		}
	}
	if w, _ := app.waitingTaskFiles(context.Background(), "acme/app"); len(w["#57"]) != 1 || len(book.saved()) != 0 {
		t.Fatalf("changed by a reader: %v %v", w, book.saved())
	}
}

// failingUses is a store of suggestions that can't be read.
type failingUses struct{ helperuse.Memory }

func (*failingUses) Suggestions(context.Context, string, helperuse.Use, helperuse.State, int) ([]helperuse.Suggestion, error) {
	return nil, errors.New("db down")
}

// Nothing is asked when it would be a guess, when a person turned the use
// off, or when what was suggested before can't be read; a task whose text
// names a file keeps Mergepace's own suggestion.
func TestHelperFilesNotAsked(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*Server){
		"no saved merges": func(app *Server) { app.MergedFiles = nil },
		"switched off":    func(app *Server) { app.Settings.Base.HelperUses.TaskFiles = "off" },
		"rules only":      func(app *Server) { app.Settings.Base.Recovery.Helper = string(recovery.HelperRules) },
		"store down":      func(app *Server) { app.Recovery.Uses.Store = &failingUses{} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asker := &fakeAsker{answer: "web/page.go"}
			_, app, _, _ := taskFilesSite(t, vagueIssue, "write", asker)
			change(app)
			if d := computed(t, app); d.Suggested != nil || len(asker.asked) != 0 {
				t.Fatalf("suggested %v, asked %d times", d.Suggested, len(asker.asked))
			}
		})
	}
	t.Run("only a steering label", func(t *testing.T) {
		t.Parallel()
		asker := &fakeAsker{answer: "web/page.go"}
		_, app, _, _ := taskFilesSite(t, strings.Replace(vagueIssue, `,{"name":"billing"}`, "", 1), "write", asker)
		if d := computed(t, app); d.Suggested != nil || len(asker.asked) != 0 {
			t.Fatalf("suggested %v, asked %d times", d.Suggested, len(asker.asked))
		}
	})
	t.Run("the text names a file", func(t *testing.T) {
		t.Parallel()
		asker := &fakeAsker{answer: "web/other.go"}
		_, app, _, _ := taskFilesSite(t, strings.Replace(vagueIssue, "Make it nicer.", "Change web/page.go.", 1), "write", asker)
		d := computed(t, app)
		if len(asker.asked) != 0 || len(d.Suggested) != 1 || !slices.Contains(d.Suggested[0], "web/page.go") || d.SuggestedFilesBy(0) != "" || d.skipFilesAction(0) != nil {
			t.Fatalf("suggested %v by %v, asked %d times", d.Suggested, d.SuggestedBy, len(asker.asked))
		}
	})
}

// One read of the cards asks about a few tasks only; the next asks on.
func TestHelperFilesAskedAFewAtATime(t *testing.T) {
	t.Parallel()

	one := strings.Trim(vagueIssue, "[]")
	issues := "[" + one + "," + strings.Replace(one, "57", "58", 1) + "," + strings.Replace(one, "57", "59", 1) + "]"
	asker := &fakeAsker{answer: "web/page.go"}
	_, app, _, _ := taskFilesSite(t, issues, "write", asker)
	computed(t, app)
	if len(asker.asked) != taskFilesAsks {
		t.Fatalf("the first read asked %d times, want %d", len(asker.asked), taskFilesAsks)
	}
	computed(t, app)
	if len(asker.asked) != 3 {
		t.Fatalf("the second read left it at %d asks, want 3", len(asker.asked))
	}
}
