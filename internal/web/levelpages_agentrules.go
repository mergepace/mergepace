package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// levelRulesAsked is the most of a level's repositories levelRulesSeen asks
// the code host about.
const levelRulesAsked = 10

// levelAgentRules is Rules › More › Rules for agents on the call's level's
// page (an organization's or a project's): the rules from above (the
// server's, and on a project's page the organization's), this level's own,
// and, for its admins with the code host role (a grant alone never does
// it), the form. Organization and project rules show only to a viewer
// whose read-level answer for one of repos carries them, or to the level's
// admins; others see "(not shown)" and no titles. Nil when the levels above
// can't be resolved (the page says so already).
func (s *Server) levelAgentRules(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, repos []string) *agentRulesView {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return nil
	}
	a := newAgentRulesView(r)
	prefillFromBox(a, r)
	a.Post, a.Page, a.Target, a.Select = v.Post, v.Page, "#more-agent-rules", "#more-agent-rules"
	a.Setting, a.Version = string(levels.AgentRules), strconv.FormatInt(c.own.Version(levels.AgentRules), 10)
	a.CanEdit = v.CanEdit && !c.grant
	a.Here, a.None = "Rules set for "+v.Place, agentRulesNoneLevel
	a.EditWho = "Only the admins of " + v.Place + " can change these."
	switch {
	case c.grant:
		// A role given in Mergepace makes settings stricter; rules for
		// agents need the code host role.
		a.EditWho = "Only " + codeHostRoleWho(c) + " can change these."
	case v.State != nil:
		a.EditWho = v.State.Text
	}
	own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	a.Rules = ownRules(own)
	for _, b := range own {
		a.Chars += b.Chars()
	}
	a.RoomRule = len(own) < agentrules.MaxBlocks
	// Use the starter rules (#5347): on an organization with no rules of
	// its own and none locked, one press copies the server's starter set
	// in as ordinary rules. Adding only adds, so nothing gets looser.
	a.StarterOffer = a.CanEdit && c.ref.Kind == levels.Org && len(own) == 0 && ownLock(c, levels.AgentRules) == levels.Open && starterOffered(s.serverAgentRules())
	if a.CanEdit && (len(own) > 0 || ownLock(c, levels.AgentRules) != levels.Open) {
		// Locking needs rules set here (planLock), so the question comes
		// with the first rule. Who may add rules below: the same lock question as the other
		// settings, saved through the same path (orgLock).
		d, _ := levels.Lookup(levels.AgentRules)
		a.Lock = &levelLock{Setting: string(d.Setting), Version: c.own.Version(d.Setting), Post: v.Post,
			Q:     "Can repositories in " + cmpOr(c.project.Name, c.target.Owner) + " add their own house rules?",
			Locks: lockChoices(d, ownLock(c, d.Setting), false)}
	}
	ownLevel := agentrules.LevelOrganization
	if c.ref.Kind == levels.Group {
		ownLevel = agentrules.LevelProject
	}
	see := a.CanEdit || s.levelRulesSeen(ctx, r, repos)
	// The server's blocks aren't a level setting: agents get them first
	// (allRulesFor), so they come first here too.
	rules := append(agentrules.Stack(agentrules.Server(s.serverAgentRules())), eff.Rules()...)
	a.fillAbove(rules, ownLevel, levelRulesLockName(c, eff, levels.AgentRules), see, see)
	s.levelReferences(ctx, r, a, c, eff, repos)
	if a.CanEdit {
		a.SkillReviews = s.levelSkillRows(ctx, a, c)
	}
	a.fillReadOnly()
	if v.Res != nil && v.Res.agentRules != nil {
		a.Open = true
		v.Res.agentRules(a)
	}
	q := r.URL.Query()
	if a.Problem != "" && r.Method == http.MethodPost && r.PostFormValue("action") == agentRulesAddDocs {
		q = r.PostForm // a refused add keeps what was ticked
	}
	ownRefs, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	a.Pick = levelDocPick(ctx, s, r, a, c, ownRefs, q)
	return a
}

