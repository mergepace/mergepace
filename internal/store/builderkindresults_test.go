package store

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mergepace/mergepace/internal/stats"
)

// builderPull saves merge pr of repo with its stats_pulls row: merged at
// merged, opened at opened, by agent, changes asked asked times, and its
// task first taken at taken (none when zero).
func builderPull(t *testing.T, db *DB, repo string, pr int, files []string, merged, opened, taken time.Time, agent string, asked int) {
	t.Helper()
	ctx := context.Background()
	if err := db.SaveMergedFiles(ctx, repo, pr, merged, files); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO stats_pulls (repo, pr, task, agent, opened, ended, outcome, changes_asked, computed_at)
		VALUES ($1, $2, '#1', $3, $4, $5, 'merged', $6, $5)`, repo, pr, agent, opened, merged, asked); err != nil {
		t.Fatal(err)
	}
	if !taken.IsZero() {
		if _, err := db.pool.Exec(ctx, `INSERT INTO stats_tasks (repo, task, round, seen, taken, pr, computed_at)
			VALUES ($1, $2, 1, $3, $3, $4, $3)`, repo, "#"+strconv.Itoa(pr), taken, pr); err != nil {
			t.Fatal(err)
		}
	}
}

// A kind's tasks and tasks sent back (#1737): an agent's merges whose files
// the kind's patterns match, "since" when the work started after the kind
// was on, in the last 90 days, the repository's own, in one query whatever
// the number of kinds.
func TestBuilderKindResults(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	on := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	now := on.AddDate(0, 0, 10)
	h := time.Hour
	var none time.Time
	builderPull(t, db, "Acme/App", 1, []string{"db/1.sql"}, on.Add(-24*h), on.Add(-48*h), none, "builder-a", 2)                   // before, sent back
	builderPull(t, db, "acme/app", 2, []string{"db/2.sql", "main.go"}, on.Add(5*h), on.Add(h), on.Add(-h), "builder-b", 0)        // taken before: before
	builderPull(t, db, "acme/app", 3, []string{"db/3.sql"}, on.Add(6*h), on.Add(2*h), none, "builder-a", 0)                       // since
	builderPull(t, db, "acme/app", 4, []string{"/db/4.sql"}, on.Add(7*h), on.Add(3*h), on.Add(3*h), "builder-a", 1)               // since, sent back
	builderPull(t, db, "acme/app", 5, []string{"main.go"}, on.Add(8*h), on.Add(3*h), none, "builder-a", 1)                        // not the kind's
	builderPull(t, db, "acme/app", 6, []string{"db/6.sql"}, on.Add(8*h), on.Add(3*h), none, "", 1)                                // not an agent's
	builderPull(t, db, "acme/app", 7, []string{"db/7.sql"}, now.AddDate(0, 0, -91), now.AddDate(0, 0, -92), none, "builder-a", 1) // too old
	builderPull(t, db, "acme/other", 8, []string{"db/8.sql"}, on.Add(8*h), on.Add(3*h), none, "builder-a", 1)                     // another repository
	if err := db.SaveMergedFiles(ctx, "acme/app", 9, on.Add(9*h), []string{"db/9.sql"}); err != nil {                             // no row of its pull request
		t.Fatal(err)
	}

	kinds := []stats.BuilderKind{
		{Name: "Database", Files: []string{"**/*.sql"}, OnSince: on},
		{Name: "Unknown since", Files: []string{"**/*.sql"}},
		{Name: "Labels only"},
	}
	got, err := db.BuilderKindResults(ctx, "ACME/app", kinds, now)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]stats.BuilderKindResult{
		"database":      {Before: stats.BuilderSide{Tasks: 2, SentBack: 1}, Since: stats.BuilderSide{Tasks: 2, SentBack: 1}, Known: true},
		"unknown since": {Before: stats.BuilderSide{Tasks: 4, SentBack: 2}},
		"labels only":   {},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %+v, want %+v", k, got[k], w)
		}
	}
	if _, err := db.BuilderKindResults(ctx, " ", kinds, now); err == nil {
		t.Error("counted with no repository")
	}

	// The same number of statements for one kind as for eight.
	cfg := db.pool.p.Config()
	n := &queryCounter{}
	cfg.ConnConfig.Tracer = n
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	counted := &DB{pool: poolRef{p: pool}}
	count := func(ks []stats.BuilderKind) int64 {
		t.Helper()
		n.n.Store(0)
		if _, err := counted.BuilderKindResults(ctx, "acme/app", ks, now); err != nil {
			t.Fatal(err)
		}
		return n.n.Load()
	}
	one := count(kinds[:1])
	many := make([]stats.BuilderKind, 8)
	for i := range many {
		many[i] = stats.BuilderKind{Name: string(rune('a' + i)), Files: []string{"**/*.sql"}, OnSince: on}
	}
	if eight := count(many); eight != one || one != 1 {
		t.Errorf("one kind took %d statements, eight took %d; want 1 each", one, eight)
	}
}
