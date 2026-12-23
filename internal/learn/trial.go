package learn

import (
	"context"
	"encoding/json"
	"time"
)

// Trial is one trial as it is saved: what changes and to what, where it came
// from, its goal, the seed that picks the sides, and when it runs.
type Trial struct {
	ID        int64
	Repo      string
	ChangeKey string
	Setting   string
	Role      string
	Source    string
	Goal      string
	State     string // trying, watching, kept, dropped, stopped or undone
	Old, New  json.RawMessage
	Seed      uint64
	Started   time.Time
	Ends      time.Time
}

// Store saves trials. The next task implements it on the database; this
// package only names what it needs.
type Store interface {
	// Open returns the repository's open trial, if it has one.
	Open(ctx context.Context, repo string) (Trial, bool, error)
	// Start saves a new trial and returns it with its ID. It fails when the
	// repository already has an open one.
	Start(ctx context.Context, t Trial) (Trial, error)
	// Finish saves how a trial ended and the numbers it was decided on.
	Finish(ctx context.Context, id int64, state string, why Why, now time.Time) error
	// Results lists the repository's trials, newest first, at most limit.
	Results(ctx context.Context, repo string, limit int) ([]Trial, error)
	// TriedSince says whether the change was tried and dropped, stopped or
	// undone since the given time (a change isn't tried again for 90 days).
	TriedSince(ctx context.Context, repo, changeKey string, since time.Time) (bool, error)
}
