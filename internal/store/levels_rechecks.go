package store

// Rechecks after a change, and merge yeses.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// Rechecks after a change (docs/design/projects/README.md, "After a change:
// recheck open pull requests"): every change that can change merge
// decisions queues its scope in level_rechecks in its own transaction, so
// the recheck outlives a restart; levels.Rechecker does it.

// recheckUpsert is the insert of rechecks selected by sel (level_kind,
// level_key, name, version): a row already queued keeps the newer
// version and is queued again now, free to be taken at once.
func recheckUpsert(sel string) string {
	return `INSERT INTO level_rechecks (level_kind, level_key, name, version) ` + sel + `
		ON CONFLICT (level_kind, level_key) DO UPDATE SET version = GREATEST(level_rechecks.version, EXCLUDED.version),
			name = EXCLUDED.name, queued_at = now(), taken_until = NULL`
}

// queueRecheck queues one organization's or repository's recheck, at
// settings version v.
func queueRecheck(ctx context.Context, tx pgx.Tx, kind levels.Kind, key, name string, v int64) error {
	_, err := tx.Exec(ctx, recheckUpsert(`VALUES ($1, $2, $3, $4)`), string(kind), key, name, v)
	return err
}

// queueLevelRecheck queues the recheck of a change saved at level, at
// settings version v: the organization, the repository, or each of the
// project's repositories (at most MaxProjectRepos).
func queueLevelRecheck(ctx context.Context, tx pgx.Tx, level levels.Ref, v int64) error {
	switch level.Kind {
	case levels.Org:
		name := level.Name
		var login string
		err := tx.QueryRow(ctx, `SELECT owner_login FROM host_owners WHERE host || ':' || owner_id = $1`, level.ID).Scan(&login)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if login != "" {
			name = login
		}
		return queueRecheck(ctx, tx, levels.Org, level.ID, name, v)
	case levels.Group:
		// A project holds no settings, but rules for agents copied from it
		// are named after it: its repositories are checked again when its
		// name changes.
		_, err := tx.Exec(ctx, recheckUpsert(`SELECT 'repo', host || ':' || repo_id, repo_name, $2::bigint FROM project_repos WHERE project_id = $1`), level.ID, v)
		return err
	case levels.Repo:
		return queueRecheck(ctx, tx, levels.Repo, level.ID, level.Name, v)
	}
	return fmt.Errorf("store: no recheck for a %s level", level.Kind)
}

// TakeRechecks takes up to limit queued rechecks, oldest first: those
// queued at least age ago that no copy took in the last
// levels.RecheckLease. They are this copy's for levels.RecheckLease; one
// not done by then (RecheckDone) may be taken again, by any copy.
func (db *DB) TakeRechecks(ctx context.Context, age time.Duration, limit int) ([]levels.Recheck, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `UPDATE level_rechecks SET taken_until = now() + make_interval(secs => $3)
		WHERE (level_kind, level_key) IN (
			SELECT level_kind, level_key FROM level_rechecks
			WHERE queued_at <= now() - make_interval(secs => $1) AND (taken_until IS NULL OR taken_until <= now())
			ORDER BY queued_at, level_kind, level_key LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING level_kind, level_key, name, version, queued_at`,
		age.Seconds(), limit, levels.RecheckLease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []levels.Recheck
	for rows.Next() {
		var r levels.Recheck
		var kind string
		if err := rows.Scan(&kind, &r.Key, &r.Name, &r.Version, &r.Queued); err != nil {
			return nil, err
		}
		r.Kind = levels.Kind(kind)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Queued.Before(out[j].Queued) })
	return out, nil
}

// RenewRechecks keeps each of list that is still taken at its version
// taken for another levels.RecheckLease, while this copy is still on it.
// One queued again by a newer change (a new version, free to be taken) is
// left as it is.
func (db *DB) RenewRechecks(ctx context.Context, list []levels.Recheck) error {
	if len(list) == 0 {
		return nil
	}
	kinds := make([]string, len(list))
	keys := make([]string, len(list))
	versions := make([]int64, len(list))
	for i, r := range list {
		kinds[i], keys[i], versions[i] = string(r.Kind), r.Key, r.Version
	}
	_, err := db.pool.Exec(ctx, `UPDATE level_rechecks r SET taken_until = now() + make_interval(secs => $4)
		FROM unnest($1::text[], $2::text[], $3::bigint[]) AS l(kind, key, version)
		WHERE r.level_kind = l.kind AND r.level_key = l.key AND r.version = l.version AND r.taken_until IS NOT NULL`,
		kinds, keys, versions, levels.RecheckLease.Seconds())
	return err
}

// RecheckDone removes r once it was done, unless a change queued it again
// meanwhile at a newer version (then it stays, free to be taken again).
func (db *DB) RecheckDone(ctx context.Context, r levels.Recheck) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks WHERE level_kind = $1 AND level_key = $2 AND version <= $3`,
		string(r.Kind), r.Key, r.Version)
	return err
}

// TryRecheckLock takes the lock of repo's recheck without
// waiting, so only one server copy holds its results and queues its pull
// requests at a time: ok is false, with no error, when another holds it.
func (db *DB) TryRecheckLock(ctx context.Context, repo string) (*RepoLock, bool, error) {
	return db.tryLock(ctx, LoopLockKey("level recheck "+strings.ToLower(repo)))
}

// OnRechecks makes every save of db that queued a recheck call kick after
// it commits (levels.Rechecker.Kick). kick must not wait.
func (db *DB) OnRechecks(kick func()) { db.recheckKick.Store(&kick) }

func (db *DB) rechecksQueued() {
	if f := db.recheckKick.Load(); f != nil {
		(*f)()
	}
}

// Saved "may merge" results (merge_check_yes): the merge rules check saves
// each one before it posts it, so the recheck after a change holds every
// one in scope, whichever copy posted it, also after a restart.

// MergeYes is one saved "may merge" result.
type MergeYes struct {
	Repo     string // owner/name as posted
	PR       int
	Head     string // the commit it was posted on
	Settings string // the chain of settings versions it was decided on ("" without levels)
	Posted   time.Time
}

// SaveMergeYes saves that pull request pr of repo may merge on head,
// decided on settings: it replaces what was saved for pr.
func (db *DB) SaveMergeYes(ctx context.Context, repo string, pr int, head, settings string) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO merge_check_yes (repo_key, pr, repo, head, settings) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repo_key, pr) DO UPDATE SET repo = EXCLUDED.repo, head = EXCLUDED.head, settings = EXCLUDED.settings, posted_at = now()`,
		strings.ToLower(repo), pr, repo, head, settings)
	return err
}

