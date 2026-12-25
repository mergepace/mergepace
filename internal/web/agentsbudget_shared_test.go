package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// sharedChains is fakeLevels whose repository counts in workspace budgets
// (#805): its chain carries them, as the store reads them.
type sharedChains struct {
	*fakeLevels
	shared []store.WorkspaceBudget
}

func (s sharedChains) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	c, err := s.fakeLevels.ReadChain(ctx, r)
	c.Shared = s.shared
	return c, err
}

// sharedBudgetOne is a workspace budget moved from project Mobile app.
var sharedBudgetOne = store.WorkspaceBudget{ID: "0192f0a0-0000-7000-8000-0000000000aa", Name: "Mobile app", MovedFrom: "project",
	Budgets: settings.Budgets{{Amount: 700_000, Window: settings.WindowRolling, Hours: 5}}, Version: 1,
	Repos: []string{"acme/app", "acme/web"}}

// Budgets add up: a repository's workspace budget is in force with the
// organization's and its own, for the dispatcher and for counting reports,
// between the two; a change to it is read again; under the organization's
// lock it doesn't count, as a project's didn't.
func TestSharedBudgetsInForce(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	ctx := context.Background()
	budget := func(n int64) settings.Budgets {
		return settings.Budgets{{Amount: n, Window: settings.WindowRolling, Hours: 5}}
	}
	fl.set(&fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: budget(900_000)})
	fl.set(&fl.repo, levelsRepo, levels.UsageBudgets, levels.Entry{Value: budget(300_000)})
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore {
		return sharedChains{fakeLevels: fl, shared: []store.WorkspaceBudget{sharedBudgetOne}}
	})
	c, err := app.DispatchUsageChain(ctx, "acme/app")
	if err != nil || c.Off {
		t.Fatalf("chain %+v, %v", c, err)
	}
	var got []string
	for _, b := range c.Budgets {
		got = append(got, b.Level.Kind+"="+b.Level.Key)
		if b.Level.Kind == store.BudgetShared && (b.Budget.Own || b.Budget.Budget.Amount != 700_000) {
			t.Errorf("the workspace budget: own %v, amount %d; want shared, 700000", b.Budget.Own, b.Budget.Budget.Amount)
		}
	}
	want := "org=" + levelsOrg.ID + " shared=" + sharedBudgetOne.ID + " repo=" + levelsRepo.ID
	if strings.Join(got, " ") != want {
		t.Errorf("budgets in force: %v; want %s", got, want)
	}
	n, err := app.BudgetCountFor(ctx, "acme/app")
	if err != nil || len(n.Levels) != 3 || n.Levels[1] != (store.BudgetLevel{Kind: store.BudgetShared, Key: sharedBudgetOne.ID}) {
		t.Fatalf("reports count in %+v, %v; want the workspace budget among the three", n, err)
	}
	if !n.TwiceReserved {
		t.Error("with budgets, a run without a per-run limit isn't capped")
	}

	// Under the organization's lock it doesn't count, as a project's
	// budget didn't.
	fl.set(&fl.org, levelsOrg, levels.UsageBudgets, levels.Entry{Value: budget(900_000), Lock: levels.Locked})
	app.levels.cache.Reset()
	c, err = app.DispatchUsageChain(ctx, "acme/app")
	if err != nil || len(c.Budgets) != 1 || c.Budgets[0].Level.Kind != store.BudgetOrg {
		t.Errorf("under the organization's lock: %+v, %v; want only the organization's", c.Budgets, err)
	}
}

// The workspace budget's own chain read failing holds everything, never
// "no budget" (fail closed).
func TestSharedBudgetUnreadHolds(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	fl.setFail(true)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore {
		return sharedChains{fakeLevels: fl, shared: []store.WorkspaceBudget{sharedBudgetOne}}
	})
	if _, err := app.DispatchUsageChain(context.Background(), "acme/app"); err == nil {
		t.Error("settings that can't be read: no error")
	}
}

// A project takes no usage budget (#805): its How much tab has no budget
// row, and a save of one is refused with 410 and the design's sentence,
// with nothing saved.
func TestProjectBudgetGone(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	code, page := o.get(projectPage + "/team")
	if code != http.StatusOK {
		t.Fatalf("GET: %d", code)
	}
	wantNotIn(t, "project how much", page, `id="row-usage_budgets"`, "?change=usage_budgets")
	wantIn(t, "project how much", page, `id="row-agents"`)
	code, page = o.post(projectPage+"/rules", form("setting", "usage_budgets", "act", "set", "amount", "2M", "v", "0"))
	if code != http.StatusGone || !strings.Contains(page, "Projects no longer hold settings: set it on the workspace or the repository.") {
		t.Errorf("a project budget's save: %d\n%s", code, page)
	}
	if n := len(o.fl.savesMade()); n != 0 {
		t.Errorf("%d saves; want none", n)
	}
	// The workspace's own budget is still saved on its How much tab.
	if _, page := o.get("/w/acme/team"); !strings.Contains(page, `id="row-usage_budgets"`) {
		t.Error("the workspace's How much lost its own budget row")
	}
}

