package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// branchOf is the branch suggestedBranch gives res's task in repo, with
// the naming in force there (the same as the instructions name).
func (s *Server) branchOf(repo string, res route.Result) string {
	if res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
		return ""
	}
	ctx := context.Background()
	b, _ := s.taskBranch(ctx, repo, res, s.namingAt(ctx, repo, s.readRepoID(ctx, repo)))
	return b
}

// namingAt is repo's branch naming in force (agents.branch_name and
// agents.branch_types). When the settings can't be read it is the zero
// Naming, Mergepace's own: the branch is only a suggestion, so a task is
// never held back for it.
func (s *Server) namingAt(ctx context.Context, repo string, rid repoIDRead) settings.Naming {
	if s.Settings == nil {
		return settings.Naming{}
	}
	cfg, _, err := s.configAt(ctx, repo, rid)
	if err != nil {
		return settings.Naming{}
	}
	return settings.NamingOf(cfg)
}

// ---- One pull request at a time (#889) --------------------------------------
//
// docs/design/stats/README.md, "Suggestions that act": routing.one_at_a_time,
// a list of up to 50 files or globs only one open agent pull request at a
// time changes. It is a setting at levels only (levels.OneAtATime): this
// fold on Rules › How work is handed out shows the list in force and saves
// the repository's own at its level, with the checks every level change
// makes (checkLevelChange: range, locks, "only stricter") and admin access
// checked fresh with the code host. Adding a file is stricter and saves at
// once; removing one is looser, so it shows the "Looser:" line first and
// saves only once "Use it" sends it back. The Saved line after it has Undo
// (?saved=all&changed=).

// The actions of the fold (saveSettings), and its fields.
const (
	oneAtATimeAdd    = "one_at_a_time_add"
	oneAtATimeRemove = "one_at_a_time_remove"
	oneAtATimePath   = "path"
)

// oneAtATimeView is the fold "One pull request at a time".
type oneAtATimeView struct {
	Repo string
	// Entries are the list in force, in its order.
	Entries []oneAtATimeEntry
	// Version is the repository level's version of the setting the page
	// was shown with, sent with each change: a page out of date saves
	// nothing.
	Version string
	// CanEdit: an admin, with the levels read and nothing locking the
	// setting above. Note says why there are no controls, when it isn't
	// "not an admin".
	CanEdit bool
	Note    string
	// Problem is why the last change saved nothing; Unchanged says it
	// changed nothing.
	Problem   string
	Unchanged bool
	// Looser are the "Looser:" lines of a removal not saved yet, Ask the
	// file it removes, and Confirm what "Use it" sends back.
	Looser  []string
	Ask     string
	Confirm string
}

// oneAtATimeEntry is one file or glob in force. From names the level above
// it comes from ("" for this repository's own); Fixed: a level above keeps
// it ("only stricter"), so it can't be removed here.
type oneAtATimeEntry struct {
	Path, From string
	Fixed      bool
}

// Open says the fold is drawn open: something in it needs a look.
func (v *oneAtATimeView) Open() bool {
	return v.Problem != "" || len(v.Looser) > 0 || v.Unchanged
}

// Summary is the fold's summary line: the files, or none.
func (v *oneAtATimeView) Summary() string {
	if len(v.Entries) == 0 {
		return "None"
	}
	paths := make([]string, len(v.Entries))
	for i, e := range v.Entries {
		paths[i] = e.Path
	}
	return noTestsWords(paths)
}

// oneAtATimeRead is the setting at repo's level and in force there, read
// fresh. ok is false when it can't be read (no database, the switch off,
// the levels can't be read): no control is shown then (fail closed), and
// note says why.
func (s *Server) oneAtATimeRead(ctx context.Context, repo string) (c *levelCall, res levels.Resolved, note string, ok bool) {
	c, eff, note, ok := s.repoLevelRead(ctx, repo)
	if !ok {
		return nil, levels.Resolved{}, note, false
	}
	return c, eff.Get(levels.OneAtATime), "", true
}

// repoLevelRead is repo's level and the settings in force there, read
// fresh. ok is false when they can't be read (no database, the switch off,
// the levels can't be read), and note says why.
func (s *Server) repoLevelRead(ctx context.Context, repo string) (c *levelCall, eff levels.Effective, note string, ok bool) {
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return nil, levels.Effective{}, "Not available yet: settings at levels aren't in use on this server.", false
	}
	c = &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return nil, levels.Effective{}, "It can't be read just now, so it can't be changed here. Try again in a minute.", false
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		return nil, levels.Effective{}, "It can't be read just now, so it can't be changed here. Try again in a minute.", false
	}
	return c, eff, "", true
}

