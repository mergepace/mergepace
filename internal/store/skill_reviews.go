package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/levels"
)

// Skills waiting for an admin (#179; docs/design/projects, "Skills:
// references agents follow", "Who changes them"): adding a skill, changing
// its when or roles, or accepting a new version of one is a Needs-you item
// for every admin of the skill's level, "Skill <name> added for <roles> by
// <account>: Keep · Remove", since skill text is instructions agents act
// on. The items are saved (skill_reviews), so a restart or another server
// copy shows the same ones, and each decision goes in the level's audit.

// What happened to a skill that asks for a review.
const (
	SkillAdded    = "added"
	SkillChanged  = "changed"
	SkillAccepted = "accepted"
)

// How an admin decided a review.
const (
	SkillKept    = "kept"
	SkillRemoved = "removed"
)

// MaxSkillReviews is the most open reviews one level keeps: a level lists
// at most agentrules.MaxReferences skills and each has at most one open
// review, so this is room to spare, not a limit people meet.
const MaxSkillReviews = 50

// SkillReview is one skill waiting for an admin of its level: the level
// and where at it, as References takes them (RefLevelRepository and the
// repository, or an organization's or project's RefAt); the skill's name,
// its reference's key (source and address) and roles as they were then;
// what happened (SkillAdded, SkillChanged, SkillAccepted); and who did it
// and when.
type SkillReview struct {
	ID      int64
	Level   string
	At      string
	Name    string
	RefKey  string
	Roles   []string
	Change  string
	By      string
	Made    time.Time
	Decided string // SkillKept or SkillRemoved once decided, else ""
}

// AskSkillReview saves r as an open review (its ID and Decided are
// ignored; Made is required, from the caller's clock). A level has one open review per skill name: a later change to
// the same skill replaces the open one, so the item says what happened
// last. Past MaxSkillReviews open at the level, the oldest are dropped.
func (db *DB) AskSkillReview(ctx context.Context, r SkillReview) error {
	at, _, err := referenceLevel(r.Level, r.At)
	if err != nil {
		return err
	}
	name := strings.ToLower(strings.TrimSpace(r.Name))
	switch {
	case name == "":
		return errors.New("a skill review needs the skill's name")
	case r.Change != SkillAdded && r.Change != SkillChanged && r.Change != SkillAccepted:
		return fmt.Errorf("unknown skill change %q", r.Change)
	case r.Made.IsZero():
		return errors.New("a skill review needs the time it was made (the server's clock)")
	}
	roles := r.Roles
	if roles == nil {
		roles = []string{}
	}
	made := r.Made.UTC()
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO skill_reviews (level, repo, name, ref_key, roles, change, by_login, made_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (repo, level, name) WHERE decided_at IS NULL
			DO UPDATE SET ref_key = EXCLUDED.ref_key, roles = EXCLUDED.roles, change = EXCLUDED.change,
				by_login = EXCLUDED.by_login, made_at = EXCLUDED.made_at`,
			r.Level, at, name, r.RefKey, roles, r.Change, strings.TrimSpace(r.By), made); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM skill_reviews WHERE id IN (
			SELECT id FROM skill_reviews WHERE level = $1 AND repo = $2 AND decided_at IS NULL
			ORDER BY made_at DESC, id DESC OFFSET $3)`, r.Level, at, MaxSkillReviews)
		return err
	})
}

// SkillReviews are the open reviews of one level, newest first.
func (db *DB) SkillReviews(ctx context.Context, level, at string) ([]SkillReview, error) {
	at, _, err := referenceLevel(level, at)
	if err != nil {
		return nil, err
	}
	rows, err := db.pool.Query(ctx, `SELECT id, level, repo, name, ref_key, roles, change, by_login, made_at
		FROM skill_reviews WHERE level = $1 AND repo = $2 AND decided_at IS NULL
		ORDER BY made_at DESC, id DESC LIMIT $3`, level, at, MaxSkillReviews)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SkillReview, error) {
		var r SkillReview
		err := row.Scan(&r.ID, &r.Level, &r.At, &r.Name, &r.RefKey, &r.Roles, &r.Change, &r.By, &r.Made)
		r.Made = r.Made.UTC()
		return r, err
	})
}

// AuditSkillKept and AuditSkillRemoved are the audit's "what" for a
// review an admin decided (DecideSkillReview).
const (
	AuditSkillKept    = "skill kept"
	AuditSkillRemoved = "skill removed"
)

// DecideSkillReview closes the open review id of the level (level, at)
// with decision (SkillKept or SkillRemoved), by who, and puts the decision
// in the audit of levelRef, in one transaction. It reports false, changing
// nothing, when no such review is open there any more (someone decided it
// meanwhile, or a later change replaced it). Removing the skill itself is
// the caller's save of the level's references; this only closes the item.
func (db *DB) DecideSkillReview(ctx context.Context, level, at string, id int64, decision string, by Who, levelRef levels.Ref, now time.Time) (SkillReview, bool, error) {
	if err := by.check(); err != nil {
		return SkillReview{}, false, err
	}
	if err := checkLevel(levelRef); err != nil {
		return SkillReview{}, false, err
	}
	what := AuditSkillKept
	switch decision {
	case SkillKept:
	case SkillRemoved:
		what = AuditSkillRemoved
	default:
		return SkillReview{}, false, fmt.Errorf("unknown skill decision %q", decision)
	}
	at, _, err := referenceLevel(level, at)
	if err != nil {
		return SkillReview{}, false, err
	}
	var out SkillReview
	done := false
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE skill_reviews SET decided_at = $4, decided_by = $5, decision = $6
			WHERE id = $1 AND level = $2 AND repo = $3 AND decided_at IS NULL
			RETURNING id, level, repo, name, ref_key, roles, change, by_login, made_at`,
			id, level, at, now.UTC(), by.Login, decision).
			Scan(&out.ID, &out.Level, &out.At, &out.Name, &out.RefKey, &out.Roles, &out.Change, &out.By, &out.Made)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out.Made, out.Decided = out.Made.UTC(), decision
		if err := addAudit(ctx, tx, by, storedRef(levelRef), what, SkillDecidedSummary(out, decision)); err != nil {
			return err
		}
		done = true
		return nil
	})
	if err != nil {
		return SkillReview{}, false, err
	}
	return out, done, nil
}

// SkillDecidedSummary is the audit line of a decided review: "Kept the
// skill systematic-debugging (added by octo)."
func SkillDecidedSummary(r SkillReview, decision string) string {
	verb := "Kept"
	if decision == SkillRemoved {
		verb = "Removed"
	}
	by := ""
	if r.By != "" {
		by = " by " + r.By
	}
	return fmt.Sprintf("%s the skill %s (%s%s).", verb, r.Name, r.Change, by)
}
