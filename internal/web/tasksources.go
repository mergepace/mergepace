package web

// Rules › More › "Where tasks come from" (#255; tasks design, "Screens";
// ui design, "Layout (amendment, 2026-11-20)", Rules › More): the
// repository's task sources, one row each, in this order:
//
//   - GitHub issues with the task label (on/off);
//   - Mergepace's list (on/off), with where to add a task;
//   - Webhook (on/off): its address with Copy, its secret (made when the
//     webhook is turned on and shown once, on that answer), Rotate (asks
//     first: the old secret stops at once) and Test (the last request
//     Mergepace acted on, read from the activity log);
//   - one row for each task tracker this server has (Linear, Jira …), built
//     from its Spec: connecting it turns it on (package trackers).
//
// Every control posts to the rules form's address (saveMerge hands the
// actions here), works without scripts as a plain form post and, with
// them, swaps in the Rules page's body. Only the repository's admins
// change a row or make a secret, checked again here (mayEdit); anyone who
// sees the page may press Test, which changes nothing. Each change goes in
// the activity log with who made it (events.SettingChanged), never the
// secret. No source counts as looser: none of them lets more merge or
// start (settingMoves says the same).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/route/sources/connected"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/trackers"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/wording"
)

// The actions of the Where tasks come from rows, sent to the rules
// form's address.
const (
	sourcesAction     = "sources"      // a row's On/Off: source=<name>, to=on|off, v
	secretAction      = "sources_key"  // make or rotate the webhook's secret (confirm=yes after asking)
	sourcesTestAction = "sources_test" // the webhook's last request
	// a tracker's row: source=<name>, and its fields to connect
	trackerConnectAction = "sources_connect"
	trackerRemoveAction  = "sources_disconnect"
	trackerLookAction    = "sources_look" // what a tracker's form finds so far; saves nothing
	// who writes the planner's tasks: planner_tasks=<value>, v, and
	// confirm after asking "Looser:"
	plannerTasksAction = "planner_tasks"
)

// isSourcesAction says whether action is one of the rows'.
func isSourcesAction(action string) bool {
	return action == sourcesAction || action == secretAction || action == sourcesTestAction || action == trackerConnectAction || action == trackerRemoveAction || action == trackerLookAction ||
		action == plannerTasksAction
}

// taskSourcesTestSince is how far back Test looks for the webhook's last
// request: the activity log keeps no longer than this for pages.
const taskSourcesTestSince = 30 * 24 * time.Hour

// taskSourcesReadWait bounds a read of the database for the rows.
const taskSourcesReadWait = 3 * time.Second

// taskSourcesInfo reads what the rows show of the webhook without opening
// its secret (*store.DB).
type taskSourcesInfo interface {
	TaskHookSecretInfo(ctx context.Context, repo string) (store.TaskHookSecretState, time.Time, error)
	LastTaskHookChange(ctx context.Context, repo, by string, since time.Time) (events.Event, bool, error)
}

var _ taskSourcesInfo = (*store.DB)(nil)

// The words of the rows.
const (
	sourceNameGitHub  = "GitHub issues"
	sourceNameBuiltin = "Mergepace's list"
	sourceNameHook    = "Webhook"

	msgSourcesNotAdmin   = "Nothing was saved: only the repository's admins can change where tasks come from."
	msgSourcesStale      = "Nothing was saved: where tasks come from changed since you opened the page. The rows now show it as it is; change it again if you still want to."
	msgSourcesReload     = "Nothing was saved. Reload the page and try again."
	msgSourcesNoHook     = "Nothing was saved: this server can't take signed task requests. Whoever runs Mergepace must set MERGEPACE_TOKEN_KEY and DATABASE_URL and restart it."
	msgSourcesNoList     = "Nothing was saved: Mergepace's list needs the database. Whoever runs Mergepace must set DATABASE_URL and restart it."
	msgSourcesKeyFailed  = "The secret couldn't be made just now. Press Make the secret in a minute."
	msgSourcesKeyOff     = "Nothing was made: turn the webhook on first."
	msgSourcesTestFailed = "Mergepace couldn't read the activity log just now. Press Test again in a minute."
)

// taskSourcesView is the Where tasks come from fold.
type taskSourcesView struct {
	Repo string
	// CanEdit: the person may change the rows (an admin, the settings
	// loaded). EditNote says why not when it isn't "not an admin".
	CanEdit  bool
	EditNote string
	// Unreadable: the settings in force can't be read just now, so no row
	// is shown (never one that may be wrong).
	Unreadable bool
	// Label is the GitHub issues' task label.
	Label                 string
	GitHub, Builtin, Hook bool
	// NotOnGitHub: the repository is on another code host, so GitHub issues
	// are not offered.
	NotOnGitHub bool
	// Version is the sources the rows were shown with, sent back with a
	// change: one made from a page that is out of date saves nothing.
	Version string
	// ListReady and HookReady: this server has what the list and the
	// webhook need (the database; and the sealing key). A row that can't
	// work can still be turned off, never on.
	ListReady, HookReady bool
	// AddHref is where to add a task: the list's page with a database,
	// else where to read how ("" when the docs aren't
	// published); HookDocs how to sign a request.
	AddHref, HookDocs string
	// HookURL is the webhook's address.
	HookURL string
	// Key is the webhook's secret as Mergepace keeps it (taskHookKey*),
	// KeyAt when it was made.
	Key   string
	KeyAt time.Time
	// Secret is the secret just made, shown this once.
	Secret string
	// KeptSecret: the webhook was turned on again with the secret made
	// earlier, which still works.
	KeptSecret bool
	// AskRotate: Rotate was pressed; it asks first.
	AskRotate bool
	// Tested: Test was pressed; TestText is its answer.
	Tested   bool
	TestText string
	// Saved, Unchanged and Problem are what the last press did.
	Saved     string
	Unchanged bool
	Problem   string
	// Trackers are the task trackers the repository can connect to
	// (TrackersNote says why they can't be, when they can't).
	Trackers     []trackers.Row
	TrackersNote string
	// Jumped: a link asked for this part (?open=tasks), so it is drawn open.
	Jumped bool
	// Planner is the row "Who writes the planner's tasks".
	Planner *plannerTasksView
	// Only is the panel of Work it is drawn in ("trackers" or "webhook"), ""
	// on Rules.
	Only string
}

// Into is what an answer to a press takes the place of.
func (v *taskSourcesView) Into() string {
	if v.Only != "" {
		return "#panel"
	}
	return "#rules-body"
}

