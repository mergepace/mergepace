package web

// The usage form: how much agents may do (split from agents.go, #5878).

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Where the usage choice goes back to after it is posted.
const (
	usageBackAgents = "agents"
	usageBackSetup  = "setup"
)

// usageChoice is one size on the page.
type usageChoice struct {
	Key, Name, Hint string
	On              bool
	// Line is what it sets, in one unit.
	Line string
}

// usageRow is one number under the sizes, with its range, its default and
// where the value in force comes from.
type usageRow struct {
	Key, Name                string
	Value, Min, Max, Default int
	// Down and Up are what the − and + buttons set.
	Down, Up int
	// Marker is where the value comes from, or who locks it (repoMarker).
	Marker levelMarker
	// Locked is the lock's sentence ("Locked by organization acme. An
	// admin of acme can unlock it."): the value is then text, with no
	// stepper. Kept is the sentence for the repository's own value kept
	// below that lock. UseText is "Use the organization fabrikam value", on a
	// row set here under a level that sets the value (empty: none).
	Locked, Kept, UseText string
}

// usageConfirm is the "Looser:" confirmation of a change.
type usageConfirm struct {
	// Name is what is asked for ("High", "Most agents at once to 12").
	Name string
	// Fields are the values to save, as the post sends them.
	Fields []usageField
	// Forget are the rows whose own value goes (the value above applies).
	Forget []string
	// Restore are own values to write back (Undo of a forget).
	Restore []usageRestore
	Lines   []string
	// Keep is the "Keep N" button's text.
	Keep string
}

// usageRestore is a repository's own value that was forgotten, to write back
// (Undo): the row, and the value as JSON in the setting's own type.
type usageRestore struct {
	Key, JSON string
}

// usageField is one number a post sets.
type usageField struct {
	Key   string
	Value int
}

// usageChange is one saved change, for the "Saved: X → Y · Undo" line.
type usageChange struct {
	Key, Name string
	From, To  int
}

// usageView is the choice as a page shows it.
type usageView struct {
	Repo, Back string
	Choices    []usageChoice
	Rows       []usageRow
	Custom     bool
	// OpenRows: the fold under Most is open, for a visit when a number in
	// it is the repository's own, a change to a number in it
	// (or for an address that asks for it).
	OpenRows bool
	// Now says what is in force, in plain words.
	Now     string
	CanEdit bool
	Version string
	Confirm *usageConfirm
	// Saved: the choice was just saved, with each change; Stale: the values
	// changed since the page was shown, so nothing was saved.
	Saved   bool
	Changes []usageChange
	// Forgot: the repository's own value of these rows was removed.
	Forgot []string
	// Restore holds what Undo of a forget puts back.
	Restore []usageRestore
	Stale   bool
	Problem string
	// Differs is the line at the top of Team: the workspace defaults this
	// repository changes (nil: none).
	Differs *repoDiffers
	// Pressed is the row the last press was about ("" for a size or none):
	// its answer stands under it.
	Pressed string
	// Team is "Your team" (team.go), on the Agents screen only; nil
	// elsewhere or while the launchers can't be read.
	Team *teamView
	// BudgetForm is the Usage budget part of the card (agentsbudget.go),
	// on the Agents screen only.
	BudgetForm *usageBudgetView
	// LimitsForm is the More limits fold (agentsbudget.go), on the Agents
	// screen only.
	LimitsForm *limitsView
}

// usageState is what a post leaves for the page it goes back to.
type usageState struct {
	Confirm      *usageConfirm
	Problem      string
	Stale, Saved bool
	Changes      []usageChange
	// Forgot are the rows whose own value was removed.
	Forgot []string
	// Restore are those own values, for Undo.
	Restore []usageRestore
	// Link is set on a notice read from the address (usageStateOf), not made
	// by a post: usageForm shows it only when the saved settings agree.
	Link  bool
	Stamp int64
	// Team is what a post of "Your team" left (team.go).
	Team *teamState
	// Budget is what a post of the usage budget form left
	// (agentsbudget.go).
	Budget *budgetResult
	// Limits is what a post of More limits left (agentsbudget.go).
	Limits *limitsResult
}

// inFold reports whether st saved or asks about a number other than Most,
// which stands above the fold the others are in.
func (st *usageState) inFold() bool {
	keys := slices.Clone(st.Forgot)
	for _, c := range st.Changes {
		keys = append(keys, c.Key)
	}
	if c := st.Confirm; c != nil {
		keys = append(keys, c.Forget...)
		for _, f := range c.Fields {
			keys = append(keys, f.Key)
		}
		for _, x := range c.Restore {
			keys = append(keys, x.Key)
		}
	}
	return slices.ContainsFunc(keys, func(k string) bool { return k != settings.UsageMost })
}

// usageVersion is the version of the settings a preset changes (fewest and
// most agents at once, starts a day, reviewers).
func usageVersion(cfg config.Config, reviewers int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d|%d|%d|%d", cfg.Pace.MinAgents, cfg.Pace.MaxAgents, cfg.Pace.DailyStarts, reviewers)))
	return hex.EncodeToString(sum[:12])
}

// usageLevels is what usageBaseFrom reads for a repository: usageBase's
// base and inForce, the Reviewers at once of each (0 while this copy
// doesn't read levels, or none of them sets it: the default then), and
// the level each row's value in force comes from (a zero Ref while this
// copy doesn't read levels, or none of them sets it).
type usageLevels struct {
	base, inForce       config.Config
	baseRev, inForceRev int
	from                map[string]levels.Ref
	// held is each row's lock from above and the repository's own value
	// kept below it (nil while this copy doesn't read levels).
	held map[string]usageHeld
}

// usageHeld is what the levels above say about one row beyond where its
// value comes from: the level that locks it (nil when none does), and the
// repository's own value kept but not applying while it does.
type usageHeld struct {
	Lock *levels.Ref
	Kept *levels.Held
}

// keptOwn is the repository's own value among the values kept below a
// lock, nil when it has none.
func keptOwn(r levels.Resolved) *levels.Held {
	for _, h := range r.Kept {
		if h.Level.Kind == levels.Repo && !h.Unusable {
			h := h
			return &h
		}
	}
	return nil
}

// usageRev is n, a Reviewers at once read from levels, or the default when
// none was read.
func usageRev(n int) int {
	return settings.Settings{ReviewParallel: n}.Reviewers()
}

