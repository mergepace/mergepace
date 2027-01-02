package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/claudecode"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// A claim's event keeps the program its agent runs and its machine (#1800),
// cut to plain words, and the history says them with whom the agent works
// for: "Codex (alice) took #12", "Codex on build-1 (alice) took #16", the
// name given to next_task beside it in the details.
// A claim with no program, or one that isn't plain words, reads as before.
func TestClaimEventNamesTheAgent(t *testing.T) {
	t.Parallel()
	app := newWebTest(t, withTokens()).App
	at := time.Now()
	for _, l := range []lease.Lease{
		{Repo: "acme/app", Agent: "alice/builder-1", Task: "#12", Program: "Codex", Granted: at},
		{Repo: "acme/app", Agent: "bob/builder-2", Task: "#13", Granted: at},
		{Repo: "acme/app", Agent: "carol/builder-3", Task: "#14", Program: "<b>Codex</b>", Granted: at},
		{Repo: "acme/app", Agent: "alice/builder-4", Task: "#16", Program: "Codex", Machine: "build-1", Granted: at},
		{Repo: "acme/app", Agent: "alice/builder-5", Task: "#17", Program: "Codex", Machine: "a<b", Granted: at},
	} {
		app.ClaimEvent("granted", l)
	}
	got := map[string]events.Event{}
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.ClaimGranted {
			got[e.Task] = e
		}
	}
	for task, want := range map[string]struct{ program, machine, text string }{
		"#12": {"Codex", "", "Codex (alice) took #12"},
		"#13": {"", "", "Builder took #13"},
		"#14": {"", "", "Builder took #14"},
		"#16": {"Codex", "build-1", "Codex on build-1 (alice) took #16"},
		"#17": {"Codex", "", "Codex (alice) took #17"},
	} {
		e := got[task]
		if e.Program != want.program || e.Machine != want.machine {
			t.Errorf("%s: program %q on %q, want %q on %q", task, e.Program, e.Machine, want.program, want.machine)
		}
		if text := eventText(e); text != want.text {
			t.Errorf("%s: %q, want %q", task, text, want.text)
		}
	}
	if hover := eventHover(got["#12"]); !strings.Contains(hover, "alice/builder-1") {
		t.Errorf("details %q, want the agent's own name beside it", hover)
	}
	// A worker's agent name has no login: the key's maker is who it
	// works for.
	e := events.Event{Kind: events.ClaimGranted, Agent: "worker-m1-s-0a0b0c0d", Task: "#15", Program: "Claude Code", Maker: "dana"}
	if text := eventText(e); text != "Claude Code (dana) took #15" {
		t.Errorf("a worker's claim: %q", text)
	}
}

// The connector's claims keep the name its app registered with, and a start
// key's keep what its worker said when it confirmed the start, else the
// agent its connection's kind always starts (#1800).
func TestClaimsTakeTheProgramFromTheSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "alice", ID: 7, App: "Codex"})
	if got := route.ProgramFrom(mcpHolder(ctx)); got != "Codex" {
		t.Errorf("connector: %q, want Codex", got)
	}
	ctx = context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "alice", ID: 7})
	if got := route.ProgramFrom(mcpHolder(ctx)); got != "" {
		t.Errorf("a sign-in from before names were kept: %q, want none", got)
	}

	app := newWebTest(t, withTokens()).App
	starts := &programStarts{starts: map[string]launcher.Start{
		"s-0a0b0c0d": {ID: "s-0a0b0c0d", Repo: "acme/app", Program: "Codex", Machine: "build-1"},
		"s-0a0b0c0e": {ID: "s-0a0b0c0e", Repo: "acme/app"},
		"s-0a0b0c0f": {ID: "s-0a0b0c0f", Repo: "acme/app"},
		"s-0a0b0c10": {ID: "s-0a0b0c10", Repo: "acme/app"},
	}, kinds: map[string]string{"s-0a0b0c0d": claudecode.Name, "s-0a0b0c0e": claudecode.Name, "s-0a0b0c0f": "webhook"}}
	kinds := new(launcher.Registry)
	kinds.Register(&claudecode.Kind{})
	kinds.Register(&launcher.Fake{KindName: "webhook"})
	settleBackground(t, app)
	app.Launch.Store, app.Launch.Kinds = starts, kinds
	kindProgram := func(kind string) string { return agentTitle(kindAgent(app, kind)) }
	for id, want := range map[string]string{
		"s-0a0b0c0d": "Codex on build-1", // what the worker said wins
		"s-0a0b0c0e": "Claude Code on ",  // a Claude Code routine runs Claude Code
		"s-0a0b0c0f": " on ",             // a webhook may start any agent
		"s-0a0b0c10": " on ",             // its connection is gone
		"s-0f0f0f0f": " on ",             // no such start
	} {
		program, machine := startProgram(context.Background(), app.Launch.Store, kindProgram, "acme/app", id)
		if got := program + " on " + machine; got != want {
			t.Errorf("start key of %s: %q, want %q", id, got, want)
		}
	}
	if starts.kindReads != 3 {
		t.Errorf("%d reads of a start's connection, want 3: only when no worker named the agent", starts.kindReads)
	}
}

