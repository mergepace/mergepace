package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Changes to a setting at one level (the settings API, see levels.go).

// ---- Changes ----

// levelChangeBody is a PUT's body: the value, and the version it was read
// at.
type levelChangeBody struct {
	Value   json.RawMessage `json:"value"`
	Version *int64          `json:"version"`
}

// apiLevelSet is PUT /api/v1/levels/settings/{setting}?…: sets the
// level's own value.
func (s *Server) apiLevelSet(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	var body levelChangeBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, levelBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeProblem(w, http.StatusBadRequest, `Send JSON: {"value": …, "version": …}. `+levelVersionText, nil)
		return
	}
	if body.Version == nil {
		writeProblem(w, http.StatusBadRequest, levelVersionText, nil)
		return
	}
	value, err := decodeLevelValue(d, body.Value)
	if err != nil {
		writeProblem(w, http.StatusUnprocessableEntity, err.Error(), nil)
		return
	}
	if mergeCarriesOwn(value) {
		writeProblem(w, http.StatusUnprocessableEntity, levelMergeOwnText, nil)
		return
	}
	s.changeLevel(w, r, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: value, Version: *body.Version}, "")
}

// mergeCarriesOwn reports whether value is merge rules carrying trusted
// reviewer accounts or the brake on merging. Each is a setting of its own
// at levels, with its own locks: one carried inside the rules would go
// round them, so a PUT and a restore of such rules are refused alike.
func mergeCarriesOwn(value any) bool {
	var p mergerule.Policy
	switch v := value.(type) {
	case mergerule.Policy:
		p = v
	case *mergerule.Policy:
		if v == nil {
			return false
		}
		p = *v
	default:
		return false
	}
	return len(p.Reviewers) > 0 || p.MaxPerHour != 0 || p.StopAfterBreak != "" || p.FreshBase != nil || p.ApprovalCarriesOver != nil || p.AutoRevert != nil
}

// levelMergeOwnText refuses merge rules carrying what levels keep as
// settings of their own.
const levelMergeOwnText = "Merge rules at a level don't hold trusted reviewer accounts, the brake on merging, approval carry-over or undoing a bad merge. Leave out reviewers, max_per_hour, stop_after_break, fresh_base, approval_carries_over and auto_revert, and set them with the reviewers, merge.max_per_hour, merge.stop_after_break, merge.fresh_base, merge.approval_carries_over and merge.auto_revert settings."

// apiLevelUseParent is DELETE /api/v1/levels/settings/{setting}?…&version=
// ("Use the [parent] value"): removes the level's own value, keeping its
// lock.
func (s *Server) apiLevelUseParent(w http.ResponseWriter, r *http.Request, c *levelCall) {
	d, ok := settingOf(w, r)
	if !ok {
		return
	}
	vs := r.URL.Query()["version"]
	if len(vs) != 1 {
		writeProblem(w, http.StatusBadRequest, levelVersionText, nil)
		return
	}
	v, err := strconv.ParseInt(vs[0], 10, 64)
	if err != nil || v < 0 {
		writeProblem(w, http.StatusBadRequest, levelVersionText, nil)
		return
	}
	s.changeLevel(w, r, c, d, store.Change{Setting: d.Setting, Op: store.UseParent, Version: v}, "")
}

// decodeLevelValue reads raw into the setting's Go type: unknown fields and
// a missing value are refused.
func decodeLevelValue(d levels.Def, raw json.RawMessage) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, fmt.Errorf("Send a value for %s. To use the level above's value instead, send DELETE with the version.", d.Setting)
	}
	p := reflect.New(d.Type())
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(p.Interface()); err != nil {
		return nil, fmt.Errorf("The value of %s isn't one it can take (%s). Read it with GET to see its shape, then send it again.", d.Setting, jsonProblem(err))
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("Send one value for %s.", d.Setting)
	}
	return p.Elem().Interface(), nil
}

// jsonProblem is a JSON decoding error in a few words, without the value
// sent.
func jsonProblem(err error) string {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		if te.Field != "" {
			return te.Field + " should be " + te.Type.String()
		}
		return "it should be " + te.Type.String()
	}
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return strings.TrimPrefix(err.Error(), "json: ")
	}
	return "it isn't valid JSON"
}

// changeLevel makes change at the call's level for the person on r: only
// a person who may change the level (asked fresh), or, through an Admin
// grant, a change that is stricter on every repository below
// (mayChangeSettings), only what the levels above allow, against the
// version sent. Saving writes history, an audit
// entry and, when merge decisions read the setting, queues their rechecks
// (store.DB.Save). A change with a Summary keeps it as its one line (a
// restore), with the "Looser:" lines added; done is the answer's first
// sentence ("Saved." when empty).
func (s *Server) changeLevel(w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, change store.Change, done string) {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	grant, ok := s.mayChangeSettings(ctx, w, r, c)
	if !ok {
		return
	}
	s.changeLevelAllowed(ctx, w, r, c, d, change, done, grant)
}