// KeepSecret is the way back from Rotate's question.
func (v *taskSourcesView) KeepSecret() *uiAction {
	if v.Only == "" {
		return &uiAction{Label: "Cancel", Href: repoPath(v.Repo) + "/rules#more-tasks"}
	}
	return &uiAction{Label: "Cancel", Href: repoPath(v.Repo) + "/tasks?open=" + v.Only, Get: repoPath(v.Repo) + "/panel/" + v.Only, Target: "#panel"}
}

// The states of the webhook's secret on the page.
const (
	taskHookKeyNone    = "none"
	taskHookKeyMade    = "made"
	taskHookKeyNew     = "needs_new"
	taskHookKeyUnknown = "unknown" // couldn't be read: Rotate asks first, as for one made
)

// Open says the fold is drawn open: the answer to a press is never folded
// away (above all a secret shown once).
func (v *taskSourcesView) Open() bool {
	return slices.ContainsFunc(v.Trackers, func(t trackers.Row) bool { return t.Notice != "" }) || v.Secret != "" || v.KeptSecret || v.AskRotate || v.Tested || v.Saved != "" || v.Unchanged || v.Problem != "" ||
		v.Planner.Pressed()
}

// Summary is the fold's value: the sources that are on, in words.
func (v *taskSourcesView) Summary() string {
	if v.Unreadable {
		return "Can't read it just now"
	}
	var on []string
	if v.GitHub {
		on = append(on, sourceNameGitHub)
	}
	if v.Builtin {
		on = append(on, sourceNameBuiltin)
	}
	if v.Hook {
		on = append(on, sourceNameHook)
	}
	on = append(on, trackers.On(v.Trackers)...)
	if len(on) == 0 {
		return "None"
	}
	return strings.Join(on, ", ")
}

// None says no source is on; NoneText is what agents are told then.
func (v *taskSourcesView) None() bool {
	return !v.GitHub && !v.Builtin && !v.Hook && len(trackers.On(v.Trackers)) == 0
}

// HookWaits: the webhook is on but Mergepace's list is off, so the tasks
// it adds are kept and not handed out.
func (v *taskSourcesView) HookWaits() bool { return v.Hook && !v.Builtin }

// sourceSwitch is one row's On/Off.
type sourceSwitch struct {
	Repo, Name, Title, Version, Into string
	On, Disabled                     bool
}

// Switch is the On/Off of the row of source name.
func (v *taskSourcesView) Switch(name string) sourceSwitch {
	sw := sourceSwitch{Repo: v.Repo, Name: name, Version: v.Version, Into: v.Into(), Disabled: !v.CanEdit}
	switch name {
	case config.SourceGitHub:
		sw.Title, sw.On = sourceNameGitHub, v.GitHub
	case config.SourceBuiltin:
		sw.Title, sw.On = sourceNameBuiltin, v.Builtin
		sw.Disabled = sw.Disabled || (!sw.On && !v.ListReady)
	case config.SourceHook:
		sw.Title, sw.On = sourceNameHook, v.Hook
		sw.Disabled = sw.Disabled || (!sw.On && !v.HookReady)
	}
	return sw
}

// sourcesVersion is the sources in force as a page sends them back.
func sourcesVersion(src settings.Sources) string {
	return strings.Join(src.Names(), ",")
}

// sourcesWords is the sources that are on, in words, for the activity log
// and the Saved line.
func sourcesWords(src settings.Sources) string {
	v := taskSourcesView{GitHub: bool(src.GitHub), Builtin: bool(src.Builtin), Hook: bool(src.Hook)}
	return v.Summary()
}

// sourcesOf is the sources cfg has on.
func sourcesOf(cfg config.Config) settings.Sources {
	return settings.Sources{GitHub: settings.OnlyTrue(cfg.SourceOn(config.SourceGitHub)),
		Builtin: settings.OnlyTrue(cfg.SourceOn(config.SourceBuiltin)), Hook: settings.OnlyTrue(cfg.SourceOn(config.SourceHook))}
}

// taskHookReady says this server can take signed task requests.
func (s *Server) taskHookReady() bool {
	return s.Launch.Sealer != nil && s.TaskHooks != nil && s.ownList() != nil
}

// taskSourcesViewFor is the fold for repo, from cfg, the settings in force
// as the Rules page read them (cfgErr when they can't be). nil without a
// settings store: there is nowhere to save the rows.
func (s *Server) taskSourcesViewFor(ctx context.Context, repo string, cfg config.Config, cfgErr error, canEdit bool, editNote string) *taskSourcesView {
	if s.Settings == nil {
		return nil
	}
	v := &taskSourcesView{Repo: repo, CanEdit: canEdit, EditNote: editNote}
	if settingsStop(cfgErr) {
		v.Unreadable, v.CanEdit = true, false
		return v
	}
	src := sourcesOf(cfg)
	v.GitHub, v.Builtin, v.Hook = bool(src.GitHub), bool(src.Builtin), bool(src.Hook)
	// A repository on another code host has no GitHub issues: the row isn't
	// offered and never counts as a source that is on.
	if sourceElsewhere(s.Router, repo) != nil {
		v.NotOnGitHub, v.GitHub = true, false
	}
	v.Version = sourcesVersion(src)
	v.Label = cfg.Tasks.Label
	if v.Label == "" {
		v.Label = s.Config.Tasks.Label
	}
	v.ListReady, v.HookReady = s.ownList() != nil, s.taskHookReady()
	if base := s.docsOutside(); base != "" {
		v.AddHref, v.HookDocs = base+"/tasks.md#mergepaces-list", base+"/tasks.md#from-a-webhook"
	}
	if v.ListReady {
		v.AddHref = "/r/" + repo + "/tasks" // the list's own page (#257)
	}
	v.HookURL = s.publicBase() + "/api/v1/tasks/hook/" + repo
	if v.Hook {
		v.Key, v.KeyAt = s.taskHookKey(ctx, repo)
	}
	v.Trackers, v.TrackersNote = trackerRows(ctx, s, repo, nil)
	v.Planner = plannerTasksViewFor(ctx, s, repo, cfg, canEdit)
	return v
}

// The panels of Work (docs/design/lean): the trackers, your own tool and the
// tasks moved to the top. Each posts to the address that saves it on Rules,
// and is drawn again with what the press did.

// workPress is what a press did to the panel's data.
type workPress struct {
	sources func(*taskSourcesView)
	first   func(*firstView)
}

type workPressKey struct{}

// inPanel says r asks for the side panel's content (app.js, htmx).
func inPanel(r *http.Request) bool { return isHX(r) && r.Header.Get("HX-Target") == "panel" }