// oneAtATimeViewFor is the fold for repo; canEdit says the person may change
// the repository's settings.
func (s *Server) oneAtATimeViewFor(ctx context.Context, repo string, canEdit bool) *oneAtATimeView {
	v := &oneAtATimeView{Repo: repo}
	c, res, note, ok := s.oneAtATimeRead(ctx, repo)
	if !ok {
		v.Note = note
		for _, p := range s.Config.Routing.OneAtATime {
			v.Entries = append(v.Entries, oneAtATimeEntry{Path: p, From: "this server", Fixed: true})
		}
		return v
	}
	v.Version = strconv.FormatInt(c.own.Version(levels.OneAtATime), 10)
	list, _ := res.Value.([]string)
	kept, err := s.oneAtATimeKept(c, res)
	if err != nil {
		// What the levels above keep can't be told: no control (fail
		// closed).
		canEdit, v.Note = false, "It can't be read just now, so it can't be changed here. Try again in a minute."
	}
	for _, p := range list {
		e := oneAtATimeEntry{Path: p}
		if at, ok := kept[p]; ok {
			e.From, e.Fixed = heldPlace(at), true
		} else if res.From.Kind != levels.Repo {
			e.From = heldPlace(res.From)
		}
		v.Entries = append(v.Entries, e)
	}
	v.CanEdit = canEdit
	if l := res.LockedBy; l != nil && l.Kind != levels.Repo {
		v.CanEdit, v.Note = false, "Set by "+heldPlace(*l)+", so it can't be changed here."
	}
	return v
}

// oneAtATimeKept is the entries the levels above keep whatever the
// repository's own list says ("only stricter"): those in force when the
// repository lists none, each with the level it comes from.
func (s *Server) oneAtATimeKept(c *levelCall, res levels.Resolved) (map[string]levels.Ref, error) {
	d, _ := levels.Lookup(levels.OneAtATime)
	v, err := s.valueWith(c, d, []string{})
	if err != nil {
		return nil, err
	}
	at := res.From
	if at.Kind == levels.Repo {
		at = levels.Ref{}
	}
	out := map[string]levels.Ref{}
	l, _ := v.([]string)
	for _, p := range l {
		from := at
		for _, f := range res.Floors {
			if fl, _ := f.Value.([]string); slices.Contains(fl, p) {
				from = f.Level
				break
			}
		}
		out[p] = from
	}
	return out, nil
}

// oneAtATimeOwn is the list the repository's own value would hold to keep
// what is in force now: its own value when it sets one, else the list in
// force without what the levels above keep (kept: they apply on top of it
// anyway).
func oneAtATimeOwn(c *levelCall, res levels.Resolved, kept map[string]levels.Ref) []string {
	if e := c.own.Level.Settings[levels.OneAtATime]; e.IsSet() {
		l, _ := e.Value.([]string)
		return slices.Clone(l)
	}
	var out []string
	l, _ := res.Value.([]string)
	for _, p := range l {
		if _, ok := kept[p]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// saveOneAtATime saves a change to the fold (action oneAtATimeAdd or
// oneAtATimeRemove) at the repository's level.
func (s *Server) saveOneAtATime(w http.ResponseWriter, r *http.Request, repo, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	back := func(code int, edit func(v *oneAtATimeView)) {
		f := s.formFor(r, repo)
		if f.OneAtATime == nil {
			f.OneAtATime = s.oneAtATimeViewFor(ctx, repo, f.CanEdit)
		}
		edit(f.OneAtATime)
		w.WriteHeader(code)
		s.renderSettings(w, r, repo, f, "")
	}
	fail := func(code int, problem string) {
		back(code, func(v *oneAtATimeView) { v.Problem = problem })
	}
	if ok, problem := s.mayEdit(ctx, r, repo); !ok {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can change its settings.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	c, res, note, ok := s.oneAtATimeRead(ctx, repo)
	if !ok {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved. "+note)
		return
	}
	d, _ := levels.Lookup(levels.OneAtATime)
	if r.PostFormValue("v") != strconv.FormatInt(c.own.Version(d.Setting), 10) {
		fail(http.StatusConflict, "Nothing was saved: the list changed since the page was shown. Look at it again, then try once more.")
		return
	}
	path := strings.TrimSpace(r.PostFormValue(oneAtATimePath))
	if err := config.OneAtATimeError([]string{path}); err != nil {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: "+err.Error()+".")
		return
	}
	kept, err := s.oneAtATimeKept(c, res)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: Mergepace can't read the settings above this repository just now. Try again in a minute.")
		return
	}
	own := oneAtATimeOwn(c, res, kept)
	inForce, _ := res.Value.([]string)
	next := slices.Clone(own)
	switch {
	case action == oneAtATimeAdd && slices.Contains(inForce, path),
		action == oneAtATimeRemove && !slices.Contains(inForce, path):
		back(http.StatusOK, func(v *oneAtATimeView) { v.Unchanged = true })
		return
	case action == oneAtATimeAdd:
		next = append(next, path)
	default:
		if at, ok := kept[path]; ok {
			fail(http.StatusConflict, "Nothing was saved: "+heldPlace(at)+" keeps "+path+" on the list, so it can't be removed here.")
			return
		}
		next = slices.DeleteFunc(next, func(p string) bool { return p == path })
		if next == nil {
			next = []string{} // none here: not the level above's
		}
	}
	ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: next, Version: c.own.Version(d.Setting)})
	if p != nil {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	lines := ck.allLooser()
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		back(http.StatusOK, func(v *oneAtATimeView) { v.Looser, v.Ask, v.Confirm = lines, path, key })
		return
	}
	if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	by := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", by, "setting", string(d.Setting))
	s.afterSettings(repo)
	http.Redirect(w, r, repoPath(repo)+"/rules?saved="+savedAll+"&changed="+url.QueryEscape(string(d.Setting))+"#saved-line", http.StatusSeeOther)
}