// changeLevel after mayChangeSettings allowed it: for a handler that
// checks first itself (a restore, before it reads history), so the
// person's access is asked once. grant: only a grant allowed it, so the
// change must be stricter on every repository below (grantValueCheck).
func (s *Server) changeLevelAllowed(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall, d levels.Def, change store.Change, done string, grant bool) {
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p == nil && grant {
		p = s.grantValueCheck(c, d, ck)
	}
	if p == nil {
		p = s.checkLevelReferences(r, c, ck)
	}
	if p != nil {
		writeProblem(w, p.code, p.detail, p.ext)
		return
	}
	var alone aloneSave
	if d.Setting == levels.Merge {
		alone = aloneLevel(ctx, s, r, c, ck.change, false)
	}
	if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		writeProblem(w, p.code, p.detail, p.ext)
		return
	}
	// The answer is the level as saved now, read again.
	again, ok := s.reread(ctx, r, c)
	out := levelSettingOut{Setting: string(d.Setting), Name: d.Name, Level: levelRefOf(c.ref)}
	if ok {
		if o, err := s.settingOut(again, d); err == nil {
			out = o
		}
	}
	if done == "" {
		done = "Saved."
	}
	out.Message = strings.Join(slices.DeleteFunc(append(append([]string{done}, ck.notes...), alone.Line, alone.Note), func(l string) bool { return l == "" }), " ")
	out.Looser = ck.allLooser()
	writeJSON(w, http.StatusOK, out)
}

// checkedChange is a change that passed its checks and is ready to save,
// with the notes and the "Looser:" lines the checks made: looser are those
// of the levels above (merge rules under a floor), inForce those of the
// value in force at the level, before against after (#3071).
type checkedChange struct {
	change                 store.Change
	notes, looser, inForce []string
}