// levelRulesLockName is the name of the level above the call's that locks
// setting (rules for agents, or references; agentrules.LockName), or ""
// when none does.
func levelRulesLockName(c *levelCall, eff levels.Effective, setting levels.Setting) string {
	by := eff.Get(setting).LockedBy
	switch {
	case by == nil || levelRank(by.Kind) >= levelRank(c.ref.Kind):
		return ""
	case by.Kind == levels.Server:
		return agentrules.LockName(agentrules.From{})
	}
	return agentrules.LockName(agentrules.From{Name: cmpOr(by.Name, c.target.Owner)})
}

// levelReferences fills the references of Rules for agents on the call's
// organization's or project's page (docs/design/projects, "Screens"): the
// server's (and on a project's page the organization's) from above, read
// only, then this level's own, with the form for its admins with the code
// host role. A reference shows only to those admins, or to a viewer with
// live code host write on one of the level's repositories it is served
// for (levelRefsSeen): one that isn't public only through write on a
// private one, so write on a public repository never reveals it. The rest
// count as "N references not shown", with no titles, addresses or pins. A
// server reference that isn't public is neither shown nor counted unless
// it reads a repository of this organization (by the owner ID its first
// read saved), as on a repository's page.
func (s *Server) levelReferences(ctx context.Context, r *http.Request, a *agentRulesView, c *levelCall, eff levels.Effective, repos []string) {
	own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	a.RefsHere, a.Sources, a.NoSignIn = true, levelSourceChoices(ctx, s, c), s.Auth == nil
	a.RefsVersion = strconv.FormatInt(c.own.Version(levels.References), 10)
	a.RefsOrg = "workspace " + c.target.Owner
	a.RefsHiddenWho = "only people who can push to a repository here see them"
	db := s.referenceStore()
	saved := func(level, at string) []store.StoredReference {
		if db == nil {
			return nil
		}
		got, err := db.References(ctx, level, at)
		if err != nil {
			s.Log.Warn("rules for agents: couldn't read the saved references", "level", level, "at", at, "err", err)
		}
		return got
	}
	seen := levelRefsSeen{all: a.CanEdit || s.Auth == nil}
	if !seen.all {
		seen = s.levelRefsSeen(ctx, r, repos)
	}
	// The server's, filtered as a repository's page filters them.
	serverSaved := saved(store.RefLevelServer, "")
	byKey := make(map[string]store.StoredReference, len(serverSaved))
	for _, st := range serverSaved {
		byKey[st.Reference.Key()] = st
	}
	var above []refRow
	for _, ref := range agentrules.CleanReferences(s.serverReferences()) {
		st, ok := byKey[ref.Key()]
		if !referencePublic(ref) && (!ok || !s.serverRefOfOrg(st, c.orgHost, c.orgOwnerID)) {
			continue
		}
		if !seen.shows(ref) {
			a.RefsHidden++
			continue
		}
		above = append(above, refRows([]agentrules.Reference{ref}, serverSaved, 0)...)
	}
	for _, row := range above {
		a.Above = append(a.Above, uiRow{Title: row.Title, Line: row.line(), Pill: &uiPill{Text: "from this server"}})
	}
	// The organization's, on a project's page.
	if c.ref.Kind == levels.Group {
		var orgRefs []agentrules.Reference
		var orgFrom agentrules.From
		for _, lr := range eff.References() {
			if lr.Level.Kind == levels.Org {
				orgRefs, orgFrom = append(orgRefs, lr.Reference), refFrom(lr.Level)
			}
		}
		if len(orgRefs) > 0 {
			orgSaved := saved(store.RefLevelOrganization, store.RefAt(c.target.Owner, orgFrom.ID))
			for _, ref := range agentrules.CleanReferences(orgRefs) {
				if !seen.shows(ref) {
					a.RefsHidden++
					continue
				}
				row := refRows([]agentrules.Reference{ref}, orgSaved, 0)[0]
				a.Above = append(a.Above, uiRow{Title: row.Title, Line: row.line(), Pill: &uiPill{Text: rulesFromText(orgFrom)}})
			}
		}
	}
	// This level's own.
	var ownSaved []store.StoredReference
	if level, at, ok := levelRefSpot(c); ok && len(own) > 0 {
		ownSaved = saved(level, at)
	}
	if a.CanEdit {
		var showID int64
		if r.Method == http.MethodGet {
			showID, _ = strconv.ParseInt(r.URL.Query().Get("changes"), 10, 64)
		}
		a.Refs = refRows(own, ownSaved, showID)
	} else {
		for i, row := range refRows(own, ownSaved, 0) {
			if seen.shows(own[i]) {
				a.Refs = append(a.Refs, row)
			} else {
				a.RefsHidden++
			}
		}
	}
	if lockedBy := levelRulesLockName(c, eff, levels.References); lockedBy != "" {
		a.RefsLocked = "🔒 " + lockedBy + " locked references: no new documents can be added here, and those added before the lock can only be removed."
	}
	a.RoomRef = a.CanEdit && a.RefsLocked == "" && len(own) < agentrules.MaxReferences
	a.NotConnected = levelNotConnected(ctx, s, c, refSources(a.Refs), a.CanEdit)
}