// ForgetMergeYes removes pr's saved "may merge" result: only the one on
// head, or whichever is saved when head is "", and with upTo set only one
// saved at or before it (a result saved again meanwhile, by a check that
// ran after a hold began, is kept).
func (db *DB) ForgetMergeYes(ctx context.Context, repo string, pr int, head string, upTo time.Time) error {
	var until any
	if !upTo.IsZero() {
		until = upTo
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM merge_check_yes WHERE repo_key = $1 AND pr = $2 AND ($3 = '' OR head = $3)
		AND ($4::timestamptz IS NULL OR posted_at <= $4::timestamptz)`,
		strings.ToLower(repo), pr, head, until)
	return err
}

// mergeYesKeepNew is how recent a saved "may merge" result is kept by
// ForgetMergeYesExcept: one saved while the open pull requests were being
// listed (a pull request opened meanwhile) isn't removed.
const mergeYesKeepNew = 2 * time.Minute

// ForgetMergeYesExcept removes repo's saved "may merge" results of every
// pull request not in open (they are no longer open), except those saved
// in the last mergeYesKeepNew.
func (db *DB) ForgetMergeYesExcept(ctx context.Context, repo string, open []int) error {
	if open == nil {
		open = []int{}
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM merge_check_yes WHERE repo_key = $1 AND NOT (pr = ANY($2))
		AND posted_at < now() - make_interval(secs => $3)`,
		strings.ToLower(repo), open, mergeYesKeepNew.Seconds())
	return err
}

// MergeYesIn lists up to limit saved "may merge" results of repo, by pull
// request.
func (db *DB) MergeYesIn(ctx context.Context, repo string, limit int) ([]MergeYes, error) {
	return db.mergeYes(ctx, `WHERE repo_key = $1 ORDER BY pr LIMIT $2`, strings.ToLower(repo), limit)
}

// MergeYesAfter lists up to limit saved "may merge" results of every
// repository after (repo, pr), by repository and pull request: page by
// page, from ("", 0).
func (db *DB) MergeYesAfter(ctx context.Context, repo string, pr, limit int) ([]MergeYes, error) {
	return db.mergeYes(ctx, `WHERE (repo_key, pr) > ($1, $2) ORDER BY repo_key, pr LIMIT $3`, strings.ToLower(repo), pr, limit)
}