// ownRev is st's own Reviewers at once over base, the one a repository
// that sets none follows.
func ownRev(st settings.Settings, base int) int {
	if st.ReviewParallel == 0 {
		return usageRev(base)
	}
	return st.Reviewers()
}

// usageBaseFrom is usageBase, with Reviewers at once and where each value
// in force comes from.
func (s *Server) usageBaseFrom(ctx context.Context, repo string) (usageLevels, error) {
	base := s.Settings.Base
	if !s.levelsOn(ctx) {
		return usageLevels{base: base, inForce: base}, nil
	}
	db := s.levelsStore()
	if db == nil {
		return usageLevels{}, route.ErrSettingsUnavailable
	}
	rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
	defer cancel()
	r, err := s.levelsRepo(rctx, repo, s.readRepoID(rctx, repo))
	if err != nil {
		return usageLevels{}, route.ErrSettingsUnavailable
	}
	chain, err := db.ReadChain(rctx, r)
	if err != nil {
		return usageLevels{}, route.ErrSettingsUnavailable
	}
	server, _ := s.serverLevel()
	read := func(c levels.Chain) (out config.Config, rev int, from map[string]levels.Ref, held map[string]usageHeld, err error) {
		eff, err := levels.Resolve(c, server)
		if err != nil {
			return config.Config{}, 0, nil, nil, &levelsUnusableError{err: err}
		}
		out, from, held = s.Settings.Base, map[string]levels.Ref{}, map[string]usageHeld{}
		hold := func(res levels.Resolved, keys ...string) {
			for _, k := range keys {
				held[k] = usageHeld{Lock: res.LockedBy, Kept: keptOwn(res)}
			}
		}
		if res := eff.Get(levels.Agents); res.Set {
			from[settings.UsageFewest], from[settings.UsageMost] = res.From, res.From
			hold(res, settings.UsageFewest, settings.UsageMost)
			if a, ok := res.Value.(levels.AgentRange); ok {
				out.Pace.MinAgents, out.Pace.MaxAgents = a.Fewest, a.Most
			}
		}
		if res := eff.Get(levels.StartBudget); res.Set {
			from[settings.UsageStarts] = res.From
			hold(res, settings.UsageStarts)
			if n, ok := res.Value.(int); ok {
				out.Pace.DailyStarts = n
			}
		}
		if res := eff.Get(levels.ReviewParallel); res.Set {
			from[settings.UsageReviewers] = res.From
			hold(res, settings.UsageReviewers)
			rev, _ = res.Value.(int)
		}
		return out, rev, from, held, nil
	}
	var u usageLevels
	c := chain.Chain()
	if u.inForce, u.inForceRev, u.from, u.held, err = read(c); err != nil {
		return usageLevels{}, err
	}
	c = levels.Above(c) // what it follows when it sets none of its own
	if u.base, u.baseRev, _, _, err = read(c); err != nil {
		return usageLevels{}, err
	}
	return u, nil
}

// usageNow is the settings in force for repo: the full settings and the
// reviewers at once. ok is false while they can't be told.
func (s *Server) usageNow(ctx context.Context, repo string) (cfg config.Config, reviewers int, ok bool) {
	cfg, reviewers, _, ok = s.usageNowFrom(ctx, repo)
	return cfg, reviewers, ok
}

// usageNowFrom is usageNow and what the levels say of each row (where its
// value comes from, its lock and the own value kept below it).
func (s *Server) usageNowFrom(ctx context.Context, repo string) (cfg config.Config, reviewers int, lv usageLevels, ok bool) {
	if s.Settings == nil {
		return config.Config{}, 0, usageLevels{}, false
	}
	u, err := s.usageBaseFrom(ctx, repo)
	if err != nil {
		return config.Config{}, 0, usageLevels{}, false
	}
	st, own, err := s.editChecked(ctx, repo)
	if editStop(err) {
		return config.Config{}, 0, usageLevels{}, false
	}
	cfg = u.base
	if own {
		cfg = st.Apply(u.base)
	}
	if !s.levelsOn(ctx) {
		return cfg, st.Reviewers(), usageLevels{}, true
	}
	// Only the levels count then, not the row's copy: the values in force
	// from the repository's level or the ones above it (#4553).
	usageInForce(&cfg, u)
	return cfg, usageRev(u.inForceRev), u, true
}

// usageInForce puts the values in force at levels (u.inForce) in cfg: the
// agents at once and the Agent starts a day.
func usageInForce(cfg *config.Config, u usageLevels) {
	cfg.Pace.MinAgents, cfg.Pace.MaxAgents = u.inForce.Pace.MinAgents, u.inForce.Pace.MaxAgents
	cfg.Pace.DailyStarts = u.inForce.Pace.DailyStarts
}

// usageMarker is a row's marker: where its value comes from, or who locks
// it (repoMarker). Before this copy reads levels, "Set here" is a value
// that differs from the server's.
func (s *Server) usageMarker(repo, key string, cfg config.Config, rev int, lv usageLevels) levelMarker {
	if lv.from != nil {
		return repoMarker(repo, lv.from[key], lv.held[key].Lock)
	}
	base := s.Settings.Base
	own := false
	switch key {
	case settings.UsageFewest:
		own = cfg.Pace.MinAgents != base.Pace.MinAgents
	case settings.UsageMost:
		own = cfg.Pace.MaxAgents != base.Pace.MaxAgents
	case settings.UsageReviewers:
		own = rev != settings.DefaultReviewParallel
	case settings.UsageStarts:
		own = cfg.Pace.DailyStarts != base.Pace.DailyStarts
	}
	if own {
		return repoMarker(repo, levels.Ref{Kind: levels.Repo}, nil)
	}
	return repoMarker(repo, levels.Ref{}, nil)
}

// usageKeptText is the repository's own value kept below a lock, in words
// ("1 to 4 agents").
func usageKeptText(key string, v any) string {
	switch x := v.(type) {
	case levels.AgentRange:
		return fmt.Sprintf("%d to %d agents", x.Fewest, x.Most)
	case int:
		switch key {
		case settings.UsageReviewers:
			return plural(x, "reviewer", "reviewers")
		case settings.UsageStarts:
			return fmt.Sprintf("%d agent starts a day", x)
		}
		return strconv.Itoa(x)
	}
	return fmt.Sprint(v)
}

