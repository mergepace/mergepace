package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// heldNow lists repo's tasks held for a person, as the Overview's "Waiting
// for you" does, from the queue Mergepace already holds: nothing is read
// from the code host when known (the ready-task list is cached) is false,
// and the queue then reuses cached reads only.
func (s *Server) heldNow(ctx context.Context, repo string, known bool) []heldRow {
	if s.Router == nil || !known {
		return nil
	}
	q, err := s.Router.Queue(ctx, repo)
	if err != nil {
		return nil
	}
	// Those given back twice stay in: they get their own wording (heldWaits).
	return heldRowsWith(linksOf(s), repo, q.Tasks, nil)
}

// heldWaits is the end of a held task's line: what the person does next.
func heldWaits(h heldRow) string {
	if h.Fix {
		return "has a file list Mergepace can't read. Correct its “Paths:” line"
	}
	if h.GivenBack {
		return "was tried twice and no pull request came of it. Hand it out again on Today, or close it"
	}
	return "waits for you to allow it"
}

// Budgets on All repositories (usage design, "Screens", U16; #2830): the
// "Usage, last 7 days" total's note gains the tightest budget's state and
// forecast ("Tightest budget: organization mergepace, 82% of this week’s ·
// runs out Sun Nov 22, 18:00 UTC at this pace"), and a status banner shows while
// the dispatcher holds starts in a repository shown with the usage-budget
// code (budget_held). Only the repositories whose usage the person may see
// count, and a shared budget's amounts only for those who may see them
// ("Who sees usage"). Read fresh for each page view (OrgBudgetReader),
// never kept for a decision.

const (
	// orgBudgetRepos is the most repositories with a budget whose budgets
	// one page view reads; a budget shared by several is read once.
	orgBudgetRepos = 50
	// orgBudgetLevelReads is the most repositories whose settings one page
	// view reads to find their budgets.
	orgBudgetLevelReads = 200
	// orgBudgetWithin bounds the page's budget reads.
	orgBudgetWithin = 3 * time.Second
	// orgBudgetUnreadText follows the note when a budget couldn't be read.
	orgBudgetUnreadText = "Budgets couldn't be read just now. Reload in a minute."
)

// orgBudget is one budget read for the page.
type orgBudget struct {
	repo    string // the repository it was read for
	lb      levels.LevelBudget
	f       store.BudgetForecast
	visible bool // the person may see its amounts
}

// used is the budget's percentage counted.
func (b orgBudget) used() int64 {
	st := b.f.State
	if st.Amount <= 0 {
		return 0
	}
	return min(max(0, st.Counted), st.Amount*10) * 100 / st.Amount
}

// full says the budget has no room left for new work.
func (b orgBudget) full() bool {
	return b.f.State.Counted >= b.f.State.Amount-b.f.State.Reserve
}

// orgBudgetKey names a budget across repositories: its level and its
// settings (a level may set several).
func orgBudgetKey(lb levels.LevelBudget) string {
	return string(lb.Level.Kind) + "|" + strings.ToLower(lb.Level.ID) + "|" + fmt.Sprintf("%+v", lb.Budget)
}

// withBudgets fills d's tightest budget and the banner for the
// repositories shown, with rd and who sees each budget's amounts (sees).
// Without a reader or a usage total it shows neither.
func (s *Server) withBudgets(ctx context.Context, d *orgData, shown []string, rd OrgBudgetReader, sees func(repo string, ref levels.Ref) bool) {
	if d.Usage == nil || len(shown) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, orgBudgetWithin)
	defer cancel()
	now := s.Now()
	var (
		all    []orgBudget
		byRepo = map[string][]int{} // lower-case repository: its budgets in all
		read   = map[string]int{}   // orgBudgetKey: its index in all
		unread bool
		n      int
	)
	for i, repo := range shown {
		if rd == nil || n >= orgBudgetRepos || i >= orgBudgetLevelReads {
			break
		}
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil {
			unread = true
			continue
		}
		if lv == nil || len(lv.eff.Budgets()) == 0 {
			continue
		}
		n++
		refs := lv.eff.Budgets()
		chain, err := s.DispatchUsageChain(ctx, repo)
		if err != nil || chain.Off || len(chain.Budgets) != len(refs) {
			s.Log.Warn("all repositories: couldn't read the usage budgets", "repo", repo, "err", err)
			unread = true
			continue
		}
		k := strings.ToLower(repo)
		var want []store.ReserveBudget
		var wantRefs []levels.LevelBudget
		for i, lb := range refs {
			if j, ok := read[orgBudgetKey(lb)]; ok {
				byRepo[k] = append(byRepo[k], j)
				continue
			}
			want, wantRefs = append(want, chain.Budgets[i]), append(wantRefs, lb)
		}
		if len(want) == 0 {
			continue
		}
		got, err := rd.BudgetForecasts(ctx, store.ReserveChain{Repo: repo, Budgets: want, Now: now})
		if err != nil || len(got) != len(want) {
			s.Log.Warn("all repositories: couldn't read the usage budgets' state", "repo", repo, "err", err)
			unread = true
			continue
		}
		for i, f := range got {
			lb := wantRefs[i]
			all = append(all, orgBudget{repo: repo, lb: lb, f: f, visible: lb.Level.Kind == levels.Repo || sees(repo, lb.Level)})
			read[orgBudgetKey(lb)] = len(all) - 1
			byRepo[k] = append(byRepo[k], len(all)-1)
		}
	}
	held := s.budgetHolds(shown)
	if len(held) > 0 {
		d.BudgetHeld = orgHeldBanner(held, shown, all, byRepo, now)
		d.Usage.Note = withSentence(d.Usage.Note, orgHeldNote(held, all, byRepo, now))
		return
	}
	switch {
	case unread:
		d.Usage.Note = withSentence(d.Usage.Note, orgBudgetUnreadText)
	case len(all) > 0:
		d.Usage.Note = withSentence(d.Usage.Note, orgTightestNote(all, now))
	}
}