// ---- Handed out first (#892) -------------------------------------------------
//
// docs/design/stats/README.md, "Suggestions that act": routing.first, up to
// config.MaxFirst tasks next_task hands out before the rest (after urgent
// tasks and the focus order), each for at most config.MaxFirstDays days or
// until it is done. It is this repository's own setting (no levels, no lock,
// no stricter direction): every change needs the code host role the other
// settings need (mayEdit, checked fresh), and it saves at once.

// The actions of the fold (saveSettings), and its field.
const (
	firstAdd    = "first_add"
	firstRemove = "first_remove"
	firstRef    = "ref"
)

// firstView is the fold "Handed out first".
type firstView struct {
	Repo    string
	Entries []firstEntry
	CanEdit bool
	// Problem is why the last change saved nothing; Unchanged says it
	// changed nothing; Done says what it changed.
	Problem   string
	Unchanged bool
	Done      string
}

// firstEntry is one task handed out first, and the day it stops.
type firstEntry struct{ Ref, Until string }

// Open says the fold is drawn open: something in it needs a look.
func (v *firstView) Open() bool { return v.Problem != "" || v.Unchanged || v.Done != "" }

// Full says no more tasks can be added.
func (v *firstView) Full() bool { return len(v.Entries) >= config.MaxFirst }

// Summary is the fold's summary line: the tasks, or none.
func (v *firstView) Summary() string {
	if len(v.Entries) == 0 {
		return "None"
	}
	refs := make([]string, len(v.Entries))
	for i, e := range v.Entries {
		refs[i] = e.Ref
	}
	return strings.Join(refs, ", ")
}

// firstViewFor is the fold for repo; canEdit says the person may change the
// repository's settings. Tasks whose time is up aren't listed.
func (s *Server) firstViewFor(repo string, canEdit bool) *firstView {
	v := &firstView{Repo: repo, CanEdit: canEdit}
	for _, f := range config.ActiveFirst(s.Settings.For(repo).First, s.Now()) {
		v.Entries = append(v.Entries, firstEntry{Ref: f.Ref, Until: f.Until.UTC().Format("Mon 2 Jan")})
	}
	return v
}

// saveFirst saves a change to the fold (action firstAdd or firstRemove).
func (s *Server) saveFirst(w http.ResponseWriter, r *http.Request, repo, action string) {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	back := func(code int, edit func(v *firstView)) {
		if inPanel(r) {
			showPressed(s, w, r, repo, "z_first", workPress{first: edit})
			return
		}
		f := s.formFor(r, repo)
		if f.First == nil {
			f.First = s.firstViewFor(repo, f.CanEdit)
		}
		edit(f.First)
		w.WriteHeader(code)
		s.renderSettings(w, r, repo, f, "")
	}
	fail := func(code int, problem string) {
		back(code, func(v *firstView) { v.Problem = problem })
	}
	if ok, problem := s.mayEdit(ctx, r, repo); !ok {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can change its settings.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	ref := config.NormalFirstRef(r.PostFormValue(firstRef))
	if err := config.FirstRefError(ref); err != nil {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: "+err.Error()+".")
		return
	}
	now := s.Now().UTC()
	var problem, done string
	var changed bool
	_, _, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(cur *settings.Settings) {
		problem, done, changed = "", "", false
		list := config.ActiveFirst(cur.First, now) // what ended is dropped with this change
		if action == firstAdd {
			var more bool
			if list, done, more = firstAdded(list, ref, now); !more {
				return // nothing to change
			}
		} else {
			i := slices.IndexFunc(list, func(f config.FirstTask) bool { return strings.EqualFold(f.Ref, ref) })
			if i < 0 {
				return // nothing to change
			}
			list = slices.Delete(slices.Clone(list), i, i+1)
			done = ref + " is no longer handed out first."
		}
		if err := config.FirstError(list, now); err != nil {
			problem, done = err.Error(), ""
			return
		}
		cur.First, changed = list, true
		cur.UpdatedBy, cur.UpdatedAt = s.user(r), now
	})
	if err != nil {
		code, msg, _ := heldRefused(err, saveErrCode(w, err))
		fail(code, msg)
		return
	}
	switch {
	case problem != "":
		fail(http.StatusUnprocessableEntity, "Nothing was saved: "+problem+".")
	case !changed:
		back(http.StatusOK, func(v *firstView) { v.Unchanged = true })
	default:
		s.Log.Info("settings saved", "repo", repo, "by", s.user(r), "setting", "routing.first", "task", ref)
		s.afterSettings(repo)
		back(http.StatusOK, func(v *firstView) { v.Done = done })
	}
}

