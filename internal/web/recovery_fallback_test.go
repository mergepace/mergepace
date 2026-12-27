package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// ownKeyAsker is an organization's own model connections in these tests:
// it answers as fakeAsker does and is called by its own name.
type ownKeyAsker struct{ fakeAsker }

func (*ownKeyAsker) Name(string) string { return "your own model key" }

const (
	fallbackHost, fallbackOwnerID = "github.com", "42"
	fallbackKeyID                 = "conn-own-1"
)

// fallbackCount is what the fallback key's checks are counted under.
var fallbackCount = askwho.CountKey(askwho.CountModel, store.OrgKey(fallbackHost, fallbackOwnerID), fallbackKeyID)

// fallbackServer is a hosted server (its model, the plan provider with
// plan p) whose organization acme has the own model key fallbackKeyID
// when withKey.
func fallbackServer(t *testing.T, now *time.Time, p plans.Plan, hasPlan, withKey bool) (*Server, *fakeRecoveryStore, *fakeAsker, *ownKeyAsker) {
	t.Helper()
	hosted := &fakeAsker{answer: `{"cause":"Hosted cause.","action":"ask_person","sure":"medium"}`}
	own := &ownKeyAsker{fakeAsker{answer: `{"cause":"Own key cause.","action":"ask_person","sure":"medium"}`}}
	s, db := recoveryServer(t, now, hosted)
	s.Recovery.Models = own
	s.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: p, has: hasPlan}}
	conns := &fakeConnections{}
	if withKey {
		conns.rows = map[string]store.Connection{fallbackKeyID: {ID: fallbackKeyID, Level: string(levels.Org),
			LevelID: store.OrgKey(fallbackHost, fallbackOwnerID), Integration: fakeModelName, Options: map[string]string{"model": "small-1"}}}
	}
	s.Connections = conns
	s.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		return store.Repository{Host: fallbackHost, OwnerID: fallbackOwnerID, RepoID: "7", OwnerLogin: "acme", Name: repo}, nil
	}
	return s, db, hosted, own
}

func fallbackFacts(now time.Time) recovery.Facts {
	findings := []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	return savedfacts.From(dispatch.RepoFacts{}, findings, now)
}

// The hosted model with no checks left falls back to the organization's
// own model key, counted against that key's own monthly number; the told
// line names the key. With no key, or the key's month used up too, rules
// only: nobody is asked and no cause is told.
func TestRecoveryHostedFallsBackToOwnKey(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	hostedCfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperHosted), ChecksAMonth: 2}}
	for _, tc := range []struct {
		name            string
		plan            plans.Plan
		hasPlan         bool
		withKey         bool
		hostedUsed      int // hosted checks already counted this month
		ownUsed         int // the own key's checks already counted
		wantHosted      int
		wantOwn         int
		wantHelper      string // saved on the check
		wantConn        string
		wantToldContain string // "" for no told line
	}{
		{name: "plan without hosted checks, own key", plan: plans.Plan{Name: "Free"}, hasPlan: true, withKey: true,
			wantOwn: 1, wantHelper: string(recovery.HelperModel), wantConn: fallbackKeyID, wantToldContain: `Suggested by your own model key: “Own key cause.”`},
		{name: "hosted month used up, own key", plan: plans.Plan{HostedChecks: 1}, hasPlan: true, withKey: true, hostedUsed: 1,
			wantOwn: 1, wantHelper: string(recovery.HelperHosted), wantToldContain: `Suggested by your own model key: “Own key cause.”`},
		{name: "plan without hosted checks, no key", plan: plans.Plan{Name: "Free"}, hasPlan: true,
			wantHelper: string(recovery.HelperRules)},
		{name: "hosted used up, own key used up", plan: plans.Plan{HostedChecks: 1}, hasPlan: true, withKey: true, hostedUsed: 1, ownUsed: 2,
			wantHelper: string(recovery.HelperHosted)},
		{name: "plan unread, own key", hasPlan: false, withKey: true,
			wantOwn: 1, wantHelper: string(recovery.HelperModel), wantConn: fallbackKeyID, wantToldContain: "your own model key"},
		{name: "hosted checks left", plan: plans.Plan{HostedChecks: 5}, hasPlan: true, withKey: true,
			wantHosted: 1, wantHelper: string(recovery.HelperHosted), wantToldContain: `Suggested by the test model: “Hosted cause.”`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := now
			s, db, hosted, own := fallbackServer(t, &now, tc.plan, tc.hasPlan, tc.withKey)
			db.counts = map[string]int{"hosted:acme": tc.hostedUsed, fallbackCount: tc.ownUsed}
			facts := fallbackFacts(now)
			if err := s.recoveryCheckFor(context.Background(), "acme/app", hostedCfg, facts); err != nil {
				t.Fatal(err)
			}
			if len(hosted.asked) != tc.wantHosted || len(own.asked) != tc.wantOwn {
				t.Fatalf("asked hosted %d, own key %d; want %d, %d", len(hosted.asked), len(own.asked), tc.wantHosted, tc.wantOwn)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Open() || c.Helper != tc.wantHelper || c.Connection != tc.wantConn {
				t.Fatalf("saved check: %+v", c)
			}
			if tc.wantOwn > 0 && db.counts[fallbackCount] != tc.ownUsed+1 {
				t.Errorf("own key counted %d; want %d", db.counts[fallbackCount], tc.ownUsed+1)
			}
			line := s.recoveryHeldLine(context.Background(), "acme/app", recovery.StuckKey(facts), now)
			if tc.wantToldContain == "" && line != "" || !strings.Contains(line, tc.wantToldContain) {
				t.Fatalf("told %q; want it to contain %q", line, tc.wantToldContain)
			}
		})
	}
}

