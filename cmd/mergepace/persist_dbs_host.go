package main

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// githubCallsDB is the GitHub call counts in the database
// (github.CallStore, #3138). Until the database is connected every call
// fails: counts are kept in memory and saved next time, and the page shows
// this copy's own.
type githubCallsDB struct{ conn func() *store.DB }

var _ github.CallStore = githubCallsDB{}

func (g githubCallsDB) SaveCalls(ctx context.Context, copy string, counts []github.HourCalls, now time.Time) error {
	db := g.conn()
	if db == nil {
		return errNoDB
	}
	rows := make([]store.GitHubCalls, len(counts))
	for i, c := range counts {
		rows[i] = store.GitHubCalls{Installation: c.Installation, Hour: c.Hour, Calls: c.Calls, FromCache: c.FromCache, CachedBy: c.CachedBy, WindowReset: c.WindowReset, WindowCalls: c.WindowCalls}
	}
	return db.SaveGitHubCalls(ctx, copy, rows, now)
}

func (g githubCallsDB) HourCalls(ctx context.Context, installation string, hour, windowReset time.Time, except string) (github.HourCalls, error) {
	db := g.conn()
	if db == nil {
		return github.HourCalls{}, errNoDB
	}
	r, err := db.GitHubCallsHour(ctx, installation, hour, windowReset, except)
	return github.HourCalls{Installation: r.Installation, Hour: r.Hour, Calls: r.Calls, FromCache: r.FromCache, CachedBy: r.CachedBy, WindowReset: r.WindowReset, WindowCalls: r.WindowCalls}, err
}

// githubCacheDB is GitHub's answers kept for conditional requests in the
// database (github.AnswerStore, #3162). Until the database is connected
// every call fails: the client reads GitHub without the stored answers.
type githubCacheDB struct{ conn func() *store.DB }

var _ github.AnswerStore = githubCacheDB{}

func (g githubCacheDB) StoredAnswer(ctx context.Context, api, installation, path string) (string, []byte, bool, error) {
	db := g.conn()
	if db == nil {
		return "", nil, false, errNoDB
	}
	return db.GitHubAnswer(ctx, api, installation, path)
}

func (g githubCacheDB) SaveAnswers(ctx context.Context, put, used []github.StoredAnswer, now time.Time) error {
	db := g.conn()
	if db == nil {
		return errNoDB
	}
	rows := func(in []github.StoredAnswer) []store.GitHubAnswer {
		out := make([]store.GitHubAnswer, len(in))
		for i, a := range in {
			out[i] = store.GitHubAnswer{API: a.API, Installation: a.Installation, Path: a.Path, ETag: a.ETag, Body: a.Body, Saved: a.Saved, Used: a.Used}
		}
		return out
	}
	return db.SaveGitHubAnswers(ctx, rows(put), rows(used), now, store.GitHubCacheBounds{
		Rows: github.StoredAnswersMax, Bytes: github.StoredAnswersBytes, Unused: github.StoredAnswerUnused})
}

// commitFactsDB is the GitHub client's answers about commits in the
// database (github.CommitFacts, #3509): a commit's accounts, whether it has
// a .gitmodules, and a pull request's files and changes at a head. Until
// the database is connected every call fails: the client keeps them in
// memory only, as without a database.
type commitFactsDB struct{ conn func() *store.DB }

var _ github.CommitFacts = commitFactsDB{}

func (c commitFactsDB) CommitFact(ctx context.Context, api, repo, kind, key string, now time.Time) (github.CommitFact, bool, error) {
	db := c.conn()
	if db == nil {
		return github.CommitFact{}, false, errNoDB
	}
	f, ok, err := db.CommitFact(ctx, api, repo, kind, key, now)
	return github.CommitFact{API: f.API, Repo: f.Repo, Kind: f.Kind, Key: f.Key, Body: f.Body, Saved: f.Saved}, ok, err
}

func (c commitFactsDB) SaveCommitFact(ctx context.Context, f github.CommitFact, now time.Time) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveCommitFact(ctx, store.CommitFact{API: f.API, Repo: f.Repo, Kind: f.Kind, Key: f.Key, Body: f.Body, Saved: f.Saved}, now)
}

func (c commitFactsDB) PruneCommitFacts(ctx context.Context, now time.Time) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	return db.PruneCommitFacts(ctx, now, store.CommitFactBounds{
		Rows: github.CommitFactsMax, Bytes: github.CommitFactsBytes, Unused: github.CommitFactUnused})
}

// ciRunsDB is each repository's recent CI runs and jobs in the database
// (github.RunFeed, #3500), under the git host's address, so every server
// copy and a restart share what the workflow run and workflow job events
// told, and the last push to each branch (github.PushFeed, #3895). Until
// the database is connected every call fails: the client reads GitHub as
// without it, and keeps pushes in its own memory.
// alertMarksDB shares each repository's alert changes between server
// copies (github.AlertMarks), keyed by the git host as ciRunsDB.
type alertMarksDB struct {
	conn func() *store.DB
	host string
}

var _ github.AlertMarks = alertMarksDB{}

func (a alertMarksDB) AlertsGen(ctx context.Context, repo string) (int64, error) {
	db := a.conn()
	if db == nil {
		return 0, errNoDB
	}
	return db.AlertsGen(ctx, a.host, repo)
}

