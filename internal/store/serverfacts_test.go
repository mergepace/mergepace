package store

import (
	"context"
	"testing"
	"time"
)

// A server fact is saved, replaced, read back by another connection (a
// restart or another copy) and cleared.
func TestServerFacts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	read := func() (ServerFact, bool) {
		t.Helper()
		f, ok, err := db.ServerFact(ctx, FactRotationFinished)
		if err != nil {
			t.Fatal(err)
		}
		return f, ok
	}
	if f, ok := read(); ok {
		t.Fatalf("before any save: %+v", f)
	}
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.FixedZone("EST", -5*3600))
	if err := db.SetServerFact(ctx, FactRotationFinished, ServerFact{Value: "MERGEPACE_TOKEN_KEY_OLD", At: at}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetServerFact(ctx, FactRotationFinished, ServerFact{Value: "MERGEPACE_TOKEN_KEY_OLD", Sealed: []byte("marker"), At: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if f, ok := read(); !ok || f.Value != "MERGEPACE_TOKEN_KEY_OLD" || string(f.Sealed) != "marker" || !f.At.Equal(at.Add(time.Hour)) {
		t.Fatalf("after two saves: %+v %v, want the second", f, ok)
	}
	if f, ok, err := db.ServerFact(ctx, "other"); err != nil || ok {
		t.Fatalf("another fact: %+v %v %v", f, ok, err)
	}
	if err := db.SetServerFact(ctx, "agent_off:one", ServerFact{Value: "It closed", At: at}); err != nil {
		t.Fatal(err)
	}
	if all, err := db.ServerFacts(ctx, "agent_off:"); err != nil || len(all) != 1 || all["agent_off:one"].Value != "It closed" {
		t.Fatalf("the facts that start with agent_off: %+v %v", all, err)
	}
	for range 2 { // clearing twice is fine
		if err := db.ClearServerFact(ctx, FactRotationFinished); err != nil {
			t.Fatal(err)
		}
	}
	if f, ok := read(); ok {
		t.Fatalf("after clearing: %+v", f)
	}
}
