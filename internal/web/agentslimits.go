package web

// Longest run, review rounds and quiet hours on Agents › How much › More
// limits (#3610; docs/design/ui/README.md, "Layout (amendment,
// 2026-11-20)"). They are settings at levels only, so this saves the
// repository's own value at its level (store.DB.SaveRepo, through
// saveAt) with the checks the other levels use (checkLevelChange: range,
// "only stricter", locks), and asks "Looser:" first when anything gets
// looser, as the Rules page does. A value that can't be read shows as not
// known and has no control (fail closed).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// Keys of the limits kept at levels.
const (
	limitRun    = "run_minutes"
	limitRounds = "review_rounds"
	limitQuiet  = "quiet_hours"
	// Kept at levels with a small form of their own (limitForm).
	limitBiggest = "biggest_task"
	limitPlan    = "plan_limit"
	limitLeft    = "use_leftover"
)

// saveAllField marks the post of a page from before 25 December 2026, when
// one Save sent the whole of More limits: nothing of it is saved, and the
// page says so and shows what is in force.
const saveAllField = "save_all"

// limitField names the limit a press of a small form saves (the form posts
// limit=<key>).
const limitField = "limit"

// limitUnknown is a limit row's value when it can't be read.
const limitUnknown = "not known"

// limitFormDefs are Biggest task, Plan limits and Use what's left before the
// reset: limits kept at levels whose value is a small form, not a number.
var limitFormDefs = []limitDef{
	{Key: limitBiggest, Name: "Biggest task", Level: levels.BiggestTask, Form: true},
	{Key: limitPlan, Name: "Plan limits", Level: levels.PlanLimit, Form: true},
	{Key: limitLeft, Name: "Use what's left before the reset", Level: levels.UseLeftover, Form: true},
}

func limitFormDefByKey(key string) (limitDef, bool) {
	for _, d := range limitFormDefs {
		if d.Key == key {
			return d, true
		}
	}
	return limitDef{}, false
}

func limitFormDefByLevel(set levels.Setting) (limitDef, bool) {
	for _, d := range limitFormDefs {
		if d.Level == set {
			return d, true
		}
	}
	return limitDef{}, false
}

// limitForm is the small form of a limit that isn't a number (Biggest task,
// Plan limits, Use what's left): the repository's Agents page under the
// row, and the organization's and project's How much editor, one template
// ("limitform") for both. The boxes are named amount, percent, hold, all
// and leftover whatever page posts them (limitFormValue reads them).
type limitForm struct {
	Kind   string // limitBiggest, limitPlan or limitLeft
	ID     string
	Post   string
	Hidden []uiField
	// Amount is the box's text, Percent the number, Check the box ticked.
	Amount  string
	Percent int
	Check   bool
	// AllLabel is the label of "holds all of [level]" (Plan limits); empty
	// where it means nothing (a repository's own value reaches only it).
	AllLabel string
	All      bool
	// Auto: a box saves when it is left or ticked, with no Save button (the
	// repository's More limits).
	Auto bool
}

// limitFormText is a value of one of these limits in words. Nil is a level
// that sets none: no biggest task, the default percent, off.
func limitFormText(set levels.Setting, v any) string {
	switch set {
	case levels.BiggestTask:
		b, _ := v.(settings.BiggestTask)
		if b.Amount == 0 {
			return "none"
		}
		t := usage.Short(b.Amount) + " tokens"
		if b.HoldBig {
			t += ", big tasks held"
		}
		return t
	case levels.PlanLimit:
		p, _ := v.(settings.PlanLimit)
		if p.Percent == 0 {
			p.Percent = settings.DefaultPlanLimitPercent
		}
		t := strconv.Itoa(p.Percent) + "%"
		if p.HoldsAll {
			t += ", holds all repositories at its level"
		}
		return t
	}
	if on, _ := v.(bool); on {
		return "on"
	}
	return "off"
}