// levelRefsSeen is which references a viewer who isn't the level's admin
// may see on its page: any (write on one of its repositories) and private
// (write on a private one); all for its admins, or with sign-in off.
type levelRefsSeen struct{ all, any, private bool }

// shows says whether ref shows to the viewer.
func (v levelRefsSeen) shows(ref agentrules.Reference) bool {
	return v.all || v.private || (v.any && referencePublic(ref))
}

// levelRefsSeen asks, for at most levelRulesAsked of a level's repositories
// (repos, those the viewer can see), whether the viewer on r has live code
// host write there (a role given in Mergepace never counts) and whether
// that repository is private now. An answer that can't be read counts as
// no, and a visibility that can't be read as public (fail closed).
func (s *Server) levelRefsSeen(ctx context.Context, r *http.Request, repos []string) levelRefsSeen {
	var out levelRefsSeen
	u := s.Auth.Current(r)
	if u == nil {
		return out
	}
	for _, repo := range repos[:min(len(repos), levelRulesAsked)] {
		if s.liveWrite(ctx, repo, u.Login, u.ID, false) != nil {
			continue
		}
		out.any = true
		if private, known := s.repoPrivate(ctx, repo); known && private {
			out.private = true
			break
		}
	}
	return out
}

// levelRulesSeen says whether the viewer's read-level answer for one of a
// level's repositories (repos, those they can see) carries its
// organization's and project's rules for agents (docs/design/projects,
// "Rules text on public repositories"): the repository is private, or the
// viewer has live code host write on it; a role given in Mergepace never
// counts. Without sign-in everyone who reaches the page sees them, as on a
// repository's Merging page. At most levelRulesAsked repositories are asked;
// an answer that can't be read counts as no (fail closed).
func (s *Server) levelRulesSeen(ctx context.Context, r *http.Request, repos []string) bool {
	if s.Auth == nil {
		return true
	}
	u := s.Auth.Current(r)
	if u == nil {
		return false
	}
	for _, repo := range repos[:min(len(repos), levelRulesAsked)] {
		if private, known := s.repoPrivate(ctx, repo); known && private {
			return true
		}
		if s.liveWrite(ctx, repo, u.Login, u.ID, false) == nil {
			return true
		}
	}
	return false
}

