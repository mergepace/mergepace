package web

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #1493 item 8: agents that only share the launcher are "Also stops new
// runs of", not "This also pauses", and each such line, and what still
// runs, is its own line on the page.
func TestAgentsPageAlsoLines(t *testing.T) {
	t.Parallel()

	const repo = "acme/app"
	app, u, db := launcherServer(t)
	api := strings.TrimSuffix(u, "/launchers")
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db}
	app.Launch.Kinds.Register(stillKind{&launcher.Fake{KindName: "still"}})
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "still", Role: launcher.RoleBuilder, RunsAs: "octo"}
	db.starts = append(db.starts,
		launcher.Start{ID: "s-00000000aa", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()},
		launcher.Start{ID: "s-00000000bb", Repo: repo, LauncherID: "l-a", Role: launcher.RoleBuilder, At: time.Now()})
	key := agentToken(t, app, repo)
	for _, a := range []struct{ tok, name string }{{key, "b1-s-00000000aa"}, {agentToken(t, app, repo), "r1-s-00000000bb"}, {key, "b2"}} {
		if code, body := call(t, "POST", api+"/next", a.tok, `{"repo":"acme/app","agent":"`+a.name+`"}`); code != http.StatusOK {
			t.Fatalf("next for %s: %d %s", a.name, code, body)
		}
	}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := get(t, http.DefaultClient, site+"/r/acme/app/team")
	for _, want := range []string{`<div class="hint">This also pauses: b2</div>`, `<div class="hint">Also stops new runs of: r1</div>`, `<div class="hint">Also stops new runs of: b1</div>`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, " · This also pauses") || strings.Contains(body, "This also pauses: b2, r1") {
		t.Error("the also line is joined to the detail, or lists a launcher-only agent as paused")
	}
	if err := app.setAgentPause(repo, "b1", "octo", true); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, http.DefaultClient, site+"/r/acme/app/team?open=paused-agents")
	if !strings.Contains(body, `its connection starts no new runs here</div><div class="hint">Its own timer still runs.</div>`) {
		t.Errorf("paused row's lines:\n%s", body)
	}
}

