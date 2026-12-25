package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// The Rules tab's actions (field act).
const (
	orgActSet       = "set"
	orgActUseServer = "use_server"
	orgActLock      = "lock"
	orgActRestore   = "restore"
)

// levelRulesPost is POST /w/{owner}/rules, or with project POST
// /w/{owner}/p/{project}/rules: a value picked or typed, "Use this
// server's value" ("Use the organization value"), an answer to the lock
// question, or Restore (and Undo, which is a restore). The admin check is
// made again here, fresh, whatever the page showed; anything looser is
// asked first.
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

// levelRulesSave is levelRulesPost for sp. A setting of the How much tab
// goes back to that tab, with its Change kept open so a stepper can be
// pressed again; an htmx press of it gets 200 whatever happened (the
// problem said inside the card it swaps).
func (s *Server) levelRulesSave(w http.ResponseWriter, r *http.Request, sp levelSpot) {
	setting := levels.Setting(r.PostFormValue("setting"))
	tab := orgTabRules
	if orgHowMuchSetting(setting) {
		tab = orgTabHowMuch
	}
	back := func(code int, res levelResult, open string) {
		if tab == orgTabHowMuch {
			if open == "" && res.Problem == "" {
				open = string(setting)
			}
			if isHX(r) {
				code = http.StatusOK
			}
		}
		if setting == levels.AgentRules && res.agentRules == nil {
			// The lock is in the Rules for agents section: it opens.
			res.agentRules = func(*agentRulesView) {}
		}
		s.renderLevel(w, r, sp, tab, code, &res, open, nil)
	}
	fail := func(code int, problem string) { back(code, levelResult{Problem: problem}, "") }
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c, repos, state, missing := s.readLevelPageCall(ctx, r, sp)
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
	if !ok || !(orgRuleSetting(setting) || orgHowMuchSetting(setting) || setting == levels.AgentRules) {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: that isn't one of the settings on this page.")
		return
	}
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	if err != nil || version != c.own.Version(setting) {
		back(http.StatusConflict, levelResult{Problem: s.levelConflictText(ctx, c, setting)}, string(setting))
		return
	}
	howMuchForm(r, setting)
	switch act := r.PostFormValue("act"); act {
	case orgActSet, orgActUseServer:
		s.orgSetValue(ctx, w, r, c, d, act, back)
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

// orgBack shows the page after a post: the code, what the post left and
// the row whose Change stays open.
type orgBack func(code int, res levelResult, open string)

// orgValueFrom reads the value a post sets for d at the call's level, or
// says what is wrong with it.
func (s *Server) orgValueFrom(c *levelCall, d levels.Def, raw string) (any, string) {
	switch d.Setting {
	case levels.Merge:
		if !slices.Contains(answerNames, raw) {
			return nil, "Nothing was saved: choose one of the four answers."
		}
		server, _ := s.serverLevel()
		eff, err := levels.Resolve(chainTo(c), server)
		if err != nil {
			return nil, "Couldn't read the settings above " + levelThis(c.ref.Kind) + ". Nothing changed. Try again in 1 minute."
		}
		cur, _ := eff.Get(levels.Merge).Value.(mergerule.Policy)
		p, _ := answerPolicy(raw, cur, nil, false)
		// Merge rules at a level hold neither trusted reviewer accounts
		// nor the brake: each is a setting of its own (mergeCarriesOwn).
		p.Reviewers = nil
		return p.WithBrake(nil), ""
	case levels.Mode:
		if !slices.ContainsFunc(modeChoices, func(ch choice) bool { return ch.Value == raw }) {
			return nil, levelPickText
		}
		return raw, ""
	case levels.StopAfterBreak:
		if !slices.ContainsFunc(stopChoices, func(ch choice) bool { return ch.Value == raw }) {
			return nil, levelPickText
		}
		return raw, ""
	case levels.FreshBase, levels.ApprovalCarriesOver, levels.AutoRevert, levels.RerunFailedOnMain:
		if !slices.ContainsFunc(freshBaseChoices, func(ch choice) bool { return ch.Value == raw }) {
			return nil, levelPickText
		}
		return raw == freshBaseOn, ""
	case levels.Train:
		if !slices.ContainsFunc(trainChoices, func(ch choice) bool { return ch.Value == raw }) {
			return nil, levelPickText
		}
		return raw, ""
	case levels.SuggestionsApply:
		return learnValueFrom(c.target.Owner, raw, s.Config.TryOffered(c.target.Owner))
	case levels.RecoveryMode, levels.RecoveryHelper:
		return s.recoveryValueFrom(context.Background(), c, d, raw)
	case levels.Reviewers, levels.RiskyFiles:
		list := words(raw, false)
		if list == nil {
			list = []string{}
		}
		return list, ""
	}
	if orgHowMuchSetting(d.Setting) || d.Setting == levels.TrainSize || recoveryNumberSetting(d.Setting) {
		return s.howMuchValueFrom(c, d, raw)
	}
	return nil, levelPickText
}

// orgSetValue saves a value at the organization, or "Use this server's
// value": "Looser:" first when anything gets looser.
func (s *Server) orgSetValue(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, act string, back orgBack) {
	version := c.own.Version(d.Setting)
	change := store.Change{Setting: d.Setting, Op: store.UseParent, Version: version}
	raw := r.PostFormValue("value")
	if act == orgActSet {
		value, problem := s.orgValueFrom(c, d, raw)
		if problem != "" {
			back(http.StatusUnprocessableEntity, levelResult{Problem: problem}, string(d.Setting))
			return
		}
		if own := c.own.Level.Settings[d.Setting]; own.IsSet() && sameJSON(own.Value, value) {
			back(http.StatusOK, levelResult{Saved: levelUnchanged}, "")
			return
		}
		change = store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: version}
	} else if !c.own.Level.Settings[d.Setting].IsSet() {
		back(http.StatusOK, levelResult{Saved: levelUnchanged}, "")
		return
	}
	fields := []levelField{{"setting", string(d.Setting)}, {"act", act}, {"value", raw}, {"v", strconv.FormatInt(version, 10)}}
	s.orgCommit(ctx, w, r, c, d, change, fields, "Saved", back)
}

// orgRestore puts back the value from before the change that made the
// version sent (Restore in Recent changes here, and Undo).
func (s *Server) orgRestore(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, back orgBack) {
	version := c.own.Version(d.Setting)
	change, p := s.planRestore(ctx, c, d, version)
	if p != nil {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		back(p.code, levelResult{Problem: "Nothing was restored: " + p.detail}, "")
		return
	}
	fields := []levelField{{"setting", string(d.Setting)}, {"act", orgActRestore}, {"v", strconv.FormatInt(version, 10)}}
	s.orgCommit(ctx, w, r, c, d, change, fields, "Restored", back)
}

// orgCommit checks change, asks "Looser:" first when anything gets looser
// (fields are what "Use it" sends back), then saves it and says what
// changed, with Undo.
func (s *Server) orgCommit(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, change store.Change, fields []levelField, done string, back orgBack) {
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p == nil && c.grant {
		// Only stricter, for an Admin by grant: never a "Looser:" question.
		p = s.grantValueCheck(c, d, ck)
	}
	if p != nil {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		back(p.code, levelResult{Problem: "Nothing was saved: " + p.detail}, string(d.Setting))
		return
	}
	// "Use it" sends back a key of the lines it was shown, so a change made
	// meanwhile that changes them asks again rather than saving what
	// wasn't shown.
	// How much's limits the preview doesn't order ask too (levelhowmuch.go).
	preview := ck.allLooser()
	if _, form := limitFormDefByLevel(d.Setting); form {
		preview = nil // the preview counts a level that sets none as looser
	}
	lines := looserOnce(preview, s.howMuchLooser(c, d, change))
	var extra *checkedChange
	var boxes []stepper
	var lockedText []string
	keyLines := lines
	if d.Setting == levels.SuggestionsApply && change.Op == store.SetValue && change.Value == config.SuggestionsTry {
		// Trying changes also saves how far each number may move, as the
		// question's boxes show it.
		var want, locked config.TrialRanges
		var rp *levelProblem
		extra, want, locked, rp = learnRangesChange(ctx, s, r, c, true)
		if rp != nil {
			back(rp.code, levelResult{Problem: "Nothing was saved: " + rp.detail}, string(d.Setting))
			return
		}
		boxes = learnRangeSteppers(want, locked)
		lockedText = learnLockedRanges(locked)
		if l, ok := learnTryLines(s, c, change, extra); ok && len(l) > 0 {
			lines = l
		}
		// The key is of the question as first shown (the boxes' own
		// edits left out), so an admin's edit never asks again.
		keyExtra, _, _, _ := learnRangesChange(ctx, s, r, c, false)
		if l, ok := learnTryLines(s, c, change, keyExtra); ok && len(l) > 0 {
			keyLines = l
		}
	}
	if d.Setting == levels.RecoveryMode && len(lines) > 0 && change.Value == string(recovery.ModeFix) {
		// The design's question, word for word (rules_recovery.go).
		lines = []string{recoveryLooserText}
		keyLines = lines
	}
	if key := undoKey(keyLines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		ask := &levelAsk{Lines: lines, Looser: true, Fields: append(fields, levelField{"confirm", key}), Button: "Use it",
			Keep: "Keep " + levelChoiceText(d.Setting, s.orgInForce(c, d)), Moved: r.PostFormValue("confirm") != ""}
		back(http.StatusOK, levelResult{Ask: ask, Ranges: boxes, RangesText: lockedText}, string(d.Setting))
		return
	}
	before := levelChoiceText(d.Setting, s.orgInForce(c, d))
	if p, retry := commitLevelChanges(ctx, s, r, c, d, ck, extra); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		if p.code == http.StatusConflict && strings.HasPrefix(p.detail, "Someone else changed this at ") {
			// The design's save_conflict sentence, as it is.
			back(http.StatusConflict, levelResult{Problem: p.detail}, string(d.Setting))
			return
		}
		if p.code == http.StatusConflict && p.detail == (&store.ConflictError{}).Error() {
			back(http.StatusConflict, levelResult{Problem: levelStaleText}, string(d.Setting))
			return
		}
		back(p.code, levelResult{Problem: "Nothing was saved: " + p.detail}, string(d.Setting))
		return
	}
	by := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "owner", c.target.Owner, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "owner", c.target.Owner, "by", by, "setting", string(d.Setting))
	res := levelResult{}
	if again, ok := s.reread(ctx, r, c); ok {
		after := levelChoiceText(d.Setting, s.orgInForce(again, d))
		res.Saved = done + ": " + orgRowName(d.Setting) + ": " + before + " → " + after
		if !c.grant {
			// Undoing a stricter change is looser: not offered to an
			// Admin by grant, who couldn't save it.
			res.Undo = []levelField{{"setting", string(d.Setting)}, {"act", orgActRestore}, {"v", strconv.FormatInt(again.own.Version(d.Setting), 10)}}
		}
	} else {
		res.Saved = done + "."
	}
	back(http.StatusOK, res, "")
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