// usageValues is the four numbers of cfg and rev, by row key.
func usageValues(cfg config.Config, rev int) map[string]int {
	return map[string]int{settings.UsageFewest: cfg.Pace.MinAgents, settings.UsageMost: cfg.Pace.MaxAgents,
		settings.UsageReviewers: rev, settings.UsageStarts: cfg.Pace.DailyStarts}
}

// usageForm is the choice for repo, or nil when this server keeps no
// settings or they can't be read just now.
func (s *Server) usageForm(r *http.Request, repo, back string, state *usageState) *usageView {
	cfg, rev, lv, ok := s.usageNowFrom(r.Context(), repo)
	if !ok {
		return nil
	}
	key := settings.UsageOf(cfg, rev)
	v := &usageView{Repo: repo, Back: back, Custom: key == settings.UsageCustom, Version: usageVersion(cfg, rev),
		CanEdit: s.canEdit(r.Context(), r, repo) && s.settingsReady()}
	v.OpenRows = r.URL.Query().Get("usage") == "custom"
	v.Now = settings.UsageLine(cfg.Pace.MaxAgents, rev, cfg.Pace.DailyStarts) + "."
	for _, p := range settings.UsagePresets {
		v.Choices = append(v.Choices, usageChoice{Key: p.Key, Name: p.Name, Hint: p.Hint, On: p.Key == key,
			Line: settings.UsageLine(p.MaxAgents, p.Reviewers, p.DailyStarts)})
	}
	now, base := usageValues(cfg, rev), usageValues(s.Settings.Base, settings.DefaultReviewParallel)
	if lv.from != nil {
		base = usageValues(lv.base, lv.baseRev) // the workspace's values: what this repository has unless it changes them
	}
	for _, row := range settings.UsageRows {
		v.Rows = append(v.Rows, usageRow{Key: row.Key, Name: row.Name, Value: now[row.Key], Min: row.Min, Max: row.Max,
			Default: base[row.Key], Down: now[row.Key] - 1, Up: now[row.Key] + 1, Marker: s.usageMarker(repo, row.Key, cfg, rev, lv)})
		last := &v.Rows[len(v.Rows)-1]
		if l := lv.held[row.Key].Lock; l != nil && l.Kind != levels.Repo {
			last.Locked = last.Marker.From + ". " + last.Marker.Note
			// Fewest and Most are one value at the levels (an agents range),
			// so what is kept below the lock is said once, on Most.
			if k := lv.held[row.Key].Kept; k != nil && row.Key != settings.UsageFewest {
				last.Kept = fmt.Sprintf("This repository's own value (%s) is kept but doesn't apply while %s locks this. It applies again if they unlock.",
					usageKeptText(row.Key, k.Value), markerPlace(*l))
			}
		} else if lv.from[row.Key].Kind == levels.Repo {
			last.UseText = useWorkspaceValue
		}
		// Fewest can't go above Most, so its + is off at Most instead of
		// pressing it only to be refused (#3271).
		if row.Key == settings.UsageFewest && cfg.Pace.MaxAgents < row.Max {
			v.Rows[len(v.Rows)-1].Max = cfg.Pace.MaxAgents
		}
	}
	if v.Custom && r.Method == http.MethodGet {
		// Numbers of its own in the fold show on a visit: no size says them.
		v.OpenRows = v.OpenRows || slices.ContainsFunc(v.Rows, func(row usageRow) bool { return row.Key != settings.UsageMost && row.Value != row.Default })
	}
	var team *teamState
	if state != nil && state.Link && !s.usageSavedHere(r, repo, state, usageValues(cfg, rev)) {
		state = nil // an address that matches no real save shows nothing
	}
	if state != nil {
		v.Confirm, v.Problem, v.Stale, v.Saved, v.Changes, v.Forgot, v.Restore = state.Confirm, state.Problem, state.Stale, state.Saved, state.Changes, state.Forgot, state.Restore
		team = state.Team
		v.OpenRows = v.OpenRows || state.inFold()
		if back == usageBackAgents && state.Budget == nil && state.Limits == nil && state.Team == nil {
			v.Pressed = usageRowPressed(r.PostForm)
		}
	}
	if back == usageBackAgents {
		v.Differs = s.repoDiffersOf(r.Context(), repo, teamSettings())
		v.Team = s.teamForm(r, repo, cfg, team)
		var res *budgetResult
		if state != nil {
			res = state.Budget
		}
		v.BudgetForm = s.budgetViewFor(r, repo, res)
		var lres *limitsResult
		if state != nil {
			lres = state.Limits
		}
		v.LimitsForm = s.limitsViewFor(r, repo, lres)
	}
	narrowRanges(v, s.serverAdmin(r)) // the normal view's ranges (agentspage.go)
	return v
}

// agentUsageRoutes adds the usage choice's post.
func (s *Server) agentUsageRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/agents/usage", s.settingsUI(s.saveUsage))
	s.agentBudgetRoutes(mux) // agentsbudget.go
	s.agentLimitsRoutes(mux) // agentsbudget.go
	s.teamRoutes(mux)        // team.go
}

// usageBack renders the page the choice was posted from, with state: an
// htmx press (#3106) gets only the "How much agents may do" block (and
// "Your team", which the same numbers change), 200 whatever happened, with
// the problem said inside it.
func (s *Server) usageBack(w http.ResponseWriter, r *http.Request, repo, back string, code int, state usageState) {
	if s.usageHX(w, r, repo, back, &state) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	if back == usageBackSetup {
		s.renderSetupPage(w, r, repo, setupProblem{Usage: &state})
		return
	}
	s.renderAgents(w, r, repo, &state)
}

// usageHX answers an htmx press on the usage choice with the "usagehx"
// block as state leaves it. It reports false, and writes nothing, for any
// other request.
func (s *Server) usageHX(w http.ResponseWriter, r *http.Request, repo, back string, state *usageState) bool {
	if !isHX(r) {
		return false
	}
	d := pageData{Repo: repo, Usage: s.usageForm(r, repo, back, state)}
	if back == usageBackAgents {
		// The Budget block rides inside the card, so the card swapped in
		// carries it (pageData.Budget).
		may, _, _ := s.pageAccess(r.Context(), r, repo, false)
		d.RepoPage = &repoData{Repo: repo, Budget: s.agentsBudget(r, repo, may)}
	}
	return s.renderHX(w, r, "agents", "usagehx", d)
}

