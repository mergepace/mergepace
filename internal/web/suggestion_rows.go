package web

import (
	"context"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// DoneRows and TodoRows are the Report's two suggestion lists as the shared
// rows: the title, what it is based on, and for a to-do its one action (or,
// with no page to act on yet, the plain "not available" line).
func (g suggestionGroups) DoneRows() []uiRow { return suggestionRows(g.Done) }
func (g suggestionGroups) TodoRows() []uiRow { return suggestionRows(g.Todo) }

func suggestionRows(list []suggestionView) []uiRow {
	rows := make([]uiRow, 0, len(list))
	for _, v := range list {
		r := uiRow{Title: v.Title, Line: v.Evidence}
		switch {
		case v.Post != "":
			// A plain post: the answer redirects to the pull request.
			r.Action = &uiAction{Label: v.Label, Post: v.Post, Plain: true}
		case v.Href != "":
			r.Action = &uiAction{Label: v.Label, Href: v.Href}
		case v.Unavailable:
			r.Line += " " + replay.NotAvailable
		}
		rows = append(rows, r)
	}
	return rows
}

// "Make this a rule?" on Today (docs/design/knowledge/README.md, "What is
// used"; #1550): when reviews asked for changes on files of one kind in one
// folder in 3 or more pull requests in 14 days (the Report's rule,
// stats.TopRepeatedFinding), Today offers it under its suggestions, to
// people who may add a rule. Make a rule opens the add panel with the files
// filled in and the pull requests linked; Not now hides those files for 14
// days, saved, so a restart keeps it.

// makeRuleNotNowPath is Not now's route, under the repository's.
const makeRuleNotNowPath = "/findings/not-now"

// makeRuleOffer is the files Today offers to make a rule for.
type makeRuleOffer struct {
	knowledge.FromReviews
	// Reviews is in how many pull requests reviews asked for it.
	Reviews int
	// CanHide: Not now can be saved here (a database).
	CanHide bool
}

// findingsNotNowStore saves Not now (store.DB).
type findingsNotNowStore interface {
	HideFindingNotNow(ctx context.Context, repo, pattern string, now time.Time) error
	FindingsNotNow(ctx context.Context, repo string, now time.Time) (map[string]bool, error)
}

// makeRuleFor is repo's offer for the viewer on r, from saved findings
// only (no read of the code host); nil when none qualifies, when the viewer
// may not add a rule, or when what was hidden can't be read (a row someone
// hid never shows again by a failed read).
func makeRuleFor(ctx context.Context, s *Server, r *http.Request, repo string) *makeRuleOffer {
	rows := s.repeatedFindings(ctx, repo, time.Time{})
	if len(rows) == 0 {
		return nil
	}
	hidden := map[string]bool{}
	st, canHide := s.Launch.Store.(findingsNotNowStore)
	if canHide {
		h, err := st.FindingsNotNow(ctx, repo, s.Now())
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("couldn't read the findings hidden with Not now", "repo", repo, "err", err)
			}
			return nil
		}
		hidden = h
	}
	list := make([]stats.RepeatedFinding, 0, len(rows))
	for _, f := range rows {
		list = append(list, stats.RepeatedFinding{Pattern: f.Pattern, Reviews: f.Reviews, PRs: f.PRs})
	}
	top, _, ok := stats.TopRepeatedFinding(list, func(p string) bool { return hidden[p] })
	if !ok {
		return nil
	}
	if may, err := s.editAccess(ctx, r, repo, false); err != nil || !may {
		return nil
	}
	return &makeRuleOffer{FromReviews: knowledge.FromReviews{Files: top.Pattern, Pulls: top.PRs}, Reviews: top.Reviews, CanHide: canHide}
}

// makeRuleRow is the offer as Today's suggestion row; ok is false with
// none.
func (d liveData) makeRuleRow() (uiRow, bool) {
	o := d.MakeRule
	if o == nil {
		return uiRow{}, false
	}
	r := uiRow{ID: "make-rule", Title: "Make this a rule?",
		Line:   "Reviewers asked for changes on " + o.Files + " in " + plural(o.Reviews, "pull request", "pull requests") + ".",
		Pill:   &uiPill{Text: "House rules"},
		Action: needLink("Make a rule", houseRuleFrom(d.Repo, o.FromReviews)),
		NoRush: true}
	if o.CanHide {
		r.Also = append(r.Also, d.needPost("Not now", makeRuleNotNowPath, knowledge.FilesField, o.Files))
	}
	return r, true
}

// houseRuleFrom is the address of repo's "Add a house rule" opened from
// repeated findings f: Today's Make a rule and the Report's suggestion
// lead to the same panel.
func houseRuleFrom(repo string, f knowledge.FromReviews) string {
	return knowledgeAt(repo, "addrule") + "&" + knowledge.ReviewsQuery(f).Encode()
}

// makeRuleRoutes registers Not now.
func makeRuleRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}"+makeRuleNotNowPath, s.ui(makeRuleNotNow(s)))
}

// makeRuleNotNow is POST /r/{owner}/{name}/findings/not-now, Not now on
// "Make this a rule?" (form field files): Today doesn't offer those files
// again for 14 days. Only a person on the pages who may add a rule may
// press it: no access key or agent.
func makeRuleNotNow(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person on Mergepace's pages can press Not now: access keys and the connector can't. Open the repository's Today page.", http.StatusForbidden)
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
		if ok, err := s.editAccess(r.Context(), r, repo, true); err != nil || !ok {
			s.liveFail(w, r, repo, "Only people who may change this repository's house rules can hide this. Nothing changed: ask an admin.", http.StatusForbidden)
			return
		}
		from, ok := knowledge.ReviewsOf(r.PostForm)
		st, can := s.Launch.Store.(findingsNotNowStore)
		switch {
		case !ok:
			s.liveFail(w, r, repo, "That suggestion isn't shown any more. Nothing changed: reload the page to see it as it is.", http.StatusUnprocessableEntity)
			return
		case !can:
			s.liveFail(w, r, repo, "This server keeps no database, so Not now can't be saved. Nothing changed.", http.StatusServiceUnavailable)
			return
		}
		if err := st.HideFindingNotNow(r.Context(), repo, from.Files, s.Now()); err != nil {
			s.Log.Warn("couldn't save Not now for repeated findings", "repo", repo, "err", err)
			s.liveFail(w, r, repo, "Couldn't save Not now just now. Nothing changed: try again in a minute.", http.StatusServiceUnavailable)
			return
		}
		if s.liveApply(w, r, repo, func(d *liveData) {
			if d.MakeRule != nil && d.MakeRule.Files == from.Files {
				d.MakeRule = nil
			}
		}) {
			return
		}
		http.Redirect(w, r, "/r/"+repo, http.StatusSeeOther)
	}
}