// allLooser is every "Looser:" line of the change, each once: the levels
// above's first, then the value in force's.
func (ck *checkedChange) allLooser() []string {
	out := slices.Clone(ck.looser)
	for _, l := range ck.inForce {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// checkLevelChange makes every check of a change at the call's level that
// changeLevel makes before it saves, and saves nothing: a problem says what
// is wrong, else the change is ready for saveLevelChange.
func (s *Server) checkLevelChange(ctx context.Context, c *levelCall, d levels.Def, change store.Change) (*checkedChange, *levelProblem) {
	if c.ref.Kind == levels.Group {
		// A project's settings, budgets, rules and pauses moved to its
		// repositories and its workspace (#805, #326): a project takes no
		// new one, gone for good (the store refuses it too).
		return nil, &levelProblem{code: http.StatusGone, detail: store.ErrProjectNoSettings.Error()}
	}
	if change.Op == store.UseParent && c.ref.Kind != levels.Repo {
		// A lock needs a value at its level: refused here, in the
		// store's words, before saving (the store refuses it too).
		if lock := c.own.Level.Settings[d.Setting].Lock; lock != "" && lock != levels.Open {
			return nil, &levelProblem{code: http.StatusConflict, detail: store.UseParentUnderOwnLock(c.ref, d.Name).Error()}
		}
	}
	if c.ref.Kind == levels.Repo {
		if p := s.repoLevelWritable(ctx, c); p != nil {
			return nil, p
		}
	}
	change = stampKindsOn(c, d, change, s.now())
	var notes, looser []string
	if change.Op == store.SetValue {
		if err := (levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{d.Setting: {Value: change.Value}}}).Validate(); err != nil {
			return nil, &levelProblem{code: http.StatusUnprocessableEntity, detail: err.Error()}
		}
		server, _ := s.serverLevel()
		check, p := levelAllowed(c.chain, server, c.ref, d, change.Value)
		if p != nil {
			return nil, p
		}
		notes, looser = check.notes, check.looser
	}
	if c.ref.Kind == levels.Repo {
		// The Settings page's checks across settings (updateHeld): the
		// repository's settings as this change leaves them, against
		// those now.
		if err := s.repoLevelValidOver(c, change); err != nil {
			return nil, &levelProblem{code: http.StatusUnprocessableEntity, detail: err.Error()}
		}
	}
	ck := &checkedChange{notes: notes, looser: looser, inForce: s.inForceLooser(c, d, change)}
	if d.Setting == levels.LeftoverBranches && c.ref.Kind == levels.Repo && len(ck.inForce) > 0 {
		// It deletes more than before: what it would delete now, from the
		// saved look (#1647).
		for _, l := range s.leftoverLines(ctx, c.repo) {
			if strings.HasPrefix(l, "Looser:") {
				ck.inForce = append(ck.inForce, l)
			} else {
				ck.notes = append(ck.notes, l)
			}
		}
	}
	all := ck.allLooser()
	if change.Summary == "" {
		change.Summary = levelSummary(c.ref, d, change.Op, all)
	} else {
		change.Summary = strings.Join(append([]string{change.Summary}, all...), " ")
	}
	ck.change = change
	return ck, nil
}

// stampKindsOn sets, in a change of the kinds of work, when each kind was
// turned on for builders (reviewkinds.StampOn, #1737): from the level's own
// saved kinds, never from what was sent. Every save of a level's kinds, a
// panel's or the settings API's, is checked here first, so the locks and
// "Looser:" lines see the value that is saved.
func stampKindsOn(c *levelCall, d levels.Def, change store.Change, at time.Time) store.Change {
	if d.Setting != levels.Kinds || change.Op != store.SetValue {
		return change
	}
	now, ok := change.Value.([]reviewkinds.Kind)
	if !ok {
		return change
	}
	was, _ := c.own.Level.Settings[levels.Kinds].Value.([]reviewkinds.Kind)
	change.Value = reviewkinds.StampOn(was, now, at)
	return change
}

// inForceLooserText is the "Looser:" line of a change whose value in force,
// before or after, can't be worked out: it counts as looser (fail closed).
const inForceLooserText = "Looser: the settings above can't be used just now, so this may be looser."

// inForceLooser is the "Looser:" lines of change at the call's level, from
// the value in force there before and after it (levels.SettingLooser, the
// preview's words): the chain down to the level, without the levels below.
// A change of any setting gets them, whatever its lock, so an API client
// and the audit row see what gets looser as the pages do, with no extra
// round trip. Values that can't be resolved count as looser.
func (s *Server) inForceLooser(c *levelCall, d levels.Def, change store.Change) []string {
	after, ok := chainWith(c, d, change)
	if !ok {
		return []string{inForceLooserText}
	}
	server, _ := s.serverLevel()
	lines, err := levels.SettingLooser(d.Setting, chainTo(c), after, server)
	if err != nil {
		return []string{inForceLooserText}
	}
	return lines
}

// chainWith is the call's chain down to its own level (chainTo) as change
// leaves it: the level's own value of d set to the change's, or removed
// for "Use the [parent] value"; its lock kept. ok is false at a level it
// doesn't know.
func chainWith(c *levelCall, d levels.Def, change store.Change) (levels.Chain, bool) {
	after := chainTo(c)
	own := levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{}}
	var cur **levels.Level
	switch c.ref.Kind {
	case levels.Org:
		cur = &after.Org
	case levels.Repo:
		cur = &after.Repo
	default:
		return after, false
	}
	if *cur != nil {
		own.Ref = (*cur).Ref
		maps.Copy(own.Settings, (*cur).Settings)
	}
	e := own.Settings[d.Setting]
	e.Value = nil
	if change.Op == store.SetValue {
		e.Value = change.Value
	}
	own.Settings[d.Setting] = e
	*cur = &own
	return after, true
}

// saveLevelChange saves a checked change as the person on r. retry: the
// answer should carry "Retry-After".
func (s *Server) saveLevelChange(ctx context.Context, r *http.Request, c *levelCall, d levels.Def, ck *checkedChange) (p *levelProblem, retry bool) {
	login, id := s.userID(r)
	return s.saveLevelChangeAs(ctx, heldBy{login: login, id: id}, c, d, ck)
}

// saveLevelChangeAs is saveLevelChange with by saving it: a person, or
// Mergepace on its own (asServer: an applied suggestion, suggestapply.go).
func (s *Server) saveLevelChangeAs(ctx context.Context, by heldBy, c *levelCall, d levels.Def, ck *checkedChange) (p *levelProblem, retry bool) {
	return s.saveLevelChangesAs(ctx, by, c, ck)
}