// saveUsage is POST /r/{owner}/{name}/agents/usage.
func (s *Server) saveUsage(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Choose how much agents can use on Agents.", http.StatusForbidden)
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
	pressedSteps(r.PostForm)
	back := usageBackAgents
	if r.PostFormValue("back") == usageBackSetup {
		back = usageBackSetup
	}
	fail := func(code int, problem string) { s.usageBack(w, r, repo, back, code, usageState{Problem: problem}) }
	// What to set: a size, or one or more numbers (a row, or Undo).
	preset, isPreset := settings.UsageByKey(r.PostFormValue("preset"))
	var fields []usageField
	for _, row := range settings.UsageRows {
		raw := strings.TrimSpace(r.PostFormValue(row.Key))
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: %s must be a whole number from %d to %d. Type one in that range.", row.Name, row.Min, row.Max))
			return
		}
		fields = append(fields, usageField{Key: row.Key, Value: n})
	}
	// Rows whose own value to remove ("Use the ... value", "Use the locked
	// value and forget mine").
	var forgets []string
	for _, k := range r.PostForm["forget"] {
		if _, ok := settings.UsageRowByKey(k); ok && !slices.Contains(forgets, k) {
			forgets = append(forgets, k)
		}
	}
	// Own values to write back (Undo of a forget): the row and its value.
	var restores []usageRestore
	for _, k := range r.PostForm["restore"] {
		if _, ok := settings.UsageRowByKey(k); ok && !slices.ContainsFunc(restores, func(x usageRestore) bool { return x.Key == k }) {
			restores = append(restores, usageRestore{Key: k, JSON: r.PostFormValue("own." + k)})
		}
	}
	if !isPreset && len(fields) == 0 && len(forgets) == 0 && len(restores) == 0 {
		fail(http.StatusUnprocessableEntity, "Nothing was saved: pick Low, Normal or High, or change one of the numbers.")
		return
	}
	if s.Settings == nil {
		fail(http.StatusServiceUnavailable, "This server keeps no repository settings, so this can't be changed here. Whoever runs it sets up the database.")
		return
	}
	if may, problem := s.mayEdit(r.Context(), r, repo); !may {
		if problem != "" {
			fail(http.StatusServiceUnavailable, problem)
			return
		}
		fail(http.StatusForbidden, "Only the repository's admins can change how much agents use. Ask one of them.")
		return
	}
	if !s.settingsReady() {
		fail(http.StatusServiceUnavailable, "Saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, err.Error())
		return
	}
	sent, confirmed := r.PostFormValue("v"), r.PostFormValue("confirm") == "1"
	u, err := s.usageBaseFrom(r.Context(), repo)
	base, inForce, from := u.base, u.inForce, u.from[settings.UsageMost]
	if err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: Mergepace couldn't read the settings in force. Try again in 1 minute.")
		return
	}
	if len(restores) > 0 && s.levelsOn(r.Context()) {
		if isPreset || len(fields) > 0 || len(forgets) > 0 {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: put one value back at a time, or change the numbers, not both.")
			return
		}
		s.restoreUsageAtLevels(w, r, repo, back, restores, u, confirmed)
		return
	}
	if len(forgets) > 0 && s.levelsOn(r.Context()) {
		if isPreset || len(fields) > 0 {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: take back one value at a time, or change the numbers, not both.")
			return
		}
		s.forgetUsageAtLevels(w, r, repo, back, forgets, u, sent, confirmed)
		return
	}
	by, at := s.user(r), s.Now().UTC()
	// The Most in force (a server's, organization's or project's too):
	// Fewest can never be above it.
	var mostCap settings.MostInForce
	if s.levelsOn(r.Context()) {
		// The repository may raise its own Most (a looser change it
		// confirms): a Most sent with Fewest is the one in force after this
		// save, so a higher level's number caps only a Fewest sent alone (a
		// Most locked from above refuses the raise on its own).
		setsMost := slices.ContainsFunc(fields, func(f usageField) bool { return f.Key == settings.UsageMost })
		if !setsMost {
			switch from.Kind {
			case levels.Org:
				mostCap = settings.MostInForce{Most: inForce.Pace.MaxAgents, From: "the workspace"}
			case levels.Server, "": // "": nothing sets it, so the server's own default
				mostCap = settings.MostInForce{Most: inForce.Pace.MaxAgents, From: "this server"}
			}
		}
	}
	const (
		saved = iota
		unchanged
		stale
		confirm
		refused
	)
	var (
		out     int
		lines   []string
		bad     string
		changes []usageChange
		forgot  []string
	)
	// Agents at the same time is a setting levels hold: saved at the
	// repository's level too (updateHeld), and there only once levels are
	// read.
	_, _, err = s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		lines, changes = nil, nil
		was, wasRev := st.Apply(base), st.Reviewers()
		on := s.levelsOn(r.Context())
		if on {
			// What the page showed (usageNowFrom): the values in force.
			usageInForce(&was, u)
			wasRev = usageRev(u.inForceRev)
		}
		next := *st
		if isPreset {
			preset.Choose(&next)
		}
		// Most first, so Fewest follows it down and a Fewest sent with it
		// is checked against the new Most.
		slices.SortStableFunc(fields, func(a, b usageField) int { return cmp.Compare(usageOrder(a.Key), usageOrder(b.Key)) })
		for _, f := range fields {
			if err := settings.SetUsage(&next, f.Key, f.Value, mostCap); err != nil {
				bad = err.Error()
				out = refused
				return
			}
		}
		for _, k := range forgets {
			usageForget(&next, k)
		}
		now, nowRev := next.Apply(base), next.Reviewers()
		if on {
			// A Reviewers at once the repository doesn't set follows the
			// levels above it.
			nowRev = ownRev(next, u.baseRev)
		}
		// A number locked from above isn't changed from here: refused with
		// the lock's sentence, nothing saved.
		touched := usageTouched(isPreset, fields)
		wasVals, nowVals := usageValues(was, wasRev), usageValues(now, nowRev) // nowVals: as the post asks, before what a lock keeps
		for _, row := range settings.UsageRows {
			if l := u.held[row.Key].Lock; l != nil && l.Kind != levels.Repo && slices.Contains(touched, row.Key) && wasVals[row.Key] != nowVals[row.Key] {
				m := repoMarker(repo, *l, l)
				bad = fmt.Sprintf("Nothing was saved: %s is locked. %s. %s", row.Name, m.From, m.Note)
				out = refused
				return
			}
		}
		// A value kept below a lock doesn't apply: what is in force stays.
		for _, row := range settings.UsageRows {
			if l := u.held[row.Key].Lock; l != nil && l.Kind != levels.Repo {
				switch row.Key {
				case settings.UsageFewest:
					now.Pace.MinAgents = was.Pace.MinAgents
				case settings.UsageMost:
					now.Pace.MaxAgents = was.Pace.MaxAgents
				case settings.UsageReviewers:
					nowRev = wasRev
				case settings.UsageStarts:
					now.Pace.DailyStarts = was.Pace.DailyStarts
				}
			}
		}
		nowVals = usageValues(now, nowRev)
		switch {
		case usageVersion(now, nowRev) == usageVersion(was, wasRev) && (len(forgets) == 0 || usageOwn(next) == usageOwn(*st)):
			out = unchanged
			return
		case sent != usageVersion(was, wasRev):
			out = stale
			return
		}
		lines = settings.UsageLooser(was, wasRev, now, nowRev)
		if len(lines) > 0 && !confirmed {
			out = confirm
			return
		}
		out = saved
		changes = usageChanges(wasVals, nowVals)
		forgot = forgets
		next.UpdatedBy, next.UpdatedAt = by, at
		*st = next
	})
	switch {
	case err != nil:
		code, msg, _ := heldRefused(err, saveErrCode(w, err))
		fail(code, msg)
		return
	case out == refused:
		fail(http.StatusUnprocessableEntity, bad)
		return
	case out == stale:
		s.usageBack(w, r, repo, back, http.StatusConflict, usageState{Stale: true})
		return
	case out == confirm:
		s.usageBack(w, r, repo, back, http.StatusOK, usageState{Confirm: s.usageConfirmOf(r, repo, preset, isPreset, fields, forgets, lines)})
		return
	}
	if out == saved {
		for _, l := range lines {
			s.Log.Info("settings change", "repo", repo, "by", by, "change", l)
		}
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "usage")
		s.afterSettings(repo)
	}
	s.usageDone(w, r, repo, back, changes, forgot)
}

