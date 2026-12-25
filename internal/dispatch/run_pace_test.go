package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
)

// A run that couldn't read the repository's facts from the git host is a
// warning (it is already shown as a hold); any other failure stays an error.
func TestLogRunErrFactsUnreadIsAWarning(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"facts unread", fmt.Errorf("Couldn't read the facts of a/b: %w", &FactsUnreadError{Err: errors.New("rate limited")}), "level=WARN"},
		{"other failure", errors.New("database is down"), "level=ERROR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.runner.logRunErr(context.Background(), "a/b", c.err)
			if got := h.logs.String(); !strings.Contains(got, c.want) {
				t.Fatalf("log %q: want %s", got, c.want)
			}
		})
	}
}

// Run marks an unreadable-facts failure so launch can tell it apart.
func TestRunFactsUnreadIsMarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.runner.RepoFacts = func(context.Context, string) (RepoFacts, error) { return RepoFacts{}, errors.New("timeout") }
	err := h.runner.Run(context.Background(), "acme/app")
	var u *FactsUnreadError
	if !errors.As(err, &u) {
		t.Fatalf("Run: %v, want a FactsUnreadError", err)
	}
}
