package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// quarantineDB is route.QuarantineStore on the database the persister
// holds now; without one each call is an error, and no test is
// quarantined (every failure on main counts, as before).
type quarantineDB struct{ conn func() *store.DB }

var _ route.QuarantineStore = quarantineDB{}

func (d quarantineDB) AddQuarantined(ctx context.Context, q route.QuarantinedTest, most int) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.AddQuarantined(ctx, store.QuarantinedTest{Repo: q.Repo, Test: q.Test, Job: q.Job, SHA: q.SHA, Issue: q.Issue, AddedAt: q.Added}, most)
}

func (d quarantineDB) Quarantined(ctx context.Context, repo string, most int) ([]route.QuarantinedTest, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.Quarantined(ctx, repo, most)
	if err != nil {
		return nil, err
	}
	out := make([]route.QuarantinedTest, 0, len(rows))
	for _, q := range rows {
		out = append(out, route.QuarantinedTest{Repo: q.Repo, Test: q.Test, Job: q.Job, SHA: q.SHA, Issue: q.Issue, Added: q.AddedAt})
	}
	return out, nil
}

func (d quarantineDB) SetQuarantineIssue(ctx context.Context, repo, test string, issue int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SetQuarantineIssue(ctx, repo, test, issue)
}

func (d quarantineDB) Unquarantine(ctx context.Context, repo, test string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.Unquarantine(ctx, repo, test)
}

func (d quarantineDB) SaveFailedTests(ctx context.Context, repo string, attempt int64, tests []string, named bool, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveFailedTests(ctx, repo, attempt, tests, named, at)
}

func (d quarantineDB) FailedTests(ctx context.Context, repo string, attempt int64) ([]string, bool, bool, error) {
	db := d.conn()
	if db == nil {
		return nil, false, false, errNoDB
	}
	return db.FailedTests(ctx, repo, attempt)
}

// taskTextsDB keeps the approved text of tasks in the database
// (route.TaskTextStore, #5319). Until the database is connected every call
// fails: tasks from the git host are held (fail closed), and a webhook's
// label or edit asks to be sent again.
type taskTextsDB struct{ conn func() *store.DB }

func (d taskTextsDB) TaskTexts(ctx context.Context, repo string, tasks []string) (map[string]route.TaskText, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.TaskTexts(ctx, repo, tasks)
	if err != nil {
		return nil, err
	}
	out := make(map[string]route.TaskText, len(rows))
	for task, r := range rows {
		out[task] = route.TaskText{Approved: r.Approved, ApprovedBy: r.ApprovedBy, ApprovedAt: r.ApprovedAt,
			ApprovedHostAt: r.ApprovedHostAt, Held: r.Held, EditedBy: r.EditedBy}
	}
	return out, nil
}

func (d taskTextsDB) SeenTaskTexts(ctx context.Context, repo string, texts map[string]string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SeenTaskTexts(ctx, repo, texts, at)
}

func (d taskTextsDB) ApproveTaskText(ctx context.Context, repo, task, key, by string, at, hostAt time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.ApproveTaskText(ctx, repo, task, key, by, at, hostAt)
}

func (d taskTextsDB) HoldTaskText(ctx context.Context, repo, task, by string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.HoldTaskText(ctx, repo, task, by, at)
}

// taskGiveBacksDB keeps the claims given back per task in the database
// (route.GiveBackStore, #5114). Until the database is connected every call
// fails: nothing new is handed out, and a give-back isn't counted.
type taskGiveBacksDB struct{ conn func() *store.DB }

func (d taskGiveBacksDB) SaveGiveBack(ctx context.Context, repo, task string, g route.GiveBack) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveTaskGiveBack(ctx, repo, task, store.TaskGiveBack{At: g.At, Mark: g.Mark, Why: g.Why})
}

