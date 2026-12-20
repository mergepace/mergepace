package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/settings"
)

// errOrgNoHost is the error of the stages that find an organization's
// rows by its code host, when the deletion has none: they are passed over
// rather than match nothing and count as done, with the stages that keep
// what they find the rows through (keepNoHost), and once everything else
// is gone the deletion waits (OrgDelete.WaitsForHost). Asking again from a server
// that knows its code host fills it in (AskOrgDelete): on the server
// admin page, its row shows Remove again then (internal/web adminpage).
var errOrgNoHost = errors.New("everything else is deleted, but the organization's projects and its repositories' settings are kept: this server doesn't know its code host. On a server connected to the code host, press Remove for the organization on the server admin page (/admin)")

// orgLevelKeys are the level keys of org's projects and repositories
// (store.RepoKey of each repository it has settings or a launcher for):
// those read when the deletion started (d.levelKeys, kept on its row, as
// the launchers stage has deleted the launchers since) and those found
// now. Without the organization's code host it fails (errOrgNoHost).
func orgLevelKeys(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	if d.Host == "" {
		return nil, errOrgNoHost
	}
	now, err := orgLevelKeysNow(ctx, tx, d)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(now)+len(d.levelKeys))
	var out []string
	for _, k := range append(now, d.levelKeys...) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// orgLevelKeysNow reads org's level keys from what is saved now. Deleted