func (db *DB) mergeYes(ctx context.Context, where string, args ...any) ([]MergeYes, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo, pr, head, settings, posted_at FROM merge_check_yes `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MergeYes
	for rows.Next() {
		var y MergeYes
		if err := rows.Scan(&y.Repo, &y.PR, &y.Head, &y.Settings, &y.Posted); err != nil {
			return nil, err
		}
		out = append(out, y)
	}
	return out, rows.Err()
}

// The code host's own events (docs/design/projects/README.md, "Stable
// identities" and "Launchers at a level"): names follow renames, a
// repository transferred to another owner leaves its project and its old
// organization's values and locks, and an organization the app was
// uninstalled from keeps its settings UninstalledOrgKeep. Each change is
// one transaction with its audit entries, by CodeHostWho; applying the
// same event again changes nothing more and writes no second entry.

// CodeHostWho is who makes the changes the code host's events make: no
// account, "code host" in the audit.
var CodeHostWho = Who{Login: "code host"}

// UninstalledOrgKeep is how long an organization's own settings are kept
// after the app was uninstalled from it (levels.UninstalledKeepDays).
const UninstalledOrgKeep = levels.UninstalledKeepDays * 24 * time.Hour

// HostRepoMove is a repository renamed or transferred on its code host,
// once the code host confirmed its new name.
type HostRepoMove struct {
	// Repo is the repository as it is now: its code host and ID, its
	// owner's ID and login, and its name.
	Repo Repository
	// OldName is its name before, as the delivery says it ("" when it
	// doesn't). What is stored wins over it.
	OldName string
	// OldOwnerID is its owner's account ID before, as the delivery says it
	// ("" when it doesn't). What is stored (its project's organization, or
	// the owner its own settings were saved under) wins over it.
	OldOwnerID string
	// Transferred: the delivery says it moved to another owner.
	Transferred bool
	// Paused is how many of its own launchers the transfer paused, for
	// the audit entry.
	Paused int
	// Server is the server's level, for the transfer's preview
	// (levels.TransferPreview); nil writes an entry that says Mergepace
	// couldn't tell what got looser.
	Server *levels.Level
}

// HostRepoMoved is what HostRepoMove changed.
type HostRepoMoved struct {
	// Renamed: a stored name changed.
	Renamed bool
	// Transferred: it left its old organization. Its open pull requests
	// are queued for a recheck.
	Transferred bool
	// LeftProject is the project it left ("" ID when none).
	LeftProject Project
	// Summary is the transfer's audit entry ("" when not transferred).
	Summary string
	// Looser: the transfer made at least one rule looser, or Mergepace
	// couldn't tell (fail closed).
	Looser bool
}

// MoveHostRepo applies a repository renamed or transferred on its code
// host, by its stable ID: its name in its project and on its own
// settings follows, with an audit entry ("fabrikam/old is now fabrikam/new").
// Moved to another owner (its stored owner, else m.OldOwnerID, isn't
// m.Repo.OwnerID; or m.Transferred when nothing is stored): it leaves a
// project of its old organization, its own settings are kept and noted
// under its new owner, the settings version moves on and its open pull
// requests are queued for a recheck, and the transfer's audit entry
// (levels.TransferText: its "Looser:" lines) goes to the repository, its
// old organization and its new one, the entry that it left to the
// project, and one for its launchers the transfer paused (m.Paused) to
// the repository. Its old organization's values and locks
// stop applying because its chain is read by its owner now (ReadChain).
func (db *DB) MoveHostRepo(ctx context.Context, m HostRepoMove) (HostRepoMoved, error) {
	if err := m.Repo.check(); err != nil {
		return HostRepoMoved{}, err
	}
	if !strings.Contains(m.Repo.Name, "/") {
		return HostRepoMoved{}, errors.New("A moved repository needs its new name as owner/name.")
	}
	key := RepoKey(m.Repo.Host, m.Repo.RepoID)
	ref := levels.Ref{Kind: levels.Repo, ID: key, Name: m.Repo.Name}
	var out HostRepoMoved
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		out = HostRepoMoved{}
		// What is stored: its project (locked, so a move between projects
		// waits), and the owner and name its own settings were saved under.
		var proj Project
		var projName, projRepoOwner string
		err := tx.QueryRow(ctx, `SELECT p.id::text, p.name, p.host, p.owner_id, r.repo_name, `+projectRepoOwner+`
			FROM project_repos r JOIN projects p ON p.id = r.project_id `+projectRepoOwnerJoin+`
			WHERE r.host = $1 AND r.repo_id = $2 FOR UPDATE OF r`, m.Repo.Host, m.Repo.RepoID).Scan(&proj.ID, &proj.Name, &proj.Host, &proj.OwnerID, &projName, &projRepoOwner)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var rowOwner, rowName string
		err = tx.QueryRow(ctx, `SELECT owner_id, repo_name FROM level_settings WHERE level_kind = 'repo' AND level_key = $1
			ORDER BY owner_id = '', repo_name = '' LIMIT 1`, key).Scan(&rowOwner, &rowName)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		oldOwner, stored := projRepoOwner, proj.ID != ""
		if oldOwner == "" {
			oldOwner = rowOwner
			stored = rowOwner != ""
		}
		if oldOwner == "" {
			oldOwner = m.OldOwnerID
		}
		oldName := cmp.Or(projName, rowName, m.OldName)
		cross := oldOwner != "" && oldOwner != m.Repo.OwnerID
		if !stored && m.Transferred && oldOwner == "" {
			cross = true // nothing says where from: it moved all the same
		}
		var before StoredChain
		if cross && oldOwner != "" {
			old := m.Repo
			old.OwnerID, old.OwnerLogin, old.Name = oldOwner, ownerOf(oldName), cmp.Or(oldName, m.Repo.Name)
			if before, err = readChainTx(ctx, tx, old); err != nil {
				return err
			}
		}
		changed := false
		if proj.ID != "" {
			var tag pgconn.CommandTag
			// It stays in its project while its account is in the same
			// workspace.
			refused := projectHolds(ctx, tx, proj, m.Repo)
			var no *RefusedError
			if refused != nil && !errors.As(refused, &no) {
				return refused
			}
			if proj.OwnerID != m.Repo.OwnerID && refused != nil {
				tag, err = tx.Exec(ctx, `DELETE FROM project_repos WHERE host = $1 AND repo_id = $2`, m.Repo.Host, m.Repo.RepoID)
				out.LeftProject = proj
			} else {
				tag, err = tx.Exec(ctx, `UPDATE project_repos SET repo_name = $3 WHERE host = $1 AND repo_id = $2 AND repo_name <> $3`,
					m.Repo.Host, m.Repo.RepoID, m.Repo.Name)
			}
			if err != nil {
				return err
			}
			changed = changed || tag.RowsAffected() > 0
		}
		tag, err := tx.Exec(ctx, `UPDATE level_settings SET repo_name = $2, owner_id = CASE WHEN $4 THEN $3 ELSE owner_id END
			WHERE level_kind = 'repo' AND level_key = $1 AND (repo_name <> $2 OR ($4 AND owner_id <> $3))`,
			key, m.Repo.Name, m.Repo.OwnerID, cross)
		if err != nil {
			return err
		}
		changed = changed || tag.RowsAffected() > 0
		renamed := oldName != "" && oldName != m.Repo.Name
		out.Renamed = changed && renamed
		if !cross {
			if !changed {
				return nil
			}
			var v int64
			if err := bumpVersion(ctx, tx, &v); err != nil { // names show in answers
				return err
			}
			if !renamed {
				return nil
			}
			return addAuditOnce(ctx, tx, CodeHostWho, ref, "repository renamed", levels.RenamedText(oldName, m.Repo.Name))
		}
		out.Transferred = true
		after, err := readChainTx(ctx, tx, m.Repo)
		if err != nil {
			return err
		}
		var pv *levels.Preview
		if m.Server != nil && before.Org != nil {
			p, err := levels.TransferPreview(levels.Move{Repo: m.Repo.Name, Before: before.Chain(), After: after.Chain()}, *m.Server)
			if err == nil {
				pv = &p
			}
		}
		out.Summary = levels.TransferText(oldName, m.Repo.Name, pv)
		out.Looser = pv == nil || pv.Looser
		var v int64
		if err := bumpVersion(ctx, tx, &v); err != nil {
			return err
		}
		if err := queueRecheck(ctx, tx, levels.Repo, key, m.Repo.Name, v); err != nil {
			return err
		}
		if out.LeftProject.ID != "" {
			if err := addAuditOnce(ctx, tx, CodeHostWho, out.LeftProject.Ref(), "repository left", levels.LeftProjectText(m.Repo.Name, out.LeftProject.Name)); err != nil {
				return err
			}
		}
		at := []levels.Ref{ref}
		if oldOwner != "" {
			org, err := orgRefOf(ctx, tx, m.Repo.Host, oldOwner)
			if err != nil {
				return err
			}
			org.Name = cmp.Or(org.Name, ownerOf(oldName))
			at = append(at, org)
		}
		at = append(at, levels.Ref{Kind: levels.Org, ID: OrgKey(m.Repo.Host, m.Repo.OwnerID), Name: m.Repo.OwnerLogin})
		for _, l := range at {
			if err := addAuditOnce(ctx, tx, CodeHostWho, l, "repository transferred", out.Summary); err != nil {
				return err
			}
		}
		if m.Paused <= 0 {
			return nil
		}
		return addAuditOnce(ctx, tx, CodeHostWho, ref, "launchers paused", levels.PausedText(m.Repo.Name, m.Paused))
	})
	if err != nil {
		return HostRepoMoved{}, err
	}
	if out.Transferred {
		db.rechecksQueued()
	}
	return out, nil
}

// ownerOf is the owner part of an owner/name, or "".
func ownerOf(name string) string {
	owner, _, ok := strings.Cut(name, "/")
	if !ok {
		return ""
	}
	return owner
}

// auditOnceFor is how far back addAuditOnce looks for the same entry: a
// redelivered event comes within it.
const auditOnceFor = 24 * time.Hour

// addAuditOnce is addAudit unless the same entry (who, level, what and
// summary) was written in the last auditOnceFor: an event applied again
// writes no second entry.
func addAuditOnce(ctx context.Context, tx pgx.Tx, who Who, level levels.Ref, what, summary string) error {
	var seen bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM audit WHERE level_kind = $1 AND level_key = $2 AND at > now() - make_interval(secs => $3)
		AND by_id = $4 AND by_login = $5 AND what = $6 AND summary = $7)`,
		string(level.Kind), level.ID, auditOnceFor.Seconds(), who.ID, who.Login, what, oneLine(summary)).Scan(&seen); err != nil {
		return err
	}
	if seen {
		return nil
	}
	return addAudit(ctx, tx, who, level, what, summary)
}

