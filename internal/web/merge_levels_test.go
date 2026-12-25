package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeLevels is settings at levels as the database keeps them
// (LevelsStore), for one repository: its organization and itself, and the
// project it is in (a group: it holds no settings, #327).
type fakeLevels struct {
	mu                       sync.Mutex
	version                  int64
	org, repo                *store.StoredLevel
	project                  *store.Project
	fail                     bool // reads fail, as when the database can't be reached
	chainReads, versionReads int
	// saves are the saves made (Save), in order; saveFail makes Save fail
	// as when the database can't be reached.
	saves    []fakeSave
	saveFail bool
}

// fakeSave is one save made at a level.
type fakeSave struct {
	level   levels.Ref
	who     store.Who
	changes []store.Change
}

// Save is store.DB.Save on the fake: each change against its version (a
// newer one refuses them all with a *store.ConflictError), all or none, at
// the repository's level only.
func (f *fakeLevels) Save(_ context.Context, level levels.Ref, who store.Who, changes []store.Change) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveFail {
		return 0, errors.New("database down")
	}
	if level.Kind != levels.Repo {
		return 0, fmt.Errorf("saved at %s, want the repository's level", level.Kind)
	}
	if who.Login == "" && who.ID == "" {
		return 0, errors.New("A change needs who made it. Sign in again.")
	}
	for _, c := range changes {
		if f.repo.Version(c.Setting) != c.Version {
			return 0, &store.ConflictError{Setting: c.Setting, Level: level, ChangedAt: time.Date(2026, 11, 18, 14, 2, 0, 0, time.UTC)}
		}
	}
	f.version++
	n := &store.StoredLevel{Level: levels.Level{Ref: level, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
	if old := f.repo; old != nil {
		maps.Copy(n.Level.Settings, old.Level.Settings)
		maps.Copy(n.Versions, old.Versions)
	}
	for _, c := range changes {
		e := n.Level.Settings[c.Setting]
		switch c.Op {
		case store.SetValue:
			e.Value = c.Value
		case store.UseParent:
			e.Value = nil
		}
		if e.IsSet() || e.Workspace != nil {
			n.Level.Settings[c.Setting] = e
		} else {
			delete(n.Level.Settings, c.Setting)
		}
		n.Versions[c.Setting] = f.version
	}
	f.repo = n
	f.saves = append(f.saves, fakeSave{level: level, who: who, changes: changes})
	return f.version, nil
}

// SaveAsServer is Save as Mergepace itself (store.ServerWho).
func (f *fakeLevels) SaveAsServer(ctx context.Context, level levels.Ref, changes []store.Change) (int64, error) {
	return f.Save(ctx, level, store.ServerWho, changes)
}

// savesMade is a copy of the saves made so far.
func (f *fakeLevels) savesMade() []fakeSave {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.saves)
}

var (
	levelsOrg     = levels.Ref{Kind: levels.Org, ID: "github.com:5", Name: "acme"}
	levelsProject = levels.Ref{Kind: levels.Group, ID: "p1", Name: "Mobile app"}
	levelsRepo    = levels.Ref{Kind: levels.Repo, ID: "github.com:9", Name: "acme/app"}
)

func (f *fakeLevels) ReadChain(_ context.Context, r store.Repository) (store.StoredChain, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chainReads++
	if f.fail {
		return store.StoredChain{}, errors.New("database down")
	}
	if r.Host != "github.com" || r.OwnerID != "5" || r.RepoID != "9" {
		return store.StoredChain{}, fmt.Errorf("read for %+v, want acme/app's IDs", r)
	}
	return store.StoredChain{Org: f.org, Project: f.project, Repo: f.repo, SettingsVersion: f.version}, nil
}

func (f *fakeLevels) SettingsVersion(context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.versionReads++
	if f.fail {
		return 0, errors.New("database down")
	}
	return f.version, nil
}

