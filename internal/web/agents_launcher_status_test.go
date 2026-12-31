package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// specKind is a launcher kind with an integration Spec, as every real
// adapter has: its title names how the agent runs.
type specKind struct{ *launcher.Fake }

func (specKind) Spec() integration.Spec {
	return integration.Spec{Name: "cloudrun", Title: "Cloud agent", Area: integration.AreaLauncher}
}

// #1430: Paused replaces every other status; a cancelled key no longer
// shows once the agent calls another way; whether an agent "never takes
// tasks" and how it runs come from the launcher that started it, when
// known.
func TestAgentStatusesFromLauncherAndKey(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	ldb := &agentLaunchersDB{fakeLaunchers: db}
	app.Launch.Store = ldb
	app.Launch.Kinds.Register(specKind{&launcher.Fake{KindName: "cloudrun"}})
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) {
		st.ClaimMinutes = 120
		st.PauseAgent("octo/paused", "octo", now)
	}); err != nil {
		t.Fatal(err)
	}
	cancelledAt := now.Add(-2 * time.Hour)
	_, c, err := app.Tokens.Make(repo, "octo", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Issued.Cancel(c.Nonce, "octo", cancelledAt); err != nil {
		t.Fatal(err)
	}
	note := func(name, via, key string, seen time.Time) {
		t.Helper()
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: name, Via: via, KeyID: key, FirstSeen: seen, LastSeen: seen}); err != nil {
			t.Fatal(err)
		}
	}
	// Last called within NoteEvery of the cancelling: still its key.
	note("octo/late", agents.ViaKey, c.Nonce, cancelledAt.Add(agents.NoteEvery))
	// Called later, another way (a CI start key keeps the key ID): not its key any more.
	note("octo/ci", agents.ViaKey, c.Nonce, now.Add(-10*time.Minute))
	// Paused, on the cancelled key: Paused wins.
	note("octo/paused", agents.ViaKey, c.Nonce, cancelledAt.Add(-time.Minute))
	// Runs from known launchers, each approved and claimed nothing in the events kept.
	db.mu.Lock()
	db.saved["l-rev"] = launcher.Launcher{ID: "l-rev", Repo: repo, Kind: "cloudrun", Role: launcher.RoleReviewer}
	db.saved["l-both"] = launcher.Launcher{ID: "l-both", Repo: repo, Kind: "cloudrun", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	db.saved["l-work"] = launcher.Launcher{ID: "l-work", Repo: repo, Kind: launcher.KindWorker, Role: launcher.RoleReviewer}
	db.mu.Unlock()
	ldb.byAgt = map[string]string{"octo/rev": "l-rev", "octo/both": "l-both", "laptop-1": "l-work"}
	for i, name := range []string{"octo/rev", "octo/both", "laptop-1"} {
		note(name, agents.ViaStart, "", now.Add(-time.Duration(i+1)*time.Minute))
		app.Events.Add(events.Event{At: now.Add(-time.Hour), Repo: repo, Kind: events.Approved, Agent: name, PR: 27 + i})
	}

	got, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	// Status, detail line and the "also" lines (joined with "|").
	want := map[string][3]string{
		"octo/late":   {statusKeyCancelled, "Its access key was cancelled at 16:00 UTC · make a new one on Agents, under Access keys", "This also pauses: octo/ci, octo/paused"},
		"octo/ci":     {statusWaiting, "With an access key · last asked at 17:50 UTC", "This also pauses: octo/late, octo/paused"},
		"octo/paused": {statusPaused, "Paused · gets no new tasks", ""},
		"octo/rev":    {statusWaiting, "Cloud agent · started by Mergepace · approved #27 at 17:00 UTC · never takes tasks", ""},
		"octo/both":   {statusWaiting, "Cloud agent · started by Mergepace · approved #28 at 17:00 UTC", ""},
		"laptop-1":    {statusWaiting, "Terminal · approved #29 at 17:00 UTC · never takes tasks", ""},
	}
	// The two launchers aren't tested yet (#2584).
	want["l-both"] = [3]string{statusNotTested, "Press Test to check that it reaches your agent.", ""}
	want["l-rev"] = want["l-both"]
	if len(got) != len(want) {
		t.Fatalf("got %d agents, want %d: %+v", len(got), len(want), got)
	}
	for _, g := range got {
		if w := want[g.Name]; g.Status != w[0] || g.Detail != w[1] || strings.Join(g.Also, "|") != w[2] {
			t.Errorf("%s: got %q %q %q,\nwant %q %q %q", g.Name, g.Status, g.Detail, g.Also, w[0], w[1], w[2])
		}
	}
	if got[0].Name != "octo/late" || got[len(got)-1].Name != "octo/paused" {
		t.Errorf("order: first %s, last %s; want octo/late first and the paused agent last", got[0].Name, got[len(got)-1].Name)
	}
}

