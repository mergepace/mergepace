package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/hex"
	"hash/fnv"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/roleruns"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/wspages"
	"github.com/mergepace/mergepace/internal/wording"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The side panels of the lean pages (docs/design/lean/README.md): their
// addresses, the values they show and where each opens. What a panel says is
// worked out in internal/web/panels from internal/featurelist; panelsave.go
// saves it.
//
//	GET  /r/{owner}/{name}/panel/{id}   the panel (htmx), or its page with it
//	POST /r/{owner}/{name}/panel/{id}   saves what it asks
//	GET, POST /w/{owner}/panel/{id}     the same for a workspace
//	GET  /settings/panel/{id}           a panel about the person
//
// A page opens with a panel at ?open={id} (addressedPanel).

// panelSpot is what a panel is about: a repository, a workspace (its code
// account's login, and the page's address), or with neither the person.
// from is the repository Settings was opened from, for a panel about the
// person: its page stays that one's.
type panelSpot struct {
	repo, owner, base, from string
	// company: the session signed in only through a company, so it opens
	// its account's panels and nothing else.
	company bool
	// empty is a workspace with no connected account: it has no settings,
	// only itself (noCodePanels).
	empty bool
}

// todaysPages are the addresses of the pages under a repository or a
// workspace.
var todaysPages = map[featurelist.Page]string{
	featurelist.Today: "/today", featurelist.Work: "/tasks", featurelist.Agents: "/agents", featurelist.Knowledge: "/knowledge", featurelist.Merging: "/merging", featurelist.Report: "/report",
	featurelist.Home: "", featurelist.Defaults: "/defaults", featurelist.People: "/people", featurelist.Workspace: "/settings",
	featurelist.WorkspaceKnowledge: "/knowledge", featurelist.Repository: "/setup",
}

// todaysPlaces are where a feature is done while its panel only says what it
// is: a link after the repository's or the workspace's address (or a whole
// address), and its label. The task that builds a panel takes its line out.
var todaysPlaces = map[string]struct{ at, label string }{
	"report": {"/report", "See the Report"},
	"task":   {"/tasks?add=1", "Add a task"},
}

// panelNames are the names the feature list leaves to the adapters.
func (v *panelValues) Names() featurelist.Names {
	var tools []string
	for _, spec := range trackerSpecs(v.s) {
		tools = append(tools, spec.Title)
	}
	if len(tools) == 0 {
		tools = []string{"another tool"}
	}
	host := hostName
	if own := hostInfo(v.s.Router, v.sp.repo); own != nil {
		host = own.Title
	}
	return featurelist.Names{Host: host, HostKey: config.SourceGitHub, Trackers: wording.OrList(tools)}
}

// panelRoutes adds the panels of repositories and the person;
// workspacePanelRoutes a workspace's, on the mux its addresses go through.
func panelRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("GET /r/{owner}/{name}/panel/{id}", s.ui(panelShow(s)))
	mux.Handle("POST /r/{owner}/{name}/panel/{id}", s.settingsUI(panelPost(s, mux)))
	mux.Handle("GET /settings/panel/{id}", s.accountUI(panelShow(s)))
}

func workspacePanelRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("GET /w/{owner}/panel/{id}", s.orgUI(panelShow(s)))
	mux.Handle("POST /w/{owner}/panel/{id}", s.settingsUI(panelPost(s, mux)))
	mux.Handle("GET /w/{owner}/several", s.orgUI(severalList(s)))
	mux.Handle("POST /w/{owner}/several", s.settingsUI(severalPress(s)))
}

// panelSpotOf is the spot of a panel's own address, having checked that the
// person may open it; when not it has answered.
func panelSpotOf(s *Server, w http.ResponseWriter, r *http.Request) (panelSpot, bool) {
	switch {
	case r.PathValue("name") != "":
		repo, ok := s.pathRepo(w, r)
		return panelSpot{repo: repo, base: repoPath(repo)}, ok
	case r.PathValue("owner") != "":
		sp, ok := workspaceSpot(s, r)
		if !ok {
			http.Error(w, "There's no workspace at this address that you can open.", http.StatusNotFound)
		}
		return sp, ok
	}
	return panelSpot{from: s.settingsRepo(r), company: s.companyOnly(r)}, true
}

// workspaceSpot is the workspace r's address is about, at its own address;
// ok is false for one the person can't see.
func workspaceSpot(s *Server, r *http.Request) (panelSpot, bool) {
	if mo := noCodeOrgOf(r); mo != nil {
		return panelSpot{owner: mo.org.Slug, base: workspaceSlugPath(mo.org.Slug), empty: true}, true
	}
	owner := s.ownerSeen(r, r.PathValue("owner"))
	o, _ := r.Context().Value(workspaceAtKey{}).(workspaces.Workspace)
	return panelSpot{owner: owner, base: orgPageOf(o.Slug, owner)}, owner != ""
}