func (a alertMarksDB) BumpAlerts(ctx context.Context, repo string) error {
	db := a.conn()
	if db == nil {
		return errNoDB
	}
	return db.BumpAlertsGen(ctx, a.host, repo, time.Now())
}

type ciRunsDB struct {
	conn func() *store.DB
	host string
}

var _ github.PushFeed = ciRunsDB{}

// ciBounds is what ciRunsDB keeps of each repository.
var ciBounds = store.CIBounds{Runs: github.FeedRunsKept, Jobs: github.FeedJobsKept}

func (c ciRunsDB) SaveRuns(ctx context.Context, repo string, runs []github.Run, event bool, at time.Time) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	rows := make([]store.CIRun, 0, len(runs))
	for _, r := range runs {
		row := store.CIRun{ID: r.ID, Attempt: r.RunAttempt, Name: r.Name, Path: r.Path, Branch: r.HeadBranch, SHA: r.HeadSHA,
			Event: r.Event, Status: r.Status, Conclusion: r.Conclusion, URL: r.HTMLURL, Created: r.CreatedAt, Updated: r.UpdatedAt}
		if r.RunStartedAt != nil {
			row.Started = *r.RunStartedAt
		}
		if row.Updated.IsZero() {
			row.Updated = row.Created
		}
		rows = append(rows, row)
	}
	return db.SaveCIRuns(ctx, c.host, repo, rows, event, at, ciBounds)
}

// ranSince says whether a push to branch (the default branch) started a CI
// run at or after since, from the runs kept here (nothing is read from the
// host). A push to any other branch doesn't count. known is false when none
// are kept or the database is off: that can't be told.
func (c ciRunsDB) ranSince(ctx context.Context, repo, branch string, since time.Time) (ran, known bool) {
	runs, err := c.Runs(ctx, repo)
	if err != nil || len(runs) == 0 {
		return false, false
	}
	for _, r := range runs {
		started := r.CreatedAt
		if r.RunStartedAt != nil {
			started = *r.RunStartedAt
		}
		if r.Event == "push" && r.HeadBranch == branch && !started.Before(since) {
			return true, true
		}
	}
	return false, true
}

func (c ciRunsDB) SaveJobs(ctx context.Context, repo string, jobs []github.CIJob, event bool, at time.Time) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	rows := make([]store.CIJob, 0, len(jobs))
	for _, j := range jobs {
		row := store.CIJob{ID: j.ID, RunID: j.RunID, Attempt: j.RunAttempt, Status: j.Status, Conclusion: j.Conclusion, Created: j.CreatedAt, Labels: j.Labels}
		if j.StartedAt != nil {
			row.Started = *j.StartedAt
		}
		if j.CompletedAt != nil {
			row.Completed = *j.CompletedAt
		}
		rows = append(rows, row)
	}
	return db.SaveCIJobs(ctx, c.host, repo, rows, event, at, ciBounds)
}

func (c ciRunsDB) Runs(ctx context.Context, repo string) ([]github.Run, error) {
	db := c.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.CIRuns(ctx, c.host, repo, github.FeedRunsKept)
	if err != nil {
		return nil, err
	}
	out := make([]github.Run, len(rows))
	for i, r := range rows {
		out[i] = github.Run{ID: r.ID, RunAttempt: r.Attempt, Name: r.Name, Path: r.Path, HeadBranch: r.Branch, HeadSHA: r.SHA,
			Event: r.Event, Status: r.Status, Conclusion: r.Conclusion, HTMLURL: r.URL, CreatedAt: r.Created, UpdatedAt: r.Updated}
		if !r.Started.IsZero() {
			started := r.Started
			out[i].RunStartedAt = &started
		}
	}
	return out, nil
}

func (c ciRunsDB) Jobs(ctx context.Context, repo string, runIDs []int64) ([]github.CIJob, error) {
	db := c.conn()
	if db == nil {
		return nil, errNoDB
	}
	rows, err := db.CIJobs(ctx, c.host, repo, runIDs)
	if err != nil {
		return nil, err
	}
	out := make([]github.CIJob, len(rows))
	for i, j := range rows {
		out[i] = github.CIJob{ID: j.ID, RunID: j.RunID, RunAttempt: j.Attempt, Status: j.Status, Conclusion: j.Conclusion, CreatedAt: j.Created, Labels: j.Labels}
		if !j.Started.IsZero() {
			started := j.Started
			out[i].StartedAt = &started
		}
		if !j.Completed.IsZero() {
			completed := j.Completed
			out[i].CompletedAt = &completed
		}
	}
	return out, nil
}

func (c ciRunsDB) LastEvents(ctx context.Context, repo string) (time.Time, time.Time, error) {
	db := c.conn()
	if db == nil {
		return time.Time{}, time.Time{}, errNoDB
	}
	return db.CIEvents(ctx, c.host, repo)
}

// SavePush keeps the last push to repo's branch (#3895), so every server
// copy and a restart know of it.
func (c ciRunsDB) SavePush(ctx context.Context, repo, branch, sha string, at time.Time) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveCIPush(ctx, c.host, repo, branch, sha, at)
}

func (c ciRunsDB) Push(ctx context.Context, repo, branch string) (string, time.Time, error) {
	db := c.conn()
	if db == nil {
		return "", time.Time{}, errNoDB
	}
	return db.CIPush(ctx, c.host, repo, branch)
}

func (c ciRunsDB) DropPush(ctx context.Context, repo, branch, sha string) error {
	db := c.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropCIPush(ctx, c.host, repo, branch, sha)
}