// levelAgentRulesSave saves Rules for agents at sp's level (c), as the
// form posted it: the admin check made again, fresh (a role given in
// Mergepace alone never changes rules for agents), the version read, then
// the settings API's checks (checkLevelChange: the level's limits, and
// under a lock above only removing), "Looser:" asked first, and the save
// (commitLevelChange). The answer is the page, the section open with what
// happened; an htmx post gets 200 whatever happened, as htmx drops other
// answers.
func (s *Server) levelAgentRulesSave(ctx context.Context, w http.ResponseWriter, r *http.Request, sp levelSpot, c *levelCall) {
	f := readAgentRulesForm(s, r)
	open := "addrule" // or the panel of documents, which the same form is in
	// The pages ticked in the picker (levelDocPick) come from that panel too.
	pages := r.PostFormValue("action") == agentRulesAddDocs
	if r.PostFormValue("in") == "docs2" || pages {
		open = "docs2"
	}
	show := func(code int, edit func(a *agentRulesView)) {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		if isHX(r) {
			code = http.StatusOK
		}
		s.renderLevel(w, r, sp, orgTabKnowledge, code, &levelResult{agentRules: edit}, open)
	}
	problem := func(code int, msg string) {
		show(code, func(a *agentRulesView) {
			a.Problem = msg
			a.keepPosted(f)
		})
	}
	if code, why := houseRulesRefusal(ctx, s, r, c, "changing"); code != 0 {
		problem(code, "Nothing was saved"+why)
		return
	}
	if act := r.PostFormValue("action"); act == skillKeepAction || act == skillRemoveAction || act == skillKeepAllAction {
		s.levelSkillDecide(ctx, r, c, act == skillRemoveAction, show)
		return
	}
	if f.acceptID != 0 {
		s.levelAcceptReference(ctx, r, c, f, show)
		return
	}
	starter := r.PostFormValue("action") == agentRulesStarter
	if !starter && !pages && r.PostFormValue("action") != agentRulesSave {
		problem(http.StatusUnprocessableEntity, "Couldn't save the rules. Nothing changed. Reload the page and try again.")
		return
	}
	if starter && c.ref.Kind != levels.Org {
		problem(http.StatusUnprocessableEntity, "Nothing was saved. Copying the server's rules is for a workspace's own rules.")
		return
	}
	version, err := strconv.ParseInt(f.sentVersion, 10, 64)
	if len(f.was) > 0 {
		// A change to one rule is refused only when that rule changed (or
		// went): found by what the page read, never by its place. A new rule
		// needs no version, and documents have their own (rv, below).
		saved, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
		g, gone, moved := f.resolved(saved)
		switch {
		case len(gone) > 0:
			show(http.StatusConflict, func(a *agentRulesView) {
				a.Problem = ruleGoneWords
				a.keepPosted(g)
				if n := gone[0]; f.text[n] != "" && f.newText == "" {
					a.Problem += " Add it again below."
					a.NewTitle, a.NewText = f.title[n], f.text[n]
				}
			})
			return
		case moved:
			show(http.StatusConflict, func(a *agentRulesView) {
				a.Problem = ruleChangedWords
				a.keepPosted(g)
				a.sayNow(saved)
			})
			return
		}
		f, version, err = g, c.own.Version(levels.AgentRules), nil
	}
	if err != nil || version != c.own.Version(levels.AgentRules) {
		show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
		return
	}
	// A form from before references showed here sends no rv: it changes
	// only the rules.
	refsVersion := c.own.Version(levels.References)
	if rv := r.PostFormValue("rv"); rv != "" {
		if v, err := strconv.ParseInt(rv, 10, 64); err != nil || v != refsVersion {
			show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
			return
		}
	}
	var cks []*checkedChange
	add := func(setting levels.Setting, next any, n int, empty any, v int64) *levelProblem {
		ck, p := s.levelRulesChange(ctx, r, c, setting, next, n, empty, v)
		if p == nil {
			cks = append(cks, ck)
		}
		return p
	}
	if pages && !levelPickedPages(r, c, &f) {
		problem(http.StatusUnprocessableEntity, "Nothing was saved. Tick a page first.")
		return
	}
	own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	if knowledge.Twin(own, f.newText) >= 0 && f.newText != "" {
		problem(http.StatusUnprocessableEntity, ruleTwiceWords+" It is in the list above.")
		return
	}
	next := nextBlocks(own, f)
	if starter {
		// Only while the level has no rules of its own: with some, a
		// second press changes nothing.
		next = own
		if len(own) == 0 {
			next = agentrules.Clean(agentrules.Starter())
		}
	}
	if !pages && (len(next) != len(own) || !sameJSON(agentrules.Clean(own), next)) {
		if p := add(levels.AgentRules, next, len(next), []agentrules.Block{}, version); p != nil {
			problem(p.code, "Nothing was saved. "+p.detail)
			return
		}
	}
	ownRefs, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	nextRefs, why := formReferences(ownRefs, f, c.target.Owner, "", s.Auth != nil)
	if why != "" {
		problem(http.StatusUnprocessableEntity, "Nothing was saved. "+why)
		return
	}
	widen, ok := widenOrRefuse(levelWidenStep(ctx, s, r, c, sp, f))(problem)
	if !ok {
		return
	}
	if agentrules.ReferencesChanged(ownRefs, nextRefs) {
		if p := add(levels.References, nextRefs, len(nextRefs), []agentrules.Reference{}, refsVersion); p != nil {
			problem(p.code, "Nothing was saved. "+p.detail)
			return
		}
	}
	if len(cks) == 0 {
		show(http.StatusOK, func(a *agentRulesView) { a.Unchanged = true })
		return
	}
	var lines []string
	for _, ck := range cks {
		for _, l := range ck.allLooser() {
			if !slices.Contains(lines, l) {
				lines = append(lines, l)
			}
		}
	}
	lines = widen.looserLines(lines)
	if len(lines) > 0 && f.confirm != looserKey(lines) {
		show(http.StatusOK, func(a *agentRulesView) {
			a.Say = agentRulesSay(own, next, ownRefs, nextRefs)
			a.askLooser(lines, a.Page)
			widen.ask(a.LooserUI)
			a.keepPosted(f)
		})
		return
	}
	login, id := s.userID(r)
	if p, _ := s.saveLevelChangesAs(ctx, heldBy{login: login, id: id}, c, cks...); p != nil {
		if p.code == http.StatusConflict && strings.HasPrefix(p.detail, "Someone else changed this at ") || p.detail == (&store.ConflictError{}).Error() {
			show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
			return
		}
		problem(p.code, "Nothing was saved. "+p.detail)
		return
	}
	if widen != nil {
		if code, why := levelWiden(ctx, s, r, c, widen, ownRefs, refsVersion); why != "" {
			problem(code, "Nothing was saved. "+why)
			return
		}
	}
	by := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "owner", c.target.Owner, "by", by, "change", l)
	}
	for _, ck := range cks {
		s.Log.Info("settings saved", "owner", c.target.Owner, "by", by, "setting", string(ck.change.Setting))
	}
	show(http.StatusOK, func(a *agentRulesView) { a.Saved = "Saved. Agents get the new rules from their next request." })
}