// firstAdded is list, the tasks handed out first now (config.ActiveFirst),
// with ref handed out first for config.MaxFirstDays from now: added at the
// end, or its time renewed. done says so in words; changed is false (list
// as it was) when ref already goes first that long.
func firstAdded(list []config.FirstTask, ref string, now time.Time) (next []config.FirstTask, done string, changed bool) {
	until := now.Add(config.MaxFirstDays * 24 * time.Hour)
	i := slices.IndexFunc(list, func(f config.FirstTask) bool { return strings.EqualFold(f.Ref, ref) })
	switch {
	case i >= 0 && !list[i].Until.Before(until.Add(-time.Minute)):
		return list, "", false
	case i >= 0:
		next = slices.Clone(list)
		next[i].Until = until
		return next, ref + " is handed out first for " + strconv.Itoa(config.MaxFirstDays) + " more days.", true
	}
	next = append(slices.Clone(list), config.FirstTask{Ref: ref, Until: until})
	return next, ref + " is handed out first until " + until.Format("Mon 2 Jan") + ", or until it is done.", true
}

// GivenUpNote is the sentence a page draws when GivenUp is true.
func (settingsForm) GivenUpNote() string { return givenUpNote }

// LooserUI is what a removal that lets more through asks first: the
// "Looser:" lines with Use it and Cancel; nil when nothing is asked.
func (v *oneAtATimeView) LooserUI() *uiLooser {
	if len(v.Looser) == 0 {
		return nil
	}
	use := uiPostAction("Use it", "/r/"+v.Repo+"/settings", "action", "one_at_a_time_remove", "v", v.Version, "confirm", v.Confirm, "path", v.Ask)
	use.Primary, use.Target = true, "#rules-body"
	return uiLooserAsk("one-at-a-time-looser", use, &uiAction{Label: "Cancel", Href: "/r/" + v.Repo + "/rules#more-one-at-a-time"}, v.Looser...)
}

// Rows are the files held to one pull request at a time, each with Remove
// when the person may change them.
func (v *oneAtATimeView) Rows() []uiRow {
	rows := make([]uiRow, 0, len(v.Entries))
	for _, e := range v.Entries {
		r := uiRow{Title: e.Path}
		if e.From != "" {
			r.Line = "from " + e.From
		}
		if v.CanEdit && !e.Fixed {
			r.Action = uiPostAction("Remove", "/r/"+v.Repo+"/settings", "action", "one_at_a_time_remove", "v", v.Version, "path", e.Path)
			r.Action.Target, r.Action.Aria = "#rules-body", "Remove "+e.Path+": several pull requests may change it at once again"
		}
		rows = append(rows, r)
	}
	return rows
}

// Rows are the tasks handed out first, each with Remove when the person
// may change them.
func (v *firstView) Rows() []uiRow {
	rows := make([]uiRow, 0, len(v.Entries))
	for _, e := range v.Entries {
		r := uiRow{Title: e.Ref, Line: "until " + e.Until}
		if v.CanEdit {
			r.Action = uiPostAction("Remove", "/r/"+v.Repo+"/settings", "action", "first_remove", "ref", e.Ref)
			r.Action.Target, r.Action.Aria = "#rules-body", "Stop handing out "+e.Ref+" first"
		}
		rows = append(rows, r)
	}
	return rows
}

// EmptyUI is what the list shows when it has nothing.
func (v *oneAtATimeView) EmptyUI() *uiEmpty {
	return &uiEmpty{Text: "None yet: a task waits only for pull requests that change the files its Paths line names."}
}

// EmptyUI is what the list shows when it has nothing.
func (v *firstView) EmptyUI() *uiEmpty {
	return &uiEmpty{Text: "None yet: tasks go in the usual order."}
}