// saveLevelChangesAs saves checked changes at the call's level in one save
// (all or none), as saveLevelChangeAs saves one: Rules for agents saves a
// level's rules and references together. An organization's or a
// project's references are then saved for reading (saveLevelReferences).
func (s *Server) saveLevelChangesAs(ctx context.Context, by heldBy, c *levelCall, cks ...*checkedChange) (p *levelProblem, retry bool) {
	changes := make([]store.Change, len(cks))
	for i, ck := range cks {
		changes[i] = ck.change
	}
	var err error
	if by.server {
		_, err = heldSave(ctx, c.db, c.sr, c.ref, by, changes)
	} else {
		_, err = s.saveAt(ctx, c, by.who(), changes)
	}
	if err != nil {
		if p := appErrorsProblem(err); p != nil {
			return p, false
		}
		var conflict *store.ConflictError
		switch {
		case errors.As(err, &conflict):
			return &levelProblem{code: http.StatusConflict, detail: conflict.Error()}, false
		case errors.Is(err, store.ErrProjectNotFound):
			return &levelProblem{code: http.StatusNotFound, detail: err.Error()}, false
		case errors.Is(err, store.ErrLockNeedsValue):
			return &levelProblem{code: http.StatusConflict, detail: err.Error()}, false
		case errors.Is(err, store.ErrProjectNoBudgets):
			return &levelProblem{code: http.StatusGone, detail: err.Error()}, false
		}
		s.Log.Warn("settings API: couldn't save", "level", c.ref.Kind, "setting", changes[0].Setting, "err", err)
		return &levelProblem{code: http.StatusServiceUnavailable, detail: levelSaveFailedText}, true
	}
	s.LevelsChanged()
	s.saveLevelReferences(ctx, c, changes)
	s.levelSkillsChanged(ctx, by, c, changes)
	return nil, false
}

// commitLevelChange saves a checked change as the person on r and records
// it in What happened: the one end of every change made at a level, whether
// the settings API (changeLevel) or a page (the Agents page's usage budget)
// asks for it, so the two can't drift. The caller has checked that the
// person may change the level (mayEditLevel) and made the checks
// (checkLevelChange). retry: the answer should carry "Retry-After".
func (s *Server) commitLevelChange(ctx context.Context, r *http.Request, c *levelCall, d levels.Def, ck *checkedChange) (p *levelProblem, retry bool) {
	login, id := s.userID(r)
	return s.commitLevelChangeAs(ctx, heldBy{login: login, id: id}, pagePauseBy(login), c, d, ck)
}

// commitLevelChangeAs is commitLevelChange with by saving the change at
// the level and name the one What happened gives; also are added to that
// line after the change (an applied suggestion's numbers).
func (s *Server) commitLevelChangeAs(ctx context.Context, by heldBy, name string, c *levelCall, d levels.Def, ck *checkedChange, also ...settingMove) (p *levelProblem, retry bool) {
	if p, retry = s.saveLevelChangeAs(ctx, by, c, d, ck); p != nil {
		return p, retry
	}
	s.levelChangeSavedBy(c, d, ck, name, also...)
	return nil, false
}

// levelChangeSaved adds the What happened line of a saved change at a
// repository's level (#3128): who, and the value in force before → after.
// A change that left the level's own value as it was adds none, and so
// does one at an organization's or a project's level, which has no
// repository's What happened to go in (its history keeps it). The change
// is looser when the save showed "Looser:" lines, or when the value in
// force is looser than before (a value that can't be read counts as
// looser).
func (s *Server) levelChangeSaved(r *http.Request, c *levelCall, d levels.Def, ck *checkedChange) {
	login, _ := s.userID(r)
	s.levelChangeSavedBy(c, d, ck, pagePauseBy(login))
}

// levelChangeSavedBy is levelChangeSaved naming by, with also after the
// change on its line.
func (s *Server) levelChangeSavedBy(c *levelCall, d levels.Def, ck *checkedChange, by string, also ...settingMove) {
	if c.ref.Kind != levels.Repo || c.repo == "" {
		return
	}
	server, _ := s.serverLevel()
	inForce := func(ch levels.Chain) any {
		eff, err := levels.Resolve(ch, server)
		if err != nil {
			return nil // can't be read: "none" in words, and looser
		}
		return eff.Get(d.Setting).Value
	}
	was := inForce(c.chain.Chain())
	trial := c.chain.Chain()
	own := levels.Level{Ref: c.ref, Settings: map[levels.Setting]levels.Entry{}}
	if trial.Repo != nil {
		own.Ref = trial.Repo.Ref
		maps.Copy(own.Settings, trial.Repo.Settings)
	}
	e := own.Settings[d.Setting]
	e.Value = nil
	if ck.change.Op == store.SetValue {
		e.Value = ck.change.Value
	}
	own.Settings[d.Setting] = e
	trial.Repo = &own
	m, ok := levelMove(d, c.own, ck.change, was, inForce(trial))
	if !ok {
		return
	}
	s.addSettingChanged(c.repo, by, append([]settingMove{m}, also...), len(ck.allLooser()) > 0)
}

// mayEditCall answers the call itself (false) unless the person on r may
// change the call's level, asked fresh.
func (s *Server) mayEditCall(ctx context.Context, w http.ResponseWriter, r *http.Request, c *levelCall) bool {
	ed := s.mayEditLevel(ctx, r, c.target)
	if ed.OK {
		return true
	}
	writeEditRefused(w, ed)
	return false
}

