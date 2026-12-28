package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
)

// "Looks fixed: close?" (#332, part 2 of #329): where flaky.issues is off,
// Mergepace writes nothing to the repository by itself, so a test that
// route.FlakyFixed calls fixed (the same decision as when Mergepace closes
// the issue itself) is a Today › Needs you item with one button, Close it.
// The button is a write a person asked for: write access, asked fresh, and
// the decision made again from saved facts when it is pressed. The page
// reads only saved facts (the quarantine list in the database, the saved
// settings): never the code host.

const (
	// flakyCloseWait bounds the one database read the item makes on a page.
	flakyCloseWait = 2 * time.Second
	// flakyCloseMax is the most such items Today lists; the rest show once
	// these are closed.
	flakyCloseMax = 5
	// flakyClosePath is the button's route, under the repository's.
	flakyClosePath = "/flaky/close"
)

// flakyQuietReader is the optional part of the quarantine store that reads
// what is saved about each listed test's runs on the default branch
// (*store.DB, through the persister), without writing.
type flakyQuietReader interface {
	QuietTests(ctx context.Context, repo string) ([]route.FlakyQuiet, error)
}

// flakyCloseItem is one test that looks fixed: its name, its issue's number
// and what its runs say, in words.
type flakyCloseItem struct {
	Test  string
	Issue int
	Facts string
}

// flakyWriters is the code host's writer for flaky issues as the two parts
// closing needs; ok is false when this server's code host has none.
func (s *Server) flakyWriters() (route.FlakyIssues, route.FlakyCloser, bool) {
	w, ok := s.StatusIssues.(route.FlakyIssues)
	c, canClose := s.StatusIssues.(route.FlakyCloser)
	return w, c, ok && canClose
}

// flakyQuietNow is repo's quarantined tests with their saved runs; ok is
// false when this server keeps none.
func (s *Server) flakyQuietNow(ctx context.Context, repo string) ([]route.FlakyQuiet, bool, error) {
	if s.Router == nil || s.Router.Quarantine == nil {
		return nil, false, nil
	}
	rd, ok := s.Router.Quarantine.(flakyQuietReader)
	if !ok {
		return nil, false, nil
	}
	list, err := rd.QuietTests(ctx, repo)
	return list, true, err
}

// flakyCloseOn says whether the item and its button exist for repo here:
// the code host can close issues, and the saved settings have GitHub issues
// as a task source. With flaky.issues on, as last read, Mergepace closes
// the issue itself, so no item.
func (s *Server) flakyCloseOn(ctx context.Context, repo string, forPage bool) bool {
	if _, _, ok := s.flakyWriters(); !ok {
		return false
	}
	if forPage {
		if a, kept := s.statusIssue.getAlerts(repo); kept && a.FlakyIssues {
			return false
		}
	}
	cfg, err := s.repoConfigSaved(ctx, repo)
	return err == nil && cfg.SourceOn(config.SourceGitHub) && !(forPage && cfg.Flaky.Saved)
}

// flakyCloseNeedFor is repo's items for a viewer who may press the button,
// from saved facts only; nil when none.
func (s *Server) flakyCloseNeedFor(ctx context.Context, r *http.Request, repo string) []flakyCloseItem {
	if !s.flakyCloseOn(ctx, repo, true) {
		return nil
	}
	if _, may := s.writeShown(ctx, r, repo); !may {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, pageWait(flakyCloseWait))
	defer cancel()
	list, ok, err := s.flakyQuietNow(c, repo)
	if err != nil || !ok {
		return nil
	}
	now := s.Now()
	var out []flakyCloseItem
	for _, q := range list {
		if fixed, _ := route.FlakyFixed(q, nil, now); !fixed {
			continue
		}
		out = append(out, flakyCloseItem{Test: q.Test, Issue: q.Issue,
			Facts: fmt.Sprintf("Its CI job passed %d times on main with no failure, and it hasn't failed there for %d days.", q.Runs, int(now.Sub(q.Since)/(24*time.Hour)))})
		if len(out) == flakyCloseMax {
			break
		}
	}
	return out
}