// limitFormValue reads the value of one of these limits from a form's
// boxes (get gives a box's text, "" when absent), or says what is wrong in
// words that start "Nothing was saved".
func limitFormValue(set levels.Setting, get func(string) string) (any, string) {
	switch set {
	case levels.BiggestTask:
		amount, ok := parseBudgetAmount(get("amount"))
		b := settings.BiggestTask{Amount: amount, HoldBig: get("hold") != ""}
		if !ok || b.Validate() != nil {
			return nil, fmt.Sprintf("Nothing was saved: type the biggest task as a number of tokens from %s to %s, for example 900k.",
				usage.Short(settings.MinBudgetAmount), usage.Short(settings.MaxBudgetAmount))
		}
		return b, ""
	case levels.PlanLimit:
		n, err := strconv.Atoi(strings.TrimSpace(get("percent")))
		p := settings.PlanLimit{Percent: n, HoldsAll: get("all") != ""}
		if err != nil || p.Validate() != nil {
			return nil, fmt.Sprintf("Nothing was saved: the plan limit must be a whole number from %d to %d. Type one in that range.",
				settings.MinPlanLimitPercent, settings.MaxPlanLimitPercent)
		}
		return p, ""
	}
	return get("leftover") != "", ""
}

// limitFormOf is the form showing value v (nil: nothing set, the defaults).
// holdsAll is the "holds all of [level]" label, "" for a repository.
func limitFormOf(set levels.Setting, v any, holdsAll string) *limitForm {
	f := &limitForm{AllLabel: holdsAll}
	switch set {
	case levels.BiggestTask:
		b, _ := v.(settings.BiggestTask)
		f.Kind, f.Check = limitBiggest, b.HoldBig
		if b.Amount > 0 {
			f.Amount = usage.Short(b.Amount)
		}
	case levels.PlanLimit:
		p, _ := v.(settings.PlanLimit)
		f.Kind, f.Percent, f.All = limitPlan, p.Percent, p.HoldsAll
		if f.Percent == 0 {
			f.Percent = settings.DefaultPlanLimitPercent
		}
	default:
		f.Kind = limitLeft
		f.Check, _ = v.(bool)
	}
	return f
}

// formLimitHash is a number that changes whenever the value does (a form's
// version).
func formLimitHash(v any) int {
	j, _ := json.Marshal(v)
	h := fnv.New32a()
	h.Write(j)
	return int(h.Sum32() >> 1)
}

// formLimitLooser is the "Looser:" lines of a change of one of these
// limits, from the values in force before and after (nil: no level sets
// it). A value of another type counts as looser (fail closed).
func formLimitLooser(set levels.Setting, before, after any) []string {
	switch set {
	case levels.BiggestTask:
		b, bok := before.(settings.BiggestTask)
		a, aok := after.(settings.BiggestTask)
		if (before != nil && !bok) || (after != nil && !aok) {
			return []string{inForceLooserText}
		}
		switch {
		case b.Amount > 0 && a.Amount == 0:
			return []string{"Looser: no biggest task, instead of " + usage.Short(b.Amount) + " tokens."}
		case b.Amount > 0 && a.Amount > b.Amount:
			return []string{"Looser: tasks up to " + usage.Short(a.Amount) + " tokens, instead of " + usage.Short(b.Amount) + "."}
		case b.Amount > 0 && b.HoldBig && !a.HoldBig:
			return []string{"Looser: big tasks are no longer held back."}
		}
	case levels.PlanLimit:
		b, bok := before.(settings.PlanLimit)
		a, aok := after.(settings.PlanLimit)
		if (before != nil && !bok) || (after != nil && !aok) {
			return []string{inForceLooserText}
		}
		if b.Percent == 0 {
			b.Percent = settings.DefaultPlanLimitPercent
		}
		if a.Percent == 0 {
			a.Percent = settings.DefaultPlanLimitPercent
		}
		var out []string
		if a.Percent > b.Percent {
			out = append(out, fmt.Sprintf("Looser: agents keep starting until a plan is %d%% used, instead of %d%%.", a.Percent, b.Percent))
		}
		if b.HoldsAll && !a.HoldsAll {
			out = append(out, "Looser: a plan limit reported here no longer holds every repository at its level.")
		}
		return out
	default:
		b, bok := before.(bool)
		a, aok := after.(bool)
		if (before != nil && !bok) || (after != nil && !aok) {
			return []string{inForceLooserText}
		}
		if a && !b {
			return []string{"Looser: in the last hour before a reset, agents use what's left of the budget."}
		}
	}
	return nil
}