// levelRulesChange checks the change of setting (rules for agents, or
// references) at the call's level to next (n items; empty is its empty
// value, which a lock at this level needs) at version v: the settings
// API's checks (checkLevelChange), then who may add a reference
// (checkLevelReferences).
func (s *Server) levelRulesChange(ctx context.Context, r *http.Request, c *levelCall, setting levels.Setting, next any, n int, empty any, v int64) (*checkedChange, *levelProblem) {
	d, _ := levels.Lookup(setting)
	entry := c.own.Level.Settings[setting]
	change := store.Change{Setting: d.Setting, Op: store.SetValue, Value: next, Version: v}
	switch {
	case n == 0 && (entry.Lock == "" || entry.Lock == levels.Open):
		// Nothing left here: the level sets none, as before any was added.
		change = store.Change{Setting: d.Setting, Op: store.UseParent, Version: v}
	case n == 0:
		change.Value = empty // a lock needs a value at its level
	}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p == nil {
		p = s.checkLevelReferences(r, c, ck)
	}
	return ck, p
}

// starterOffered reports whether the server's own rules are the starter
// set: only then does "Use the starter rules" make sense to offer, as the
// page says those are the rules in force.
func starterOffered(server []agentrules.Block) bool {
	return agentrules.Server(server).From.Label == agentrules.StarterLabel
}