// set saves e for setting s at the level l points to (made with ref when
// missing), as a save does: a new version of the setting and the counter
// moved. Levels already handed out are never changed in place.
func (f *fakeLevels) set(l **store.StoredLevel, ref levels.Ref, s levels.Setting, e levels.Entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version++
	n := &store.StoredLevel{Level: levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
	if old := *l; old != nil {
		maps.Copy(n.Level.Settings, old.Level.Settings)
		maps.Copy(n.Versions, old.Versions)
	}
	if e.Workspace == nil {
		// The value the workspace set on the repository stays (setWorkspace).
		e.Workspace = n.Level.Settings[s].Workspace
	}
	n.Level.Settings[s] = e
	n.Versions[s] = f.version
	*l = n
}

// setWorkspace saves e's value and lock for s as the value the workspace
// set on the repository (Entry.Workspace), copied from project Mobile app
// as migration 0216 did: where a project's values were before projects
// became groups (#327). The repository's own value is kept.
func (f *fakeLevels) setWorkspace(s levels.Setting, e levels.Entry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.version++
	if f.org == nil {
		// Only a repository in a workspace has values the workspace set:
		// its chain has the organization's level, as the store reads it.
		f.org = &store.StoredLevel{Level: levels.Level{Ref: levelsOrg}}
	}
	n := &store.StoredLevel{Level: levels.Level{Ref: levelsRepo, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
	if old := f.repo; old != nil {
		n.Level.Ref = old.Level.Ref
		maps.Copy(n.Level.Settings, old.Level.Settings)
		maps.Copy(n.Versions, old.Versions)
	}
	from := levelsProject
	own := n.Level.Settings[s]
	own.Workspace = &levels.FromWorkspace{SetBy: levels.SetByWorkspace, Value: e.Value, Lock: e.Lock, CopiedFrom: &from}
	n.Level.Settings[s] = own
	n.Versions[s] = f.version
	f.repo = n
}

// workspaceOn is the repository level ref carrying set as the values the
// workspace set on it (Entry.Workspace), with nothing of its own: where a
// project's values are since projects became groups (#327).
func workspaceOn(ref levels.Ref, set map[levels.Setting]levels.Entry) *levels.Level {
	l := &levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}
	for k, e := range set {
		l.Settings[k] = levels.Entry{Workspace: &levels.FromWorkspace{SetBy: levels.SetByWorkspace, Value: e.Value, Lock: e.Lock}}
	}
	return l
}

// inProject puts the repository in project Mobile app.
func (f *fakeLevels) inProject() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.project = &store.Project{ID: levelsProject.ID, Host: "github.com", OwnerID: "5", Name: levelsProject.Name}
}

// bump moves the counter only, as a change at another repository's level.
func (f *fakeLevels) bump() { f.mu.Lock(); f.version++; f.mu.Unlock() }

func (f *fakeLevels) setFail(v bool) { f.mu.Lock(); f.fail = v; f.mu.Unlock() }

// levelsSite is mergeSite with the switch from #207 on and settings at
// levels read from a fakeLevels, and a clock the test moves on.
func levelsSite(t *testing.T) (*httptest.Server, *Server, *prHost, *fakeLevels, func(time.Duration)) {
	t.Helper()
	srv, app, h := mergeSite(t)
	fl := &fakeLevels{version: 1}
	var later atomic.Int64
	app.Now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	return srv, app, h, fl, func(d time.Duration) { later.Add(int64(d)) }
}

var (
	levelsMerges   = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	levelsNever    = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.Never}}
	levelsReviewer = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
)

func outcomeKind(out map[string]any) any {
	o, _ := out["outcome"].(map[string]any)
	return o["kind"]
}

// Once the switch is on, the merge decision reads the rules in force at
// levels (#208): the nearest level's rules decide, and a level's "only
// stricter" rules are decided with the repository's.
func TestLevelsMergeRulesFromEachLevel(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	ask := func() map[string]any {
		t.Helper()
		app.LevelsChanged() // as on the copy that saved the change
		code, out := canMerge(t, srv.URL, 42)
		if code != http.StatusOK {
			t.Fatalf("can_merge: %d %v", code, out)
		}
		return out
	}
	if out := ask(); out["allowed"] != false || outcomeKind(out) != mergerule.ReviewerAgent {
		t.Fatalf("the server's rules: %v, want a reviewer agent", out)
	}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
	if out := ask(); out["allowed"] != true {
		t.Fatalf("the organization's rules: %v, want allowed", out)
	}
	fl.setWorkspace(levels.Merge, levels.Entry{Value: levelsNever})
	if out := ask(); out["allowed"] != false || outcomeKind(out) != mergerule.Never {
		t.Fatalf("the project's rules: %v, want never", out)
	}
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsMerges})
	if out := ask(); out["allowed"] != true {
		t.Fatalf("the repository's rules: %v, want allowed", out)
	}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsNever, Lock: levels.Stricter})
	out := ask()
	if out["allowed"] != false || outcomeKind(out) != mergerule.Never || !strings.Contains(str(out["why"]), "from organization acme") {
		t.Fatalf("the organization's floor: %v, want never, from organization acme", out)
	}
}