// feature finds id among the features with a panel at sp. A workspace's
// panels are its own pages' and, as its defaults, every feature that saves a
// setting.
func (sp panelSpot) feature(ctx context.Context, s *Server, id string) (featurelist.Feature, bool) {
	f, ok := featureAt(id)
	if !ok || !panelOffered(ctx, s, sp, f) || sp.empty && !slices.Contains(noCodePanels, id) {
		return featurelist.Feature{}, false
	}
	if f.ID == "errors" && !errorsOffered(s, sp) { // the tool alone: nothing to choose
		f.Asks, f.Switch, f.Line = nil, "", "This server doesn't make tasks from errors. A tool is still connected."
	}
	switch f.Page {
	case featurelist.Home, featurelist.Defaults, featurelist.WorkspaceKnowledge, featurelist.People, featurelist.Workspace:
		return f, sp.owner != ""
	case featurelist.Repository:
		return f, sp.repo != ""
	case featurelist.Settings:
		switch {
		case sp.company && f.ID == "told":
			return f, false
		}
		return f, sp.owner == "" && sp.repo == ""
	case featurelist.Cases, featurelist.Needs:
		return f, false
	}
	return f, sp.repo != "" || sp.owner != "" && savesSetting(f)
}

// savesSetting reports whether f changes a setting a workspace holds, whole or
// a part of one (the fewest agents at once).
func savesSetting(f featurelist.Feature) bool {
	return len(f.Settings) > 0 || slices.ContainsFunc(f.Asks, func(a featurelist.Ask) bool { _, ok := panels.SettingOf(a.Key); return ok })
}

// errorsOffered reports whether this server offers errors from an app at sp
// (config.AppErrorsOffered).
func errorsOffered(s *Server, sp panelSpot) bool {
	owner := sp.owner
	if sp.repo != "" {
		owner, _, _ = strings.Cut(sp.repo, "/")
	}
	return s.Config.AppErrorsOffered(owner)
}

// panelOffered leaves out what this server doesn't offer here: errors from an
// app, but for a tool that is connected already, to be seen and removed.
func panelOffered(ctx context.Context, s *Server, sp panelSpot, f featurelist.Feature) bool {
	if f.ID == "notests" {
		return noTestsOffered(ctx, s, sp)
	}
	if f.ID == "errors" || f.Of == "errors" {
		return errorsOffered(s, sp) || f.ID == "errors" && errorToolConnected(ctx, s, sp.repo)
	}
	return true
}

// page is the address of the page that holds f at sp, without a query.
func (sp panelSpot) page(f featurelist.Feature) string {
	switch {
	case f.Page == featurelist.Settings:
		return "/settings"
	case sp.owner != "" && savesSetting(f):
		if wspages.OnKnowledge(f.ID) {
			return sp.base + todaysPages[featurelist.WorkspaceKnowledge]
		}
		return sp.base + todaysPages[featurelist.Defaults]
	}
	return sp.base + todaysPages[f.Page]
}

// at are the addresses of f's panel.
func (sp panelSpot) at(f featurelist.Feature) panels.Page {
	base := sp.base
	if base == "" {
		base = "/settings"
	}
	closed := sp.page(f)
	open := closed + "?open="
	if repo := cmp.Or(sp.repo, sp.from); f.Page == featurelist.Settings && repo != "" {
		closed += "?repo=" + repo
		open = closed + "&open="
	}
	panel := func(id string) string { return base + "/panel/" + id }
	return panels.Page{Post: panel(f.ID), Self: panel(f.ID), Close: closed, Panel: panel, Open: func(id string) string { return open + id }}
}