// usageLevelSetting is the setting at levels a usage row is kept as.
func usageLevelSetting(key string) levels.Setting {
	switch key {
	case settings.UsageReviewers:
		return levels.ReviewParallel
	case settings.UsageStarts:
		return levels.StartBudget
	}
	return levels.Agents
}

// forgetUsageAtLevels takes the repository's own values of forgets back to
// what the levels above say ("Use the organization X value", "Use the locked
// value and forget mine"): each is removed at the repository's level. A
// value that gets looser is asked about first ("Looser:"); a value kept
// below a lock changes nothing in force, so it is never asked about.
func (s *Server) forgetUsageAtLevels(w http.ResponseWriter, r *http.Request, repo, back string, forgets []string, u usageLevels, sent string, confirmed bool) {
	ctx := r.Context()
	fail := func(code int, problem string) { s.usageBack(w, r, repo, back, code, usageState{Problem: problem}) }
	was, wasRev := u.inForce, usageRev(u.inForceRev)
	if sent != usageVersion(was, wasRev) {
		s.usageBack(w, r, repo, back, http.StatusConflict, usageState{Stale: true})
		return
	}
	db := s.levelsStore()
	if db == nil {
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+levelsOffText)
		return
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+levelReadFailedText)
		return
	}
	type step struct {
		d  levels.Def
		ck *checkedChange
	}
	var steps []step
	var restore []usageRestore
	now, nowRev := was, wasRev
	seen := map[levels.Setting]bool{}
	for _, k := range forgets {
		switch k {
		case settings.UsageFewest, settings.UsageMost:
			now.Pace.MinAgents, now.Pace.MaxAgents = u.base.Pace.MinAgents, u.base.Pace.MaxAgents
		case settings.UsageReviewers:
			nowRev = usageRev(u.baseRev)
		case settings.UsageStarts:
			now.Pace.DailyStarts = u.base.Pace.DailyStarts
		}
		set := usageLevelSetting(k)
		if seen[set] || !c.own.Level.Settings[set].IsSet() {
			continue
		}
		seen[set] = true
		d, _ := levels.Lookup(set)
		ck, p := s.checkLevelChange(ctx, c, d, store.Change{Setting: set, Op: store.UseParent, Version: c.own.Version(set)})
		if p != nil {
			fail(p.code, "Nothing was saved: "+p.detail)
			return
		}
		steps = append(steps, step{d, ck})
		if j, err := json.Marshal(c.own.Level.Settings[set].Value); err == nil {
			restore = append(restore, usageRestore{Key: k, JSON: string(j)})
		}
	}
	// What gets looser is worked out from the values in force, as the
	// numbers' own save does, with the lock kept values changing nothing.
	if lines := settings.UsageLooser(was, wasRev, now, nowRev); len(lines) > 0 && !confirmed {
		s.usageBack(w, r, repo, back, http.StatusOK, usageState{Confirm: s.usageConfirmOf(r, repo, settings.UsagePreset{}, false, nil, forgets, lines)})
		return
	}
	for _, st := range steps {
		if p, retry := s.commitLevelChange(ctx, r, c, st.d, st.ck); p != nil {
			if retry {
				w.Header().Set("Retry-After", "60")
			}
			if p.code == http.StatusConflict {
				s.usageBack(w, r, repo, back, http.StatusConflict, usageState{Stale: true})
				return
			}
			fail(p.code, "Nothing was saved: "+p.detail)
			return
		}
	}
	if len(steps) > 0 {
		by := s.user(r)
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", "usage")
		s.afterSettings(repo)
	}
	var forgot []string
	if len(steps) > 0 {
		forgot = forgets
	} else {
		restore = nil
	}
	s.usageDone(w, r, repo, back, usageChanges(usageValues(was, wasRev), usageValues(now, nowRev)), forgot, restore...)
}