// Fields of the quiet hours picker.
const (
	quietStartField = "quiet_start"
	quietEndField   = "quiet_end"
	quietDaysField  = "quiet_days"
	quietZoneField  = "quiet_zone" // the browser's time zone (a name like Europe/Paris), sent with the form
	quietBackField  = "quiet_back" // Undo: the hours that were set, as JSON
	unsetField      = "unset"      // Undo: the value wasn't set here: follow the level above
	quietRemove     = "remove"
	quietSet        = "set"
	quietRestore    = "restore"
	quietKeepZone   = "keep_zone" // yes: keep the hours on the zone of the clock they are shown on
	quietKeepUTC    = "keep_utc"  // no: keep them in universal time, and don't ask again
	// limitBackField: Undo of Biggest task, Plan limits or Use what's left:
	// the value that was set here, as JSON.
	limitBackField = "limit_back"
)

// quietDefault is the form's start while no hours are set: every night, so
// one press on Save sets it.
var quietDefault = quiethours.Pick{Start: 22, End: 6, Days: settings.Weekdays}

// zoneCookie names the browser's time zone ("America/New_York"), which
// static/app.js sets, so hours are drawn on the clock of who reads them.
const zoneCookie = "mp_zone"

// clockOf is the clock of the person who sent r, at the moment at: universal
// time until their browser has named a zone.
func clockOf(r *http.Request, at time.Time) quiethours.Clock {
	if c, err := r.Cookie(zoneCookie); err == nil {
		if zone, ok := quiethours.ZoneNamed(c.Value); ok {
			return quiethours.Clock{Zone: zone, At: at}
		}
	}
	return quiethours.Clock{Zone: time.UTC, At: at}
}

// quietDef is quiet hours as limitDef-shaped: a key and a name, no number.
var quietDef = limitDef{Key: limitQuiet, Name: "Hours", Level: levels.QuietHours}

// quietDay is one weekday of the picker.
type quietDay struct {
	Value, Label string
	Checked      bool
}

// quietPicker is the form that sets quiet hours: from, to and days, on the
// clock of the person who picks them (they are saved as UTC hours).
type quietPicker struct {
	Start, End int
	Hours      []int
	Days       []quietDay
	// Own: hours are set here, so Remove is offered.
	Own   bool
	Clock quiethours.Clock
	// Unshown says that hours are set which the form can't show.
	Unshown string
	// Ask is the question put once for hours saved without a time zone
	// ("Keep 22:00 to 06:00 all year in Toronto time?"); empty when none.
	Ask string
}

// newQuietPicker is the form for the hours in force (q, as UTC hours) on the
// clock c, so a change starts from them.
func newQuietPicker(own bool, q settings.QuietHours, c quiethours.Clock) *quietPicker {
	pick, ok := c.Picked(q)
	p := &quietPicker{Own: own, Clock: c}
	if !ok {
		pick = quietDefault
		if text := c.Words(q); text != quiethours.None {
			p.Unshown = "The hours set now (" + text + ") differ from day to day, so this form can't show them. Hours you save here replace them."
		}
	}
	for h := range 24 {
		p.Hours = append(p.Hours, h)
	}
	p.show(pick)
	if own {
		p.Ask, _ = c.Ask(q)
	}
	return p
}

// show fills the form in with pick.
func (p *quietPicker) show(pick quiethours.Pick) {
	p.Start, p.End, p.Days = pick.Start, pick.End, nil
	for _, d := range settings.Weekdays {
		p.Days = append(p.Days, quietDay{Value: d, Label: quiethours.DayLabel(d), Checked: slices.Contains(pick.Days, d)})
	}
}

// quietPosted is the pick the form sent; an hour that can't be read is -1.
func quietPosted(r *http.Request) quiethours.Pick {
	return quiethours.Pick{Start: atoiOr(r.PostFormValue(quietStartField), -1), End: atoiOr(r.PostFormValue(quietEndField), -1), Days: r.PostForm[quietDaysField]}
}