// panelShow is a panel's GET: the panel for htmx, else its page with the
// panel open.
func panelShow(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp, ok := panelSpotOf(s, w, r)
		if !ok {
			return
		}
		f, ok := sp.feature(r.Context(), s, r.PathValue("id"))
		if !ok {
			http.Error(w, "There's nothing by that name here. Close it and open it again from its page.", http.StatusNotFound)
			return
		}
		if !isHX(r) {
			to := sp.at(f).Open(f.ID)
			if f.Page == featurelist.Report {
				to = reportPanelAt(sp, f, s.days(r, sp.repo)).Open(f.ID)
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		res, _ := r.Context().Value(panelResultKey{}).(panels.Result)
		renderPanel(s, w, r, sp, f, res)
	}
}

func renderPanel(s *Server, w http.ResponseWriter, r *http.Request, sp panelSpot, f featurelist.Feature, res panels.Result) {
	p := buildPanel(s, r, sp, f, res)
	if res.Saved != "" && p.Row != nil {
		row := p.Row
		row.Swap = true
	} else {
		p.Row = nil
	}
	if res.Saved != "" && f.ID == "mylist" { // Work's head offers "Add a task", or stops
		w.Header().Set("HX-Trigger", "mp:tasklist")
	}
	s.renderHX(w, r, "repo", "mp-panel", p)
}

// panelResultKey holds what a press left for the panel a page is drawn with
// (a browser without script), or for the panel shown again after a press on
// one of today's own addresses (panelAnswers).
type panelResultKey struct{}

// addressedPanel is the panel the address of a page names (?open=), for the
// page d is drawn for; nil when it names none, or one of another page. Those
// who may not open the page never get here with its repository.
func addressedPanel(s *Server, r *http.Request, d pageData) *ui.Panel {
	id, posted := r.URL.Query().Get("open"), d.Level != nil && d.Level.Open != ""
	if posted { // a post answers with its panel open, whatever its address
		id = d.Level.Open
	}
	if id == "" && r.URL.Query().Get("away") == "1" { // the panel's old address
		id = "away"
	}
	if p := addressedTask(s, r, d, id); p != nil {
		return p
	}
	f, ok := featureAt(id)
	if !ok || r.Method != http.MethodGet && !posted || d.Error != "" || d.Checking != "" {
		return nil
	}
	var sp panelSpot
	here := r.URL.Path
	switch {
	case strings.HasPrefix(r.URL.Path, "/r/") && validRepo(d.Repo):
		sp = panelSpot{repo: d.Repo, base: repoPath(d.Repo)}
	case strings.HasPrefix(r.URL.Path, "/w/") && d.Level != nil:
		if sp, ok = workspaceSpot(s, r); !ok {
			return nil
		}
		here = sp.base + strings.TrimPrefix(here, "/w/"+r.PathValue("owner"))
		r = withLevelPage(r, d.Level)
	case r.URL.Path == "/settings":
		sp = panelSpot{from: d.Repo, company: s.companyOnly(r)} // the page asked who may see it
	}
	if f, ok = sp.feature(r.Context(), s, id); !ok || !posted && !strings.EqualFold(sp.page(f), here) {
		return nil
	}
	res, pressed := r.Context().Value(panelResultKey{}).(panels.Result)
	if !pressed {
		res = panelSaved(r, sp.at(f).Self)
	}
	p := buildPanel(s, r, sp, f, res)
	p.Row = nil
	return p
}

// buildPanel is f's panel at sp for the person on r, after a press left res.
func buildPanel(s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, res panels.Result) *ui.Panel {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	r = r.WithContext(ctx) // whatever reads by the request keeps to the panel's time
	v := readPanelValues(ctx, s, r, sp)
	at := sp.at(f)
	look := panels.Look{Values: v, Page: at, Result: res}
	if len(f.Asks) > 0 {
		look.Locked = v.locked(ctx, r)
	}
	p := panels.Build(f, look)
	if f.ID == "budget" && look.Locked != "" && v.c != nil && !v.usageSeen() {
		p.Locked += " " + budgetHiddenText
	}
	row := panels.Row(f, v, at)
	workRow(v, f, &row)
	didRow(v, f, &row)
	p.Row = &row
	if f.ID == "eng" { // every rare value of the app has its place here too
		p.RareTitle = "Every rare value"
		for _, x := range featurelist.All() {
			if x.Of != "" && x.Of != f.ID && panelOffered(ctx, s, sp, x) {
				p.Rare = append(p.Rare, panels.Row(x, v, at))
			}
		}
	}
	if _, ok := sp.feature(ctx, s, f.Of); !ok {
		p.Back = nil
	}
	p.Rare = slices.DeleteFunc(p.Rare, func(row ui.Row) bool {
		_, ok := sp.feature(ctx, s, strings.TrimPrefix(row.ID, "feature-"))
		return !ok
	})
	for _, id := range f.Holds {
		if held, ok := sp.feature(ctx, s, id); ok {
			p.Rows = append(p.Rows, linkRow(panels.Row(held, v, at)))
		}
	}
	switch {
	case sp.owner != "":
		workspacePanel(ctx, s, r, sp, f, v, at, p)
	case f.Page == featurelist.Agents && sp.repo != "":
		agentsPanel(ctx, s, r, sp, f, res, p)
	case f.Page == featurelist.Knowledge && sp.repo != "":
		knowledgePanel(ctx, s, r, sp, f, v, at, res, p)
	case f.Page == featurelist.Merging && sp.repo != "":
		mergingPanel(ctx, s, r, f, v, p)
	case f.Page == featurelist.Report && sp.repo != "":
		reportPanel(s, r.WithContext(ctx), v, f, p)
	case f.ID == "pause":
		pausePanel(ctx, s, r, sp, p)
	case f.ID == "away":
		awayPanel(ctx, s, r, sp, p)
	case sp.repo != "" && (f.ID == "trackers" || f.ID == "webhook"):
		sourcesPanel(ctx, s, r, v, p)
	case sp.repo != "" && f.ID == "z_first":
		firstPanel(ctx, s, r, v, p)
	case sp.repo != "" && f.ID == "errors":
		addCost(p, errorsEstimate(s, ctx, sp.repo))
		// The tool that sends them, read behind the panel (integrations.go, webhookTool).
		p.Body = webhookCardLoading(s, &errorTool, sp.repo)
	case f.Page == featurelist.Settings || f.Page == featurelist.Repository:
		settingsPanel(ctx, s, r, sp, f, at, p)
	case sp.repo != "" && f.Page == featurelist.Work:
		workSays(ctx, s, v, f.ID, p)
	}
	if sp.repo != "" && f.ID == "z_sees" && !orgAdminKnown(s, r, sp.repo) {
		panelLive(s, r, at.Panel(f.ID), p)
	}
	if sp.repo != "" && f.ID == "z_ptasks" && v.problem == "" {
		plannerSays(ctx, s, v, p)
	}
	if f.Confirm != "" && f.Page != featurelist.Settings && p.Locked == "" {
		if name := confirmName(s, r, sp.owner, f); name != "" {
			p.Fields = append(p.Fields, ui.PanelField{Name: confirmFields[f.Confirm].field, Label: "Type " + name + " to delete it"})
			p.Save = &ui.Action{Label: "Delete it", Post: sp.base + confirmFields[f.Confirm].post, Fields: []ui.Field{{Name: panelField, Value: at.Self}}}
		}
	}
	if res.Saved != "" && (f.ID == "pause" || f.ID == "away") {
		headBehind(s, r, sp.repo, p)
	}
	to, ok := todaysPlaces[f.ID]
	if ok && p.Looser == nil {
		link := &ui.Action{Label: to.label, Href: to.at}
		if sp.repo != "" || sp.owner != "" {
			link.Href = sp.base + to.at
		}
		if p.Save == nil {
			link.Danger = f.Final
			p.Save, p.Final = link, false
		} else if p.Second == nil {
			p.Second = link
		}
	}
	return p
}

// linkRow is a feature's row as a line of a panel's list.
func linkRow(row ui.Row) ui.Row {
	return ui.Row{Title: row.Title, Line: row.Line, Value: row.Value, Action: &ui.Action{Label: "Open", Aria: "Open " + row.Title, Href: row.Href, Get: row.Panel, Target: "#panel"}}
}

// confirmFields are the delete forms that ask for a name (Feature.Confirm):
// the address they post to, after the workspace's, and the field the name
// goes in. The handlers check the name again.
var confirmFields = map[string]struct{ post, field string }{
	"account":   {"/account/delete", "confirm"},
	"workspace": {"/delete", "name"},
}

// confirmName is the name to type before f deletes something: the person's
// or the workspace's; "" when it can't be told, and nothing is offered then.
func confirmName(s *Server, r *http.Request, owner string, f featurelist.Feature) string {
	if f.Confirm == "account" {
		who, ok := s.accountWho(r)
		if !ok {
			return ""
		}
		if who.companyOnly() { // named by its sign-in
			v := &accountView{}
			s.methodsOn(r, who, v, false)
			return v.Login
		}
		return who.Login
	}
	if mo := noCodeOrgOf(r); mo != nil {
		return mo.org.Name
	}
	c, _, state, missing := s.readLevelPageCall(r.Context(), r, levelSpot{owner: owner})
	if c == nil || state != nil || missing {
		return ""
	}
	mo := s.levelWorkspaceOf(r.Context(), c)
	if mo == nil {
		return ""
	}
	return mo.org.Name
}

// panelField is the hidden field that names the panel a form of a panel is
// in, when it posts to an address of its own.
const panelField = "panel"

// panelAddress is a panel's own address.
var panelAddress = regexp.MustCompile(`^(/r/[A-Za-z0-9._-]+/[A-Za-z0-9._-]+|/w/[A-Za-z0-9._-]+|/settings)/panel/[a-z0-9_]+$`)

// panelAnswers lets a panel post to the addresses that already save one thing
// safely (pause, a decision, delete). The handler runs as it does for a
// browser without script, with every check it makes; its answer then shows in
// the panel: what it refused, in its words, or the panel as it is now. A whole
// page (a question of its own) takes the place of the page, and a way on
// elsewhere is followed.
func panelAnswers(s *Server, mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !isHX(r) || r.Header.Get("HX-Target") != "panel" || panelAddress.MatchString(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		self := r.PostFormValue(panelField)
		if !panelAddress.MatchString(self) {
			mux.ServeHTTP(w, r)
			return
		}
		show := func(res panels.Result) {
			again := r.Clone(context.WithValue(r.Context(), panelResultKey{}, res))
			again.Method, again.Body, again.ContentLength = http.MethodGet, http.NoBody, 0
			again.Form, again.PostForm = nil, nil
			again.URL, again.RequestURI = &url.URL{Path: self}, self
			mux.ServeHTTP(w, again)
		}
		base, id, _ := strings.Cut(self, "/panel/")
		f, _ := featurelist.ByID(id)
		plain := r.Clone(context.WithValue(r.Context(), panelPressKey{}, true))
		for name := range plain.Header {
			if strings.HasPrefix(name, "Hx-") {
				plain.Header.Del(name)
			}
		}
		rec := &panelRecorder{page: w, header: http.Header{}}
		mux.ServeHTTP(rec, plain)
		if rec.through {
			return
		}
		for _, name := range []string{"Set-Cookie", "Retry-After", "HX-Trigger"} {
			for _, v := range rec.header.Values(name) {
				w.Header().Add(name, v)
			}
		}
		res := panels.Result{}
		switch to := rec.header.Get("Location"); {
		case rec.code >= 300 && rec.code < 400:
			if !panelDone(base, strings.TrimPrefix(r.URL.Path, base), to) {
				w.Header().Set("HX-Redirect", to)
				w.WriteHeader(http.StatusOK)
				return
			}
			res.Saved, res.Did = f.Name, pauseDid[strings.TrimPrefix(r.URL.Path, base)]
		default:
			res.Problem = rec.refusal("Reload the page to see how it is now.")
			if q, err := url.ParseQuery(rec.header.Get(pauseAskFields)); err == nil && len(q) > 0 {
				ask := &pauseAsk{Button: rec.header.Get(pauseAskButton), Fields: q}
				r = r.WithContext(context.WithValue(r.Context(), pauseAskKey{}, ask))
			}
		}
		show(res)
	})
}

