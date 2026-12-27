package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/agentspage"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// "Kinds of work" in the Builders and the Reviewers panel (docs/design/kinds):
// the kinds in force, and the panels that turn one on, change it or turn it off.
// What they say and save is worked out in internal/web/reviewkindsui; this
// file reads the saved facts and saves through the panels' own way.

// kindsDesk reads what the panels are drawn from. The repository's files come
// from the tree kept here; live says they may be read again behind the panel.
func kindsDesk(ctx context.Context, s *Server, v *panelValues, at panels.Page, live bool) reviewkindsui.Desk {
	now := v.Value(string(levels.Kinds))
	d := reviewkindsui.Desk{At: at, Version: now.Version}
	d.Kinds, _ = now.V.([]reviewkinds.Kind)
	if v.c != nil {
		d.Own, _ = v.c.own.Level.Settings[levels.Kinds].Value.([]reviewkinds.Kind)
		server, _ := s.serverLevel()
		for _, l := range []*levels.Level{&server, chainTo(v.c).Org} {
			if l != nil {
				ks, _ := l.Settings[levels.Kinds].Value.([]reviewkinds.Kind)
				d.Above = append(d.Above, ks...)
			}
		}
	}
	if t, ok := s.trees().Cached(v.sp.repo); ok {
		d.Tree = t.Files
	} else if live {
		if t, ok := s.cachedRiskyTree(ctx, v.sp.repo); ok {
			d.Tree = t.Files
		}
	}
	for _, m := range s.savedMerges(ctx, v.sp.repo) {
		if len(m.Files) < pathsuggest.MaxMergeFiles { // else it may be cut short
			d.Pulls = append(d.Pulls, m.Files)
		}
	}
	return d
}

// kindsConnections are the connections that start builders in repo, for "These
// agents first". None while they can't be read: the panel then offers no
// change of it.
func kindsConnections(ctx context.Context, s *Server, repo string) (out []reviewkindsui.Connection) {
	ls, _ := s.teamLaunchers(ctx, repo)
	seen := map[string]int{}
	for _, l := range ls {
		if !l.ServesRole(launcher.RoleBuilder) {
			continue
		}
		name := connName(l)
		if seen[name]++; seen[name] > 1 {
			name += " (" + strconv.Itoa(seen[name]) + ")"
		}
		out = append(out, reviewkindsui.Connection{ID: l.ID, Name: name})
	}
	return out
}

// fromField in a kind's address is the panel it was opened from.
const fromField = "from"

// kindsBlock adds the block to p, the Builders or the Reviewers panel.
func kindsBlock(ctx context.Context, s *Server, r *http.Request, sp panelSpot, p *ui.Panel) {
	v := readPanelValues(ctx, s, r, sp)
	f, _ := featurelist.ByID(p.ID)
	may := v.locked(ctx, r) == "" && v.Value(string(levels.Kinds)).Locked == ""
	at := sp.at(f)
	panel := at.Panel
	at.Panel = func(id string) string { return panel(id) + "?" + fromField + "=" + f.ID }
	block, err := s.partial("agents", "mp-features", kindsDesk(ctx, s, v, at, false).Block(may))
	if err != nil {
		s.Log.Error("drawing the kinds of work", "repo", sp.repo, "err", err)
		return
	}
	p.Body += block
	p.Rare = slices.DeleteFunc(p.Rare, func(row ui.Row) bool { return row.ID == "feature-"+reviewkindsui.AddID })
}

// kindPanel fills p, a kind's own panel or the one that turns one on.
func kindPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, res panels.Result, p *ui.Panel) {
	v, at := readPanelValues(ctx, s, r, sp), sp.at(f)
	p.Groups, p.Fields, p.Save, p.Second, p.Follow, p.Row = nil, nil, nil, nil, nil, nil
	from := agentspage.Builders
	if r.URL.Query().Get(fromField) == "reviewers" {
		from = "reviewers"
	}
	p.Back = &ui.Action{Label: "Back", Href: at.Open(from), Get: at.Panel(from)}
	if p.Locked = v.locked(ctx, r); p.Locked == "" {
		p.Locked = v.Value(string(levels.Kinds)).Locked
	}
	live := r.URL.Query().Has(liveField)
	d := kindsDesk(ctx, s, v, at, live)
	d.Posted = res.Posted
	d.At.Post += "?" + fromField + "=" + from // Back still leads there after a press
	if f.ID == reviewkindsui.AddID {
		p.Title, p.About = "Add a kind of work", "Builders are told what to mind before they start, and a reviewer of its own reads the change. You can turn either off."
		p.Cost = "One more run for each pull request its reviewer reads, from your own agent plan."
		d.Add(p)
	} else if d.Connections = kindsConnections(ctx, s, sp.repo); !d.Show(p) {
		p.Title, p.About, p.Locked = "This kind is off", "", ""
		if res.Saved == "" {
			p.Note = "It isn't on any more. Go back to see the ones that are."
		}
		return
	}
	if d.Tree == nil {
		panelLive(s, r, at.Self, p)
	}
}

// kindsPress is a press on one of these panels, id: it saves the repository's
// own list with the checks and questions every setting's save has.
func kindsPress(p *panelSave, at panels.Page, id string) (panels.Result, int) {
	if why, code := p.mayChange(); code != 0 {
		return refusedPanel(code, why)
	}
	form := p.r.PostForm
	if undo := form.Get(panels.UndoField); undo != "" {
		return p.undo(undo)
	}
	now := p.Value(string(levels.Kinds))
	if now.Locked != "" {
		return refusedPanel(http.StatusUnprocessableEntity, now.Locked)
	}
	press := kindsDesk(p.ctx, p.s, p.panelValues, at, false).Press(id, form)
	switch {
	case press.Stale:
		return refusedPanel(http.StatusConflict, p.staleText(panels.Change{Setting: levels.Kinds}))
	case press.Problem != "":
		res, code := refusedPanel(http.StatusUnprocessableEntity, press.Problem)
		res.Posted = form
		return res, code
	}
	text, err := json.Marshal(press.Own)
	if err != nil {
		return refusedPanel(http.StatusUnprocessableEntity, panelStale)
	}
	return p.save([]panels.Change{{Key: string(levels.Kinds), Setting: levels.Kinds, Value: press.Own, Text: string(text)}}, press.Said)
}
