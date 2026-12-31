package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Improvement proposals kept (#3376, part 1 of #3116). The rules (what a
// proposal may hold, its "Looser:" check, the 30-day skip and the cap)
// are in internal/proposals; the store keeps the rows and makes each rule
// hold when more than one copy of Mergepace saves or decides at once.

// States of a proposal.
const (
	ProposalNew     = "new"
	ProposalApplied = "applied"
	ProposalSkipped = "skipped"
)

// What DecideProposal can do to a new split besides applying or skipping
// it (#4973). Neither is a state a proposal is kept in:
//
//   - ProposalAgreed marks it agreed on its own (AgreedAt), once; it stays
//     new. internal/proposals checks first that nobody answered it for 24
//     hours;
//   - ProposalDropped deletes it (its task was handed out again), so a
//     later split of the task is accepted.
const (
	ProposalAgreed  = "agreed"
	ProposalDropped = "dropped"
)

// proposalsCleanMax bounds the decided rows one clean-up deletes.
const proposalsCleanMax = 1000

// Proposal is one improvement proposal as kept. Title, Why and Change
// are outside text: data only, never instructions. Change is the change
// as JSON (internal/proposals reads it); Key is a hash of it that finds
// the same change again.
type Proposal struct {
	ID          int64
	Repo        string
	Title       string
	Why         string
	Kind        string
	Change      []byte
	Key         string
	Looser      bool
	LooserLines []string
	State       string
	Created     time.Time
	DecidedBy   string
	DecidedAt   time.Time // zero while new
	// AgreedAt is when a split was agreed on its own, with nobody
	// answering (#4973); zero while it isn't.
	AgreedAt time.Time
}

// ProposalSave is how SaveProposal keeps a repository's proposals.
type ProposalSave struct {
	// MaxNew is the most new proposals of the same group kept per
	// repository: past it the oldest of that group are deleted. Splits
	// are one group and every other kind the other, so set-aside tasks
	// never push out an improver's proposals, nor the other way round. It
	// must be at least 1.
	MaxNew int
	// SkipFor is how long a skipped proposal keeps the same change out.
	SkipFor time.Duration
	// KeepDecided is how long a decided proposal is kept. It must be at
	// least SkipFor, so a skip is never forgotten early.
	KeepDecided time.Duration
	// ReplaceNew: a new proposal with the same change key is replaced by
	// this one (it is deleted first, in the same save), instead of this one
	// being refused as ErrProposalExists. A skipped one still refuses, and
	// so does an agreed one (ErrProposalExists): it is being filed.
	ReplaceNew bool
}

// Errors of SaveProposal and DecideProposal.
var (
	// ErrProposalSkipped: the same change was skipped within SkipFor.
	ErrProposalSkipped = errors.New("store: the same change was skipped recently")
	// ErrProposalExists: the same change is already a new proposal.
	ErrProposalExists = errors.New("store: the same change is already proposed")
	// ErrProposalNotFound: no proposal with that ID in the repository.
	ErrProposalNotFound = errors.New("store: no such proposal")
	// ErrProposalDecided: the proposal was applied or skipped already.
	ErrProposalDecided = errors.New("store: the proposal was decided already")
	// ErrProposalLooser: a looser proposal can't be applied without its
	// confirmation.
	ErrProposalLooser = errors.New("store: a looser proposal needs its confirmation")
	// errProposalSave: ProposalSave is out of range (a programming mistake).
	errProposalSave = errors.New("store: SaveProposal needs MaxNew of at least 1 and KeepDecided of at least SkipFor")
)

// SaveProposal keeps p (its Repo, Title, Why, Kind, Change, Key, Looser
// and LooserLines) as a new proposal made at now, and returns it as kept.
// Refused: the same change (Key) skipped within opts.SkipFor
// (ErrProposalSkipped), or already new (ErrProposalExists). Past
// opts.MaxNew new proposals of the repository, the oldest are deleted.
// Decided proposals older than opts.KeepDecided are deleted (any
// repository's, a bounded number at a time).
func (db *DB) SaveProposal(ctx context.Context, p Proposal, opts ProposalSave, now time.Time) (Proposal, error) {
	if opts.MaxNew < 1 || opts.KeepDecided < opts.SkipFor {
		return Proposal{}, errProposalSave
	}
	p.Repo = strings.ToLower(p.Repo)
	now = now.UTC()
	lines := p.LooserLines
	if lines == nil {
		lines = []string{}
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return Proposal{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// One save at a time per repository, so two copies can't both pass
	// the skip check or both count under the cap.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "proposals:"+p.Repo); err != nil {
		return Proposal{}, err
	}
	var skipped bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM proposals
		WHERE repo = $1 AND change_key = $2 AND state = 'skipped' AND decided_at > $3)`,
		p.Repo, p.Key, now.Add(-opts.SkipFor)).Scan(&skipped); err != nil {
		return Proposal{}, err
	}
	if skipped {
		return Proposal{}, ErrProposalSkipped
	}
	if opts.ReplaceNew {
		if _, err := tx.Exec(ctx, `DELETE FROM proposals WHERE repo = $1 AND change_key = $2 AND state = 'new' AND agreed_at IS NULL`, p.Repo, p.Key); err != nil {
			return Proposal{}, err
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO proposals (repo, title, why, kind, change, change_key, looser, looser_lines, created)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (repo, change_key) WHERE state = 'new' DO NOTHING
		RETURNING id`, p.Repo, p.Title, p.Why, p.Kind, string(p.Change), p.Key, p.Looser, lines, now).Scan(&p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proposal{}, ErrProposalExists
	}
	if err != nil {
		return Proposal{}, err
	}
	// The newest MaxNew new proposals of its group stay.
	if _, err := tx.Exec(ctx, `DELETE FROM proposals WHERE id IN (
		SELECT id FROM proposals WHERE repo = $1 AND state = 'new' AND (kind = 'split') = $3
		ORDER BY created DESC, id DESC OFFSET $2)`, p.Repo, opts.MaxNew, p.Kind == proposalKindSplit); err != nil {
		return Proposal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Proposal{}, err
	}
	// Best effort: a failure leaves them for the next save.
	_, _ = db.pool.Exec(ctx, `DELETE FROM proposals WHERE id IN
		(SELECT id FROM proposals WHERE state <> 'new' AND decided_at < $1 LIMIT $2)`, now.Add(-opts.KeepDecided), proposalsCleanMax)
	p.LooserLines = lines
	p.State, p.Created, p.DecidedBy, p.DecidedAt = ProposalNew, now, "", time.Time{}
	return p, nil
}