// #1493 item 2: Resume saves first, then resumes the launcher. A resume
// that isn't saved leaves the agent paused and its launcher paused; a
// launcher that can't be resumed puts the pause back, so Resume can be
// pressed again.
func TestAgentResumeSavesFirst(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, db := twoRunsOneLauncher(t)
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	app.Settings.CurrentID = func(context.Context, string) (string, string) { return "", "" }
	var pe *pauseErr
	if err := app.setAgentPause(repo, "b1", "octo", false); !errors.As(err, &pe) || pe.code != http.StatusServiceUnavailable {
		t.Fatalf("unsaved resume: %v", err)
	}
	app.Settings.CurrentID = nil
	if app.Settings.For(repo).AgentPaused("b1") == nil || !db.saved["l-a"].Paused {
		t.Fatalf("an unsaved resume: pause %+v, launcher paused %v", app.Settings.For(repo).AgentPaused("b1"), db.saved["l-a"].Paused)
	}
	db.mu.Lock()
	db.down = true
	db.mu.Unlock()
	if err := app.setAgentPause(repo, "b1", "octo", false); !errors.As(err, &pe) || !strings.Contains(pe.msg, "Nothing was resumed") {
		t.Fatalf("launcher can't be resumed: %v", err)
	}
	db.mu.Lock()
	db.down = false
	paused := db.saved["l-a"].Paused
	db.mu.Unlock()
	if p := app.Settings.For(repo).AgentPaused("b1"); p == nil || p.Launcher != "l-a" || !paused {
		t.Fatalf("pause not put back: %+v, launcher paused %v", p, paused)
	}
	if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
		t.Fatal(err)
	}
	if app.Settings.For(repo).AgentPaused("b1") != nil || db.saved["l-a"].Paused {
		t.Fatal("pressing Resume again didn't resume both")
	}
}

// #1493 item 4: two agents of one launcher paused at once, the second
// saved with no launcher (its press found the launcher paused already).
// Resuming the first moves the hold to the second, so the launcher stays
// paused until both are resumed, in either order.
func TestAgentResumeMovesLauncherHold(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	for _, first := range []string{"b1", "r1"} {
		t.Run(first+" first", func(t *testing.T) {
			app, db := twoRunsOneLauncher(t)
			if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
				t.Fatal(err)
			}
			if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) { st.PauseAgent("r1", "hubot", time.Now()) }); err != nil {
				t.Fatal(err)
			}
			second := map[string]string{"b1": "r1", "r1": "b1"}[first]
			if err := app.setAgentPause(repo, first, "octo", false); err != nil {
				t.Fatal(err)
			}
			if !db.saved["l-a"].Paused {
				t.Fatalf("launcher resumed while %s is paused", second)
			}
			if p := app.Settings.For(repo).AgentPaused(second); p == nil || p.Launcher != "l-a" {
				t.Fatalf("%s's pause doesn't hold the launcher: %+v", second, p)
			}
			if err := app.setAgentPause(repo, second, "octo", false); err != nil {
				t.Fatal(err)
			}
			if db.saved["l-a"].Paused {
				t.Fatal("still paused once no paused agent ran from it")
			}
		})
	}
}

// #1493 item 3: the launcher API refuses to resume a launcher a paused
// agent holds, and says what to do; once the agent is resumed, or for a
// launcher paused on its own, it resumes.
func TestLauncherResumeRefusedWhileHeld(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, u, db := launcherServer(t)
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db}
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "pasted", Role: launcher.RoleBuilder, RunsAs: "octo"}
	db.saved["l-b"] = launcher.Launcher{ID: "l-b", Repo: repo, Kind: "pasted", Role: launcher.RoleBuilder, Paused: true}
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()})
	api := strings.TrimSuffix(u, "/launchers")
	if code, body := call(t, "POST", api+"/next", agentToken(t, app, repo), `{"repo":"acme/app","agent":"b1-s-00000000aa"}`); code != http.StatusOK {
		t.Fatalf("next: %d %s", code, body)
	}
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	resume := func(id string) (int, string) {
		return call(t, "POST", u+"/"+id+"/resume", sharedToken, `{"repo":"acme/app"}`)
	}
	code, body := resume("l-a")
	if code != http.StatusConflict || !strings.Contains(body, "This connection is paused because the agent b1 is paused. Resume the agent on Agents.") {
		t.Fatalf("held launcher: %d %s", code, body)
	}
	if !db.saved["l-a"].Paused {
		t.Fatal("resumed a held launcher")
	}
	// Settings that can't be read refuse too.
	app.SettingsReady = func() bool { return false }
	if code, _ := resume("l-b"); code != http.StatusServiceUnavailable || !db.saved["l-b"].Paused {
		t.Fatalf("settings loading: %d", code)
	}
	app.SettingsReady = nil
	if code, body := resume("l-b"); code != http.StatusOK || db.saved["l-b"].Paused {
		t.Fatalf("launcher paused on its own: %d %s", code, body)
	}
	if err := app.setAgentPause(repo, "b1", "octo", false); err != nil {
		t.Fatal(err)
	}
	if db.saved["l-a"].Paused {
		t.Fatal("Resume on the agent didn't resume its launcher")
	}
}

