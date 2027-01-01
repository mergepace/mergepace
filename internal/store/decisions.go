package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// Decisions recorded on Mergepace's pages (#4937; docs/design/launch/
// README.md, "A ready-made team" part 3, Decisions). The limits and what
// the cleanup deletes are internal/decisions' (MaxText, MaxPerRepo,
// StruckKeepDays, Keep); this file only saves and reads the rows. The text
// is outside text: data only, never instructions.

// decisionsCleanRepos bounds the repositories one cleanup pass reads at
// once; CleanDecisions runs passes until none is left or ctx ends.
const decisionsCleanRepos = 100

// ErrDecisionNUL refuses a decision whose text holds a NUL character,
// which PostgreSQL can't keep. Text is never changed to fit.
var ErrDecisionNUL = errors.New("a decision can't hold a NUL character: remove it and try again")

// ErrDecisionWho refuses a decision without a person, or without exactly
// one of a repository and a workspace.
var ErrDecisionWho = errors.New("a decision needs its repository or its workspace, and the person who recorded it")

// SaveDecision saves d (its Repo or its Workspace, Issue, Text, Who and
// When) and returns it with its ID. A decision holds for one repository or
// for one workspace (#1547), never both: a workspace's answers no issue and
// is refused once its workspace is gone (workspaces.ErrNotFound). Its text
// is checked again as decisions.New checks it, so one that is empty or too
// long is refused, never cut. Past decisions.MaxPerRepo rows for its
// repository or workspace, the ones decisions.Keep picks are deleted in the
// same transaction, so the cap holds between cleanups.
func (db *DB) SaveDecision(ctx context.Context, d decisions.Decision) (decisions.Decision, error) {
	repo := strings.ToLower(strings.TrimSpace(d.Repo))
	ws := strings.ToLower(strings.TrimSpace(d.Workspace))
	who := strings.TrimSpace(d.Who)
	if (repo == "") == (ws == "") || who == "" || d.Issue < 0 || (ws != "" && d.Issue != 0) {
		return decisions.Decision{}, ErrDecisionWho
	}
	if ws != "" && !isUUID(ws) {
		return decisions.Decision{}, workspaces.ErrNotFound
	}
	if strings.ContainsRune(d.Text, 0) {
		return decisions.Decision{}, ErrDecisionNUL
	}
	nd, err := decisions.New(repo, d.Issue, d.Text, who, d.When.UTC())
	if ws != "" {
		nd, err = decisions.NewForWorkspace(ws, d.Text, who, d.When.UTC())
	}
	if err != nil {
		return decisions.Decision{}, err
	}
	at := placeOf(nd)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return decisions.Decision{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDecisions(ctx, tx, at); err != nil {
		return decisions.Decision{}, err
	}
	var wsID *string
	if ws != "" {
		// The workspace is held until the end, so a deletion waits for the
		// save, then takes the decision with it.
		if err := tx.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE id = $1::uuid FOR KEY SHARE`, ws).Scan(&ws); errors.Is(err, pgx.ErrNoRows) {
			return decisions.Decision{}, workspaces.ErrNotFound
		} else if err != nil {
			return decisions.Decision{}, err
		}
		wsID = &ws
	}
	if err := tx.QueryRow(ctx, `INSERT INTO decisions (repo, issue, text, who, created, workspace_id)
		VALUES ($1, $2, $3, $4, $5, $6::uuid) RETURNING id`, repo, nd.Issue, nd.Text, nd.Who, nd.When, wsID).Scan(&nd.ID); err != nil {
		return decisions.Decision{}, err
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE `+at.where, at.key).Scan(&n); err != nil {
		return decisions.Decision{}, err
	}
	if n > decisions.MaxPerRepo {
		if _, err := keepDecisions(ctx, tx, at, nd.When); err != nil {
			return decisions.Decision{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return decisions.Decision{}, err
	}
	return nd, nil
}

// decisionPlace is where a list of decisions is kept: a repository's
// (workspace_id NULL) or a workspace's. where selects its rows, with key
// as $1.
type decisionPlace struct {
	key, where string
	workspace  bool
}

// repoDecisions and workspaceDecisions are the places of repo's and of
// the workspace with ID ws's own decisions. A repository's never reaches a
// workspace's row, whose repo is ”, and a workspace's never a repository's.
func repoDecisions(repo string) decisionPlace {
	return decisionPlace{key: strings.ToLower(strings.TrimSpace(repo)), where: `repo = $1 AND workspace_id IS NULL`}
}

func workspaceDecisions(ws string) decisionPlace {
	return decisionPlace{key: strings.ToLower(strings.TrimSpace(ws)), where: `workspace_id = $1::uuid`, workspace: true}
}

// placeOf is d's place.
func placeOf(d decisions.Decision) decisionPlace {
	if d.Workspace != "" {
		return workspaceDecisions(d.Workspace)
	}
	return repoDecisions(d.Repo)
}

// lockDecisions takes at's decisions lock until tx ends: one save or
// cleanup of a repository's (or a workspace's) decisions at a time, on any
// server copy. A repository's lock is named as it always was.
func lockDecisions(ctx context.Context, tx pgx.Tx, at decisionPlace) error {
	name := "decisions:" + at.key
	if at.workspace {
		name = "decisions:workspace:" + at.key
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, name)
	return err
}

// keepDecisions deletes at's rows decisions.Keep picks at now, under the
// lock tx holds, and returns how many went.
func keepDecisions(ctx context.Context, tx pgx.Tx, at decisionPlace, now time.Time) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT id, created, struck_at FROM decisions WHERE `+at.where, at.key)
	if err != nil {
		return 0, err
	}
	var list []decisions.Decision
	for rows.Next() {
		// One place: Keep counts them together, whatever the key.
		d := decisions.Decision{Repo: "here"}
		var struck *time.Time
		if err := rows.Scan(&d.ID, &d.When, &struck); err != nil {
			rows.Close()
			return 0, err
		}
		if struck != nil {
			d.Struck = &decisions.Strike{When: *struck}
		}
		list = append(list, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	del := decisions.Keep(list, now)
	if len(del) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `DELETE FROM decisions WHERE `+at.where+` AND id = ANY($2)`, at.key, del)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// StrikeDecision marks repo's decision id replaced by who at when: it is
// kept, and Decisions shows it struck. It reports whether a standing one
// was found: one already struck, gone, of another repository or of a
// workspace is left as it is.
func (db *DB) StrikeDecision(ctx context.Context, repo string, id int64, who string, when time.Time) (bool, error) {
	return db.strikeDecision(ctx, repoDecisions(repo), id, who, when)
}

// StrikeWorkspaceDecision is StrikeDecision for the decisions of the
// workspace with ID ws: one of a repository or of another workspace is
// left as it is.
func (db *DB) StrikeWorkspaceDecision(ctx context.Context, ws string, id int64, who string, when time.Time) (bool, error) {
	if !isUUID(strings.TrimSpace(ws)) {
		return false, nil
	}
	return db.strikeDecision(ctx, workspaceDecisions(ws), id, who, when)
}

func (db *DB) strikeDecision(ctx context.Context, at decisionPlace, id int64, who string, when time.Time) (bool, error) {
	who = strings.TrimSpace(who)
	if who == "" {
		return false, ErrDecisionWho
	}
	if at.key == "" {
		return false, nil
	}
	tag, err := db.pool.Exec(ctx, `UPDATE decisions SET struck_by = $3, struck_at = $4
		WHERE `+at.where+` AND id = $2 AND struck_at IS NULL`, at.key, id, who, when.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// errDecisionMoveWhen refuses a move without its time, which the cleanup
// of the place it goes to needs.
var errDecisionMoveWhen = errors.New("a decision's move needs its time")

// MoveDecision moves a standing decision from the repository m.Repo to the
// workspace with ID m.Workspace, or back with m.Back, in one transaction:
// the same row changes place, so it is in one place before and after, never
// in both or neither, and keeps its ID, words, issue, who recorded it and
// when. It answers the decision as it is now. decisions.ErrGone: it isn't
// standing where it was to move from (struck, moved or gone since it was
// read); decisions.ErrFull: the other place already has
// decisions.MaxPerRepo standing, and nothing standing is deleted to make
// room; workspaces.ErrNotFound: no such workspace. Past
// decisions.MaxPerRepo rows there, the struck ones decisions.Keep picks go
// in the same transaction, as for SaveDecision.
func (db *DB) MoveDecision(ctx context.Context, m decisions.Move) (decisions.Decision, error) {
	repo, ws := repoDecisions(m.Repo), workspaceDecisions(m.Workspace)
	if m.When.IsZero() {
		return decisions.Decision{}, errDecisionMoveWhen
	}
	if m.ID <= 0 || repo.key == "" {
		return decisions.Decision{}, decisions.ErrGone
	}
	if !isUUID(ws.key) {
		return decisions.Decision{}, workspaces.ErrNotFound
	}
	from, to := repo, ws
	if m.Back {
		from, to = ws, repo
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return decisions.Decision{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Both places' locks, always the repository's first, so two moves the
	// other way round wait for each other instead of deadlocking.
	for _, at := range []decisionPlace{repo, ws} {
		if err := lockDecisions(ctx, tx, at); err != nil {
			return decisions.Decision{}, err
		}
	}
	// The workspace is held until the end, as for SaveDecision.
	if err := tx.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE id = $1::uuid FOR KEY SHARE`, ws.key).Scan(&ws.key); errors.Is(err, pgx.ErrNoRows) {
		return decisions.Decision{}, workspaces.ErrNotFound
	} else if err != nil {
		return decisions.Decision{}, err
	}
	var standing int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE `+to.where+` AND struck_at IS NULL`, to.key).Scan(&standing); err != nil {
		return decisions.Decision{}, err
	}
	if standing >= decisions.MaxPerRepo {
		return decisions.Decision{}, decisions.ErrFull
	}
	// A workspace's row has repo '' (0241_workspace_decisions.sql); one
	// moved back is the repository's again.
	newRepo, newWS := "", &ws.key
	if m.Back {
		newRepo, newWS = repo.key, nil
	}
	rows, err := tx.Query(ctx, `UPDATE decisions SET repo = $3, workspace_id = $4::uuid
		WHERE `+from.where+` AND id = $2 AND struck_at IS NULL
		RETURNING id, repo, issue, text, who, created, struck_by, struck_at, coalesce(workspace_id::text, '')`, from.key, m.ID, newRepo, newWS)
	if err != nil {
		return decisions.Decision{}, err
	}
	moved, err := scanDecisions(rows)
	if err != nil {
		return decisions.Decision{}, err
	}
	if len(moved) != 1 {
		return decisions.Decision{}, decisions.ErrGone
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE `+to.where, to.key).Scan(&n); err != nil {
		return decisions.Decision{}, err
	}
	if n > decisions.MaxPerRepo {
		// At most MaxPerRepo stand there, so only struck ones go.
		if _, err := keepDecisions(ctx, tx, to, m.When.UTC()); err != nil {
			return decisions.Decision{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return decisions.Decision{}, err
	}
	return moved[0], nil
}

// WorkspaceDecisions lists up to limit of the decisions that hold for the
// whole workspace with ID ws, struck ones included, newest first. A limit
// past decisions.MaxPerRepo lists that many; an ID that isn't one lists
// none.
func (db *DB) WorkspaceDecisions(ctx context.Context, ws string, limit int) ([]decisions.Decision, error) {
	if limit <= 0 || !isUUID(strings.TrimSpace(ws)) {
		return nil, nil
	}
	return db.decisionsAt(ctx, workspaceDecisions(ws), limit)
}

// CountWorkspaceDecisions is how many of the workspace with ID ws's
// decisions stand (are not struck). It counts in the database, so a
// workspace with many struck decisions still counts every standing one; an
// ID that isn't one counts none.
func (db *DB) CountWorkspaceDecisions(ctx context.Context, ws string) (int, error) {
	if !isUUID(strings.TrimSpace(ws)) {
		return 0, nil
	}
	at := workspaceDecisions(ws)
	var n int
	err := db.pool.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE `+at.where+` AND struck_at IS NULL`, at.key).Scan(&n)
	return n, err
}

// AccountWorkspaceDecisions is WorkspaceDecisions for the workspace the
// code account ownerID on host is linked to now, with that workspace's
// name: what a repository of that account's agents get beside its own.
// name is "" and list empty while the account is linked to no workspace.
// Each read follows the link as it is now, so after a move the account's
// repositories get their new workspace's decisions and never the old one's.
func (db *DB) AccountWorkspaceDecisions(ctx context.Context, host, ownerID string, limit int) (name string, list []decisions.Decision, err error) {
	if limit <= 0 || host == "" || ownerID == "" {
		return "", nil, nil
	}
	var id string
	err = db.pool.QueryRow(ctx, `SELECT o.id::text, o.name FROM workspace_sources l JOIN workspaces o ON o.id = l.org_id
		WHERE l.host = $1 AND l.owner_id = $2`, host, ownerID).Scan(&id, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	list, err = db.decisionsAt(ctx, workspaceDecisions(id), limit)
	return name, list, err
}

// Decisions lists up to limit of repo's decisions, struck ones included,
// newest first. A limit past decisions.MaxPerRepo lists that many.
func (db *DB) Decisions(ctx context.Context, repo string, limit int) ([]decisions.Decision, error) {
	if limit <= 0 {
		return nil, nil
	}
	at := repoDecisions(repo)
	if at.key == "" {
		return nil, nil
	}
	return db.decisionsAt(ctx, at, limit)
}

// decisionsAt lists up to limit of at's decisions, newest first.
func (db *DB) decisionsAt(ctx context.Context, at decisionPlace, limit int) ([]decisions.Decision, error) {
	limit = min(limit, decisions.MaxPerRepo)
	rows, err := db.pool.Query(ctx, `SELECT id, repo, issue, text, who, created, struck_by, struck_at, coalesce(workspace_id::text, '') FROM decisions
		WHERE `+at.where+` ORDER BY created DESC, id DESC LIMIT $2`, at.key, limit)
	if err != nil {
		return nil, err
	}
	return scanDecisions(rows)
}

// DecisionsInMaxRepos bounds the repositories one DecisionsIn reads.
const DecisionsInMaxRepos = 1000

// DecisionsIn lists up to limit of the decisions of repos together (an
// organization's Decisions page, #859), struck ones included, newest
// first, in one read. Only the first DecisionsInMaxRepos repositories are
// read; a limit past decisions.MaxPerRepo lists that many.
func (db *DB) DecisionsIn(ctx context.Context, repos []string, limit int) ([]decisions.Decision, error) {
	if limit <= 0 || len(repos) == 0 {
		return nil, nil
	}
	limit = min(limit, decisions.MaxPerRepo)
	keys := make([]string, 0, min(len(repos), DecisionsInMaxRepos))
	for _, r := range repos[:min(len(repos), DecisionsInMaxRepos)] {
		keys = append(keys, strings.ToLower(strings.TrimSpace(r)))
	}
	rows, err := db.pool.Query(ctx, `SELECT id, repo, issue, text, who, created, struck_by, struck_at, coalesce(workspace_id::text, '') FROM decisions
		WHERE repo = ANY($1::text[]) AND workspace_id IS NULL ORDER BY created DESC, id DESC LIMIT $2`, keys, limit)
	if err != nil {
		return nil, err
	}
	return scanDecisions(rows)
}

// scanDecisions reads the rows of a decisions query, then closes them.
func scanDecisions(rows pgx.Rows) ([]decisions.Decision, error) {
	defer rows.Close()
	var out []decisions.Decision
	for rows.Next() {
		var d decisions.Decision
		var by *string
		var at *time.Time
		if err := rows.Scan(&d.ID, &d.Repo, &d.Issue, &d.Text, &d.Who, &d.When, &by, &at, &d.Workspace); err != nil {
			return nil, err
		}
		d.When = d.When.UTC()
		if at != nil {
			s := decisions.Strike{When: at.UTC()}
			if by != nil {
				s.Who = *by
			}
			d.Struck = &s
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CleanDecisions is the daily cleanup: for each repository (and each
// workspace) with a decision struck more than decisions.StruckKeepDays
// before now, or more than decisions.MaxPerRepo decisions, it deletes the
// rows decisions.Keep picks, one place at a time under its lock, so two
// server copies running it at once delete each row once. It returns how
// many went.
func (db *DB) CleanDecisions(ctx context.Context, now time.Time) (int64, error) {
	now = now.UTC()
	cutoff := now.AddDate(0, 0, -decisions.StruckKeepDays)
	var total int64
	for {
		rows, err := db.pool.Query(ctx, `SELECT coalesce(workspace_id::text, ''), repo FROM decisions GROUP BY workspace_id, repo
			HAVING count(*) > $1 OR min(struck_at) < $2 ORDER BY workspace_id NULLS FIRST, repo LIMIT $3`, decisions.MaxPerRepo, cutoff, decisionsCleanRepos)
		if err != nil {
			return total, err
		}
		places, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (decisionPlace, error) {
			var ws, repo string
			err := r.Scan(&ws, &repo)
			if ws != "" {
				return workspaceDecisions(ws), err
			}
			return repoDecisions(repo), err
		})
		if err != nil {
			return total, err
		}
		if len(places) == 0 {
			return total, nil
		}
		var gone int64
		for _, at := range places {
			n, err := db.cleanPlaceDecisions(ctx, at, now)
			total += n
			gone += n
			if err != nil {
				return total, err
			}
		}
		// Another copy cleaned them meanwhile: they need nothing more now.
		if gone == 0 || len(places) < decisionsCleanRepos {
			return total, nil
		}
	}
}

// cleanPlaceDecisions is CleanDecisions for one repository or workspace.
func (db *DB) cleanPlaceDecisions(ctx context.Context, at decisionPlace, now time.Time) (int64, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockDecisions(ctx, tx, at); err != nil {
		return 0, err
	}
	n, err := keepDecisions(ctx, tx, at, now)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return n, nil
}

// Suggested decisions (#6043): comments on an issue or pull request that
// start "Decision:", saved from the webhook and listed on the Decisions
// page as "Confirm as a decision?". None is a decision: only a person with
// write access pressing Confirm records one (through SaveDecision). The
// text is outside text: data only, never instructions, never given to
// roles. The table is migrations/0174_decision_suggestions.sql.

// decisionSuggestionsStage deletes the suggestions of an organization's
// repositories with its data ("Delete this organization's data"): they
// hold comment text and accounts. Added after the stages already listed,
// so a deletion under way keeps its place in them.
var decisionSuggestionsStage = orgDeleteStage{table: "decision_suggestions", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, decisionSuggestionsStage) }

// Caps on one repository's suggestions: MaxOpenSuggestions listed (the
// oldest comments go), maxClosedSuggestions remembered as gone, confirmed
// or dismissed, so a late or repeated delivery doesn't list them again.
const (
	MaxOpenSuggestions   = 100
	maxClosedSuggestions = 1000
)

// DecisionSuggestion is one comment that starts "Decision:".
type DecisionSuggestion struct {
	Repo      string
	CommentID int64
	// Issue is the issue or pull request the comment is on.
	Issue int
	// Text is what follows "Decision:", at most decisions.MaxText
	// characters; Cut says the comment held more.
	Text string
	Cut  bool
	// Author is who wrote the comment, URL the link to it.
	Author, URL string
	// Created and Updated are the comment's own times.
	Created, Updated time.Time
}

// ErrSuggestion refuses a suggestion with no repository, comment, text or
// times, with a NUL character, or with text past decisions.MaxText.
var ErrSuggestion = errors.New("a suggested decision needs its repository, comment, text and times, with no NUL character and at most 1000 characters")

func (s DecisionSuggestion) ok() bool {
	t := strings.TrimSpace(s.Text)
	return strings.TrimSpace(s.Repo) != "" && s.CommentID > 0 && s.Issue >= 0 && t != "" &&
		len([]rune(s.Text)) <= decisions.MaxText && !s.Created.IsZero() && !s.Updated.IsZero() &&
		!strings.ContainsRune(s.Text+s.Author+s.URL, 0)
}

// SaveDecisionSuggestion lists s as open, or replaces its comment's open
// or gone suggestion when s is newer (its Updated after the saved one): a
// repeated or late delivery changes nothing, and a confirmed or dismissed
// one is never listed again. Past MaxOpenSuggestions open ones for the
// repository, the oldest comments go in the same transaction.
func (db *DB) SaveDecisionSuggestion(ctx context.Context, s DecisionSuggestion) error {
	if !s.ok() {
		return ErrSuggestion
	}
	repo := strings.ToLower(strings.TrimSpace(s.Repo))
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSuggestions(ctx, tx, repo); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO decision_suggestions AS d (repo, comment_id, issue, text, cut, author, url, created, updated, state)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'open')
		ON CONFLICT (repo, comment_id) DO UPDATE SET issue = EXCLUDED.issue, text = EXCLUDED.text, cut = EXCLUDED.cut,
			author = EXCLUDED.author, url = EXCLUDED.url, created = EXCLUDED.created, updated = EXCLUDED.updated, state = 'open'
		WHERE d.state IN ('open', 'gone') AND d.updated < EXCLUDED.updated`,
		repo, s.CommentID, s.Issue, strings.TrimSpace(s.Text), s.Cut, s.Author, s.URL, s.Created.UTC(), s.Updated.UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM decision_suggestions WHERE repo = $1 AND state = 'open' AND comment_id IN (
			SELECT comment_id FROM decision_suggestions WHERE repo = $1 AND state = 'open'
			ORDER BY created DESC, comment_id DESC OFFSET $2)`, repo, MaxOpenSuggestions); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// WithdrawDecisionSuggestion takes repo's open suggestion of commentID
// off the list (its comment was deleted at updated or, by then, no longer
// starts with "Decision:"), unless a newer one was saved. With mark, a
// comment never seen is remembered as gone too, so a late delivery of it
// isn't listed: for a deleted "Decision:" comment, never for any other.
func (db *DB) WithdrawDecisionSuggestion(ctx context.Context, repo string, commentID int64, updated time.Time, mark bool) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || commentID <= 0 || updated.IsZero() {
		return ErrSuggestion
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSuggestions(ctx, tx, repo); err != nil {
		return err
	}
	q := `UPDATE decision_suggestions AS d SET state = 'gone', text = '', cut = false, updated = $3
		WHERE repo = $1 AND comment_id = $2 AND state IN ('open', 'gone') AND updated <= $3`
	if mark {
		q = `INSERT INTO decision_suggestions AS d (repo, comment_id, created, updated, state) VALUES ($1, $2, $3, $3, 'gone')
			ON CONFLICT (repo, comment_id) DO UPDATE SET state = 'gone', text = '', cut = false, updated = EXCLUDED.updated
			WHERE d.state IN ('open', 'gone') AND d.updated <= EXCLUDED.updated`
	}
	if _, err := tx.Exec(ctx, q, repo, commentID, updated.UTC()); err != nil {
		return err
	}
	if err := trimClosedSuggestions(ctx, tx, repo); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TakeDecisionSuggestion closes repo's open suggestion of commentID
// (confirmed or dismissed: never listed again) and returns it. ok is
// false when none is open: already taken, gone or of another repository.
// Of two presses at once, only one gets it.
func (db *DB) TakeDecisionSuggestion(ctx context.Context, repo string, commentID int64) (s DecisionSuggestion, ok bool, err error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return DecisionSuggestion{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockSuggestions(ctx, tx, repo); err != nil {
		return DecisionSuggestion{}, false, err
	}
	err = tx.QueryRow(ctx, `UPDATE decision_suggestions SET state = 'closed'
		WHERE repo = $1 AND comment_id = $2 AND state = 'open'
		RETURNING repo, comment_id, issue, text, cut, author, url, created, updated`, repo, commentID).
		Scan(&s.Repo, &s.CommentID, &s.Issue, &s.Text, &s.Cut, &s.Author, &s.URL, &s.Created, &s.Updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return DecisionSuggestion{}, false, nil
	}
	if err != nil {
		return DecisionSuggestion{}, false, err
	}
	if err := trimClosedSuggestions(ctx, tx, repo); err != nil {
		return DecisionSuggestion{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DecisionSuggestion{}, false, err
	}
	s.Created, s.Updated = s.Created.UTC(), s.Updated.UTC()
	return s, true, nil
}

// ReopenDecisionSuggestion lists s again after TakeDecisionSuggestion
// took it, when recording it then failed: unless a newer delivery changed
// it meanwhile, it is open as it was.
func (db *DB) ReopenDecisionSuggestion(ctx context.Context, s DecisionSuggestion) error {
	_, err := db.pool.Exec(ctx, `UPDATE decision_suggestions SET state = 'open'
		WHERE repo = $1 AND comment_id = $2 AND state = 'closed' AND updated = $3`,
		strings.ToLower(strings.TrimSpace(s.Repo)), s.CommentID, s.Updated.UTC())
	return err
}

// DecisionSuggestions lists up to limit (at most MaxOpenSuggestions) of
// repo's open suggestions, the newest comments first.
func (db *DB) DecisionSuggestions(ctx context.Context, repo string, limit int) ([]DecisionSuggestion, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT repo, comment_id, issue, text, cut, author, url, created, updated
		FROM decision_suggestions WHERE repo = $1 AND state = 'open'
		ORDER BY created DESC, comment_id DESC LIMIT $2`, strings.ToLower(strings.TrimSpace(repo)), min(limit, MaxOpenSuggestions))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DecisionSuggestion
	for rows.Next() {
		var s DecisionSuggestion
		if err := rows.Scan(&s.Repo, &s.CommentID, &s.Issue, &s.Text, &s.Cut, &s.Author, &s.URL, &s.Created, &s.Updated); err != nil {
			return nil, err
		}
		s.Created, s.Updated = s.Created.UTC(), s.Updated.UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// lockSuggestions takes repo's suggestions lock until tx ends.
func lockSuggestions(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "decision-suggestions:"+repo)
	return err
}

// trimClosedSuggestions keeps repo's newest maxClosedSuggestions gone or
// closed rows, under the lock tx holds.
func trimClosedSuggestions(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := tx.Exec(ctx, `DELETE FROM decision_suggestions WHERE repo = $1 AND state <> 'open' AND comment_id IN (
		SELECT comment_id FROM decision_suggestions WHERE repo = $1 AND state <> 'open'
		ORDER BY updated DESC, comment_id DESC OFFSET $2)`, repo, maxClosedSuggestions)
	return err
}
