package web

import (
	"testing"
	"time"
)

// #1986: the dispatcher's facts carry which tasks say "For: a person" once
// a pull request could get a fixer, so none is started for it. Here the
// host lists #12 with the line.
func TestRepoFactsTaskForPersonIsRead(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		h.bodies[1] = "Closes #12"
		h.issues = []string{`{"number":12,"title":"Tidy","body":"Paths: docs/a.md\nFor: a person","labels":[{"name":"agent-ready"}]}`}
	})
	f := h.facts(t)
	if len(f.ChangesRequested) != 1 {
		t.Fatalf("changes requested %+v, want #1", f.ChangesRequested)
	}
	if f.TaskForPersonUnread || !f.TaskForPerson["#12"] {
		t.Fatalf("TaskForPerson %v unread %v, want #12 read as for a person", f.TaskForPerson, f.TaskForPersonUnread)
	}
}