// withSentence is note followed by sentence ("" leaves note as it is).
func withSentence(note, sentence string) string {
	switch {
	case sentence == "":
		return note
	case note == "":
		return sentence
	}
	return strings.TrimSuffix(note, ".") + ". " + sentence
}

// orgHold is a repository whose starts the dispatcher holds by a usage
// budget: until when (zero: not known) and how many tasks wait.
type orgHold struct {
	repo  string
	until time.Time
	tasks int
}

// budgetHolds are the repositories shown whose starts are held by a usage
// budget, from the dispatcher's last holds (start_held with the
// usage-budget code), in shown's order.
func (s *Server) budgetHolds(shown []string) []orgHold {
	if s.Launch.Held == nil {
		return nil
	}
	var out []orgHold
	for _, repo := range shown {
		h := orgHold{repo: repo}
		waiting := map[string]bool{}
		found := false
		for _, r := range s.Launch.Held(repo) {
			if r.Code != dispatch.HoldUsageBudget {
				continue
			}
			found = true
			h.until = laterOf(h.until, r.Resets)
			switch {
			case r.Task != "":
				waiting["t:"+strings.ToLower(r.Task)] = true
			case r.PR > 0:
				waiting["p:"+strconv.Itoa(r.PR)] = true
			}
		}
		if found {
			h.tasks = len(waiting)
			out = append(out, h)
		}
	}
	return out
}

// heldBudget is the budget holding h's repository: the one with no room
// left for new work that frees up last, else its tightest; false when none
// of its budgets was read.
func heldBudget(h orgHold, all []orgBudget, byRepo map[string][]int) (orgBudget, bool) {
	list := byRepo[strings.ToLower(h.repo)]
	if len(list) == 0 {
		return orgBudget{}, false
	}
	best := -1
	for _, i := range list {
		if all[i].full() && (best < 0 || all[i].f.State.FreesAt.After(all[best].f.State.FreesAt)) {
			best = i
		}
	}
	if best < 0 {
		best = list[0]
		for _, i := range list {
			st, bs := all[i].f.State, all[best].f.State
			if st.Amount-st.Reserve-st.Counted < bs.Amount-bs.Reserve-bs.Counted {
				best = i
			}
		}
	}
	return all[best], true
}

// heldUntil is when starts held by b in h may start again: the later of
// the dispatcher's and the budget's own (zero: not known).
func heldUntil(h orgHold, b orgBudget, found bool) time.Time {
	if found && b.full() {
		return laterOf(h.until, b.f.State.FreesAt)
	}
	return h.until
}

