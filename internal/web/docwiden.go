package web

// "Let it read this document" (#1259; docs/design/docsources, "Adding a
// document gives access to it"; internal/docconnect, widen.go): a document
// added on Rules that the workspace's connection may not read yet is asked
// about in the same step, and for a person who may widen the connection
// one press adds both the document and the one entry it needs. Who may is
// what the workspace's integrations API says (workspaceIntegrationAPI,
// asked fresh), and the entry is saved through it, so it is checked and
// recorded as any other change of the connection. The document is saved
// first: when the connection can't be widened, it is taken off again, so
// it is both or neither, and a stop in between leaves only a document that
// isn't read (as before), never a connection reading more.

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// docWiden is the step for one document: the entry, the workspace whose
// connection gets it (its slug, for its integrations API), and whether the
// person may widen it.
type docWiden struct {
	docconnect.Widening
	ref agentrules.Reference
	// slug is the workspace's address, for its integrations API, and
	// levelID the level ID of the connection read: the API's answer is
	// taken only for that same workspace (onlyAt).
	slug, levelID string
	options       map[string]string
	may           bool
	// why is what the integrations API said when the person may not, and
	// code its status.
	why  string
	code int
}

// newDoc is the document f adds, if it adds one.
func (f agentRulesForm) newDoc() (agentrules.Reference, bool) {
	switch {
	case f.newRef != nil:
		return *f.newRef, true
	case f.changed != nil:
		return *f.changed, true
	case f.newAddress != "":
		return agentrules.Reference{Source: f.newSource, Address: f.newAddress}, true
	}
	return agentrules.Reference{}, false
}

// docWidenStep is the step for ref, a document added on Rules of the
// workspace slug, whose level ID is workspace: on its own Rules, or on
// forRepo's, the repository's own workspace (repoWorkspace), the one
// docconnect.Reader reads it through. A slug that isn't known ("") lets
// nobody widen it. nil, "" when there is none: the source reads with no
// connection, the workspace has none (serving forRepo, on a repository's
// Rules: the Rules' "isn't connected" line says so), or it reads the
// document already. A document the source can't place is refused (the
// second answer), as nothing would read it.
func docWidenStep(ctx context.Context, s *Server, r *http.Request, ref agentrules.Reference, workspace, slug, forRepo string) (*docWiden, string) {
	src, ok := sources.Default.Lookup(strings.TrimSpace(ref.Source))
	if !ok {
		return nil, ""
	}
	through, ok := sources.ThroughOf(src)
	db := s.connectionStore()
	if !ok || db == nil {
		return nil, ""
	}
	conn, found := workspaceConn(ctx, db, src.Name(), workspace, forRepo)
	if !found {
		return nil, ""
	}
	w, needed, err := docconnect.WideningFor(through, conn, ref.Address)
	switch {
	case err != nil:
		return nil, err.Error()
	case !needed:
		return nil, ""
	}
	if app, ok := s.DocSignIns.App(src.Name()); ok && app.Spec.SignIn != nil {
		// Picked in the source's own chooser: only it gives access.
		return nil, w.PickInstead(app.Spec.SignIn.More)
	}
	d := &docWiden{Widening: w, ref: ref, slug: slug, levelID: workspace, options: conn.Options}
	if slug == "" {
		return d, "" // the workspace can't be told: nobody may widen it here (fail closed)
	}
	ans := callWorkspaceIntegration(s, r, slug, src.Name(), http.MethodGet, nil, access.Connect, d.onlyAt(mayWidenConnection))
	d.may, d.why, d.code = ans.Code < 300, ans.Error, ans.Code
	return d, ""
}

// workspaceConn is the connection to name of workspace (its level ID),
// the only one a document on its Rules or on forRepo's is read through;
// on forRepo's, only when it may serve forRepo. found is false when there
// is none or it can't be read.
func workspaceConn(ctx context.Context, db ConnectionStore, name, workspace, forRepo string) (store.Connection, bool) {
	if workspace == "" {
		return store.Connection{}, false
	}
	conn, found, err := db.LevelConnection(ctx, docconnect.Level, workspace, name)
	if err != nil || !found || (forRepo != "" && !conn.Serves(forRepo)) {
		return store.Connection{}, false
	}
	return conn, true
}