// Each merge set is decided with its own facts (#208): a reviewer account
// the repository trusts doesn't count for an organization's floor that
// doesn't trust it.
func TestLevelsFloorTrustsItsOwnReviewers(t *testing.T) {
	t.Parallel()

	srv, app, h, fl, _ := levelsSite(t)
	h.mu.Lock()
	h.reviews = `[{"state":"APPROVED","commit_id":"abc123","user":{"login":"helper[bot]"},"submitted_at":"2026-11-01T10:00:00Z"}]`
	h.mu.Unlock()
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsReviewer, Lock: levels.Stricter})
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsReviewer})
	fl.set(&fl.repo, levelsRepo, levels.Reviewers, levels.Entry{Value: []string{"helper[bot]"}})
	app.LevelsChanged()
	_, out := canMerge(t, srv.URL, 42)
	if out["allowed"] != false || !strings.Contains(str(out["why"]), "organization acme") {
		t.Fatalf("trusted only by the repository: %v, want the organization's floor to refuse", out)
	}
	fl.set(&fl.org, levelsOrg, levels.Reviewers, levels.Entry{Value: []string{"helper[bot]"}})
	app.LevelsChanged()
	if _, out := canMerge(t, srv.URL, 42); out["allowed"] != true {
		t.Fatalf("trusted by both: %v, want allowed", out)
	}
}

// The server's floor (lock.merge in its file) is decided with the rules in
// force at levels too: failing tests block a merge the organization's rules
// would allow.
func TestLevelsServerFloorDecides(t *testing.T) {
	t.Parallel()

	srv, app, h, fl, _ := levelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	app.LevelsChanged()
	_, out := canMerge(t, srv.URL, 42)
	if out["allowed"] != false || outcomeKind(out) != mergerule.Never || !strings.Contains(str(out["why"]), "this server's minimum") {
		t.Fatalf("tests failing: %v, want the server's minimum to refuse", out)
	}
}

// Until a repository's levels have been read (after a start, or while the
// database can't be reached and the last version read that worked is over
// 60 seconds old), can_merge answers not yet, the merge rules check stays
// in progress with the same words, and next_task waits (#208).
func TestLevelsNotYetUntilRead(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, later := levelsSite(t)
	notYet := func(when string) {
		t.Helper()
		code, out := canMerge(t, srv.URL, 42)
		// The mode is read at levels too, so the pause and mode hold say
		// the same: nothing merges until they are read.
		if why, _ := out["why"].(string); code != http.StatusOK || out["allowed"] != false || !strings.HasPrefix(why, route.SettingsUnavailableReason) || out["head"] != "abc123" || out["merge_with"] != nil {
			t.Fatalf("can_merge %s: %d %v, want not yet", when, code, out)
		}
		ans, err := app.decideMerge(context.Background(), "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		if run := app.checkRun(ans); run.Status != "in_progress" || run.Conclusion != "" || run.Output.Title != "Can't tell: the settings couldn't be read" || !strings.Contains(run.Output.Summary, route.SettingsUnavailableReason) {
			t.Fatalf("merge check %s: %+v, want in progress", when, run)
		}
		res, err := app.Router.Next(context.Background(), "acme/app", "builder-1")
		if err != nil || res.Status != route.Wait || res.Why != route.SettingsUnavailable || res.Reason != route.SettingsUnavailableReason {
			t.Fatalf("next_task %s: %+v %v, want a wait", when, res, err)
		}
	}
	decided := func(when string) {
		t.Helper()
		if _, out := canMerge(t, srv.URL, 42); outcomeKind(out) != mergerule.ReviewerAgent {
			t.Fatalf("can_merge %s: %v, want decided", when, out)
		}
	}
	fl.setFail(true)
	notYet("before the first read")
	fl.setFail(false)
	later(levelsCheckEvery)
	decided("once read")
	// The database goes away: what was read is used while the last version
	// read that worked is recent, then nothing is decided.
	fl.setFail(true)
	later(levelsCheckEvery)
	decided("10 seconds after the last version read")
	later(levelsStale)
	notYet("over a minute after the last version read")
}