// quietHash is a number that changes whenever the hours do (a form's
// version).
func quietHash(q settings.QuietHours) int {
	h := fnv.New32a()
	for _, zone := range q.Zones() { // the zone is part of what the hours mean
		for _, d := range settings.Weekdays {
			fmt.Fprintf(h, "%s|%s:%v;", zone, d, q.Part(zone)[d])
		}
	}
	return int(h.Sum32() >> 1)
}

// asInt is v as a whole number, 0 when it isn't one.
func asInt(v any) int {
	n, _ := v.(int)
	return n
}

// addLevelLimits adds Longest run, Review rounds and Quiet hours to the
// fold: each as the repository's levels give it, with a control unless a
// level above locks it, the levels aren't in use, or the value can't be
// read (fail closed).
func (f *limitFacts) addLevelLimits(on bool, held func(levels.Setting) (levels.Resolved, bool)) {
	const off = "Not available yet: settings at levels aren't in use on this server."
	number := func(d limitDef, set levels.Setting, def int, text func(int) string, step int) {
		row := limitRow{Key: d.Key, Name: d.Name, Hint: d.Hint, Text: text(def), Default: text(def), Marker: repoMarker(f.repo, levels.Ref{}, nil), Min: d.Min, Max: d.Max}
		f.vals[d.Key] = def
		switch r, ok := held(set); {
		case !on:
			row.Note = off
		case !ok:
			row.Value, row.Edit = def, true
		default:
			n, isInt := r.Value.(int)
			if !isInt || n < d.Min || n > d.Max {
				row.Text, row.Note = limitUnknown, "It can't be read, so it can't be changed here."
				break
			}
			row.Text, row.Marker, row.Value, row.Edit = text(n), f.markerOf(r), n, true
			f.vals[d.Key] = n
			row.UseText, row.Kept = f.useOf(set, r, func(v any) string { return text(asInt(v)) })
			if l := f.lockOf(r); l != "" {
				row.Locked, row.Edit = l, false
			}
		}
		if row.Value == 0 {
			row.Value = def
		}
		row.Down, row.Up = max(row.Value-step, d.Min), min(row.Value+step, d.Max)
		f.rows = append(f.rows, row)
	}
	number(limitDefs[4], levels.RunMinutes, settings.DefaultRunMinutes, func(n int) string { return strconv.Itoa(n) + " minutes" }, 10)
	number(limitDefs[5], levels.ReviewRounds, settings.DefaultReviewRounds, func(n int) string { return plural(n, "round", "rounds") }, 1)
	number(limitDefs[6], levels.MaxOpenTasks, settings.DefaultMaxOpenTasks, limitDefs[6].Unit, 100)
	number(limitDefs[7], levels.MaxWaiting, settings.DefaultMaxWaiting, limitDefs[7].Unit, 10)
	number(limitDefs[8], levels.MaxOpenPerFolder, settings.DefaultMaxOpenPerFolder, limitDefs[8].Unit, 1)

	row := limitRow{Key: limitQuiet, Name: quietDef.Name, Text: quiethours.None, Default: quiethours.None, Marker: repoMarker(f.repo, levels.Ref{}, nil)}
	switch r, ok := held(levels.QuietHours); {
	case !on:
		row.Note = off
	case !ok:
		row.Quiet = newQuietPicker(false, nil, f.clock)
		row.Edit = true
	default:
		q, isQ := r.Value.(settings.QuietHours)
		if !isQ || !q.ValidShape() {
			row.Text, row.Note = limitUnknown, "It can't be read, so it can't be changed here."
			break
		}
		row.Text, row.Marker = f.clock.Says(q), f.markerOf(r)
		row.Hours = q
		f.vals[limitQuiet] = quietHash(q)
		row.Edit, row.Quiet = true, newQuietPicker(r.From.Kind == levels.Repo, q, f.clock)
		if l := f.lockOf(r); l != "" {
			row.Locked, row.Edit, row.Quiet = l, false, nil
		}
		_, row.Kept = f.useOf(levels.QuietHours, r, func(v any) string {
			q, _ := v.(settings.QuietHours)
			return f.clock.Says(q)
		})
	}
	f.rows = append(f.rows, row)
	for _, d := range limitFormDefs {
		f.addFormLimit(d, on, held, off)
	}
}