// onlyAt is h for the connection d read only: a slug whose workspace is
// another level ID than the one read answers a conflict, so the step never
// asks about one connection and changes another.
func (d *docWiden) onlyAt(h func(http.ResponseWriter, *http.Request, integrationCall)) func(http.ResponseWriter, *http.Request, integrationCall) {
	return func(w http.ResponseWriter, r *http.Request, c integrationCall) {
		if c.levelID != d.levelID {
			writeErr(w, http.StatusConflict, integrationsMoved)
			return
		}
		h(w, r, c)
	}
}

// mayWidenConnection answers whether the person may change the connection
// as a widening needs: one in use needs the code host role (c.may), as
// putIntegration asks.
func mayWidenConnection(w http.ResponseWriter, r *http.Request, c integrationCall) {
	conn, found, err := c.db.LevelConnection(r.Context(), c.levelKind(), c.levelID, c.spec.Name)
	switch {
	case err != nil:
		writeErr(w, http.StatusServiceUnavailable, integrationsCantDo)
	case !found:
		writeErr(w, http.StatusConflict, integrationsMoved)
	case (conn.InUse() || conn.RevokedAt != nil) && !c.may(w, access.ChangeConnection):
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"may": true})
	}
}

// looserLines are a save's "Looser:" lines with the widening's added (none
// without one).
func (d *docWiden) looserLines(lines []string) []string {
	if d == nil {
		return lines
	}
	return append(lines, d.Looser())
}

// say is the step's question: what Mergepace may read then, and its button.
func (d *docWiden) say() looser.Question {
	return looser.Question{Says: d.Says(), Do: d.Do(), Keep: looser.Unnamed.Keep}
}

// ask makes q, a save's "Looser:" question, the step's (nothing without one).
func (d *docWiden) ask(q *uiLooser) {
	if d != nil && q != nil && q.Use != nil {
		q.Title = d.Ask()
		q.In(d.say())
	}
}

// widenOrRefuse takes docWidenStep's answer: a document that can't be
// placed, or one whose connection the person may not widen, is refused
// through problem, saving nothing (ok false); otherwise the step, if any.
func widenOrRefuse(d *docWiden, why string) func(problem func(int, string)) (*docWiden, bool) {
	return func(problem func(int, string)) (*docWiden, bool) {
		switch {
		case why != "":
			problem(http.StatusUnprocessableEntity, "Nothing was saved. "+why)
			return nil, false
		case d != nil && !d.may && d.code == http.StatusConflict:
			// The connection changed or is gone meanwhile: the API's own words.
			problem(http.StatusConflict, "Nothing was saved. "+d.why)
			return nil, false
		case d != nil && !d.may:
			problem(http.StatusForbidden, "Nothing was saved. "+d.Refused())
			return nil, false
		}
		return d, true
	}
}

// widen saves the entry through the workspace's integrations API, which
// checks again who may and records the change. It answers why not, with
// its status, "" when saved.
func (d *docWiden) widen(s *Server, r *http.Request) (int, string) {
	body := map[string]any{"options": d.options, "scope": d.Scope}
	ans := callWorkspaceIntegration(s, r, d.slug, d.Source, http.MethodPut, body, access.Connect, d.onlyAt(s.putIntegration))
	if ans.Code >= 300 {
		return ans.Code, ans.Error
	}
	s.Log.Info("settings change", "workspace", d.slug, "by", s.user(r), "change", "Looser: "+d.Looser())
	return 0, ""
}

// repoWorkspace is repo's own workspace, from what is kept: the level ID
// of its code account (store.OrgKey, the one docconnect.Reader reads its
// documents through; "" when it can't be told: then there is no step) and
// the slug of the workspace that account is linked to ("" when it is
// linked to none or can't be told: then nobody may widen it here).
func repoWorkspace(ctx context.Context, s *Server, repo string) (levelID, slug string) {
	ctx = keptIDsOnly(ctx)
	rid := s.readRepoID(ctx, repo)
	owner, err := s.levelsRepo(ctx, repo, rid)
	if err != nil || owner.Host == "" || owner.OwnerID == "" {
		return "", ""
	}
	if lv, err := s.readLevels(ctx, repo, rid); err == nil && lv != nil {
		slug = lv.slug
	}
	return store.OrgKey(owner.Host, owner.OwnerID), slug
}