// pauseDid is what the panel Pause says after each of its presses.
var pauseDid = map[string]string{"/pause": "Paused", "/resume": "Resumed"}

// panelPressKey marks the run of a handler whose answer shows in the panel
// (panelAnswers): what it refuses is a line of text, not a page of its own.
type panelPressKey struct{}

// typeName is what a delete says when the name typed isn't name: in the panel,
// which says what goes, only what to type; elsewhere is what its page says.
func typeName(r *http.Request, name, elsewhere string) string {
	if pressedInPanel(r) {
		return "Type " + name + " to go on."
	}
	return elsewhere
}

func pressedInPanel(r *http.Request) bool { return r.Context().Value(panelPressKey{}) != nil }

// panelDoneAt are the redirects that say a press of a panel did what it
// says: the action, after the repository's or the workspace's address, and
// where its handler sends the browser then, after the same address. Any other
// redirect (a new sign-in first, a page with a question) is followed.
var panelDoneAt = map[string]string{"/pause": "", "/resume": "", "/away": "", "/away/end": "", "/away/use": "", "/agents/accept": "", "/agents/only-known": "?" + seenOpenQuery + "#agents-seen"}

func panelDone(base, action, to string) bool {
	done, ok := panelDoneAt[action]
	return ok && to == base+done
}