// RenameHostOrg applies an organization renamed on its code host, by its
// stable ID (host, ownerID): its stored name (orgs) and the names of its
// repositories in its projects and on their own settings follow, with an
// audit entry at the organization ("fabrikam is now fabrikam-labs"; from, the old
// login the delivery names, when no name was stored). It reports whether
// anything changed.
func (db *DB) RenameHostOrg(ctx context.Context, host, ownerID, from, login string) (bool, error) {
	if host == "" || ownerID == "" || strings.TrimSpace(login) == "" || strings.Contains(login, "/") {
		return false, errors.New("A renamed organization needs its code host, owner ID and new login.")
	}
	changed := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		old, _, _, err := lockOrgRow(ctx, tx, host, ownerID, login, "organization")
		if err != nil {
			return err
		}
		changed, err = renameOrgTx(ctx, tx, host, ownerID, old, login)
		if err != nil || old != "" || !changed || from == "" || from == login {
			return err
		}
		// No name was stored: the delivery's says what it was called.
		ref := levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: login}
		return addAuditOnce(ctx, tx, CodeHostWho, ref, "organization renamed", levels.RenamedText(from, login))
	})
	return changed, err
}

// renameOrgTx is RenameHostOrg within tx, its row locked and named old
// ("" when no name was stored): with a login that isn't old, the row,
// and its repositories' names in its projects and on their own settings,
// take it. login "" changes nothing.
func renameOrgTx(ctx context.Context, tx pgx.Tx, host, ownerID, old, login string) (bool, error) {
	if login == "" || strings.Contains(login, "/") {
		return false, nil
	}
	changed := false
	if old != login {
		if _, err := tx.Exec(ctx, `UPDATE host_owners SET owner_login = $3 WHERE host = $1 AND owner_id = $2`, host, ownerID, login); err != nil {
			return false, err
		}
		if err := fillOrgIDs(ctx, tx, host, ownerID); err != nil {
			return false, err
		}
		changed = true
	}
	// A project may hold another code account's repositories too (one
	// linked to the same organization, docs/design/orgs): those keep
	// their names, and this account's take the new one in the projects
	// made under another.
	if old != "" {
		tag, err := tx.Exec(ctx, `UPDATE project_repos r SET repo_name = $3 || '/' || split_part(r.repo_name, '/', 2) FROM projects p, workspace_sources s
			WHERE p.id = r.project_id AND s.org_id = p.org_id AND s.host = $1 AND s.owner_id = $2 AND r.host = $1
				AND strpos(r.repo_name, '/') > 0 AND lower(split_part(r.repo_name, '/', 1)) = lower($4) AND split_part(r.repo_name, '/', 1) <> $3`,
			host, ownerID, login, old)
		if err != nil {
			return false, err
		}
		changed = changed || tag.RowsAffected() > 0
	}
	tag, err := tx.Exec(ctx, `UPDATE project_repos r SET repo_name = $3 || '/' || split_part(r.repo_name, '/', 2) FROM projects p
		WHERE p.id = r.project_id AND p.host = $1 AND p.owner_id = $2 AND r.host = $1
			AND strpos(r.repo_name, '/') > 0 AND split_part(r.repo_name, '/', 1) <> $3
			AND NOT EXISTS (SELECT 1 FROM host_owners o WHERE o.host = $1 AND o.owner_id <> $2 AND o.owner_login <> ''
				AND lower(o.owner_login) = lower(split_part(r.repo_name, '/', 1)))`, host, ownerID, login)
	if err != nil {
		return false, err
	}
	changed = changed || tag.RowsAffected() > 0
	tag, err = tx.Exec(ctx, `UPDATE level_settings SET repo_name = $3 || '/' || split_part(repo_name, '/', 2)
		WHERE level_kind = 'repo' AND owner_id = $2 AND left(level_key, length($1) + 1) = $1 || ':'
			AND strpos(repo_name, '/') > 0 AND split_part(repo_name, '/', 1) <> $3`, host, ownerID, login)
	if err != nil {
		return false, err
	}
	changed = changed || tag.RowsAffected() > 0
	// Its launchers at its level and those its repositories share keep its
	// login (#220, #806).
	tag, err = tx.Exec(ctx, `UPDATE launchers SET repo = $3 WHERE level_kind IN ('org', 'shared') AND repo <> $3
			AND level_key = $1 || ':' || $2`, host, ownerID, login)
	if err != nil {
		return false, err
	}
	changed = changed || tag.RowsAffected() > 0
	// Its references and its projects' are saved under its login (#5358).
	n, err := moveOrgReferences(ctx, tx, host, ownerID, login)
	if err != nil {
		return false, err
	}
	changed = changed || n > 0
	if !changed {
		return false, nil
	}
	var v int64
	if err := bumpVersion(ctx, tx, &v); err != nil { // names show in answers
		return false, err
	}
	if old == "" || old == login {
		return true, nil
	}
	ref := levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: login}
	return true, addAuditOnce(ctx, tx, CodeHostWho, ref, "organization renamed", levels.RenamedText(old, login))
}