// showOnWork answers a press in repo's panel id of Work: in the panel, with
// the panel as it is now; without script, Work with that panel open, with
// code as its status.
func showOnWork(s *Server, w http.ResponseWriter, r *http.Request, repo, id string, press workPress, code int) {
	if inPanel(r) {
		showPressed(s, w, r, repo, id, press)
		return
	}
	page := r.Clone(context.WithValue(r.Context(), workPressKey{}, press))
	page.Method, page.Body, page.ContentLength, page.Form, page.PostForm = http.MethodGet, http.NoBody, 0, nil, nil
	page.URL = &url.URL{Path: repoPath(repo) + "/tasks", RawQuery: "open=" + id}
	page.RequestURI = page.URL.RequestURI()
	if code == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "60")
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.taskListPage(w, page)
}

// showPressed answers a press in repo's panel id with the panel as it is now.
func showPressed(s *Server, w http.ResponseWriter, r *http.Request, repo, id string, press workPress) {
	f, _ := featurelist.ByID(id)
	r = r.WithContext(context.WithValue(r.Context(), workPressKey{}, press))
	p := buildPanel(s, r, panelSpot{repo: repo, base: repoPath(repo)}, f, panels.Result{})
	p.Row.Swap = true // the page behind says it too
	s.renderHX(w, r, "repo", "mp-panel", p)
}

// sourcesPanel draws the trackers, or your own tool's webhook, in panel p.
func sourcesPanel(ctx context.Context, s *Server, r *http.Request, v *panelValues, p *ui.Panel) {
	why := v.locked(ctx, r)
	cfg, err := s.repoConfigSaved(ctx, v.sp.repo)
	t := s.taskSourcesViewFor(ctx, v.sp.repo, cfg, err, why == "", why)
	press, pressed := r.Context().Value(workPressKey{}).(workPress)
	if pressed = pressed && press.sources != nil; t == nil {
		if p.Locked = why; pressed {
			said := &taskSourcesView{Planner: &plannerTasksView{}} // why a press did nothing is said all the same
			press.sources(said)
			p.Problem = cmp.Or(said.Problem, said.Planner.Problem)
		}
		return
	}
	t.Only = p.ID
	if t.Planner == nil {
		t.Planner = &plannerTasksView{Repo: v.sp.repo}
	}
	t.Planner.InPanel = true
	if pressed {
		press.sources(t)
	}
	body, err := s.partial("work", "sources-panel", t)
	if err != nil {
		s.Log.Error("drawing where tasks come from", "repo", v.sp.repo, "err", err)
		p.Problem = "Mergepace can't show this just now. Try again in a minute."
		return
	}
	p.Body, p.Groups, p.Save, p.Second, p.Locked = body, nil, nil, nil, ""
}

// workSays puts in panel id of Work what its value depends on, from what is
// saved: a label the repository doesn't have, files a level above keeps, and
// what the labels for strong and light tasks do.
func workSays(ctx context.Context, s *Server, v *panelValues, id string, p *ui.Panel) {
	cfg, err := s.repoConfigSaved(ctx, v.sp.repo)
	if settingsStop(err) || v.problem != "" {
		return
	}
	switch id {
	case "issues":
		task, question := cfg.Tasks.Label, cfg.Tasks.QuestionLabel
		noTask, noQuestion, _ := s.labelsMissing(ctx, v.sp.repo, task, question, false)
		if noQuestion {
			addCost(p, "The label for questions, "+quoted(question)+", isn't on "+hostName+" yet. Add it there.")
		}
		if noTask {
			addCost(p, "The label "+quoted(task)+" isn't on "+hostName+" yet.")
			p.Second = &ui.Action{Label: "Create the label", Href: setupAt(v.sp.repo) + "#setup-" + setupcheck.KeyTaskLabel}
		}
	case "z_labels":
		addCost(p, "A task that touches a risky file goes to a strong agent, one with only docs to a light agent, also without a label. Work never goes to a weaker agent than it asks for.")
	case "z_one":
		var kept []string
		for _, e := range s.oneAtATimeViewFor(ctx, v.sp.repo, false).Entries {
			if e.Fixed {
				kept = append(kept, e.Path+" (from "+e.From+")")
			}
		}
		if len(kept) > 0 {
			addCost(p, "Always on this list: "+strings.Join(kept, ", ")+".")
		}
	}
}

// plannerSays says in who writes the planner's tasks why Mergepace doesn't:
// it writes them only in a place tasks come from.
func plannerSays(ctx context.Context, s *Server, v *panelValues, p *ui.Panel) {
	cfg, err := s.repoConfigSaved(ctx, v.sp.repo)
	if settingsStop(err) {
		return
	}
	if t := plannerTasksViewFor(ctx, s, v.sp.repo, cfg, false); t.Waiting() != "" {
		addCost(p, t.Waiting())
	} else if len(t.Places) == 0 {
		addCost(p, "Mergepace can write them only as "+hostName+" issues. Turn those on in Work to choose it.")
	}
}

// firstPanel lists the tasks moved to the top in panel p, with Remove and a
// box to add one.
func firstPanel(ctx context.Context, s *Server, r *http.Request, v *panelValues, p *ui.Panel) {
	p.Fields, p.Groups, p.Save = nil, nil, nil
	why := v.locked(ctx, r)
	if p.Locked = why; v.problem != "" {
		return
	}
	f := s.firstViewFor(v.sp.repo, why == "")
	if press, ok := r.Context().Value(workPressKey{}).(workPress); ok && press.first != nil {
		press.first(f)
	}
	if p.Problem, p.Note = f.Problem, f.Done; f.Unchanged {
		p.Note = "Nothing changed."
	}
	p.Rows = f.Rows()
	for _, row := range p.Rows {
		if row.Action != nil {
			row.Action.Target = "#panel"
		}
	}
	if len(p.Rows) == 0 {
		p.Now = "None: tasks go in the usual order."
	}
	if f.CanEdit && !f.Full() {
		p.Fields = []ui.PanelField{{Name: firstRef, Label: "A task, like 12 or LIN-482"}}
		p.Save = &ui.Action{Label: "Hand it out first", Post: repoPath(v.sp.repo) + "/settings", Fields: []ui.Field{{Name: "action", Value: firstAdd}}}
	}
}