func TestAgentsOneRowPerMachineWithSlots(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	store := app.SeenAgents.Store
	// The worker launchers that last started each slot: their task sizes.
	db.saved["w-1"] = launcher.Launcher{ID: "w-1", Repo: repo, Kind: launcher.KindWorker, Role: launcher.RoleBuilder, Tier: "strong"}
	db.saved["w-2"] = launcher.Launcher{ID: "w-2", Repo: repo, Kind: launcher.KindWorker, Role: launcher.RoleReviewer}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/builder": "w-1", "octo/reviewer": "w-2"}}
	// The builder slot is busy, the reviewer slot waits.
	if _, err := app.Router.Leases.Grant(repo, "octo/builder", "#12", []string{"a.go"}, 2*time.Hour, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Two keys set up together (one machine): a builder and a reviewer.
	for _, k := range []struct{ role, agent string }{{"builder", "octo/builder"}, {"reviewer", "octo/reviewer"}} {
		_, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: repo}}, k.role, "octo", 1, "group-1", now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.NoteAgent(context.Background(), repo, agents.Agent{Name: k.agent, Via: agents.ViaKey, KeyID: c.Nonce, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	// An agent on its own.
	if _, err := store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/solo", Via: agents.ViaConnector, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	st, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]agentRow, len(st))
	for i, a := range st {
		rows[i] = agentRow{Name: a.Name, Status: a.Status, Slot: slotText(a.Role, a.Tier)}
	}
	groups := groupAgents(st, rows)
	if len(groups) != 3 {
		t.Fatalf("groups = %+v, want Builders, Reviewers and Other", groups)
	}
	titles := []string{groups[0].Title, groups[1].Title, groups[2].Title}
	if !slices.Equal(titles, []string{"Builders", "Reviewers", "Other"}) {
		t.Fatalf("titles = %v", titles)
	}
	machine := agentGroup{Rows: append(slices.Clone(groups[0].Rows), groups[1].Rows...)}
	alone := groups[2]
	if len(machine.Rows) != 2 {
		t.Fatalf("machine = %+v, want 2 slots", machine)
	}
	slots, status := map[string]string{}, map[string]string{}
	for _, r := range machine.Rows {
		slots[r.Name], status[r.Name] = r.Slot, r.Status
	}
	if slots["octo/builder"] != "builder · strong" || slots["octo/reviewer"] != "reviewer · standard" {
		t.Errorf("slots = %v, want each slot's role and tier", slots)
	}
	if status["octo/builder"] != statusWorking || status["octo/reviewer"] != statusWaiting {
		t.Errorf("status = %v, want the builder busy and the reviewer waiting", status)
	}
	if len(alone.Rows) != 1 || alone.Rows[0].Name != "octo/solo" {
		t.Errorf("alone = %+v", alone)
	}
}

func TestGroupAgentsLauncherRow(t *testing.T) {
	t.Parallel()

	st := []agentStatus{
		{Name: "a", Launcher: "l1", LauncherName: "Webhook", Role: "builder", Tier: "strong"},
		{Name: "b", Launcher: "l1", LauncherName: "Webhook", Role: "reviewer", Tier: "strong"},
		{Name: "c", Machine: "m", MachineName: "laptop"},
	}
	rows := []agentRow{{Name: "a", Slot: slotText("builder", "strong")}, {Name: "b"}, {Name: "c"}}
	g := groupAgents(st, rows)
	if len(g) != 3 || g[0].Title != "Builders" || len(g[0].Rows) != 1 || g[0].Rows[0].Slot != "builder · strong" || g[1].Title != "Reviewers" || g[2].Title != "Other" || g[2].Rows[0].Name != "c" {
		t.Errorf("groups = %+v", g)
	}
	for _, c := range []struct {
		a    agentStatus
		want string
	}{
		{st[0], "Launcher: Webhook"},
		{st[2], "Machine: laptop"},
		{agentStatus{Connector: true}, "Scheduled task or session"},
		{agentStatus{}, ""},
	} {
		if got := agentWhere(c.a); got != c.want {
			t.Errorf("agentWhere = %q, want %q", got, c.want)
		}
	}
}

// #3149 item 1: agents that came in through the connector without a
// launcher are one group of their own, never under a launcher, wherever
// they fall in the urgent-first order.
func TestGroupAgentsConnectorGroup(t *testing.T) {
	t.Parallel()

	st := []agentStatus{
		{Name: "l-light", Launcher: "l-light", LauncherName: "Webhook", IsLauncher: true, Role: "builder"},
		{Name: "watch", Connector: true},
		{Name: "builder-a", Launcher: "l-light", LauncherName: "Webhook", Role: "builder"},
		{Name: "planner", Connector: true, Role: "planner"},
		{Name: "keyed"},
	}
	rows := make([]agentRow, len(st))
	for i, a := range st {
		rows[i] = agentRow{Name: a.Name}
	}
	g := groupAgents(st, rows)
	names := func(g agentGroup) (out []string) {
		for _, r := range g.Rows {
			out = append(out, r.Name)
		}
		return out
	}
	if len(g) != 3 {
		t.Fatalf("groups = %+v, want Builders, Planner and Other", g)
	}
	if g[0].Title != "Builders" || !slices.Equal(names(g[0]), []string{"l-light", "builder-a"}) {
		t.Errorf("builders = %+v", g[0])
	}
	if g[1].Title != "Planner" || !slices.Equal(names(g[1]), []string{"planner"}) {
		t.Errorf("planner = %+v", g[1])
	}
	if g[2].Title != "Other" || !slices.Equal(names(g[2]), []string{"watch", "keyed"}) {
		t.Errorf("other = %+v", g[2])
	}
}

// #3149 item 2: a launcher's idle runs fold into the row of its current
// run ("Also ran as"); runs working now, paused names and rows on a
// machine keep their own row, and "Also stops new runs of" names only the
// rows still shown.
func TestFoldLauncherRuns(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	in := []agentStatus{
		{Name: "l1", Launcher: "l1", IsLauncher: true, LastSeen: now},
		// Quiet ranks before Waiting: the current run is still the one seen last.
		{Name: "builder-standard", Launcher: "l1", Status: statusQuiet, idle: true, LastSeen: now.Add(-48 * time.Hour), sameLauncher: []string{"builder-a", "builder-old"}},
		{Name: "builder-old", Launcher: "l1", Status: statusQuiet, idle: true, LastSeen: now.Add(-72 * time.Hour), sameLauncher: []string{"builder-a", "builder-standard"}},
		{Name: "builder-a", Launcher: "l1", Status: statusWaiting, idle: true, LastSeen: now.Add(-time.Minute), sameLauncher: []string{"builder-old", "builder-standard"}},
		{Name: "paused-old", Launcher: "l1", Status: statusPaused, Paused: true, idle: true, LastSeen: now.Add(-96 * time.Hour)},
		{Name: "slot", Launcher: "l1", Machine: "m", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour)},
		{Name: "r-1", Launcher: "l2", Status: statusWorking, LastSeen: now.Add(-2 * time.Minute), sameLauncher: []string{"r-2", "r-3"}},
		{Name: "r-2", Launcher: "l2", Status: statusWorking, LastSeen: now.Add(-3 * time.Minute), sameLauncher: []string{"r-1", "r-3"}},
		{Name: "r-3", Launcher: "l2", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour), sameLauncher: []string{"r-1", "r-2"}},
		{Name: "solo", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour)},
	}
	out := foldLauncherRuns(slices.Clone(in))
	launcherLines(out)
	by := map[string]agentStatus{}
	var order []string
	for _, a := range out {
		by[a.Name] = a
		order = append(order, a.Name)
	}
	if want := []string{"l1", "builder-a", "paused-old", "slot", "r-1", "r-2", "solo"}; !slices.Equal(order, want) {
		t.Fatalf("rows = %v, want %v", order, want)
	}
	if got := by["builder-a"]; !slices.Equal(got.RanAs, []string{"builder-old", "builder-standard"}) || len(got.Also) != 0 {
		t.Errorf("current run = %+v, want the older names folded in and no stops-new-runs line", got)
	}
	if got := by["r-1"]; !slices.Equal(got.RanAs, []string{"r-3"}) || !slices.Equal(got.Also, []string{"Also stops new runs of: r-2"}) {
		t.Errorf("first working run = %+v", got)
	}
	if got := by["r-2"]; len(got.RanAs) != 0 || !slices.Equal(got.Also, []string{"Also stops new runs of: r-1"}) {
		t.Errorf("second working run = %+v", got)
	}
	if got := by["paused-old"]; len(got.RanAs) != 0 {
		t.Errorf("paused name = %+v, want its own row", got)
	}
	if got := (agentRow{RanAs: by["builder-a"].RanAs}).RanAsText(); got != "Also ran as: builder-old, builder-standard" {
		t.Errorf("RanAsText = %q", got)
	}
	if got := (agentRow{}).RanAsText(); got != "" {
		t.Errorf("RanAsText with nothing folded = %q", got)
	}

	// The current run's row is as recent as the latest name folded into
	// it, so it doesn't fold under Older while one of them ran lately.
	out = foldLauncherRuns([]agentStatus{
		{Name: "w", Launcher: "l1", Status: statusTestFailed, LastSeen: now.Add(-10 * 24 * time.Hour)},
		{Name: "q", Launcher: "l1", Status: statusQuiet, idle: true, LastSeen: now.Add(-3 * time.Hour)},
	})
	if len(out) != 1 || out[0].Name != "w" || !slices.Equal(out[0].RanAs, []string{"q"}) || !out[0].LastSeen.Equal(now.Add(-3*time.Hour)) || agentOlder(out[0], now) {
		t.Errorf("current run that needs a person = %+v", out)
	}
}