// restoreUsageAtLevels is Undo of a forget: it writes the forgotten own
// values back at the repository's level, through the same checks as a save.
// A row locked from above is refused; a row that has an own value again is
// left alone (changed while looking); a value that would make what is in
// force looser is asked about first ("Looser:").
func (s *Server) restoreUsageAtLevels(w http.ResponseWriter, r *http.Request, repo, back string, restores []usageRestore, u usageLevels, confirmed bool) {
	ctx := r.Context()
	fail := func(code int, problem string) { s.usageBack(w, r, repo, back, code, usageState{Problem: problem}) }
	db := s.levelsStore()
	if db == nil {
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+levelsOffText)
		return
	}
	c := &levelCall{db: db}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, "Nothing was saved: "+levelReadFailedText)
		return
	}
	type step struct {
		d  levels.Def
		ck *checkedChange
	}
	var steps []step
	var lines []string
	seen := map[levels.Setting]bool{}
	for _, rs := range restores {
		set := usageLevelSetting(rs.Key)
		if seen[set] {
			continue
		}
		seen[set] = true
		row, _ := settings.UsageRowByKey(rs.Key)
		if l := u.held[rs.Key].Lock; l != nil && l.Kind != levels.Repo {
			m := repoMarker(repo, *l, l)
			fail(http.StatusUnprocessableEntity, fmt.Sprintf("Nothing was saved: %s is locked. %s. %s", row.Name, m.From, m.Note))
			return
		}
		if c.own.Level.Settings[set].IsSet() {
			s.usageBack(w, r, repo, back, http.StatusConflict, usageState{Stale: true})
			return
		}
		d, ok := levels.Lookup(set)
		if !ok {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: the value to put back can't be read. Choose the number again.")
			return
		}
		p := reflect.New(d.Type())
		if err := json.Unmarshal([]byte(rs.JSON), p.Interface()); err != nil {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: the value to put back can't be read. Choose the number again.")
			return
		}
		ck, prob := s.checkLevelChange(ctx, c, d, store.Change{Setting: set, Op: store.SetValue, Value: p.Elem().Interface(), Version: c.own.Version(set)})
		if prob != nil {
			fail(prob.code, "Nothing was saved: "+prob.detail)
			return
		}
		lines = append(lines, ck.allLooser()...)
		steps = append(steps, step{d, ck})
	}
	if len(lines) > 0 && !confirmed {
		cf := &usageConfirm{Lines: lines, Restore: restores, Name: "your own value back", Keep: "Keep what is in force"}
		s.usageBack(w, r, repo, back, http.StatusOK, usageState{Confirm: cf})
		return
	}
	for _, st := range steps {
		if p, retry := s.commitLevelChange(ctx, r, c, st.d, st.ck); p != nil {
			if retry {
				w.Header().Set("Retry-After", "60")
			}
			if p.code == http.StatusConflict {
				s.usageBack(w, r, repo, back, http.StatusConflict, usageState{Stale: true})
				return
			}
			fail(p.code, "Nothing was saved: "+p.detail)
			return
		}
	}
	if len(steps) > 0 {
		s.Log.Info("settings saved", "repo", repo, "by", s.user(r), "setting", "usage")
		s.afterSettings(repo)
	}
	s.usageDone(w, r, repo, back, nil, nil)
}

// usageDone answers a save: the card with its Saved line (htmx), or the
// page with the changes in its address.
func (s *Server) usageDone(w http.ResponseWriter, r *http.Request, repo, back string, changes []usageChange, forgot []string, restore ...usageRestore) {
	if s.usageHX(w, r, repo, back, &usageState{Saved: true, Changes: changes, Forgot: forgot, Restore: restore}) {
		return
	}
	q := url.Values{"usage": {"saved"}}
	for _, c := range changes {
		q.Add("c", fmt.Sprintf("%s:%d:%d", c.Key, c.From, c.To))
	}
	if len(changes) > 0 {
		if st, ok := s.Settings.Get(repo); ok {
			q.Set("u", strconv.FormatInt(st.UpdatedAt.UnixMicro(), 10))
		}
	}
	http.Redirect(w, r, repoPath(repo)+"/"+back+"?"+q.Encode()+"#how-much", http.StatusSeeOther)
}

// usageForget removes st's own value of row key. Fewest and Most are one
// value at the levels (the agents range), so they go together.
func usageForget(st *settings.Settings, key string) {
	switch key {
	case settings.UsageFewest, settings.UsageMost:
		st.MinAgents, st.MaxAgents = 0, 0
	case settings.UsageReviewers:
		st.ReviewParallel = 0
	case settings.UsageStarts:
		st.DailyStarts = 0
	}
}

// usageOwn is the four own values of st, to tell whether a post changed any.
func usageOwn(st settings.Settings) [4]int {
	return [4]int{st.MinAgents, st.MaxAgents, st.ReviewParallel, st.DailyStarts}
}

// usageTouched are the rows a post sets: a size's (Most, Reviewers at once,
// Agent starts a day) or the numbers sent.
func usageTouched(isPreset bool, fields []usageField) []string {
	var out []string
	if isPreset {
		out = append(out, settings.UsageMost, settings.UsageReviewers, settings.UsageStarts)
	}
	for _, f := range fields {
		out = append(out, f.Key)
	}
	return out
}

// usageOrder puts Most before Fewest when a post sets both.
func usageOrder(key string) int {
	if key == settings.UsageMost {
		return 0
	}
	return 1
}

// usageChanges is each number that differs between was and now, in the
// rows' order.
func usageChanges(was, now map[string]int) []usageChange {
	var out []usageChange
	for _, row := range settings.UsageRows {
		if was[row.Key] != now[row.Key] {
			out = append(out, usageChange{Key: row.Key, Name: row.Name, From: was[row.Key], To: now[row.Key]})
		}
	}
	return out
}

