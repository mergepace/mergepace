package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/merging"
)

// What a post of a workspace's settings does (field act); a value is set in
// its side panel (panelsave.go).
const (
	orgActLock    = "lock"
	orgActRestore = "restore"
)

// levelRulesPost is POST /w/{owner}/rules: Restore (and its Undo) of a recent
// change, the workspace's own rules for agents and who may add to them, and
// Move it of repeated rules. For a project it refuses: a project holds no
// settings. The admin check is made again here, fresh, whatever the page
// showed; anything looser is asked first.
func (s *Server) levelRulesPost(project bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		sp := levelSpot{owner: s.ownerSeen(r, r.PathValue("owner"))}
		if project {
			sp.project = r.PathValue("project")
			if !projectIDShape(sp.project) {
				sp.owner = ""
			}
		}
		if sp.owner == "" {
			s.notFound(w, r)
			return
		}
		s.levelRulesSave(w, r, sp)
	}
}

// levelRulesSave is levelRulesPost for sp. The answer is the page the press
// was on, with its panel open.
func (s *Server) levelRulesSave(w http.ResponseWriter, r *http.Request, sp levelSpot) {
	setting := levels.Setting(r.PostFormValue("setting"))
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c, repos, state, missing := s.readLevelPageCall(ctx, r, sp)
	tab, open := orgTabLinked, "ws4"
	switch {
	case sp.project != "":
		tab, open = orgTabHome, ""
	case setting == levels.AgentRules:
		tab, open = orgTabKnowledge, "addrule"
	}
	back := func(code int, res levelResult) { s.renderLevel(w, r, sp, tab, code, &res, open) }
	fail := func(code int, problem string) { back(code, levelResult{Problem: problem}) }
	switch {
	case missing:
		s.notFound(w, r)
		return
	case state != nil:
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+state.Text)
		return
	case sp.project != "":
		// A project's settings, rules and pauses were copied onto its
		// repositories when projects became groups (#326): it takes no
		// change, whatever the post is.
		fail(http.StatusGone, "Nothing was saved. "+store.ErrProjectNoSettings.Error())
		return
	case setting == levels.AgentRules && r.PostFormValue("repeated") != "":
		s.levelRepeatedPost(ctx, w, r, sp, c, repos)
		return
	case setting == levels.AgentRules && r.PostFormValue("act") != orgActLock:
		s.levelAgentRulesSave(ctx, w, r, sp, c)
		return
	}
	grant, ed := s.settingsAccess(ctx, r, c)
	c.grant = grant
	if !ed.OK {
		code := http.StatusForbidden
		if ed.Failed {
			code = http.StatusServiceUnavailable
			w.Header().Set("Retry-After", "60")
		}
		fail(code, "Nothing was saved. "+ed.Why)
		return
	}
	d, ok := levels.Lookup(setting)
	if !ok || setting == levels.References {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: that isn't one of the settings here.")
		return
	}
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	if err != nil || version != c.own.Version(setting) {
		fail(http.StatusConflict, s.levelConflictText(ctx, c, setting))
		return
	}
	switch r.PostFormValue("act") {
	case orgActRestore:
		s.orgRestore(ctx, w, r, c, d, back)
	case orgActLock:
		s.orgLock(ctx, w, r, c, d, back)
	default:
		fail(http.StatusUnprocessableEntity, levelPickText)
	}
}

// levelConflictText is what a post sent with a version that moved says:
// when the setting last changed at the call's level, in the design's
// words ("Someone else changed this at 14:02. …"), or, when that can't be
// read, levelStaleText.
func (s *Server) levelConflictText(ctx context.Context, c *levelCall, setting levels.Setting) string {
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	rc, ok := db.(recentChangesStore)
	if !ok {
		return levelStaleText
	}
	ctx, cancel := context.WithTimeout(ctx, recentChangesWait)
	defer cancel()
	list, err := rc.RecentChanges(ctx, c.ref, recentChangesShown)
	if err != nil {
		return levelStaleText
	}
	now := c.own.Version(setting)
	for _, ch := range list {
		if ch.Setting == setting && ch.Version == now {
			return conflictText(&store.ConflictError{Setting: setting, Level: c.ref, ChangedAt: ch.At})
		}
	}
	return levelStaleText
}

// conflictText is a save refused because the value changed meanwhile: the
// store's sentence when it knows when, else levelStaleText.
func conflictText(e *store.ConflictError) string {
	if e == nil || e.ChangedAt.IsZero() {
		return levelStaleText
	}
	return e.Error()
}

// orgBack shows the page after a post: the code and what the post left.
type orgBack func(code int, res levelResult)

