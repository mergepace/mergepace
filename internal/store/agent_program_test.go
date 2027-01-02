package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// The program an agent runs is saved with its claim, its claim's event
// and its start (#1800), so a restart or another server copy reads it
// back; it is cut to plain words before it is saved, only a claim's event
// keeps one, and rows without one read as before.
func TestAgentProgramIsSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// The claim.
	claims, err := lease.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := claims.UseBackend(db.Claims(), now); err != nil {
		t.Fatal(err)
	}
	l, err := claims.GrantReserved("acme/app", "alice/b-1", lease.By{Holder: "account:7", Program: "Codex"}, "#12", []string{"a.go"}, time.Hour, now, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok, err := db.Claims().Get(ctx, l.ID); err != nil || !ok || got.Program != "Codex" {
		t.Errorf("claim read back: %+v %v %v, want Codex", got, ok, err)
	}
	if err := db.Claims().Change(ctx, "acme/app", func([]lease.Lease) (lease.Changes, error) {
		bad := l
		bad.ID, bad.Task, bad.Program = "x2", "#13", "<b>Codex</b>"
		return lease.Changes{Put: []lease.Lease{bad}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := db.Claims().Get(ctx, "x2"); got.Program != "" {
		t.Errorf("a program that isn't plain words saved as %q", got.Program)
	}

	// The events: a claim's keeps it, any other kind none.
	err = db.AddEvents(ctx, []events.Event{
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "alice/b-1", Task: "#12", Program: "Codex"},
		{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "bob/b-2", Task: "#14"},
		{At: now, Repo: "acme/app", Kind: events.ClaimReleased, Agent: "alice/b-1", Task: "#12", Program: "Codex"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.TaskClaims(ctx, "acme/app", []string{"#12", "#14"}, 10)
	if err != nil || len(got) != 2 {
		t.Fatalf("task claims: %+v %v", got, err)
	}
	for _, e := range got {
		want := map[string]string{"#12": "Codex", "#14": ""}[e.Task]
		if e.Program != want {
			t.Errorf("claim of %s read back with %q, want %q", e.Task, e.Program, want)
		}
	}
	if first, ok, err := db.FirstTaskClaim(ctx, "acme/app", "#12"); err != nil || !ok || first.Program != "Codex" {
		t.Errorf("first claim: %+v %v %v, want Codex", first, ok, err)
	}
	active, err := db.ClaimsActive(ctx, "acme/app", now, now, nil, 10, 100)
	if err != nil || len(active) != 2 {
		t.Fatalf("active claims: %+v %v", active, err)
	}
	recent, err := db.Events().Recent(ctx, "acme/app", 10, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range recent {
		if want := map[string]string{events.ClaimGranted + "#12": "Codex"}[e.Kind+e.Task]; e.Program != want {
			t.Errorf("%s of %s read back with %q, want %q", e.Kind, e.Task, e.Program, want)
		}
	}

	// The start: what the worker said when it confirmed it.
	for _, id := range []string{"s-a1", "s-a2"} {
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: "builder", Reason: "1 free task", At: now, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
		db.OfferStart(ctx, "acme/app", id, "standard", now)
		db.AnswerStart(ctx, "acme/app", id, "key1", now)
	}
	if st, ok, err := db.AckStartAs(ctx, "s-a1", "key1", "", "", "Claude Code", now); !ok || err != nil || st.Program != "Claude Code" {
		t.Fatalf("ack: %+v %v %v", st, ok, err)
	}
	if _, ok, err := db.AckStart(ctx, "s-a2", "key1", "", "", now); !ok || err != nil {
		t.Fatalf("ack without a program: %v %v", ok, err)
	}
	for id, want := range map[string]string{"s-a1": "Claude Code", "s-a2": ""} {
		if st, ok, err := db.Start(ctx, "acme/app", id); !ok || err != nil || st.Program != want {
			t.Errorf("start %s read back: %+v %v %v, want %q", id, st.Program, ok, err, want)
		}
	}
}

// A start's connection kind is read with the start (#1800): a claim made
// with its key names the agent the kind always starts when no worker said
// which. A start whose connection is gone, or no start, has none.
func TestStartLauncherKind(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	l := testLauncher(t, "l-kind0000001", "acme/app")
	if err := db.AddLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	for id, launcherID := range map[string]string{"s-c1": l.ID, "s-c2": "l-gone0000001"} {
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: launcherID, Role: "builder", Reason: "1 free task", At: now, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
	}
	if kind, ok, err := db.StartLauncherKind(ctx, "Acme/App", "s-c1"); err != nil || !ok || kind != l.Kind {
		t.Errorf("start s-c1: %q %v %v, want %q", kind, ok, err, l.Kind)
	}
	for _, id := range []string{"s-c2", "s-c3"} {
		if kind, ok, err := db.StartLauncherKind(ctx, "acme/app", id); err != nil || ok || kind != "" {
			t.Errorf("start %s: %q %v %v, want none", id, kind, ok, err)
		}
	}
}
