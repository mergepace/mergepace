package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// ---- The usage budget form (#3139) ----------------------------------------
//
// docs/design/ui/README.md, "Layout (amendment, 2026-11-20)" (Launch ›
// Agents › How much agents may do, "Saving"). One small form edits this
// repository's first budget: an amount, each day or each week, and what
// happens when it's reached (hold new starts, or only tell me). Any other budget in force is listed, read-only, under
// More budgets. The form saves usage_budgets at the repository's level
// through the code the settings API uses (checkLevelChange, then
// commitLevelChange), so the page and PUT /api/v1/levels/settings/
// usage_budgets can't drift: the admin asked fresh, locks from above, the
// version read, and the "Looser:" lines are the API's.

// budgetPost is POST /r/{owner}/{name}/agents/budget.
const budgetPost = "agents/budget"

// The form's actions (field act).
const (
	budgetActSave   = "save"
	budgetActRemove = "remove"
	budgetActPick   = "pick"
)

// Texts of the form.
const (
	budgetOwnText    = "This budget has settings the form doesn't show (a rolling window or a tier), so it can't be changed here. Change it with the settings API: see Change budgets."
	budgetNoLevels   = "Usage budgets need settings saved at levels, which this server doesn't have on yet. Whoever runs it sets that up."
	budgetStaleText  = "Nothing was saved: the budget changed while you were looking. The form now shows what is in force; choose again."
	budgetOnlyAdmins = "Only the repository's admins can change the usage budget."
)

// budgetSpec is what the form sets: an amount over each day or each week,
// or none.
type budgetSpec struct {
	None   bool
	Amount int64
	Week   bool
	// Notify: when it's reached, only tell people (settings.ReachedNotify)
	// instead of holding new starts.
	Notify bool
}

// text is the spec in plain words: "2M tokens a week", "none".
func (b budgetSpec) text() string {
	if b.None {
		return "none"
	}
	each := "day"
	if b.Week {
		each = "week"
	}
	t := usage.Short(b.Amount) + " tokens a " + each
	if b.Notify {
		t += ", only tell me"
	}
	return t
}

// budgetStartPick is one starting point: "Like last week (about 2M)".
type budgetStartPick struct {
	Key, Name string
	Amount    int64
	// Text is the amount as the button shows it ("2M").
	Text string
}

// budgetAsk is the "Looser:" card of a budget change: the yes button saves the
// same change; Keep N leaves it as it is.
type budgetAsk struct {
	Lines []string
	Spec  budgetSpec
	// Remove: the change removes the budget.
	Remove bool
	// Key is what the yes button sends back to confirm exactly these lines.
	Key  string
	Keep string
}

// budgetResult is what a post of the form leaves for the card it shows.
type budgetResult struct {
	Saved    bool
	From, To string
	// Undo puts back what was there (through the same path).
	Undo    budgetSpec
	Version int64
	Ask     *budgetAsk
	Problem string
	Stale   bool
	// Prefill is a pick: the amount and window to show, nothing saved.
	Prefill *budgetSpec
	// Unchanged: it was already set that way.
	Unchanged bool
	// Typed is the amount that was typed and not understood, kept in the
	// box beside the problem so it can be fixed, not typed again.
	Typed string
}

// usageBudgetView is the Usage budget part of the How much card.
type usageBudgetView struct {
	Repo string
	// Summary is the always-visible line: "Usage budget: none" or "Usage
	// budget: 2M tokens a week · hold new starts".
	Summary string
	CanEdit bool
	// Locked is "Locked by organization acme" (and who can unlock it): no
	// form. Note is another reason there is no form.
	Locked, Note string
	// Marker is where the budget set here or the lock comes from
	// (repoMarker).
	Marker  levelMarker
	Version int64
	Has     bool
	Amount  string
	Week    bool
	// Picks are the starting points, with the coverage they come from;
	// none while there is under a week of numbers.
	Picks []budgetStartPick
	Cover string
	// Used is what the last 7 days came to ("1.3M"); "" when not known.
	Used string
	// UsedNote says it in words, with how text is counted ("" when Used is).
	UsedNote string
	Open     bool
	// Res is what a post just left: the Saved line, a question, a problem.
	Res *budgetResult
	// Notify: the choice shows "Only tell me" (the budget's own, or a
	// pick's prefill).
	Notify bool
}

// simpleBudget is a budget the form can show and change: a fixed daily or
// weekly window for all work.
func simpleBudget(b settings.Budget) bool {
	return b.Window == settings.WindowFixed && b.Tier == "" && (b.Every == settings.EveryDay || b.Every == settings.EveryWeek)
}

