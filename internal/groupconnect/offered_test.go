package groupconnect

import "testing"

func TestOffered(t *testing.T) {
	t.Parallel()
	var none *Handler
	if none.Offered("forge") {
		t.Error("a nil handler offers a host")
	}
	// Without its database and keys the handler is off, so nothing is offered.
	if off := (&Handler{Hosts: []Host{{ID: "forge"}}}); off.Offered("forge") {
		t.Error("a handler that is off offers a host")
	}
}