// workRow says in row, of a feature of Work, what its own setting doesn't:
// that issues are on, which trackers are connected, the order in words.
func workRow(v *panelValues, f featurelist.Feature, row *ui.Row) {
	if v.sp.repo == "" || v.unread { // its row says it can't be read
		return
	}
	switch f.ID {
	case "errors":
		if len(f.Asks) == 0 {
			row.Value = "Connected"
		}
	case "issues":
		row.Value = "Off"
		if text := v.Value("sources." + config.SourceGitHub).Text; text == "on" && sourceElsewhere(v.s.Router, v.sp.repo) == nil {
			row.Value = "On"
		}
	case "order":
		row.Value = "The oldest first"
		if labels := strings.TrimSpace(v.Value("focus").Text); labels != "" { // one a line
			row.Value = wording.Clip(strings.ReplaceAll(labels, "\n", ", "), 60)
		}
	case "trackers":
		rows, _ := trackerRows(v.ctx, v.s, v.sp.repo, nil)
		switch n := len(trackers.On(rows)); {
		case n > 0:
			row.Value = fmt.Sprintf("%d connected", n)
		case rows != nil:
			row.Value = "None"
		}
	}
}

// workSources are the buttons over the board: where tasks come from and
// their order (featurelist).
func workSources(ctx context.Context, s *Server, r *http.Request, repo string) *ui.Features {
	sp := panelSpot{repo: repo, base: repoPath(repo)}
	v := readPanelValues(ctx, s, r, sp)
	for _, sec := range featurelist.Sections(featurelist.Work) {
		if sec.Name != "Where tasks come from" {
			continue
		}
		out := &ui.Features{Title: "Tasks come from"}
		for _, f := range sec.Features {
			if f.ID == "issues" && sourceElsewhere(s.Router, repo) != nil {
				continue // it has no issues on the main host (taskSourcesViewFor)
			}
			if f, ok := sp.feature(ctx, s, f.ID); ok {
				row := panels.Row(f, v, sp.at(f))
				workRow(v, f, &row)
				out.Rows = append(out.Rows, row)
			}
		}
		return out
	}
	return nil
}

// trackerSpecs are the task trackers this server has, in name order.
func trackerSpecs(s *Server) []integration.Spec {
	var out []integration.Spec
	for _, c := range s.connectables().All() {
		if spec := c.Spec(); spec.Area == integration.AreaTaskSource {
			out = append(out, spec)
		}
	}
	return out
}

// trackerRows are the trackers' rows for repo, with what press did; no rows
// and a note when they can't be shown.
func trackerRows(ctx context.Context, s *Server, repo string, press *trackers.Press) ([]trackers.Row, string) {
	specs, db := trackerSpecs(s), s.connectionStore()
	if len(specs) == 0 {
		return nil, ""
	}
	switch {
	case db == nil:
		return nil, integrationsNoDB
	case s.Launch.Sealer == nil:
		return nil, integrationsNoKey
	case s.Auth == nil:
		return nil, integrationsNoSign
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskSourcesReadWait))
	defer cancel()
	ref, ok := s.repoRef(ctx, repo)
	if !ok {
		return nil, errRepoIDNow
	}
	conns, err := db.LevelConnections(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID))
	if err != nil {
		s.Log.Warn("where tasks come from: reading the connected trackers", "repo", repo, "err", err)
		return nil, integrationsNoDBNow
	}
	return trackers.Rows(trackers.Page{Repo: repo, Kinds: specs, Connections: conns, When: whenText, Press: press,
		Fields: func(spec integration.Spec, c *store.Connection) any {
			v := s.integrationFields(spec, c)
			v.askAfterKey(trackerForm(s, spec.Name).Place)
			if page := s.guideDocs(spec.Docs); strings.HasPrefix(page, "/docs/") {
				v.DocsURL, v.GuideURL = "", page
			}
			return v
		},
		State: func(name string) (connected.State, bool) {
			if src := connectedSource(s, name); src != nil {
				return src.State(repo)
			}
			return connected.State{}, false
		}}), ""
}

// typedTracker reads spec's form: the options, and the secrets typed.
func typedTracker(r *http.Request, spec integration.Spec) trackers.Typed {
	t := trackers.Typed{Options: map[string]string{}, Secrets: map[string]string{}}
	for _, o := range spec.Options {
		t.Options[o.Key] = strings.TrimSpace(r.PostFormValue("option:" + o.Key))
	}
	for _, k := range spec.Secrets {
		if v := strings.TrimSpace(r.PostFormValue("secret:" + k.Key)); v != "" {
			t.Secrets[k.Key] = v
		}
	}
	return t
}

// trackerKept says why repo can't have a tracker's tasks, in the page's
// words (the API's are written for a program), "" when it can: agents' work
// on a public repository is public.
func trackerKept(s *Server, ctx context.Context, repo string, spec integration.Spec) string {
	if s.RepoPublic == nil {
		return fmt.Sprintf(trackerUnchecked, repo)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch public, err := s.RepoPublic(ctx, repo); {
	case err != nil:
		return fmt.Sprintf(integrationsPublicNow, repo)
	case public:
		return fmt.Sprintf(trackerPublic, repo, spec.Title)
	}
	return ""
}

// tryTracker tries a tracker's form (trackers.Try) as the integrations API
// runs a test: for an admin, its calls checked, nothing saved. The activity
// log gets what is saved, not what was tried.
func tryTracker(s *Server) func(http.ResponseWriter, *http.Request, integrationCall) {
	return func(w http.ResponseWriter, r *http.Request, c integrationCall) {
		var form trackers.Typed
		if !readBody(w, r, &form) {
			return
		}
		t, ok := c.conn.(connected.Tracker)
		if !ok {
			writeErr(w, http.StatusUnprocessableEntity, c.spec.Title+" holds no tasks to read.")
			return
		}
		g, was, _, ok := keptForTry(s, w, r, c, form.Secrets)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), integrationTestWait)
		defer cancel()
		out := trackers.Try(integration.WithGuard(ctx, g), t, form, was)
		out.Message = hideSecrets(hideSecrets(out.Message, form.Secrets), was.Secrets)
		writeJSON(w, http.StatusOK, out)
	}
}

// keptForTry is what trying a form of c's integration needs: the guard its
// calls are checked against, which logs them for a saved connection (found),
// and what is saved. typed are the secrets in the form. It answers the call
// itself, and ok is false, when it can't be tried.
func keptForTry(s *Server, w http.ResponseWriter, r *http.Request, c integrationCall, typed map[string]string) (g *integration.Guard, was integration.Kept, found, ok bool) {
	for _, v := range typed {
		if msg := checkSecretValue(v); msg != "" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": msg})
			return nil, was, false, false
		}
	}
	conn, found, err := c.db.LevelConnection(r.Context(), c.levelKind(), c.levelID, c.spec.Name)
	if err != nil {
		s.dbProblem(w, c, "read", err)
		return nil, was, false, false
	}
	was.Options = conn.Options
	g = &integration.Guard{Spec: c.spec, Name: c.spec.Title + " for " + c.place(), Test: true, Now: s.Now}
	if found {
		if was.Secrets, err = openSecrets(r.Context(), c.sealer, conn); err != nil && !errors.Is(err, secret.ErrCantOpen) {
			s.dbProblem(w, c, "open secrets", err)
			return nil, was, false, false
		}
		g = levelGuard(s, c.spec, conn, g.Name, "", c.orgKey(), c.repo, "", c.who)
	}
	return g, was, found, true
}

