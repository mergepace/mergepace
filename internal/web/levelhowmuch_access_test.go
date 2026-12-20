package web

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// The How much settings, at every level, can't be changed by an agent's
// access key, the shared token or the connector (/mcp): the settings API
// and the pages' posts answer 403 and nothing is saved.
func TestHowMuchSettingsNotWritableByAgents(t *testing.T) {
	t.Parallel()
	h, fl, _, signedIn := ownerLevelsSite(t)
	var hm []levels.Setting
	for _, x := range orgHowMuchSettings {
		hm = append(hm, x.setting)
	}
	if len(hm) < 6 {
		t.Fatalf("How much settings: %v", hm)
	}
	for _, token := range []string{"shared-token", "mpt_abc"} {
		for _, q := range []string{"org=acme", "project=" + apiProjectID, "repo=acme/app"} {
			for _, s := range hm {
				base := "/api/v1/levels/settings/" + string(s)
				for _, c := range []struct{ method, path, body string }{
					{http.MethodPut, base + "?" + q, putBody(t, 1, 0)},
					{http.MethodDelete, base + "?" + q + "&version=0", ""},
					{http.MethodPut, base + "/lock?" + q, `{"lock": "locked", "versions": []}`},
					{http.MethodPut, base + "/restore?" + q, `{"version": 1}`},
				} {
					code, out, hd := levelsCall(t, h, c.method, c.path, c.body, signedIn, bearer(token))
					problemOK(t, token+" "+c.method+" "+c.path, code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
				}
			}
		}
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves made by agents", n)
	}
}

// The pages' posts for How much settings refuse a request sent with a
// token, and the connector has no tool that changes a setting.
func TestHowMuchPagePostsAndConnectorRefuseAgents(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	for _, token := range []string{"shared-token", "mpt_abc"} {
		for _, s := range orgHowMuchSettings {
			vals := form("setting", string(s.setting), "act", "set", "amount", "2M", "value", "1", "fewest", "1", "most", "2", "v", "0")
			code, _ := o.post("/w/acme/rules", vals, func(r *http.Request) *http.Request {
				r.Header.Set("Authorization", "Bearer "+token)
				return r
			})
			if code != http.StatusForbidden && code != http.StatusUnauthorized {
				t.Errorf("%s posting %s: %d, want 401 or 403", token, s.setting, code)
			}
		}
	}
	if n := len(o.fl.savesMade()); n != 0 {
		t.Fatalf("%d saves made by agents", n)
	}
	for _, tl := range o.app.mcpTools(nil) {
		for _, bad := range []string{"setting", "budget", "limit", "lock", "level"} {
			if strings.Contains(strings.ToLower(tl.Name), bad) {
				t.Errorf("connector tool %q could change How much settings", tl.Name)
			}
		}
	}
}

// rebuildingLevels is the page site's store when it can rebuild a level's
// usage buckets in a save (store.DB.SaveRebuilding): it notes what each
// save asked for.
type rebuildingLevels struct {
	*pageLevels
	mu     sync.Mutex
	asked  []*store.BucketRebuild
	levels []levels.Ref
}

func (r *rebuildingLevels) SaveRebuilding(ctx context.Context, level levels.Ref, who store.Who, repo *store.Repository, changes []store.Change, b *store.BucketRebuild) (int64, error) {
	r.mu.Lock()
	r.asked = append(r.asked, b)
	r.levels = append(r.levels, level)
	r.mu.Unlock()
	return r.pageLevels.Save(ctx, level, who, changes)
}

// Every save at a level goes through the store's rebuilding save, with how
// reports count, so a new budget starts from the usage already reported.
func TestHowMuchBudgetSaveAsksForBucketRebuild(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	rl := &rebuildingLevels{pageLevels: o.fl}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return rl })
	code, page := o.post("/w/acme/rules", form("setting", "usage_budgets", "act", "set", "amount", "2M", "each", "week", "reached", "hold", "v", "0"))
	if code != http.StatusOK {
		t.Fatalf("save: %d\n%s", code, page)
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if len(rl.asked) != 1 || rl.asked[0] == nil || rl.asked[0].Counts == nil || rl.asked[0].Now.IsZero() {
		t.Fatalf("the save asked for: %+v", rl.asked)
	}
	if rl.levels[0].Kind != levels.Org {
		t.Errorf("saved at %v, want the organization", rl.levels[0])
	}
	if n := len(o.fl.savesMade()); n != 1 {
		t.Errorf("%d saves made, want 1", n)
	}
}

// Someone who may see the page but not usage amounts sees the budget row
// without them, in its marker's place and in Recent changes; an admin sees
// them.
func TestHowMuchBudgetAmountsOnlyForUsageViewers(t *testing.T) {
	t.Parallel()
	// (An admin sees the amounts: TestOrgHowMuchBudget.)
	m := newLevelPageSite(t)
	m.fl.put(apiOrg, levels.UsageBudgets, levels.Entry{Value: settings.Budgets{{Window: settings.WindowFixed, Every: settings.EveryWeek, Day: settings.Weekdays[0], At: "00:00", Amount: 2_000_000}}})
	m.role(acmeMember, http.StatusOK)
	code, page := m.get("/w/acme/team")
	if code != http.StatusOK {
		t.Fatalf("member: %d", code)
	}
	wantIn(t, "member", rowOf(t, page, "row-usage_budgets"), budgetHiddenText)
	wantNotIn(t, "member", page, "2M tokens", "2000000")
}