// orgLock answers the lock question: the confirmation first, with its
// lines (#216's preview: the levels below that stop using their own value,
// "Looser:" first on an unlock), then the change once it is confirmed
// with the same lines and versions.
func (s *Server) orgLock(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, back orgBack) {
	to := r.PostFormValue("lock")
	if levels.Lock(to) == ownLock(c, d.Setting) {
		back(http.StatusOK, levelResult{Saved: levelUnchanged}, "")
		return
	}
	plan, p := s.planLock(ctx, c, d, to)
	if p == nil && c.grant {
		p = s.grantLockCheck(c, d, plan)
	}
	if p != nil {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		back(p.code, levelResult{Problem: "Nothing was changed: " + p.detail}, string(d.Setting))
		return
	}
	key := lockKey(plan.preview)
	if sent := r.PostFormValue("confirm"); sent != key {
		button := "Lock it"
		switch plan.to {
		case levels.Open:
			button = "Unlock it"
		case levels.Stricter:
			button = "Use it"
		}
		lines := plan.preview.Lines
		if len(lines) == 0 {
			lines = []string{lockSummary(c.ref, d, plan.to)}
		}
		ask := &levelAsk{Lines: lines, Looser: plan.preview.Looser, Button: button, Keep: "Keep it as it is", Moved: sent != "",
			Fields: []levelField{{"setting", string(d.Setting)}, {"act", orgActLock}, {"lock", to},
				{"v", strconv.FormatInt(c.own.Version(d.Setting), 10)}, {"confirm", key}}}
		back(http.StatusOK, levelResult{Ask: ask}, string(d.Setting))
		return
	}
	change := store.Change{Setting: d.Setting, Op: store.SetLock, Lock: plan.to, Value: plan.copy, Version: c.own.Version(d.Setting),
		Summary: strings.Join(append([]string{lockSummary(c.ref, d, plan.to)}, plan.preview.Lines...), " ")}
	login, id := s.userID(r)
	if _, err := s.saveAt(ctx, c, heldBy{login: login, id: id}.who(), []store.Change{change}); err != nil {
		if p := appErrorsProblem(err); p != nil {
			back(p.code, levelResult{Problem: "Nothing was saved: " + p.detail}, string(d.Setting))
			return
		}
		var conflict *store.ConflictError
		if errors.As(err, &conflict) {
			back(http.StatusConflict, levelResult{Problem: conflictText(conflict)}, string(d.Setting))
			return
		}
		s.Log.Warn("level page: couldn't save the lock", "owner", c.target.Owner, "setting", d.Setting, "err", err)
		w.Header().Set("Retry-After", "60")
		back(http.StatusServiceUnavailable, levelResult{Problem: levelSaveFailedText}, string(d.Setting))
		return
	}
	s.LevelsChanged()
	s.Log.Info("settings lock saved", "owner", c.target.Owner, "by", s.user(r), "setting", string(d.Setting), "lock", to)
	back(http.StatusOK, levelResult{Saved: orgRowName(d.Setting) + ": " + lockDone(plan.to)}, "")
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

// levelTry is the Rules tab's "Try it": which repository to try, then the
// page's rules as they combine for it.
type levelTry struct {
	uiMsg
	// Options are the level's repositories the person can see; More says
	// there were more than levelTryShown.
	Options []levelChoice
	More    bool
	// Repo is the repository tried; Lines its rules, each with where its
	// value comes from; Rules its own Rules page, to check a pull request.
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
	t.Repo, t.Rules = found, "/r/"+found+"/rules#try-it"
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
	case levels.Project:
		in = rc.chain.Project != nil && strings.EqualFold(rc.chain.Project.Level.Ref.ID, c.ref.ID)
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
		res := eff.Get(x.setting)
		line := levelTryLine{Title: orgRowName(x.setting), From: tryFrom(res, orgPlace)}
		line.Value, line.Lines = levelValueText(x.setting, res.Value)
		t.Lines = append(t.Lines, line)
	}
	return t
}

// tryFrom says where a value "Try it" shows comes from; orgPlace names
// the organization.
func tryFrom(res levels.Resolved, orgPlace string) string {
	place := func(l levels.Ref) string {
		if l.Kind == levels.Org {
			return orgPlace
		}
		return heldPlace(l)
	}
	if l := res.LockedBy; l != nil {
		if levelRank(l.Kind) < levelRank(levels.Org) {
			return levelLockedServer
		}
		return "Locked by " + place(*l)
	}
	if !res.Set {
		return levelFromServer
	}
	switch res.From.Kind {
	case levels.Org, levels.Project:
		return "From " + place(res.From)
	case levels.Repo:
		return "Set by the repository itself"
	}
	return levelFromServer
}
