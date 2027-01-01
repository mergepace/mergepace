package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/deploy"
)

var _ deploy.PreviewStore = (*DB)(nil)

// PreviewKeep is how long a commit's preview is kept after it last changed:
// longer than a pull request usually stays open, and the rows stay bounded.
const PreviewKeep = 30 * 24 * time.Hour

// MaxPreviewsRead bounds the commits one Previews call reads.
const MaxPreviewsRead = 200

// An organization's previews go with its data ("Delete this organization's
// data").
func init() {
	orgDeleteStages = append(orgDeleteStages, orgDeleteStage{table: "previews", key: "repo"})
}

// Preview is repo's saved preview of commit (#1523); found is false when
// none is saved. Every server copy, and the same one after a restart, reads
// the same one.
func (db *DB) Preview(ctx context.Context, repo, commit string) (deploy.Preview, bool, error) {
	p := deploy.Preview{Repo: repo}
	var state string
	err := db.pool.QueryRow(ctx, `SELECT commit_sha, state, url, environment, source, at FROM previews
		WHERE repo = $1 AND commit_sha = $2`, strings.ToLower(repo), strings.ToLower(commit)).Scan(
		&p.Commit, &state, &p.URL, &p.Environment, &p.Source, &p.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return deploy.Preview{}, false, nil
	}
	if err != nil {
		return deploy.Preview{}, false, err
	}
	p.State, p.At = deploy.PreviewState(state), p.At.UTC()
	return p, true, nil
}

// Previews are repo's saved previews of commits (at most MaxPreviewsRead),
// by lower-case commit: one read for every pull request a dispatcher pass
// looks at.
func (db *DB) Previews(ctx context.Context, repo string, commits []string) (map[string]deploy.Preview, error) {
	if len(commits) > MaxPreviewsRead {
		commits = commits[:MaxPreviewsRead]
	}
	lower := make([]string, 0, len(commits))
	for _, c := range commits {
		lower = append(lower, strings.ToLower(c))
	}
	out := map[string]deploy.Preview{}
	if len(lower) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT commit_sha, state, url, environment, source, at FROM previews
		WHERE repo = $1 AND commit_sha = ANY($2)`, strings.ToLower(repo), lower)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p := deploy.Preview{Repo: repo}
		var state string
		if err := rows.Scan(&p.Commit, &state, &p.URL, &p.Environment, &p.Source, &p.At); err != nil {
			return nil, err
		}
		p.State, p.At = deploy.PreviewState(state), p.At.UTC()
		out[p.Commit] = p
	}
	return out, rows.Err()
}

// SavePreview saves p as its commit's preview, replacing the one saved
// before, and forgets the repository's previews that haven't changed for
// PreviewKeep.
func (db *DB) SavePreview(ctx context.Context, p deploy.Preview) error {
	if p.Repo == "" || p.Commit == "" {
		return errors.New("store: a preview needs its repository and commit")
	}
	repo := strings.ToLower(p.Repo)
	_, err := db.pool.Exec(ctx, `INSERT INTO previews (repo, commit_sha, state, url, environment, source, at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now())
		ON CONFLICT (repo, commit_sha) DO UPDATE SET state = EXCLUDED.state, url = EXCLUDED.url,
			environment = EXCLUDED.environment, source = EXCLUDED.source, at = EXCLUDED.at, updated_at = now()`,
		repo, strings.ToLower(p.Commit), string(p.State), p.URL, p.Environment, p.Source, p.At.UTC())
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `DELETE FROM previews WHERE repo = $1 AND updated_at < now() - make_interval(secs => $2)`, repo, PreviewKeep.Seconds())
	return err
}