// levelAcceptReference moves the pin of one of the call's level's own
// references to the version it holds, when that is still the version the
// person read (store.DB.AcceptReference, which puts the move in the
// level's audit). The admin check is made already; the server's and an
// organization's references aren't accepted on a page below them.
func (s *Server) levelAcceptReference(ctx context.Context, r *http.Request, c *levelCall, f agentRulesForm, show func(int, func(*agentRulesView))) {
	db := s.referenceStore()
	level, at, ok := levelRefSpot(c)
	if db == nil || !ok {
		show(http.StatusServiceUnavailable, func(a *agentRulesView) {
			a.Problem = "Couldn't read the saved rules. Nothing changed. Try again in 1 minute."
		})
		return
	}
	own, err := db.References(ctx, level, at)
	i := slices.IndexFunc(own, func(x store.StoredReference) bool { return x.ID == f.acceptID })
	if err != nil || i < 0 {
		show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
		return
	}
	was := own[i]
	got, moved, err := db.AcceptReference(ctx, f.acceptID, f.acceptPin, s.heldByOf(r).who(), c.ref)
	switch {
	case err != nil:
		s.Log.Warn("rules for agents: couldn't accept a reference", "owner", c.target.Owner, "err", err)
		show(http.StatusServiceUnavailable, func(a *agentRulesView) {
			a.Problem = "Couldn't accept the new version. Nothing changed. Try again in 1 minute."
		})
	case !moved:
		show(http.StatusConflict, func(a *agentRulesView) { a.Stale = true })
	default:
		s.Log.Info("reference accepted", "owner", c.target.Owner, "by", s.user(r), "reference", was.Ref(), "from", was.Pin, "to", got.Pin)
		s.askSkillAccepted(ctx, level, at, s.heldByOf(r).who().Login, was.Reference)
		s.LevelsChanged()
		show(http.StatusOK, func(a *agentRulesView) {
			a.Saved = "Accepted: “" + was.Title + "” now uses the new version. Agents get it from their next request."
		})
	}
}

// levelSourceChoices are sourceChoices for an organization's or a
// project's Rules: a workspace's connection counts on the workspace's own
// (docconnect.OfferedForWorkspace), and nowhere else, as only pages listed
// there or on a repository's are read through it.
func levelSourceChoices(ctx context.Context, s *Server, c *levelCall) []sourceChoice {
	return sourceChoices(levelOffered(ctx, s, c))
}

// levelOffered says whether a source counts as connected on c's Rules
// (docconnect.OfferedForWorkspace), read from the database only.
func levelOffered(ctx context.Context, s *Server, c *levelCall) func(sources.DocSource) bool {
	var st docconnect.Store
	if c.ref.Kind == levels.Org {
		if cs := s.connectionStore(); cs != nil {
			st = cs
		}
	}
	return func(src sources.DocSource) bool { return docconnect.OfferedForWorkspace(ctx, st, src, c.ref.ID) }
}

// levelNotConnected are the workspace's Rules lines for the sources that
// read through its connection, have none and have a document listed that
// the viewer sees (listed, as refSources) (#1141): with a link to its
// Documents for whoever may change its rules (an admin of the workspace),
// "Ask an admin of the workspace." for anyone else. Only a workspace's
// own Rules list pages read through it, so a project's has none.
func levelNotConnected(ctx context.Context, s *Server, c *levelCall, listed []string, canEdit bool) []docconnect.NotConnected {
	if c.ref.Kind != levels.Org {
		return nil
	}
	href := ""
	if canEdit {
		href = docsSettingsLink(orgPageOf("", c.target.Owner))
	}
	return docconnect.NotConnectedLines(sources.Default.All(), levelOffered(ctx, s, c), "workspace", listed, href)
}

// houseRulesRefusal is why the person on r may not do that (changing, moving)
// to the house rules at c's level, to go after "Nothing was saved"; code 0:
// they may.
func houseRulesRefusal(ctx context.Context, s *Server, r *http.Request, c *levelCall, doing string) (code int, why string) {
	grant, ed := s.settingsAccess(ctx, r, c)
	switch {
	case !ed.OK && ed.Failed:
		return http.StatusServiceUnavailable, ". " + ed.Why
	case !ed.OK:
		return http.StatusForbidden, ". " + ed.Why
	case grant:
		return http.StatusForbidden, ": " + doing + " house rules needs " + codeHostRoleWho(c) + "."
	}
	return 0, ""
}

// prefillFromBox puts what was typed in Knowledge's box into the form it
// opens: a sentence into the new rule, a link or file into the new document
// (the sources knowledge.Open gives; any other value counts as words).
// It saves nothing; a form posted back keeps what was posted instead.
func prefillFromBox(a *agentRulesView, r *http.Request) {
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get(knowledge.TextField))
	if text == "" || len(text) > 2000 {
		return
	}
	if as := q.Get(knowledge.AsField); as == "web" || as == "git" { // a link or a file: the box said where it is
		a.NewRefAddress, a.NewRefSource = text, as
		return
	}
	a.NewText = text
}

