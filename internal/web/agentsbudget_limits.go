package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/limitgroups"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// ---- More limits (#3601) ----------------------------------------------------
//
// docs/design/ui/README.md, "Layout (amendment, 2026-11-20)": the How much
// card ends with a fold of the other limits: merges an hour, planner and
// improver starts a day, longest run, review rounds, quiet hours and how
// long a task is held. Each row says where its value comes from and its
// default. The first, second, third and last are saved here by the same
// settings the Rules page edits (updateHeld, so a lock above, "only
// stricter" and the saved versions are checked as there); the other three
// are shown only until they have a write path of their own (#3610).

// limitsPost is POST /r/{owner}/{name}/agents/limits.
const limitsPost = "agents/limits"

// Keys of the editable limits (the field a press posts).
const (
	limitMerges  = "merges_per_hour"
	limitPlanner = "planner_daily"
	limitImprove = "improver_daily"
	limitClaim   = "claim_minutes"
	// Kept at levels, like Longest run (agentslimits.go).
	limitOpenTasks = "max_open_tasks"
	limitWaiting   = "max_waiting"
	limitFolder    = "max_open_per_folder"
)

// limitDef is one editable limit.
type limitDef struct {
	Key, Name string
	Min, Max  int
	// Unit says n in words ("6 a day"); Looser is the line asked before a
	// higher value saves.
	Unit   func(n int) string
	Looser func(from, to int) string
	// Level is the setting at levels that holds the value, for the limits
	// kept there (agentslimits.go); "" for one of the saved settings.
	Level levels.Setting
	// Form: the value is a small form (limitForm), not a number.
	Form bool
	// Hint is a line under the row ("" for none).
	Hint string
}

// limitDefs are the editable limits, in the order the fold shows them.
var limitDefs = []limitDef{
	{Key: limitMerges, Name: "Merges an hour", Min: 1, Max: mergerule.MaxMaxPerHour,
		Unit: func(n int) string { return strconv.Itoa(n) + " an hour" },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %d merges an hour, instead of %d.", to, from)
		}},
	{Key: limitPlanner, Name: "Planner starts a day", Hint: plannerDailyHint(), Min: config.MinPlannerDaily, Max: config.MaxPlannerDaily,
		Unit: func(n int) string { return strconv.Itoa(n) + " a day" },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %d planner starts a day, instead of %d.", to, from)
		}},
	{Key: limitImprove, Name: "Improver starts a day", Min: config.MinImproverDaily, Max: config.MaxImproverDaily,
		Unit: func(n int) string { return strconv.Itoa(n) + " a day" },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %d improver starts a day, instead of %d.", to, from)
		}},
	{Key: limitClaim, Name: "How long a task is held", Min: settings.MinClaimMinutes, Max: settings.MaxClaimMinutes,
		Unit: func(n int) string { return strconv.Itoa(n) + " minutes without news" },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: a quiet agent keeps its task %d minutes, instead of %d.", to, from)
		}},
	// Kept at levels (agentslimits.go): their "Looser:" lines come from the
	// levels' checks.
	{Key: limitRun, Name: "Longest run", Min: settings.MinRunMinutes, Max: settings.MaxRunMinutes, Level: levels.RunMinutes,
		Unit: func(n int) string { return strconv.Itoa(n) + " minutes" }},
	{Key: limitRounds, Name: "Review rounds", Min: 1, Max: settings.MaxReviewRounds, Level: levels.ReviewRounds,
		Unit: func(n int) string { return plural(n, "round", "rounds") }},
	{Key: limitOpenTasks, Name: "Most open tasks", Min: settings.MinMaxOpenTasks, Max: settings.MaxMaxOpenTasks, Level: levels.MaxOpenTasks,
		Hint: "How many open tasks Mergepace's own task list may hold for this repository.",
		Unit: func(n int) string { return plural(n, "task", "tasks") },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %s open, instead of %d.", plural(to, "task", "tasks"), from)
		}},
	{Key: limitWaiting, Name: "Most waiting workers", Min: settings.MinMaxWaiting, Max: settings.MaxMaxWaiting, Level: levels.MaxWaiting,
		Hint: "How many workers may wait for this repository's work at once.",
		Unit: func(n int) string { return plural(n, "worker", "workers") },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %s waiting, instead of %d.", plural(to, "worker", "workers"), from)
		}},
	{Key: limitFolder, Name: "Most open pull requests per folder", Min: settings.MinMaxOpenPerFolder, Max: settings.MaxMaxOpenPerFolder, Level: levels.MaxOpenPerFolder,
		Hint: folderLimitHint,
		Unit: func(n int) string { return plural(n, "pull request", "pull requests") },
		Looser: func(from, to int) string {
			return fmt.Sprintf("Looser: up to %s open in one folder, instead of %d.", plural(to, "pull request", "pull requests"), from)
		}},
}