// lookTracker answers what a tracker's form can find as it is filled in: the
// places its key can see, to pick from, and how many tasks are there.
// Nothing is saved.
func lookTracker(s *Server, w http.ResponseWriter, r *http.Request, repo string, spec integration.Spec) {
	form := typedTracker(r, spec)
	form.Look = true
	var look struct {
		Text  string
		Bad   bool
		Place *fieldView
	}
	if look.Text = trackerKept(s, r.Context(), repo, spec); look.Text != "" {
		look.Bad = true
	} else {
		ans := callIntegration(s, r, repo, spec.Name, "POST /try", form, true, access.Connect, tryTracker(s))
		look.Text = cmp.Or(ans.Error, ans.Message)
		look.Bad = look.Text != "" && (ans.OK == nil || !*ans.OK)
		fields := s.integrationFields(spec, &store.Connection{Options: form.Options})
		if fields.askAfterKey(trackerForm(s, spec.Name).Place); len(fields.Late) > 0 {
			place := fields.Late[0]
			if place.Picks = trackers.Choices(ans.Places, place.Value); place.Picks != nil {
				place.Swap, look.Place = true, &place
			}
		}
	}
	if !s.renderHX(w, r, "work", "tracker-look", look) {
		http.Redirect(w, r, repoPath(repo)+"/tasks?open=trackers", http.StatusSeeOther)
	}
}

// trackerForm says how the form of the tracker named asks for its options.
func trackerForm(s *Server, name string) connected.Form {
	if k, ok := s.connectables().Lookup(name); ok {
		if t, ok := k.(connected.Tracker); ok {
			return t.Form()
		}
	}
	return connected.Form{}
}

// connectedSource is the router's source of the tracker named, nil without one.
func connectedSource(s *Server, name string) *connected.Source {
	for _, src := range s.Router.TaskSources {
		if c, ok := src.(*connected.Source); ok && c.Name() == name {
			return c
		}
	}
	return nil
}

// pressTracker is Connect, Save or Disconnect on a tracker's row, through
// the integrations API's own handlers. The form is tried first and saved
// only when its tasks can be read, so a wrong key or name never takes the
// place of a connection that works.
func pressTracker(s *Server, r *http.Request, repo, action string, spec integration.Spec) *trackers.Press {
	p := &trackers.Press{Name: spec.Name}
	fail := func(msg string) *trackers.Press { p.Text, p.Bad = msg, true; return p }
	if action == trackerRemoveAction {
		if ans := callIntegration(s, r, repo, spec.Name, "DELETE", nil, false, access.Connect, s.deleteIntegration); ans.Error != "" {
			return fail(ans.Error)
		}
		p.Text = spec.Title + " is disconnected and its key is deleted. Its tasks aren't handed out any more; an agent already working on one goes on."
		return p
	}
	form := typedTracker(r, spec)
	p.Typed = form.Options
	rows, note := trackerRows(r.Context(), s, repo, nil)
	if note != "" {
		return fail("Nothing was saved. " + note)
	}
	was := slices.IndexFunc(rows, func(x trackers.Row) bool { return x.Name == spec.Name && x.Connected }) >= 0
	if missing := trackers.Missing(spec, was, form.Options, form.Secrets); missing != "" {
		return fail("Nothing was saved: fill in " + missing + " too.")
	}
	if why := trackerKept(s, r.Context(), repo, spec); why != "" {
		return fail("Nothing was saved. " + why)
	}
	tried := callIntegration(s, r, repo, spec.Name, "POST /try", form, true, access.Connect, tryTracker(s))
	if tried.Error != "" || tried.OK == nil || !*tried.OK {
		return fail("Nothing was saved. " + cmp.Or(tried.Error, tried.Message))
	}
	if ans := callIntegration(s, r, repo, spec.Name, "PUT", map[string]any{"options": form.Options, "may_serve": []string{repo}}, true, access.Connect, s.putIntegration); ans.Error != "" {
		return fail("Nothing was saved: " + ans.Error)
	}
	p.Typed = nil // saved: the row shows it
	if len(form.Secrets) > 0 {
		if ans := callIntegration(s, r, repo, spec.Name, "PUT /secret", map[string]any{"secrets": form.Secrets}, true, access.Connect, s.putIntegrationSecret); ans.Error != "" {
			return fail("The settings are saved, but not the key: " + ans.Error)
		}
	}
	if src := connectedSource(s, spec.Name); src != nil {
		src.Seen(repo, tried.Tasks)
	}
	p.Text = "Saved. " + tried.Message
	return p
}

// taskHookKey is the state of repo's webhook secret for the page, read
// without opening it; unknown when it can't be read.
func (s *Server) taskHookKey(ctx context.Context, repo string) (string, time.Time) {
	info, ok := s.TaskHooks.(taskSourcesInfo)
	if !ok || s.TaskHooks == nil {
		return taskHookKeyUnknown, time.Time{}
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskSourcesReadWait))
	defer cancel()
	st, at, err := info.TaskHookSecretInfo(ctx, repo)
	if err != nil {
		s.Log.Warn("where tasks come from: reading whether the webhook has a secret", "repo", repo, "err", err)
		return taskHookKeyUnknown, time.Time{}
	}
	switch st {
	case store.TaskHookSecretMade:
		return taskHookKeyMade, at
	case store.TaskHookSecretNeedsNew:
		return taskHookKeyNew, time.Time{}
	}
	return taskHookKeyNone, time.Time{}
}