func (d taskGiveBacksDB) GiveBacks(ctx context.Context, repo string, tasks []string) (map[string][]route.GiveBack, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.TaskGiveBacks(ctx, repo, tasks)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]route.GiveBack, len(rows))
	for task, list := range rows {
		gs := make([]route.GiveBack, len(list))
		for i, g := range list {
			gs[i] = route.GiveBack{At: g.At, Mark: g.Mark, Why: g.Why}
		}
		out[task] = gs
	}
	return out, nil
}

func (d taskGiveBacksDB) EndGiveBacks(ctx context.Context, repo, task string, upTo time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndTaskGiveBacks(ctx, repo, task, upTo)
}

// startHoldsDB keeps the tasks held for starts in the database
// (route.StartHoldStore, #5876). Until the database is connected every
// call fails: nothing new is handed out, and no task is held.
type startHoldsDB struct{ conn func() *store.DB }

func (d startHoldsDB) SaveStartHold(ctx context.Context, repo string, h route.StartHold, now time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.SaveStartHold(ctx, repo, store.StartHold{Start: h.Start, Task: h.Task, Until: h.Until}, now)
}

func (d startHoldsDB) StartHolds(ctx context.Context, repo string, now time.Time) ([]route.StartHold, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.StartHolds(ctx, repo, now)
	if err != nil {
		return nil, err
	}
	out := make([]route.StartHold, len(rows))
	for i, h := range rows {
		out[i] = route.StartHold{Start: h.Start, Task: h.Task, Until: h.Until}
	}
	return out, nil
}

func (d startHoldsDB) EndStartHold(ctx context.Context, repo, start string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndStartHold(ctx, repo, start)
}

// taskWaitsDB is route.PRWaitStore on the database the persister holds
// now; without one each call is an error, and no task waits (as before).
type taskWaitsDB struct{ conn func() *store.DB }

func (d taskWaitsDB) SaveTaskWait(ctx context.Context, repo, task string, pr int, file string, at time.Time, keep time.Duration, most int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveTaskWait(ctx, repo, task, pr, file, at, keep, most)
}

func (d taskWaitsDB) TaskWaits(ctx context.Context, repo string, most int) ([]route.PRWait, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.TaskWaits(ctx, repo, most)
	if err != nil {
		return nil, err
	}
	out := make([]route.PRWait, len(rows))
	for i, w := range rows {
		out[i] = route.PRWait{Task: w.Task, PR: w.PR, File: w.File, SavedAt: w.SavedAt, ReservedAt: w.ReservedAt}
	}
	return out, nil
}

func (d taskWaitsDB) EndTaskWaits(ctx context.Context, repo string, pr int, before time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndTaskWaits(ctx, repo, pr, before)
}

func (d taskWaitsDB) EndTaskReservations(ctx context.Context, repo, task string, files []string, through time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndTaskReservations(ctx, repo, task, files, through)
}

// keptPathsDB is route.KeptPathsStore on the database the persister holds
// now; without one each call is an error: nothing is kept, and tasks with
// no Paths line route with none, as before.
type keptPathsDB struct{ conn func() *store.DB }

func (d keptPathsDB) KeepTaskPaths(ctx context.Context, repo, task string, paths []string, by string, at time.Time, most int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.KeepTaskPaths(ctx, repo, task, paths, by, at, most)
}

func (d keptPathsDB) KeptTaskPaths(ctx context.Context, repo string, most int) (map[string][]string, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.KeptTaskPaths(ctx, repo, most)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(rows))
	for _, p := range rows {
		out[p.Task] = p.Paths
	}
	return out, nil
}

func (d keptPathsDB) DropTaskPaths(ctx context.Context, repo string, tasks []string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropTaskPaths(ctx, repo, tasks)
}

// pullWorkflowsDB says which workflow files the kept CI runs show on pull
// requests, so a failing deploy on main starts no fixer (#304).
type pullWorkflowsDB struct {
	conn func() *store.DB
	host string
}

var _ route.PullWorkflowStore = pullWorkflowsDB{}

func (d pullWorkflowsDB) PullWorkflows(ctx context.Context, repo string) ([]string, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.CIPullPaths(ctx, d.host, repo)
}