// The organization's own key chosen as the helper and used up is rules
// only: the hosted model is never asked in its place.
func TestRecoveryOwnKeyUsedUpIsRules(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, db, hosted, own := fallbackServer(t, &now, plans.Plan{HostedChecks: 5}, true, true)
	db.counts = map[string]int{fallbackCount: 1}
	cfg := config.Config{Recovery: config.Recovery{Helper: string(recovery.HelperModel), Connection: fallbackKeyID, ChecksAMonth: 1}}
	if err := s.recoveryCheckFor(context.Background(), "acme/app", cfg, fallbackFacts(now)); err != nil {
		t.Fatal(err)
	}
	if len(hosted.asked)+len(own.asked) != 0 {
		t.Fatalf("asked hosted %d, own key %d; want none", len(hosted.asked), len(own.asked))
	}
}

// The hosted default: with nothing setting recovery.helper, a server with
// the hosted model uses it; a server without one, or whose file says
// rules, uses rules. The server's level says the same, so Rules shows it.
func TestRecoveryHostedDefault(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		hosted     bool
		fileHelper string
		want       string
	}{
		{"hosted server, not set", true, "", string(recovery.HelperHosted)},
		{"hosted server, file says rules", true, string(recovery.HelperRules), string(recovery.HelperRules)},
		{"self-hosted, not set", false, "", string(recovery.HelperRules)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := now
			asker := &fakeAsker{answer: `{"cause":"x","action":"ask_person","sure":"low"}`}
			s, db := recoveryServer(t, &now, asker)
			if !tc.hosted {
				s.Recovery.Hosted = nil
			}
			s.Config = config.Default()
			s.Config.Recovery.Helper = tc.fileHelper
			level, _ := s.serverLevel()
			if got := level.Settings[levels.RecoveryHelper].Value; got != tc.want {
				t.Errorf("server level: %v; want %s", got, tc.want)
			}
			if err := s.recoveryCheckFor(context.Background(), "acme/app", s.Config, fallbackFacts(now)); err != nil {
				t.Fatal(err)
			}
			c, _, _ := db.LastRecoveryCheck(context.Background(), "acme/app")
			if c.Helper != tc.want || (len(asker.asked) == 1) != (tc.want == string(recovery.HelperHosted)) {
				t.Errorf("check by %q, %d asks; want %s", c.Helper, len(asker.asked), tc.want)
			}
		})
	}
}

// Rules shows the helper a check would use, not only the value set: the
// hosted model where the plan has checks; the organization's own key
// where it has none and a key is saved; rules only with neither.
func TestRulesShowsHelperInUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		plan    plans.Plan
		withKey bool
		want    string
		notWant string
	}{
		{"plan with checks", plans.Plan{HostedChecks: 50}, false, "The hosted model", "Rules only"},
		{"no checks, own key", plans.Plan{Name: "Free"}, true, "Your own model key", "The hosted model"},
		{"no checks, no key", plans.Plan{Name: "Free"}, false, "Rules only", "The hosted model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o, _ := modelKeySite(t)
			o.app.Config.Recovery.Helper = ""
			o.app.Recovery.Hosted = &askwho.ServerModel{PerMonth: 50}
			o.app.Recovery.Models = &ownKeyAsker{}
			o.app.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: checkPlans{plan: tc.plan, has: true}}
			if tc.withKey {
				if code, page := o.post(modelKeyForm, form("provider", fakeModelName, "model", "small-1", "key", "sk-fine-1234")); !strings.Contains(page, "Saved.") {
					t.Fatalf("add a key: %d\n%s", code, page)
				}
			}
			_, page := o.get("/w/acme/defaults?open=helper")
			_, row, _ := strings.Cut(page, "Who it asks now")
			row, _, _ = strings.Cut(row, "</li>")
			wantIn(t, tc.name, row, tc.want)
			wantNotIn(t, tc.name, row, tc.notWant)
		})
	}
}
