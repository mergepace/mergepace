package store

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/testdb"
)

var decisionT0 = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func countDecisions(t *testing.T, db *DB, repo string) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM decisions WHERE repo = $1`, repo).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// fillDecisions adds n standing decisions to repo, the first created
// oldest days before decisionT0 and each next one a minute later.
func fillDecisions(t *testing.T, db *DB, repo string, n, oldest int) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO decisions (repo, text, who, created)
		SELECT $1, 'd' || g, 'alex', $2::timestamptz + g * interval '1 minute' FROM generate_series(1, $3) AS g`,
		repo, decisionT0.AddDate(0, 0, -oldest), n); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionsSaveStrikeList(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	var saved []decisions.Decision
	for i, text := range []string{"Use Postgres", "  Keep the CLI small  ", "Ship on Fridays"} {
		d, err := db.SaveDecision(ctx, decisions.Decision{Repo: "Acme/App", Issue: 10 + i, Text: text, Who: "alex", When: decisionT0.Add(time.Duration(i) * time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		if d.ID == 0 || d.Repo != "acme/app" || d.Text != strings.TrimSpace(text) {
			t.Fatalf("saved %+v", d)
		}
		saved = append(saved, d)
	}
	// Another repository's decision never shows.
	if _, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/web", Text: "other", Who: "a", When: decisionT0}); err != nil {
		t.Fatal(err)
	}

	ok, err := db.StrikeDecision(ctx, "ACME/app", saved[0].ID, "octo", decisionT0.AddDate(0, 0, 1))
	if err != nil || !ok {
		t.Fatalf("strike: %v, %v", ok, err)
	}
	// Striking again, or from another repository, changes nothing.
	if ok, err := db.StrikeDecision(ctx, "acme/app", saved[0].ID, "someone", decisionT0.AddDate(0, 0, 2)); err != nil || ok {
		t.Errorf("strike again: %v, %v", ok, err)
	}
	if ok, err := db.StrikeDecision(ctx, "acme/web", saved[1].ID, "octo", decisionT0); err != nil || ok {
		t.Errorf("strike from another repository: %v, %v", ok, err)
	}

	list, err := db.Decisions(ctx, "acme/app", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("listed %d, want 3", len(list))
	}
	for i, want := range []string{"Ship on Fridays", "Keep the CLI small", "Use Postgres"} {
		if list[i].Text != want {
			t.Errorf("list[%d] = %q, want %q (newest first)", i, list[i].Text, want)
		}
	}
	last := list[2]
	if last.Struck == nil || last.Struck.Who != "octo" || !last.Struck.When.Equal(decisionT0.AddDate(0, 0, 1)) {
		t.Errorf("struck = %+v", last.Struck)
	}
	if last.Label() != "no longer true since 2026-11-28" || last.Who != "alex" || last.Issue != 10 {
		t.Errorf("struck decision = %+v", last)
	}
	if list[0].Struck != nil || list[0].Issue != 12 {
		t.Errorf("newest = %+v", list[0])
	}
	if two, err := db.Decisions(ctx, "acme/app", 2); err != nil || len(two) != 2 || two[0].Text != "Ship on Fridays" {
		t.Errorf("limit 2: %v, %v", two, err)
	}
	if none, err := db.Decisions(ctx, "acme/app", 0); err != nil || none != nil {
		t.Errorf("limit 0: %v, %v", none, err)
	}
}

// DecisionsIn lists the decisions of the repositories it is given
// together, newest first, struck ones included, and never another
// repository's (an organization's Decisions page, #859).
func TestDecisionsIn(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i, d := range []decisions.Decision{
		{Repo: "acme/app", Text: "a1", Who: "alex"},
		{Repo: "acme/secret", Text: "private", Who: "alex"},
		{Repo: "Acme/Web", Text: "w1", Who: "octo"},
		{Repo: "acme/app", Text: "a2", Who: "octo"},
	} {
		d.When = decisionT0.Add(time.Duration(i) * time.Hour)
		if _, err := db.SaveDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	list, err := db.Decisions(ctx, "acme/web", 1)
	if err != nil || len(list) != 1 {
		t.Fatalf("acme/web: %v, %v", list, err)
	}
	if ok, err := db.StrikeDecision(ctx, "acme/web", list[0].ID, "octo", decisionT0.AddDate(0, 0, 1)); err != nil || !ok {
		t.Fatalf("strike: %v, %v", ok, err)
	}
	got, err := db.DecisionsIn(ctx, []string{"ACME/app", " acme/web "}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, d := range got {
		texts = append(texts, d.Repo+":"+d.Text)
	}
	if strings.Join(texts, ",") != "acme/app:a2,acme/web:w1,acme/app:a1" {
		t.Fatalf("listed %v, want acme/app:a2, acme/web:w1, acme/app:a1 (newest first, acme/secret left out)", texts)
	}
	if got[1].Struck == nil || got[1].Struck.Who != "octo" {
		t.Errorf("struck one = %+v", got[1])
	}
	if two, err := db.DecisionsIn(ctx, []string{"acme/app", "acme/web"}, 2); err != nil || len(two) != 2 || two[0].Text != "a2" {
		t.Errorf("limit 2: %v, %v", two, err)
	}
	for name, repos := range map[string][]string{"no repositories": nil, "unknown": {"other/x"}} {
		if none, err := db.DecisionsIn(ctx, repos, 10); err != nil || len(none) != 0 {
			t.Errorf("%s: %v, %v", name, none, err)
		}
	}
	if none, err := db.DecisionsIn(ctx, []string{"acme/app"}, 0); err != nil || none != nil {
		t.Errorf("limit 0: %v, %v", none, err)
	}
}

// Text the decisions rules refuse is refused, never cut, and nothing is
// saved.
func TestSaveDecisionRefuses(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		d    decisions.Decision
		want error
	}{
		{"empty", decisions.Decision{Repo: "o/r", Text: " \n", Who: "a"}, decisions.ErrEmpty},
		{"too long", decisions.Decision{Repo: "o/r", Text: strings.Repeat("a", decisions.MaxText+1), Who: "a"}, decisions.ErrTooLong},
		{"NUL", decisions.Decision{Repo: "o/r", Text: "a\x00b", Who: "a"}, ErrDecisionNUL},
		{"no person", decisions.Decision{Repo: "o/r", Text: "x", Who: " "}, ErrDecisionWho},
		{"no repository", decisions.Decision{Text: "x", Who: "a"}, ErrDecisionWho},
		{"negative issue", decisions.Decision{Repo: "o/r", Issue: -1, Text: "x", Who: "a"}, ErrDecisionWho},
	} {
		if _, err := db.SaveDecision(ctx, c.d); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	if ok, err := db.StrikeDecision(ctx, "o/r", 1, "", decisionT0); !errors.Is(err, ErrDecisionWho) || ok {
		t.Errorf("strike with no person: %v, %v", ok, err)
	}
	if n := countDecisions(t, db, "o/r"); n != 0 {
		t.Errorf("%d saved, want none", n)
	}
	// Exactly the limit, in characters, is kept whole.
	long := strings.Repeat("é", decisions.MaxText)
	d, err := db.SaveDecision(ctx, decisions.Decision{Repo: "o/r", Text: long, Who: "a", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}
	list, err := db.Decisions(ctx, "o/r", 1)
	if err != nil || len(list) != 1 || list[0].Text != long || list[0].ID != d.ID {
		t.Errorf("kept %v, %v", len(list), err)
	}
}

// A save past the cap deletes the oldest standing decision at once; a
// struck one goes before any standing one.
func TestSaveDecisionKeepsTheCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	fillDecisions(t, db, "o/r", decisions.MaxPerRepo, 30)
	if _, err := db.SaveDecision(ctx, decisions.Decision{Repo: "o/r", Text: "newest", Who: "a", When: decisionT0}); err != nil {
		t.Fatal(err)
	}
	if n := countDecisions(t, db, "o/r"); n != decisions.MaxPerRepo {
		t.Fatalf("%d kept, want %d", n, decisions.MaxPerRepo)
	}
	var oldest string
	if err := db.pool.QueryRow(ctx, `SELECT text FROM decisions WHERE repo = 'o/r' ORDER BY created, id LIMIT 1`).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if oldest != "d2" {
		t.Errorf("oldest kept = %q, want d2 (d1 dropped)", oldest)
	}
	// Strike a newer one: the next save drops it rather than d2.
	var id int64
	if err := db.pool.QueryRow(ctx, `SELECT id FROM decisions WHERE repo = 'o/r' AND text = 'd100'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.StrikeDecision(ctx, "o/r", id, "p", decisionT0); err != nil || !ok {
		t.Fatalf("strike: %v, %v", ok, err)
	}
	if _, err := db.SaveDecision(ctx, decisions.Decision{Repo: "o/r", Text: "newer", Who: "a", When: decisionT0.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE repo = 'o/r' AND text IN ('d2', 'd100')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 || countDecisions(t, db, "o/r") != decisions.MaxPerRepo {
		t.Errorf("d2 and d100 left: %d (want only d2), total %d", left, countDecisions(t, db, "o/r"))
	}
}

// The daily cleanup deletes decisions struck more than 400 days ago, trims
// a repository over the cap, and leaves the rest.
func TestCleanDecisions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	save := func(repo, text string, when time.Time) int64 {
		t.Helper()
		d, err := db.SaveDecision(ctx, decisions.Decision{Repo: repo, Text: text, Who: "a", When: when})
		if err != nil {
			t.Fatal(err)
		}
		return d.ID
	}
	old := save("o/a", "struck 401 days ago", decisionT0.AddDate(-2, 0, 0))
	edge := save("o/a", "struck 400 days ago", decisionT0.AddDate(-2, 0, 0))
	save("o/a", "standing for years", decisionT0.AddDate(-3, 0, 0))
	for id, days := range map[int64]int{old: 401, edge: 400} {
		if ok, err := db.StrikeDecision(ctx, "o/a", id, "p", decisionT0.AddDate(0, 0, -days)); err != nil || !ok {
			t.Fatalf("strike: %v, %v", ok, err)
		}
	}
	// Over the cap without a save (rows from before the cap held).
	fillDecisions(t, db, "o/b", decisions.MaxPerRepo+3, 30)

	n, err := db.CleanDecisions(ctx, decisionT0)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("deleted %d, want 4 (1 struck, 3 over the cap)", n)
	}
	list, err := db.Decisions(ctx, "o/a", 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, d := range list {
		texts = append(texts, d.Text)
	}
	if got := strings.Join(texts, ","); got != "struck 400 days ago,standing for years" {
		t.Errorf("o/a kept %q", got)
	}
	if got := countDecisions(t, db, "o/b"); got != decisions.MaxPerRepo {
		t.Errorf("o/b kept %d, want %d", got, decisions.MaxPerRepo)
	}
	// The newest stay; the oldest went.
	var oldest string
	if err := db.pool.QueryRow(ctx, `SELECT text FROM decisions WHERE repo = 'o/b' ORDER BY created, id LIMIT 1`).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if oldest != "d4" {
		t.Errorf("o/b oldest kept %q, want d4", oldest)
	}
	// Nothing more to do: a second run deletes nothing.
	if n, err := db.CleanDecisions(ctx, decisionT0); err != nil || n != 0 {
		t.Errorf("second run: %d, %v", n, err)
	}
}

// Two server copies running the cleanup at once delete each row once and
// leave exactly the cap.
func TestCleanDecisionsTwoCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db, other := openTest(t, url), openTest(t, url)
	ctx := context.Background()
	fillDecisions(t, db, "o/r", decisions.MaxPerRepo+20, 30)
	var wg sync.WaitGroup
	got := make([]int64, 2)
	errs := make([]error, 2)
	for i, c := range []*DB{db, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = c.CleanDecisions(ctx, decisionT0)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got[0]+got[1] != 20 {
		t.Errorf("deleted %d and %d, want 20 in all", got[0], got[1])
	}
	if n := countDecisions(t, db, "o/r"); n != decisions.MaxPerRepo {
		t.Errorf("kept %d, want %d", n, decisions.MaxPerRepo)
	}
}

// "Delete this account's data" takes its repositories' decisions and
// leaves other organizations' alone.
func TestDeleteOrgDecisions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for _, repo := range []string{"Acme/app", "acme/web", "acme-two/app"} {
		if _, err := db.SaveDecision(ctx, decisions.Decision{Repo: repo, Text: "x", Who: "a", When: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	for range 200 {
		d, _, err := db.DeleteOrgBatch(ctx, now, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Finished.IsZero() {
			break
		}
	}
	if n := countDecisions(t, db, "acme/app") + countDecisions(t, db, "acme/web"); n != 0 {
		t.Errorf("%d of acme's decisions left", n)
	}
	if n := countDecisions(t, db, "acme-two/app"); n != 1 {
		t.Errorf("acme-two's decisions = %d, want 1", n)
	}
}

func suggestion(id int64, text string, created time.Time) DecisionSuggestion {
	return DecisionSuggestion{Repo: "Acme/App", CommentID: id, Issue: 7, Text: text, Author: "octo",
		URL: "https://github.com/acme/app/issues/7#issuecomment-1", Created: created, Updated: created}
}

func openSuggestions(t *testing.T, db *DB) []DecisionSuggestion {
	t.Helper()
	list, err := db.DecisionSuggestions(context.Background(), "acme/app", MaxOpenSuggestions)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A comment's suggestion is listed once, replaced only by a newer one,
// withdrawn, and never listed again once confirmed or dismissed; none of
// it is a decision.
func TestDecisionSuggestions(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	s := suggestion(1, "Use Postgres", decisionT0)
	if err := db.SaveDecisionSuggestion(ctx, s); err != nil {
		t.Fatal(err)
	}
	// The same delivery again, and an older one, change nothing.
	if err := db.SaveDecisionSuggestion(ctx, s); err != nil {
		t.Fatal(err)
	}
	old := s
	old.Text, old.Updated = "Older", decisionT0.Add(-time.Minute)
	if err := db.SaveDecisionSuggestion(ctx, old); err != nil {
		t.Fatal(err)
	}
	if got := openSuggestions(t, db); len(got) != 1 || got[0].Text != "Use Postgres" || got[0].Repo != "acme/app" || got[0].Author != "octo" {
		t.Fatalf("listed %+v", got)
	}
	// An edit replaces it.
	edit := s
	edit.Text, edit.Cut, edit.Updated = "Use Postgres 16", true, decisionT0.Add(time.Minute)
	if err := db.SaveDecisionSuggestion(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if got := openSuggestions(t, db); len(got) != 1 || got[0].Text != "Use Postgres 16" || !got[0].Cut {
		t.Fatalf("after edit %+v", got)
	}
	if countDecisions(t, db, "acme/app") != 0 {
		t.Fatal("a suggestion was recorded as a decision")
	}
	// Withdrawn (edited away), then a newer edit lists it again.
	if err := db.WithdrawDecisionSuggestion(ctx, "acme/app", 1, decisionT0.Add(2*time.Minute), false); err != nil {
		t.Fatal(err)
	}
	if got := openSuggestions(t, db); len(got) != 0 {
		t.Fatalf("withdrawn still listed %+v", got)
	}
	edit.Updated = decisionT0.Add(3 * time.Minute)
	if err := db.SaveDecisionSuggestion(ctx, edit); err != nil {
		t.Fatal(err)
	}
	// Taken once: a second take gets nothing, and no delivery lists it again.
	got, ok, err := db.TakeDecisionSuggestion(ctx, "ACME/app", 1)
	if err != nil || !ok || got.Text != "Use Postgres 16" || got.Issue != 7 {
		t.Fatalf("take: %+v %v %v", got, ok, err)
	}
	if _, ok, err := db.TakeDecisionSuggestion(ctx, "acme/app", 1); err != nil || ok {
		t.Fatalf("second take: %v %v", ok, err)
	}
	edit.Updated = decisionT0.Add(time.Hour)
	if err := db.SaveDecisionSuggestion(ctx, edit); err != nil {
		t.Fatal(err)
	}
	if got := openSuggestions(t, db); len(got) != 0 {
		t.Fatalf("a taken suggestion came back %+v", got)
	}
	// Reopen (recording failed) lists it as it was.
	if err := db.ReopenDecisionSuggestion(ctx, got); err != nil {
		t.Fatal(err)
	}
	if l := openSuggestions(t, db); len(l) != 1 {
		t.Fatalf("reopened: %+v", l)
	}
	// A deleted "Decision:" comment never seen is remembered: its late
	// "created" delivery isn't listed.
	if err := db.WithdrawDecisionSuggestion(ctx, "acme/app", 2, decisionT0, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveDecisionSuggestion(ctx, suggestion(2, "Late", decisionT0)); err != nil {
		t.Fatal(err)
	}
	if l := openSuggestions(t, db); len(l) != 1 || l[0].CommentID != 1 {
		t.Fatalf("a deleted comment was listed: %+v", l)
	}
	// Bad ones are refused.
	for _, bad := range []DecisionSuggestion{suggestion(3, " ", decisionT0), suggestion(0, "x", decisionT0), suggestion(3, "a\x00b", decisionT0), suggestion(3, strings.Repeat("a", decisions.MaxText+1), decisionT0)} {
		if err := db.SaveDecisionSuggestion(ctx, bad); !errors.Is(err, ErrSuggestion) {
			t.Errorf("saved %q: %v", bad.Text, err)
		}
	}
}

// At most MaxOpenSuggestions are listed per repository: the oldest
// comments go.
func TestDecisionSuggestionsCap(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for i := range MaxOpenSuggestions + 2 {
		if err := db.SaveDecisionSuggestion(ctx, suggestion(int64(i+1), "d", decisionT0.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	other := suggestion(1, "other repo", decisionT0)
	other.Repo = "acme/web"
	if err := db.SaveDecisionSuggestion(ctx, other); err != nil {
		t.Fatal(err)
	}
	got := openSuggestions(t, db)
	if len(got) != MaxOpenSuggestions || got[0].CommentID != MaxOpenSuggestions+2 || got[len(got)-1].CommentID != 3 {
		t.Fatalf("kept %d, newest %d, oldest %d", len(got), got[0].CommentID, got[len(got)-1].CommentID)
	}
}