// A worker that says which agent it runs, and on which machine, when it
// confirms a start gets them saved with the start, cut to plain words; a store that can't save it
// confirms the start as before (#1800).
func TestAckSavesTheWorkersAgent(t *testing.T) {
	t.Parallel()
	s := &programStarts{}
	now := time.Now()
	if _, ok, err := ackStart(context.Background(), s, "s-0a0b0c0d", "n1", "", "", "  Codex ", " build-1", now); !ok || err != nil || s.saved != "Codex on build-1" {
		t.Errorf("ack: %v %v, saved %q; want Codex on build-1", ok, err, s.saved)
	}
	if _, ok, err := ackStart(context.Background(), s, "s-0a0b0c0d", "n1", "", "", "", "build-2", now); !ok || err != nil || s.saved != " on build-2" {
		t.Errorf("ack with a machine alone: %v %v, saved %q; want the machine", ok, err, s.saved)
	}
	s.saved = "-"
	if _, ok, _ := ackStart(context.Background(), s, "s-0a0b0c0d", "n1", "", "", "<script>", "a\nb", now); !ok || s.saved != "-" {
		t.Errorf("a name that isn't plain words: saved %q, want none", s.saved)
	}
	plain := plainAcks{s}
	if _, ok, _ := ackStart(context.Background(), plain, "s-0a0b0c0d", "n1", "", "", "Codex", "build-1", now); !ok {
		t.Error("a store that can't keep the name refused the start")
	}
}

// The pull request Mergepace opens for a hand-off names the agent of the
// task's newest claim when it is known (#1800).
func TestHandoffProgramIsTheNewestClaims(t *testing.T) {
	t.Parallel()
	app := newWebTest(t).App
	settleBackground(t, app)
	if got := handoffProgram(context.Background(), app.TaskClaims, "acme/app", "#5"); got != "" {
		t.Errorf("no claims saved: %q", got)
	}
	app.TaskClaims = func(_ context.Context, repo string, tasks []string) ([]events.Event, error) {
		return []events.Event{{Kind: events.ClaimGranted, Task: "#5", Program: "Codex"}, {Kind: events.ClaimGranted, Task: "#5", Program: "OpenCode"}}, nil
	}
	if got := handoffProgram(context.Background(), app.TaskClaims, "acme/app", "#5"); got != "Codex" {
		t.Errorf("program %q, want the newest claim's", got)
	}
	_, body := app.handoffPullText("acme/app", "#5", "Add the API page", handoffProgram(context.Background(), app.TaskClaims, "acme/app", "#5"))
	if !strings.Contains(body, "Codex finished this task. Mergepace opened the pull request, because the agent can't.") {
		t.Errorf("body %q, want the agent named", body)
	}
}

// programStarts is a start store that keeps the program a confirmed start
// was saved with, and reads starts by ID.
type programStarts struct {
	LauncherStore
	WorkerStarts
	StartReader
	starts    map[string]launcher.Start
	kinds     map[string]string // start ID → its connection's kind
	kindReads int
	saved     string
}

func (p *programStarts) Start(_ context.Context, repo, id string) (launcher.Start, bool, error) {
	st, ok := p.starts[id]
	return st, ok, nil
}

func (p *programStarts) AckStart(context.Context, string, string, string, string, time.Time) (launcher.Start, bool, error) {
	return launcher.Start{}, true, nil
}

func (p *programStarts) StartLauncherKind(_ context.Context, repo, id string) (string, bool, error) {
	p.kindReads++
	kind, ok := p.kinds[id]
	return kind, ok, nil
}

func (p *programStarts) AckStartAs(_ context.Context, _, _, _, _, program, machine string, _ time.Time) (launcher.Start, bool, error) {
	p.saved = program
	if machine != "" {
		p.saved += " on " + machine
	}
	return launcher.Start{Program: program, Machine: machine}, true, nil
}

// plainAcks is a start store that can't keep the program.
type plainAcks struct{ WorkerStarts }