// repoWiden widens d's connection once its document is saved on repo's
// Rules (was are the references before): when it can't be, the document
// is taken off again, and it answers why, with its status.
func repoWiden(s *Server, r *http.Request, repo string, d *docWiden, was []agentrules.Reference) (int, string) {
	code, why := d.widen(s, r)
	if why == "" {
		return 0, ""
	}
	ref := d.ref
	_, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		if len(st.AgentReferences) == len(was) { // it was there, at another address
			st.AgentReferences = was
			return
		}
		if !slices.ContainsFunc(was, func(x agentrules.Reference) bool { return docconnect.SameDocument(x, ref) }) {
			st.AgentReferences = docconnect.WithoutDocument(st.AgentReferences, ref)
		}
	})
	if err != nil {
		s.Log.Warn("rules for agents: couldn't take a document off after its connection couldn't be widened", "repo", repo, "err", err)
		return http.StatusServiceUnavailable, why + " The document was added, but nothing reads it: remove it, then try again."
	}
	return code, why
}

// levelWidenStep is docWidenStep for the document f adds on the Rules of
// c's level: only a workspace's own Rules read through its connections.
func levelWidenStep(ctx context.Context, s *Server, r *http.Request, c *levelCall, sp levelSpot, f agentRulesForm) (*docWiden, string) {
	ref, ok := f.newDoc()
	if !ok || c.ref.Kind != levels.Org {
		return nil, ""
	}
	slug := sp.slug
	if o, ok := orgAt(r); ok && slug == "" {
		slug = o.Slug // the page's workspace, as orgPageAt finds it
	}
	return docWidenStep(ctx, s, r, ref, c.ref.ID, slug, "")
}

// levelWiden is repoWiden for a workspace's own Rules: was are its
// references before the save, at version v, put back when the connection
// can't be widened.
func levelWiden(ctx context.Context, s *Server, r *http.Request, c *levelCall, d *docWiden, was []agentrules.Reference, v int64) (int, string) {
	code, why := d.widen(s, r)
	if why == "" {
		return 0, ""
	}
	login, id := s.userID(r)
	ck, p := s.levelRulesChange(ctx, r, c, levels.References, was, len(was), []agentrules.Reference{}, v+1)
	if p == nil {
		p, _ = s.saveLevelChangesAs(ctx, heldBy{login: login, id: id}, c, ck)
	}
	if p != nil {
		s.Log.Warn("rules for agents: couldn't take a document off after its connection couldn't be widened", "owner", c.target.Owner, "err", p.detail)
		return http.StatusServiceUnavailable, why + " The document was added, but nothing reads it: remove it, then try again."
	}
	return code, why
}

// docsComing is whether the source spec can't be connected yet: it signs in
// with a button, and this server has no app of it. A key still works, at the
// form's own address and through the API, for whoever runs the server.
func docsComing(s *Server, spec integration.Spec, connected bool) bool {
	_, ready := s.DocSignIns.App(spec.Name)
	return spec.SignIn != nil && !ready && !connected
}

func docsComingLine(spec integration.Spec) string {
	return spec.Title + " can't be connected on this server yet."
}

// pickerApps are the apps the picker offers, without those that can't be
// connected yet.
func pickerApps(s *Server, connected func(sources.DocSource) bool) []knowledge.App {
	return slices.DeleteFunc(knowledge.Apps(connected), func(a knowledge.App) bool {
		src, ok := sources.Default.Lookup(a.Name)
		return ok && docsComing(s, src.Spec(), a.Connected)
	})
}

// docsLookAct asks what the key in a source's form can see, as it is filled
// in; it saves nothing.
const docsLookAct = "docs-look"

// docsTyped is what the form of spec holds.
func docsTyped(r *http.Request, spec integration.Spec) docconnect.Form {
	_ = r.ParseForm()
	all := func(field string) string { return strings.Join(r.PostForm[field], "\n") } // a list can be boxes to tick
	return docconnect.Form{Options: docconnect.FormValues(all, "option", spec.Options), Scope: docconnect.FormValues(all, "scope", spec.Scope),
		Secrets: docconnect.FormValues(all, "secret", secretOptions(spec))}
}