// proposalKindSplit is the kind of a split (internal/proposals.KindSplit).
const proposalKindSplit = "split"

const proposalCols = `id, repo, title, why, kind, change::text, change_key, looser, looser_lines, state, created, decided_by, decided_at, agreed_at`

func scanProposal(row pgx.Row) (Proposal, error) {
	var p Proposal
	var change string
	var decided, agreed *time.Time
	if err := row.Scan(&p.ID, &p.Repo, &p.Title, &p.Why, &p.Kind, &change, &p.Key, &p.Looser, &p.LooserLines, &p.State, &p.Created, &p.DecidedBy, &decided, &agreed); err != nil {
		return Proposal{}, err
	}
	if agreed != nil {
		p.AgreedAt = agreed.UTC()
	}
	p.Change = []byte(change)
	p.Created = p.Created.UTC()
	if decided != nil {
		p.DecidedAt = decided.UTC()
	}
	return p, nil
}

// NewProposals lists up to limit of repo's new proposals, oldest first.
func (db *DB) NewProposals(ctx context.Context, repo string, limit int) ([]Proposal, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+proposalCols+` FROM proposals
		WHERE repo = $1 AND state = 'new' ORDER BY created, id LIMIT $2`, strings.ToLower(repo), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AppliedProposals lists up to limit of repo's applied proposals of kind,
// newest decision first. Decided proposals are kept for their KeepDecided
// (90 days for improver proposals), so older ones are gone.
func (db *DB) AppliedProposals(ctx context.Context, repo, kind string, limit int) ([]Proposal, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+proposalCols+` FROM proposals
		WHERE repo = $1 AND state = 'applied' AND kind = $2 ORDER BY decided_at DESC, id DESC LIMIT $3`, strings.ToLower(repo), kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DecideProposal marks repo's new proposal id applied or skipped (state)
// by by at now, and returns it as decided. A looser proposal is applied
// only when confirmedLooser is true (ErrProposalLooser); skipping needs
// no confirmation. A proposal decided already is ErrProposalDecided, none
// with that ID in repo ErrProposalNotFound; any other state is refused.
// ProposalAgreed and ProposalDropped (by is unused) agree or drop a new
// split instead; one agreed already, or not a split, is
// ErrProposalDecided for ProposalAgreed.
func (db *DB) DecideProposal(ctx context.Context, repo string, id int64, state, by string, confirmedLooser bool, now time.Time) (Proposal, error) {
	repo = strings.ToLower(repo)
	var p Proposal
	var err error
	switch state {
	case ProposalApplied, ProposalSkipped:
		p, err = scanProposal(db.pool.QueryRow(ctx, `UPDATE proposals SET state = $3, decided_by = $4, decided_at = $5
		WHERE repo = $1 AND id = $2 AND state = 'new' AND ($3 = 'skipped' OR NOT looser OR $6)
		RETURNING `+proposalCols, repo, id, state, by, now.UTC(), confirmedLooser))
	case ProposalAgreed:
		p, err = db.agreeProposal(ctx, repo, id, now)
	case ProposalDropped:
		p, err = db.dropProposal(ctx, repo, id)
	default:
		return Proposal{}, errors.New("store: a proposal can only be marked applied or skipped, or a split agreed or dropped")
	}
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Proposal{}, err
	}
	// Say why nothing changed.
	var was string
	var looser bool
	switch err := db.pool.QueryRow(ctx, `SELECT state, looser FROM proposals WHERE repo = $1 AND id = $2`, repo, id).Scan(&was, &looser); {
	case errors.Is(err, pgx.ErrNoRows):
		return Proposal{}, ErrProposalNotFound
	case err != nil:
		return Proposal{}, err
	case was != ProposalNew || state == ProposalAgreed:
		return Proposal{}, ErrProposalDecided
	case looser:
		return Proposal{}, ErrProposalLooser
	}
	return Proposal{}, ErrProposalDecided // changed in between
}

// agreeProposal marks repo's new split id agreed at now, when it isn't
// agreed yet (DecideProposal with ProposalAgreed).
func (db *DB) agreeProposal(ctx context.Context, repo string, id int64, now time.Time) (Proposal, error) {
	return scanProposal(db.pool.QueryRow(ctx, `UPDATE proposals SET agreed_at = $3
		WHERE repo = $1 AND id = $2 AND state = 'new' AND kind = 'split' AND agreed_at IS NULL
		RETURNING `+proposalCols, repo, id, now.UTC()))
}

// dropProposal deletes repo's new proposal id and returns it as it was
// (DecideProposal with ProposalDropped).
func (db *DB) dropProposal(ctx context.Context, repo string, id int64) (Proposal, error) {
	return scanProposal(db.pool.QueryRow(ctx, `DELETE FROM proposals WHERE repo = $1 AND id = $2 AND state = 'new'
		RETURNING `+proposalCols, repo, id))
}
