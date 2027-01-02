package stuck

import (
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
)

// A hold about one pull request names it, so Needs you can list it with that
// pull request's own line (#1810).
func TestHeldAboutAPullRequestNamesIt(t *testing.T) {
	t.Parallel()
	f := Facts{Now: now, Repo: "acme/app",
		Held: []HeldReason{{Why: "Waiting for main.", Since: at(time.Hour), Code: string(dispatch.HeldWaitsForTask), PR: "#103"}}}
	for _, it := range Find(f) {
		if it.Kind == Held && !slices.Equal(it.Refs, []string{"PR #103"}) {
			t.Errorf("refs %v, want [PR #103]", it.Refs)
		}
	}
}

// A hold about a pull request that is too new to list adds no item, and
// must not panic (it once indexed an empty list).
func TestHeldAboutAPullRequestTooNewToList(t *testing.T) {
	t.Parallel()
	f := Facts{Now: now, Repo: "acme/app",
		Held: []HeldReason{{Why: "Waiting for main.", Since: now, Code: string(dispatch.HeldWaitsForTask), PR: "#103"}}}
	for _, it := range Find(f) {
		if it.Kind == Held {
			t.Errorf("listed too early: %+v", it)
		}
	}
}