// addFormLimit adds one of Biggest task, Plan limits and Use what's left:
// like Quiet hours, with its small form under the row, unless a level above
// locks it or it can't be read (fail closed).
func (f *limitFacts) addFormLimit(d limitDef, on bool, held func(levels.Setting) (levels.Resolved, bool), off string) {
	set := d.Level
	row := limitRow{Key: d.Key, Name: d.Name, Text: limitFormText(set, nil), Default: limitFormText(set, nil), Marker: repoMarker(f.repo, levels.Ref{}, nil)}
	var value any
	switch r, ok := held(set); {
	case !on:
		row.Note = off
		f.rows = append(f.rows, row)
		return
	case !ok:
		row.Edit = true
	default:
		if !formLimitReadable(set, r.Value) {
			row.Text, row.Note = limitUnknown, "It can't be read, so it can't be changed here."
			f.rows = append(f.rows, row)
			return
		}
		value = r.Value
		f.forms[d.Key] = value
		row.Text, row.Marker, row.Edit = limitFormText(set, value), f.markerOf(r), true
		f.vals[d.Key] = formLimitHash(value)
		if l := f.lockOf(r); l != "" {
			row.Locked, row.Edit = l, false
		}
		row.UseText, row.Kept = f.useOf(set, r, func(v any) string { return limitFormText(set, v) })
	}
	if row.Edit {
		// A value set above shows in the boxes, so a change starts from what
		// is in force.
		row.Form = limitFormOf(set, value, "")
		row.Form.ID, row.Form.Post = "limit-"+d.Key+"-form", "/r/"+f.repo+"/"+limitsPost
		row.Form.Hidden, row.Form.Auto = []uiField{{Name: limitField, Value: d.Key}}, true
	}
	f.rows = append(f.rows, row)
}

// formLimitReadable reports whether v is a value of the setting's own type
// that passes its check (nil: nothing is set).
func formLimitReadable(set levels.Setting, v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case settings.BiggestTask:
		return set == levels.BiggestTask && x.Validate() == nil
	case settings.PlanLimit:
		return set == levels.PlanLimit && x.Validate() == nil
	case bool:
		return set == levels.UseLeftover
	}
	return false
}

// limitStep is one limit's save, worked out and checked but not yet made.
type limitStep struct {
	def limitDef
	// res, when set, says why nothing is saved for this limit (already set
	// that way, refused, stale), with code its status.
	res  *limitsResult
	code int
	// lines are the "Looser:" lines to ask about before saving; confirm is
	// the key the yes button sends back for them; keep is the "Keep …" button.
	lines   []string
	confirm string
	keep    string
	// value is the number asked for (Longest run, Review rounds and the
	// saved numbers), for the question's the yes button.
	value int
	// commit saves it and says what was saved. Called once, after the
	// question, if any, was answered.
	commit func() (limitsResult, int)
	// rowText: the saved line shows the row's value in words, read after
	// the save (Quiet hours and the small forms).
	rowText bool
}

// refused is a step that saves nothing: the problem in words (code its
// status).
func (def limitDef) refused(code int, problem string) limitStep {
	return limitStep{def: def, code: code, res: &limitsResult{Problem: problem}}
}

// same is a step that saves nothing because it is already set that way.
func (def limitDef) same() limitStep {
	return limitStep{def: def, code: http.StatusOK, res: &limitsResult{Saved: true, Unchanged: true}}
}

// stale is a step that saves nothing because the limits changed while the
// form was open.
func (def limitDef) stale() limitStep {
	return limitStep{def: def, code: http.StatusConflict, res: &limitsResult{Stale: true}}
}

// saveLevelLimit saves one of the limits kept at levels (def.Level) at the
// repository's level. n is the number for Longest run and Review rounds.
func (s *Server) saveLevelLimit(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, def limitDef, n int, f limitFacts) {
	s.finishLimit(ctx, w, r, repo, s.prepareLevelLimit(ctx, w, r, repo, def, n, f), f)
}

