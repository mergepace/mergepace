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
	"net/http"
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

// say is the step's question: what the source may read, and its button "Let
// it read this document".
func (d *docWiden) say() looser.Question {
	return looser.Question{Says: d.Title + " will let agents read this document too.", Do: docconnect.WidenLabel, Keep: looser.Unnamed.Keep}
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