// formBudgetIndex is the index, among budgets in force, of the one the
// form edits: this repository's first, when the form can show it; -1 else.
func formBudgetIndex(refs []levels.LevelBudget) int {
	for i, lb := range refs {
		if lb.Level.Kind == levels.Repo {
			if simpleBudget(lb.Budget) {
				return i
			}
			return -1
		}
	}
	return -1
}

// ownBudgets are the budgets the repository's own level sets.
func ownBudgets(c *levelCall) settings.Budgets {
	bs, _ := c.own.Level.Settings[levels.UsageBudgets].Value.(settings.Budgets)
	return bs
}

func specOf(b settings.Budget) budgetSpec {
	return budgetSpec{Amount: b.Amount, Week: b.Every == settings.EveryWeek, Notify: b.Notifies()}
}

// budgetFrom is the budget the form sets: prev's other fields (the reset
// time, the reserve, spreading) are kept when prev is one the form shows.
func budgetFrom(prev *settings.Budget, spec budgetSpec) settings.Budget {
	b := settings.Budget{Window: settings.WindowFixed, At: "00:00"}
	if prev != nil && simpleBudget(*prev) {
		b = *prev
	}
	b.Amount = spec.Amount
	b.Reached = ""
	if spec.Notify {
		b.Reached = settings.ReachedNotify
	}
	if spec.Week {
		b.Every = settings.EveryWeek
		if b.Day == "" {
			b.Day = settings.Weekdays[0]
		}
	} else {
		b.Every, b.Day = settings.EveryDay, ""
	}
	return b
}