// writeEditRefused answers a change refused by the edit check: 403 with
// its reason, 503 (and when to try again) when the check couldn't be made.
func writeEditRefused(w http.ResponseWriter, ed levelEdit) {
	code := http.StatusForbidden
	if ed.Failed {
		code = http.StatusServiceUnavailable
		w.Header().Set("Retry-After", "60")
	}
	var ext map[string]any
	if ed.URL != "" {
		ext = map[string]any{"url": ed.URL}
	}
	writeProblem(w, code, ed.Why, ext)
}

// repoSaver saves at a repository's level noting its owner and name
// (store.DB.SaveRepo), so a lock above lists it.
type repoSaver interface {
	SaveRepo(ctx context.Context, repo store.Repository, who store.Who, changes []store.Change) (int64, error)
}

// bucketSaver saves at a level and rebuilds its usage buckets in the same
// transaction when the save sets a first budget or changes a budget's window
// or tier (store.DB.SaveRebuilding).
type bucketSaver interface {
	SaveRebuilding(ctx context.Context, level levels.Ref, who store.Who, repo *store.Repository, changes []store.Change, b *store.BucketRebuild) (int64, error)
}

// saveAt saves changes at the call's level: at a repository's with its
// IDs when the store notes them (repoSaver). When the store can (bucketSaver)
// a new usage budget starts from the usage already reported: the buckets are
// rebuilt in the save's transaction, and a rebuild that fails fails the save.
func (s *Server) saveAt(ctx context.Context, c *levelCall, who store.Who, changes []store.Change) (int64, error) {
	if err := appErrorsSaveCheck(ctx, c, who, changes, s.isOwnerAdmin); err != nil {
		return 0, err
	}
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	if bs, ok := db.(bucketSaver); ok {
		var repo *store.Repository
		if c.ref.Kind == levels.Repo && c.sr.RepoID != "" {
			repo = &c.sr
		}
		return bs.SaveRebuilding(ctx, c.ref, who, repo, changes, &store.BucketRebuild{Now: s.Now(),
			Counts: func(repo string) (*store.BudgetCount, error) { return s.budgetCount(ctx, repo) }})
	}
	if c.ref.Kind == levels.Repo && c.sr.RepoID != "" {
		if rs, ok := db.(repoSaver); ok {
			return rs.SaveRepo(ctx, c.sr, who, changes)
		}
	}
	return c.db.Save(ctx, c.ref, who, changes)
}

// appErrorsRefused is a save refused because it lets the helper see the
// text of errors from the app and who saves it isn't an organization admin
// (levels.AppErrorsChangeError): every save end returns it, and the
// answers say it as 403 with its words.
type appErrorsRefused struct{ error }

// appErrorsTextIn says whether changes set what the helper may see of an
// app's errors to text, as Mergepace reads the value: as a value or as
// the value a lock copies.
func appErrorsTextIn(changes []store.Change) error {
	for _, ch := range changes {
		if ch.Op == store.UseParent || ch.Value == nil {
			continue
		}
		if err := levels.AppErrorsChangeError(ch.Setting, ch.Value, false); err != nil {
			return appErrorsRefused{err}
		}
	}
	return nil
}

// appErrorsSaveCheck refuses changes that let the helper see the text of
// errors from the app unless who is an admin of the level's organization,
// asked fresh of the code host (isOwnerAdmin, through one of its
// repositories): at every level, whatever their role in the repository or
// in Mergepace (#577). Mergepace itself, a person it can't tell, an
// organization it can't place and a read that fails are no (fail closed).
// admin is isOwnerAdmin: whether the account administers the owner,
// through repo, read fresh when fresh.
func appErrorsSaveCheck(ctx context.Context, c *levelCall, who store.Who, changes []store.Change,
	admin func(ctx context.Context, userID int64, login string, ownerID int64, repo string, fresh bool) (bool, error)) error {
	refused := appErrorsTextIn(changes)
	if refused == nil {
		return nil
	}
	id, err := strconv.ParseInt(who.ID, 10, 64)
	if err != nil || id <= 0 || who.Login == "" {
		return refused
	}
	ownerID, repo := c.target.OwnerID, c.target.Repo
	if c.ref.Kind == levels.Repo {
		repo = c.repo
		if c.sr.Host != "" && c.target.Host != "" && c.sr.Host != c.target.Host {
			return refused // an ID of one host says nothing on another
		}
		if n, err := strconv.ParseInt(c.sr.OwnerID, 10, 64); err == nil && n > 0 {
			ownerID = n
		}
	}
	if ownerID <= 0 || !validRepo(repo) {
		return refused
	}
	if yes, err := admin(ctx, id, who.Login, ownerID, repo, true); err != nil || !yes {
		return refused
	}
	return nil
}

