package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
)

// Saving a side panel: only what the person changed in it, with the checks
// every change of a setting gets (checkLevelChange, commitLevelChange): their
// right asked fresh, locks from above, the version each value was shown at,
// and "Looser:" first. A choice levels don't hold, and every choice while
// settings at levels are off, goes through updateHeld as today's forms do.

const panelStale = "Nothing was saved: this changed since you opened it. Here it is as it is now. Choose again if you still want to change it."

// panelPost is a panel's POST: Save, Turn off, Use it and Undo. mux draws the
// whole page for a browser without script.
func panelPost(s *Server, mux http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sp, ok := panelSpotOf(s, w, r)
		if !ok {
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		f, ok := sp.feature(s, r.PathValue("id"))
		if !ok || len(f.Asks) == 0 {
			http.Error(w, "There's nothing to save by that name here. Open it again from its page.", http.StatusNotFound)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		save := &panelSave{panelValues: readPanelValues(ctx, s, r, sp), f: f}
		res, code := save.run()
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		switch {
		case isHX(r):
			renderPanel(s, w, r, sp, f, res)
		case code == http.StatusForbidden || code == http.StatusServiceUnavailable:
			http.Error(w, res.Problem, code)
		case code == http.StatusOK && len(res.Ask) == 0:
			http.Redirect(w, r, sp.at(f).Open(f.ID), http.StatusSeeOther)
		default:
			// The question, or what is wrong, in the page with the panel open.
			page := r.Clone(context.WithValue(r.Context(), panelResultKey{}, res))
			page.Method, page.Body, page.ContentLength = http.MethodGet, http.NoBody, 0
			page.Form, page.PostForm = nil, nil
			page.URL, _ = url.Parse(sp.at(f).Open(f.ID))
			page.RequestURI = page.URL.RequestURI()
			mux.ServeHTTP(w, page)
		}
	}
}

// panelSave is one press on f's panel, over the values in force.
type panelSave struct {
	*panelValues
	f featurelist.Feature
}

func refusedPanel(code int, problem string) (panels.Result, int) {
	if !strings.HasPrefix(problem, "Nothing was ") {
		problem = "Nothing was saved: " + problem
	}
	return panels.Result{Problem: problem}, code
}

// mayChange asks the code host again whether the person on the request may
// change settings here; "" when they may.
func (p *panelSave) mayChange() (why string, code int) {
	if p.problem != "" {
		return p.problem, http.StatusServiceUnavailable
	}
	target := levelTarget{Kind: levels.Repo, Repo: p.sp.repo}
	var ed levelEdit
	switch {
	case p.sp.owner != "":
		p.c.grant, ed = p.s.settingsAccess(p.ctx, p.r, p.c)
	default:
		ed = p.s.mayEditLevel(p.ctx, p.r, target)
	}
	switch {
	case ed.OK:
		return "", 0
	case ed.Failed:
		return ed.Why, http.StatusServiceUnavailable
	case ed.Why == "":
		return "Only the repository's admins can change this. Ask one of them.", http.StatusForbidden
	}
	return ed.Why, http.StatusForbidden
}

func (p *panelSave) run() (panels.Result, int) {
	if why, code := p.mayChange(); code != 0 {
		return refusedPanel(code, why)
	}
	form := p.r.PostForm
	if undo := form.Get(panels.UndoField); undo != "" {
		return p.undo(undo)
	}
	changes, problem, wrong := panels.Changes(p.f, p, form)
	switch {
	case problem != "":
		res, code := refusedPanel(http.StatusUnprocessableEntity, problem)
		res.Posted, res.Wrong = form, wrong
		return res, code
	case len(changes) == 0:
		return panels.Result{Note: levelUnchanged}, http.StatusOK
	}
	for _, ch := range changes {
		if ch.Stale {
			return refusedPanel(http.StatusConflict, p.staleText(ch))
		}
	}
	if why := p.refused(changes); why != "" {
		return refusedPanel(http.StatusUnprocessableEntity, why)
	}
	for i := range changes {
		// A queue of the code host's belongs to whoever set it: rules saved
		// here don't take over one from above.
		if rules, ok := changes[i].Value.(mergerule.Policy); ok {
			rules.Queue = p.ownQueue()
			changes[i].Value = rules
		}
	}
	said := changes[0].Said
	if len(changes) > 1 {
		said = strconv.Itoa(len(changes)) + " changes"
	}
	if p.c != nil && !slices.ContainsFunc(changes, func(c panels.Change) bool { return c.Setting == "" }) {
		return p.atLevel(changes, said)
	}
	return p.inRow(changes, said)
}

// ownQueue is the merge queue this level's own rules name.
func (p *panelSave) ownQueue() string {
	if p.c == nil {
		return savedQueue(p.st.Merge)
	}
	own, _ := p.c.own.Level.Settings[levels.Merge].Value.(mergerule.Policy)
	return own.Queue
}

// staleText says that ch's value changed meanwhile, and when.
func (p *panelSave) staleText(ch panels.Change) string {
	if p.c == nil || ch.Setting == "" {
		return panelStale
	}
	if t := p.s.levelConflictText(p.ctx, p.c, ch.Setting); t != levelStaleText {
		return "Nothing was saved. " + t
	}
	return panelStale
}

// refused are the rules a few values have beside their own shape, as today's
// forms hold them; "" when all may be saved.
func (p *panelSave) refused(changes []panels.Change) string {
	for i := range changes {
		ch := &changes[i]
		switch ch.Key {
		case "sources." + config.SourceBuiltin:
			if ch.Text == "on" && p.s.ownList() == nil {
				return msgSourcesNoList
			}
		case "merging.standalone_folders":
			if h := p.s.mergeHoldOf(p.ctx, p.sp.repo); h.unread || h.lock != nil || h.stricter {
				return "the merge rules are locked above this repository, or can't be read just now, so these folders can't change."
			}
		}
		switch ch.Setting {
		case levels.TrustedStatuses:
			list, _ := ch.Value.([]config.TrustedStatus)
			list = slices.Clone(list)
			for j := range list {
				if list[j].ByID != 0 {
					continue
				}
				if p.s.GitHub == nil {
					return ciLookupDown
				}
				id, err := p.s.GitHub.UserID(p.ctx, list[j].By)
				if err != nil {
					return "Mergepace couldn't find the account " + list[j].By + ". Type the account that posts the status, or try again in a minute."
				}
				list[j].ByID = id
			}
			ch.Value = list
		case levels.RiskyFoundOff:
			if p.sp.repo == "" {
				break
			}
			was, _ := p.Value(string(levels.RiskyFoundOff)).V.([]string)
			found := p.s.foundNow(p.ctx, p.sp.repo).Lists.Risky
			next, _ := ch.Value.([]string)
			for _, pattern := range next {
				known := slices.ContainsFunc(was, func(x string) bool { return strings.EqualFold(x, pattern) })
				for _, e := range found {
					known = known || strings.EqualFold(e.Pattern, pattern)
				}
				if !known {
					return pattern + " isn't one of the files Mergepace found. Type it as the list shows it."
				}
			}
		case levels.AppErrorsHelperSees:
			if ch.Text == config.AppErrorsText && (p.sp.repo == "" || !p.s.viewerOrgAdmin(p.ctx, p.r, p.sp.repo)) {
				return config.AppErrorsNeedsOrgAdmin
			}
		}
	}
	return ""
}

// atLevel saves changes at the level read, all or none.
func (p *panelSave) atLevel(changes []panels.Change, said string) (panels.Result, int) {
	var cks []*checkedChange
	var lines []string
	for _, ch := range changes {
		d, _ := levels.Lookup(ch.Setting)
		version := p.c.own.Version(ch.Setting)
		change := store.Change{Setting: ch.Setting, Op: store.SetValue, Value: ch.Value, Version: version}
		if _, gone := ch.Value.(panels.Unset); gone {
			change.Op, change.Value = store.UseParent, nil
		}
		if rules, ok := change.Value.(mergerule.Policy); ok {
			// Trusted reviewers and the brake are settings of their own.
			rules.Reviewers = nil
			change.Value = rules.WithBrake(nil).WithSwitches(nil)
		}
		ck, prob := p.s.checkLevelChange(p.ctx, p.c, d, change)
		if prob == nil && p.c.grant {
			prob = p.s.grantValueCheck(p.c, d, ck)
		}
		if prob != nil {
			return refusedPanel(prob.code, prob.detail)
		}
		cks = append(cks, ck)
		lines = addLines(lines, p.looser(d, ck, change))
		if ch.Setting == levels.SuggestionsApply && ch.Text == config.SuggestionsTry {
			// Trying also saves how far each number may move, in the same save.
			ranges, _, _, prob := learnRangesChange(p.ctx, p.s, p.r, p.c, false)
			if prob != nil {
				return refusedPanel(prob.code, prob.detail)
			}
			if ranges != nil {
				cks = append(cks, ranges)
				lines = addLines(lines, ranges.allLooser())
			}
		}
	}
	if res, ask := p.ask(lines); ask {
		return res, http.StatusOK
	}
	if res, code := p.commit(cks, lines); code != 0 {
		return res, code
	}
	undo := url.Values{}
	if again := p.reread(); again != nil && !p.c.grant {
		for _, ck := range cks {
			undo.Set("s."+string(ck.change.Setting), strconv.FormatInt(again.own.Version(levels.Setting(ck.change.Setting)), 10))
		}
	}
	return panels.Result{Saved: said, Undo: undo.Encode()}, http.StatusOK
}

// ask is the "Looser:" question for lines, until the form confirms exactly
// them.
func (p *panelSave) ask(lines []string) (panels.Result, bool) {
	if len(lines) == 0 {
		return panels.Result{}, false
	}
	key := undoKey(lines)
	if p.r.PostFormValue(panels.ConfirmField) == key {
		return panels.Result{}, false
	}
	return panels.Result{Ask: lines, Confirm: key, Posted: p.r.PostForm}, true
}

func addLines(have, more []string) []string {
	for _, l := range more {
		if !slices.Contains(have, l) {
			have = append(have, l)
		}
	}
	return have
}

// commit saves cks in one save, with their lines of What happened. code is 0
// when they are saved.
func (p *panelSave) commit(cks []*checkedChange, lines []string) (panels.Result, int) {
	login, id := p.s.userID(p.r)
	if prob, _ := p.s.saveLevelChangesAs(p.ctx, heldBy{login: login, id: id}, p.c, cks...); prob != nil {
		detail := prob.detail
		if prob.code == http.StatusConflict && detail == (&store.ConflictError{}).Error() {
			detail = panelStale
		}
		return refusedPanel(prob.code, detail)
	}
	merging := false
	for _, ck := range cks {
		set := levels.Setting(ck.change.Setting)
		d, _ := levels.Lookup(set)
		p.s.levelChangeSavedBy(p.c, d, ck, pagePauseBy(login))
		merging = merging || rulesSetting(set)
	}
	p.after(lines, merging)
	return panels.Result{}, 0
}

// rulesSetting reports whether open pull requests are decided again when s
// changes, as a save on Rules does.
func rulesSetting(s levels.Setting) bool {
	return slices.Contains([]levels.Setting{levels.Merge, levels.Reviewers, levels.RiskyFiles, levels.RiskyFoundOff, levels.AgentDetection}, s)
}

// after makes a save count at once, and logs it.
func (p *panelSave) after(lines []string, merging bool) {
	by := p.s.user(p.r)
	for _, l := range lines {
		p.s.Log.Info("settings change", "repo", p.sp.repo, "owner", p.sp.owner, "by", by, "change", l)
	}
	p.s.Log.Info("settings saved", "repo", p.sp.repo, "owner", p.sp.owner, "by", by, "panel", p.f.ID)
	if p.sp.repo == "" {
		return
	}
	if merging {
		p.s.forgetMerge(p.sp.repo)
		p.s.forgetRulesFacts(p.sp.repo)
		p.s.queueRepoChecks(p.sp.repo)
	}
	p.s.afterSettings(p.sp.repo)
}

// reread is the level as saved now.
func (p *panelSave) reread() *levelCall {
	if p.sp.repo != "" {
		return p.s.undoCall(p.ctx, p.r, p.sp.repo)
	}
	c, ok := p.s.reread(p.ctx, p.r, p.c)
	if !ok {
		return nil
	}
	return c
}

// looser are the "Looser:" lines of a checked change, in the words today's
// forms use. A value nobody set counts as its default: the levels' own
// comparison would call the first value anybody sets looser.
func (p *panelSave) looser(d levels.Def, ck *checkedChange, change store.Change) []string {
	if def, ok := limitOf(d.Setting); ok {
		ck.inForce = p.s.limitLooser(p.c, d, def, p.c.own.Level.Settings[d.Setting].Value, change)
		return ck.allLooser()
	}
	if server, ok := p.defaulted(d.Setting); ok {
		after, known := chainWith(p.c, d, change)
		lines, err := levels.SettingLooser(d.Setting, chainTo(p.c), after, server)
		if !known || err != nil {
			lines = []string{inForceLooserText}
		}
		ck.inForce = lines
	}
	lines := ck.allLooser()
	switch d.Setting {
	case levels.Agents, levels.ClaimMinutes:
		lines = looserOnce(lines, p.s.howMuchLooser(p.c, d, change))
	case levels.RecoveryMode:
		if len(lines) > 0 && change.Value == string(recovery.ModeFix) {
			lines = []string{recoveryLooserText}
		}
	case levels.AppErrorsAct:
		if change.Value == config.AppErrorsFix {
			lines = addLines([]string{errorsLooserText}, lines)
		}
	case levels.AppErrorsHelperSees:
		if change.Value == config.AppErrorsText {
			lines = addLines([]string{errorsSeesLooser(p.s, p.ctx, p.sp.repo, p.eff)}, lines)
		}
	case levels.PlannerTasks:
		if p.sp.repo != "" {
			now, _ := change.Value.(string)
			lines = plannerTasksLooser(p.ctx, p.s, p.sp.repo, plannerTasksInForce(p.eff.Get(levels.PlannerTasks)), now, lines)
		}
	case levels.PRChecklist:
		lines = addLines(lines, p.checklistLooser(change))
	}
	return lines
}

// limitOf is s as a limit whose "Looser:" lines are worked out from its
// numbers (limitLooser).
func limitOf(s levels.Setting) (limitDef, bool) {
	for _, def := range slices.Concat(limitDefs, limitFormDefs, []limitDef{quietDef}) {
		if def.Level == s || def.Key == limitMerges && s == levels.MaxPerHour {
			return def, true
		}
	}
	return limitDef{}, false
}

// defaulted is the server's level with s at its default, for a setting the
// server leaves unset and that has one; ok is false for any other.
func (p *panelSave) defaulted(s levels.Setting) (levels.Level, bool) {
	server, _ := p.s.serverLevel()
	v := panels.Default(s)
	if v == nil || server.Settings[s].IsSet() {
		return levels.Level{}, false
	}
	at := levels.Level{Ref: server.Ref, Settings: maps.Clone(server.Settings)}
	at.Settings[s] = levels.Entry{Value: v}
	return at, true
}

// checklistLooser are the lines of the pull request checklist a change turns
// off or empties.
func (p *panelSave) checklistLooser(change store.Change) []string {
	was, err1 := p.s.valueWith(p.c, mustSetting(levels.PRChecklist), p.c.own.Level.Settings[levels.PRChecklist].Value)
	now, err2 := p.s.valueWith(p.c, mustSetting(levels.PRChecklist), change.Value)
	if err1 != nil || err2 != nil {
		return []string{inForceLooserText}
	}
	a, _ := was.(prchecks.Settings)
	b, _ := now.(prchecks.Settings)
	return checklistLooser(a.InForce(), b.InForce())
}

func mustSetting(s levels.Setting) levels.Def {
	d, _ := levels.Lookup(s)
	return d
}

// inRow saves changes with the repository's saved settings (updateHeld): the
// choices levels don't hold, and all of them while settings at levels are off.
func (p *panelSave) inRow(changes []panels.Change, said string) (panels.Result, int) {
	undo, was := url.Values{}, p.st
	for _, ch := range changes {
		undo.Add("k."+ch.Key, p.textIn(was, ch.Key))
	}
	res, code := p.updateRow(func(st *settings.Settings) string {
		for _, ch := range changes {
			if ch.Setting != "" {
				next, ok := panels.SetSetting(*st, p.base, ch.Setting, ch.Value)
				if !ok {
					return "this value can't be saved on this server yet. Whoever runs it turns on settings at levels."
				}
				*st = next
				continue
			}
			if problem := panels.SetKey(st, p.base, ch.Key, ch.Text); problem != "" {
				return problem
			}
		}
		for _, ch := range changes {
			if problem := panels.Unfinished(ch.Key, *st, p.base); problem != "" {
				return problem
			}
		}
		return ""
	}, func(st settings.Settings) bool {
		return slices.ContainsFunc(changes, func(ch panels.Change) bool { return p.textIn(st, ch.Key) != p.textIn(was, ch.Key) })
	})
	if code != http.StatusOK || len(res.Ask) > 0 {
		return res, code
	}
	for _, ch := range changes {
		undo.Add("k."+ch.Key, p.textIn(p.st, ch.Key))
	}
	res.Saved, res.Undo = said, undo.Encode()
	return res, code
}

// textIn is a key's value in saved settings, as a panel's form holds it.
func (p *panelSave) textIn(st settings.Settings, key string) string {
	if set, ok := panels.SettingOf(key); ok {
		v, _ := levels.ValueNow(st, p.base, set)
		return p.Codec().Text(key, v)
	}
	text, _ := panels.KeyText(key, st, p.base)
	return text
}

// updateRow saves what edit changes, unless moved says somebody else changed
// it since it was read, and leaves the settings as saved in p.st.
func (p *panelSave) updateRow(edit func(*settings.Settings) string, moved func(settings.Settings) bool) (panels.Result, int) {
	by := p.s.heldByOf(p.r)
	if p.c != nil {
		by.versions = heldVersions(p.c.own)
	}
	var problem string
	var lines []string
	stale, asked, merging := false, panels.Result{}, false
	_, after, err := p.s.updateHeld(p.ctx, by, p.sp.repo, func(st *settings.Settings) {
		problem, lines, stale, asked, merging = "", nil, false, panels.Result{}, false
		if moved(*st) {
			stale = true
			return
		}
		next := *st
		if problem = edit(&next); problem != "" {
			return
		}
		lines = p.rowLooser(*st, next)
		if res, ask := p.ask(lines); ask {
			asked = res
			return
		}
		for _, m := range levels.MovedBetween(*st, next, p.base) {
			merging = merging || rulesSetting(m.Setting)
		}
		next.UpdatedBy, next.UpdatedAt = p.s.user(p.r), p.s.now().UTC()
		*st = next
	})
	switch {
	case problem != "":
		return refusedPanel(http.StatusUnprocessableEntity, problem)
	case stale:
		return refusedPanel(http.StatusConflict, panelStale)
	case len(asked.Ask) > 0:
		return asked, http.StatusOK
	case err != nil:
		code := http.StatusUnprocessableEntity
		if errors.Is(err, settings.ErrRepoIDUnknown) {
			code = http.StatusServiceUnavailable
		}
		code, msg, _ := heldRefused(err, code)
		return refusedPanel(code, msg)
	}
	p.st = after
	p.after(lines, merging)
	return panels.Result{}, http.StatusOK
}

// rowLooser are the "Looser:" lines between two saved settings, as today's
// forms ask them.
func (p *panelSave) rowLooser(was, now settings.Settings) []string {
	a, b := was.Apply(p.base), now.Apply(p.base)
	lines := slices.Concat(p.s.questionLooser(was, now), settings.TeamLooser(a, b), settings.PlannerLooser(a, b), settings.ImproverLooser(a, b))
	lines = addLines(lines, looserTexts(mergerule.StandaloneChanges(a.Merging.StandaloneFolders, b.Merging.StandaloneFolders)))
	for _, n := range []struct {
		key     string
		was, is int
	}{{limitPlanner, a.PlannerDailyStarts(), b.PlannerDailyStarts()}, {limitImprove, a.ImproverDailyStarts(), b.ImproverDailyStarts()}} {
		i := slices.IndexFunc(limitDefs, func(d limitDef) bool { return d.Key == n.key })
		if n.is > n.was && i >= 0 && !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, strconv.Itoa(n.is)) }) {
			lines = append(lines, limitDefs[i].Looser(n.was, n.is))
		}
	}
	server, _ := p.s.serverLevel()
	before, err1 := levels.Copy(panels.AnyRepo, was, p.base)
	after, err2 := levels.Copy(panels.AnyRepo, now, p.base)
	if err1 != nil || err2 != nil {
		return addLines(lines, []string{inForceLooserText})
	}
	for _, m := range levels.MovedBetween(was, now, p.base) {
		l, err := levels.SettingLooser(m.Setting, levels.Chain{Repo: &before}, levels.Chain{Repo: &after}, server)
		if err != nil {
			l = []string{inForceLooserText}
		}
		if m.Setting == levels.ClaimMinutes && len(l) == 0 && b.Leases.TTLMinutes > a.Leases.TTLMinutes {
			i := slices.IndexFunc(limitDefs, func(d limitDef) bool { return d.Key == limitClaim })
			l = []string{limitDefs[i].Looser(a.Leases.TTLMinutes, b.Leases.TTLMinutes)}
		}
		if said := m.Setting == levels.Planner || m.Setting == levels.Improver; said && len(lines) > 0 {
			continue // in PlannerLooser's and ImproverLooser's words already
		}
		lines = addLines(lines, l)
	}
	return lines
}