// prepareLevelLimit works out the save of one of the limits kept at levels
// from the form's boxes, with every check, and makes none of it.
func (s *Server) prepareLevelLimit(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, def limitDef, n int, f limitFacts) limitStep {
	db := s.levelsStore()
	if db == nil || !s.levelsOn(ctx) {
		return def.refused(http.StatusConflict, "Nothing was saved: "+levelsOffText)
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		w.Header().Set("Retry-After", "60")
		return def.refused(http.StatusServiceUnavailable, "Nothing was saved: "+levelReadFailedText)
	}
	d, ok := levels.Lookup(def.Level)
	if !ok {
		return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: change one of the numbers.")
	}
	version := c.own.Version(d.Setting)
	change := store.Change{Setting: d.Setting, Op: store.SetValue, Version: version}
	var was, to, backKey string
	var back []stepperField
	prev, hadOwn := c.own.Level.Settings[d.Setting], c.own.Level.Settings[d.Setting].IsSet()
	if def.Level == levels.QuietHours {
		old, _ := prev.Value.(settings.QuietHours)
		// What was in force, which a level above may set.
		was = quietRowText(f.rows, def.Key)
		switch r.PostFormValue(limitQuiet) {
		case quietRemove:
			if !hadOwn {
				return def.same()
			}
			change.Op = store.UseParent
			to = "none set here"
		case quietRestore:
			var q settings.QuietHours
			if err := json.Unmarshal([]byte(r.PostFormValue(quietBackField)), &q); err != nil || q.Validate() != nil {
				return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: the hours to put back can't be read. Pick them again.")
			}
			change.Value, to = q, f.clock.Says(q)
		case quietKeepZone, quietKeepUTC:
			if !hadOwn {
				return def.same()
			}
			kept, ok := quiethours.UTCKept(old), true
			if r.PostFormValue(limitQuiet) == quietKeepZone {
				zone, zok := quiethours.ZoneNamed(r.PostFormValue(quietZoneField))
				if !zok {
					return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: your time zone wasn't recognised. Reload the page and try again.")
				}
				kept, ok = quiethours.Clock{Zone: zone, At: s.now()}.Keep(old)
			}
			if z := old.Zones(); !ok || len(z) != 1 || z[0] != "" { // only hours without a zone are asked about
				return def.same()
			}
			change.Value, to = kept, f.clock.Says(kept)
		default:
			// The form names the zone its hours are on: the one it was drawn in.
			zone, ok := quiethours.ZoneNamed(r.PostFormValue(quietZoneField))
			if !ok {
				return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: your time zone wasn't recognised. Reload the page and try again.")
			}
			// The hours are kept as picked, on that zone's clock.
			q, problem := quiethours.Clock{Zone: zone, At: s.now()}.Kept(quietPosted(r), false)
			if problem != "" {
				return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: "+problem)
			}
			if quiethours.SameHours(f.quietInForce(), q) {
				return def.same()
			}
			change.Value, to = q, f.clock.Says(q)
		}
		if hadOwn {
			j, _ := json.Marshal(old)
			back = []stepperField{{limitQuiet, quietRestore}, {quietBackField, string(j)}}
		} else {
			back = []stepperField{{limitQuiet, quietRemove}}
		}
	} else if def.Form {
		// What was in force, which a value above may set.
		was = quietRowText(f.rows, def.Key)
		if r.PostFormValue(unsetField) == "1" {
			if !hadOwn {
				return def.same()
			}
			change.Op = store.UseParent
			to = "none set here"
		} else if r.PostFormValue(limitBackField) != "" {
			// Undo of a value that was set here.
			v := limitFormZero(def.Level)
			if err := json.Unmarshal([]byte(r.PostFormValue(limitBackField)), v); err != nil {
				return def.refused(http.StatusUnprocessableEntity, "Nothing was saved: the value to put back can't be read. Set it again.")
			}
			change.Value = limitFormDeref(v)
			to = limitFormText(def.Level, change.Value)
		} else {
			v, problem := limitFormValue(def.Level, r.PostFormValue)
			if problem != "" {
				return def.refused(http.StatusUnprocessableEntity, problem)
			}
			if hadOwn && sameJSON(prev.Value, v) {
				return def.same()
			}
			change.Value, to = v, limitFormText(def.Level, v)
		}
		if hadOwn {
			j, _ := json.Marshal(prev.Value)
			back = []stepperField{{limitField, def.Key}, {limitBackField, string(j)}}
		} else {
			back = []stepperField{{limitField, def.Key}, {unsetField, "1"}}
		}
	} else {
		cur, _ := prev.Value.(int)
		if r.PostFormValue(unsetField) == "1" {
			change.Op = store.UseParent
			if !hadOwn {
				return def.same()
			}
			to = def.Unit(f.vals[def.Key])
		} else {
			if hadOwn && cur == n {
				return def.same()
			}
			change.Value, to = n, def.Unit(n)
		}
		was = def.Unit(f.vals[def.Key])
		backKey = strconv.Itoa(f.vals[def.Key])
		if hadOwn {
			back = []stepperField{{def.Key, strconv.Itoa(cur)}}
		} else {
			back = []stepperField{{def.Key, backKey}, {unsetField, "1"}}
		}
	}
	if r.PostFormValue("v") != limitsVersion(f.vals) {
		return def.stale()
	}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p != nil {
		if p.code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		return def.refused(p.code, "Nothing was saved: "+p.detail)
	}
	// What is looser is worked out here from the values in force, with the
	// defaults for what no level sets: the levels' preview counts a value
	// where none was set as looser, which would ask about every shorter run.
	ck.inForce = s.limitLooser(c, d, def, prev.Value, change)
	// the yes button sends back a key of the lines it was shown, so a change made
	// meanwhile that changes them asks again.
	lines := ck.allLooser()
	keep := "Keep " + was
	if def.Level == levels.QuietHours {
		keep = "Keep the hours as they are"
	}
	return limitStep{def: def, lines: lines, confirm: undoKey(lines), keep: keep, value: n, rowText: def.Level == levels.QuietHours || def.Form,
		commit: func() (limitsResult, int) {
			if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
				if retry {
					w.Header().Set("Retry-After", "60")
				}
				if p.code == http.StatusConflict {
					return limitsResult{Stale: true}, http.StatusConflict
				}
				return limitsResult{Problem: "Nothing was saved: " + p.detail}, p.code
			}
			by := s.user(r)
			for _, l := range lines {
				s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
			}
			s.Log.Info("settings saved", "repo", repo, "by", by, "setting", def.Key)
			s.afterSettings(repo)
			return limitsResult{Saved: true, Key: def.Key, Name: def.Name, From: was, To: to, Undo: back}, http.StatusOK
		}}
}

