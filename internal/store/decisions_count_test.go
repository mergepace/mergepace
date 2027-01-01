package store

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/decisions"
)

// #1727: the count of a workspace's standing decisions is made in the
// database, so struck ones past any list limit don't hide standing ones.
func TestCountWorkspaceDecisionsStanding(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	other := testLinkedOrg(t, db, "Other", 6001, "zed")

	// Two standing decisions, older than three struck ones.
	for _, text := range []string{"Standing one", "Standing two"} {
		if _, err := db.SaveDecision(ctx, decisions.Decision{Workspace: ws.ID, Text: text, Who: "alex", When: decisionT0}); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"a", "b", "c"} {
		d, err := db.SaveDecision(ctx, decisions.Decision{Workspace: ws.ID, Text: text, Who: "alex", When: decisionT0.Add(1e9 * 3600)})
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := db.StrikeWorkspaceDecision(ctx, ws.ID, d.ID, "alex", decisionT0.Add(1e9*7200)); err != nil || !ok {
			t.Fatalf("strike: %v %v", ok, err)
		}
	}
	if _, err := db.SaveDecision(ctx, decisions.Decision{Workspace: other.ID, Text: "Not ours", Who: "alex", When: decisionT0}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/app", Text: "Repo's", Who: "alex", When: decisionT0}); err != nil {
		t.Fatal(err)
	}

	// A list limited to 3 shows only struck ones; the count still says 2.
	if list, _ := db.WorkspaceDecisions(ctx, ws.ID, 3); decisions.Standing(list) != 0 {
		t.Fatalf("the limited list holds standing ones: %+v", list)
	}
	if n, err := db.CountWorkspaceDecisions(ctx, ws.ID); err != nil || n != 2 {
		t.Fatalf("count = %d, %v, want 2", n, err)
	}
	if n, err := db.CountWorkspaceDecisions(ctx, "not-a-uuid"); err != nil || n != 0 {
		t.Fatalf("bad ID: count = %d, %v, want 0", n, err)
	}
}