// panelSavedCookie keeps, for the next page only, what a save without script
// did. It is a cookie and not the address, so no link can say something was
// saved or offer an Undo of its own.
const panelSavedCookie = "mergepace_panel_saved"

func keepPanelSaved(s *Server, w http.ResponseWriter, self string, res panels.Result) {
	if res.Saved == "" {
		return
	}
	v := url.Values{"at": {self}, "saved": {res.Saved}, "undo": {res.Undo}}.Encode()
	if len(v) > 2900 { // more than a cookie holds: it says what was saved, without Undo
		v = url.Values{"at": {self}, "saved": {res.Saved}}.Encode()
	}
	http.SetCookie(w, &http.Cookie{Name: panelSavedCookie, Value: base64.RawURLEncoding.EncodeToString([]byte(v)), Path: "/", MaxAge: 20,
		HttpOnly: true, Secure: s.Auth != nil && s.Auth.Secure(), SameSite: http.SameSiteLaxMode})
}

// panelSaved is what the last save without script did, when it was the panel
// at self.
func panelSaved(r *http.Request, self string) (res panels.Result) {
	c, err := r.Cookie(panelSavedCookie)
	if err != nil {
		return res
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return res
	}
	if v, err := url.ParseQuery(string(raw)); err == nil && v.Get("at") == self {
		res.Saved, res.Undo = v.Get("saved"), v.Get("undo")
	}
	return res
}

// panelRecorder keeps a handler's short answer or way on instead of sending
// it. A whole page goes straight through to page, with its code, and takes the
// place of the page the panel is on.
type panelRecorder struct {
	page    http.ResponseWriter
	header  http.Header
	code    int
	through bool
	body    bytes.Buffer
}

// refusal is what the handler refused, in its words. An answer that is no such
// words (nothing, data, or a yes no panel knows) can't be shown, and is never
// taken for done: then it says so, with what to do next.
func (k *panelRecorder) refusal(next string) string {
	if k.code >= 400 && strings.HasPrefix(k.header.Get("Content-Type"), "text/plain") {
		if said := strings.TrimSpace(k.body.String()); said != "" {
			return said
		}
	}
	return "That didn't work, and Mergepace can't say why here. " + next
}

func (k *panelRecorder) Header() http.Header { return k.header }

func (k *panelRecorder) WriteHeader(code int) {
	if k.code != 0 {
		return
	}
	k.code = code
	if code >= 300 && code < 400 || !strings.HasPrefix(k.header.Get("Content-Type"), "text/html") {
		return
	}
	k.through = true
	h := k.page.Header()
	for name, v := range k.header {
		h[name] = v
	}
	h.Set("Cache-Control", "no-store")
	h.Set("HX-Retarget", "body")
	h.Set("HX-Reswap", "innerHTML show:window:top")
	k.page.WriteHeader(code)
}

func (k *panelRecorder) Write(b []byte) (int, error) {
	if k.code == 0 {
		if k.header.Get("Content-Type") == "" {
			k.header.Set("Content-Type", http.DetectContentType(b))
		}
		k.WriteHeader(http.StatusOK)
	}
	if k.through {
		return k.page.Write(b)
	}
	return k.body.Write(b)
}

// panelValues are the values in force at a spot (panels.Values). With
// settings at levels on, c is the level read and eff what is in force there;
// without, everything comes from the repository's saved settings st.
type panelValues struct {
	// byGrant: only a role given in Mergepace lets the person change
	// something here, so what such a role can't change is shown closed
	// (locked works it out).
	byGrant bool
	s       *Server
	r       *http.Request
	ctx     context.Context
	sp      panelSpot
	c       *levelCall
	eff     levels.Effective
	st      settings.Settings
	base    config.Config
	// problem says why the values can't be read, or be changed here.
	problem string
	// unread: the values couldn't be read, so none may be shown as picked.
	unread bool
	// runs are what each role did, read with the first row that says it.
	runs     roleruns.Counts
	runsRead bool
}

// RoleRunStore is the database that counts what each role did
// (store.DB.RoleRuns); without one no row says a count.
type RoleRunStore interface {
	RoleRuns(ctx context.Context, repo string, since time.Time) (map[string]int, error)
}

