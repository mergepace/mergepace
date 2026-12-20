package web

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// #132: an agent's pull request whose description says "After: #129" is in
// the dispatcher's facts as waiting while #129 is open, and leaves them once
// it is closed; a pull request without the line never waits. The prerequisite
// is read once, however many runs follow.
func TestRepoFactsPullWaitsForTask(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	// The list carries each description, as GitHub's does.
	withBody := func(n int, head, body string) string {
		return strings.Replace(agentPull(n, head, -time.Hour), `"user":`, `"body":`+strconv.Quote(body)+`,"user":`, 1)
	}
	h.set(func() {
		h.pulls = []string{withBody(1, "h1", "Part of #103\nAfter: #129\n"), withBody(2, "h2", "Part of #104")}
		h.extra["/repos/acme/app/issues/129"] = `{"number":129,"state":"open"}`
	})
	f := h.facts(t)
	if got := f.AfterPRs[1]; got != "#129" || len(f.AfterPRs) != 1 {
		t.Fatalf("waiting pulls %v, want only #1 waiting for #129", f.AfterPRs)
	}
	h.facts(t)
	if n := h.read("/repos/acme/app/issues/129"); n != 1 {
		t.Fatalf("#129 read %d times over two runs, want 1", n)
	}

	h.set(func() { h.extra["/repos/acme/app/issues/129"] = `{"number":129,"state":"closed"}` })
	h.clock = func() time.Time { return dispatchNow.Add(time.Hour) }
	h.app.Now, h.app.Router.Now = h.clock, h.clock
	if f = h.facts(t); len(f.AfterPRs) != 0 {
		t.Fatalf("waiting pulls %v once #129 is closed", f.AfterPRs)
	}

	// An unreadable prerequisite keeps it waiting (fail closed).
	h.set(func() { h.pulls[0] = withBody(1, "h1", "After: #555") })
	h.clock = func() time.Time { return dispatchNow.Add(2 * time.Hour) }
	h.app.Now, h.app.Router.Now = h.clock, h.clock
	if f = h.facts(t); f.AfterPRs[1] == "" {
		t.Fatalf("waiting pulls %v, want #1 to wait for #555 it can't read", f.AfterPRs)
	}
}