// #3343: the folded names' "This also pauses" names carry over to the kept
// row (each once, never its own name), and once the kept row is paused the
// launcher's idle names stay folded into it instead of coming back with a
// Pause of their own.
func TestFoldLauncherRunsPausesAndPausedLauncher(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	out := foldLauncherRuns([]agentStatus{
		{Name: "a", Launcher: "l1", Status: statusWaiting, idle: true, LastSeen: now, pauses: []string{"k1", "k2"}},
		{Name: "b", Launcher: "l1", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour), pauses: []string{"k2", "k3", "a"}},
	})
	launcherLines(out)
	if len(out) != 1 || !slices.Equal(out[0].Also, []string{"This also pauses: k1, k2, k3"}) {
		t.Errorf("kept row = %+v, want the folded name's key sharers too, once each", out)
	}

	out = foldLauncherRuns([]agentStatus{
		{Name: "a", Launcher: "l1", Status: statusPaused, Paused: true, launcherPaused: true, LastSeen: now},
		{Name: "b", Launcher: "l1", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour), pauses: []string{"k"}},
		{Name: "c", Launcher: "l1", Status: statusWorking, LastSeen: now.Add(-time.Minute)},
		{Name: "d", Launcher: "l2", Status: statusQuiet, idle: true, LastSeen: now.Add(-time.Hour)},
	})
	launcherLines(out)
	var order []string
	for _, a := range out {
		order = append(order, a.Name)
	}
	if !slices.Equal(order, []string{"a", "c", "d"}) || !slices.Equal(out[0].RanAs, []string{"b"}) || len(out[0].Also) != 0 {
		t.Errorf("rows = %v, first = %+v, want b folded into the paused row", order, out[0])
	}
}