// finishLimit answers the press of one limit's own button: the reason
// nothing is saved, or the "Looser:" question, or the save.
func (s *Server) finishLimit(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, st limitStep, f limitFacts) {
	if st.res != nil {
		s.limitsBack(w, r, repo, st.code, *st.res)
		return
	}
	if len(st.lines) > 0 && r.PostFormValue("confirm") != st.confirm {
		ask := &limitsAsk{Setting: cmp.Or(string(st.def.Level), st.def.Key), Key: st.def.Key, Name: st.def.Name, Lines: st.lines, Keep: st.keep, Version: limitsVersion(f.vals)}
		if st.def.Level == "" {
			ask.Value = st.value
		} else {
			ask.Confirm = st.confirm
			ask.Extra = limitsPosted(r, st.def.Key)
		}
		s.limitsBack(w, r, repo, http.StatusOK, limitsResult{Ask: ask})
		return
	}
	res, code := st.commit()
	if code != http.StatusOK {
		s.limitsBack(w, r, repo, code, res)
		return
	}
	s.limitsBack(w, r, repo, http.StatusOK, s.savedLimit(ctx, repo, st, res, f))
}

// savedLimit completes what a save answers with the version and words read
// after it.
func (s *Server) savedLimit(ctx context.Context, repo string, st limitStep, res limitsResult, f limitFacts) limitsResult {
	res.Version = limitsVersion(f.vals)
	if again, err := s.limitFactsFor(ctx, repo, f.clock); err == nil {
		res.Version = limitsVersion(again.vals)
		if st.rowText && st.def.Key != "" {
			res.To = quietRowText(again.rows, st.def.Key)
		}
	}
	return res
}