// usageConfirmOf is the "Looser:" card for asking for preset, or for fields.
// the yes button sends the same values back; Keep N leaves what is in force.
func (s *Server) usageConfirmOf(r *http.Request, repo string, preset settings.UsagePreset, isPreset bool, fields []usageField, forgets []string, lines []string) *usageConfirm {
	cfg, rev, _, _ := s.usageNowFrom(r.Context(), repo)
	now := usageValues(cfg, rev)
	c := &usageConfirm{Lines: lines}
	if isPreset {
		c.Name = preset.Name
		c.Fields = []usageField{{settings.UsageMost, preset.MaxAgents}, {settings.UsageReviewers, preset.Reviewers}, {settings.UsageStarts, preset.DailyStarts}}
		c.Keep = "Keep what is set now"
		if key := settings.UsageOf(cfg, rev); key != settings.UsageCustom {
			if p, ok := settings.UsageByKey(key); ok {
				c.Keep = "Keep " + p.Name
			}
		}
		return c
	}
	c.Fields, c.Forget = fields, forgets
	var parts []string
	for _, k := range forgets {
		if row, ok := settings.UsageRowByKey(k); ok {
			parts = append(parts, row.Name+" from above")
			if c.Keep == "" {
				c.Keep = fmt.Sprintf("Keep %d", now[k])
			}
		}
	}
	for _, f := range fields {
		if row, ok := settings.UsageRowByKey(f.Key); ok {
			parts = append(parts, fmt.Sprintf("%s to %d", row.Name, f.Value))
			if c.Keep == "" {
				c.Keep = fmt.Sprintf("Keep %d", now[f.Key])
			}
		}
	}
	c.Name = strings.Join(parts, ", ")
	return c
}

// usageSavedHere says whether a "saved" notice read from the address is
// for a change really saved just now: the repository's saved settings were
// last changed by this person (with sign-in on; without it nobody has a
// name, so only the rest is checked) at the stamp, a few minutes ago at
// most, and each change ends at the number in force now. Nothing else shows
// an Undo.
func (s *Server) usageSavedHere(r *http.Request, repo string, state *usageState, now map[string]int) bool {
	if len(state.Changes) == 0 || state.Stamp == 0 {
		return false
	}
	st, ok := s.Settings.Get(repo)
	if !ok || st.UpdatedAt.UnixMicro() != state.Stamp {
		return false
	}
	if s.Auth != nil && (st.UpdatedBy == "" || st.UpdatedBy != s.user(r)) {
		return false
	}
	if age := s.Now().Sub(st.UpdatedAt); age < 0 || age > usageSavedFor {
		return false
	}
	for _, c := range state.Changes {
		if now[c.Key] != c.To {
			return false
		}
	}
	return true
}

// usageSavedFor is how long after a save its "Saved" line can show.
const usageSavedFor = 5 * time.Minute

// usageStateOf is state, or, after the redirect from a saved change
// (?usage=saved&c=most:10:8), the "saved" notice with each change. Only whole
// numbers of the four rows are read from the address.
func usageStateOf(r *http.Request, state *usageState) *usageState {
	if state != nil || r.URL.Query().Get("usage") != "saved" {
		return state
	}
	st := &usageState{Saved: true, Link: true}
	st.Stamp, _ = strconv.ParseInt(r.URL.Query().Get("u"), 10, 64)
	for _, c := range r.URL.Query()["c"] {
		parts := strings.Split(c, ":")
		if len(parts) != 3 || len(st.Changes) >= len(settings.UsageRows) {
			continue
		}
		row, ok := settings.UsageRowByKey(parts[0])
		from, err1 := strconv.Atoi(parts[1])
		to, err2 := strconv.Atoi(parts[2])
		if !ok || err1 != nil || err2 != nil {
			continue
		}
		st.Changes = append(st.Changes, usageChange{Key: row.Key, Name: row.Name, From: from, To: to})
	}
	return st
}

// usageTarget is where the usage choice's answers go: the "How much agents
// may do" block, swapped whole.
const usageTarget = "#how-much"

// SavedUI is the "Saved: X → Y · Undo" line after a save ("saved" in
// layout.html), nil when nothing was saved.
func (u usageView) SavedUI() *uiSaved {
	if u.Saved && len(u.Changes) == 0 && len(u.Forgot) > 0 && len(u.Restore) > 0 && u.CanEdit {
		fields := []uiField{{Name: "back", Value: u.Back}}
		for _, rs := range u.Restore {
			fields = append(fields, uiField{Name: "restore", Value: rs.Key}, uiField{Name: "own." + rs.Key, Value: rs.JSON})
		}
		return &uiSaved{What: "this repository's own value is gone. The value above applies.",
			Undo: &uiAction{Label: "Undo", Post: "/r/" + u.Repo + "/agents/usage", Fields: fields, Target: usageTarget}}
	}
	if !u.Saved || len(u.Changes) == 0 {
		return nil
	}
	var what []string
	fields := []uiField{{Name: "v", Value: u.Version}, {Name: "back", Value: u.Back}}
	for _, c := range u.Changes {
		what = append(what, fmt.Sprintf("%s %d → %d", c.Name, c.From, c.To))
		fields = append(fields, uiField{Name: c.Key, Value: strconv.Itoa(c.From)})
	}
	sv := &uiSaved{What: strings.Join(what, "; ")}
	if u.CanEdit {
		sv.Undo = &uiAction{Label: "Undo", Post: "/r/" + u.Repo + "/agents/usage", Fields: fields, Target: usageTarget}
	}
	return sv
}

// LooserUI is the "Looser:" question before a change that lets agents do
// more ("looser" in layout.html), nil when nothing is asked.
func (u usageView) LooserUI() *uiLooser {
	c := u.Confirm
	if c == nil {
		return nil
	}
	fields := []uiField{{Name: "v", Value: u.Version}, {Name: "back", Value: u.Back}, {Name: "confirm", Value: "1"}}
	for _, f := range c.Fields {
		fields = append(fields, uiField{Name: f.Key, Value: strconv.Itoa(f.Value)})
	}
	for _, k := range c.Forget {
		fields = append(fields, uiField{Name: "forget", Value: k})
	}
	for _, rs := range c.Restore {
		fields = append(fields, uiField{Name: "restore", Value: rs.Key}, uiField{Name: "own." + rs.Key, Value: rs.JSON})
	}
	var names []string
	for _, f := range c.Fields {
		names = append(names, usageSettings[f.Key])
	}
	return (&uiLooser{ID: "usage-looser", Lines: c.Lines,
		Use:  &uiAction{Post: "/r/" + u.Repo + "/agents/usage", Fields: fields, Primary: true, Target: usageTarget},
		Keep: &uiAction{Label: c.Keep, Href: "/r/" + u.Repo + "/" + u.Back + "#how-much"}}).In(looser.Of(names...))
}