func limitDefByKey(key string) (limitDef, bool) {
	for _, d := range limitDefs {
		if d.Key == key {
			return d, true
		}
	}
	return limitDef{}, false
}

// plannerDailyHint is the line under the planner's daily limit, on Rules
// and in More limits.
func plannerDailyHint() string {
	return fmt.Sprintf("Only planner runs that wrote no task count here (%d unless you change it); every run still counts inside the agent starts a day.", config.DefaultPlannerDaily)
}

// limitRow is one line of the fold.
type limitRow struct {
	Key, Name string
	// Text is the value in words; Value is the number a stepper shows (an
	// editable row).
	Text                  string
	Value, Min, Max, Down int
	Up                    int
	// Marker is where the value comes from, or who locks it (repoMarker);
	// Default is the default in words.
	Marker  levelMarker
	Default string
	// UseText is "Use the project Mobile app value" on a row set here (the
	// post then also sends unset=1); Kept is the sentence for the own value
	// kept below a lock. Both are empty when there is none.
	UseText, Kept string
	// Edit: the row has a stepper. Locked says who locks it ("" when
	// nobody); Note says why it has no control when that isn't a lock.
	Edit         bool
	Locked, Note string
	// Hint is a line under the row's control (the same text as on Rules).
	Hint string
	// Quiet is the picker of Quiet hours (agentslimits.go).
	Quiet *quietPicker
	// Hours are the quiet hours in force (UTC hours); nil when none are set.
	Hours settings.QuietHours
	// Form is the small form of Biggest task, Plan limits and Use what's
	// left (agentslimits.go).
	Form *limitForm
}

// limitsResult is what a post of the fold leaves for the card.
type limitsResult struct {
	Saved, Unchanged, Stale bool
	Problem                 string
	Name, From, To          string
	// Undo sends the old value back: Key and FromN, under Version.
	Key     string
	FromN   int
	Version string
	// Undo, when set, is what Undo posts instead of Key and FromN (the
	// limits kept at levels).
	Undo []stepperField
	// Hours: the hours form was pressed, so the answer stands over their
	// picture instead of in the fold.
	Hours bool
	// Row is the key of the row the press was about: the answer stands under
	// it. "" when it was about none: then it stands over the rows.
	Row string
	// Ask is the "Looser:" question.
	Ask *limitsAsk
}

// limitsAsk is the "Looser:" confirmation of one limit.
type limitsAsk struct {
	Key, Name, Keep string
	Value           int
	Lines           []string
	Version         string
	// Extra is everything else "Use it" sends back, and Confirm the key of
	// the lines asked (the limits kept at levels; "" sends 1).
	Extra   []stepperField
	Confirm string
}

// limitsView is the fold as the card shows it, with the quiet hours that
// stand above it.
type limitsView struct {
	Repo    string
	Rows    []limitRow
	Version string
	CanEdit bool
	Open    bool
	// Named is the row the address asks for (?limit=<key>).
	Named string
	Res   *limitsResult
	// Hours is the row of Quiet hours, shown under their picture and not in
	// the fold; HoursOpen shows their form open. Clock is the clock of the
	// person who looks, which every hour here is on.
	Hours     *limitRow
	HoursOpen bool
	Clock     quiethours.Clock
	// Unknown says the values can't be read just now (nothing else shows).
	Unknown string
}

// limitGroup is one fold of More limits with its rows. Open: the address names
// one of them, or the last press was about one.
type limitGroup struct {
	limitgroups.Group
	Rows []limitRow
	Open bool
}

