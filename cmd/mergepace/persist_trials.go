package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/store"
)

// Trials of "Mergepace tries changes and keeps what helps"
// (docs/design/learning/README.md, "Data"; #551) are the database's
// (trials), so every server copy goes on with the same trial and a restart
// never starts a second one. Until the database is connected every call
// fails: no trial is open, started or finished.
//
// The runner that uses it (the issues after #551) takes its store from
// learnTrials.

var _ learn.Store = trialsDB{}

type trialsDB struct{ conn func() *store.DB }

// learnTrials is the server's store of trials, on the database conn holds.
func learnTrials(conn func() *store.DB) learn.Store { return trialsDB{conn} }

func (d trialsDB) Open(ctx context.Context, repo string) (learn.Trial, bool, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return learn.Trial{}, false, err
	}
	r, ok, err := db.OpenTrial(ctx, repo)
	return r.Trial, ok, err
}

func (d trialsDB) Start(ctx context.Context, t learn.Trial) (learn.Trial, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return learn.Trial{}, err
	}
	r, err := db.StartTrial(ctx, t)
	return r.Trial, err
}

func (d trialsDB) Finish(ctx context.Context, id int64, state string, why learn.Why, now time.Time) error {
	db, err := connectedDB(d.conn)
	if err != nil {
		return err
	}
	return db.FinishTrial(ctx, id, state, why, now)
}

func (d trialsDB) Results(ctx context.Context, repo string, limit int) ([]learn.Trial, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return nil, err
	}
	rs, err := db.TrialResults(ctx, repo, limit)
	if err != nil {
		return nil, err
	}
	out := make([]learn.Trial, len(rs))
	for i, r := range rs {
		out[i] = r.Trial
	}
	return out, nil
}

func (d trialsDB) TriedSince(ctx context.Context, repo, changeKey string, since time.Time) (bool, error) {
	db, err := connectedDB(d.conn)
	if err != nil {
		return false, err
	}
	return db.TriedSince(ctx, repo, changeKey, since)
}