// projects waiting for their 30 days count too: their settings history is
// kept under their ID, and only their deleted_projects row would find it.
func orgLevelKeysNow(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	if d.Host == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT $2 || ':' || repo_id FROM repo_settings WHERE `+orgOf+` AND host = $2 AND repo_id NOT IN ('', '-')
		UNION SELECT $2 || ':' || repo_id FROM launchers WHERE lower(split_part(repo, '/', 1)) = $1 AND host = $2 AND repo_id <> ''
		UNION SELECT r.host || ':' || r.repo_id FROM project_repos r JOIN projects p ON p.id = r.project_id WHERE p.host = $2 AND p.owner_id = $3 AND $3 <> '' AND `+notShared("p", "$2", "$3")+`
		UNION SELECT id::text FROM projects WHERE host = $2 AND owner_id = $3 AND $3 <> '' AND `+notShared("projects", "$2", "$3")+`
		UNION SELECT id::text FROM deleted_projects WHERE host = $2 AND owner_id = $3 AND $3 <> '' AND `+notShared("deleted_projects", "$2", "$3")+``, d.Org, d.Host, d.OwnerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// orgLevelKeysLower are orgLevelKeys in lower case, for tables that
// match their level key in lower case (usage_buckets).
func orgLevelKeysLower(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	keys, err := orgLevelKeys(ctx, tx, d)
	for i, k := range keys {
		keys[i] = strings.ToLower(k)
	}
	return keys, err
}

// orgBucketKeysLower are the level keys, in lower case, whose budget
// buckets are the organization's: orgLevelKeysLower, and the keys its
// repositories' reservations were made with (usage_reservations.repo_key,
// under one of its names), so a repository with buckets but no settings,
// launcher or project row has them deleted too rather than left for the
// prune. Only for the buckets: a reservation's key says whose usage it
// was, not whose settings are kept under it. A reservation's key is left
// out (its buckets kept) whenever anything places it outside the
// organization now: a reservation of it under another owner's name (its
// key in any case), the owner RenameRepo saved for it last (moved_repos:
// a repository that moved out before the deletion, even with nothing else
// saved since), its repository's settings, launcher, project or
// connection row under one, or settings at its level that the deletion
// keeps (a key of the organization's own is in orgLevelKeysLower
// already), so no other repository's budget counts less. Each check
// finds its rows through an index (the code host and ID, or the level
// key), so a large organization doesn't read those tables for each key.
func orgBucketKeysLower(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	keys, err := orgLevelKeysLower(ctx, tx, d)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `WITH c AS (
			SELECT DISTINCT repo_key AS k FROM usage_reservations
			WHERE lower(split_part(repo, '/', 1)) = $1 AND repo_key <> ''
				AND left(lower(repo_key), length($2) + 1) = lower($2) || ':'
				AND repo_key LIKE '%_:_%' AND repo_key NOT LIKE '%:`+settings.RepoIDGone+`' AND repo_key !~ '[/[:space:]]')
		SELECT lower(c.k) FROM (SELECT k, substr(k, length($2) + 2) AS id FROM c) c
		WHERE NOT EXISTS (SELECT 1 FROM usage_reservations o
				WHERE lower(o.repo_key) = lower(c.k) AND o.repo_key <> '' AND lower(split_part(o.repo, '/', 1)) <> $1)
			AND NOT EXISTS (SELECT 1 FROM moved_repos m
				WHERE m.host = $2 AND m.repo_id = c.id AND m.owner <> $1)
			AND NOT EXISTS (SELECT 1 FROM repo_settings s
				WHERE s.host = $2 AND s.repo_id = c.id AND lower(split_part(s.repo, '/', 1)) <> $1)
			AND NOT EXISTS (SELECT 1 FROM launchers l
				WHERE l.host = $2 AND l.repo_id = c.id AND lower(split_part(l.repo, '/', 1)) <> $1)
			AND NOT EXISTS (SELECT 1 FROM project_repos r
				WHERE r.host = $2 AND r.repo_id = c.id AND lower(split_part(r.repo_name, '/', 1)) <> $1)
			AND NOT EXISTS (SELECT 1 FROM connections n
				WHERE n.level_id = $2 || ':' || c.id AND n.level = 'repo' AND lower(split_part(n.repo, '/', 1)) <> $1)
			AND NOT EXISTS (SELECT 1 FROM level_settings ls
				WHERE ls.level_kind = 'repo' AND ls.level_key = $2 || ':' || c.id)`, d.Org, d.Host)
	if err != nil {
		return nil, err
	}
	more, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(keys)+len(more))
	var out []string
	for _, k := range append(keys, more...) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// orgOwnKeys are the keys, in lower case, the organization's own level
// is known by: its login and, with its code host and ID, its level key
// (host:ID). Without the organization's code host it fails
// (errOrgNoHost).
func orgOwnKeys(_ context.Context, _ pgx.Tx, d OrgDelete) ([]string, error) {
	if d.Host == "" {
		return nil, errOrgNoHost
	}
	keys := []string{d.Org}
	if d.OwnerID != "" {
		keys = append(keys, strings.ToLower(d.Host+":"+d.OwnerID))
	}
	return keys, nil
}

// orgGrantKeys is the organization's own level key (OrgKey), as its
// grants keep it. Without its code host it fails (errOrgNoHost); without
// its ID there is none.
func orgGrantKeys(_ context.Context, _ pgx.Tx, d OrgDelete) ([]string, error) {
	if d.Host == "" {
		return nil, errOrgNoHost
	}
	if d.OwnerID == "" {
		return nil, nil
	}
	return []string{OrgKey(d.Host, d.OwnerID)}, nil
}

// orgAllProjects are the IDs of org's projects, deleted ones waiting for
// their 30 days included.
func orgAllProjects(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	live, err := orgProjects(ctx, tx, d)
	if err != nil {
		return nil, err
	}
	gone, err := orgDeletedProjects(ctx, tx, d)
	return append(live, gone...), err
}

// orgProjects are org's projects (their repositories go with them).
func orgProjects(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	return orgIDs(ctx, tx, `SELECT id::text FROM projects WHERE host = $1 AND owner_id = $2 AND `+notShared("projects", "$1", "$2"), d)
}

// orgDeletedProjects are org's deleted projects waiting for their 30 days.
func orgDeletedProjects(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	return orgIDs(ctx, tx, `SELECT id::text FROM deleted_projects WHERE host = $1 AND owner_id = $2 AND `+notShared("deleted_projects", "$1", "$2"), d)
}

// notShared is the SQL condition that a project row (in table, by its
// alias or name) isn't in an organization that has another linked code
// account than the one deleted (host, owner: parameter placeholders). Such
// a project is the organization's, not the account's: unlinking the
// account leaves it, and so does the account's 30-day deletion (#5522).
func notShared(table, host, owner string) string {
	return `NOT EXISTS (SELECT 1 FROM workspace_sources l WHERE l.org_id = ` + table + `.org_id
		AND NOT (l.host = ` + host + ` AND l.owner_id = ` + owner + `))`
}

func orgIDs(ctx context.Context, tx pgx.Tx, q string, d OrgDelete) ([]string, error) {
	if d.Host == "" {
		return nil, errOrgNoHost
	}
	if d.OwnerID == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, q, d.Host, d.OwnerID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// keysOf reads the keys of org's rows in st's table: distinct values of
// its index's first expression, one probe each (a skip scan), of which
// those whose repository is org's. When the database sorts byte by byte
// (d.byteOrder), the scan covers only the stretch of the index that can
// hold org's names (orgKeyRange). Otherwise it walks the whole index, as
// it always did: language collations join or move letters, so a name of
// org's can sort past either end (Danish "aa" after "z", "kaA" before
// "KAA"; Czech "ch" after "h"; Hungarian "cS" before "CS").
func (st orgDeleteStage) keysOf(ctx context.Context, tx pgx.Tx, d OrgDelete) ([]string, error) {
	if st.keys != nil {
		return st.keys(ctx, tx, d)
	}
	t, k := st.table, st.key
	first, after, args := "", "", []any{d.Org}
	if d.byteOrder {
		from, to, bounded := orgKeyRange(d.Org, strings.HasPrefix(k, "lower("))
		first, args = ` WHERE `+k+` >= $2`, append(args, from)
		if bounded {
			after, args = ` AND `+k+` < $3`, append(args, to)
		}
		first += after
	}
	rows, err := tx.Query(ctx, `WITH RECURSIVE r(v) AS (
			(SELECT `+k+` FROM `+t+first+` ORDER BY 1 LIMIT 1)
			UNION ALL
			SELECT (SELECT `+k+` FROM `+t+` WHERE `+k+` > r.v`+after+` ORDER BY 1 LIMIT 1) FROM r WHERE r.v IS NOT NULL)
		SELECT v FROM r WHERE v IS NOT NULL AND lower(split_part(v, '/', 1)) = $1`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// orgKeyRange is the stretch of an index on repository names (lowered,
// or as saved when lowered is false) that holds every name of org's
// repositories: from org itself (in capitals when the names keep their
// case, which sort first byte by byte) up to, not including, the shortest name past every name
// starting with org: org's last letter a-y or digit 0-8 moved up by one,
// whatever follows dropped (a z, a 9 or a hyphen at the end moves the
// one before). Both bounds hold only where text sorts byte by byte (C,
// POSIX, C.UTF-8, the builtin provider): language collations join or
// move letters (Danish "aa" sorts after "z", and "kaA" before "KAA"), so
// keysOf uses them only there. bounded is false when there's no upper
// bound (org is all z, 9 and hyphens): the stretch then goes to the end.
func orgKeyRange(org string, lowered bool) (from, to string, bounded bool) {
	from = org
	if !lowered {
		from = strings.ToUpper(org)
	}
	for i := len(org) - 1; i >= 0; i-- {
		if c := org[i]; (c >= 'a' && c < 'z') || (c >= '0' && c < '9') {
			return from, org[:i] + string(c+1), true
		}
	}
	return from, "", false
}

// byteOrdered tells whether the database sorts text byte by byte, read
// once from its collation. It holds only while no column keysOf reads
// has a collation of its own (TestOrgDeleteKeysNoCollation fails when a
// migration gives one a COLLATE). Anything it can't
// read or doesn't know counts as no, which only makes keysOf's walk
// longer, never miss a row.
func (db *DB) byteOrdered(ctx context.Context) bool {
	switch db.byteOrder.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	// As JSON, so a PostgreSQL before 15 (no datlocprovider: libc) reads
	// the same.
	var row struct {
		Provider string `json:"datlocprovider"`
		Collate  string `json:"datcollate"`
	}
	if err := db.pool.QueryRow(ctx, `SELECT to_jsonb(d) FROM pg_database d WHERE datname = current_database()`).Scan(&row); err != nil {
		return false
	}
	yes := byteOrderCollation(row.Provider, row.Collate)
	if yes {
		db.byteOrder.Store(1)
	} else {
		db.byteOrder.Store(2)
	}
	return yes
}

// byteOrderCollation tells whether a database's collation (its locale
// provider, "" before PostgreSQL 15, and libc collation) sorts text byte
// by byte, as far as letters, digits, "/" and "-" go.
func byteOrderCollation(provider, collate string) bool {
	switch provider {
	case "b": // builtin (C, C.UTF-8, PG_UNICODE_FAST): code point order
		return true
	case "", "c": // libc
		switch strings.ToLower(collate) {
		case "c", "posix", "c.utf-8", "c.utf8":
			return true
		}
	}
	return false
}