// Groups are the rows in their folds; none while they can't be read.
func (v *limitsView) Groups() []limitGroup {
	var in []limitgroups.Row
	for _, r := range v.Rows {
		g := limitgroups.Row{Key: r.Key, Name: r.Name, Text: r.Text, Value: r.Value}
		if r.Form != nil {
			g.Value = 0 // its words say it
		}
		in = append(in, g)
	}
	var out []limitGroup
	for _, g := range limitgroups.Of(in) {
		lg := limitGroup{Group: g, Open: slices.Contains(g.Keys, v.Named) || (v.Open && v.Res != nil && slices.Contains(g.Keys, v.Res.Row))}
		for _, key := range g.Keys {
			lg.Rows = append(lg.Rows, v.Rows[slices.IndexFunc(v.Rows, func(r limitRow) bool { return r.Key == key })])
		}
		out = append(out, lg)
	}
	return out
}

// limitsSync is what the fold's saves wait on: one goes at a time, since
// each sends the version of all the limits it was drawn with.
const limitsSync = "closest [data-autosave]"

// Stepper is row's stepper: a press, or leaving the box, saves it.
func (v limitsView) Stepper(row limitRow) stepper {
	s := intStepper(row.Key, row.Name, row.Value, row.Min, row.Max)
	s.Post = &stepperPost{URL: v.limitsPostURL(), Down: row.Down, Up: row.Up, Sync: limitsSync,
		Hidden: []stepperField{{"v", v.Version}}}
	return s
}

// limitFacts are the limits in force for a repository.
type limitFacts struct {
	repo string
	// clock is the clock of the person who reads them: quiet hours are in
	// its words.
	clock quiethours.Clock
	rows  []limitRow
	vals  map[string]int
	// forms are the values in force of the small forms (Biggest task, Plan
	// limits, Use what's left); a key with no value has none set.
	forms map[string]any
	// above says where a setting's value comes from without the
	// repository's own level (nil until a row needs it).
	above func(levels.Setting) levels.Ref
}

// markerOf is the marker of a setting read at levels: where its value in
// force comes from, or who locks it.
func (f *limitFacts) markerOf(r levels.Resolved) levelMarker {
	return repoMarker(f.repo, r.From, r.LockedBy)
}

// lockOf is a lock from above in words ("Locked by organization acme. An
// admin of acme can unlock it."), empty when nothing locks r.
func (f *limitFacts) lockOf(r levels.Resolved) string {
	if m := f.markerOf(r); m.Locked {
		return m.From + ". " + m.Note
	}
	return ""
}

// useOf is "Use the project Mobile app value" for a setting set here, and
// the sentence for an own value kept below a lock, as the usage rows say
// them. fmtKept puts the kept value in words.
func (f *limitFacts) useOf(set levels.Setting, r levels.Resolved, fmtKept func(any) string) (use, kept string) {
	if f.lockOf(r) != "" {
		if k := keptOwn(r); k != nil {
			return "", fmt.Sprintf("This repository's own value (%s) is kept but doesn't apply while %s locks this. It applies again if they unlock.",
				fmtKept(k.Value), markerPlace(*r.LockedBy))
		}
		return "", ""
	}
	if r.From.Kind == levels.Repo && f.above != nil {
		return usageUseText(f.above(set)), ""
	}
	return "", ""
}