// orgRestore puts back the value from before the change that made the
// version sent (Restore in Recent changes, and its Undo): "Looser:" first when
// anything gets looser, then the save, saying what changed, with Undo.
func (s *Server) orgRestore(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, back orgBack) {
	version := c.own.Version(d.Setting)
	refuse := func(p *levelProblem) {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		switch {
		case p.code == http.StatusConflict && strings.HasPrefix(p.detail, "Someone else changed this at "):
			back(p.code, levelResult{Problem: p.detail}) // the design's sentence, as it is
		case p.code == http.StatusConflict && p.detail == (&store.ConflictError{}).Error():
			back(p.code, levelResult{Problem: levelStaleText})
		default:
			back(p.code, levelResult{Problem: "Nothing was restored: " + p.detail})
		}
	}
	change, p := s.planRestore(ctx, c, d, version)
	if p != nil {
		refuse(p)
		return
	}
	ck, lines, p := s.undoLooser(ctx, c, d, change)
	lines = looserOnce(lines, s.howMuchLooser(c, d, change))
	if p == nil && c.grant {
		// Only stricter, for an Admin by grant: never a "Looser:" question.
		p = s.grantValueCheck(c, d, ck)
	}
	if p != nil {
		refuse(p)
		return
	}
	before := levelChoiceText(d.Setting, s.orgInForce(c, d))
	fields := []levelField{{"setting", string(d.Setting)}, {"act", orgActRestore}, {"v", strconv.FormatInt(version, 10)}}
	// the yes button sends back a key of the lines it was shown, so a change made
	// meanwhile that changes them asks again rather than saving what wasn't
	// shown.
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		back(http.StatusOK, levelResult{Ask: &levelAsk{Lines: lines, Fields: append(fields, levelField{"confirm", key}), Say: looser.Of(string(d.Setting)).Undo(),
			Keep: "Keep " + before, Moved: r.PostFormValue("confirm") != ""}})
		return
	}
	if p, _ := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		refuse(p)
		return
	}
	by := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "owner", c.target.Owner, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "owner", c.target.Owner, "by", by, "setting", string(d.Setting))
	res := levelResult{Saved: "Restored."}
	if again, ok := s.reread(ctx, r, c); ok {
		res.Saved = "Restored: " + orgRowName(d.Setting) + ": " + before + " → " + levelChoiceText(d.Setting, s.orgInForce(again, d))
		if !c.grant {
			// Undoing a stricter change is looser: not offered to an
			// Admin by grant, who couldn't save it.
			res.Undo = []levelField{{"setting", string(d.Setting)}, {"act", orgActRestore}, {"v", strconv.FormatInt(again.own.Version(d.Setting), 10)}}
		}
	}
	back(http.StatusOK, res)
}

// orgRowName is a setting's name in a "Saved:" line.
func orgRowName(s levels.Setting) string {
	t, _ := orgRowTitle(s)
	return t
}

// orgInForce is d's value in force at the call's organization.
func (s *Server) orgInForce(c *levelCall, d levels.Def) any {
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(chainTo(c), server)
	if err != nil {
		return nil
	}
	return eff.Get(d.Setting).Value
}

// orgLock answers the lock question of the rules for agents, whose form isn't
// a panel's own.
func (s *Server) orgLock(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, back orgBack) {
	done, ask, p := lockLevel(ctx, s, r, c, d, r.PostFormValue("lock"), r.PostFormValue("confirm"))
	switch {
	case p != nil:
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		back(p.code, levelResult{Problem: p.detail})
	case ask != nil:
		back(http.StatusOK, levelResult{Ask: ask})
	case done == "":
		back(http.StatusOK, levelResult{Saved: levelUnchanged})
	default:
		back(http.StatusOK, levelResult{Saved: done})
	}
}

// lockLevel sets what repositories below c's level may do with d to to: ask is
// the confirmation first, with its lines (#216's preview: the levels below that
// stop using their own value, "Looser:" first on an unlock), and done what was
// changed, once confirm says yes to the same lines and versions. done is ""
// when it was that already.
func lockLevel(ctx context.Context, s *Server, r *http.Request, c *levelCall, d levels.Def, to, confirm string) (done string, ask *levelAsk, prob *levelProblem) {
	if levels.Lock(to) == ownLock(c, d.Setting) {
		return "", nil, nil
	}
	plan, p := s.planLock(ctx, c, d, to)
	if p == nil && c.grant {
		p = s.grantLockCheck(c, d, plan)
	}
	if p != nil {
		return "", nil, &levelProblem{code: p.code, detail: "Nothing was changed: " + p.detail}
	}
	if key := lockKey(plan.preview); confirm != key {
		say := looser.Of(looser.Lock)
		switch plan.to {
		case levels.Open:
			say = looser.Of(looser.Unlock)
		case levels.Stricter:
			say = looser.Of(looser.OnlyStricter)
		}
		lines := plan.preview.Lines
		if len(lines) == 0 {
			lines = []string{lockSummary(c.ref, d, plan.to)}
		}
		return "", &levelAsk{Lines: lines, Say: say, Moved: confirm != "",
			Fields: []levelField{{"setting", string(d.Setting)}, {"act", orgActLock}, {"lock", to},
				{"v", strconv.FormatInt(c.own.Version(d.Setting), 10)}, {"confirm", key}}}, nil
	}
	change := store.Change{Setting: d.Setting, Op: store.SetLock, Lock: plan.to, Value: plan.copy, Version: c.own.Version(d.Setting),
		Summary: strings.Join(append([]string{lockSummary(c.ref, d, plan.to)}, plan.preview.Lines...), " ")}
	login, id := s.userID(r)
	if _, err := s.saveAt(ctx, c, heldBy{login: login, id: id}.who(), []store.Change{change}); err != nil {
		if p := appErrorsProblem(err); p != nil {
			return "", nil, &levelProblem{code: p.code, detail: "Nothing was saved: " + p.detail}
		}
		var conflict *store.ConflictError
		if errors.As(err, &conflict) {
			return "", nil, &levelProblem{code: http.StatusConflict, detail: conflictText(conflict)}
		}
		s.Log.Warn("level page: couldn't save the lock", "owner", c.target.Owner, "setting", d.Setting, "err", err)
		return "", nil, &levelProblem{code: http.StatusServiceUnavailable, detail: levelSaveFailedText}
	}
	s.LevelsChanged()
	s.Log.Info("settings lock saved", "owner", c.target.Owner, "by", s.user(r), "setting", string(d.Setting), "lock", to)
	return orgRowName(d.Setting) + ": " + lockDone(plan.to), nil, nil
}

