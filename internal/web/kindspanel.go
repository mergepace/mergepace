package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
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
		d.Tree, d.TreeWhole = t.Files, t.Whole()
	} else if live {
		if t, ok := s.cachedRiskyTree(ctx, v.sp.repo); ok {
			d.Tree, d.TreeWhole = t.Files, t.Whole()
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
	features := kindsDesk(ctx, s, v, at, false).Block(may)
	if f.ID == "reviewers" { // what each kind found is the reviewers' (#1237)
		features = withFound(features, kindsFound(ctx, s, sp.repo))
	}
	if f.ID == agentspage.Builders { // whether a kind helps is the builders' (#1252)
		features = withBuilderResults(features, builderKindResults(ctx, s, sp.repo, stats.BuilderKindsOf(kindsDesk(ctx, s, v, at, false).Kinds)))
	}
	block, err := s.partial("agents", "mp-features", features)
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
		d.CanAsk = canAskKindFiles(ctx, s, sp.repo)
		p.Title, p.About = "Add a kind of work", "Builders are told what to mind before they start, and a reviewer of its own reads the change. You can turn either off."
		p.Cost = "One more run for each pull request its reviewer reads, from your own agent plan."
		d.Add(p)
	} else if d.Connections = kindsConnections(ctx, s, sp.repo); d.Show(p) {
		if from == "reviewers" {
			if about := foundAbout(kindsFound(ctx, s, sp.repo), p.Title); about != "" {
				p.About += " " + about
			}
		}
		if f.ID == reviewkindsui.ID(reviewkinds.TryItName) {
			// Where a deploy tool reports previews, read behind the panel (integrations.go, webhookTool).
			p.Body += webhookCardLoading(s, &previewWebhook, sp.repo)
		}
	} else {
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
	d := kindsDesk(p.ctx, p.s, p.panelValues, at, false)
	if id == reviewkindsui.AddID {
		d.CanAsk = canAskKindFiles(p.ctx, p.s, p.sp.repo)
	}
	press := d.Press(id, form)
	switch {
	case press.Ask != "":
		return askKindFiles(p.ctx, p.s, p.sp.repo, press.Ask)
	case press.Guide != nil:
		return makeGuideTask(p.ctx, p.s, p.sp.repo, p.s.user(p.r), *press.Guide)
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

// makeGuideTask puts t, the task that writes the steps Try the app starts the
// app with, on Mergepace's own list: one per repository (its ref is fixed),
// so a second press makes none. Nothing is saved or turned on, and Mergepace
// writes nothing to the repository: a builder pushes with its own access.
func makeGuideTask(ctx context.Context, s *Server, repo, who string, t reviewkindsui.GuideTask) (panels.Result, int) {
	b := s.ownList()
	if b == nil {
		return panels.Result{Problem: "Nothing was made: Mergepace's task list needs the database. Ask whoever runs this server to connect it."}, http.StatusServiceUnavailable
	}
	res, err := b.Put(ctx, repo, who, route.TaskInput{Ref: t.Ref, Title: t.Title, Paths: t.Paths, DoneWhen: t.DoneWhen})
	var te *route.TaskError
	switch {
	case errors.As(err, &te):
		return panels.Result{Problem: "Nothing was made: " + te.Message}, http.StatusUnprocessableEntity
	case err != nil:
		s.Log.Warn("kinds: making the task that writes docs/qa.md", "repo", repo, "err", err)
		return panels.Result{Problem: "Nothing was made: Mergepace couldn't save the task. Try again in a minute."}, http.StatusServiceUnavailable
	}
	switch res.Did {
	case route.TaskWasAdded:
		return panels.Result{Note: "The task is made: a builder writes the steps to start your app in one pull request. Try the app uses them once it merges."}, http.StatusOK
	case route.TaskWasIgnored:
		return panels.Result{Note: "Nothing was made: the task that writes them is done already. Write the steps in docs/qa.md yourself, under Start it."}, http.StatusOK
	}
	return panels.Result{Note: "Nothing more was made: the task that writes them is open already, and a builder takes it."}, http.StatusOK
}

// canAskKindFiles is whether one of the team's agents can be asked which
// files a kind reads in repo: the dispatcher is on and a working connection
// takes the improver role. Saved data only; false when it can't be read.
func canAskKindFiles(ctx context.Context, s *Server, repo string) bool {
	if s.Launch.StartKindFiles == nil {
		return false
	}
	ls, ok := s.teamLaunchers(ctx, repo)
	return ok && improverCapable(ls)
}

// askKindFiles starts the one run that proposes the files of the kind called
// kind ("Ask one of your agents which files"): nothing is saved and nothing
// turned on. Its proposal waits under Needs you for an admin.
func askKindFiles(ctx context.Context, s *Server, repo, kind string) (panels.Result, int) {
	res, err := s.Launch.StartKindFiles(ctx, repo, kind)
	if err != nil {
		s.Log.Warn("kinds: asking an agent which files", "repo", repo, "err", err)
		return panels.Result{Problem: "Nothing was started: Mergepace can't start the agent just now. Try again in a minute."}, http.StatusServiceUnavailable
	}
	switch res.Status {
	case dispatch.SetupStarted, dispatch.SetupIsWorking:
		return panels.Result{Note: "An agent is looking for the files " + kind + " reads. Its list shows up under Needs you, with each file count; nothing reads them, and " + kind + " stays off, until you accept it."}, http.StatusOK
	case dispatch.SetupBudget:
		return panels.Result{Problem: "Nothing was started: today's agent starts are used up. Ask again tomorrow, or pick another way for now."}, http.StatusTooManyRequests
	case dispatch.SetupNoConnection:
		return panels.Result{Problem: "Nothing was started: no connection takes the improver role now. Turn it on for one on Agents, or pick another way."}, http.StatusConflict
	case dispatch.SetupBusy:
		return panels.Result{Problem: "Nothing was started: Mergepace is busy starting agents here. Ask again in a minute."}, http.StatusServiceUnavailable
	}
	why := res.Detail
	if why == "" {
		why = "the agent wasn't started."
	}
	return panels.Result{Problem: "Nothing was started: " + why}, http.StatusConflict
}

// What each kind of reviewer found (#1237; docs/design/kinds/README.md, "Who
// reviews what"): on the Reviewers panel, each kind's row says how many pull
// requests it read and how often it asked for a change in 30 days, and a kind
// that found nothing in 50 says Turn off is there. The numbers are saved
// starts and saved change requests: nothing is read from the git host or
// worked out again on the page's way.

// KindsFoundReader is a LauncherStore that counts what each kind of reviewer
// found (store.DB.KindsFound). Without one the rows say nothing about it.
type KindsFoundReader interface {
	KindsFound(ctx context.Context, repo string, since time.Time) (map[string]stats.KindFound, error)
}

var _ KindsFoundReader = (*store.DB)(nil)

// BuilderKindResultsReader is a LauncherStore that counts, for each kind of
// work, the tasks a review sent back before and since it was on for
// builders (store.DB.BuilderKindResults, #1737), from saved rows only. The
// Builders panel shows them (#1252).
type BuilderKindResultsReader interface {
	BuilderKindResults(ctx context.Context, repo string, kinds []stats.BuilderKind, now time.Time) (map[string]stats.BuilderKindResult, error)
}

var _ BuilderKindResultsReader = (*store.DB)(nil)

// kindsFoundWait bounds the read of the saved counts.
const kindsFoundWait = 2 * time.Second

// kindsFound is what each kind (by lower-case name) did in repo in the last
// stats.KindWindowDays days; nil when the store can't say.
func kindsFound(ctx context.Context, s *Server, repo string) map[string]stats.KindFound {
	r, ok := s.Launch.Store.(KindsFoundReader)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(kindsFoundWait))
	defer cancel()
	got, err := r.KindsFound(ctx, repo, s.now().AddDate(0, 0, -stats.KindWindowDays))
	if err != nil {
		s.Log.Warn("kinds: what each kind found", "repo", repo, "err", err)
		return nil
	}
	return got
}

// builderKindResults is, for each kind, how many of its tasks a review sent
// back before and since it was on for builders, read from what was saved;
// nil when the store can't say (the rows then say nothing about it).
func builderKindResults(ctx context.Context, s *Server, repo string, kinds []stats.BuilderKind) map[string]stats.BuilderKindResult {
	r, ok := s.Launch.Store.(BuilderKindResultsReader)
	if !ok || len(kinds) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(kindsFoundWait))
	defer cancel()
	got, err := r.BuilderKindResults(ctx, repo, kinds, s.now())
	if err != nil {
		s.Log.Warn("kinds: does a kind help builders", "repo", repo, "err", err)
		return nil
	}
	return got
}

// withBuilderResults adds each kind's numbers to its row's line.
func withBuilderResults(f ui.Features, got map[string]stats.BuilderKindResult) ui.Features {
	for i, row := range f.Rows {
		if row.Panel == "" || row.ID == "feature-"+reviewkindsui.AddID {
			continue
		}
		if line := got[strings.ToLower(strings.TrimSpace(row.Title))].Line(); line != "" {
			f.Rows[i].Line = row.Line + " · " + line
		}
	}
	return f
}

// kindFoundOf is the numbers of the kind called name, none when they are
// unknown (ok false): a kind with no saved start has read nothing.
func kindFoundOf(found map[string]stats.KindFound, name string) (stats.KindFound, bool) {
	if found == nil {
		return stats.KindFound{}, false
	}
	return found[strings.ToLower(strings.TrimSpace(name))], true
}

// withFound adds each kind's numbers to its row's line.
func withFound(f ui.Features, found map[string]stats.KindFound) ui.Features {
	for i, row := range f.Rows {
		if k, ok := kindFoundOf(found, row.Title); ok && row.Panel != "" && row.ID != "feature-"+reviewkindsui.AddID {
			f.Rows[i].Line = row.Line + " · " + k.Line()
		}
	}
	return f
}

// foundAbout is a kind's panel sentence: the numbers, and, for one that found
// nothing in 50 pull requests, the offer to turn it off.
func foundAbout(found map[string]stats.KindFound, name string) string {
	k, ok := kindFoundOf(found, name)
	if !ok {
		return ""
	}
	if k.Idle() {
		return k.IdleAdvice(name)
	}
	return upperFirst(k.Line()) + "."
}