// parseBudgetAmount reads "2M", "1.5m", "500k", "2,000,000" or "2M tokens".
func parseBudgetAmount(raw string) (int64, bool) {
	t := strings.ToLower(strings.TrimSpace(raw))
	t = strings.TrimSuffix(t, "tokens")
	t = strings.NewReplacer(",", "", " ", "", "_", "").Replace(t)
	mult := 1.0
	switch {
	case strings.HasSuffix(t, "k"):
		mult, t = 1e3, strings.TrimSuffix(t, "k")
	case strings.HasSuffix(t, "m"):
		mult, t = 1e6, strings.TrimSuffix(t, "m")
	case strings.HasSuffix(t, "b"):
		mult, t = 1e9, strings.TrimSuffix(t, "b")
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 || f*mult > settings.MaxBudgetAmount {
		return 0, false
	}
	return int64(math.Round(f * mult)), true
}

// roundBudget rounds n to two significant figures, never under the least a
// budget may be.
func roundBudget(n float64) int64 {
	if n < settings.MinBudgetAmount {
		return settings.MinBudgetAmount
	}
	p := math.Pow(10, math.Floor(math.Log10(n))-1)
	return int64(math.Round(n/p) * p)
}

// budgetPicks are the starting points worked out from the last 7 days'
// reported usage, with the coverage: none when usage can't be read, or
// there is under a week of numbers (the first days of the 7 have no row).
//
// used is what the last 7 days came to ("1.3M"), even when there is under a
// week of numbers; "" when usage isn't known.
func (s *Server) budgetPicks(ctx context.Context, repo string) (picks []budgetStartPick, cover, used string) {
	rd := s.orgUsageReader()
	if rd == nil {
		return nil, "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, orgUsageWithin)
	defer cancel()
	from, to := usage.CoverageRange(s.Now())
	days, err := rd.UsageDays(ctx, []string{repo}, from, to)
	if err != nil {
		s.Log.Warn("agents: reading last week's usage for the budget picks", "repo", repo, "err", err)
		return nil, "", ""
	}
	var (
		total    float64
		cov      usage.Coverage
		earliest time.Time
	)
	for _, d := range days {
		if !strings.EqualFold(d.Repo, repo) || d.Usage == nil {
			continue
		}
		total += *d.Usage
		cov.Add(d.RunsReported, d.RunsNotKnown)
		if day := d.Day.UTC().Truncate(24 * time.Hour); earliest.IsZero() || day.Before(earliest) {
			earliest = day
		}
	}
	if total <= 0 {
		return nil, "", ""
	}
	used = usage.Short(int64(math.Round(total)))
	// A week of numbers: a day with usage in the first two days of the 7.
	if earliest.IsZero() || earliest.After(from.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)) {
		return nil, "", used
	}
	pick := func(key, name string, n float64) budgetStartPick {
		a := roundBudget(n)
		return budgetStartPick{Key: key, Name: name, Amount: a, Text: usage.Short(a)}
	}
	return []budgetStartPick{pick("like", "Like last week", total), pick("more", "A bit more", total*1.25), pick("half", "Half", total/2)},
		cov.From() + ", last 7 days", used
}

// budgetViewFor is the Usage budget part for the person on r, with res (what
// a post left) when there is one; nil when this server keeps no levels
// (the Budget block says why).
func (s *Server) budgetViewFor(r *http.Request, repo string, res *budgetResult) *usageBudgetView {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v := &usageBudgetView{Repo: repo, Res: res}
	if v.Res == nil {
		v.Res = &budgetResult{}
	}
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		v.Summary, v.Note = "Usage budget: not available", budgetNoLevels
		return v
	}
	// Its amounts are for whoever may see the usage ("Who sees usage", as
	// the Budget block): others see the heading only, with the Budget
	// block's sentence. Changing it stays for admins (CanEdit, and the
	// post checks again).
	if may, _, _ := s.pageAccess(ctx, r, repo, false); !s.teamUsageShown(r, repo, may) {
		v.Summary = "Usage budget"
		return v
	}
	v.Version = c.own.Version(levels.UsageBudgets)
	own := ownBudgets(c)
	eff, err := s.resolveCall(c)
	if err != nil {
		v.Summary, v.Note = "Usage budget: not available", budgetUnreadText
		return v
	}
	res2 := eff.Get(levels.UsageBudgets)
	v.CanEdit = s.canEdit(ctx, r, repo) && s.settingsReady()
	switch {
	case len(own) == 0:
		v.Summary = "Usage budget: none"
		if n := len(eff.Budgets()); n > 0 {
			v.Summary += " for this repository · " + plural(n, "more budget applies", "more budgets apply")
		}
	case !simpleBudget(own[0]):
		v.Summary, v.Note = "Usage budget: set with the settings API", budgetOwnText
	default:
		v.Has = true
		spec := specOf(own[0])
		v.Summary = "Usage budget: " + spec.text()
		if !spec.Notify {
			v.Summary += " · hold new starts"
		}
		v.Amount, v.Week, v.Notify = strconv.FormatInt(spec.Amount, 10), spec.Week, spec.Notify
	}
	if l := res2.LockedBy; l != nil && levelRank(l.Kind) < levelRank(levels.Repo) {
		v.Marker = repoMarker(repo, res2.From, l)
		v.Locked = v.Marker.From + ". " + v.Marker.Note
	} else if v.Has {
		v.Marker = repoMarker(repo, levels.Ref{Kind: levels.Repo}, nil)
	}
	if p := v.Res.Prefill; p != nil {
		v.Amount, v.Week, v.Notify = strconv.FormatInt(p.Amount, 10), p.Week, p.Notify
	}
	if v.Res.Typed != "" {
		v.Amount = v.Res.Typed
	}
	if !v.Has && v.CanEdit && v.Locked == "" && v.Note == "" {
		v.Summary += ". Set one"
	}
	if v.Amount == "" {
		v.Week = true // a budget each week is what most people set
	}
	if v.CanEdit && v.Locked == "" && v.Note == "" {
		v.Picks, v.Cover, v.Used = s.budgetPicks(ctx, repo)
		v.UsedNote = agentspage.BudgetNote(v.Used)
	}
	res = v.Res
	v.Open = res.Saved || res.Ask != nil || res.Problem != "" || res.Stale || res.Prefill != nil
	return v
}

// agentBudgetRoutes adds the budget form's post.
func (s *Server) agentBudgetRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/"+budgetPost, s.settingsUI(s.saveBudget))
}