// orgHeldBanner is the budget_held banner, for the first repository held.
func orgHeldBanner(held []orgHold, shown []string, all []orgBudget, byRepo map[string][]int, now time.Time) *orgBudgetHeld {
	h := held[0]
	b, found := heldBudget(h, all, byRepo)
	until := heldUntil(h, b, found)
	out := &orgBudgetHeld{Title: "Starts are on hold: a usage budget is used up", Href: repoPath(h.repo) + "/agents?open=budget"}
	var parts []string
	again := "Mergepace starts work again once the budget has room; runs already going finish the task they hold."
	if !until.IsZero() {
		again = "Mergepace starts work again about " + clockText(until, now) + "; runs already going finish the task they hold."
	}
	switch {
	case found && b.visible:
		out.Title = "Starts are on hold: the " + windowAdjective(b.lb.Budget) + " budget" + tierPart(b.f.State.Tier, " for ") +
			" for " + orgBudgetPlace(b.lb.Level) + " is used up"
		amounts := "About " + usage.Short(max(0, b.f.State.Counted)) + " of " + usage.Short(b.f.State.Amount) + " tokens"
		if b.f.SetAside > 0 && b.f.Runs > 0 {
			amounts += ", including about " + usage.Short(b.f.SetAside) + " set aside for " + plural(b.f.Runs, "run", "runs") + " still going"
		}
		parts = append(parts, amounts+".", again)
	case found:
		// Shared, and not the person's to see: no numbers.
		s := "Held by a shared budget of " + orgBudgetPlace(b.lb.Level)
		if !until.IsZero() {
			s += "; starts again about " + clockText(until, now)
		}
		parts = append(parts, s+".", "Runs already going finish the task they hold.")
	default:
		parts = append(parts, again)
	}
	tasks := 0
	for _, x := range held {
		tasks += x.tasks
	}
	switch {
	case tasks == 1 && len(held) == 1:
		parts = append(parts, "1 task is waiting in "+h.repo+".")
	case tasks > 0 && len(held) == 1:
		parts = append(parts, strconv.Itoa(tasks)+" tasks are waiting in "+h.repo+".")
	case tasks > 0:
		parts = append(parts, plural(tasks, "task", "tasks")+" are waiting in "+plural(len(held), "repository", "repositories")+".")
	}
	if found && b.lb.Level.Kind == levels.Org {
		for _, repo := range shown {
			if owner, _, _ := strings.Cut(repo, "/"); !strings.EqualFold(owner, b.lb.Level.Name) {
				parts = append(parts, "Repositories of other owners aren't affected.")
				break
			}
		}
	}
	out.Text = strings.Join(parts, " ")
	return out
}

// orgHeldNote is the total's sentence while starts are held: "Organization
// mergepace: 5-hour budget used up until about 14:20 UTC".
func orgHeldNote(held []orgHold, all []orgBudget, byRepo map[string][]int, now time.Time) string {
	h := held[0]
	b, found := heldBudget(h, all, byRepo)
	if !found {
		return ""
	}
	until := heldUntil(h, b, found)
	var s string
	if b.visible {
		s = upperFirst(orgBudgetPlace(b.lb.Level)) + ": " + windowAdjective(b.lb.Budget) + " budget" + tierPart(b.f.State.Tier, " for ") + " used up"
	} else {
		s = "Held by a shared budget of " + orgBudgetPlace(b.lb.Level)
	}
	if !until.IsZero() {
		s += " until about " + clockText(until, now)
	}
	return s
}

// orgTightestNote is "Tightest budget: organization mergepace, 82% of this
// week’s · runs out Sun Nov 22, 18:00 UTC at this pace", for the budget the person
// may see with the most of it used; "" when they may see none.
func orgTightestNote(all []orgBudget, now time.Time) string {
	best := -1
	for i, b := range all {
		if !b.visible {
			continue
		}
		if best < 0 || b.used() > all[best].used() ||
			b.used() == all[best].used() && b.f.Forecast.Runs() && (!all[best].f.Forecast.Runs() || b.f.Forecast.RunsOut.Before(all[best].f.Forecast.RunsOut)) {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	b := all[best]
	s := fmt.Sprintf("Tightest budget: %s%s, %d%% of %s", orgBudgetPlace(b.lb.Level), tierPart(b.f.State.Tier, ", "), b.used(), windowOf(b.lb.Budget))
	if b.f.Forecast.Runs() {
		s += " · runs out " + clockText(b.f.Forecast.RunsOut, now) + " at this pace"
	}
	return s
}

// orgBudgetPlace names a budget's level on All repositories, where
// several repositories show: "organization mergepace", "project Mobile
// app", "repository acme/app", "this server".
func orgBudgetPlace(r levels.Ref) string {
	if r.Kind == levels.Repo {
		return "repository " + r.Name
	}
	return budgetPlace(r)
}

// windowOf is the budget's window as "82% of …" ends: "this week’s",
// "today’s", "the 5-hour budget", "the hourly budget".
func windowOf(b settings.Budget) string {
	switch {
	case b.Window == settings.WindowFixed && b.Every == settings.EveryWeek:
		return "this week’s"
	case b.Window == settings.WindowFixed:
		return "today’s"
	}
	return "the " + windowAdjective(b) + " budget"
}