// didRow adds to the row of a feature that is a role what it did in the last
// days, from the saved starts. With nothing saved, or while it can't be read,
// the row says nothing about it. Call it after panels.Row.
func didRow(v *panelValues, f featurelist.Feature, row *ui.Row) {
	if f.Page != featurelist.Agents || v.sp.repo == "" {
		return
	}
	if !v.runsRead {
		v.runsRead = true
		if st, ok := v.s.Launch.Store.(RoleRunStore); ok {
			got, err := roleruns.Read(v.ctx, st, v.sp.repo, v.s.Now())
			if err != nil {
				v.s.Log.Warn("what each role did", "repo", v.sp.repo, "err", err)
			}
			v.runs = got
		}
	}
	row.Line = v.runs.Line(f.ID, row.Line)
}

func readPanelValues(ctx context.Context, s *Server, r *http.Request, sp panelSpot) *panelValues {
	v := &panelValues{s: s, r: r, ctx: ctx, sp: sp, base: s.Config}
	switch {
	case sp.repo == "" && sp.owner == "", sp.empty:
		return v
	case s.Settings != nil:
		v.base = s.Settings.Base
	}
	if sp.repo != "" {
		v.st = settings.From(sp.repo, v.base)
		if s.Settings == nil {
			v.problem = "This server keeps no repository settings, so nothing can be changed here. Whoever runs it sets up the database."
		} else if !s.settingsReady() {
			v.problem, v.unread = "Saved settings are still loading. Try again in a minute.", true
		} else if st, _, err := s.editChecked(ctx, sp.repo); editStop(err) {
			v.problem, v.unread = upperFirst(err.Error()), true
		} else if err == nil {
			v.st = st
		}
	}
	if !s.levelsOn(ctx) {
		if sp.owner != "" {
			v.problem = levelsPageOffText
		}
		return v
	}
	if sp.repo != "" {
		v.c = s.undoCall(ctx, r, sp.repo)
	} else if over := levelPageOver(r); over != nil {
		v.c = over.at.c
	} else {
		c, _, state, missing := s.readLevelPageCall(ctx, r, levelSpot{owner: sp.owner})
		if !missing && state == nil {
			v.c = c
		}
	}
	const unread = "Mergepace can't read the settings here just now. Try again in a minute."
	if v.c == nil {
		v.problem, v.unread = unread, true
		return v
	}
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(v.c), server)
	if err != nil {
		v.problem, v.unread = unread, true
		v.c = nil
		return v
	}
	v.eff = eff
	return v
}

// locked says why the person on r can't change anything here, "" when they
// can. It may use an answer a few minutes old: every save asks again.
func (v *panelValues) locked(ctx context.Context, r *http.Request) string {
	if v.problem != "" {
		return v.problem
	}
	target := levelTarget{Kind: levels.Repo, Repo: v.sp.repo}
	if v.c != nil {
		target = v.c.target
	}
	ed := v.s.canEditLevel(ctx, r, target, false)
	switch {
	case ed.OK:
		return ""
	case v.sp.owner != "" && v.c != nil && v.s.stricterByGrant(ctx, r, v.c):
		v.byGrant = true
		return ""
	case ed.Why != "":
		return ed.Why
	case v.sp.repo != "":
		return "Only the repository's admins can change this. Ask one of them."
	}
	return levelWorkspaceNote
}

func (v *panelValues) Codec() panels.Codec {
	clock := clockOf(v.r, v.s.now())
	if zone, ok := v.r.Context().Value(hoursZoneKey{}).(*time.Location); ok {
		clock.Zone = zone
	}
	var files panels.Files
	if v.sp.repo != "" {
		files = keptRepoFiles(v.s, v.sp.repo)
	}
	return panels.Codec{Clock: clock, Files: files,
		Answer: func(p mergerule.Policy) string { name, _ := answerOf(p); return name },
		Careful: func(name string, p mergerule.Policy) mergerule.Policy {
			if !slices.Contains(answerNames, name) {
				return p
			}
			// A level says nothing about who reads risky files: that stays as
			// it is. Rules of the repository's own say it in no one place, so
			// there the level's own reader counts, as a pick on Rules does.
			then, keep := panels.Risky(p)
			agent := false
			if !keep && v.sp.repo != "" && v.s.Settings != nil {
				agent, _ = riskyReader(v.s, v.ctx, v.sp.repo, name, v.rulesBase())
			}
			next, _ := answerPolicy(name, p, nil, agent)
			if _, plain := panels.Risky(next); keep && plain {
				next = panels.WithRisky(next, then)
			}
			next.Queue = p.Queue
			return next
		}}
}

// aboveText is the words of the value that counts once this level's own value
// of set is gone, for "Back to the default (...)"; "" when it can't be worked
// out (the button then names no value).
func (v *panelValues) aboveText(key string, set levels.Setting) string {
	if v.c.ref.Kind == levels.Repo {
		return ""
	}
	ch := chainTo(v.c)
	drop := func(l *levels.Level) *levels.Level {
		if l == nil {
			return nil
		}
		cp := levels.Level{Ref: l.Ref, Settings: make(map[levels.Setting]levels.Entry, len(l.Settings))}
		for k, e := range l.Settings {
			cp.Settings[k] = e
		}
		if e, ok := cp.Settings[set]; ok {
			e.Value, e.Lock = nil, levels.Open
			cp.Settings[set] = e
		}
		return &cp
	}
	switch v.c.ref.Kind {
	case levels.Repo:
		ch.Repo = drop(ch.Repo)
	default:
		ch.Org = drop(ch.Org)
	}
	server, _ := v.s.serverLevel()
	eff, err := levels.Resolve(ch, server)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v.Codec().Text(key, eff.Get(set).Value))
}

