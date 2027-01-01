package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// placeOfDecision is where the row id is kept now: "repo:<name>",
// "workspace:<id>", or "" when it is nowhere. It fails the test when the
// row is in more than one place.
func placeOfDecision(t *testing.T, db *DB, id int64) string {
	t.Helper()
	var repo, ws string
	var n int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*), coalesce(max(repo), ''), coalesce(max(workspace_id::text), '')
		FROM decisions WHERE id = $1`, id).Scan(&n, &repo, &ws); err != nil {
		t.Fatal(err)
	}
	switch {
	case n == 0:
		return ""
	case n > 1:
		t.Fatalf("decision %d is in %d places", id, n)
	case ws != "":
		if repo != "" {
			t.Fatalf("decision %d is a workspace's with repo %q", id, repo)
		}
		return "workspace:" + ws
	}
	return "repo:" + repo
}

// #1752: one of a repository's decisions moves to its workspace in one
// transaction, the same row with its words, issue, who and when; moved
// again, struck or gone, it is refused; back, it is the repository's again.
func TestMoveDecision(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	d, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/app", Issue: 7, Text: "Use Postgres", Who: "alex", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}
	at := decisionT0.Add(time.Hour)
	up := decisions.Move{ID: d.ID, Repo: "Acme/App", Workspace: ws.ID, When: at}
	got, err := db.MoveDecision(ctx, up)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != d.ID || got.Repo != "" || got.Workspace != ws.ID || got.Issue != 7 || got.Text != d.Text || got.Who != "alex" || !got.When.Equal(decisionT0) {
		t.Fatalf("moved %+v, from %+v", got, d)
	}
	if p := placeOfDecision(t, db, d.ID); p != "workspace:"+ws.ID {
		t.Fatalf("after the move it is in %q", p)
	}
	if list, _ := db.Decisions(ctx, "acme/app", 10); len(list) != 0 {
		t.Fatalf("the repository still lists %+v", list)
	}
	if list, _ := db.WorkspaceDecisions(ctx, ws.ID, 10); len(list) != 1 || list[0].ID != d.ID {
		t.Fatalf("the workspace lists %+v", list)
	}
	// Moved already: a second press moves nothing.
	if _, err := db.MoveDecision(ctx, up); !errors.Is(err, decisions.ErrGone) {
		t.Fatalf("moved twice: %v, want ErrGone", err)
	}

	back := up
	back.Back = true
	if got, err = db.MoveDecision(ctx, back); err != nil || got.Repo != "acme/app" || got.Workspace != "" || got.Issue != 7 {
		t.Fatalf("back: %+v, %v", got, err)
	}
	if p := placeOfDecision(t, db, d.ID); p != "repo:acme/app" {
		t.Fatalf("after the Undo it is in %q", p)
	}

	// Struck since it was read: refused, and it stays.
	if ok, err := db.StrikeDecision(ctx, "acme/app", d.ID, "octo", at); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := db.MoveDecision(ctx, up); !errors.Is(err, decisions.ErrGone) {
		t.Fatalf("struck: %v, want ErrGone", err)
	}
	// Another repository's, or a workspace that isn't one.
	other, _ := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/web", Text: "Web only", Who: "alex", When: decisionT0})
	if _, err := db.MoveDecision(ctx, decisions.Move{ID: other.ID, Repo: "acme/app", Workspace: ws.ID, When: at}); !errors.Is(err, decisions.ErrGone) {
		t.Fatalf("another repository's: %v, want ErrGone", err)
	}
	for _, id := range []string{"not-a-uuid", "0192f0a0-0000-7000-8000-000000000999"} {
		if _, err := db.MoveDecision(ctx, decisions.Move{ID: other.ID, Repo: "acme/web", Workspace: id, When: at}); !errors.Is(err, workspaces.ErrNotFound) {
			t.Errorf("workspace %q: %v, want ErrNotFound", id, err)
		}
	}
	if p := placeOfDecision(t, db, other.ID); p != "repo:acme/web" {
		t.Fatalf("a refused move moved it to %q", p)
	}
}

// #1752: a move that fails halfway, after the row changed, leaves it where
// it was: never in both places or in neither.
func TestMoveDecisionFailsHalfway(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	d, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/app", Text: "Use Postgres", Who: "alex", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}
	// This test's own copy of the database fails every change of a row's
	// place once the row has changed.
	if _, err := db.pool.Exec(ctx, `CREATE FUNCTION fail_halfway() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'halfway'; END $$;
		CREATE TRIGGER fail_halfway AFTER UPDATE ON decisions FOR EACH ROW EXECUTE FUNCTION fail_halfway();`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveDecision(ctx, decisions.Move{ID: d.ID, Repo: "acme/app", Workspace: ws.ID, When: decisionT0}); err == nil {
		t.Fatal("the move didn't fail")
	}
	if p := placeOfDecision(t, db, d.ID); p != "repo:acme/app" {
		t.Fatalf("after the failure it is in %q", p)
	}
	if list, _ := db.WorkspaceDecisions(ctx, ws.ID, 10); len(list) != 0 {
		t.Fatalf("the workspace got %+v", list)
	}
}

// #1752: a place with decisions.MaxPerRepo decisions standing takes no
// more: the move is refused and nothing standing is deleted. Struck ones
// make room, as for a save.
func TestMoveDecisionFull(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	d, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/app", Text: "Use Postgres", Who: "alex", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO decisions (repo, text, who, created, workspace_id)
		SELECT '', 'd' || g, 'alex', $2::timestamptz, $1::uuid FROM generate_series(1, $3) AS g`, ws.ID, decisionT0, decisions.MaxPerRepo); err != nil {
		t.Fatal(err)
	}
	m := decisions.Move{ID: d.ID, Repo: "acme/app", Workspace: ws.ID, When: decisionT0}
	if _, err := db.MoveDecision(ctx, m); !errors.Is(err, decisions.ErrFull) {
		t.Fatalf("full: %v, want ErrFull", err)
	}
	if p := placeOfDecision(t, db, d.ID); p != "repo:acme/app" {
		t.Fatalf("a refused move moved it to %q", p)
	}
	// One of them struck: there is room, and the struck one goes.
	var struck int64
	if err := db.pool.QueryRow(ctx, `UPDATE decisions SET struck_by = 'octo', struck_at = $2
		WHERE id = (SELECT min(id) FROM decisions WHERE workspace_id = $1::uuid) RETURNING id`, ws.ID, decisionT0).Scan(&struck); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MoveDecision(ctx, m); err != nil {
		t.Fatal(err)
	}
	if p := placeOfDecision(t, db, struck); p != "" {
		t.Fatalf("the struck one is still in %q", p)
	}
	if n, _ := db.CountWorkspaceDecisions(ctx, ws.ID); n != decisions.MaxPerRepo {
		t.Fatalf("%d stand, want %d", n, decisions.MaxPerRepo)
	}
}