// checkLevelChange refuses a project's usage budget, whatever the change,
// with 410 (the API and the pages share it).
func TestProjectBudgetChangeGone(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	d, _ := levels.Lookup(levels.UsageBudgets)
	c := &levelCall{ref: levels.Ref{Kind: levels.Project, ID: sharedBudgetOne.ID, Name: "Mobile app"}}
	for _, op := range []store.Op{store.SetValue, store.UseParent, store.SetLock} {
		_, p := app.checkLevelChange(context.Background(), c, d, store.Change{Setting: levels.UsageBudgets, Op: op})
		if p == nil || p.code != http.StatusGone || p.detail != store.ErrProjectNoBudgets.Error() {
			t.Errorf("op %v: %+v; want 410 with the design's sentence", op, p)
		}
	}
}

// sharedBudgetsFake lists a workspace's budgets.
type sharedBudgetsFake struct {
	LevelsStore
	list []store.WorkspaceBudget
	err  error
	host string
	id   string
}

func (f *sharedBudgetsFake) WorkspaceBudgetsOf(_ context.Context, host, ownerID string) ([]store.WorkspaceBudget, error) {
	f.host, f.id = host, ownerID
	return f.list, f.err
}

// The workspace's How much lists its shared budgets: which repositories
// share each, where it came from, the amounts only for those who see
// usage, nothing to change; one that can't be read says so.
func TestSharedBudgetRows(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	many := sharedBudgetOne
	many.ID, many.Name, many.MovedFrom = "0192f0a0-0000-7000-8000-0000000000bb", "Web", ""
	many.Repos = []string{"acme/a", "acme/b", "acme/c", "acme/d", "acme/e", "acme/f", "acme/g"}
	db := &sharedBudgetsFake{list: []store.WorkspaceBudget{sharedBudgetOne, many}}
	c := &levelCall{ref: levelsOrg, db: db, orgHost: "github.com", orgOwnerID: "5"}
	rows := sharedBudgetRows(context.Background(), app.Log, c, true)
	if db.host != "github.com" || db.id != "5" {
		t.Errorf("read for %s:%s; want the workspace's account github.com:5", db.host, db.id)
	}
	if len(rows) != 2 {
		t.Fatalf("%d rows; want 2", len(rows))
	}
	r := rows[0]
	if r.ID != sharedBudgetRowID(sharedBudgetOne.ID) || r.Title != "Shared budget: Mobile app" || !r.Elsewhere || r.Change != "" {
		t.Errorf("row: %+v", r)
	}
	if r.Value != "Every 5 hours: 700k" {
		t.Errorf("value %q; want Every 5 hours: 700k", r.Value)
	}
	if want := "Shared by 2 repositories: acme/app and acme/web. Moved from project Mobile app when projects became groups: a repository added to the project later doesn't join it."; r.Hint != want {
		t.Errorf("hint %q; want %q", r.Hint, want)
	}
	if want := "Shared by 7 repositories: acme/a, acme/b, acme/c, acme/d, acme/e and 2 more."; rows[1].Hint != want {
		t.Errorf("hint %q; want %q", rows[1].Hint, want)
	}
	if hidden := sharedBudgetRows(context.Background(), app.Log, c, false); hidden[0].Value != budgetHiddenText {
		t.Errorf("for someone who doesn't see usage: %q; want %q", hidden[0].Value, budgetHiddenText)
	}
	db.err = errors.New("database down")
	if got := sharedBudgetRows(context.Background(), app.Log, c, true); len(got) != 1 || got[0].Value != sharedBudgetUnread {
		t.Errorf("unreadable: %+v; want one row saying so", got)
	}
	// A store without workspace budgets, or a level with no account: none.
	if got := sharedBudgetRows(context.Background(), app.Log, &levelCall{ref: levelsOrg, db: db}, true); got != nil {
		t.Errorf("no account: %+v", got)
	}
}

// A workspace budget is named for people as a shared budget, its amounts
// shown to its admins, and changed from the workspace's How much.
func TestSharedBudgetWords(t *testing.T) {
	t.Parallel()
	ref := sharedBudgetOne.Ref()
	if got := budgetPlace(ref); got != "shared budget Mobile app" {
		t.Errorf("place %q", got)
	}
	if got := budgetChangeHref("/w/acme", ref); got != "/w/acme/team#"+sharedBudgetRowID(sharedBudgetOne.ID) {
		t.Errorf("change link %q", got)
	}
}

// An organization's lock that an Admin by grant can't save names a shared
// budget below it as one, never as "this repository" (#805).
func TestLevelNameShared(t *testing.T) {
	t.Parallel()
	ref := levels.Ref{Kind: levels.Shared, ID: sharedBudgetOne.ID, Name: "Mobile app"}
	if got := levelName(ref); got != "shared budget Mobile app" {
		t.Errorf("levelName = %q; want shared budget Mobile app", got)
	}
}
