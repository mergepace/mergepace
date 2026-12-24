package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
)

// Only the operators' logins who signed in are listed: by a running
// sign-in or by opening a repository, never anyone else.
func TestOperatorPeople(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	for _, row := range []struct {
		id      string
		user    int64
		login   string
		expires time.Time
	}{
		{"a", 1, "Octo", opNow.Add(time.Hour)},
		{"b", 2, "hub", opNow.Add(-time.Hour)}, // ended
		{"c", 3, "stranger", opNow.Add(time.Hour)},
	} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ($1, $2, $3, '\x00', $4, $5)`,
			row.id, row.user, row.login, opNow.Add(-2*time.Hour), row.expires); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SeeRepo(ctx, notify.Viewer{Person: 4, Login: "Lab", Repo: "acme/app", Access: "read", Seen: opNow}); err != nil {
		t.Fatal(err)
	}
	got, err := db.OperatorPeople(ctx, []string{"octo", " HUB ", "lab", ""}, opNow)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 4}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if none, err := db.OperatorPeople(ctx, nil, opNow); err != nil || len(none) != 0 {
		t.Errorf("no logins: %v %v", none, err)
	}
}
