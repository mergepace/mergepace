package store

import "testing"

// Each DB keeps its own lock state, rename slots and recheck kick: nothing is
// shared between two DB values, and asking twice gives the same one.
func TestDBKeepsItsOwnState(t *testing.T) {
	t.Parallel()
	a, b := &DB{}, &DB{}
	first := a.lockState()
	if again := a.lockState(); first != again || first == b.lockState() {
		t.Fatal("lock state is not one per DB")
	}
	if cap(a.slots()) != maxRenameConns {
		t.Fatalf("slots hold %d, want %d", cap(a.slots()), maxRenameConns)
	}
	a.slots() <- struct{}{}
	if len(a.slots()) != 1 || len(b.slots()) != 0 {
		t.Fatal("rename slots are shared between DB values")
	}
	kicked := 0
	a.OnRechecks(func() { kicked++ })
	a.rechecksQueued()
	b.rechecksQueued()
	if kicked != 1 {
		t.Fatalf("kicked %d times, want 1", kicked)
	}
}