// The decision cache is keyed by the repository's chain of versions
// (#208): a change at another organization moves the counter, so the
// effective settings are read again, but the kept decision is reused; a
// change at the repository's own organization decides again.
func TestLevelsDecisionCacheByChain(t *testing.T) {
	t.Parallel()

	srv, _, h, fl, later := levelsSite(t)
	var reads atomic.Int32
	h.mu.Lock()
	h.onRead = func() { reads.Add(1) }
	h.mu.Unlock()
	canMerge(t, srv.URL, 42)
	canMerge(t, srv.URL, 42)
	if n := reads.Load(); n != 1 {
		t.Fatalf("read the pull request %d times, want 1 (kept)", n)
	}
	fl.bump()
	later(levelsCheckEvery)
	canMerge(t, srv.URL, 42)
	fl.mu.Lock()
	chainReads := fl.chainReads
	fl.mu.Unlock()
	if n := reads.Load(); n != 1 || chainReads != 2 {
		t.Fatalf("after another organization's change: %d pull request reads, %d chain reads; want the decision kept and the levels read again", n, chainReads)
	}
	fl.set(&fl.org, levelsOrg, levels.Label, levels.Entry{Value: "other"})
	later(levelsCheckEvery)
	canMerge(t, srv.URL, 42)
	if n := reads.Load(); n != 2 {
		t.Fatalf("after its own organization's change: %d pull request reads, want 2 (decided again)", n)
	}
}

// With the switch off, or without a database, nothing reads levels and
// decisions are as before (#208).
func TestLevelsSwitchOff(t *testing.T) {
	t.Parallel()

	for name, use := range map[string]func(*Server, *fakeLevels){
		"switch off": func(app *Server, fl *fakeLevels) {
			app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return fl })
		},
		"no database": func(app *Server, _ *fakeLevels) { app.UseLevels(func(context.Context) bool { return true }, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, app, _ := mergeSite(t)
			fl := &fakeLevels{version: 1}
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
			fl.set(&fl.org, levelsOrg, levels.Label, levels.Entry{Value: "from-levels"})
			use(app, fl)
			if _, out := canMerge(t, srv.URL, 42); out["allowed"] != false || outcomeKind(out) != mergerule.ReviewerAgent {
				t.Errorf("can_merge: %v, want the saved rules as before", out)
			}
			if cfg, err := app.Router.ConfigOf("acme/app"); err != nil || cfg.Tasks.Label != app.Config.Tasks.Label {
				t.Errorf("router: %q %v, want the saved label", cfg.Tasks.Label, err)
			}
			fl.mu.Lock()
			defer fl.mu.Unlock()
			if fl.chainReads+fl.versionReads != 0 {
				t.Errorf("read levels %d times, want none", fl.chainReads+fl.versionReads)
			}
		})
	}
}

// Routing, agent detection and the instructions read the settings in force
// at levels too (#208).
func TestLevelsRoutingDetectionInstructions(t *testing.T) {
	t.Parallel()

	_, app, _, fl, _ := levelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.Label, levels.Entry{Value: "org-task"})
	fl.set(&fl.org, levelsOrg, levels.AgentDetection, levels.Entry{Value: levels.Detection{BranchPrefixes: []string{"bot-"}}, Lock: levels.Stricter})
	fl.set(&fl.repo, levelsRepo, levels.AgentDetection, levels.Entry{Value: levels.Detection{Authors: []string{"helper"}}})
	fl.setWorkspace(levels.Instructions, levels.Entry{Value: "Build {task} the project's way."})
	fl.setWorkspace(levels.ClaimMinutes, levels.Entry{Value: 45})
	app.LevelsChanged()

	cfg, err := app.Router.ConfigOf("acme/app")
	if err != nil || cfg.Tasks.Label != "org-task" || cfg.Leases.TTLMinutes != 45 {
		t.Fatalf("router: label %q, claim %d, %v; want the levels'", cfg.Tasks.Label, cfg.Leases.TTLMinutes, err)
	}
	// The organization's prefixes stay, the repository's accounts are added.
	if !slices.Contains(cfg.Agents.BranchPrefixes, "bot-") || !slices.Contains(cfg.Agents.Authors, "helper") {
		t.Fatalf("router's agent detection: %+v, want the organization's and the repository's", cfg.Agents)
	}
	det, err := app.savedInForce(context.Background(), "acme/app")
	var p github.PullRequest
	p.Head.Ref, p.User.Login = "bot-1", "someone"
	p.Head.Repo, p.Base.Repo = &github.Repo{FullName: "acme/app"}, &github.Repo{FullName: "acme/app"}
	if err != nil || !replay.IsAgent(p.Neutral(), det) {
		t.Fatalf("webhook's agent detection: %+v %v, want bot- branches as agents'", det.Agents, err)
	}
	granted := time.Now()
	res := route.Result{Status: route.Assigned, Task: &route.Task{Ref: "#7"}, Lease: &lease.Lease{Granted: granted, Expires: granted.Add(45 * time.Minute)}}
	if got := app.instructions("acme/app", res); !strings.Contains(got, "Build #7 the project's way.") {
		t.Fatalf("instructions: %q, want the project's", got)
	}
	fl.setFail(true)
	app.LevelsChanged()
	if got := app.instructions("acme/app", res); !strings.Contains(got, route.SettingsUnavailableReason) {
		t.Fatalf("instructions while unread: %q, want to wait", got)
	}
	if _, err := app.savedInForce(context.Background(), "acme/app"); !errors.Is(err, route.ErrSettingsUnavailable) {
		t.Fatalf("webhook's agent detection while unread: %v, want ErrSettingsUnavailable", err)
	}
}

