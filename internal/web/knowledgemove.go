package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// "Who gets it?" on a repository's Knowledge page (docs/design/knowledge/
// README.md, "Who gets it?"; #1552): each add panel asks whether only this
// repository gets what is added or everyone in its workspace, and a rule,
// document or skill of the repository's own moves to everyone in one save
// (store.DB.MoveRules), with one Undo. What may be offered is worked out
// from saved facts (repoScope); every save asks again, fresh, whether the
// person may change what everyone gets (houseRulesRefusal).

// repoScope is "Who gets it?" for the person on r on repo's page, with the
// workspace's level it saves at (nil, and the zero Scope, when repo is in
// none or it can't be read: then only this repository is offered).
func repoScope(ctx context.Context, s *Server, r *http.Request, repo string) (knowledge.Scope, *levelCall) {
	owner, _, _ := strings.Cut(repo, "/")
	if s.Settings == nil || !s.levelsOn(ctx) {
		return knowledge.Scope{}, nil
	}
	c, state, missing := s.readOrgCall(ctx, r, owner)
	if c == nil || state != nil || missing || c.ref.Kind != levels.Org {
		return knowledge.Scope{}, nil
	}
	sc := knowledge.Scope{Repo: repo, Workspace: c.target.Owner, Who: codeHostRoleWho(c)}
	if mo := s.levelWorkspaceOf(ctx, c); mo != nil && mo.org.Name != "" {
		sc.Workspace = mo.org.Name
	}
	repos := s.orgPageRepos(ctx, r, c)
	sc.Reach = len(repos)
	for _, x := range repos {
		// The visibility kept already, no read of the code host; one not
		// known counts as public (fail closed).
		if private, ok := s.knownPrivate(x); !ok || !private {
			sc.Public++
		}
	}
	sc.All = s.canEditLevel(ctx, r, c.target, false).OK
	return sc, c
}

// moveLevelVersion is the versions of the workspace's own rules and
// references a move was read at, as MoveFields carries them.
func moveLevelVersion(c *levelCall) string {
	return strconv.FormatInt(c.own.Version(levels.AgentRules), 10) + "-" + strconv.FormatInt(c.own.Version(levels.References), 10)
}

// scopeDesk puts "Who gets it?" on d for repo's panels, with what a move
// of one of the repository's own compares with.
func scopeDesk(ctx context.Context, s *Server, r *http.Request, repo string, d *knowledge.Desk) {
	sc, c := repoScope(ctx, s, r, repo)
	d.Scope = sc
	if c == nil {
		return
	}
	d.MoveLevel = moveLevelVersion(c)
	if st, ok := s.Settings.Get(repo); ok {
		d.MovePrint = store.RulesFingerprint(st.AgentRules, st.AgentReferences)
	}
}

// forAllPanel is the panel an add for everyone answers in, by the action
// the form sent.
func forAllPanel(action string) string {
	switch action {
	case agentRulesAddDoc:
		return knowledge.AddressID
	case agentRulesAddDocs:
		return "docs2"
	}
	return "addrule"
}

// forAllTarget is the workspace's level for an add or a move for everyone
// from repo's page, when the person on r may change what everyone gets,
// asked fresh; else the code and the problem to show after doing.
func forAllTarget(ctx context.Context, s *Server, r *http.Request, repo, doing string) (*levelCall, knowledge.Scope, int, string) {
	sc, c := repoScope(ctx, s, r, repo)
	if c == nil {
		return nil, sc, http.StatusServiceUnavailable, doing + ": Mergepace can't read what everyone in this repository's workspace gets just now. Try again in a minute, or add it for " + repo + " only."
	}
	if !sc.Asks() || !sc.All {
		why := sc.Only()
		if why == "" {
			why = repo + " is the only repository Mergepace keeps in its workspace, so only it gets it."
		}
		return nil, sc, http.StatusForbidden, doing + ". " + why
	}
	if code, why := houseRulesRefusal(ctx, s, r, c, "changing what everyone gets in"); code != 0 {
		return nil, sc, code, doing + why
	}
	return c, sc, 0, ""
}