// undo puts back what one save of this panel changed: each setting to the
// value before it (planRestore, as Undo on Rules does) and each other choice
// to its earlier text. Anything looser is asked about first.
func (p *panelSave) undo(token string) (panels.Result, int) {
	back, err := url.ParseQuery(token)
	if err != nil {
		return refusedPanel(http.StatusUnprocessableEntity, panelStale)
	}
	var cks []*checkedChange
	var lines []string
	var kept []panels.Change
	for _, key := range sortedNames(back) {
		if set, ok := strings.CutPrefix(key, "s."); ok {
			version, err := strconv.ParseInt(back.Get(key), 10, 64)
			d, known := levels.Lookup(levels.Setting(set))
			if err != nil || !known || p.c == nil || !p.saves(d.Setting) {
				return refusedPanel(http.StatusConflict, panelStale)
			}
			change, prob := p.s.planRestore(p.ctx, p.c, d, version)
			var ck *checkedChange
			var l []string
			if prob == nil {
				ck, l, prob = p.undoLines(d, change)
			}
			if prob == nil && p.c.grant {
				prob = p.s.grantValueCheck(p.c, d, ck)
			}
			if prob != nil {
				return panels.Result{Problem: "Nothing was undone: " + prob.detail}, prob.code
			}
			cks, lines = append(cks, ck), addLines(lines, l)
			continue
		}
		name, ok := strings.CutPrefix(key, "k.")
		two := back[key]
		if !ok || len(two) != 2 || !slices.ContainsFunc(p.f.For(p.Names()).Asks, func(a featurelist.Ask) bool { return a.Key == name }) || p.textIn(p.st, name) != two[1] || p.Value(name).Locked != "" {
			return refusedPanel(http.StatusConflict, panelStale)
		}
		ch := panels.Change{Key: name, Text: two[0]}
		if set, isSetting := panels.SettingOf(name); isSetting {
			value, problem := p.Codec().Put(name, two[0], p.Value(name).V)
			if problem != "" {
				return refusedPanel(http.StatusUnprocessableEntity, problem)
			}
			ch.Setting, ch.Value = set, value
		}
		kept = append(kept, ch)
	}
	if len(cks) == 0 && len(kept) == 0 {
		return refusedPanel(http.StatusUnprocessableEntity, panelStale)
	}
	done := "back as it was"
	if len(kept) > 0 {
		res, code := p.inRow(kept, done)
		res.Undo = ""
		return res, code
	}
	if res, ask := p.ask(lines); ask {
		return res, http.StatusOK
	}
	if res, code := p.commit(cks, lines); code != 0 {
		return res, code
	}
	return panels.Result{Saved: done}, http.StatusOK
}

// undoLines checks a change that puts an earlier value back, with its
// "Looser:" lines: undoLooser's, but a setting that goes back to its default
// is compared with that default and not with nothing.
func (p *panelSave) undoLines(d levels.Def, change store.Change) (*checkedChange, []string, *levelProblem) {
	_, limit := limitOf(d.Setting)
	if _, known := p.defaulted(d.Setting); !limit && !known {
		return p.s.undoLooser(p.ctx, p.c, d, change)
	}
	ck, prob := p.s.checkLevelChange(p.ctx, p.c, d, change)
	if prob != nil {
		return nil, nil, prob
	}
	return ck, p.looser(d, ck, change), nil
}

// saves reports whether the panel saves setting s, itself or with another of
// its values (the ranges a trial needs).
func (p *panelSave) saves(s levels.Setting) bool {
	return s == levels.SuggestionsRanges && p.f.ID == "helper" || slices.ContainsFunc(p.f.Asks, func(a featurelist.Ask) bool {
		set, ok := panels.SettingOf(a.Key)
		return ok && set == s
	})
}

func sortedNames(v url.Values) []string {
	out := make([]string, 0, len(v))
	for k := range v {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