// rulesBase is the base the repository's own rules are over (Server.rulesBase),
// or the server's when that can't be read.
func (v *panelValues) rulesBase() config.Config {
	if b, err := v.s.rulesBase(v.ctx, v.sp.repo); err == nil {
		return b
	}
	return v.base
}

// Value is the value of a feature's key. One that can't be read shows no
// choice as picked: the default would read as somebody's own.
func (v *panelValues) Value(key string) panels.Value {
	if v.unread {
		return panels.Value{Locked: "Can't be read just now", Hidden: true}
	}
	set, isSetting := panels.SettingOf(key)
	if !isSetting {
		return v.kept(key)
	}
	out := panels.Value{}
	d, _ := levels.Lookup(set)
	switch {
	case v.c != nil:
		res := v.eff.Get(set)
		mine := v.c.own.Level.Settings[set]
		out.V, out.Changed = res.Value, mine.IsSet()
		if set == levels.UsageBudgets { // budgets add up: a panel changes this level's own
			out.V = mine.Value
			if bs, _ := mine.Value.(settings.Budgets); len(bs) > 0 && !panels.SimpleBudget(bs[0]) {
				out.Locked, out.Kept = budgetOwnText, true
			}
			if !v.usageSeen() { // "Who sees usage": a budget's amounts are usage
				return panels.Value{Locked: budgetHiddenText, Hidden: true, Version: out.Version}
			}
		}
		if out.Changed && ownLock(v.c, set) == levels.Open { // a lock needs a value to hold
			out.Above = "this server's value"
			if v.c.ref.Kind == levels.Repo && (mine.Workspace != nil || v.c.chain.Org != nil && v.c.chain.Org.Level.Settings[set].IsSet()) {
				out.Above = "the workspace's value"
			}
			if out.Above == "this server's value" {
				out.AboveText = v.aboveText(key, set)
			}
		}
		out.Version = strconv.FormatInt(v.c.own.Version(set), 10)
		if l := res.LockedBy; l != nil && l.Kind != v.c.ref.Kind {
			out.Locked, out.Kept = heldLockedText(d, *l), false
		} else if v.byGrant && !grantSetting(d) {
			out.Locked, out.Kept = grantProblem(grantNeedsRoleText, codeHostRoleWho(v.c)).detail, false
		}
	case v.sp.repo != "":
		now, ok := levels.ValueNow(v.st, v.base, set)
		if ok {
			out.V = now
		} else if server, _ := v.s.serverLevel(); server.Settings[set].IsSet() {
			out.V = server.Settings[set].Value
		}
		out.Version = shortHash(v.Codec().Text(key, out.V))
		if _, can := panels.SetSetting(v.st, v.base, set, out.V); !can {
			out.Locked = d.Name + " needs settings saved at levels, which this server doesn't have on yet. Whoever runs it sets that up."
		}
	}
	switch key {
	case "merge.queue":
		out.Locked = "You can see this here, but for now it can only be changed through the API."
	case "kinds":
		if v.sp.repo == "" { // a repository's has panels of its own (kindspanel.go)
			out.Locked = "You can see this here, but for now it can only be changed through the API."
		}
	case "ci.rerun_failed_on_main":
		if a, kept := v.s.statusIssue.getAlerts(v.sp.repo); kept && a.RerunFailedOnMain {
			out.V, out.Locked = true, "The repository's settings file turns it on. Change it there."
		} else if on, _ := out.V.(bool); !on && v.sp.repo != "" && v.s.rerunDefaultShown(v.ctx, v.sp.repo, key) {
			out.V = true // on by Mergepace's default (#1918); off saves the repository's own off
		}
	}
	return out
}

// usageSeen reports whether the person may see the amounts of the budgets set
// here.
func (v *panelValues) usageSeen() bool {
	if v.sp.repo != "" {
		return v.s.canEditLevel(v.ctx, v.r, levelTarget{Kind: levels.Repo, Repo: v.sp.repo}, false).OK || v.s.usageShown(v.r, v.sp.repo)
	}
	over := levelPageOver(v.r)
	if over == nil {
		return v.s.canEditLevel(v.ctx, v.r, v.c.target, false).OK || v.s.levelUsageShown(v.r, v.c, v.s.orgPageRepos(v.ctx, v.r, v.c))
	}
	return over.CanEdit || v.s.levelUsageShown(v.r, v.c, over.at.repos)
}