// flakyCloseRow is the Needs-you row of one item.
func (d liveData) flakyCloseRow(it flakyCloseItem) uiRow {
	return uiRow{
		Title:   "Close a flaky test's issue: " + route.SafeFlakyName(it.Test),
		Line:    "Looks fixed: close?",
		Pill:    &uiPill{Text: "Needs you", Tone: toneWarn},
		Details: []string{it.Facts, fmt.Sprintf("Closing writes a comment on issue #%d saying why. If the test is flaky again, Mergepace opens the issue again.", it.Issue)},
		Action:  d.needPost("Close it", flakyClosePath, "test", it.Test),
	}
}

// flakyClosedCards is the change closing test makes to the cards: its item
// is gone.
func flakyClosedCards(test string) func(*liveData) {
	return func(d *liveData) {
		before := len(d.FlakyClose)
		d.FlakyClose = slices.DeleteFunc(slices.Clone(d.FlakyClose), func(it flakyCloseItem) bool { return it.Test == test })
		d.Waiting = max(d.Waiting-(before-len(d.FlakyClose)), 0)
	}
}

// flakyClosePress is POST /r/{owner}/{name}/flaky/close, "Close it" on a
// "Looks fixed: close?" item (form field test). Only a person on the pages
// with write access, asked fresh from GitHub, may press it: no access key or
// agent can. The decision is made again here from saved facts
// (route.FlakyFixed), so an old page can't close an issue whose test failed
// since. It writes the same comment as Mergepace's own close and closes the
// issue (closeFlakyIssue).
func (s *Server) flakyClosePress(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Only a person on Mergepace's pages can close a flaky test's issue: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press Close it.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	if _, ok := s.personWith(w, r, repo, personAct{doing: "Closing a flaky test's issue", do: "close a flaky test's issue"}); !ok {
		return
	}
	test := strings.TrimSpace(r.PostFormValue("test"))
	writer, closer, can := s.flakyWriters()
	if !can || !s.flakyCloseOn(r.Context(), repo, false) {
		s.liveFail(w, r, repo, "This server can't close issues on the code host for "+repo+", so close the issue there yourself.", http.StatusServiceUnavailable)
		return
	}
	c, cancel := context.WithTimeout(r.Context(), flakyCloseWait*3)
	list, ok, err := s.flakyQuietNow(c, repo)
	cancel()
	if err != nil || !ok {
		s.liveFail(w, r, repo, "Couldn't read the saved test runs just now. Try again in a minute.", http.StatusServiceUnavailable)
		return
	}
	i := slices.IndexFunc(list, func(q route.FlakyQuiet) bool { return test != "" && q.Test == test })
	var why string
	if i >= 0 {
		var fixed bool
		fixed, why = route.FlakyFixed(list[i], nil, s.Now())
		if !fixed {
			i = -1
		}
	}
	if i < 0 {
		s.liveFail(w, r, repo, "That test no longer looks fixed, or its issue is already closed. Nothing was changed.", http.StatusConflict)
		return
	}
	defer s.statusIssue.lock(repo)()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.closeFlakyIssue(ctx, repo, writer, closer, list[i], why); err != nil {
		if route.WriteRefusal(err) != nil {
			s.liveFail(w, r, repo, "Mergepace may not change issues here (it needs Issues: write). Close issue #"+fmt.Sprint(list[i].Issue)+" on the code host yourself.", http.StatusForbidden)
			return
		}
		s.Log.Warn("flaky tests: couldn't close the issue for a person", "repo", repo, "issue", list[i].Issue, "err", err)
		s.liveFail(w, r, repo, "Couldn't reach the code host just now. Try again in a minute.", http.StatusBadGateway)
		return
	}
	if s.liveApply(w, r, repo, flakyClosedCards(test)) {
		return
	}
	http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
}