// tryDocs tries a source's form as the integrations API runs a test: for an
// admin, its calls checked and logged, nothing saved. With same, the account
// of the connection of that name is taken over (takeAccount).
func tryDocs(s *Server, same string) func(http.ResponseWriter, *http.Request, integrationCall) {
	return func(w http.ResponseWriter, r *http.Request, c integrationCall) {
		var form docconnect.Form
		if !readBody(w, r, &form) {
			return
		}
		k, kept, found, ok := keptForTry(s, w, r, c, form.Secrets)
		if !ok {
			return
		}
		if same != "" {
			if form.Options, form.Secrets, _, ok = takeAccount(s, w, r, c, same, form.Options, found); !ok {
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), integrationTestWait)
		defer cancel()
		out := docconnect.Try(ctx, c.conn, *k, form, kept)
		out.Message = hideSecrets(hideSecrets(out.Message, form.Secrets), kept.Secrets)
		writeJSON(w, http.StatusOK, out)
	}
}

// docsLook answers what a source's form can find: the places its key can
// see, to tick. Nothing is saved.
func docsLook(s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, slug string, spec integration.Spec, conn store.Connection, found bool) {
	form := docsTyped(r, spec)
	form.Look = true
	ans := callWorkspaceIntegration(s, r, slug, spec.Name, "POST /try", form, access.Connect, tryDocs(s, strings.TrimSpace(r.PostFormValue(docsAccount))))
	var look struct {
		Text  string
		Bad   bool
		Place *fieldView
	}
	look.Text = cmp.Or(ans.Error, ans.Message)
	look.Bad = look.Text != ""
	if fields := s.integrationFields(spec, &store.Connection{Options: form.Options, Scope: form.Scope}); len(fields.Scope) > 0 && !look.Bad {
		place := fields.Scope[0]
		if place.Ticks = docconnect.Ticks(ans.Seen, place.Value); place.Ticks != nil {
			place.Box, place.Swap, look.Place = fields.ID+"-place", true, &place
		} else if len(ans.Seen) > 0 {
			look.Text = "This key sees more than can be listed here, so name what agents may read."
		}
	}
	if !s.renderHX(w, r, "levels", "docs-look", look) {
		http.Redirect(w, r, docsSettingsLink(orgPageOf(slug, ""))+"&connect="+spec.Name, http.StatusSeeOther)
	}
}

// docsSave is Connect or Save on a source's form, through the workspace's
// integrations API, which checks who may. What it would read is tried first
// and saved only when that works, so a wrong key or name never takes the
// place of a connection that does.
func docsSave(s *Server, r *http.Request, c *levelCall, mo *levelWorkspace, spec integration.Spec, conn store.Connection, found bool) (int, *docsPosted) {
	name, form := spec.Name, docsTyped(r, spec)
	p := &docsPosted{name: name, options: form.Options, scop: form.Scope, account: strings.TrimSpace(r.PostFormValue(docsAccount))}
	var kept []string
	if found {
		kept = conn.MayServe
	}
	p.repos = docconnect.Picked(r.PostForm["repo"], r.PostFormValue("all") == "1", docsRepoChoices(s, r, c.target.Owner, kept))
	fail := func(ans integrationAnswer, saved string) (int, *docsPosted) {
		p.failed = saved + cmp.Or(ans.Error, ans.Message)
		if ans.Code < 300 {
			ans.Code = http.StatusUnprocessableEntity
		}
		return ans.Code, p
	}
	body := map[string]any{"options": p.options, "scope": p.scop, "may_serve": p.repos}
	if p.account != "" {
		// The account is taken over on the server: what was typed of it
		// (a browser that shows the hidden fields) is dropped.
		p.options, form.Options, form.Secrets = nil, nil, nil
		body = map[string]any{"scope": p.scop, "may_serve": p.repos, docsAccount: p.account}
	}
	read := ""
	if p.account != "" || !found || !docconnect.SameReach(conn, form) {
		ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, "POST /try", form, access.Connect, tryDocs(s, p.account))
		if ans.Code >= 300 || ans.OK == nil || !*ans.OK {
			return fail(ans, "Nothing was saved. ")
		}
		read = " " + ans.Message
	}
	if ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, http.MethodPut, body, access.Connect, s.putIntegration); ans.Code >= 300 {
		return fail(ans, "Nothing was saved. ")
	}
	if len(form.Secrets) > 0 {
		if ans := callWorkspaceIntegration(s, r, mo.org.Slug, name, http.MethodPut+" /secret", map[string]any{"secrets": form.Secrets}, access.Connect, s.putIntegrationSecret); ans.Code >= 300 {
			return fail(ans, "The settings are saved, but the secret isn't. ")
		}
	}
	done := "Saved " + spec.Title + " for " + mo.org.Name + "." + read
	if len(p.repos) == 0 {
		done += " No repository may use it yet: tick the ones whose agents should read it."
	}
	return http.StatusOK, &docsPosted{name: name, done: done + docsStopped(r.Context(), s, name, withoutFold(kept, p.repos))}
}