// #3149: on the page, a launcher's runs are one row with "Also ran as",
// the connector's agents sit under their own heading, and a paused name
// quiet for over a day is under Older with its Resume.
func TestAgentsPageGroupsRunsAndConnector(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	store := app.SeenAgents.Store
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/builder-a": "l-a", "octo/builder-standard": "l-a"}}
	for _, a := range []agents.Agent{
		{Name: "octo/builder-a", Via: agents.ViaStart, LastSeen: now.Add(-time.Minute)},
		{Name: "octo/builder-standard", Via: agents.ViaStart, LastSeen: now.Add(-30 * time.Hour)},
		{Name: "octo/watch", Via: agents.ViaConnector, LastSeen: now.Add(-2 * time.Minute)},
		{Name: "octo/reviewer", Via: agents.ViaConnector, LastSeen: now.Add(-8 * 24 * time.Hour)},
	} {
		a.FirstSeen = now.Add(-40 * 24 * time.Hour)
		if _, err := store.NoteAgent(context.Background(), repo, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.setAgentPause(repo, "octo/reviewer", "octo", true); err != nil {
		t.Fatal(err)
	}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := get(t, http.DefaultClient, site+"/r/acme/app/team?open=older-agents") // the fold fills when opened (#6055)
	before, after, ok := strings.Cut(body, `<details id="older-agents" open>`)
	if !ok {
		t.Fatalf("no Older:\n%s", body)
	}
	for _, want := range []string{
		`<h3>Builders`,
		`<h3>Other`,
		`<div class="hint">Scheduled task or session</div>`,
		`<div class="hint">Also ran as: octo/builder-standard</div>`,
		`aria-label="Pause octo/builder-a"`,
		`aria-label="Pause octo/watch"`,
	} {
		if !strings.Contains(before, want) {
			t.Errorf("page lacks %q above Older", want)
		}
	}
	if strings.Contains(body, `aria-label="Pause octo/builder-standard"`) {
		t.Error("an older name of the launcher's runs has a row of its own")
	}
	// In order: the launcher's heading, its run, the connector's heading,
	// its agent (never under the launcher's heading).
	at := []int{
		strings.Index(before, `<h3>Builders`),
		strings.Index(before, `aria-label="Pause octo/builder-a"`),
		strings.Index(before, `<h3>Other`),
		strings.Index(before, `aria-label="Pause octo/watch"`),
	}
	if !slices.IsSorted(at) || at[0] < 0 {
		t.Errorf("rows out of their groups: %v\n%s", at, before)
	}
	if !strings.Contains(after, "Older agents (1)") || !strings.Contains(after, `aria-label="Resume octo/reviewer"`) {
		t.Errorf("the paused name quiet for over a day isn't under Older with its Resume:\n%s", after)
	}
}

func TestAgentsPageMachineAndLauncherGroups(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	const repo = "acme/app"
	now := time.Now()
	store := app.SeenAgents.Store
	db.saved["l-a"] = launcher.Launcher{ID: "l-a", Repo: repo, Kind: "made", Role: launcher.RoleBuilder, Tier: "light"}
	app.Launch.Store = &agentLaunchersDB{fakeLaunchers: db, byAgt: map[string]string{"octo/run": "l-a"}}
	// A machine named "laptop" with two slots, and an agent a launcher started.
	for _, k := range []struct{ role, agent string }{{"builder", "octo/mbuilder"}, {"reviewer", "octo/mreviewer"}} {
		_, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: repo}}, k.role, "octo", 1, "group-1", now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.AddNamed(c, "laptop", now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.NoteAgent(context.Background(), repo, agents.Agent{Name: k.agent, Via: agents.ViaKey, KeyID: c.Nonce, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.NoteAgent(context.Background(), repo, agents.Agent{Name: "octo/run", Via: agents.ViaStart, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	_, body := getTeamWarm(t, http.DefaultClient, app, site+"/r/acme/app/team")
	for _, want := range []string{
		`<h3>Builders <span class="hint">· 2 agents · none working; 1 more would help · 1 missing</span></h3>`,
		`<h3>Reviewers</h3>`,
		`<div class="hint">Machine: laptop</div>`,
		`<div class="hint">Launcher`,
		`octo/mbuilder <span class="hint">· builder</span>`,
		`octo/mreviewer <span class="hint">· reviewer</span>`,
		`octo/run <span class="hint">· builder · light</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Each row in a group keeps its own Pause button.
	for _, name := range []string{"octo/mbuilder", "octo/mreviewer", "octo/run"} {
		if !strings.Contains(body, `aria-label="Pause `+name+`"`) {
			t.Errorf("no Pause button for %s", name)
		}
	}
}

// #1572 item 6: a machine's slot no launcher started shows the task size
// its key's last wait on this copy served (the strongest), and none when
// no wait was seen here.
func TestAgentsMachineSlotTierFromWaits(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	const repo = "acme/app"
	now := time.Date(2026, 11, 10, 18, 0, 0, 0, time.UTC)
	nonces := map[string]string{}
	for _, name := range []string{"octo/waited", "octo/unseen"} {
		_, c, err := app.Tokens.MakeWorkerInGroup([]agenttoken.Repo{{Name: repo}}, "builder", "octo", 1, "group-1", now.Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := app.Issued.Add(c, now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if _, err := app.SeenAgents.Store.NoteAgent(context.Background(), repo, agents.Agent{Name: name, Via: agents.ViaKey, KeyID: c.Nonce, FirstSeen: now.Add(-time.Hour), LastSeen: now.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		nonces[name] = c.Nonce
	}
	h := &app.hub
	h.mu.Lock()
	h.init()
	h.add(&waiter{key: agenttoken.Claims{Nonce: nonces["octo/waited"], Role: "builder"}, tiers: map[string]bool{"standard": true, "strong": true, "light": true},
		repos: map[string]bool{repo: true}})
	h.mu.Unlock()
	st, err := app.agentStatuses(repo, now)
	if err != nil {
		t.Fatal(err)
	}
	tiers := map[string]string{}
	for _, a := range st {
		if a.Machine == "" {
			t.Errorf("%s isn't on a machine", a.Name)
		}
		tiers[a.Name] = a.Tier
	}
	if tiers["octo/waited"] != "strong" || tiers["octo/unseen"] != "" {
		t.Errorf("tiers = %v, want strong from the wait and none without one", tiers)
	}
}
