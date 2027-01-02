package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/route"
)

// A claim's event keeps the program its agent runs (#1800), cut to plain
// words, and the history says it with whom the agent works for: "Codex
// (alice) took #12", the name given to next_task beside it in the details.
// A claim with no program, or one that isn't plain words, reads as before.
func TestClaimEventNamesTheAgent(t *testing.T) {
	t.Parallel()
	app := newWebTest(t, withTokens()).App
	at := time.Now()
	for _, l := range []lease.Lease{
		{Repo: "acme/app", Agent: "alice/builder-1", Task: "#12", Program: "Codex", Granted: at},
		{Repo: "acme/app", Agent: "bob/builder-2", Task: "#13", Granted: at},
		{Repo: "acme/app", Agent: "carol/builder-3", Task: "#14", Program: "<b>Codex</b>", Granted: at},
	} {
		app.ClaimEvent("granted", l)
	}
	got := map[string]events.Event{}
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.ClaimGranted {
			got[e.Task] = e
		}
	}
	for task, want := range map[string]struct{ program, text string }{
		"#12": {"Codex", "Codex (alice) took #12"},
		"#13": {"", "Builder took #13"},
		"#14": {"", "Builder took #14"},
	} {
		e := got[task]
		if e.Program != want.program {
			t.Errorf("%s: program %q, want %q", task, e.Program, want.program)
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
// key's keep what its worker said when it confirmed the start (#1800).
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
	starts := &programStarts{starts: map[string]launcher.Start{"s-0a0b0c0d": {ID: "s-0a0b0c0d", Repo: "acme/app", Program: "Claude Code"}}}
	settleBackground(t, app)
	app.Launch.Store = starts
	if got := startProgram(context.Background(), app.Launch.Store, "acme/app", "s-0a0b0c0d"); got != "Claude Code" {
		t.Errorf("start key: %q, want Claude Code", got)
	}
	if got := startProgram(context.Background(), app.Launch.Store, "acme/app", "s-0f0f0f0f"); got != "" {
		t.Errorf("an unknown start: %q, want none", got)
	}
}

// A worker that says which agent it runs when it confirms a start gets it
// saved with the start, cut to plain words; a store that can't save it
// confirms the start as before (#1800).
func TestAckSavesTheWorkersAgent(t *testing.T) {
	t.Parallel()
	s := &programStarts{}
	now := time.Now()
	if _, ok, err := ackStart(context.Background(), s, "s-0a0b0c0d", "n1", "", "", "  Codex ", now); !ok || err != nil || s.saved != "Codex" {
		t.Errorf("ack: %v %v, saved %q; want Codex", ok, err, s.saved)
	}
	s.saved = "-"
	if _, ok, _ := ackStart(context.Background(), s, "s-0a0b0c0d", "n1", "", "", "<script>", now); !ok || s.saved != "-" {
		t.Errorf("a name that isn't plain words: saved %q, want none", s.saved)
	}
	plain := plainAcks{s}
	if _, ok, _ := ackStart(context.Background(), plain, "s-0a0b0c0d", "n1", "", "", "Codex", now); !ok {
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
	starts map[string]launcher.Start
	saved  string
}

func (p *programStarts) Start(_ context.Context, repo, id string) (launcher.Start, bool, error) {
	st, ok := p.starts[id]
	return st, ok, nil
}

func (p *programStarts) AckStart(context.Context, string, string, string, string, time.Time) (launcher.Start, bool, error) {
	return launcher.Start{}, true, nil
}

func (p *programStarts) AckStartAs(_ context.Context, _, _, _, _, program string, _ time.Time) (launcher.Start, bool, error) {
	p.saved = program
	return launcher.Start{Program: program}, true, nil
}

// plainAcks is a start store that can't keep the program.
type plainAcks struct{ WorkerStarts }