// lockOrgRow locks the organization's row in orgs and reads its name
// and when the app was uninstalled from it (nil when it is installed).
// With no row, kind ("organization" or "account") adds one (named login,
// installed) and it reads as named "" (no name was stored before); with
// kind "" there is none, and found is false. A row with no name gets
// login.
func lockOrgRow(ctx context.Context, tx pgx.Tx, host, ownerID, login, kind string) (old string, uninstalled *time.Time, found bool, err error) {
	if kind != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login, kind) VALUES ($1, $2, '', $3) ON CONFLICT DO NOTHING`, host, ownerID, kind); err != nil {
			return "", nil, false, err
		}
	}
	err = tx.QueryRow(ctx, `SELECT owner_login, CASE WHEN installed THEN NULL ELSE COALESCE(uninstalled_at, now()) END FROM host_owners
		WHERE host = $1 AND owner_id = $2 FOR UPDATE`, host, ownerID).Scan(&old, &uninstalled)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	if old == "" && login != "" {
		if _, err := tx.Exec(ctx, `UPDATE host_owners SET owner_login = $3 WHERE host = $1 AND owner_id = $2`, host, ownerID, login); err != nil {
			return "", nil, false, err
		}
	}
	if err := ownerSeen(ctx, tx, host, ownerID, cmp.Or(old, login)); err != nil {
		return "", nil, false, err
	}
	return old, uninstalled, true, nil
}

// OrgKind is the orgs kind of a code host account's type: "organization"
// or "account" (a person's), or "" when the type isn't one of those.
func OrgKind(accountType string) string {
	switch strings.ToLower(accountType) {
	case "organization":
		return "organization"
	case "user":
		return "account"
	}
	return ""
}

// UninstallHostOrg marks the organization (host, ownerID) uninstalled at
// at: its settings are kept UninstalledOrgKeep (InstallHostOrg brings
// them back), then DeleteUninstalledOrgs deletes them. kind (OrgKind)
// adds its row when it has none; with kind "" and no row nothing is
// marked, and its settings stay (fail closed). Marked already, it
// keeps its first time (a repeated uninstall never puts the deletion
// off) and writes no second entry. The first time, it deletes the
// secrets of the launchers at the organization and shared by its
// repositories and pauses them (dropLauncherSecrets), with an audit entry
// that says how many: installing it again brings them back paused and
// without secrets. Those of a workspace that another code account is
// still linked to are kept (docs/design/orgs, "On a shared server": the
// organization keeps everything else) while this code account is still
// linked to it.
func (db *DB) UninstallHostOrg(ctx context.Context, host, ownerID, login, kind string, at time.Time) error {
	if host == "" || ownerID == "" {
		return errors.New("An uninstalled organization needs its code host and owner ID.")
	}
	return pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		old, uninstalled, found, err := lockOrgRow(ctx, tx, host, ownerID, login, kind)
		if err != nil || !found {
			return err
		}
		if _, err := renameOrgTx(ctx, tx, host, ownerID, old, login); err != nil {
			return err
		}
		if uninstalled != nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE host_owners SET installed = false, uninstalled_at = $3 WHERE host = $1 AND owner_id = $2`, host, ownerID, at.UTC()); err != nil {
			return err
		}
		name := cmp.Or(login, old)
		ref := levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: name}
		if err := addAudit(ctx, tx, CodeHostWho, ref, "app uninstalled", levels.UninstalledText(name)); err != nil {
			return err
		}
		// Every launcher secret at the organization and shared by its
		// repositories goes at once (projects design, "Launchers at a
		// level").
		var shared bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_sources me JOIN workspace_sources l ON l.org_id = me.org_id
			WHERE me.host = $1 AND me.owner_id = $2 AND NOT (l.host = $1 AND l.owner_id = $2))`, host, ownerID).Scan(&shared); err != nil {
			return err
		}
		levelKey := ref.ID
		if shared {
			levelKey = "" // dropLauncherSecrets: none at the level
		}
		n, err := dropLauncherSecrets(ctx, tx, levelKey)
		if err != nil || n == 0 {
			return err
		}
		return addAudit(ctx, tx, CodeHostWho, ref, "launcher secrets deleted", uninstalledSecretsText(name, n))
	})
}

// uninstalledSecretsText is the audit entry of the launcher secrets
// deleted when the app was uninstalled from org: how many, never a secret.
func uninstalledSecretsText(org string, n int64) string {
	what, them, each := "the secret of 1 launcher", "it", "its secret"
	if n != 1 {
		what, them, each = fmt.Sprintf("the secrets of %d launchers", n), "them", "each secret"
	}
	return fmt.Sprintf("Deleted %s set at %s or shared by its repositories, and paused %s: Mergepace was uninstalled from %s. After installing it again, set %s again, then resume %s.", what, org, them, org, each, them)
}

// InstallHostOrg marks the organization (host, ownerID) installed again:
// its settings, kept since it was uninstalled, are its own again (an
// audit entry says so). It reports whether it was marked uninstalled.
// One never marked changes nothing. repos are the repositories the code
// host listed for the installation (their RepoID and full Name): those
// the server file's projects name join them by their ID
// (fileReposSeen), without waiting for a settings row.
func (db *DB) InstallHostOrg(ctx context.Context, host, ownerID, login string, repos []Repository) (bool, error) {
	if host == "" || ownerID == "" {
		return false, errors.New("An installed organization needs its code host and owner ID.")
	}
	back, set := false, false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		back, set = false, false
		// The server file's pending link, for an account seen first now.
		if err := installedPending(ctx, tx, host, ownerID, login); err != nil {
			return err
		}
		old, uninstalled, found, err := lockOrgRow(ctx, tx, host, ownerID, login, "")
		if err != nil {
			return err
		}
		if set, err = fileReposSeen(ctx, tx, host, ownerID, cmp.Or(old, login), repos); err != nil {
			return err
		}
		if !found {
			return nil
		}
		if _, err := renameOrgTx(ctx, tx, host, ownerID, old, login); err != nil {
			return err
		}
		if uninstalled == nil {
			return nil
		}
		back = true
		if _, err := tx.Exec(ctx, `UPDATE host_owners SET installed = true, uninstalled_at = NULL WHERE host = $1 AND owner_id = $2`, host, ownerID); err != nil {
			return err
		}
		name := cmp.Or(login, old)
		return addAudit(ctx, tx, CodeHostWho, levels.Ref{Kind: levels.Org, ID: OrgKey(host, ownerID), Name: name}, "app installed again", levels.ReinstalledText(name))
	})
	if err == nil && set {
		db.rechecksQueued()
	}
	return back, err
}

// maxUninstalledPerRun caps the organizations one DeleteUninstalledOrgs
// call deletes.
const maxUninstalledPerRun = 100

// DeleteUninstalledOrgs deletes the own settings (and their history) of
// the organizations uninstalled more than UninstalledOrgKeep before now,
// with an audit entry at each (by ServerWho), and their orgs rows. Only
// once the deletion of the organization's data after that uninstall has
// finished (org_deletes, reason uninstalled, finished after it): that
// deletion starts only when the code host confirms again that the app
// reaches none of its repositories, so a reinstall whose delivery was lost
// keeps everything (fail closed: until then the settings stay, locks
// included). The settings version moves on, so no copy keeps them cached.
// At most maxUninstalledPerRun per call, oldest first, skipping those
// another copy is deleting; it reports how many it deleted.
func (db *DB) DeleteUninstalledOrgs(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		n = 0
		rows, err := tx.Query(ctx, `SELECT o.host, o.owner_id, o.owner_login FROM host_owners o
			WHERE NOT o.installed AND o.uninstalled_at <= $1
				AND EXISTS (SELECT 1 FROM org_deletes d WHERE d.host = o.host AND d.owner_id = o.owner_id
					AND d.reason = 'uninstalled' AND d.finished IS NOT NULL AND d.finished >= o.uninstalled_at)
			ORDER BY o.uninstalled_at, o.host, o.owner_id LIMIT $2 FOR UPDATE OF o SKIP LOCKED`,
			now.Add(-UninstalledOrgKeep).UTC(), maxUninstalledPerRun)
		if err != nil {
			return err
		}
		type gone struct{ host, ownerID, login string }
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (gone, error) {
			var g gone
			err := r.Scan(&g.host, &g.ownerID, &g.login)
			return g, err
		})
		if err != nil || len(list) == 0 {
			return err
		}
		for _, g := range list {
			key := OrgKey(g.host, g.ownerID)
			if err := dropUninstalledOrg(ctx, tx, g.host, g.ownerID); err != nil {
				return err
			}
			name := cmp.Or(g.login, g.ownerID)
			if err := addAudit(ctx, tx, ServerWho, levels.Ref{Kind: levels.Org, ID: key, Name: name}, "settings deleted", levels.UninstalledGoneText(name)); err != nil {
				return err
			}
			n++
		}
		var v int64
		return bumpVersion(ctx, tx, &v)
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// dropUninstalledOrg deletes the code account (host, ownerID), which
// unlinks it, and when no other code account is linked to its
// organization, the organization's settings and their history, and the
// organization itself unless it still has projects: as the code account's
// own settings went before organizations were made in Mergepace (build
// step 6 keeps an organization with other links whole).
func dropUninstalledOrg(ctx context.Context, tx pgx.Tx, host, ownerID string) error {
	id, err := linkedWorkspace(ctx, tx, host, ownerID)
	if err != nil {
		return err
	}
	// Unlinked first, so its keys and places are no longer marked as the
	// organization's (fillOrgIDs reads the code account's login).
	if _, err := tx.Exec(ctx, `DELETE FROM workspace_sources WHERE host = $1 AND owner_id = $2`, host, ownerID); err != nil {
		return err
	}
	if err := fillOrgIDs(ctx, tx, host, ownerID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM host_owners WHERE host = $1 AND owner_id = $2`, host, ownerID); err != nil {
		return err
	}
	if id == "" {
		return nil
	}
	var linked bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace_sources WHERE org_id = $1)`, id).Scan(&linked); err != nil || linked {
		return err
	}
	for _, q := range []string{
		`DELETE FROM level_settings WHERE level_kind = 'org' AND level_key = $1`,
		`DELETE FROM level_settings_history WHERE level_kind = 'org' AND level_key = $1`,
		`DELETE FROM workspaces o WHERE o.id::text = $1 AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.org_id = o.id)
			AND NOT EXISTS (SELECT 1 FROM deleted_projects p WHERE p.org_id = o.id)`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	return nil
}

// maxOrgRepoNames caps the names HostOrgRepoNames reads.
const maxOrgRepoNames = 3

// HostOrgRepoNames reads up to 3 names (owner/name, as stored) of
// repositories of the organization (host, ownerID): from its projects,
// its repositories' own settings and the repositories holding a place
// with its owner's account ID. A renamed organization is confirmed with
// the code host through one of them (each read under the new login must
// answer with that owner's ID).
func (db *DB) HostOrgRepoNames(ctx context.Context, host, ownerID string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT n FROM (
			(SELECT r.repo_name AS n FROM project_repos r JOIN projects p ON p.id = r.project_id
				WHERE p.host = $1 AND p.owner_id = $2 AND r.host = $1 AND r.repo_name <> ''
				AND NOT EXISTS (SELECT 1 FROM host_owners o WHERE o.host = $1 AND o.owner_id <> $2 AND o.owner_login <> ''
					AND lower(o.owner_login) = lower(split_part(r.repo_name, '/', 1))) LIMIT $3)
			UNION (SELECT repo_name FROM level_settings WHERE level_kind = 'repo' AND owner_id = $2
				AND left(level_key, length($1) + 1) = $1 || ':' AND repo_name <> '' LIMIT $3)
			UNION (SELECT repo FROM org_repos WHERE owner_id = CASE WHEN $2 ~ '^[0-9]{1,18}$' THEN $2::bigint END AND freed IS NULL LIMIT $3)
		) x WHERE strpos(n, '/') > 0 ORDER BY n LIMIT $3`, host, ownerID, maxOrgRepoNames)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// budgetShapes are the windows and tiers of budgets, one text each, sorted:
// what a budget counts, apart from its amount.
func budgetShapes(bs settings.Budgets) []string {
	out := make([]string, len(bs))
	for i, b := range bs {
		out[i] = fmt.Sprintf("%s|%d|%s|%s|%s|%s", b.Window, b.Hours, b.Every, b.Day, b.At, b.Tier)
	}
	sort.Strings(out)
	return out
}

// budgetsNeedRebuild says whether change c, made over the saved value
// before (nil: none), sets the first usage budget or changes a budget's
// window or tier. A value that can't be read counts as needing it.
func budgetsNeedRebuild(before []byte, c Change) bool {
	var after settings.Budgets
	switch {
	case c.Op == UseParent:
	case c.Value != nil && (c.Op == SetValue || c.Op == SetLock):
		raw, err := json.Marshal(c.Value)
		if err != nil || json.Unmarshal(raw, &after) != nil {
			return true
		}
	default:
		return false // a lock alone changes no budget
	}
	var was settings.Budgets
	if before != nil && json.Unmarshal(before, &was) != nil {
		return true
	}
	if len(after) == 0 {
		return false // nothing to count
	}
	return !slices.Equal(budgetShapes(was), budgetShapes(after))
}

// rebuildSavedLevel rebuilds the usage buckets of level, in tx.
func rebuildSavedLevel(ctx context.Context, tx pgx.Tx, level levels.Ref, b *BucketRebuild) error {
	scope := BucketScope{}
	var names []string
	var err error
	switch level.Kind {
	case levels.Repo:
		scope.Level = BudgetLevel{Kind: BudgetRepo, Key: level.ID}
		names = []string{level.Name}
	case levels.Org:
		scope.Level = BudgetLevel{Kind: BudgetOrg, Key: level.ID}
		names, err = queryNames(ctx, tx, `SELECT n FROM (
				SELECT s.repo AS n FROM repo_settings s JOIN host_owners o ON o.host = s.host AND lower(split_part(s.repo, '/', 1)) = lower(o.owner_login)
					WHERE lower(o.host || ':' || o.owner_id) = lower($1) AND o.owner_login <> '' AND s.repo <> ''
				UNION SELECT r.repo_name FROM project_repos r JOIN host_owners o ON o.host = r.host AND lower(split_part(r.repo_name, '/', 1)) = lower(o.owner_login)
					WHERE lower(o.host || ':' || o.owner_id) = lower($1) AND o.owner_login <> '' AND r.repo_name <> '') x ORDER BY lower(n)`, level.ID)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	scope.Repos = names
	return RebuildBudgetBucketsTx(ctx, tx, []BucketScope{scope}, b.Counts, KeepUsageBuckets, b.Now)
}

// queryNames reads one text column.
func queryNames(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Moving a repeated rule up (docs/design/projects, "Finding the gaps" ›
// Repeated rules; #5346): a rules block or a reference set with the same
// text in several repositories of an organization or a project is added at
// that level and removed from each of those repositories in one
// transaction, after a preview.

// RulesMove is one move after its preview: the change at Level (its rules
// for agents or its references, with the version the preview read; an
// empty Setting when the level already has it and only the repositories
// change) and what each repository's own lists become.
type RulesMove struct {
	Level  levels.Ref
	Who    Who
	Change Change
	Repos  []RulesMoveRepo
	// Summary is each repository's audit line ("Moved “Small PRs” to
	// organization fabrikam."). Never a secret.
	Summary string
	// At is when the move happens, from the server's clock: each
	// repository's saved settings show it as their last change.
	At time.Time
}

// RulesMoveRepo is one repository of a RulesMove: its name, the
// fingerprint of its own rules and references the preview read
// (RulesFingerprint), and its own lists after the move.
type RulesMoveRepo struct {
	Name        string
	Fingerprint string
	Rules       []agentrules.Block
	References  []agentrules.Reference
}

// RepoRulesChangedError is a move refused because a repository's own rules
// or references changed since the preview (or its saved settings are gone,
// or can't be read): nothing was moved.
type RepoRulesChangedError struct{ Repo string }

func (e *RepoRulesChangedError) Error() string {
	return "The rules of " + e.Repo + " changed since this preview, so nothing was moved. Look at the new preview, then move it again."
}

// RulesFingerprint is what a move checks a repository's own rules and
// references against: the same lists, as saves keep them, give the same
// fingerprint, and any other change gives another.
func RulesFingerprint(rules []agentrules.Block, refs []agentrules.Reference) string {
	r, f := agentrules.Clean(rules), agentrules.CleanReferences(refs)
	if len(r) == 0 {
		r = nil
	}
	if len(f) == 0 {
		f = nil
	}
	b, _ := json.Marshal(struct {
		R []agentrules.Block
		F []agentrules.Reference
	}{r, f})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// MoveRules makes m in one transaction, all of it or nothing: the level's
// change (checked against its version, as Save does, with its history row
// and audit entry), and each repository's saved settings with its own
// lists as m gives them, only while they still have the fingerprint the
// preview read (else RepoRulesChangedError), each with an audit entry at
// the repository's level. The settings version and the counter of saved
// settings move once, and open pull requests at the level and in each
// repository are queued for a recheck.
func (db *DB) MoveRules(ctx context.Context, m RulesMove) error {
	if err := m.Who.check(); err != nil {
		return err
	}
	if m.Level.Kind != levels.Org {
		return errors.New("Rules move up to an organization only.")
	}
	if m.At.IsZero() {
		return errors.New("A rules move needs the time it happens.")
	}
	if err := checkLevel(m.Level); err != nil {
		return err
	}
	if len(m.Repos) == 0 {
		return errors.New("Nothing to move: no repository was named.")
	}
	level := storedRef(m.Level)
	queued := false
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		queued = false
		if m.Change.Setting != "" {
			key, err := orgSettingsKeyMaking(ctx, tx, level)
			if err != nil {
				return err
			}
			if _, err := applyChange(ctx, tx, level, key, m.Who, rowOwner{}, m.Change); err != nil {
				return err
			}
		}
		// The same order in every move, so two moves never wait on each other.
		repos := slices.Clone(m.Repos)
		slices.SortFunc(repos, func(a, b RulesMoveRepo) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
		var refs []levels.Ref
		for _, mr := range repos {
			ref, err := moveRepoRules(ctx, tx, m.Who, mr, m.Summary, m.At)
			if err != nil {
				return err
			}
			refs = append(refs, ref)
		}
		if err := bumpSettingsChanges(ctx, tx); err != nil {
			return err
		}
		var version int64
		if err := bumpVersion(ctx, tx, &version); err != nil {
			return err
		}
		queued = true
		if err := queueLevelRecheck(ctx, tx, level, version); err != nil {
			return err
		}
		for _, ref := range refs {
			if err := queueRecheck(ctx, tx, levels.Repo, ref.ID, ref.Name, version); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && queued {
		db.rechecksQueued()
	}
	return err
}

// moveRepoRules writes one repository's own lists of a move inside tx, and
// its audit entry; it gives the repository's level.
func moveRepoRules(ctx context.Context, tx pgx.Tx, who Who, mr RulesMoveRepo, summary string, at time.Time) (levels.Ref, error) {
	var name, host, id string
	var b []byte
	err := tx.QueryRow(ctx, `SELECT repo, settings, host, repo_id FROM repo_settings WHERE repo = lower($1) FOR UPDATE`, mr.Name).Scan(&name, &b, &host, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return levels.Ref{}, &RepoRulesChangedError{Repo: mr.Name}
	}
	if err != nil {
		return levels.Ref{}, err
	}
	st, ok := readSettingsRow(name, b, host, id)
	if !ok || RulesFingerprint(st.AgentRules, st.AgentReferences) != mr.Fingerprint {
		return levels.Ref{}, &RepoRulesChangedError{Repo: mr.Name}
	}
	if st.Host == "" || st.RepoID == "" || st.RepoID == settings.RepoIDGone {
		return levels.Ref{}, &RefusedError{Msg: "Mergepace doesn't know " + mr.Name + "'s ID on the code host yet, so its rules can't be moved. Open its Merging page once, then try again."}
	}
	st.AgentRules, st.AgentReferences = mr.Rules, mr.References
	st.UpdatedBy, st.UpdatedAt = who.Login, at.UTC()
	st = st.Clean()
	if err := st.Validate(); err != nil {
		return levels.Ref{}, err
	}
	out, err := json.Marshal(st)
	if err != nil {
		return levels.Ref{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE repo_settings SET settings = $2, updated_at = $3, version = version + 1 WHERE repo = $1`, name, out, st.UpdatedAt); err != nil {
		return levels.Ref{}, err
	}
	ref := levels.Ref{Kind: levels.Repo, ID: RepoKey(st.Host, st.RepoID), Name: st.Repo}
	return ref, addAudit(ctx, tx, who, ref, "rules moved", summary)
}