// kept is the value of a key that is no setting at levels.
func (v *panelValues) kept(key string) panels.Value {
	if v.sp.repo == "" {
		return panels.Value{Locked: "Each repository has its own."}
	}
	if out, ok := v.switchValue(key); ok {
		return out
	}
	if text, ok := keptText(key, v.st, v.base); ok {
		out := panels.Value{Text: text, Version: shortHash(text)}
		was, _ := keptText(key, settings.From(v.sp.repo, v.base), v.base)
		out.Changed = was != text
		switch key {
		case "merging.standalone_folders", "merging.linked_folders":
			// Held with the merge rules: under a lock from above the list in
			// force isn't the repository's own.
			if h := v.s.mergeHoldOf(v.ctx, v.sp.repo); h.unread || h.lock != nil || h.stricter {
				out.Locked = "The merge rules are locked above this repository, or can't be read just now, so these folders can't change here."
				if cfg, err := v.s.repoConfigSaved(v.ctx, v.sp.repo); err == nil {
					out.Text, _ = panels.KeyText(key, settings.Settings{}, cfg)
				}
			}
		case "first", "only_known_agents":
			out.Locked = "It shows here, and is changed with the button below."
		case "sources.webhook": // its panel has its own switch: turning it on makes a secret, shown once
			out.Locked = "It is changed in its own panel."
		}
		return out
	}
	const inFile = "Only the settings file changes this now."
	const byServer = "Whoever runs this server sets this, in its settings file."
	a, known := v.s.statusIssue.getAlerts(v.sp.repo)
	cfg := v.st.Apply(v.base)
	switch key {
	case "agents.authors":
		return panels.Value{Text: strings.Join(a.Router.Apply(cfg).Agents.Authors, "\n"), Locked: inFile}
	case "ci.setup_steps":
		return panels.Value{Text: strings.Join(cfg.CI.SetupSteps, "\n"), Locked: inFile}
	case "ci.not_mine_other_prs":
		n := int(cfg.CI.NotMineOtherPRs)
		if known && a.NotMineOtherPRs > 0 {
			n = a.NotMineOtherPRs
		}
		return panels.Value{Text: strconv.Itoa(n), Locked: inFile}
	}
	if use, ok := strings.CutPrefix(key, "helper_uses."); ok {
		return panels.Value{Text: onOffValue(v.s.asking().Default(cfg).HelperUse(helperuse.Use(use))), Locked: byServer}
	}
	return panels.Value{Locked: inFile}
}

// keptText is panels.KeyText, with where tasks come from ("sources.<name>"):
// those name the code host, as only an adapter or this package may.
func keptText(key string, st settings.Settings, base config.Config) (string, bool) {
	name, ok := strings.CutPrefix(key, "sources.")
	switch {
	case !ok:
		return panels.KeyText(key, st, base)
	case name == "webhook":
		name = config.SourceHook
	}
	return onOffValue(st.Apply(base).SourceOn(name)), true
}

// setKept is panels.SetKey with the same.
func setKept(st *settings.Settings, base config.Config, key, text string) string {
	next := st.SourcesOn()
	on := settings.OnlyTrue(text == "on")
	switch key {
	case "sources." + config.SourceGitHub:
		next.GitHub = on
	case "sources." + config.SourceBuiltin:
		next.Builtin = on
	default:
		return panels.SetKey(st, base, key, text)
	}
	st.Sources = &next
	return ""
}

func onOffValue(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// shortHash is the version of a value kept without one.
func shortHash(text string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

// Choices are the choices that depend on this server, the workspace or the
// person.
func (v *panelValues) Choices(key string) ([]featurelist.Choice, string, bool) {
	f := askOf(key)
	list := slices.Clone(f.Choices)
	drop := func(value string) {
		list = slices.DeleteFunc(list, func(c featurelist.Choice) bool { return c.Value == value })
	}
	owner := v.sp.owner
	if v.sp.repo != "" {
		owner, _, _ = strings.Cut(v.sp.repo, "/")
	}
	switch levels.Setting(key) {
	case levels.Merge:
		p, _ := v.Value(key).V.(mergerule.Policy)
		for i := range list {
			list[i].Line = merging.LevelLine(list[i].Line, p)
		}
	case levels.SuggestionsApply:
		if !v.s.Config.TryOffered(owner) {
			drop(config.SuggestionsTry)
		}
	case levels.AppErrorsHelperSees:
		if v.sp.repo == "" || !v.s.viewerOrgAdmin(firstLook(v.ctx, v.r), v.r, v.sp.repo) {
			drop(config.AppErrorsText)
			return list, errorsSeesAdminOnly, true
		}
	case levels.PlannerTasks:
		if v.sp.repo != "" && !v.st.Apply(v.base).SourceOn(config.SourceGitHub) {
			drop("{hostkey}")
		}
		for i := range list {
			if list[i].Value == "{hostkey}" {
				list[i] = featurelist.Choice{Value: config.SourceGitHub, Name: "Mergepace, as " + hostName + " issues"}
			}
		}
	case levels.RecoveryHelper:
		if v.c == nil {
			return nil, "", false
		}
		c := *v.c
		if c.target.Owner == "" {
			c.target.Owner = owner
		}
		list = nil
		for _, ch := range v.s.recoveryHelperChoices(v.ctx, &c, "") {
			for _, x := range f.Choices {
				if x.Value == ch.Value {
					ch.Title = x.Name
				}
			}
			if len(list) < 4 {
				list = append(list, featurelist.Choice{Value: ch.Value, Name: ch.Title, Line: ch.Text})
			}
		}
		if v.sp.repo != "" { // which key is the workspace's to know
			const key = "A key of the workspace"
			list = slices.DeleteFunc(list, func(c featurelist.Choice) bool { return strings.HasPrefix(c.Value, "model:") })
			if now, _ := v.eff.Get(levels.RecoveryHelper).Value.(string); strings.HasPrefix(now, "model:") {
				list = append(list, featurelist.Choice{Value: now, Name: key})
			}
		}
	default:
		return nil, "", false
	}
	return list, "", true
}

// askOf finds the question about key.
func askOf(key string) featurelist.Ask {
	for _, f := range featurelist.All() {
		for _, a := range f.Asks {
			if a.Key == key {
				return a
			}
		}
	}
	return featurelist.Ask{}
}