// saveTaskSources is a press on one of the rows (saveMerge hands it over,
// with the form read): a source turned on or off, the webhook's secret
// made or rotated, or Test. The page comes back with what it did; a
// secret made is on this answer only (no-store), never in an address.
func (s *Server) saveTaskSources(w http.ResponseWriter, r *http.Request, repo, action string) {
	w.Header().Set("Cache-Control", "no-store")
	// show answers with the page, edit saying what happened on the fold.
	show := func(code int, edit func(v *taskSourcesView)) {
		id := "trackers"
		if action == secretAction || action == sourcesTestAction || action == sourcesAction {
			id = "webhook"
		}
		showOnWork(s, w, r, repo, id, workPress{sources: edit}, code)
	}
	problem := func(code int, msg string) { show(code, func(v *taskSourcesView) { v.Problem = msg }) }
	if action == sourcesTestAction {
		s.testTaskHook(r, repo, show)
		return
	}
	if ok, p := s.mayEdit(r.Context(), r, repo); !ok {
		if p != "" {
			problem(http.StatusServiceUnavailable, p)
			return
		}
		problem(http.StatusForbidden, msgSourcesNotAdmin)
		return
	}
	if !s.settingsReady() {
		problem(http.StatusServiceUnavailable, "Nothing was saved: saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		problem(http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	if action == secretAction {
		s.taskHookSecret(r, repo, show, problem)
		return
	}
	if action == plannerTasksAction {
		savePlannerTasks(s, r, repo, show)
		return
	}
	if action == trackerConnectAction || action == trackerRemoveAction || action == trackerLookAction {
		name := r.PostFormValue("source")
		i := slices.IndexFunc(trackerSpecs(s), func(x integration.Spec) bool { return x.Name == name })
		if i < 0 {
			problem(http.StatusUnprocessableEntity, msgSourcesReload)
			return
		}
		if action == trackerLookAction {
			lookTracker(s, w, r, repo, trackerSpecs(s)[i])
			return
		}
		press := pressTracker(s, r, repo, action, trackerSpecs(s)[i])
		if press.Bad && isHX(r) {
			// Only what went wrong is drawn, over the button, so the form
			// keeps all that was typed, the key too.
			w.Header().Set("HX-Retarget", "#said-"+name)
			w.Header().Set("HX-Reswap", "innerHTML")
			s.renderHX(w, r, "work", "tracker-said", press)
			return
		}
		show(http.StatusOK, func(v *taskSourcesView) { v.Trackers, v.TrackersNote = trackerRows(r.Context(), s, repo, press) })
		return
	}
	name, to := r.PostFormValue("source"), r.PostFormValue("to")
	if (name != config.SourceGitHub && name != config.SourceBuiltin && name != config.SourceHook) || (to != "on" && to != "off") {
		problem(http.StatusUnprocessableEntity, msgSourcesReload)
		return
	}
	on := to == "on"
	switch {
	case on && name == config.SourceHook && !s.taskHookReady():
		problem(http.StatusServiceUnavailable, msgSourcesNoHook)
		return
	case on && name == config.SourceBuiltin && s.ownList() == nil:
		problem(http.StatusServiceUnavailable, msgSourcesNoList)
		return
	}
	sent := r.PostFormValue("v")
	by := s.heldByOf(r)
	type result int
	const (
		saved result = iota
		unchanged
		stale
	)
	var (
		out       result
		was, next settings.Sources
	)
	_, _, err := s.saveHeld(r.Context(), by, repo, func(st *settings.Settings) {
		was = st.SourcesOn()
		next = was
		switch name {
		case config.SourceGitHub:
			next.GitHub = settings.OnlyTrue(on)
		case config.SourceBuiltin:
			next.Builtin = settings.OnlyTrue(on)
		case config.SourceHook:
			next.Hook = settings.OnlyTrue(on)
		}
		switch {
		case next == was:
			out = unchanged // a second click, or the same change made meanwhile
			return
		case sent != sourcesVersion(was):
			out = stale
			return
		}
		out = saved
		n := next
		st.Sources = &n
		st.UpdatedBy, st.UpdatedAt = s.user(r), s.now().UTC()
	})
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, saveErrCode(w, err))
		if !held {
			msg = "Nothing was saved: " + msg
		}
		problem(code, msg)
		return
	case out == stale:
		problem(http.StatusConflict, msgSourcesStale)
		return
	case out == unchanged:
		show(http.StatusOK, func(v *taskSourcesView) { v.Unchanged = true })
		return
	}
	s.Log.Info("settings saved", "repo", repo, "by", s.user(r), "setting", "sources")
	s.addSettingChanged(repo, settingBy(by), []settingMove{{name: "Where tasks come from", was: sourcesWords(was), now: sourcesWords(next)}}, false)
	s.afterSettings(repo)
	savedLine := "Saved: " + sourceTitle(name) + " " + onOffWords(!on) + " → " + onOffWords(on) + "."
	// Turning the webhook on makes its secret when it has none, and shows
	// it on this answer.
	var secret string
	kept, keyProblem := false, ""
	if name == config.SourceHook && on {
		plain, made, err := s.TaskHooks.MakeTaskHookSecret(r.Context(), repo, s.Launch.Sealer, s.now())
		switch {
		case err != nil:
			s.Log.Warn("where tasks come from: making the webhook's secret", "repo", repo, "err", err)
			keyProblem = msgSourcesKeyFailed
		case made:
			secret = plain
			s.addSettingChanged(repo, settingBy(by), []settingMove{{name: "task webhook secret made"}}, false)
		default:
			kept = true
		}
	}
	show(http.StatusOK, func(v *taskSourcesView) {
		v.Saved, v.Secret, v.KeptSecret, v.Problem = savedLine, secret, kept, keyProblem
		if secret != "" {
			v.Key, v.KeyAt = taskHookKeyMade, s.now()
		}
	})
}

// sourceTitle is a source's name on the Saved line.
func sourceTitle(name string) string {
	switch name {
	case config.SourceGitHub:
		return sourceNameGitHub
	case config.SourceBuiltin:
		return sourceNameBuiltin
	}
	return sourceNameHook
}