// docsStopped says how many documents stop being read in the repositories
// taken off the connection to name; "" when none.
func docsStopped(ctx context.Context, s *Server, name string, repos []string) string {
	db := s.referenceStore()
	if db == nil {
		return ""
	}
	out := ""
	for _, repo := range repos {
		refs, err := db.References(ctx, store.RefLevelRepository, repo)
		if n := docconnect.ReadThrough(name, refs); err == nil && n > 0 {
			out += " " + plural(n, "document in "+repo+" stops", "documents in "+repo+" stop") + " being read."
		}
	}
	return out
}

// docsAnswer answers a press of Documents' form in place: what went wrong
// beside its button, so the form keeps all that was typed, the key too; or
// Documents as it is now. false when the browser asked for the whole page.
func docsAnswer(s *Server, w http.ResponseWriter, r *http.Request, c *levelCall, mo *levelWorkspace, sp levelSpot, res *orgResult) bool {
	if !isHX(r) {
		return false
	}
	if res.docs.failed != "" && res.docs.scop != nil {
		return s.renderHX(w, r, "levels", "docs-said", res.docs.failed)
	}
	w.Header().Set("HX-Retarget", "#documents")
	w.Header().Set("HX-Reswap", "outerHTML")
	v := &levelPage{Linked: &linkedView{Docs: workspaceDocs(r.Context(), s, r, c, mo, s.orgPageRole(r.Context(), r, c, mo, false), sp.base()+"/"+workspaceTabPath(orgTabLinked), res)}}
	return s.renderHX(w, r, "levels", "workspace-docs", v)
}

// connecting is the app a document being added is in, when the workspace has
// to connect it, or let it serve the repository, first.
type connecting struct {
	docconnect.Opening
	known         bool // what the address needs is known: Opening is filled in
	spec          integration.Spec
	slug, levelID string
}

// connectNeeded is the app ref is in, when no connection serves repo: ok is
// false when it can be read already, when repo isn't known to be private, and
// when its workspace can't be told (the read then says what is wrong). Read
// from what is saved.
func connectNeeded(ctx context.Context, s *Server, repo string, ref agentrules.Reference) (c connecting, ok bool) {
	src, found := sources.Default.Lookup(strings.TrimSpace(ref.Source))
	through, isApp := sources.ThroughOf(src)
	db := s.connectionStore()
	if !found || !isApp || db == nil || src.Check(ref.Address) != nil || repoOffered(ctx, s, repo)(src) {
		return c, false
	}
	if private, kept := s.knownPrivate(repo); !kept || !private {
		return c, false
	}
	c.spec = src.Spec()
	if c.levelID, c.slug = repoWorkspace(ctx, s, repo); c.slug == "" || c.levelID == "" {
		return c, false
	}
	rows, err := db.LevelConnections(ctx, docconnect.Level, c.levelID)
	if err != nil {
		return c, false
	}
	saved := map[string]*store.Connection{}
	for i := range rows {
		saved[rows[i].Integration] = &rows[i]
	}
	specs := docsSources(s)
	if !slices.ContainsFunc(specs, func(x integration.Spec) bool { return x.Name == c.spec.Name }) {
		return c, false
	}
	c.Opening, c.known = docconnect.OpeningFor(through, ref.Address, specs, saved)
	return c, true
}

// mayConnect is whether the person may, and what the integrations API says
// when they may not.
func (c connecting) mayConnect(s *Server, r *http.Request) (bool, string) {
	d := docWiden{levelID: c.levelID}
	check := func(w http.ResponseWriter, _ *http.Request, _ integrationCall) {
		writeJSON(w, http.StatusOK, map[string]bool{"may": true})
	}
	if c.Conn != nil {
		check = mayWidenConnection
	}
	ans := callWorkspaceIntegration(s, r, c.slug, c.spec.Name, http.MethodGet, nil, access.Connect, d.onlyAt(check))
	return ans.Code < 300, ans.Error
}

