package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// agentTiersDB is fakeLaunchers that keeps the tier each key last waited
// with on the agents seen using it, as store.DB does (AgentTierStore), and
// counts the writes that change something.
type agentTiersDB struct {
	*fakeLaunchers
	seen   agents.Store
	mu     sync.Mutex
	byKey  map[string]string // repo + " " + key → tier
	writes int
}

func (f *agentTiersDB) NoteKeyTier(ctx context.Context, repos []string, keyID, tier string) (int, error) {
	found := 0
	for _, repo := range repos {
		seen, err := f.seen.AgentsSeen(ctx, repo)
		if err != nil {
			return 0, err
		}
		if !slices.ContainsFunc(seen, func(a agents.Agent) bool { return a.KeyID == keyID }) {
			continue
		}
		found++
		f.mu.Lock()
		if f.byKey == nil {
			f.byKey = map[string]string{}
		}
		if k := strings.ToLower(repo) + " " + keyID; f.byKey[k] != tier {
			f.byKey[k] = tier
			f.writes++
		}
		f.mu.Unlock()
	}
	return found, nil
}

func (f *agentTiersDB) AgentTiers(ctx context.Context, repo string) (map[string]string, error) {
	seen, err := f.seen.AgentsSeen(ctx, repo)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for _, a := range seen {
		if t, ok := f.byKey[strings.ToLower(repo)+" "+a.KeyID]; ok && a.KeyID != "" {
			out[a.Name] = t
		}
	}
	return out, nil
}

// #1619 item 1: a key waits on copy A while its agent calls copy B: the
// tier is saved from the wait itself, so the Agents tab on B (which never
// saw the wait, as after a restart) shows it. A slot whose key never
// waited still shows none.
func TestAgentsMachineSlotTierFromOtherCopy(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	copyA, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	copyA.Now = app.Now
	tiers := &agentTiersDB{fakeLaunchers: db, seen: app.SeenAgents.Store}
	app.Launch.Store, copyA.Launch.Store = tiers, tiers
	claims := map[string]agenttoken.Claims{}
	for _, name := range []string{"octo/waited", "octo/unseen"} {
		_, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: repo}}, "builder", "octo", 1, "group-1", now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		claims[name] = c
	}
	// Each agent calls copy B (app) with its own key.
	for name, c := range claims {
		app.noteAgentSeen(context.WithValue(context.Background(), keyClaimsKey{}, c), repo, name)
	}
	// The key waits on copy A.
	copyA.saveWaitTier(context.Background(), &waiter{key: agenttoken.Claims{Nonce: claims["octo/waited"].Nonce, Role: "builder"},
		tiers: map[string]bool{"standard": true, "strong": true}, repos: map[string]bool{repo: true}})
	st, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, a := range st {
		if a.Machine == "" {
			t.Errorf("%s isn't on a machine", a.Name)
		}
		got[a.Name] = a.Tier
	}
	if len(got) != 2 || got["octo/waited"] != "strong" || got["octo/unseen"] != "" {
		t.Errorf("tiers = %v, want strong saved for octo/waited and none for octo/unseen", got)
	}
}

// #1619 item 1: waits with the same (repositories, key, tier) write once;
// a new tier writes at once; the same one is written again after
// tierResave (copies that saw different waits settle), or after tierRetry
// while a repository has no agent on the key yet.
func TestSaveWaitTierWritesOnce(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Now().UTC()
	app.Now = func() time.Time { return now }
	tiers := &agentTiersDB{fakeLaunchers: db, seen: app.SeenAgents.Store}
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: "octo/a", Via: agents.ViaKey, KeyID: "k-1", FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	counted := &countingTiers{agentTiersDB: tiers, calls: &calls}
	app.Launch.Store = counted
	wait := func(tier string, repos ...string) {
		w := &waiter{key: agenttoken.Claims{Nonce: "k-1"}, tiers: map[string]bool{tier: true}, repos: map[string]bool{}}
		for _, r := range repos {
			w.repos[r] = true
		}
		app.saveWaitTier(context.Background(), w)
	}
	for range 3 {
		wait("strong", "acme/app")
	}
	if calls != 1 || tiers.writes != 1 {
		t.Fatalf("same wait three times: %d calls, %d writes, want 1", calls, tiers.writes)
	}
	wait("light", "acme/app")
	if calls != 2 || tiers.writes != 2 {
		t.Fatalf("new tier: %d calls, %d writes, want 2", calls, tiers.writes)
	}
	now = now.Add(tierResave)
	wait("light", "acme/app")
	if calls != 3 || tiers.writes != 2 {
		t.Fatalf("after tierResave: %d calls, %d writes, want 3 calls, 2 writes", calls, tiers.writes)
	}
	// A repository with no agent on the key yet: tried again after tierRetry.
	wait("light", "acme/app", "acme/later")
	wait("light", "acme/app", "acme/later")
	if calls != 4 {
		t.Fatalf("missing agent, same wait: %d calls, want 4", calls)
	}
	now = now.Add(tierRetry)
	wait("light", "acme/app", "acme/later")
	if calls != 5 {
		t.Fatalf("after tierRetry: %d calls, want 5", calls)
	}
}