// appErrorsProblem is a save's refusal as a problem: 403 with its words;
// nil for another error.
func appErrorsProblem(err error) *levelProblem {
	var r appErrorsRefused
	if errors.As(err, &r) {
		return &levelProblem{code: http.StatusForbidden, detail: r.Error()}
	}
	return nil
}

// repoLevelValidOver runs the checks across settings that the Settings
// page's save runs (settings.Settings.ValidateOver, as updateHeld calls
// it) on the repository's settings as change at its level would leave
// them, over those now: the saved row with the settings levels hold taken
// from the level (levels.Overlay), before and after the change. Without a
// saved row the defaults stand in, as they do in force.
func (s *Server) repoLevelValidOver(c *levelCall, change store.Change) error {
	var row settings.Settings
	base := s.Config
	if s.Settings != nil {
		base = s.Settings.Base
		// Fresh: another copy of the server may have saved the row just now.
		s.Settings.ReadFresh(c.repo)
		row = s.Settings.For(c.repo)
	} else {
		row = settings.From(c.repo, base)
	}
	next := levels.Level{Ref: c.own.Level.Ref, Settings: map[levels.Setting]levels.Entry{}}
	maps.Copy(next.Settings, c.own.Level.Settings)
	e := next.Settings[change.Setting]
	switch change.Op {
	case store.SetValue:
		e.Value = change.Value
	case store.UseParent:
		e.Value = nil
	}
	next.Settings[change.Setting] = e
	cur := levels.Overlay(row, c.own.Level, base)
	planned := levels.Overlay(row, next, base)
	return planned.Clean().ValidateOver(cur.Clean(), base)
}

// reread reads the call's level again, after a change.
func (s *Server) reread(ctx context.Context, r *http.Request, c *levelCall) (*levelCall, bool) {
	again := &levelCall{db: c.db}
	var err error
	switch c.ref.Kind {
	case levels.Repo:
		err = s.readRepoLevel(ctx, r, again, c.repo)
	case levels.Org:
		err = s.readOrgLevel(ctx, r, again, c.target.Owner)
	case levels.Group:
		err = s.readProjectLevel(ctx, r, again, c.ref.ID)
	}
	return again, err == nil
}

// repoLevelWritable refuses a change at a repository's level while its
// saved settings are still being moved to levels, while the one-time copy
// has given them up (they stay in force from the saved row, read-only), or
// while settings waiting for the level can't be brought to it first.
func (s *Server) repoLevelWritable(ctx context.Context, c *levelCall) *levelProblem {
	moving, err := s.levelsMoving(ctx, c.repo)
	switch {
	case err != nil:
		s.Log.Warn("settings API: couldn't read whether the repository's settings are still being moved", "repo", c.repo, "err", err)
		return &levelProblem{code: http.StatusServiceUnavailable, detail: heldUnreadable.msg}
	case moving:
		return &levelProblem{code: errStillMoving.code, detail: errStillMoving.msg}
	case c.chain.Kept != nil:
		return &levelProblem{code: errGivenUpReadOnly.code, detail: errGivenUpReadOnly.msg}
	}
	if !s.flushPending(ctx, c.repo) {
		return &levelProblem{code: http.StatusServiceUnavailable, detail: heldUnreadable.msg}
	}
	return nil
}

// levelSummary is a change's one line for history and the audit log, with
// the "Looser:" lines that may apply. Never a value: values can be long,
// and the history keeps the one before.
func levelSummary(at levels.Ref, d levels.Def, op store.Op, looser []string) string {
	if op == store.UseParent {
		return strings.Join(append([]string{d.Name + ": " + levelThis(at.Kind) + " now uses the level above's value."}, looser...), " ")
	}
	return strings.Join(append([]string{d.Name + ": changed for " + levelName(at) + "."}, looser...), " ")
}

// levelName names a level as the screens do: "organization fabrikam",
// "project Mobile app", "repository fabrikam/app", "this server's settings".
func levelName(r levels.Ref) string {
	switch r.Kind {
	case levels.Repo:
		return "repository " + r.Name
	case levels.Shared:
		return budgetPlace(r)
	}
	return heldPlace(r)
}

// levelThis is "this organization", "this project" or "this repository".
func levelThis(k levels.Kind) string {
	switch k {
	case levels.Org:
		return "this workspace"
	case levels.Group:
		return "this group"
	}
	return "this repository"
}

// levelRank orders the kinds from the top: server 0, organization 1,
// project 2, repository 3; a kind it doesn't know ranks highest (0), so a
// lock from it is never taken for one at or below a level (fail closed).
func levelRank(k levels.Kind) int {
	switch k {
	case levels.Org:
		return 1
	case levels.Group:
		return 2
	case levels.Repo:
		return 3
	}
	return 0
}

// levelCheck is what levelAllowed says of a value it lets through: the
// sentences to show with "Saved." and the "Looser:" lines that may apply
// (merge rules under a floor that can't be compared exactly).
type levelCheck struct {
	notes  []string
	looser []string
}