// connectPanel is what "Paste an address" asks for the address in posted, when
// its app has to be connected first; nil otherwise.
func connectPanel(ctx context.Context, s *Server, r *http.Request, repo string, posted url.Values, p *ui.Panel) *knowledge.ConnectApp {
	ref := knowledge.PostedDoc(posted, repo, false)
	if ref.Address == "" || ref.IsSkill() {
		return nil
	}
	c, ok := connectNeeded(ctx, s, repo, ref)
	if !ok {
		return nil
	}
	a := &knowledge.ConnectApp{Name: c.spec.Name, Title: c.spec.Title}
	if docsComing(s, c.spec, false) {
		a.Says, a.Else = "This page is in "+c.spec.Title+", which agents can't read yet.", docsComingLine(c.spec)
		return a
	}
	if may, _ := c.mayConnect(s, r); !may {
		a.Says = "This page is in " + c.spec.Title + ", and agents in " + repo + " can't read it yet."
		a.Else = "Ask an admin of the workspace to connect " + c.spec.Title + ". Then paste the link again."
		return a
	}
	if !c.known {
		a.Says = "This page is in " + c.spec.Title + ". Connect " + c.spec.Title + " on the workspace's page, for " + repo + ", then paste the link again."
		a.Form = &uiAction{Label: "Connect " + c.spec.Title, Href: docsSettingsLink(orgPageOf(c.slug, "")) + "&connect=" + c.spec.Name, Primary: true}
		return a
	}
	a.Says, a.May, a.Lets = c.Says(repo), true, c.Conn != nil
	if c.Conn == nil && c.Same == nil {
		asked := c.spec
		asked.Options, asked.Scope = c.Ask, nil
		fields := s.integrationFields(asked, &store.Connection{Options: docconnect.FormValues(posted.Get, "option", c.Ask)})
		a.Fields = drawn(s, p, tabKnowledge, "connect-app", fields)
	}
	return a
}

// connectFirst connects the app of ref, a document being added, when it has
// to be: with the key typed in the same form, tried before anything is saved.
// connected says so, for what is said next. ok is false when it answered: the
// form again, asking for the key, or why nothing was saved.
func connectFirst(s *Server, w http.ResponseWriter, r *http.Request, repo string, ref agentrules.Reference) (connected string, ok bool) {
	c, needed := connectNeeded(r.Context(), s, repo, ref)
	if !needed {
		return "", true
	}
	if !c.known || r.PostFormValue(knowledge.ConnectField) != c.spec.Name {
		s.agentRulesShow(w, r, repo, http.StatusOK, func(v *agentRulesView) { v.Again = true })
		return "", false
	}
	saved := "Nothing was saved. "
	fail := func(ans integrationAnswer) (string, bool) {
		why := saved + cmp.Or(ans.Error, ans.Message)
		if isHX(r) { // only what went wrong is drawn, so the key typed stays
			w.Header().Set("HX-Retarget", "#connect-said")
			w.Header().Set("HX-Reswap", "innerHTML")
			s.renderHX(w, r, tabKnowledge, "connect-said", why)
			return "", false
		}
		s.agentRulesShow(w, r, repo, http.StatusUnprocessableEntity, func(v *agentRulesView) { v.Problem = why })
		return "", false
	}
	form := docconnect.Form{Options: maps.Clone(c.Options), Scope: c.Scope}
	same, serve := "", []string{repo}
	switch {
	case c.Conn != nil:
		serve = append(slices.Clone(c.Conn.MayServe), repo)
	case c.Same != nil:
		same = c.Same.Name
	default:
		typed := docsTyped(r, c.spec)
		form.Secrets = typed.Secrets
		for _, o := range c.Ask {
			form.Options[o.Key] = typed.Options[o.Key]
		}
	}
	at := docWiden{levelID: c.levelID}
	call := func(what string, body any, h func(http.ResponseWriter, *http.Request, integrationCall)) integrationAnswer {
		return callWorkspaceIntegration(s, r, c.slug, c.spec.Name, what, body, access.Connect, at.onlyAt(h))
	}
	ans := call("POST /try", form, tryDocs(s, same))
	if ans.Code >= 300 || ans.OK == nil || !*ans.OK {
		return fail(ans)
	}
	body := map[string]any{"options": form.Options, "scope": form.Scope, "may_serve": serve}
	if same != "" {
		body = map[string]any{"scope": form.Scope, "may_serve": serve, docsAccount: same}
	}
	if ans = call(http.MethodPut, body, s.putIntegration); ans.Code >= 300 {
		return fail(ans)
	}
	if len(form.Secrets) > 0 {
		saved = "The settings are saved, but the key isn't. "
		if ans = call(http.MethodPut+" /secret", map[string]any{"secrets": form.Secrets}, s.putIntegrationSecret); ans.Code >= 300 {
			return fail(ans)
		}
	}
	s.Log.Info("settings change", "workspace", c.slug, "by", s.user(r), "change", "connected "+c.spec.Name+" for "+repo)
	return c.spec.Title + " is connected for " + repo + ". ", true
}