// taskHookSecret makes the webhook's secret, or rotates it: a secret that
// works (or whose state can't be read) is replaced only once the person
// confirmed, since the old one stops at once. Admin access was checked.
func (s *Server) taskHookSecret(r *http.Request, repo string, show func(int, func(*taskSourcesView)), problem func(int, string)) {
	if !s.taskHookReady() {
		problem(http.StatusServiceUnavailable, msgSourcesNoHook)
		return
	}
	cfg, err := s.repoConfigSaved(r.Context(), repo)
	if settingsStop(err) {
		problem(http.StatusServiceUnavailable, "Nothing was made: Mergepace can't read this repository's settings just now. Try again in a minute.")
		return
	}
	if !cfg.SourceOn(config.SourceHook) {
		problem(http.StatusConflict, msgSourcesKeyOff)
		return
	}
	key, _ := s.taskHookKey(r.Context(), repo)
	works := key == taskHookKeyMade || key == taskHookKeyUnknown
	if works && r.PostFormValue("confirm") != "yes" {
		show(http.StatusOK, func(v *taskSourcesView) { v.AskRotate = true })
		return
	}
	plain, err := s.TaskHooks.RotateTaskHookSecret(r.Context(), repo, s.Launch.Sealer, s.now())
	if err != nil {
		s.Log.Warn("where tasks come from: rotating the webhook's secret", "repo", repo, "err", err)
		problem(http.StatusServiceUnavailable, "Nothing was changed: "+msgSourcesKeyFailed)
		return
	}
	by := s.heldByOf(r)
	what := "task webhook secret made"
	if works {
		what = "task webhook secret rotated"
	}
	s.Log.Info("settings saved", "repo", repo, "by", s.user(r), "setting", "task webhook secret")
	s.addSettingChanged(repo, settingBy(by), []settingMove{{name: what}}, false)
	show(http.StatusOK, func(v *taskSourcesView) {
		v.Secret, v.Key, v.KeyAt = plain, taskHookKeyMade, s.now()
		if works {
			v.Saved = "Saved: a new secret. The old one no longer works."
		}
	})
}

// testTaskHook answers Test: when the webhook's last request Mergepace
// acted on arrived and what it did, from the activity log, or that none
// has arrived. It changes nothing, so anyone who sees the page may ask.
func (s *Server) testTaskHook(r *http.Request, repo string, show func(int, func(*taskSourcesView))) {
	info, ok := s.TaskHooks.(taskSourcesInfo)
	if !ok || s.TaskHooks == nil {
		show(http.StatusServiceUnavailable, func(v *taskSourcesView) { v.Problem = msgSourcesTestFailed })
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), taskSourcesReadWait)
	defer cancel()
	now := s.now()
	e, found, err := info.LastTaskHookChange(ctx, repo, taskHookBy, now.Add(-taskSourcesTestSince))
	if err != nil {
		s.Log.Warn("where tasks come from: reading the webhook's last request", "repo", repo, "err", err)
		show(http.StatusServiceUnavailable, func(v *taskSourcesView) { v.Problem = msgSourcesTestFailed })
		return
	}
	text := "No request has arrived yet."
	if found {
		text = taskHookTestText(e, now)
	}
	show(http.StatusOK, func(v *taskSourcesView) { v.Tested, v.TestText = true, text })
}

// taskHookTestText is Test's answer for e, the webhook's last change, seen
// at now: "The last request arrived 5 minutes ago (Sat Nov 21, 08:55 UTC)
// and added the task LIN-482 "Fix the login page"."
func taskHookTestText(e events.Event, now time.Time) string {
	did := "changed"
	switch e.Kind {
	case events.TaskAdded:
		did = "added"
	case events.TaskRemoved:
		did = "removed"
	}
	ago := agoText(now.Sub(e.At))
	text := "The last request arrived " + ago + " (" + whenText(e.At) + ") and " + did + " the task " + e.Task
	if title := strings.Join(strings.Fields(e.Detail), " "); title != "" {
		text += " “" + title + "”"
	}
	return text + "."
}

// ---- Who writes the planner's tasks (#626) ---------------------------------
//
// docs/design/tasks/README.md, "Mergepace writes the planner's tasks": one
// row under the sources, "Who writes the planner's tasks" · The planner
// (the default, as before) · Mergepace, in <a place>. Only a task source
// that is on and that Mergepace can write in is offered (GitHub issues for
// now, config.PlannerTasksWritable); with one, it is filled in, with
// several the admin picks. It is a level setting (levels.PlannerTasks), so
// it is saved at the repository's level, follows a lock from above, and
// picking a place asks "Looser:" first; on a public repository, or one
// whose visibility can't be read, the line says strangers' text can
// influence what the planner writes. Showing the row reads the database
// only.

// plannerTasksView is the row.
type plannerTasksView struct {
	Repo string
	// Value is the value in force, as Mergepace reads it.
	Value string
	// Places are the places that can be picked: sources that are on and
	// that Mergepace can write in, in the sources' order.
	Places []string
	// Version is the repository's own value's version, sent back with a
	// change: one from a page that is out of date saves nothing.
	Version string
	// CanEdit: the person may change it here; Note says why not, when it
	// isn't "not an admin" (said for the whole fold).
	CanEdit bool
	Note    string
	// Looser, Ask and Confirm: a pick that gets looser asks first.
	Looser       []string
	Ask, Confirm string
	// Saved, Unchanged and Problem are what the last press did.
	Saved     string
	Unchanged bool
	Problem   string
	// InPanel: the answer is drawn in Work's panel, not on Rules.
	InPanel bool
}

// Pressed reports whether the row has something to say about the last press.
func (v *plannerTasksView) Pressed() bool {
	return v != nil && (len(v.Looser) > 0 || v.Saved != "" || v.Unchanged || v.Problem != "")
}

// Title is the value in force, in words.
func (v *plannerTasksView) Title() string { return levels.PlannerTasksTitle(v.Value) }

// Waiting says the place picked is off, so the planner writes its tasks
// until it is on again: Mergepace never picks another place by itself.
func (v *plannerTasksView) Waiting() string {
	if v.Value == config.PlannerTasksPlanner || slices.Contains(v.Places, v.Value) {
		return ""
	}
	return config.PlannerTasksPlaceTitle(v.Value) + " is off, so the planner writes its own tasks until it is on again."
}

// NoPlace is the row's line when no place can be picked.
func (v *plannerTasksView) NoPlace() string {
	return "Mergepace can write them only in GitHub issues: turn that on above to choose it."
}

// The words of the row's answers.
const (
	msgPlannerTasksStale = "Nothing was saved: who writes the planner's tasks changed since you opened the page. The row now shows it as it is; pick again if you still want to."
	msgPlannerTasksOff   = "Nothing was saved: Mergepace writes tasks only in a place tasks come from. Turn GitHub issues on above, then pick it here."
)

// Choices are the row's choices: the planner, then each place.
func (v *plannerTasksView) Choices() *uiChoices {
	ch := &uiChoices{Name: plannerTasksAction, Label: "Who writes the planner's tasks", Items: []uiChoice{{
		Value: config.PlannerTasksPlanner, Title: levels.PlannerTasksTitle(config.PlannerTasksPlanner),
		Line: "The planner opens its own tasks, as it does today.", On: v.Value == config.PlannerTasksPlanner || v.Waiting() != "",
	}}}
	for _, p := range v.Places {
		ch.Items = append(ch.Items, uiChoice{Value: p, Title: levels.PlannerTasksTitle(p),
			Line: "The planner sends each task to Mergepace, which writes it there in one format.", On: v.Value == p})
	}
	return ch
}

