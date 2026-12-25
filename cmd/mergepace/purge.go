package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// purgeEvery is about how often the server copy running the purge
// removes the projects deleted more than 30 days ago
// (store.DeleteOldProjects).
const purgeEvery = time.Hour

// maxPurgeRounds caps the calls of one run (each handles at most 500
// projects), so a long backlog is spread over runs instead of holding the
// database.
const maxPurgeRounds = 20

// projectPurger is the store's DeleteOldProjects: it reports how many it
// removed (0 when nothing is left) and the ones that failed, leaving out
// those in skip.
type projectPurger interface {
	DeleteOldProjects(ctx context.Context, skip []string) (int64, []store.PurgeFailure, error)
}

// orgLevelPurger is the store's DeleteUninstalledOrgs: it deletes the
// own settings of organizations uninstalled more than 30 days before now
// whose data was deleted since, and reports how many (0 when none is
// left). The database (*store.DB) is one; a projectPurger that isn't
// purges projects only.
type orgLevelPurger interface {
	DeleteUninstalledOrgs(ctx context.Context, now time.Time) (int64, error)
}

// projectPurge removes deleted projects past their 30 days, now and then,
// and the settings of organizations uninstalled more than 30 days ago.
// It runs on one server copy at a time (jobPurge, #920). Should two ever
// run it at once, each call still skips the projects another copy is
// removing.
type projectPurge struct {
	db  func() projectPurger // nil while the database isn't open
	now func() time.Time
	log *slog.Logger
}

func newProjectPurge(db func() projectPurger, log *slog.Logger) projectPurge {
	return projectPurge{db: db, now: time.Now, log: log}
}

// orgDeleteEvery is about how often the server copy running it starts the
// batches that delete organizations' data when due (web.DeleteOrgsDue), so
// the data of an organization whose app was uninstalled everywhere goes
// 30 days later even when nobody opens a page and no delivery comes.
const orgDeleteEvery = 5 * time.Minute

// once calls DeleteOldProjects until it reports 0 and no failures, at most
// maxPurgeRounds times, and reports how many it removed. A project that
// fails is logged and skipped for the rest of the run, so it doesn't hold
// up the others; the next run tries it again.
func (p projectPurge) once(ctx context.Context) int64 {
	db := p.db()
	if db == nil {
		return 0
	}
	var total int64
	var skip []string
	for range maxPurgeRounds {
		n, failed, err := db.DeleteOldProjects(ctx, skip)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("removing projects deleted more than 30 days ago failed; trying again at the next run", "err", err)
			}
			break
		}
		for _, f := range failed {
			p.log.Warn("couldn't remove a project deleted more than 30 days ago; went on with the others and will try it again at the next run. If this keeps happening, look for this project in the database's log",
				"project", f.Name, "id", f.ID, "err", f.Err)
			skip = append(skip, f.ID)
		}
		total += n
		if n == 0 && len(failed) == 0 {
			break
		}
	}
	if total > 0 {
		p.log.Info("removed projects deleted more than 30 days ago", "count", total)
	}
	if op, ok := db.(orgLevelPurger); ok {
		p.orgLevels(ctx, op)
	}
	return total
}

// orgLevels calls DeleteUninstalledOrgs until it reports 0, at most
// maxPurgeRounds times, and reports how many organizations' settings it
// deleted.
func (p projectPurge) orgLevels(ctx context.Context, db orgLevelPurger) int64 {
	now := time.Now
	if p.now != nil {
		now = p.now
	}
	var total int64
	for range maxPurgeRounds {
		n, err := db.DeleteUninstalledOrgs(ctx, now())
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("deleting the settings of organizations uninstalled more than 30 days ago failed; trying again at the next run", "err", err)
			}
			break
		}
		total += n
		if n == 0 {
			break
		}
	}
	if total > 0 {
		p.log.Info("deleted the settings of organizations uninstalled more than 30 days ago", "count", total)
	}
	return total
}