// levelWord is a rules_from or decided_by_floor value as "level|id|name",
// "" when it is missing.
func levelWord(v any) string {
	if l, ok := v.(*levelOut); ok {
		if l == nil {
			return ""
		}
		return l.Level + "|" + l.ID + "|" + l.Name
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	return str(m["level"]) + "|" + str(m["id"]) + "|" + str(m["name"])
}

// can_merge says which level's rules are in force (rules_from, locked when
// that level locks them) and, when a floor decided, which (decided_by_floor),
// with the line and the level in its words (#209).
func TestLevelsCanMergeSaysWhichLevelDecided(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	ask := func() map[string]any {
		t.Helper()
		app.LevelsChanged()
		_, out := canMerge(t, srv.URL, 42)
		return out
	}
	// The repository's own rules: no floor, nothing added to the words.
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsNever})
	out := ask()
	if got := levelWord(out["rules_from"]); got != "repo|github.com:9|acme/app" || out["decided_by_floor"] != nil {
		t.Fatalf("repository: rules_from %q, decided_by_floor %v", got, out["decided_by_floor"])
	}
	if strings.Contains(str(out["why"]), ", from ") {
		t.Fatalf("repository: why %q, want no level named", out["why"])
	}
	// The rules the workspace set on the repository (a project's before
	// #327), with the named line the words quote: the workspace's, named
	// after its organization.
	risky := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Risky files", When: mergerule.Cond{Touches: []string{"web/*"}}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.AgentMerges},
	}
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{})
	fl.repo.Level.Settings = nil
	fl.setWorkspace(levels.Merge, levels.Entry{Value: risky})
	out = ask()
	if got := levelWord(out["rules_from"]); got != "org|github.com:5|acme" {
		t.Fatalf("workspace: rules_from %q (%v)", got, out)
	}
	if !strings.Contains(str(out["why"]), "Line 1 (Risky files), from organization acme") {
		t.Fatalf("workspace: why %q, want the line and the workspace", out["why"])
	}
	if m, _ := out["rules_from"].(map[string]any); m["locked"] != nil {
		t.Fatalf("project: %v, want not locked", m)
	}
	// An organization that locks its rules.
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsNever, Lock: levels.Locked})
	out = ask()
	if m, _ := out["rules_from"].(map[string]any); levelWord(m) != "org|github.com:5|acme" || m["locked"] != true {
		t.Fatalf("organization: rules_from %v, want acme, locked", out["rules_from"])
	}
	// An organization's floor above the workspace's rules decides.
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsNever, Lock: levels.Stricter})
	out = ask()
	if got := levelWord(out["decided_by_floor"]); got != "org|github.com:5|acme" {
		t.Fatalf("floor: decided_by_floor %q (%v)", got, out)
	}
	if m, _ := out["rules_from"].(map[string]any); levelWord(m) != "org|github.com:5|acme" || m["locked"] != nil {
		t.Fatalf("floor: rules_from %v, want the workspace's still, not locked", out["rules_from"])
	}
	if !strings.Contains(str(out["why"]), "from organization acme, which every repository's own rules") {
		t.Fatalf("floor: why %q", out["why"])
	}
}

// The server's minimum is a floor too, and fails closed: it decides when
// tests fail, whatever the organization's rules say (#209).
func TestLevelsCanMergeServerFloorDecided(t *testing.T) {
	t.Parallel()

	srv, app, h, fl, _ := levelsSite(t)
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsMerges})
	h.mu.Lock()
	h.ci = "failure"
	h.mu.Unlock()
	app.LevelsChanged()
	_, out := canMerge(t, srv.URL, 42)
	if got := levelWord(out["decided_by_floor"]); got != "server||this server" {
		t.Fatalf("decided_by_floor %q (%v), want the server's", got, out)
	}
	if got := levelWord(out["rules_from"]); got != "org|github.com:5|acme" {
		t.Fatalf("rules_from %q, want the organization's", got)
	}
	if !strings.Contains(str(out["why"]), "Line 1 (Tests not passing), from this server's minimum") {
		t.Fatalf("why %q, want the line and the server's minimum", out["why"])
	}
}

// next_task's answer says where the instructions come from, repo_status
// where each setting does, and each decision records the settings version
// it was made with (#209).
func TestLevelsSettingsFromAndVersion(t *testing.T) {
	t.Parallel()

	_, app, _, fl, _ := levelsSite(t)
	granted := time.Now()
	res := route.Result{Status: route.Assigned, Task: &route.Task{Ref: "#7"}, Lease: &lease.Lease{Granted: granted, Expires: granted.Add(time.Hour)}}
	from := func() string { app.LevelsChanged(); return levelWord(app.instructionsFrom("acme/app", res)) }
	if got := from(); got != "" {
		t.Fatalf("nothing sets instructions: %q, want none", got)
	}
	fl.set(&fl.org, levelsOrg, levels.Instructions, levels.Entry{Value: "org way"})
	if got := from(); got != "org|github.com:5|acme" {
		t.Fatalf("organization: %q", got)
	}
	// The value the workspace set on the repository is the workspace's:
	// named after its organization (#327).
	fl.setWorkspace(levels.Instructions, levels.Entry{Value: "project way"})
	if got := from(); got != "org|github.com:5|acme" {
		t.Fatalf("set by the workspace: %q", got)
	}
	fl.set(&fl.repo, levelsRepo, levels.Instructions, levels.Entry{Value: "repo way"})
	if got := from(); got != "repo|github.com:9|acme/app" {
		t.Fatalf("repository: %q", got)
	}
	fl.set(&fl.org, levelsOrg, levels.Instructions, levels.Entry{Value: "org way", Lock: levels.Locked})
	app.LevelsChanged()
	if r := app.instructionsFrom("acme/app", res); r == nil || r.Level != "org" || !r.Locked {
		t.Fatalf("locked: %+v, want the organization's, locked", r)
	}
	if r := app.instructionsFrom("acme/app", route.Result{}); r != nil {
		t.Fatalf("no task handed out: %+v, want none", r)
	}

	sf := app.settingsFrom(context.Background(), "acme/app")
	got := sf[string(levels.Instructions)]
	if got.From.Level != "org" || got.LockedBy == nil || got.LockedBy.Name != "acme" {
		t.Fatalf("repo_status instructions: %+v, want the organization's, locked", got)
	}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: levelsNever, Lock: levels.Stricter})
	fl.setWorkspace(levels.Merge, levels.Entry{Value: levelsMerges})
	app.LevelsChanged()
	m := app.settingsFrom(context.Background(), "acme/app")[string(levels.Merge)]
	if m.From.Level != "org" || len(m.Floors) != 1 || m.Floors[0].Level != "org" {
		t.Fatalf("repo_status merge: %+v, want the workspace's (named after its organization) with the organization's floor", m)
	}

	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || ans.settingsKey == "" {
		t.Fatalf("decision: key %q, %v, want the settings version", ans.settingsKey, err)
	}
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: levelsMerges})
	app.LevelsChanged()
	app.forgetMerge("acme/app")
	again, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || again.settingsKey == ans.settingsKey {
		t.Fatalf("after a change: key %q (was %q), %v, want a new one", again.settingsKey, ans.settingsKey, err)
	}
}