// levelAllowed checks value for setting d at level at against the levels
// above it (chain and server): refused under a lock from above (with
// locked_by), refused when an "only stricter" level above would change it
// (it is looser), and for the merge rules the save check (the projects
// design, "The save check: refuse only when sure"). Settings that can't be
// resolved refuse too (fail closed).
func levelAllowed(chain store.StoredChain, server levels.Level, at levels.Ref, d levels.Def, value any) (levelCheck, *levelProblem) {
	trial := chain.Chain()
	own := levels.Level{Ref: at, Settings: map[levels.Setting]levels.Entry{}}
	var cur *levels.Level
	switch at.Kind {
	case levels.Org:
		cur, trial.Repo = trial.Org, nil
	case levels.Repo:
		cur = trial.Repo
	default:
		return levelCheck{}, &levelProblem{code: http.StatusForbidden, detail: serverLevelText}
	}
	if cur != nil {
		for k, v := range cur.Settings {
			own.Settings[k] = v
		}
	}
	e := own.Settings[d.Setting]
	e.Value = value
	own.Settings[d.Setting] = e
	switch at.Kind {
	case levels.Org:
		trial.Org = &own
	case levels.Repo:
		trial.Repo = &own
	}
	eff, err := levels.Resolve(trial, server)
	if err != nil {
		return levelCheck{}, &levelProblem{code: http.StatusServiceUnavailable,
			detail: "The settings above " + levelThis(at.Kind) + " can't be used just now (" + err.Error() + "), so nothing was changed."}
	}
	res := eff.Get(d.Setting)
	if l := res.LockedBy; l != nil && levelRank(l.Kind) < levelRank(at.Kind) {
		if keptBelowLock(d.Setting) {
			// Rules for agents and references: the lock only stops new
			// ones, so removing or keeping them is allowed.
			var was any
			if cur != nil {
				was = cur.Settings[d.Setting].Value
			}
			if err := levels.BelowLock(chain.Chain(), server, at, d.Setting, was, value); err != nil {
				return levelCheck{}, &levelProblem{code: http.StatusConflict, detail: err.Error(),
					ext: map[string]any{"locked_by": lockedByOf(l)}}
			}
			return levelCheck{}, nil
		}
		return levelCheck{}, &levelProblem{code: http.StatusConflict,
			detail: fmt.Sprintf("%s is locked by %s, so %s can't change it. %s", d.Name, heldPlace(*l), levelThis(at.Kind), heldUnlocker(*l)),
			ext:    map[string]any{"locked_by": lockedByOf(l)}}
	}
	if len(res.Floors) == 0 || res.From.Kind != at.Kind {
		return levelCheck{}, nil
	}
	if d.Setting == levels.Merge {
		return mergeSaveCheck(chain, res.Floors, value)
	}
	if heldClamped(d.Setting) && !sameJSON(res.Value, value) {
		f := res.Floors[len(res.Floors)-1].Level
		return levelCheck{}, &levelProblem{code: http.StatusConflict,
			detail: fmt.Sprintf("%s may only make %s stricter (from %s): %s. Pick a stricter value.",
				capitalize(levelThis(at.Kind)), strings.ToLower(d.Name), heldPlace(f), d.StricterWay)}
	}
	return levelCheck{}, nil
}

// keptBelowLock reports whether a lock above on s only stops new values
// (rules for agents and references, whose values below a lock keep being
// sent): levels.BelowLock decides a save under it. Any other setting's lock
// stops every change below it.
func keptBelowLock(s levels.Setting) bool {
	return s == levels.AgentRules || s == levels.References
}

// mergeSaveCheck is the save check for merge rules under "only stricter"
// floors: when both the new rules and a floor read back as the three
// questions, a looser answer is refused with the design's sentences;
// otherwise the save goes through, saying that the floor decides where
// these rules are looser, with the "Looser:" lines that may apply.
// Combining the decisions (levels.Effective.MergeSets) guarantees the
// floor either way.
func mergeSaveCheck(chain store.StoredChain, floors []levels.Held, value any) (levelCheck, *levelProblem) {
	var check levelCheck
	now, _ := value.(mergerule.Policy)
	nowAnswers, _, nowOK := mergerule.ReadBack(now)
	for _, f := range floors {
		floor, isPolicy := f.Value.(mergerule.Policy)
		place := levels.SetName(f.Level)
		if isPolicy && nowOK {
			if was, _, ok := mergerule.ReadBack(floor); ok {
				if lines := mergerule.Looser(was, nowAnswers, place); len(lines) > 0 {
					return levelCheck{}, mergeRefusal(chain, f.Level, was, nowAnswers, lines)
				}
				continue
			}
		}
		// Rules that can't be compared exactly: the lines that may be
		// looser (ChangesLines says "looser" when unsure, so none means
		// nothing can be). A floor Mergepace can't read counts as one that
		// may be looser everywhere.
		var maybe []string
		if isPolicy {
			for _, ch := range mergerule.ChangesLines(floor, now) {
				if ch.Kind == mergerule.ChangeLooser {
					maybe = append(maybe, strings.TrimSuffix(ch.Text, ".")+" (may be looser).")
				}
			}
		}
		if len(maybe) > 0 || !isPolicy {
			check.notes = append(check.notes, "Where these rules are looser, "+floorDecides(f.Level))
			check.looser = append(check.looser, maybe...)
		}
	}
	return check, nil
}