// #1493 item 5: a launcher that couldn't be noted because the agents seen
// had no row for the name is noted on a later call; with a start key, the
// start comes from the key, whatever the name.
func TestNoteAgentLauncherRetries(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, _, db := launcherServer(t)
	ldb := &agentLaunchersDB{fakeLaunchers: db, noRow: true}
	app.Launch.Store = ldb
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()},
		launcher.Start{ID: "s-00000000bb", Repo: repo, LauncherID: "l-b", Role: launcher.RoleBuilder, At: time.Now()})
	ctx := context.Background()
	app.noteAgentLauncher(ctx, repo, "b1-s-00000000aa")
	ldb.mu.Lock()
	ldb.noRow = false
	ldb.mu.Unlock()
	app.noteAgentLauncher(ctx, repo, "b1-s-00000000aa")
	if got := ldb.byAgt["b1"]; got != "l-a" {
		t.Fatalf("b1's launcher %q after the row appeared", got)
	}
	// Recorded: no more writes for that start.
	n := ldb.notes
	app.noteAgentLauncher(ctx, repo, "b1-s-00000000aa")
	if ldb.notes != n {
		t.Fatal("wrote again once recorded")
	}
	// A start key's own start counts, not the name's.
	sk := context.WithValue(ctx, keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000bb"})
	app.noteAgentLauncher(sk, repo, "plain-s-00000000aa")
	if got := ldb.byAgt["plain"]; got != "l-b" {
		t.Fatalf("start key's launcher %q", got)
	}
}

// #1493 item 6: a run of a launcher a pause holds, started before the
// pause and calling under another name with no key, is held too; a run of
// another launcher, or a name with no start, isn't. A start that can't be
// looked up holds the call (fail closed).
func TestHandoutHoldsRunsOfPausedLauncher(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, db := twoRunsOneLauncher(t)
	// The runs' call-ins read the starts in the background: add under the
	// fake's lock.
	db.mu.Lock()
	db.starts = append(db.starts, launcher.Start{ID: "s-00000000cc", Repo: repo, LauncherID: "l-z", Role: launcher.RoleBuilder, At: time.Now()})
	db.mu.Unlock()
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, held := app.handoutHeldBy(ctx, repo, "renamed-s-00000000bb")
	if !held || res.Why != WhyAgentPaused || !strings.Contains(res.Reason, "with the agent b1") {
		t.Fatalf("run of the paused launcher: %v %+v", held, res)
	}
	sk := context.WithValue(ctx, keyClaimsKey{}, agenttoken.Claims{Kind: agenttoken.KindStart, Start: "s-00000000aa"})
	if _, held := app.handoutHeldBy(sk, repo, "no-start-id"); !held {
		t.Fatal("a start key of the paused launcher isn't held")
	}
	for _, free := range []string{"other-s-00000000cc", "unknown-s-00000000dd", "b9"} {
		if res, held := app.handoutHeldBy(ctx, repo, free); held {
			t.Errorf("%s held: %+v", free, res)
		}
	}
	app.Launch.Store = startsDown{app.Launch.Store.(*agentLaunchersDB)}
	if res, held := app.handoutHeldBy(ctx, repo, "fresh-s-00000000ee"); !held || res.Reason != launcherUnreadMsg {
		t.Fatalf("starts can't be read: %v %+v", held, res)
	}
}

// startsDown is agentLaunchersDB whose starts can't be read.
type startsDown struct{ *agentLaunchersDB }

func (startsDown) RecentStarts(context.Context, string, time.Time) ([]launcher.Start, error) {
	return nil, errors.New("database down")
}

// #1493 item 7: a pause saved before pauses kept keys gets the agent's key
// on its next call, so another name on that key is held from then on.
func TestPausedAgentKeyFilledOnCall(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, u, _ := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	if _, _, err := app.Settings.Update(repo, func(st *settings.Settings) { st.PauseAgent("old", "octo", time.Now()) }); err != nil {
		t.Fatal(err)
	}
	key := agentToken(t, app, repo)
	next := func(agent string) string {
		t.Helper()
		_, body := call(t, "POST", api+"/next", key, `{"repo":"acme/app","agent":"`+agent+`"}`)
		return body
	}
	if body := next("renamed"); strings.Contains(body, WhyAgentPaused) {
		t.Fatalf("held before the key is known: %s", body)
	}
	if body := next("old"); !strings.Contains(body, WhyAgentPaused) {
		t.Fatalf("paused agent: %s", body)
	}
	if p := app.Settings.For(repo).AgentPaused("old"); p == nil || p.Key == "" {
		t.Fatalf("key not filled in: %+v", p)
	}
	if body := next("renamed"); !strings.Contains(body, WhyAgentPaused) || !strings.Contains(body, "with the agent old") {
		t.Fatalf("another name on the key: %s", body)
	}
}
