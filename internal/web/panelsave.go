package web

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/merging"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// Saving a side panel: only what the person changed in it, with the checks
// every change of a setting gets (checkLevelChange, commitLevelChange): their
// right asked fresh, locks from above, the version each value was shown at,
// and "Looser:" first. A choice levels don't hold, and every choice while
// settings at levels are off, goes through updateHeld as today's forms do.

const panelStale = "Nothing was saved: this changed since you opened it. Here it is as it is now. Choose again if you still want to change it."

// panelPost is a panel's POST: Save, Turn off, the yes button and Undo. mux draws the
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
		f, ok := sp.feature(r.Context(), s, r.PathValue("id"))
		saves := f
		if f.ID == "changes" && r.PostForm.Has(panels.UndoField) {
			saves = changesUndo(f)
		}
		kinds := sp.repo != "" && reviewkindsui.Is(f.ID)
		if kinds { // each kind's panel saves the one list
			saves, _ = featurelist.ByID(reviewkindsui.AddID)
		}
		if !ok || len(saves.Asks) == 0 {
			http.Error(w, "There's nothing to save by that name here. Open it again from its page.", http.StatusNotFound)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		save := &panelSave{panelValues: readPanelValues(ctx, s, r, sp), f: saves}
		press := save.run
		if kinds {
			press = func() (panels.Result, int) { return kindsPress(save, sp.at(f), f.ID) }
		}
		res, code := press()
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		switch {
		case isHX(r):
			if zone, ok := quiethours.ZoneNamed(r.PostForm.Get("quiet_hours.zone")); ok && res.Saved != "" {
				r = r.WithContext(context.WithValue(r.Context(), hoursZoneKey{}, zone))
			}
			renderPanel(s, w, r, sp, f, res)
		case res.Saved == "" && (code == http.StatusForbidden || code == http.StatusServiceUnavailable):
			http.Error(w, res.Problem, code)
		case code == http.StatusOK && len(res.Ask) == 0:
			keepPanelSaved(s, w, sp.at(f).Self, res)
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

// hoursZoneKey holds the time zone hours were just saved in, so the panel
// shows them as they were set, not on the browser's clock.
type hoursZoneKey struct{}

// panelSave is one press on f's panel, over the values in force.
type panelSave struct {
	*panelValues
	f featurelist.Feature
	// job is the connection that gets the panel's job, or loses it again, in
	// this save; nil for none (agentspage.go).
	job *jobChange
	// loose are what gets looser in this save, for its question's words;
	// undoing says it puts an earlier save back.
	loose   []looser.Question
	undoing bool
	// also are the lines about what goes with a value given up and the panel
	// doesn't show (panels.AlsoGoes).
	also []string
	// alone is what a save says first where nobody else can approve, and
	// first that this is the first run's press, which asks it whatever the
	// rules are now.
	alone aloneSave
	first bool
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
	if set := levels.Setting(form.Get("lock_of")); set != "" {
		return p.below(set)
	}
	changes, wrongs := panels.Changes(p.f, p, form)
	for _, ch := range changes {
		if why := p.refusedValue(ch); why != "" {
			wrongs = append(wrongs, panels.Wrong{Key: ch.Key, Text: why})
		}
	}
	if len(wrongs) > 0 {
		return panels.Result{Problem: "Nothing was saved. What to fix is marked below.", Wrongs: wrongs, Posted: form}, http.StatusUnprocessableEntity
	}
	job, why, code := p.jobFor(form, changes)
	if code != 0 {
		res, code := refusedPanel(code, why)
		res.Posted = form
		return res, code
	}
	if p.job = job; len(changes) == 0 && job == nil {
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
	said := ""
	switch len(changes) {
	case 0:
		said = p.f.Name
	case 1:
		said = changes[0].Said
	default:
		said = strconv.Itoa(len(changes)) + " changes"
	}
	if job != nil {
		said += ". " + connName(job.was) + " runs it"
	}
	res, code := p.save(changes, said)
	if code == http.StatusUnprocessableEntity && res.Posted == nil {
		res.Posted = form // what was typed stays
	}
	if res.Saved != "" && form.Get(panels.TurnField) == "off" {
		res.Note = p.jobStays()
	}
	if res.Saved != "" && p.alone.Note != "" {
		res.Note = strings.TrimSpace(res.Note + " " + p.alone.Note)
	}
	return res, code
}

// refusedValue says why a change's new value can't be its setting's at all,
// whoever sets it: out of its range. "" when it can.
func (p *panelSave) refusedValue(ch panels.Change) string {
	if _, gone := ch.Value.(panels.Unset); gone || ch.Setting == "" {
		return ""
	}
	ref := levels.Ref{Kind: levels.Repo, Name: p.sp.repo}
	if p.c != nil {
		ref = p.c.ref
	}
	if err := (levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{ch.Setting: {Value: ch.Value}}}).Validate(); err != nil {
		return err.Error()
	}
	return ""
}

// below answers the press about set that isn't a question of the panel:
// whether repositories may change it (lock_of, a workspace's).
func (p *panelSave) below(set levels.Setting) (panels.Result, int) {
	form := p.r.PostForm
	d, known := levels.Lookup(set)
	if !known || p.c == nil || !p.saves(set) {
		return refusedPanel(http.StatusUnprocessableEntity, "that isn't one of the settings here.")
	}
	if form.Get("v") != strconv.FormatInt(p.c.own.Version(set), 10) {
		return refusedPanel(http.StatusConflict, p.staleText(panels.Change{Setting: set}))
	}
	if p.sp.owner == "" {
		return refusedPanel(http.StatusUnprocessableEntity, "only a workspace says what its repositories may change.")
	}
	done, ask, prob := lockLevel(p.ctx, p.s, p.r, p.c, d, form.Get("lock"), form.Get(panels.ConfirmField))
	switch {
	case prob != nil:
		return refusedPanel(prob.code, prob.detail)
	case ask != nil:
		return panels.Result{Ask: ask.Lines, Say: ask.Say, Confirm: ask.Fields[len(ask.Fields)-1].Value, Posted: form}, http.StatusOK
	case done == "":
		return panels.Result{Note: levelUnchanged}, http.StatusOK
	}
	if again := p.reread(); again != nil {
		p.c = again
	}
	return panels.Result{Saved: done}, http.StatusOK
}

// save saves changes: at the level read those it holds, and in the
// repository's saved settings the rest, after one question for both.
func (p *panelSave) save(changes []panels.Change, said string) (panels.Result, int) {
	var kept []panels.Change
	var cks []*checkedChange
	var lines, asked []string
	for _, ch := range changes {
		asked = append(asked, ch.Key+"="+ch.Text)
		if p.c == nil || ch.Setting == "" {
			kept = append(kept, ch)
			continue
		}
		more, l, prob := p.atLevel(ch)
		if prob != nil {
			return refusedPanel(prob.code, prob.detail)
		}
		cks, lines = append(cks, more...), addLines(lines, l)
		if len(l) > 0 {
			p.loose = append(p.loose, p.inWords(ch))
		}
	}
	if p.alone = p.aloneAfter(cks, kept); p.alone.Line != "" {
		p.also, lines = append(p.also, p.alone.Line), append(lines, p.alone.Line)
	}
	return p.commit(cks, kept, lines, asked, said)
}

// aloneAfter is what to say about the merge rules cks and kept leave in force
// where nobody else can approve; nothing when they don't touch the rules,
// except on the first run.
func (p *panelSave) aloneAfter(cks []*checkedChange, kept []panels.Change) aloneSave {
	for _, ck := range cks {
		if ck.change.Setting == levels.Merge {
			return aloneLevel(p.ctx, p.s, p.r, p.c, ck.change, p.first)
		}
	}
	if p.sp.repo == "" || !p.first && !slices.ContainsFunc(kept, func(ch panels.Change) bool { return ch.Setting == levels.Merge }) {
		return aloneSave{}
	}
	rules, _ := p.Value(string(levels.Merge)).V.(mergerule.Policy)
	if next, problem := p.edited(p.st, kept); problem == "" && slices.ContainsFunc(kept, func(ch panels.Change) bool { return ch.Setting == levels.Merge }) {
		rules = next.Apply(p.base).Merge
	}
	return aloneIn(p.ctx, p.s, p.sp.repo, rules, p.first)
}

// commit asks about lines first, for exactly what asked says, then saves cks
// in one save and kept after it: all of it or none. What would refuse kept is
// asked before cks are saved, and cks go back when kept isn't saved after all.
func (p *panelSave) commit(cks []*checkedChange, kept []panels.Change, lines, asked []string, said string) (panels.Result, int) {
	if len(kept) > 0 {
		next, problem := p.edited(p.st, kept)
		if problem != "" {
			return refusedPanel(http.StatusUnprocessableEntity, problem)
		}
		more := p.rowLooser(p.st, next, kept)
		lines = addLines(lines, more)
		for _, ch := range kept {
			if len(more) > 0 {
				p.loose = append(p.loose, p.inWords(ch))
			}
		}
	}
	if p.job != nil {
		if more := p.job.lines(); len(more) > 0 {
			lines = addLines(lines, more)
			p.loose = append(p.loose, looser.Of(looser.Job))
		}
		asked = append(asked, whoField+"="+p.job.was.ID+" "+connVersion(p.job.was, false))
	}
	if len(lines) > 0 {
		key := undoKey(append(slices.Clone(lines), asked...))
		if p.r.PostFormValue(panels.ConfirmField) != key {
			say := looser.Join(p.loose...)
			if p.undoing {
				say = say.Undo()
			}
			if p.alone.Line != "" {
				say = looser.Of(looser.Alone)
			}
			return panels.Result{Ask: lines, Say: say, Fix: p.alone.Fix, Confirm: key, Posted: p.r.PostForm}, http.StatusOK
		}
	}
	undo := url.Values{}
	if len(cks) > 0 && len(kept) > 0 {
		if res, code := p.rowRefuses(kept, lines); code != 0 {
			return res, code
		}
	}
	if problem, code := p.makeLandLabel(kept); code != 0 {
		return refusedPanel(code, problem)
	}
	if p.job != nil {
		if res, code := p.setJob(p.job); code != 0 {
			return res, code
		}
	}
	if len(cks) > 0 {
		if res, code := p.saveLevel(cks); code != 0 {
			if p.job != nil {
				p.dropJob(p.job, &res)
			}
			return res, code
		}
		if again := p.reread(); again != nil && !p.c.grant {
			for _, ck := range cks {
				undo.Set("s."+string(ck.change.Setting), strconv.FormatInt(again.own.Version(levels.Setting(ck.change.Setting)), 10))
			}
		}
	}
	if len(kept) > 0 {
		was := p.st
		if res, code := p.inRow(kept, lines); code != 0 {
			if len(cks) > 0 && !p.levelBack(cks) {
				p.levelSaved(cks, lines)
				p.halfSaved(&res, cks, undo)
			} else if p.job != nil {
				p.dropJob(p.job, &res)
			}
			return res, code
		}
		for _, ch := range kept {
			if ch.Setting == "" {
				undo["k."+ch.Key] = []string{p.textIn(was, ch.Key), p.textIn(p.st, ch.Key)}
				continue
			}
			before, ok1 := p.ownIn(was, ch.Setting)
			after, ok2 := p.ownIn(p.st, ch.Setting)
			if ok1 && ok2 {
				undo[undoWhole+string(ch.Setting)] = []string{before, shortHash(after)}
			}
		}
	}
	if len(cks) > 0 {
		p.levelSaved(cks, lines)
	}
	if p.job != nil {
		p.keepJob(p.job)
		undo.Set(undoJob+p.job.was.ID, "1")
	}
	return panels.Result{Saved: said, Undo: undo.Encode()}, http.StatusOK
}

// inWords is the question of ch alone, in plain words.
func (p *panelSave) inWords(ch panels.Change) looser.Question {
	if ch.Setting == levels.Merge {
		was, ok1 := p.Value(string(levels.Merge)).V.(mergerule.Policy)
		now, ok2 := ch.Value.(mergerule.Policy)
		if ok1 && ok2 {
			return looser.Merge(was, now)
		}
	}
	if ch.Setting == levels.Mode {
		if to, ok := ch.Value.(string); ok {
			return looser.Mode(to)
		}
	}
	return looser.Of(cmp.Or(string(ch.Setting), ch.Key))
}

// undoWhole goes before a setting kept with the repository (settings at levels
// are off) in an Undo's token: the repository's own value before the save, ""
// for none, and what the save left. One save may change several of its parts.
const undoWhole = "w."

// ownIn is the repository's own value of set in st, "" when it has none; ok is
// false when that can't be told.
func (p *panelSave) ownIn(st settings.Settings, set levels.Setting) (own string, ok bool) {
	lvl, err := levels.Copy(panels.AnyRepo, st, p.base)
	if err != nil {
		return "", false
	}
	e := lvl.Settings[set]
	if !e.IsSet() {
		return "", true
	}
	b, err := json.Marshal(e.Value)
	return string(b), err == nil
}

// wholeBack is the change that puts set back to own, from an Undo's token, as
// long as it still has the value that save left (now). The token comes from the
// browser, so it is held to what the panel may save, and everything a save
// checks is checked again after this.
func (p *panelSave) wholeBack(set levels.Setting, own, now string) (panels.Change, bool) {
	d, known := levels.Lookup(set)
	if !known || p.c != nil || !p.saves(set) {
		return panels.Change{}, false
	}
	if cur, ok := p.ownIn(p.st, set); !ok || shortHash(cur) != now {
		return panels.Change{}, false
	}
	ch := panels.Change{Setting: set, Value: panels.Unset{}}
	for _, a := range p.f.For(p.Names()).Asks {
		if of, ok := panels.SettingOf(a.Key); ok && of == set {
			if p.Value(a.Key).Locked != "" {
				return panels.Change{}, false
			}
			ch.Key = cmp.Or(ch.Key, a.Key)
		}
	}
	if own == "" {
		return ch, ch.Key != ""
	}
	v, err := decodeLevelValue(d, json.RawMessage(own))
	if err != nil || !levels.ValidValue(set, v) {
		return panels.Change{}, false
	}
	switch x := v.(type) {
	case []config.TrustedStatus: // an account's ID is only believed when it is saved here now
		cur, _ := p.Value(string(set)).V.([]config.TrustedStatus)
		for i := range x {
			if !slices.Contains(cur, x[i]) {
				x[i].ByID = 0
			}
		}
	case mergerule.Policy:
		x.Queue = p.ownQueue()
		v = x
	}
	ch.Value, ch.Text = v, p.Codec().Text(string(set), v)
	return ch, ch.Key != ""
}

// levelBack puts what saveLevel saved back as it was, and reports whether it
// is; a value somebody else changed since is theirs and stays.
func (p *panelSave) levelBack(cks []*checkedChange) bool {
	changes := make([]store.Change, len(cks))
	for i, ck := range cks {
		changes[i] = ck.change
	}
	login, id := p.s.userID(p.r)
	return p.s.putHeldBack(p.sp.repo, p.c.db, p.c.ref, heldBy{login: login, id: id}, changes, p.c.own.Level)
}

// halfSaved makes res, why what is kept with the repository wasn't saved, say
// what was and couldn't be put back: cks, with undo to put them back.
func (p *panelSave) halfSaved(res *panels.Result, cks []*checkedChange, undo url.Values) {
	if p.job != nil {
		p.keepJob(p.job)
		undo.Set(undoJob+p.job.was.ID, "1")
	}
	var names []string
	for _, ck := range cks {
		names = append(names, mustSetting(levels.Setting(ck.change.Setting)).Name)
	}
	res.Problem = "Only a part was saved. The rest wasn't" + strings.TrimPrefix(res.Problem, "Nothing was saved")
	res.Saved, res.Undo = strings.Join(names, ", "), undo.Encode()
}

// undoJob goes before a connection's ID in an Undo's token: the save gave it
// the panel's job.
const undoJob = "j."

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
		case "mergepace_merges":
			if ch.Text == "on" && !p.base.Merging.Enabled {
				return "this server has Mergepace merging off for every repository (merging.enabled in its .mergepace.yml)."
			}
		case "merging.standalone_folders", "merging.linked_folders":
			if h := p.s.mergeHoldOf(p.ctx, p.sp.repo); h.unread || h.lock != nil || h.stricter {
				return "the merge rules are locked above this repository, or can't be read just now, so these folders can't change."
			}
		}
		if next, ok := ch.Value.(mergerule.Policy); ok {
			was, _ := p.Value(string(levels.Merge)).V.(mergerule.Policy)
			if why := noTestsRefused(p.ctx, p.s, p.sp.repo, was, next); why != "" {
				return why
			}
		}
		switch ch.Setting {
		case levels.Mode:
			if why := p.modeRefused(ch.Value); why != "" {
				return why
			}
		case levels.TrustedStatuses:
			list, _ := ch.Value.([]config.TrustedStatus)
			list = slices.Clone(list)
			for j := range list {
				if list[j].ByID != 0 {
					continue
				}
				id, why, code := statusAccount(p.ctx, p.s, list[j].By)
				if code != 0 {
					return why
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

// atLevel checks ch as a change at the level read, with its "Looser:" lines,
// and saves nothing.
func (p *panelSave) atLevel(ch panels.Change) (cks []*checkedChange, lines []string, prob *levelProblem) {
	d, _ := levels.Lookup(ch.Setting)
	change := store.Change{Setting: ch.Setting, Op: store.SetValue, Value: ch.Value, Version: p.c.own.Version(ch.Setting)}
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
		return nil, nil, prob
	}
	cks, lines = []*checkedChange{ck}, p.looser(d, ck, change)
	if change.Op == store.UseParent {
		also := p.alsoGoes(d, change)
		p.also, lines = append(p.also, also...), addLines(lines, also)
	}
	if ch.Setting == levels.SuggestionsApply && ch.Text == config.SuggestionsTry {
		// Trying also saves how far each number may move, in the same save.
		if ranges := learnRangesChange(p.ctx, p.s, p.c); ranges != nil {
			cks, lines = append(cks, ranges), addLines(lines, ranges.allLooser())
		}
	}
	return cks, lines, nil
}

// alsoGoes names what giving up d here takes with it that the panel doesn't
// show: a level holds a setting whole, so no part of it can stay behind.
func (p *panelSave) alsoGoes(d levels.Def, change store.Change) []string {
	after, known := chainWith(p.c, d, change)
	server, _ := p.s.serverLevel()
	eff, err := levels.Resolve(after, server)
	if !known || err != nil {
		return []string{inForceLooserText}
	}
	own := p.Value(string(d.Setting))
	return panels.AlsoGoes(p.f, p, d.Setting, p.c.own.Level.Settings[d.Setting].Value, eff.Get(d.Setting).Value, own.Above)
}

func addLines(have, more []string) []string {
	for _, l := range more {
		if !slices.Contains(have, l) {
			have = append(have, l)
		}
	}
	return have
}

// saveLevel saves cks in one save. code is 0 when they are saved; levelSaved
// comes once the rest of the save is too.
func (p *panelSave) saveLevel(cks []*checkedChange) (panels.Result, int) {
	login, id := p.s.userID(p.r)
	if prob, _ := p.s.saveLevelChangesAs(p.ctx, heldBy{login: login, id: id}, p.c, cks...); prob != nil {
		detail := prob.detail
		if prob.code == http.StatusConflict && detail == (&store.ConflictError{}).Error() {
			detail = panelStale
		}
		return refusedPanel(prob.code, detail)
	}
	return panels.Result{}, 0
}

// levelSaved adds the lines of What happened of cks, which are saved, and makes
// them count at once.
func (p *panelSave) levelSaved(cks []*checkedChange, lines []string) {
	login, _ := p.s.userID(p.r)
	merging := false
	for _, ck := range cks {
		set := levels.Setting(ck.change.Setting)
		d, _ := levels.Lookup(set)
		merging = merging || rulesSetting(set)
		if set != levels.Mode || p.sp.repo == "" { // a change of mode has a line of its own
			p.s.levelChangeSavedBy(p.c, d, ck, pagePauseBy(login))
		}
	}
	if p.sp.repo != "" {
		if again := p.reread(); again != nil {
			if eff, err := p.s.resolveCall(again); err == nil {
				p.modeMoved(p.eff.Get(levels.Mode).Value, eff.Get(levels.Mode).Value)
			}
		}
	}
	p.after(lines, merging)
}

// rulesSetting reports whether open pull requests are decided again when s
// changes, as a save on Rules does.
func rulesSetting(s levels.Setting) bool {
	return levels.ChangesDecisions(s)
}

// modeMoved tells everything that reads the mode that a save changed it, as
// setMode does.
func (p *panelSave) modeMoved(was, now any) {
	from, _ := was.(string)
	to, _ := now.(string)
	before, after := settings.Settings{Mode: fileMode(p.s.Config, from)}, settings.Settings{Mode: fileMode(p.s.Config, to)}
	if before.ModeNow() != after.ModeNow() {
		p.s.modeSaved(p.sp.repo, pagePauseBy(p.s.user(p.r)), before, after)
	}
}

// modeRefused is why the mode can't become to here, as setMode refuses it:
// the server's file, or a check the code host requires.
func (p *panelSave) modeRefused(to any) string {
	mode, _ := to.(string)
	if p.sp.repo == "" || mode == "" {
		return ""
	}
	if msg := fileModeRefuses(p.s.Config, mode); msg != "" {
		return msg
	}
	if mode == settings.ModeWatch {
		if err := p.s.requiredForWatch(p.ctx, p.sp.repo); err != nil {
			return err.Error()
		}
	}
	return ""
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
	case levels.Merge:
		cur, _ := p.eff.Get(levels.Merge).Value.(mergerule.Policy)
		next, ok := change.Value.(mergerule.Policy)
		if change.Value == nil && p.sp.repo != "" { // back to the workspace's
			if v, err := p.s.valueWith(p.c, d, nil); err == nil {
				next, ok = v.(mergerule.Policy)
			}
		}
		if ok {
			if own := p.leavingOwn(cur, next); len(own) > 0 { // all of it, as Rules asked
				lines = own
			} else if said := p.answerAsks(cur, next); len(said) > 0 {
				lines = said
			}
		}
	case levels.Agents, levels.ClaimMinutes:
		if p.sp.repo == "" { // howMuchLooser reads a workspace's level only
			lines = looserOnce(lines, p.s.howMuchLooser(p.c, d, change))
		}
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

// answerAsks are the lines of picking another answer of How careful, in the
// answers' own sentences, as a pick on Rules asks (answerLines); none when
// either set isn't ready-made, or for another panel.
func (p *panelSave) answerAsks(cur, next mergerule.Policy) []string {
	a, _, ok := mergerule.ReadBack(next)
	if p.f.ID != "level" || p.sp.repo == "" || !ok {
		return nil
	}
	lines, _, err := answerLines(cur, next, mergerule.Changes(cur, a), false)
	if err != nil {
		return nil
	}
	return lines
}

// leavingOwn are the lines of picking a ready-made level over rules of the
// repository's own: what goes, and what gets looser, as a pick on Rules asks
// (answerLines). None when cur is ready-made, or next is not.
func (p *panelSave) leavingOwn(cur, next mergerule.Policy) []string {
	name := func(r mergerule.Policy) bool { return p.Codec().Text(string(levels.Merge), r) != panels.Own }
	if name(cur) || !name(next) {
		return nil
	}
	changes := mergerule.ChangesLines(cur, next)
	if a, _, ok := mergerule.ReadBack(next); ok {
		changes = mergerule.Changes(cur, a)
	}
	lines, _, err := answerLines(cur, next, changes, true)
	if err != nil || len(lines) == 0 {
		return []string{undoCantCompareText}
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

// edited is st with changes made, or what is wrong with one.
func (p *panelSave) edited(st settings.Settings, changes []panels.Change) (settings.Settings, string) {
	for _, ch := range changes {
		if ch.Setting != "" {
			next, ok := panels.SetSetting(st, p.base, ch.Setting, ch.Value)
			if !ok {
				return st, "this value can't be saved on this server yet. Whoever runs it turns on settings at levels."
			}
			st = next
			continue
		}
		if problem := setKept(&st, p.base, ch.Key, ch.Text); problem != "" {
			return st, problem
		}
	}
	for _, ch := range changes {
		if problem := panels.Unfinished(ch.Key, st, p.base); problem != "" {
			return st, problem
		}
	}
	return st, ""
}

// textIn is a key's value in saved settings, as a panel's form holds it.
func (p *panelSave) textIn(st settings.Settings, key string) string {
	if set, ok := panels.SettingOf(key); ok {
		v, _ := levels.ValueNow(st, p.base, set)
		return p.Codec().Text(key, v)
	}
	text, _ := keptText(key, st, p.base)
	return text
}

// rowEdit is st with changes made, for a save that started from was and was
// told yes to the lines yes. stale: somebody else changed one of them since, or
// it would be looser in more than yes says.
func (p *panelSave) rowEdit(st, was settings.Settings, changes []panels.Change, yes []string) (next settings.Settings, problem string, stale bool) {
	for _, ch := range changes {
		if ch.Setting == "" {
			stale = stale || p.textIn(st, ch.Key) != p.textIn(was, ch.Key)
			continue
		}
		a, ok1 := p.ownIn(st, ch.Setting) // whole: ch keeps the parts it doesn't change as they were
		b, ok2 := p.ownIn(was, ch.Setting)
		stale = stale || !ok1 || !ok2 || a != b
	}
	if stale {
		return st, "", true
	}
	if next, problem = p.edited(st, changes); problem != "" {
		return st, problem, false
	}
	return next, "", slices.ContainsFunc(p.rowLooser(st, next, changes), func(l string) bool { return !slices.Contains(yes, l) })
}

// rowRefuses is why inRow would refuse changes now, saving nothing. code is 0
// when it wouldn't.
func (p *panelSave) rowRefuses(changes []panels.Change, yes []string) (panels.Result, int) {
	st, _, err := p.s.editChecked(p.ctx, p.sp.repo)
	if editStop(err) {
		return refusedPanel(http.StatusServiceUnavailable, upperFirst(err.Error()))
	}
	next, problem, stale := p.rowEdit(st, p.st, changes, yes)
	if problem == "" && !stale {
		if err := next.Clean().ValidateOver(st.Clean(), p.base); err != nil {
			problem = err.Error()
		}
	}
	switch {
	case problem != "":
		return refusedPanel(http.StatusUnprocessableEntity, problem)
	case stale:
		return refusedPanel(http.StatusConflict, panelStale)
	}
	return panels.Result{}, 0
}

// inRow saves changes with the repository's saved settings (updateHeld): the
// choices levels don't hold, and all of them while settings at levels are
// off. It saves nothing over a value somebody else changed since it was read,
// or that is looser in more than yes says. code is 0 when they are saved,
// and p.st the settings as saved.
func (p *panelSave) inRow(changes []panels.Change, yes []string) (panels.Result, int) {
	was := p.st
	problem, stale, merging := "", false, false
	before, after, err := p.s.updateHeld(p.ctx, p.s.heldByOf(p.r), p.sp.repo, func(st *settings.Settings) {
		merging = false
		var next settings.Settings
		if next, problem, stale = p.rowEdit(*st, was, changes, yes); problem != "" || stale {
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
	case err != nil:
		code := http.StatusUnprocessableEntity
		if errors.Is(err, settings.ErrRepoIDUnknown) {
			code = http.StatusServiceUnavailable
		}
		code, msg, _ := heldRefused(err, code)
		return refusedPanel(code, msg)
	}
	p.st = after
	if slices.ContainsFunc(changes, func(ch panels.Change) bool { return ch.Setting == levels.Mode }) {
		p.modeMoved(before.Mode, after.Mode)
	}
	p.after(yes, merging || slices.ContainsFunc(changes, func(ch panels.Change) bool { return ch.Setting == "" }))
	return panels.Result{}, 0
}

// rowLooser are the "Looser:" lines between two saved settings, as today's
// forms ask them.
func (p *panelSave) rowLooser(was, now settings.Settings, changes []panels.Change) []string {
	a, b := was.Apply(p.base), now.Apply(p.base)
	lines := slices.Concat(settings.UsageLooser(a, was.Reviewers(), b, now.Reviewers()), p.s.questionLooser(was, now), settings.TeamLooser(a, b), settings.PlannerLooser(a, b), settings.ImproverLooser(a, b), settings.LandLooser(a, b))
	lines = addLines(lines, looserTexts(folderChanges(a, b)))
	lines = append(lines, merging.Writes(switchesOf(was, p.base), switchesOf(now, p.base), hostName)...)
	for _, n := range []struct {
		key     string
		was, is int
	}{{limitPlanner, a.PlannerDailyStarts(), b.PlannerDailyStarts()}, {limitImprove, a.ImproverDailyStarts(), b.ImproverDailyStarts()}} {
		i := slices.IndexFunc(limitDefs, func(d limitDef) bool { return d.Key == n.key })
		if n.is > n.was && i >= 0 && !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, strconv.Itoa(n.is)) }) {
			lines = append(lines, limitDefs[i].Looser(n.was, n.is))
		}
	}
	if !slices.ContainsFunc(changes, func(ch panels.Change) bool { return ch.Setting != "" }) {
		return lines
	}
	before, err1 := levels.Copy(panels.AnyRepo, was, p.base)
	after, err2 := levels.Copy(panels.AnyRepo, now, p.base)
	if err1 != nil || err2 != nil {
		return addLines(lines, []string{inForceLooserText})
	}
	for _, m := range levels.MovedBetween(was, now, p.base) {
		server, known := p.defaulted(m.Setting) // nobody's value is its default, as in looser
		if !known {
			server, _ = p.s.serverLevel()
		}
		l, err := levels.SettingLooser(m.Setting, levels.Chain{Repo: &before}, levels.Chain{Repo: &after}, server)
		if err != nil {
			l = []string{inForceLooserText}
		}
		if m.Setting == levels.ClaimMinutes && len(l) == 0 && b.Leases.TTLMinutes > a.Leases.TTLMinutes {
			i := slices.IndexFunc(limitDefs, func(d limitDef) bool { return d.Key == limitClaim })
			l = []string{limitDefs[i].Looser(a.Leases.TTLMinutes, b.Leases.TTLMinutes)}
		}
		if slices.Contains([]levels.Setting{levels.Planner, levels.Improver, levels.Agents, levels.StartBudget, levels.ReviewParallel}, m.Setting) && len(lines) > 0 {
			continue // said by the lines above already
		}
		switch m.Setting {
		case levels.Merge:
			if own := p.leavingOwn(a.Merge, b.Merge); len(own) > 0 {
				l = own
			}
		case levels.PRChecklist:
			from, _ := levels.ValueNow(was, p.base, m.Setting)
			to, _ := levels.ValueNow(now, p.base, m.Setting)
			x, _ := from.(prchecks.Settings)
			y, _ := to.(prchecks.Settings)
			l = addLines(l, checklistLooser(x.InForce(), y.InForce()))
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
	p.undoing = true
	var cks []*checkedChange
	var lines []string
	var kept []panels.Change
	jobs := false
	for _, key := range sortedNames(back) {
		if strings.HasPrefix(key, "r.") {
			continue // the rule a "s." key of the same setting puts back
		}
		if set, ok := strings.CutPrefix(key, "s."); ok {
			version, err := strconv.ParseInt(back.Get(key), 10, 64)
			d, known := levels.Lookup(levels.Setting(set))
			if err != nil || !known || p.c == nil || !p.saves(d.Setting) {
				return refusedPanel(http.StatusConflict, panelStale)
			}
			var change store.Change
			var prob *levelProblem
			if rule := back.Get("r." + set); rule != "" {
				// One rule of the house rules, or of the documents and skills.
				change, prob = planRuleUndo(p.ctx, p.s, p.c, d, version, rule)
			} else {
				change, prob = p.s.planRestore(p.ctx, p.c, d, version)
			}
			if prob == nil && d.Setting == levels.Mode {
				to, _ := p.s.valueWith(p.c, d, change.Value)
				if why := p.modeRefused(to); why != "" {
					prob = &levelProblem{code: http.StatusConflict, detail: why}
				}
			}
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
			if len(l) > 0 {
				p.loose = append(p.loose, p.inWords(panels.Change{Setting: d.Setting, Value: change.Value}))
			}
			if p.f.ID == "changes" { // "Try changes" saved its ranges in the same save (#960)
				if extra := undoCompanion(p.ctx, p.s, p.c, d.Setting, version); extra != nil {
					cks = append(cks, extra)
				}
			}
			continue
		}
		if id, ok := strings.CutPrefix(key, undoJob); ok {
			job, why, code := p.jobBack(id)
			if code != 0 {
				return refusedPanel(code, why)
			}
			p.job, jobs = job, true
			continue
		}
		if set, ok := strings.CutPrefix(key, undoWhole); ok {
			two := back[key]
			if len(two) != 2 {
				return refusedPanel(http.StatusConflict, panelStale)
			}
			ch, ok := p.wholeBack(levels.Setting(set), two[0], two[1])
			if !ok {
				return refusedPanel(http.StatusConflict, panelStale)
			}
			kept = append(kept, ch)
			continue
		}
		name, ok := strings.CutPrefix(key, "k.")
		two := back[key]
		if !ok || len(two) != 2 || !slices.ContainsFunc(p.f.For(p.Names()).Asks, func(a featurelist.Ask) bool { return a.Key == name }) || p.textIn(p.st, name) != two[1] || p.Value(name).Locked != "" {
			return refusedPanel(http.StatusConflict, panelStale)
		}
		if _, isSetting := panels.SettingOf(name); isSetting { // it goes back whole (undoWhole), or by its history
			return refusedPanel(http.StatusConflict, panelStale)
		}
		kept = append(kept, panels.Change{Key: name, Text: two[0]})
	}
	if len(cks) == 0 && len(kept) == 0 && (!jobs || p.job == nil) {
		return refusedPanel(http.StatusUnprocessableEntity, panelStale)
	}
	if why := p.refused(kept); why != "" {
		return refusedPanel(http.StatusUnprocessableEntity, why)
	}
	res, code := p.commit(cks, kept, lines, []string{token}, "back as it was")
	res.Undo = ""
	return res, code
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