// limitsPosted is what the yes button sends back to save the same again: the
// limit's own boxes of the post.
func limitsPosted(r *http.Request, key string) []stepperField {
	var extra []stepperField
	for _, k := range []string{limitField, limitQuiet, quietStartField, quietEndField, quietZoneField, quietBackField, limitBackField, unsetField, key, "amount", "percent", "hold", "all", "leftover"} {
		if v := r.PostFormValue(k); v != "" {
			extra = append(extra, stepperField{k, v})
		}
	}
	for _, day := range r.PostForm[quietDaysField] {
		extra = append(extra, stepperField{quietDaysField, day})
	}
	return extra
}

// quietInForce are the quiet hours in force, as UTC hours.
func (f *limitFacts) quietInForce() settings.QuietHours {
	for _, row := range f.rows {
		if row.Key == limitQuiet {
			return row.Hours
		}
	}
	return nil
}

// quietRowText is the row's (Quiet hours or a form limit's) value in force, in words.
func quietRowText(rows []limitRow, key string) string {
	for _, row := range rows {
		if row.Key == key {
			return row.Text
		}
	}
	return "changed"
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return n
}

// limitLooser is the "Looser:" lines of change to a limit kept at levels,
// from the value in force before and after it (a level none of them sets
// counts as the default: no quiet hours, 180 minutes, 3 rounds, the default
// merges an hour). A value that can't be worked out counts as looser (fail
// closed).
func (s *Server) limitLooser(c *levelCall, d levels.Def, def limitDef, ownNow any, change store.Change) []string {
	var after any
	if change.Op == store.SetValue {
		after = change.Value
	}
	before, err1 := s.valueWith(c, d, ownNow)
	then, err2 := s.valueWith(c, d, after)
	if err1 != nil || err2 != nil {
		return []string{inForceLooserText}
	}
	switch d.Setting {
	case levels.QuietHours:
		b, _ := before.(settings.QuietHours)
		a, _ := then.(settings.QuietHours)
		gone := 0
		for day, hs := range b {
			for _, h := range hs {
				if !a.Quiet(day, h) {
					gone++
				}
			}
		}
		if gone > 0 {
			return []string{"Looser: " + plural(gone, "hour a week is", "hours a week are") + " no longer quiet."}
		}
		if b.Loosens(a, s.now()) { // hours on another clock: what they mean decides
			return []string{"Looser: some hours are no longer quiet."}
		}
		return nil
	}
	if def.Form {
		return formLimitLooser(d.Setting, before, then)
	}
	dflt := settings.DefaultRunMinutes
	switch d.Setting {
	case levels.ReviewRounds:
		dflt = settings.DefaultReviewRounds
	case levels.MaxPerHour:
		dflt = mergerule.DefaultMaxPerHour
	case levels.MaxOpenTasks:
		dflt = settings.DefaultMaxOpenTasks
	case levels.MaxWaiting:
		dflt = settings.DefaultMaxWaiting
	case levels.MaxOpenPerFolder:
		dflt = settings.DefaultMaxOpenPerFolder
	}
	b, bok := before.(int)
	a, aok := then.(int)
	if before == nil {
		b, bok = dflt, true
	}
	if then == nil {
		a, aok = dflt, true
	}
	switch {
	case !bok || !aok:
		return []string{inForceLooserText}
	case a > b && def.Looser != nil:
		return []string{def.Looser(b, a)}
	case a > b && d.Setting == levels.RunMinutes:
		return []string{fmt.Sprintf("Looser: a run may take up to %d minutes, instead of %d.", a, b)}
	case a > b:
		return []string{fmt.Sprintf("Looser: up to %s, instead of %d.", plural(a, "review round", "review rounds"), b)}
	}
	return nil
}

// limitFormZero is a pointer to an empty value of the setting's type, for
// reading Undo's JSON.
func limitFormZero(set levels.Setting) any {
	switch set {
	case levels.BiggestTask:
		return new(settings.BiggestTask)
	case levels.PlanLimit:
		return new(settings.PlanLimit)
	}
	return new(bool)
}

// limitFormDeref is the value a limitFormZero pointer points to.
func limitFormDeref(p any) any {
	switch x := p.(type) {
	case *settings.BiggestTask:
		return *x
	case *settings.PlanLimit:
		return *x
	case *bool:
		return *x
	}
	return nil
}