// countingTiers counts NoteKeyTier calls.
type countingTiers struct {
	*agentTiersDB
	calls *int
}

func (c *countingTiers) NoteKeyTier(ctx context.Context, repos []string, keyID, tier string) (int, error) {
	*c.calls++
	return c.agentTiersDB.NoteKeyTier(ctx, repos, keyID, tier)
}

// shortKind is specKind with a short "how it runs" text
// (launcher.HowItRunner).
type shortKind struct{ specKind }

func (shortKind) HowItRuns() string { return "Cloudrun, cloud" }

// #1537 item 2: a started run's line leads with its launcher kind's short
// "how it runs" text, else the kind's Spec title.
func TestViaWordsShortKindText(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	app.Launch.Kinds.Register(shortKind{specKind{&launcher.Fake{KindName: "shortrun"}}})
	app.Launch.Kinds.Register(specKind{&launcher.Fake{KindName: "cloudrun"}})
	started := agents.Agent{Via: agents.ViaStart}
	for kind, want := range map[string]string{
		"shortrun":          "Cloudrun, cloud · started by Mergepace",
		"cloudrun":          "Cloud agent · started by Mergepace",
		"unknown":           "Started by Mergepace",
		launcher.KindWorker: "Terminal",
	} {
		if got := app.viaWords(started, &launcher.Launcher{Kind: kind}); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
}

// #1599 item 3: a launcher's heading on the Agents page uses the same
// short words as the run's line, not the kind's longer Spec title.
func TestLauncherGroupUsesShortKindWords(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	app.Launch.Kinds.Register(shortKind{specKind{&launcher.Fake{KindName: "shortrun"}}})
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "shortrun", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/run": "l-a"}}
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/run", Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents")
	if !strings.Contains(body, "Launcher: Cloudrun, cloud") {
		t.Errorf("page lacks the launcher name on the row in short words")
	}
}

// pauseAgainDB is agentLaunchersDB whose launcher resume fails after
// meanwhile runs: someone pausing the agent again while Resume works.
type pauseAgainDB struct {
	*agentLaunchersDB
	meanwhile func()
}

func (f *pauseAgainDB) SetLauncherPaused(ctx context.Context, repo, id string, paused bool) (bool, error) {
	if !paused && f.meanwhile != nil {
		f.meanwhile()
		return false, ErrNoDatabase
	}
	return f.agentLaunchersDB.SetLauncherPaused(ctx, repo, id, paused)
}

// #1537 item 3: when Resume can't resume the launcher and the agent was
// paused again meanwhile, that pause stands: nothing is left to do, so the
// person isn't told "Nothing was resumed", and the agent stays paused with
// its launcher.
func TestAgentResumeAfterPausedAgain(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, db := twoRunsOneLauncher(t)
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	store := &pauseAgainDB{agentLaunchersDB: app.Launch.Store.(*agentLaunchersDB)}
	store.meanwhile = func() {
		if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) {
			if _, err := st.PauseAgent("b1", "hubot", time.Now()); err != nil {
				t.Error(err)
			}
		}); err != nil {
			t.Error(err)
		}
	}
	app.Launch.Store = store
	if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
		t.Fatalf("paused again meanwhile: %v; want no error", err)
	}
	p := app.Settings.For(repo).AgentPaused("b1")
	db.mu.Lock()
	paused := db.saved["l-a"].Paused
	db.mu.Unlock()
	if p == nil || p.By != "hubot" || !paused {
		t.Fatalf("pause %+v, launcher paused %v; want hubot's pause and the launcher paused", p, paused)
	}
}

// stateTiers is the work hub's launcher store with the agent tiers kept by
// an agentTiersDB.
type stateTiers struct {
	*stateLaunchers
	tiers *agentTiersDB
}

func (s *stateTiers) NoteKeyTier(ctx context.Context, repos []string, keyID, tier string) (int, error) {
	return s.tiers.NoteKeyTier(ctx, repos, keyID, tier)
}

func (s *stateTiers) AgentTiers(ctx context.Context, repo string) (map[string]string, error) {
	return s.tiers.AgentTiers(ctx, repo)
}

// #1626: a wait through /api/v1/work/wait saves the key's tier, so the
// Agents tab shows it (this fails if the handler stops calling
// saveWaitTier).
func TestWorkWaitSavesTier(t *testing.T) {
	t.Parallel()

	var tiers *agentTiersDB
	app, srv, _ := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		tiers = &agentTiersDB{seen: nil}
		return &stateTiers{stateLaunchers: db, tiers: tiers}
	})
	tiers.seen = app.SeenAgents.Store
	const repo = "acme/app"
	tok, c := worker(t, app, "builder")
	now := time.Now().UTC()
	if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/w", Via: agents.ViaKey, KeyID: c.Nonce, FirstSeen: now, LastSeen: now}); err != nil {
		t.Fatal(err)
	}
	app.WaitLength = 50 * time.Millisecond
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait?tiers=standard,strong", tok); st != http.StatusOK {
		t.Fatalf("wait: %d", st)
	}
	got, err := tiers.AgentTiers(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if got["octo/w"] != "strong" {
		t.Errorf("tiers after a wait = %v, want strong for octo/w", got)
	}
}