// limitsVersion is the version of the four editable numbers.
func limitsVersion(vals map[string]int) string {
	var b strings.Builder
	for _, d := range limitDefs {
		fmt.Fprintf(&b, "%s=%d|", d.Key, vals[d.Key])
	}
	for _, k := range []string{limitQuiet, limitBiggest, limitPlan, limitLeft} {
		fmt.Fprintf(&b, "%s=%d|", k, vals[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:12])
}

// limitQuietText is quiet hours in words where nobody's clock is known.
func limitQuietText(q settings.QuietHours) string {
	text := quiethours.Clock{Zone: time.UTC}.Words(q)
	if text == quiethours.None {
		return text
	}
	return text + " (UTC)"
}

// limitFactsFor reads the limits in force for repo: the repository's saved
// settings with the levels over them, with hours on the clock c. An error
// while they can't be read (fail closed: nothing shows as a number to
// change, nothing saves).
func (s *Server) limitFactsFor(ctx context.Context, repo string, c quiethours.Clock) (limitFacts, error) {
	base := s.Settings.Base
	st, own, err := s.editChecked(ctx, repo)
	if editStop(err) {
		return limitFacts{}, err
	}
	cfg := base
	if own {
		cfg = st.Apply(base)
	}
	var eff levels.Effective
	on := s.levelsOn(ctx)
	if on {
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil {
			return limitFacts{}, err
		}
		if lv == nil {
			return limitFacts{}, route.ErrSettingsUnavailable
		}
		eff = lv.eff
	}
	// held: the setting at levels, when levels are read and one is set.
	held := func(set levels.Setting) (levels.Resolved, bool) {
		if !on {
			return levels.Resolved{}, false
		}
		r := eff.Get(set)
		return r, r.Set
	}
	f := limitFacts{repo: repo, clock: c, vals: map[string]int{}, forms: map[string]any{}}
	if on {
		// Only a row set here needs to know what it would go back to.
		f.above = s.levelsAbove(ctx, repo)
	}
	add := func(d limitDef, now, def int, m levelMarker, locked, use, kept string) {
		f.vals[d.Key] = now
		f.rows = append(f.rows, limitRow{Key: d.Key, Name: d.Name, Text: d.Unit(now), Value: now, Min: d.Min, Max: d.Max,
			Down: now - 1, Up: now + 1, Marker: m, Default: d.Unit(def), Edit: locked == "", Locked: locked, UseText: use, Kept: kept, Hint: d.Hint})
	}
	here := repoMarker(repo, levels.Ref{Kind: levels.Repo}, nil)
	server := repoMarker(repo, levels.Ref{}, nil)
	merges := cfg.Merge.MergesPerHour()
	m, locked, use, kept := server, "", "", ""
	if own && st.Merge != nil && st.Merge.MaxPerHour != 0 {
		m = here
	}
	if r, ok := held(levels.MaxPerHour); ok {
		if n, ok := r.Value.(int); ok {
			merges, m, locked = n, f.markerOf(r), f.lockOf(r)
			use, kept = f.useOf(levels.MaxPerHour, r, func(v any) string { return limitDefs[0].Unit(asInt(v)) })
		}
	}
	add(limitDefs[0], merges, base.Merge.MergesPerHour(), m, locked, use, kept)
	m = server
	if own && st.PlannerDaily != 0 {
		m = here
	}
	add(limitDefs[1], cfg.PlannerDailyStarts(), base.PlannerDailyStarts(), m, "", "", "")
	m = server
	if own && st.ImproverDaily != 0 {
		m = here
	}
	add(limitDefs[2], cfg.ImproverDailyStarts(), base.ImproverDailyStarts(), m, "", "", "")
	claim := cfg.Leases.TTLMinutes
	m, locked = server, ""
	if own && claim != base.Leases.TTLMinutes {
		m = here
	}
	if r, ok := held(levels.ClaimMinutes); ok {
		if n, ok := r.Value.(int); ok {
			claim, m, locked = n, f.markerOf(r), f.lockOf(r)
		}
	}
	add(limitDefs[3], claim, base.Leases.TTLMinutes, m, locked, "", "")
	f.addLevelLimits(on, held)
	return f, nil
}

// limitsViewFor is the fold for the person on r, with res (what a post
// left) when there is one.
func (s *Server) limitsViewFor(r *http.Request, repo string, res *limitsResult) *limitsView {
	if s.Settings == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v := &limitsView{Repo: repo, Res: res, CanEdit: s.canEdit(ctx, r, repo) && s.settingsReady(), Clock: clockOf(r, s.now())}
	if v.Res == nil {
		v.Res = &limitsResult{}
	}
	f, err := s.limitFactsFor(ctx, repo, v.Clock)
	if err != nil {
		v.Unknown = "Couldn't read the limits, so none can be changed. Reload the page in 1 minute."
		v.CanEdit = false
		v.Open = v.Res.Problem != ""
		return v
	}
	v.Version = limitsVersion(f.vals)
	named := r.URL.Query().Get("limit")
	v.Named = named
	res = v.Res
	refused := res.Problem != "" || res.Stale
	v.Open = !res.Hours && (res.Saved || res.Ask != nil || refused)
	for _, row := range f.rows {
		row.Edit = row.Edit && v.CanEdit
		if row.Form != nil {
			row.Form.Hidden = append(row.Form.Hidden, uiField{Name: "v", Value: v.Version})
		}
		if row.Key == limitQuiet {
			v.Hours, v.HoursOpen = &row, res.Hours && refused || row.Key == named
			if row.Quiet != nil && r.PostForm.Has(quietStartField) && (res.Ask != nil || res.Problem != "") {
				row.Quiet.show(quietPosted(r)) // nothing is saved yet: what was picked stays
			}
			continue
		}
		v.Rows = append(v.Rows, row)
		v.Open = v.Open || row.Key == named
	}
	return v
}

// agentLimitsRoutes adds the fold's post.
func (s *Server) agentLimitsRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/"+limitsPost, s.settingsUI(s.saveLimits))
}