// A worker that names its agent when it confirms a start on
// /api/v1/work/ack gets that name on the claims its start key makes, and a
// start whose worker named none gets none (#1800): the whole path, through
// the handlers, from the ack to the claim's lease and its event.
func TestStartKeyClaimsKeepTheWorkersAgent(t *testing.T) {
	t.Parallel()
	app, srv, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore { return &programAckStarts{stateLaunchers: db} })
	setModeForTest(t, app, "acme/app", settings.ModeFull) // not a new repository: it starts in Watch only (#1612)
	app.WaitLength = 5 * time.Second
	wtok, _ := worker(t, app, "builder")
	kind := workerKind{app}
	for _, c := range []struct{ id, body, task, path, want, machine string }{
		{"s-0000c0de", `,"agent":"Codex","machine":"build-1"`, "#21", "a.go", "Codex", "build-1"},
		{"s-0000c0df", ``, "#22", "b.go", "", ""},
	} {
		req := record(t, db, c.id, "builder", app.Now())
		got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
		waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
		done := make(chan launcher.Outcome, 1)
		go func() {
			out, _ := kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req)
			done <- out
		}()
		if offer, _ := (<-got)["start"].(map[string]any); offer == nil || offer["start_id"] != c.id {
			t.Fatalf("%s: offer %v", c.id, offer)
		}
		code, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"`+c.id+`"`+c.body+`}`)
		if code != http.StatusOK {
			t.Fatalf("%s: ack %d %v", c.id, code, ack)
		}
		<-done
		key, _ := ack["token"].(string)
		agent := "builder-" + c.id
		code, out := post(t, srv.URL+"/api/v1/claim", key, `{"repo":"acme/app","agent":"`+agent+`","task":"`+c.task+`","paths":["`+c.path+`"]}`)
		if code != http.StatusOK {
			t.Fatalf("%s: claim %d %v", c.id, code, out)
		}
		var l *lease.Lease
		for _, a := range app.Router.Leases.Active("acme/app", app.Now()) {
			if a.Task == c.task {
				l = &a
			}
		}
		if l == nil || l.Program != c.want || l.Machine != c.machine {
			t.Fatalf("%s: lease %+v, want program %q on %q", c.id, l, c.want, c.machine)
		}
		// The server turns a granted claim into its event as main wires
		// it (lease.Store.OnEvent → ClaimEvent).
		app.ClaimEvent("granted", *l)
		settleBackground(t, app)
		found := false
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.ClaimGranted && e.Task == c.task {
				found = true
				if e.Program != c.want || e.Machine != c.machine {
					t.Errorf("%s: claim_granted program %q on %q, want %q on %q", c.id, e.Program, e.Machine, c.want, c.machine)
				}
			}
		}
		if !found {
			t.Errorf("%s: no claim_granted event", c.id)
		}
	}
}

// programAckStarts is the waiting-worker start store that also keeps the
// program a worker confirmed a start with, and reads one start by ID, as
// store.DB does.
type programAckStarts struct{ *stateLaunchers }

func (p *programAckStarts) AckStartAs(ctx context.Context, startID, holder, runID, detail, program, machine string, now time.Time) (launcher.Start, bool, error) {
	st, ok, err := p.AckStart(ctx, startID, holder, runID, detail, now)
	if ok {
		p.each("", startID, func(s *launcher.Start) { s.Program, s.Machine = program, machine })
		st.Program, st.Machine = program, machine
	}
	return st, ok, err
}

func (p *programAckStarts) Start(_ context.Context, repo, id string) (st launcher.Start, ok bool, _ error) {
	p.each(repo, id, func(s *launcher.Start) { st, ok = *s, true })
	return st, ok, nil
}

// A task's page says which agent is writing the change (#1800): "Codex
// (alice) is writing the change" for a claim whose agent runs Codex, the
// same words in the quiet note, and the agent's own name as before when no
// program is known.
func TestTaskPageNamesTheAgent(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	claim := func(task, program string, last time.Time) working {
		return working{Lease: lease.Lease{Repo: "acme/app", Agent: "alice/builder-1", Task: task, Program: program, Granted: last, LastSeen: last}}
	}
	onMachine := claim("#5", "Codex", now)
	onMachine.Machine = "build-1"
	quiet := now.Add(-3 * time.Hour)
	if q := quietText(quiet, now); q == "" {
		t.Fatal("the quiet claims aren't quiet: pick an older time")
	}
	d := liveData{Repo: "acme/app", Working: []working{
		claim("#1", "Codex", now), claim("#2", "Codex", quiet), claim("#3", "", now), claim("#4", "", quiet), onMachine,
	}}
	for task, want := range map[string]string{
		"#1": "Codex (alice) is writing the change",
		"#2": "Codex (alice) is " + quietText(quiet, now),
		"#3": shownName("alice/builder-1") + " is writing the change", // as before
		"#4": shownName("alice/builder-1") + " is " + quietText(quiet, now),
		"#5": "Codex on build-1 (alice) is writing the change",
	} {
		if p := placeTask(d, task, 0, now); p.Note != want {
			t.Errorf("%s: note %q, want %q", task, p.Note, want)
		}
	}
}