// usageSettings is the setting each number of the usage choice is.
var usageSettings = map[string]string{settings.UsageFewest: string(levels.Agents), settings.UsageMost: string(levels.Agents),
	settings.UsageReviewers: string(levels.ReviewParallel), settings.UsageStarts: string(levels.StartBudget)}

// NoticeUI is what the usage choice says when it saved nothing: a
// changed-while-looking warning or the problem ("notice" in layout.html);
// nil when there is none.
func (u usageView) NoticeUI() *uiNotice {
	switch {
	case u.Saved && len(u.Changes) == 0 && len(u.Forgot) == 0:
		return &uiNotice{Text: "Nothing changed: it was already set that way."}
	case u.Saved && len(u.Changes) == 0 && len(u.Forgot) > 0 && u.SavedUI() == nil:
		return &uiNotice{Tone: toneOK, Text: "Saved: this repository's own value is gone. The value above applies."}
	case u.Stale:
		return &uiNotice{Tone: toneWarn, Text: "Nothing was saved: this changed while you were looking. The page now shows what is in force; choose again."}
	case u.Problem != "":
		return &uiNotice{Tone: toneBad, Text: u.Problem}
	}
	return nil
}

// teamCalmLanes is how many agents at once the lane picture draws as calm.
const teamCalmLanes = 3

// mostRow is the usage card's Most agents at once row, false when it has
// none.
func (u usageView) mostRow() (usageRow, bool) {
	for _, r := range u.Rows {
		if r.Key == settings.UsageMost {
			return r, true
		}
	}
	return usageRow{}, false
}

// Most is the most agents at once in force.
func (u usageView) Most() int {
	r, _ := u.mostRow()
	return r.Value
}

// MostRowUI is How many agents at once's control: the Most row, with its
// stepper (it saves at once, and lowering it lowers Fewest with it), where
// its value comes from and its own buttons; its value as text when the
// person can't change it (not an admin, or locked from above).
func (u usageView) MostRowUI() []uiRow {
	return slices.DeleteFunc(u.RowsUI(), func(r uiRow) bool { return r.ID != "usage-row-"+settings.UsageMost })
}

// Lanes is the lane picture beside the number.
func (u usageView) Lanes() ui.Lanes { return ui.Lanes{N: u.Most(), Calm: teamCalmLanes} }

// LanesHint is the plain line beside the lane picture.
func (u usageView) LanesHint() string {
	switch n := u.Most(); {
	case n <= 1:
		return "One at a time: slow, but never in each other's way."
	case n <= teamCalmLanes:
		return "Good for a small repository."
	case n <= 5:
		return "Some may wait on shared folders."
	default:
		return "Many will wait on each other's folders. Work split into separate folders gains the most."
	}
}

// OtherRowsUI are the usage rows but Most (which How many shows above
// them): fewest agents, reviewers and starts a day.
func (u usageView) OtherRowsUI() []uiRow {
	return slices.DeleteFunc(u.RowsUI(), func(r uiRow) bool { return r.ID == "usage-row-"+settings.UsageMost })
}

// teamRanges are the normal view's ranges (#23): most agents 1–50,
// reviewers 1–5, agent starts a day 1–1,000, and fewest never past most.
// A value already set above a range keeps it in reach. Server admins (wide)
// keep the full ranges. Only the controls change: what a save accepts is as
// before.
var teamRanges = map[string]int{settings.UsageMost: 50, settings.UsageFewest: 50, settings.UsageReviewers: 5, settings.UsageStarts: 1000}

// narrowRanges applies teamRanges to v's rows, unless wide.
func narrowRanges(v *usageView, wide bool) {
	most, _ := v.mostRow()
	for i := range v.Rows {
		r := &v.Rows[i]
		if top, ok := teamRanges[r.Key]; ok && !wide && r.Max > top {
			r.Max = max(top, r.Value)
		}
		if r.Key == settings.UsageFewest && most.Value > 0 {
			r.Max = min(r.Max, max(most.Value, r.Value))
		}
	}
}

// WorkHours is "When do they work?" as hours bars on the clock of the person
// who looks: green where agents may start new tasks (outside the quiet
// hours). nil while the hours can't be read or aren't kept on this server.
func (u usageView) WorkHours() []ui.RangeBar {
	l := u.LimitsForm
	if l == nil || l.Hours == nil || l.Hours.Note != "" || quiethours.ZoneProblem(l.Hours.Hours) {
		return nil
	}
	var bars []ui.RangeBar
	for _, b := range l.Clock.Work(l.Hours.Hours) {
		bars = append(bars, ui.RangeBar{Label: b.Label, From: b.From, To: b.To, Max: 24, Text: b.Text})
	}
	return bars
}

// WorkHoursNote says why there are no hours bars: the quiet hours' own
// note (not kept on this server, or can't be read just now).
func (u usageView) WorkHoursNote() string {
	if u.LimitsForm == nil || u.LimitsForm.Hours == nil {
		return ""
	}
	if quiethours.ZoneProblem(u.LimitsForm.Hours.Hours) {
		return quiethours.Unreadable // fail closed: no new starts until a zone is picked
	}
	return u.LimitsForm.Hours.Note
}

// HoursSays is the hours as they are kept, with the time zone they were
// picked on ("22:00 to 06:00 every day, Toronto time"); "" while there are
// none set here or they were saved before zones (those are said by the
// bars alone).
func (u usageView) HoursSays() string {
	l := u.LimitsForm
	if l == nil || l.Hours == nil || l.Hours.Note != "" || quiethours.ZoneProblem(l.Hours.Hours) || quiethours.ZoneWords(l.Hours.Hours) == "" {
		return ""
	}
	return l.Hours.Text
}

// TeamBudgetBar is "How much may agents use?" as a budget bar: this
// repository's budget, how much of it is used. nil when there is none or
// the person may not see its amounts.
func (d pageData) TeamBudgetBar() *ui.RangeBar {
	b := d.Budget()
	if b == nil || b.Hidden || b.Err != "" || b.None {
		return nil
	}
	for _, l := range b.Lines {
		if l.Mine && l.Shown && l.Amount > 0 {
			return &ui.RangeBar{Label: "Used", To: float64(max(l.Used, 0)), Max: float64(l.Amount), Text: l.Text}
		}
	}
	return nil
}