// limitsBack shows the card with res: an htmx press gets the card alone
// (200 whatever happened, the problem said inside it); else the page.
func (s *Server) limitsBack(w http.ResponseWriter, r *http.Request, repo string, code int, res limitsResult) {
	res.Hours, res.Row = r.PostFormValue(limitQuiet) != "", limitPressed(r.PostForm)
	if s.usageHX(w, r, repo, usageBackAgents, &usageState{Limits: &res}) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderAgents(w, r, repo, &usageState{Limits: &res})
}

// limitPressed is the key of the row a post of the fold is about, "" for
// none.
func limitPressed(form url.Values) string {
	if d, ok := limitFormDefByKey(form.Get(limitField)); ok {
		return d.Key
	}
	i := slices.IndexFunc(limitDefs, func(d limitDef) bool { return form.Has(d.Key) })
	if i < 0 {
		return ""
	}
	return limitDefs[i].Key
}

// saveLimits is POST /r/{owner}/{name}/agents/limits: one number of the
// fold, or one of its small forms. Lower
// saves at once with Undo; higher asks "Looser:" first and saves on "Use
// it" (confirm). The admin check is made again here.
func (s *Server) saveLimits(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Change the limits on Team.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	fail := func(code int, problem string) { s.limitsBack(w, r, repo, code, limitsResult{Problem: problem}) }
	if r.PostFormValue(saveAllField) != "" {
		s.limitsBack(w, r, repo, http.StatusConflict, limitsResult{Stale: true})
		return
	}
	pressedSteps(r.PostForm)
	var def limitDef
	var n int
	found := false
	if d, ok := limitFormDefByKey(r.PostFormValue(limitField)); ok {
		def, found = d, true
	} else if r.PostFormValue(limitQuiet) != "" {
		def, found = quietDef, true
	}
	for _, d := range limitDefs {
		if found {
			break
		}
		raw := strings.TrimSpace(r.PostFormValue(d.Key))
		if raw == "" {
			continue
		}
		v, err := strconv.Atoi(raw)
		if err != nil || v < d.Min || v > d.Max {
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: %s must be a whole number from %d to %d. Type one in that range.", d.Name, d.Min, d.Max))
			return
		}
		def, n, found = d, v, true
		break
	}
	switch {
	case !found:
		fail(http.StatusUnprocessableEntity, "Nothing was saved: change one of the numbers.")
		return
	case s.Settings == nil:
		fail(http.StatusServiceUnavailable, "This server keeps no repository settings, so this can't be changed here. Whoever runs it sets up the database.")
		return
	}
	ctx, cancel, f, ok := s.limitsReady(w, r, repo)
	if !ok {
		return
	}
	defer cancel()
	s.finishLimit(ctx, w, r, repo, s.prepareLimit(ctx, w, r, repo, def, n, f), f)
}