// budgetBack shows the card with res: an htmx press gets the card alone
// (200 whatever happened, the problem said inside it); else the page.
func (s *Server) budgetBack(w http.ResponseWriter, r *http.Request, repo string, code int, res budgetResult) {
	if s.usageHX(w, r, repo, usageBackAgents, &usageState{Budget: &res}) {
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderAgents(w, r, repo, &usageState{Budget: &res})
}

// saveBudget is POST /r/{owner}/{name}/agents/budget: Save, Remove, a pick
// (nothing saved), the yes button after a "Looser:" question (confirm), and Undo.
// The admin check is made again here, whatever the page showed.
func (s *Server) saveBudget(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Set the usage budget on Agents.", http.StatusForbidden)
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
	fail := func(code int, problem string) { s.budgetBack(w, r, repo, code, budgetResult{Problem: problem}) }
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		fail(http.StatusServiceUnavailable, budgetNoLevels)
		return
	}
	if ed := s.mayEditLevel(ctx, r, c.target); !ed.OK {
		switch {
		case ed.Failed:
			w.Header().Set("Retry-After", "60")
			fail(http.StatusServiceUnavailable, ed.Why)
		default:
			fail(http.StatusForbidden, budgetOnlyAdmins+" "+ed.Why)
		}
		return
	}
	d, _ := levels.Lookup(levels.UsageBudgets)
	own := ownBudgets(c)
	act := r.PostFormValue("act")
	if r.PostFormValue("pick") != "" {
		act = budgetActPick
	}
	spec := budgetSpec{Week: r.PostFormValue("each") != "day", Notify: r.PostFormValue("reached") == settings.ReachedNotify}
	// A pick fills the form in and saves nothing.
	if act == budgetActPick {
		picks, _, _ := s.budgetPicks(ctx, repo)
		for _, p := range picks {
			if p.Key == r.PostFormValue("pick") {
				spec.Amount, spec.Week = p.Amount, true
				spec.Notify = r.PostFormValue("reached") == settings.ReachedNotify
				s.budgetBack(w, r, repo, http.StatusOK, budgetResult{Prefill: &spec})
				return
			}
		}
		fail(http.StatusUnprocessableEntity, "Nothing was picked: there are no numbers from last week to start from yet. Type your own number.")
		return
	}
	var prev *settings.Budget
	if len(own) > 0 {
		if !simpleBudget(own[0]) {
			fail(http.StatusUnprocessableEntity, budgetOwnText)
			return
		}
		prev = &own[0]
	}
	remove := act == budgetActRemove
	var change store.Change
	was := budgetSpec{None: true}
	if prev != nil {
		was = specOf(*prev)
	}
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	switch {
	case act != budgetActSave && act != budgetActRemove:
		fail(http.StatusUnprocessableEntity, "Nothing was saved: choose Save or Remove.")
		return
	case err != nil:
		fail(http.StatusUnprocessableEntity, budgetStaleText)
		return
	case version != c.own.Version(levels.UsageBudgets):
		s.budgetBack(w, r, repo, http.StatusConflict, budgetResult{Stale: true})
		return
	}
	if remove {
		if prev == nil {
			fail(http.StatusUnprocessableEntity, "Nothing was removed: this repository has no usage budget.")
			return
		}
		spec = budgetSpec{None: true}
		if rest := own[1:]; len(rest) > 0 {
			change = store.Change{Setting: d.Setting, Op: store.SetValue, Value: slices.Clone(rest), Version: version}
		} else {
			change = store.Change{Setting: d.Setting, Op: store.UseParent, Version: version}
		}
	} else {
		amount, ok := parseBudgetAmount(r.PostFormValue("amount"))
		if !ok {
			s.budgetBack(w, r, repo, http.StatusUnprocessableEntity, budgetResult{Typed: strings.TrimSpace(r.PostFormValue("amount")), Problem: fmt.Sprintf("Nothing was saved: type the usage budget as a number of tokens from %s to %s, for example 2M or 500k.",
				usage.Short(settings.MinBudgetAmount), usage.Short(settings.MaxBudgetAmount))})
			return
		}
		spec.Amount = amount
		next := settings.Budgets{budgetFrom(prev, spec)}
		if len(own) > 1 {
			next = append(next, own[1:]...)
		}
		change = store.Change{Setting: d.Setting, Op: store.SetValue, Value: next, Version: version}
	}
	if !remove && !was.None && was == spec {
		s.budgetBack(w, r, repo, http.StatusOK, budgetResult{Saved: true, From: was.text(), To: spec.text(), Version: version, Undo: was, Unchanged: true})
		return
	}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p != nil {
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	// Anything that gets looser is asked about first; the yes button sends back
	// a key of the lines it was shown, so a change made above since the
	// question asks again rather than saving what wasn't shown.
	lines := ck.allLooser()
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		keep := "Keep " + was.text()
		s.budgetBack(w, r, repo, http.StatusOK, budgetResult{Ask: &budgetAsk{Lines: lines, Spec: spec, Remove: remove, Key: key, Keep: keep}})
		return
	}
	if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		if p.detail == (&store.ConflictError{}).Error() {
			s.budgetBack(w, r, repo, http.StatusConflict, budgetResult{Stale: true})
			return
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
	newVersion := version
	if again := s.undoCall(ctx, r, repo); again != nil {
		newVersion = again.own.Version(levels.UsageBudgets)
	}
	s.budgetBack(w, r, repo, http.StatusOK, budgetResult{Saved: true, From: was.text(), To: spec.text(), Undo: was, Version: newVersion})
}