// Picking pages of a connected app for the workspace's own rules
// (docs/design/knowledge/README.md, "The picker"), with the same list as a
// repository's Knowledge (knowledge.ListPages).

// pagesFor lists pages through the workspace connections the server
// keeps, their secrets opened with its sealer, each call checked against
// the connection's scope and logged for org, by the person by.
func pagesFor(s *Server, org, by string) *docconnect.Pages {
	p := &docconnect.Pages{Client: s.pageClient}
	if st := s.connectionStore(); st != nil {
		p.Store = st
	}
	if sealer := s.Launch.Sealer; sealer != nil {
		p.Open = func(ctx context.Context, c store.Connection) (map[string]string, error) {
			return openSecrets(ctx, sealer, c)
		}
	}
	p.Guard = func(c store.Connection, forRepo string) *integration.Guard {
		src, ok := sources.Default.Lookup(c.Integration)
		if !ok {
			return nil // docconnect's own check of the connection's scope
		}
		spec := src.Spec()
		return levelGuard(s, spec, c, spec.Title+" for this workspace", "A workspace admin can widen it.", org, forRepo, forRepo, by)
	}
	return p
}

// pageConnectAt is the way to connecting the app name on the Documents of
// the workspace whose page is at page (label, the words on it).
func pageConnectAt(page, label, name string) *ui.Action {
	return &ui.Action{Label: label, Href: docsSettingsLink(page) + "&connect=" + url.QueryEscape(name)}
}

// levelPagesPath is where the workspace's own rules ask for the pages of an
// app: its Knowledge's list (GET /w/{owner}/knowledge/pages).
const levelPagesPath = "/" + orgTabKnowledge + "/pages"

// levelPagePlace is the workspace's own rules (at the page base, of the
// workspace c) as a place to list pages for: only what the workspace's own
// connection may read, with no repository named.
func levelPagePlace(ctx context.Context, s *Server, r *http.Request, c *levelCall, base string) knowledge.PagePlace {
	return knowledge.PagePlace{Offered: levelOffered(ctx, s, c), Here: "this workspace", Pages: pagesFor(s, c.target.Owner, s.user(r)),
		Where: func() docconnect.Place { return docconnect.Place{Workspace: c.ref.ID} },
		Ask: func(in, find string, plain bool) string {
			ask := url.Values{knowledge.PickIn: {in}, knowledge.PickFind: {find}, knowledge.PickRead: {"1"}}
			if !plain {
				return base + levelPagesPath + "?" + ask.Encode()
			}
			ask.Set("open", "docs2")
			return base + "/" + orgTabKnowledge + "?" + ask.Encode()
		},
		Connect: func(label, name string) *ui.Action { return pageConnectAt(base, label, name) }}
}

// levelHad says of the workspace's own references how agents already get
// each (knowledge.Had).
func levelHad(own []agentrules.Reference) map[string]string {
	docs := make([]knowledge.Doc, 0, len(own))
	for _, ref := range own {
		docs = append(docs, knowledge.Doc{Ref: ref})
	}
	return knowledge.Had(docs)
}

// levelPickApp is the app q asks for among apps, or the first connected
// one (the first at all when none is).
func levelPickApp(q url.Values, apps []knowledge.App) string {
	if name, ok := knowledge.AppOf(q.Get(knowledge.PickIn)); ok {
		for _, a := range apps {
			if a.Name == name {
				return name
			}
		}
	}
	for _, a := range apps {
		if a.Connected {
			return a.Name
		}
	}
	return apps[0].Name
}