// limitsReady is what every save of the fold starts with: the admin check
// and the limits in force. When it answers not ok it has said why.
func (s *Server) limitsReady(w http.ResponseWriter, r *http.Request, repo string) (context.Context, context.CancelFunc, limitFacts, bool) {
	fail := func(code int, problem string) { s.limitsBack(w, r, repo, code, limitsResult{Problem: problem}) }
	if s.Settings == nil {
		fail(http.StatusServiceUnavailable, "This server keeps no repository settings, so this can't be changed here. Whoever runs it sets up the database.")
		return nil, nil, limitFacts{}, false
	}
	if may, problem := s.mayEdit(r.Context(), r, repo); !may {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return nil, nil, limitFacts{}, false
		}
		fail(http.StatusForbidden, "Only the repository's admins can change the limits. Ask one of them.")
		return nil, nil, limitFacts{}, false
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return nil, nil, limitFacts{}, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	f, err := s.limitFactsFor(ctx, repo, clockOf(r, s.now()))
	if err != nil {
		cancel()
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: Mergepace couldn't read the limits in force. Try again in 1 minute.")
		return nil, nil, limitFacts{}, false
	}
	return ctx, cancel, f, true
}

// prepareLimit works out the save of one number or form of the fold, with
// the checks, and makes none of it.
func (s *Server) prepareLimit(ctx context.Context, w http.ResponseWriter, r *http.Request, repo string, def limitDef, n int, f limitFacts) limitStep {
	if def.Key == limitMerges && s.levelsOn(ctx) {
		// The brake is a setting of its own at levels: it is saved alone at
		// the repository's level, so every other merge rule stays inherited
		// and later changes above keep reaching it (#4548).
		def.Level = levels.MaxPerHour
	}
	// Taking the repository's own value back is never looser, so a lock
	// from above doesn't stop it. Only a row kept at a level can be taken
	// back with unset=1 (saveLevelLimit); for any other row the post is an
	// ordinary save and is checked against the lock (fail closed).
	forgetting := (r.PostFormValue(unsetField) == "1" && def.Level != "") || r.PostFormValue(limitQuiet) == quietRemove
	if i := slices.IndexFunc(f.rows, func(row limitRow) bool { return row.Key == def.Key }); i >= 0 && f.rows[i].Locked != "" && !forgetting {
		return def.refused(http.StatusConflict, "Nothing was saved: "+def.Name+" is locked. "+f.rows[i].Locked)
	}
	if def.Level != "" {
		return s.prepareLevelLimit(ctx, w, r, repo, def, n, f)
	}
	was := f.vals[def.Key]
	version := limitsVersion(f.vals)
	switch {
	case n == was:
		return def.same()
	case r.PostFormValue("v") != version:
		return def.stale()
	}
	st := limitStep{def: def, value: n, keep: "Keep " + def.Unit(was)}
	if n > was {
		st.lines, st.confirm = []string{def.Looser(was, n)}, "1"
	}
	st.commit = func() (limitsResult, int) {
		by, at := s.user(r), s.Now().UTC()
		copied := false
		_, _, err := s.updateHeld(ctx, s.heldByOf(r), repo, func(st *settings.Settings) {
			switch def.Key {
			case limitMerges:
				// Without levels, a repository's saved settings can't hold the
				// brake alone: nil rules follow the server's, so the brake is
				// kept in a copy of them (the rules it follows, which without
				// levels are the server's), and the saved line says so.
				if st.Merge != nil {
					p := *st.Merge
					p.MaxPerHour = n
					st.Merge = &p
					break
				}
				p := s.Settings.Base.Merge
				p.MaxPerHour = n
				st.Merge = &p
				copied = true
			case limitPlanner:
				st.PlannerDaily = n
			case limitImprove:
				st.ImproverDaily = n
			case limitClaim:
				st.ClaimMinutes = n
			}
			st.UpdatedBy, st.UpdatedAt = by, at
		})
		if err != nil {
			code, msg, _ := heldRefused(err, saveErrCode(w, err))
			return limitsResult{Problem: msg}, code
		}
		if n > was {
			s.Log.Info("settings change", "repo", repo, "by", by, "change", def.Looser(was, n))
		}
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", def.Key)
		s.afterSettings(repo)
		to := def.Unit(n)
		if copied {
			to += mergesCopiedText
		}
		return limitsResult{Saved: true, Key: def.Key, Name: def.Name, From: def.Unit(was), To: to, FromN: was}, http.StatusOK
	}
	return st
}

// mergesCopiedText follows the Saved line when Merges an hour was saved
// without levels on a repository with no merge rules of its own: the
// server's rules were copied with it (#4548).
const mergesCopiedText = ". The server's merge rules were copied to this repository with it, so later changes to them don't reach it; change them on Rules."