// LooserUI is what a looser pick asks first: the "Looser:" lines with Use
// it and Cancel; nil when nothing is asked.
func (v *plannerTasksView) LooserUI() *uiLooser {
	if len(v.Looser) == 0 {
		return nil
	}
	use := uiPostAction("", "/r/"+v.Repo+"/settings/merge", "action", plannerTasksAction, "v", v.Version, "confirm", v.Confirm, plannerTasksAction, v.Ask)
	use.Primary, use.Target = true, "#rules-body"
	say := looser.Of("tasks.planner_tasks")
	if v.InPanel {
		use.Target = "#panel"
		back := repoPath(v.Repo) + "/tasks?open=trackers"
		return uiLooserAsk("planner-tasks-looser", use, &uiAction{Href: back}, v.Looser...).In(say)
	}
	return uiLooserAsk("planner-tasks-looser", use, &uiAction{Href: "/r/" + v.Repo + "/rules#more-tasks"}, v.Looser...).In(say)
}

// plannerTasksPlaces are the places of cfg's sources that are on and that
// Mergepace can write in, in the sources' order.
func plannerTasksPlaces(cfg config.Config) []string {
	var out []string
	for _, name := range []string{config.SourceGitHub, config.SourceBuiltin, config.SourceHook} {
		if config.PlannerTasksWritable(name) && cfg.SourceOn(name) {
			out = append(out, name)
		}
	}
	return out
}

// plannerTasksRead is the setting at repo's level and in force there.
// ok is false when it can't be read, and note says why: no choice is
// shown then (fail closed).
func plannerTasksRead(ctx context.Context, s *Server, repo string) (c *levelCall, res levels.Resolved, note string, ok bool) {
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return nil, levels.Resolved{}, note, false
	}
	return c, eff.Get(levels.PlannerTasks), "", true
}

// plannerTasksInForce is the value in force as Mergepace reads it: not set
// and a value it can't read are the planner.
func plannerTasksInForce(res levels.Resolved) string {
	v, _ := res.Value.(string)
	return config.CleanPlannerTasks(v)
}

// plannerTasksViewFor is the row for repo, cfg the settings in force (for
// the sources), canEdit whether the person may change them.
func plannerTasksViewFor(ctx context.Context, s *Server, repo string, cfg config.Config, canEdit bool) *plannerTasksView {
	v := &plannerTasksView{Repo: repo, Value: config.PlannerTasksPlanner, Places: plannerTasksPlaces(cfg)}
	ctx, cancel := context.WithTimeout(ctx, pageWait(taskSourcesReadWait))
	defer cancel()
	c, res, note, ok := plannerTasksRead(ctx, s, repo)
	if !ok {
		v.Note = note
		return v
	}
	v.Value = plannerTasksInForce(res)
	v.Version = strconv.FormatInt(c.own.Version(levels.PlannerTasks), 10)
	v.CanEdit = canEdit
	if l := res.LockedBy; l != nil && l.Kind != levels.Repo {
		v.CanEdit, v.Note = false, "Set by "+heldPlace(*l)+", so it can't be changed here."
	}
	return v
}

// plannerTasksPublic says whether repo counts as public for the "Looser:"
// line: public, or its visibility can't be read (fail closed).
func plannerTasksPublic(ctx context.Context, s *Server, repo string) bool {
	if s.RepoPublic == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	public, err := s.RepoPublic(ctx, repo)
	return public || err != nil
}

// plannerTasksLooser is the change's "Looser:" lines: the checks' (the
// levels above, the value in force), with the design's line for a place
// said for this repository's visibility.
func plannerTasksLooser(ctx context.Context, s *Server, repo, was, now string, checked []string) []string {
	own := config.PlannerTasksLooser(was, now, false)
	out := slices.DeleteFunc(slices.Clone(checked), func(l string) bool { return slices.Contains(own, l) })
	if len(own) > 0 {
		out = append(config.PlannerTasksLooser(was, now, plannerTasksPublic(ctx, s, repo)), out...)
	}
	return out
}

// savePlannerTasks is a pick on the row (saveTaskSources hands it over,
// with admin access and the settings checked): it saves the value at the
// repository's level, asking first when it gets looser.
func savePlannerTasks(s *Server, r *http.Request, repo string, show func(int, func(*taskSourcesView))) {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	answer := func(code int, edit func(v *plannerTasksView)) {
		show(code, func(v *taskSourcesView) {
			if v.Planner != nil {
				edit(v.Planner)
			}
		})
	}
	fail := func(code int, msg string) { answer(code, func(v *plannerTasksView) { v.Problem = msg }) }
	c, res, note, ok := plannerTasksRead(ctx, s, repo)
	if !ok {
		fail(http.StatusServiceUnavailable, "Nothing was saved. "+note)
		return
	}
	d, _ := levels.Lookup(levels.PlannerTasks)
	if r.PostFormValue("v") != strconv.FormatInt(c.own.Version(d.Setting), 10) {
		fail(http.StatusConflict, msgPlannerTasksStale)
		return
	}
	pick := strings.TrimSpace(r.PostFormValue(plannerTasksAction))
	if !slices.Contains(config.PlannerTasksChoices, pick) {
		fail(http.StatusUnprocessableEntity, msgSourcesReload)
		return
	}
	was := plannerTasksInForce(res)
	if pick == was {
		answer(http.StatusOK, func(v *plannerTasksView) { v.Unchanged = true })
		return
	}
	if pick != config.PlannerTasksPlanner {
		cfg, err := s.repoConfigSaved(ctx, repo)
		if settingsStop(err) {
			fail(http.StatusServiceUnavailable, "Nothing was saved: Mergepace can't read this repository's settings just now. Try again in a minute.")
			return
		}
		if !slices.Contains(plannerTasksPlaces(cfg), pick) {
			fail(http.StatusConflict, msgPlannerTasksOff)
			return
		}
	}
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: pick, Version: c.own.Version(d.Setting)})
	if p != nil {
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	lines := plannerTasksLooser(ctx, s, repo, was, pick, ck.allLooser())
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		answer(http.StatusOK, func(v *plannerTasksView) { v.Looser, v.Ask, v.Confirm = lines, pick, key })
		return
	}
	if p, _ := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", s.user(r), "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", s.user(r), "setting", string(d.Setting))
	s.afterSettings(repo)
	answer(http.StatusOK, func(v *plannerTasksView) {
		v.Saved = "Saved: who writes the planner's tasks: " + levels.PlannerTasksTitle(was) + " → " + levels.PlannerTasksTitle(pick) + "."
	})
}