// knowledgeForAll is an add panel of repo's page saving for everyone in
// its workspace (knowledge.ScopeAll): a rule agents are told, a document
// or skill, or those ticked in the picker, added to the workspace's own.
// The repository's admin check is made already (saveAgentRules).
func knowledgeForAll(s *Server, w http.ResponseWriter, r *http.Request, repo, action string) {
	id := forAllPanel(action)
	answer := func(code int, res panels.Result) { answerKnowledge(s, w, r, repo, id, code, res) }
	problem := func(code int, msg string) {
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		answer(code, panels.Result{Problem: msg, Posted: r.PostForm})
	}
	if action == agentRulesAdd && r.PostFormValue(knowledge.CheckField) == "yes" && strings.TrimSpace(r.PostFormValue(knowledge.WordsField)) != "" {
		answer(http.StatusOK, panels.Result{Posted: r.PostForm}) // its second step says the workspace's rules are told
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was saved")
	if c == nil {
		problem(code, why)
		return
	}
	setting, next, n, empty, why := forAllNext(ctx, s, r, c, repo, action)
	if why != "" {
		problem(http.StatusUnprocessableEntity, "Nothing was saved. "+why)
		return
	}
	ck, p := s.levelRulesChange(ctx, r, c, setting, next, n, empty, c.own.Version(setting))
	if p != nil {
		problem(p.code, "Nothing was saved. "+p.detail)
		return
	}
	if lines := ck.allLooser(); len(lines) > 0 && postedConfirm(r) != looserKey(lines) {
		answer(http.StatusOK, panels.Result{Ask: lines, Confirm: looserKey(lines), Post: repoPath(repo) + "/rules/agent-rules", Posted: r.PostForm})
		return
	}
	login, uid := s.userID(r)
	if p, _ := s.saveLevelChangesAs(ctx, heldBy{login: login, id: uid}, c, ck); p != nil {
		problem(p.code, "Nothing was saved. "+p.detail)
		return
	}
	s.Log.Info("settings saved", "owner", c.target.Owner, "by", s.user(r), "setting", string(setting), "from", repo)
	answer(http.StatusOK, panels.Result{Saved: "for everyone", Did: "Added for everyone in " + sc.Workspace + ". Agents get it from their next request."})
}

// forAllNext is the workspace's own list of setting after the add the form
// sent, with its length and its empty value; why says what is wrong with
// the form. Only the new rule or documents are read from the form: nothing
// it sends can change or remove what the workspace has.
func forAllNext(ctx context.Context, s *Server, r *http.Request, c *levelCall, repo, action string) (setting levels.Setting, next any, n int, empty any, why string) {
	switch action {
	case agentRulesAdd:
		words := strings.TrimSpace(r.PostFormValue(knowledge.WordsField))
		if words == "" {
			return "", nil, 0, nil, "Write the rule first."
		}
		own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
		blocks := nextBlocks(agentrules.Clean(own), agentRulesForm{newTitle: knowledge.Title(words), newText: words, newRoles: splitRoles(r.PostForm[knowledge.RoleField])})
		return levels.AgentRules, blocks, len(blocks), []agentrules.Block{}, ""
	case agentRulesAddDoc, agentRulesAddDocs:
		var f agentRulesForm
		if action == agentRulesAddDoc {
			ref := knowledge.PostedDoc(r.PostForm, repo, false) // a file named alone is this repository's
			if ref.Address == "" {
				return "", nil, 0, nil, "Give the address of the document first."
			}
			f.newRef = &ref
		} else if f.newRefs = knowledge.PickedDocs(r.PostForm); len(f.newRefs) == 0 {
			return "", nil, 0, nil, "Tick a document first."
		}
		if i := slices.IndexFunc(f.newRefs, func(ref agentrules.Reference) bool { return ref.IsSkill() && ref.When == "" }); i >= 0 {
			return "", nil, 0, nil, "Say when agents use " + f.newRefs[i].Name + "."
		}
		if widen, why := levelWidenStep(ctx, s, r, c, levelSpot{owner: c.target.Owner}, f); why != "" || widen != nil {
			// A page of another app reads through the workspace's own
			// connection, which is chosen on the workspace's page.
			return "", nil, 0, nil, "A page from another app is given to everyone on the workspace's Knowledge page, where its connection is chosen. Or add it for this repository only."
		}
		own, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
		refs, why := formReferences(agentrules.CleanReferences(own), f, c.target.Owner, "", s.Auth != nil)
		if why != "" {
			return "", nil, 0, nil, why
		}
		return levels.References, refs, len(refs), []agentrules.Reference{}, ""
	}
	return "", nil, 0, nil, "Reload the page and try again."
}

// knowledgeMoveRoute is where a move of repo's own posts.
func knowledgeMoveRoute(repo string) string { return repoPath(repo) + knowledge.MovePath }

// moveSame is when two rules or documents are the same for a move: as
// "Move it" finds them (levelrepeated.go).
func moveSame() knowledge.Same {
	return knowledge.Same{
		Rule: func(a, b agentrules.Block) bool { return ruleKey(a) == ruleKey(b) },
		Ref:  func(a, b agentrules.Reference) bool { return refKey(a) == refKey(b) },
	}
}

// moveLists are repo's own lists, st, and the workspace's own of c.
func moveLists(c *levelCall, rules []agentrules.Block, refs []agentrules.Reference) knowledge.Lists {
	allRules, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	allRefs, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	return knowledge.Lists{HereRules: agentrules.Clean(rules), AllRules: agentrules.Clean(allRules),
		HereRefs: agentrules.CleanReferences(refs), AllRefs: agentrules.CleanReferences(allRefs)}
}

// knowledgeMove is POST /r/{owner}/{name}/knowledge/move: "Give it to
// everyone in <workspace>" on one of the repository's own told rules,
// documents or skills, and, with back, its Undo. It moves in one save
// (store.DB.MoveRules): added to the workspace's own and removed from the
// repository's, or the other way. The repository's admin check and whether
// the person may change what everyone gets are asked again here, fresh; a
// move of something that changed since it was read is refused, and one
// that makes the workspace's rules looser asks first.
func knowledgeMove(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		repo, ok := s.pathRepo(w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		kind, key, back := r.PostFormValue(knowledge.MoveKind), r.PostFormValue(knowledge.MoveKey), r.PostFormValue(knowledge.MoveBack) != ""
		id := knowledge.Of(knowledge.ToldID, key)
		if kind == knowledge.ScopeDoc {
			id = "docs2"
		}
		problem := func(code int, msg string) {
			if code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "60")
			}
			// A rule's panel that moved says it isn't here any more,
			// under msg.
			answerKnowledge(s, w, r, repo, id, code, panels.Result{Problem: msg})
		}
		if s.Settings == nil {
			problem(http.StatusServiceUnavailable, "Nothing was moved: this server keeps no settings.")
			return
		}
		if ok, p := s.mayEdit(r.Context(), r, repo); !ok {
			if p != "" {
				problem(http.StatusServiceUnavailable, p)
				return
			}
			problem(http.StatusForbidden, "Nothing was moved: only the repository's admins can change its house rules.")
			return
		}
		if !s.settingsReady() {
			problem(http.StatusServiceUnavailable, "Nothing was moved: saved settings are still loading. Try again in a minute.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		moveSave(s, ctx, w, r, repo, kind, key, back, problem)
	}
}

// moveSave is knowledgeMove once the repository's admin check passed.
func moveSave(s *Server, ctx context.Context, w http.ResponseWriter, r *http.Request, repo, kind, key string, back bool, problem func(int, string)) {
	c, sc, code, why := forAllTarget(ctx, s, r, repo, "Nothing was moved")
	if c == nil {
		problem(code, why)
		return
	}
	s.Settings.ReadFresh(repo) // another server copy's change is seen
	st, _ := s.Settings.Get(repo)
	fp := store.RulesFingerprint(st.AgentRules, st.AgentReferences)
	if r.PostFormValue(knowledge.MovePrint) != fp || r.PostFormValue(knowledge.MoveLevel) != moveLevelVersion(c) {
		problem(http.StatusConflict, "Nothing was moved: the rules of "+repo+" or of everyone in "+sc.Workspace+" changed since you opened this. Close this to see them as they are now.")
		return
	}
	addedBy := ""
	if _, uid := s.userID(r); uid != 0 {
		addedBy = strconv.FormatInt(uid, 10)
	}
	m, ok := knowledge.PlanMove(moveLists(c, st.AgentRules, st.AgentReferences), kind, key, back, addedBy, moveSame())
	if !ok {
		problem(http.StatusConflict, "Nothing was moved: it isn't there any more. Close this to see the page as it is now.")
		return
	}
	setting, next, n, empty := movedLevel(m)
	ck, p := s.levelRulesChange(ctx, r, c, setting, next, n, empty, c.own.Version(setting))
	if p != nil {
		problem(p.code, "Nothing was moved. "+p.detail)
		return
	}
	if lines := ck.allLooser(); len(lines) > 0 && postedConfirm(r) != looserKey(lines) {
		answerKnowledge(s, w, r, repo, movedPanel(s, r, repo, m, !back), http.StatusOK,
			panels.Result{Ask: lines, Confirm: looserKey(lines), Post: knowledgeMoveRoute(repo), Posted: r.PostForm})
		return
	}
	mover := s.rulesMover(c)
	if mover == nil {
		problem(http.StatusServiceUnavailable, repeatedNoDBText)
		return
	}
	where := "everyone in " + sc.Workspace
	summary := "Moved " + m.Noun() + " to " + where + "."
	if back {
		summary = "Moved " + m.Noun() + " back here from " + where + "."
	}
	mv := store.RulesMove{Level: c.ref, Who: s.heldByOf(r).who(), Change: ck.change, At: s.Now(), Summary: summary,
		Repos: []store.RulesMoveRepo{{Name: repo, Fingerprint: fp, Rules: m.HereRules, References: m.HereRefs}}}
	if err := mover.MoveRules(ctx, mv); err != nil {
		problem(moveFailed(s, repo, err))
		return
	}
	find := repeatedFind{kind: repeatedRule}
	if m.Kind == knowledge.ScopeDoc {
		find.kind = repeatedRef
	}
	s.repeatedMoved(ctx, r, c, repeatedMove{find: find, ck: ck, repos: mv.Repos})
	moveAnswer(s, ctx, w, r, repo, m, back, summary)
}

// movedLevel is the workspace's setting a move changes, its list after
// the move, the list's length and its empty value.
func movedLevel(m knowledge.Moved) (levels.Setting, any, int, any) {
	if m.Kind == knowledge.ScopeDoc {
		return levels.References, m.AllRefs, len(m.AllRefs), []agentrules.Reference{}
	}
	return levels.AgentRules, m.AllRules, len(m.AllRules), []agentrules.Block{}
}

// moveFailed is what a failed MoveRules says.
func moveFailed(s *Server, repo string, err error) (int, string) {
	var changed *store.RepoRulesChangedError
	var conflict *store.ConflictError
	var refused *store.RefusedError
	switch {
	case errors.As(err, &changed), errors.As(err, &conflict):
		return http.StatusConflict, "Nothing was moved: the rules changed since you opened this. Close this to see them as they are now."
	case errors.As(err, &refused):
		return http.StatusConflict, "Nothing was moved. " + refused.Error()
	}
	s.Log.Warn("knowledge: couldn't move", "repo", repo, "err", err)
	return http.StatusServiceUnavailable, repeatedFailedText
}

// moveAnswer is the panel after a move, saying what moved, with the Undo
// that moves it back (or, after an Undo, over again).
func moveAnswer(s *Server, ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, m knowledge.Moved, back bool, summary string) {
	res := panels.Result{Saved: "moved", Did: summary + " Agents get it from their next request."}
	if _, c := repoScope(ctx, s, r, repo); c != nil {
		st, _ := s.Settings.Get(repo)
		fields := knowledge.MoveFields(m.Kind, m.Key(), store.RulesFingerprint(st.AgentRules, st.AgentReferences), moveLevelVersion(c))
		if !back {
			fields = append(fields, ui.Field{Name: knowledge.MoveBack, Value: "1"})
		}
		res.UndoBy = &ui.Action{Post: knowledgeMoveRoute(repo), Fields: fields}
	}
	answerKnowledge(s, w, r, repo, movedPanel(s, r, repo, m, back), http.StatusOK, res)
}

// movedPanel is the panel of what moved, where it is once here is true (the
// repository's own) or false (the workspace's): a rule's own panel, the
// list of documents for a document (one from the workspace has no panel of
// its own here).
func movedPanel(s *Server, r *http.Request, repo string, m knowledge.Moved, here bool) string {
	if m.Kind != knowledge.ScopeRule {
		return "docs2"
	}
	for _, x := range readKnowledge(r.Context(), s, r, repo).rules() {
		if !x.IsPrinciple() && (x.From == "") == here && x.Title == m.Block.Title && x.Text == m.Block.Text {
			return x.ID
		}
	}
	return knowledge.Of(knowledge.ToldID, m.Key())
}