// lockKey is what a lock's confirmation sends back: its lines and the
// versions they were read at, so a change made since asks again.
func lockKey(p lockPreviewOut) string {
	parts := append([]string{p.To}, p.Lines...)
	for _, v := range p.Versions {
		parts = append(parts, v.Level+"|"+strings.ToLower(v.ID)+"|"+strconv.FormatInt(v.Version, 10))
	}
	return undoKey(parts)
}

// levelTryShown bounds the repositories "Try it" offers.
const levelTryShown = 300

// levelTry is "See the values for one repository" under How careful: which repository to try, then the
// page's rules as they combine for it.
type levelTry struct {
	uiMsg
	// Options are the level's repositories the person can see; More says
	// there were more than levelTryShown.
	Options []levelChoice
	More    bool
	// Repo is the repository tried; Lines its rules, each with where its
	// value comes from; Rules its own Merging page, to check a pull request.
	Repo    string
	Lines   []levelTryLine
	Rules   string
	Problem string
	// Page is the Rules tab the question asks on.
	Page string
}

// levelTryLine is one rule of "Try it": its title, value (and lines) and
// where the value comes from.
type levelTryLine struct {
	Title, Value, From string
	Lines              []string
}

// levelTry builds "Try it" for c's level from repos (the level's
// repositories the person can see) and picked, the repository asked
// about (none yet: only the question); orgPlace names the organization.
// A repository that isn't one of them, or isn't at this level any more, is
// refused, never read.
func (s *Server) levelTry(ctx context.Context, r *http.Request, c *levelCall, repos []string, picked, orgPlace string) *levelTry {
	if len(repos) == 0 {
		return nil
	}
	t := &levelTry{}
	found := ""
	for i, repo := range repos {
		if i >= levelTryShown {
			t.More = true
			break
		}
		on := picked != "" && strings.EqualFold(repo, picked)
		if on {
			found = repo
		}
		t.Options = append(t.Options, levelChoice{Value: repo, Title: repo, On: on || (picked == "" && len(repos) == 1)})
	}
	if picked == "" {
		return t
	}
	if found == "" {
		t.Problem = "Pick one of the repositories here."
		return t
	}
	t.Repo, t.Rules = found, repoPath(found)+merging.Editor+"#try-it"
	rc := &levelCall{db: c.db}
	if err := s.readRepoLevel(ctx, r, rc, found); err != nil {
		var p *levelProblem
		if !errors.As(err, &p) {
			s.Log.Warn("level page: couldn't read the repository's settings for Try it", "repo", found, "err", err)
		}
		t.Problem = "Couldn't read the settings of " + found + ". Try again in 1 minute."
		return t
	}
	in := false
	switch c.ref.Kind {
	case levels.Org:
		in = rc.chain.Org != nil && strings.EqualFold(rc.chain.Org.Level.Ref.ID, c.ref.ID)
	}
	if !in {
		place := heldPlace(c.ref)
		if c.ref.Kind == levels.Org {
			place = orgPlace
		}
		t.Problem = found + " isn't in " + place + " any more. Reload the page."
		return t
	}
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(rc.chain.Chain(), server)
	if err != nil {
		t.Problem = "Couldn't read the settings of " + found + ". Try again in 1 minute."
		return t
	}
	if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok && testsGuard(floor) {
		t.Lines = append(t.Lines, levelTryLine{Title: "Nothing merges while tests fail", Value: "Always", From: levelLockedServer})
	}
	for _, x := range orgRuleSettings {
		res := eff.Get(x)
		line := levelTryLine{Title: orgRowName(x), From: tryFrom(res)}
		line.Value, line.Lines = levelValueText(x, res.Value)
		t.Lines = append(t.Lines, line)
	}
	return t
}

// tryFrom says where a value "Try it" shows comes from, in the words of the
// repository's own pages; "" for the workspace's value.
func tryFrom(res levels.Resolved) string {
	var from levels.Ref
	if res.Set {
		from = res.From
	}
	return repoMarker("", from, res.LockedBy).From
}