// docsUnreadAct is the press of Remove beside one entry a connection may
// read, on its form.
const docsUnreadAct = "docs-unread"

// docsReadsRepos is the most repositories whose documents are read to
// title the entries: past it, an entry may show without a title.
const docsReadsRepos = 20

// docsReads are the rows of what conn, the workspace's connection to name,
// may read (docconnect.ReadsOf): titled by a document on the workspace's
// Rules or a served repository's (the first docsReadsRepos), read from the
// database only, each with Remove. noReads says it reads nothing when it
// lists nothing.
func docsReads(ctx context.Context, s *Server, c *levelCall, name string, conn store.Connection, post string) (rows []uiRow, noReads string) {
	src, ok := sources.Default.Lookup(name)
	through, ok2 := sources.ThroughOf(src)
	if !ok || !ok2 {
		return nil, ""
	}
	var refs []agentrules.Reference
	if db := s.referenceStore(); db != nil {
		add := func(level, at string) {
			if got, err := db.References(ctx, level, at); err == nil {
				for _, x := range got {
					refs = append(refs, x.Reference)
				}
			}
		}
		add(store.RefLevelOrganization, store.RefAt(c.target.Owner, c.ref.ID))
		for _, repo := range conn.MayServe[:min(len(conn.MayServe), docsReadsRepos)] {
			add(store.RefLevelRepository, repo)
		}
	}
	for _, e := range docconnect.ReadsOf(through, conn, refs) {
		rows = append(rows, uiRow{Title: cmp.Or(e.Title, e.Entry), Line: e.Line(),
			Action: &uiAction{Label: docconnect.RemoveLabel, Post: post, Plain: true, Aria: docconnect.RemoveLabel + " " + e.Entry,
				Fields: []uiField{{Name: "act", Value: docsUnreadAct}, {Name: "integration", Value: name}, {Name: "key", Value: e.Key}, {Name: "entry", Value: e.Entry}}}})
	}
	if len(rows) == 0 {
		noReads = src.Spec().Title + " reads nothing yet. Add a document on Rules, and let it read it there."
	}
	return rows, noReads
}

// docsUnread is Remove beside one entry: the connection, saved through the
// workspace's integrations API (which checks who may and records it),
// without that entry. Narrowing never asks first.
func docsUnread(s *Server, w http.ResponseWriter, r *http.Request, slug, wsName string, spec integration.Spec, conn store.Connection, found bool, show func(int, orgResult)) {
	key, entry := r.PostFormValue("key"), strings.TrimSpace(r.PostFormValue("entry"))
	src, _ := sources.Default.Lookup(spec.Name)
	through, ok := sources.ThroughOf(src)
	var scope map[string]string
	if ok && found {
		scope, ok = docconnect.Without(through, conn, key, entry)
	}
	if !ok || !found {
		show(http.StatusConflict, orgResult{docs: &docsPosted{name: spec.Name, failed: "Nothing was removed: " + spec.Title + " no longer lists that. Reload the page to see what it reads now."}})
		return
	}
	body := map[string]any{"options": conn.Options, "scope": scope}
	if ans := callWorkspaceIntegration(s, r, slug, spec.Name, http.MethodPut, body, access.Connect, s.putIntegration); ans.Code >= 300 {
		show(ans.Code, orgResult{docs: &docsPosted{name: spec.Name, failed: "Nothing was removed. " + ans.Error}})
		return
	}
	show(http.StatusOK, orgResult{docs: &docsPosted{name: spec.Name, done: spec.Title + " for " + wsName + " no longer reads " + entry + ". Documents there stop being read."}})
}
