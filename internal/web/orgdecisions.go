package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/decisions"
)

// The organization's Decisions page (#859; docs/design/launch/README.md,
// "A ready-made team" part 3, Decisions, and its Screens: "Decisions also
// under the organization"): /w/{slug}/decisions, linked from the
// organization's Rules tab as the repository's page is from Rules › More.
// It lists, newest first, the decisions of the organization's repositories
// the viewer can read (the repositories the organization's page already
// shows them, orgPageRepos), and nothing of any other repository: a
// private repository's decisions show only to people who can read it, never
// on a page about a repository they can't. It only lists: recording and
// striking stay on each repository's Decisions page, where the person's
// write access to that repository is checked. Texts are outside text:
// shown as text, never as instructions.

// orgTabDecisions is the organization's Decisions page, under its Rules.
const orgTabDecisions = "decisions"

// orgDecisionsShown is the most decisions the page lists (the newest).
const orgDecisionsShown = 200

// orgDecisionsRepos bounds the repositories one visit reads decisions of.
const orgDecisionsRepos = orgReposMax

// orgDecisionsUnread is what the page says when the list can't be read.
const orgDecisionsUnread = "Mergepace couldn't read the decisions just now. Reload the page in a minute."

// orgDecisionStore is the part of the launcher store that lists the
// decisions of several repositories in one read (store.DB.DecisionsIn).
type orgDecisionStore interface {
	DecisionsIn(ctx context.Context, repos []string, limit int) ([]decisions.Decision, error)
}

// orgDecisionsView is the organization's Decisions page's data.
type orgDecisionsView struct {
	Rows []uiRow
	// More: only the newest orgDecisionsShown are listed. CutAt, when
	// set: only the first CutAt repositories were read.
	More  bool
	CutAt int
	Empty *uiEmpty
	// Problem is why the list can't be shown, when it can't.
	Problem string
}

// orgDecisionsRoutes adds the page.
func (s *Server) orgDecisionsRoutes(mux *http.ServeMux) {
	mux.Handle("GET /w/{owner}/"+orgTabDecisions, s.orgUI(s.ownerPage(orgTabDecisions)))
}

// OrgDecisions lists up to limit of the decisions of repos together,
// newest first, struck ones included, and only theirs: a row of any other
// repository the store answers is left out (fail closed).
func (s *Server) OrgDecisions(ctx context.Context, repos []string, limit int) ([]decisions.Decision, error) {
	ds, ok := s.Launch.Store.(orgDecisionStore)
	if !ok {
		return nil, ErrDecisionsNeedDatabase
	}
	list, err := ds.DecisionsIn(ctx, repos, limit)
	if err != nil {
		return nil, noDatabase(err)
	}
	asked := make(map[string]bool, len(repos))
	for _, r := range repos {
		asked[strings.ToLower(r)] = true
	}
	out := list[:0:0]
	for _, d := range list {
		if asked[strings.ToLower(d.Repo)] {
			out = append(out, d)
		}
	}
	return out, nil
}

// orgDecisions is the page's list for repos, the organization's
// repositories the person can read.
func (s *Server) orgDecisions(ctx context.Context, repos []string) *orgDecisionsView {
	v := &orgDecisionsView{}
	if len(repos) > orgDecisionsRepos {
		repos, v.CutAt = repos[:orgDecisionsRepos], orgDecisionsRepos
	}
	// The repositories as the person's list spells them, for the links.
	spelled := make(map[string]string, len(repos))
	for _, r := range repos {
		spelled[strings.ToLower(r)] = r
	}
	list, err := s.OrgDecisions(ctx, repos, orgDecisionsShown)
	switch {
	case errors.Is(err, ErrDecisionsNeedDatabase):
		v.Problem = err.Error()
	case err != nil:
		s.Log.Warn("organization's decisions: couldn't read them", "err", err)
		v.Problem = orgDecisionsUnread
	case len(list) == 0:
		v.Empty = &uiEmpty{Text: "No decisions recorded yet in the repositories you can see here. Record one on a repository's Knowledge page, under Decisions."}
	default:
		v.More = len(list) >= orgDecisionsShown
		for _, d := range list {
			repo := spelled[strings.ToLower(d.Repo)]
			if repo == "" {
				continue
			}
			v.Rows = append(v.Rows, orgDecisionRow(repo, d))
		}
	}
	return v
}

// orgDecisionRow is one decision as a row: its text, leading to it on its
// repository's Decisions page, its repository, who and when, the issue it
// answers, and "no longer true since <date>" once struck.
func orgDecisionRow(repo string, d decisions.Decision) uiRow {
	id := strconv.FormatInt(d.ID, 10)
	line := cells(cellText(repo+" · "+d.Who+" · "), when(d.When))
	if d.Issue > 0 {
		line += cellText(fmt.Sprintf(" · answers #%d", d.Issue))
	}
	row := uiRow{Title: d.Text, Href: decisionsAt(repo) + "#decision-" + id, LineHTML: template.HTML(line), ID: "org-decision-" + id}
	if d.Struck != nil {
		row.Pill = &uiPill{Text: d.Label()}
	}
	return row
}

// orgDecisionsAnswer is the answer card's sentence on the Decisions page.
func orgDecisionsAnswer(n int) string {
	if n == 0 {
		return "None of this workspace's repositories is shown to you, so there are no decisions to list."
	}
	return "What people decided in the " + plural(n, "repository you can see here", "repositories you can see here") + ". Agents read the newest of each repository's when they start."
}