// levelDocPick is the picker of pages in the documents panel of a
// workspace's own rules (a), for someone who may add a document there; nil
// anywhere else, and where no app can be listed (the address is still
// there). Nothing in it waits for an app: the list is asked for by the page
// itself, once. own are the workspace's own references; q is what the
// panel was asked or posted with.
func levelDocPick(ctx context.Context, s *Server, r *http.Request, a *agentRulesView, c *levelCall, own []agentrules.Reference, q url.Values) *knowledge.ScopedPick {
	if c.ref.Kind != levels.Org || !a.CanEdit || !a.RoomRef || a.NoSignIn || a.RefsLocked != "" {
		return nil
	}
	base := strings.TrimSuffix(a.Post, "/rules")
	pl := levelPagePlace(ctx, s, r, c, base)
	apps := pickerApps(s, pl.Offered)
	if len(apps) == 0 {
		return nil
	}
	q = knowledge.PagesOnly(q)
	name := levelPickApp(q, apps)
	v := knowledge.Pick{Heading: "Add from your apps", FindLabel: "Find a page", Page: base + "/" + orgTabKnowledge, Part: base + levelPagesPath,
		In: knowledge.AppIn(name), Find: q.Get(knowledge.PickFind), Fit: knowledge.Fits(len(own)), Target: a.Target, Select: a.Select,
		Save: ui.Action{Label: "Add what is ticked", Post: a.Post, Fields: []ui.Field{{Name: "action", Value: agentRulesAddDocs}, {Name: "setting", Value: a.Setting},
			{Name: "v", Value: a.Version}, {Name: "rv", Value: a.RefsVersion}}},
		Paste: &ui.Action{Label: "Paste an address", Href: "#new_ref_address"}}
	v.Apps = knowledge.AppOptions(apps, v.In)
	had := levelHad(own)
	v.List = knowledge.ListPages(ctx, pl, q, had, name, false, knowledge.Rows("", nil, q, had))
	return &knowledge.ScopedPick{Pick: v} // everyone in the workspace gets it: no question
}

// levelPickedPages puts the pages ticked in the workspace's picker into f,
// to be saved exactly as a pasted link to each is, with the same checks; a
// file or skill sent along is dropped. false: no page is ticked, or c isn't
// a workspace.
func levelPickedPages(r *http.Request, c *levelCall, f *agentRulesForm) bool {
	f.newRefs = knowledge.PickedDocs(knowledge.PagesOnly(r.PostForm))
	return c.ref.Kind == levels.Org && len(f.newRefs) > 0
}

// workspacePages is GET /w/{owner}/knowledge/pages: the list of the pages
// of one app the workspace's own connection may read, for the picker of
// its own rules, and only for someone who may change them: anyone else
// gets no title. It may wait for the app, as nothing else on the page
// does.
func workspacePages(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp := levelSpot{owner: s.ownerSeen(r, r.PathValue("owner"))}
		if sp.owner == "" {
			s.notFound(w, r)
			return
		}
		base := "/w/" + url.PathEscape(r.PathValue("owner"))
		if !isHX(r) { // the page has it open
			q := r.URL.Query()
			q.Set("open", "docs2")
			http.Redirect(w, r, base+"/"+orgTabKnowledge+"?"+q.Encode(), http.StatusSeeOther)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), codehost.ReadTimeout)
		defer cancel()
		c, _, state, missing := s.readLevelPageCall(ctx, r.WithContext(ctx), sp)
		switch {
		case missing || c == nil:
			s.notFound(w, r)
			return
		case state != nil:
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Mergepace can't read this workspace just now: "+state.Text, http.StatusServiceUnavailable)
			return
		case s.Auth == nil || c.ref.Kind != levels.Org:
			http.Error(w, "Only the workspace's admins can add documents, once people sign in.", http.StatusForbidden)
			return
		}
		if code, why := houseRulesRefusal(ctx, s, r, c, "adding documents to"); code != 0 {
			http.Error(w, "Nothing was listed"+why, code)
			return
		}
		own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
		q := knowledge.PagesOnly(r.URL.Query())
		had := levelHad(own)
		rows := knowledge.Rows("", nil, q, had)
		l := knowledge.PickList{Rows: rows, Say: "Pick an app to list its pages, or paste a link."}
		if name, ok := knowledge.AppOf(q.Get(knowledge.PickIn)); ok {
			l = knowledge.ListPages(ctx, levelPagePlace(ctx, s, r, c, base), q, had, name, true, rows)
		}
		w.Header().Set("Cache-Control", "no-store")
		s.renderHX(w, r, "levels", "docpick-list", l)
	}
}