// floorDecides ends "Where these rules are looser, …".
func floorDecides(r levels.Ref) string {
	if r.Kind == levels.Server {
		return "this server's minimum decides."
	}
	return levels.SetName(r) + "'s rules decide."
}

// mergeRefusal is the save check's refusal: "These rules can't be saved:
// …", the "Looser:" lines, then the choices and who can change the floor.
// The answers that cause it are named in questions, for the screen's
// error marks.
func mergeRefusal(chain store.StoredChain, floor levels.Ref, was, now mergerule.Answers, lines []string) *levelProblem {
	head := "These rules can't be saved: " + levels.SetName(floor) + " lets " + floorBelow(floor.Kind) + " only make the merge rules stricter."
	var questions []int
	var choices []string
	for _, l := range lines {
		var q int
		if _, err := fmt.Sscanf(l, "Looser: question %d", &q); err != nil {
			continue
		}
		questions = append(questions, q)
		switch q {
		case 1:
			choices = append(choices, answer1Choices(was))
		case 2:
			choices = append(choices, `"`+answerLabel(was.Rest)+`" or a stricter answer`)
		case 3:
			choices = append(choices, `"`+answerLabel(was.Risky)+`" or a stricter answer`)
		}
	}
	if len(choices) > 1 {
		for i, q := range questions {
			choices[i] += fmt.Sprintf(" for question %d", q)
		}
	}
	next := "Choose " + strings.Join(choices, " and ") + ", or " + floorAsk(chain, floor) + "."
	detail := strings.Join(append(append([]string{head}, lines...), next), "\n")
	return &levelProblem{code: http.StatusConflict, detail: detail, ext: map[string]any{
		"looser":    lines,
		"questions": questions,
		"next":      next,
		"floor":     levelRefOf(floor),
	}}
}

// floorBelow is who a floor binds, after "lets".
func floorBelow(k levels.Kind) string {
	switch k {
	case levels.Server:
		return "workspaces and repositories"
	case levels.Org:
		return "its repositories"
	}
	return "its repositories"
}

// floorAsk says whom to ask to change a floor.
func floorAsk(chain store.StoredChain, floor levels.Ref) string {
	switch floor.Kind {
	case levels.Server:
		return "ask whoever runs the server to change its minimum"
	case levels.Org:
		return "ask an admin of the workspace to change its rules"
	}
	return "ask an admin of the workspace to change group " + floor.Name + "'s rules"
}

// answer1Choices lists the answers to question 1 that aren't looser than
// the floor's (was), loosest first: `"Only docs" or "Nothing"`.
func answer1Choices(was mergerule.Answers) string {
	var out []string
	for _, a := range []string{mergerule.MergeEverything, mergerule.MergeSmall, mergerule.MergeOnlyDocs, mergerule.MergeNothing} {
		try := was
		try.AgentsMerge = a
		if len(mergerule.Looser(was, try, "")) == 0 {
			out = append(out, `"`+answer1Label(a)+`"`)
		}
	}
	return strings.Join(out, " or ")
}

// answer1Label is an answer to question 1 as the Rules screen says it.
func answer1Label(a string) string {
	switch a {
	case mergerule.MergeOnlyDocs:
		return "Only docs"
	case mergerule.MergeSmall:
		return "Small changes"
	case mergerule.MergeEverything:
		return "Everything"
	}
	return "Nothing"
}

// answerLabel is an answer to question 2 or 3 as the Rules screen says it.
func answerLabel(o mergerule.Outcome) string {
	switch o.Kind {
	case mergerule.AgentMerges:
		return "The agent merges it"
	case mergerule.ReviewerAgent:
		if n := o.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents", n)
		}
		return "A reviewer agent"
	case mergerule.People:
		if n := o.PeopleNeeded(); n != 1 {
			return fmt.Sprintf("%d people", n)
		}
		return "1 person"
	case mergerule.Never:
		return "Nobody merges it"
	}
	return "An outcome Mergepace doesn't know"
}

// capitalize makes s's first letter upper case.
func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
