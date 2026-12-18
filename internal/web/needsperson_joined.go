package web

// Tasks joined into a new one that Mergepace couldn't close (#34;
// docs/design/stats/README.md, "Rule 26's \"Make one task\" confirm
// step"). Issues Mergepace may not write are set aside when a person makes
// one task of them (route/joined.go): one Needs you item per task made
// lists them with links, "Close these 5 issues on GitHub: they're joined
// into #81." It shows to everyone while any of them is still listed (as
// the last read of the task sources saw it), and goes once they are
// closed or the made task is undone. It reads only the database and what
// the router already knows.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// joinedNeed is one task made whose set-aside old tasks are still open.
type joinedNeed struct {
	Ref, Href string
	Olds      []joinedOld
}

// joinedOld is one of them, with where to close it.
type joinedOld struct{ Ref, Title, Href string }

// joinedNeedsFor is repo's joined tasks still to close, newest first.
func (s *Server) joinedNeedsFor(ctx context.Context, _ *http.Request, repo string) []joinedNeed {
	if s.MadeTasks == nil {
		return nil
	}
	list, err := s.MadeTasks.MadeTasksSetAside(ctx, repo)
	if err != nil {
		s.Log.Warn("needs you: reading the tasks joined", "repo", repo, "err", err)
		return nil
	}
	var listed []string
	known := false
	if s.Router != nil {
		listed, known = s.Router.JoinedStillListed(repo)
	}
	var out []joinedNeed
	for _, m := range list {
		n := joinedNeed{Ref: m.Ref, Href: s.taskHref(repo, route.Task{Ref: m.Ref})}
		for _, o := range m.Olds {
			if o.How != store.MadeSetAside || known && !slices.Contains(listed, o.Ref) {
				continue
			}
			n.Olds = append(n.Olds, joinedOld{Ref: o.Ref, Title: o.Title, Href: s.taskHref(repo, route.Task{Ref: o.Ref})})
		}
		if len(n.Olds) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// joinedRow is the row: the old ones to close, each linked.
func (d liveData) joinedRow(n joinedNeed) uiRow {
	issues := true
	for _, o := range n.Olds {
		issues = issues && issueOf(o.Ref) > 0
	}
	what, where := "tasks", "where you keep them"
	if issues {
		what, where = "issues", "on GitHub"
	}
	title := "Close these " + strconv.Itoa(len(n.Olds)) + " " + what + " " + where + ": they're joined into " + n.Ref + "."
	if len(n.Olds) == 1 {
		title = "Close this " + strings.TrimSuffix(what, "s") + " " + where + ": it's joined into " + n.Ref + "."
	}
	r := uiRow{Title: title,
		Line: "Mergepace doesn't hand them out meanwhile.", Pill: &uiPill{Text: "Tasks", Tone: toneWarn}}
	for _, o := range n.Olds {
		line := o.Ref
		if o.Title != "" {
			line += " “" + o.Title + "”"
		}
		r.Details = append(r.Details, line+": "+o.Href)
	}
	r.Action = needLink("Open "+n.Olds[0].Ref+" ↗", n.Olds[0].Href)
	r.Also = []*uiAction{needLink("Open "+n.Ref, n.Href)}
	return r
}
