package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
)

// The levels references are saved at (agent_references.level): the
// server's, an organization's, a project's and a repository's.
const (
	RefLevelServer       = agentrules.LevelServer
	RefLevelOrganization = agentrules.LevelOrganization
	RefLevelProject      = agentrules.LevelProject
	RefLevelRepository   = agentrules.LevelRepository
)

// RefAt is where an organization's or a project's references are saved, as
// SaveReferences, References and ReferencesHeld take it: the
// organization's login (what the 10 MB cap counts against, as for its
// repositories) and the level's key (levels.Ref.ID: the organization's
// host and owner ID, or the project's ID), "acme/github.com:5". It is
// saved whole, as a repository's name is, so "Delete this organization's
// data" takes them with its repositories'.
func RefAt(org, key string) string {
	return strings.ToLower(strings.TrimSpace(org)) + "/" + strings.ToLower(strings.TrimSpace(key))
}

// referencesOrgLock is the advisory lock on one organization's references
// (or the server level's, org ""): saves of every level in it take it, so
// two copies never both add past the cap.
const referencesOrgLock = `hashtextextended('agent_references_org:' || $1::text, 0)`

// referenceLock is the advisory lock on one reference: its read and pin
// move run under it, so two copies never read or move one reference at once.
const referenceLock = `hashtextextended('agent_reference:' || ($1::bigint)::text, 0)`

// StoredReference is one saved reference: the level it is listed at
// (Level, and the repository in lower case for RefLevelRepository), the
// organization its text counts against ("" for the server level), the
// reference as the level lists it, and what Mergepace read of it.
type StoredReference struct {
	ID    int64
	Level string
	Repo  string
	Org   string
	agentrules.Reference
	agentrules.Pinned
	AddedAt time.Time
	// Target is the repository a git reference reads, as its first read
	// found it (zero before that read, and for every other source).
	Target ReferenceTarget
	// PushHead and PushBy are the push that asked for a read
	// (NoteReferencePush): the commit a push to a branch with required
	// reviews put there, and who moved it in words ("push to protected
	// main by octo"); both "" when no such push waits for a read.
	PushHead, PushBy string
	// LastGood is when its source last answered a read of it well (no
	// error, and it may be sent): the day its text was last read, as
	// people and agents are told it. Zero when no read worked since it was
	// saved (#1364: one read before then doesn't know it).
	LastGood time.Time
}

// ReferenceTarget is the repository a git reference reads, by its stable
// ID on its code host (docs/design/projects, "Who may read what": "git
// references are stored by the referenced repository's ID"): Host is the
// code host ("github.com"), RepoID the repository's ID there, OwnerID the
// ID of the organization it belonged to at the first read (the one the
// rule allows) and Public whether it was public then. Foreign is whether
// it belonged to another organization than the level's then: a public
// repository, allowed for skills only, whose new versions are always held
// (MovedByPush) and which must stay public to be served. It is saved at the
// reference's first read and never changed by a later one, so a rename,
// or another repository taking the old name, never points the reference
// elsewhere.
type ReferenceTarget struct {
	Host, RepoID, OwnerID string
	Public, Foreign       bool
}

// Known is whether t names a repository.
func (t ReferenceTarget) Known() bool { return t.Host != "" && t.RepoID != "" }

// ErrReferencesFull is SaveReferences' refusal of a new reference while the
// level's organization already holds agentrules.MaxReferenceBytes; its
// message says so in plain words (agentrules.FullMessage).
type ErrReferencesFull struct{ Holder string }

func (e ErrReferencesFull) Error() string { return agentrules.FullMessage(e.Holder) }

// referenceLevel checks a level and returns its repository key and
// organization.
func referenceLevel(level, repo string) (string, string, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	switch level {
	case RefLevelServer:
		if repo != "" {
			return "", "", errors.New("server references name no repository")
		}
		return "", "", nil
	case RefLevelRepository:
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || name == "" {
			return "", "", fmt.Errorf("repository references need owner/name, not %q", repo)
		}
		return repo, owner, nil
	case RefLevelOrganization, RefLevelProject:
		org, key, ok := strings.Cut(repo, "/")
		if !ok || org == "" || key == "" || strings.Contains(key, "/") {
			return "", "", fmt.Errorf("%s references need the organization and the level's key (RefAt), not %q", level, repo)
		}
		return org + "/" + key, org, nil
	}
	return "", "", fmt.Errorf("unknown references level %q", level)
}

// holderOf is how a refusal names an organization: its login, or "this
// server" for the server level.
func holderOf(org string) string {
	if org == "" {
		return "this server"
	}
	return org
}

// SaveReferences makes level's saved references (repo: the repository,
// for RefLevelRepository; RefAt for an organization's or a project's; ""
// for the server) exactly refs, in their order:
// a reference no longer listed goes with its text, a listed one keeps its
// pin and text (its title, place and a skill's name, when and roles follow
// refs; one that became a skill or stopped being one is read again, as a
// new one: a skill is read as a folder), and a new one is added,
// due to be read at now, with refs' AddedBy as who added it. refs must
// already pass agentrules.CheckReferences; more than MaxReferences is
// refused. Adding one while the level's organization already holds
// agentrules.MaxReferenceBytes is refused with ErrReferencesFull and
// nothing changes; removing is always allowed. It reports whether anything
// changed.
func (db *DB) SaveReferences(ctx context.Context, level, repo string, refs []agentrules.Reference, now time.Time) (bool, error) {
	repo, org, err := referenceLevel(level, repo)
	if err != nil {
		return false, err
	}
	refs = agentrules.CleanReferences(refs)
	if len(refs) > agentrules.MaxReferences {
		where := repo
		if level != RefLevelRepository {
			where = holderOf(org)
		}
		return false, fmt.Errorf("References at %s are %d; the most is %d. Remove one first.", where, len(refs), agentrules.MaxReferences)
	}
	changed := false
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referencesOrgLock+`)`, org); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT id, source, address, title, position, kind, skill_name, skill_when, skill_roles,
				must_read, follow, files
			FROM agent_references WHERE repo = $1 AND level = $2`, repo, level)
		if err != nil {
			return err
		}
		type had struct {
			id       int64
			ref      agentrules.Reference
			position int
		}
		saved := map[string]had{}
		var id int64
		var src, addr, title, kind, name, when string
		var roles, files []string
		var pos int
		var must, follow bool
		_, err = pgx.ForEachRow(rows, []any{&id, &src, &addr, &title, &pos, &kind, &name, &when, &roles, &must, &follow, &files}, func() error {
			r := agentrules.Reference{Source: src, Address: addr, Title: title, Kind: kind, Name: name, When: when, Roles: rolesOf(roles),
				MustRead: must, Version: versionOf(follow), Files: rolesOf(files)}
			saved[r.Key()] = had{id, r, pos}
			return nil
		})
		if err != nil {
			return err
		}
		keep := map[string]bool{}
		var added []int
		for i, r := range refs {
			k := r.Key()
			keep[k] = true
			h, ok := saved[k]
			switch {
			case ok && h.ref.Kind != r.Kind:
				// Read again as what it is now: drop the old row first.
				if _, err := tx.Exec(ctx, `DELETE FROM agent_references WHERE id = $1`, h.id); err != nil {
					return err
				}
				delete(saved, k)
				added = append(added, i)
			case !ok:
				added = append(added, i)
			case h.ref.Title != r.Title || h.position != i || h.ref.Name != r.Name || h.ref.When != r.When || !slices.Equal(h.ref.Roles, r.Roles) ||
				h.ref.MustRead != r.MustRead || h.ref.Version != r.Version || !slices.Equal(h.ref.Files, r.Files):
				if _, err := tx.Exec(ctx, `UPDATE agent_references SET title = $2, position = $3, skill_name = $4, skill_when = $5, skill_roles = $6,
						must_read = $7, follow = $8, files = $9 WHERE id = $1`,
					h.id, r.Title, i, r.Name, r.When, rolesCol(r.Roles), r.MustRead, !r.Stays(), rolesCol(r.Files)); err != nil {
					return err
				}
				changed = true
			}
		}
		for k, h := range saved {
			if keep[k] {
				continue
			}
			if _, err := tx.Exec(ctx, `DELETE FROM agent_references WHERE id = $1`, h.id); err != nil {
				return err
			}
			changed = true
		}
		if len(added) == 0 {
			return nil
		}
		var held int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM agent_references WHERE org = $1`, org).Scan(&held); err != nil {
			return err
		}
		if held >= agentrules.MaxReferenceBytes {
			return ErrReferencesFull{Holder: holderOf(org)}
		}
		for _, i := range added {
			r := refs[i]
			if _, err := tx.Exec(ctx, `INSERT INTO agent_references
					(level, repo, org, position, source, address, title, state, next_read, added_by, added_at,
					kind, skill_name, skill_when, skill_roles, must_read, follow, files)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $9, $11, $12, $13, $14, $15, $16, $17)`,
				level, repo, org, i, r.Source, r.Address, r.Title, agentrules.StateNew, now.UTC(), r.AddedBy,
				r.Kind, r.Name, r.When, rolesCol(r.Roles), r.MustRead, !r.Stays(), rolesCol(r.Files)); err != nil {
				return err
			}
		}
		changed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// referenceColumns are the columns scanReference reads, in its order.
const referenceColumns = `id, level, repo, org, source, address, title, added_by, added_at,
	pin, pinned_text, held_pin, held_text, last_read, next_read, state, problem,
	ref_host, ref_repo_id, ref_owner_id, ref_public, push_head, push_by,
	kind, skill_name, skill_when, skill_roles, ref_foreign, must_read, follow, files, last_good`

// scanReference reads one row of referenceColumns.
func scanReference(row pgx.Row) (StoredReference, error) {
	var r StoredReference
	var last, next, good *time.Time
	var roles, files []string
	var follow bool
	err := row.Scan(&r.ID, &r.Level, &r.Repo, &r.Org, &r.Source, &r.Address, &r.Title, &r.AddedBy, &r.AddedAt,
		&r.Pin, &r.PinnedText, &r.HeldPin, &r.HeldText, &last, &next, &r.State, &r.Problem,
		&r.Target.Host, &r.Target.RepoID, &r.Target.OwnerID, &r.Target.Public, &r.PushHead, &r.PushBy,
		&r.Kind, &r.Name, &r.When, &roles, &r.Target.Foreign, &r.MustRead, &follow, &files, &good)
	r.Roles, r.Files, r.Version = rolesOf(roles), rolesOf(files), versionOf(follow)
	if last != nil {
		r.LastRead = last.UTC()
	}
	if next != nil {
		r.NextRead = next.UTC()
	}
	r.LastGood = timeOf(good)
	r.AddedAt = r.AddedAt.UTC()
	return r, err
}

// References are level's saved references (repo as for SaveReferences),
// in the order the level lists them, with their pins and text: what a
// restart or another server copy serves, with nothing read again.
func (db *DB) References(ctx context.Context, level, repo string) ([]StoredReference, error) {
	repo, _, err := referenceLevel(level, repo)
	if err != nil {
		return nil, err
	}
	return db.queryReferences(ctx, `WHERE repo = $1 AND level = $2 ORDER BY position, id`, repo, level)
}

// queryReferences are the saved references the SQL after FROM picks
// (where, with its args), in its order.
func (db *DB) queryReferences(ctx context.Context, where string, args ...any) ([]StoredReference, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+referenceColumns+` FROM agent_references `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredReference
	for rows.Next() {
		r, err := scanReference(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DueReferences are the IDs of at most limit references due to be read at
// now (their next read is at or before it), the longest due first.
func (db *DB) DueReferences(ctx context.Context, now time.Time, limit int) ([]int64, error) {
	rows, err := db.pool.Query(ctx, `SELECT id FROM agent_references
		WHERE next_read IS NOT NULL AND next_read <= $1 ORDER BY next_read, id LIMIT $2`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// ReferencePush is a push to the branch a git reference reads, as
// NoteReferencePush saves it. Head is the commit pushed when the code host
// reports the branch protected with required reviews ("" otherwise: the
// read holds what it finds), and By is who moved it in words ("push to
// protected main by octo"), with Head.
type ReferencePush struct {
	Head, By string
}

// NoteReferencePush asks for a read of the references with ids (git
// references whose branch a push moved) at now, and saves push on them,
// so the read moves the pin to push.Head (MovedByPush) on whichever server
// copy reads it, after a restart too. A later push replaces an earlier one
// not read yet: the branch's newest head is what the read finds. Other
// sources' references are left alone.
func (db *DB) NoteReferencePush(ctx context.Context, ids []int64, push ReferencePush, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	if push.Head == "" {
		push.By = ""
	}
	_, err := db.pool.Exec(ctx, `UPDATE agent_references SET push_head = $2, push_by = $3, next_read = $4
		WHERE id = ANY($1) AND source = 'git'`, ids, push.Head, oneLine(push.By), now.UTC())
	return err
}

// MovedByPush is ReadReference's moves for a read a push asked for: the
// pin moves when the version read is the commit a push to a branch with
// required reviews put there (r.PushHead), and is held otherwise (another
// commit came since, or the branch wasn't reported protected). Another
// organization's skill (r.Target.Foreign) is always held: that
// organization's reviews didn't decide for this one.
func MovedByPush(r StoredReference, read agentrules.Read) bool {
	return r.PushHead != "" && !r.Target.Foreign && read.Err == nil && read.Version == r.PushHead
}

// rolesOf is a reference's saved roles or files: nil for none.
func rolesOf(roles []string) []string {
	if len(roles) == 0 {
		return nil
	}
	return roles
}

// versionOf is a reference's version choice as the follow column saves it.
func versionOf(follow bool) string {
	if follow {
		return ""
	}
	return agentrules.VersionStay
}

// rolesCol is roles (or files) as the skill_roles (files) column saves
// them: never NULL.
func rolesCol(roles []string) []string {
	if roles == nil {
		return []string{}
	}
	return roles
}

// ReferenceRead reads one reference from its source: the version and text
// read, or why it couldn't be, and, for a git reference, the repository it
// read (zero when it couldn't tell which). A reference with a saved Target
// is read from that repository, by its ID.
type ReferenceRead func(ctx context.Context, r StoredReference) (agentrules.Read, ReferenceTarget)

// ReadReference reads the reference with id once, under its advisory lock
// so no other server copy reads or moves it meanwhile, and saves what it
// read (agentrules.Pinned.Apply): the first version is pinned, a newer one
// held unless moves says the source's own reviews decided it, an error
// keeps the pin, a read that may not be sent stops it, and text past the
// organization's cap is not kept. next says when it is read again, from
// what was saved and whether a pin is held now. moves is asked with the
// reference as it was before the read and what was read. A pin moved by a
// push (r.PushBy set) is an events.ReferenceMoved event, written in the
// same transaction. The push a read was asked for is cleared once read,
// unless another push was noted while it read: then the reference stays
// due, for that one. It reports the reference as saved and whether it read
// it: false, with nothing read, when another copy holds its lock, it is
// gone, or (unless event) it is no longer due at now: a copy that got the
// same due list as one that has just read it finds its next read moved on.
// event is a read asked for by an event, due or not.
func (db *DB) ReadReference(ctx context.Context, id int64, read ReferenceRead, moves func(StoredReference, agentrules.Read) bool,
	next func(r StoredReference, pinned bool) time.Time, now time.Time, event bool) (StoredReference, bool, error) {
	var out StoredReference
	done := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var got bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+referenceLock+`)`, id).Scan(&got); err != nil {
			return err
		}
		if !got {
			return nil // another copy reads it now
		}
		r, err := scanReference(tx.QueryRow(ctx, `SELECT `+referenceColumns+` FROM agent_references WHERE id = $1`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // removed meanwhile
		}
		if err != nil {
			return err
		}
		if !event && (r.NextRead.IsZero() || r.NextRead.After(now)) {
			return nil // another copy read it since the list was made
		}
		// The read holds no row and no organization lock, so a save of the
		// level never waits on the source. Then, in the order saves take
		// them (organization, then row), the cap is counted with no other
		// save or read of the organization in between.
		res, target := read(ctx, r)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referencesOrgLock+`)`, r.Org); err != nil {
			return err
		}
		var pin, pushHead, pushBy string
		var nextNow *time.Time
		err = tx.QueryRow(ctx, `SELECT pin, push_head, push_by, next_read FROM agent_references WHERE id = $1 FOR UPDATE`, id).
			Scan(&pin, &pushHead, &pushBy, &nextNow)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // removed while it was read
		}
		if err != nil {
			return err
		}
		var others int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM agent_references WHERE org = $1 AND id <> $2`, r.Org, id).Scan(&others); err != nil {
			return err
		}
		mv := moves != nil && moves(r, res)
		p := r.Pinned.Apply(r.Reference, res, mv, agentrules.MaxReferenceBytes-others, holderOf(r.Org), now, time.Time{})
		// A stopped reference counts as holding no pin, so it is read again
		// at its next time rather than waiting for an event.
		p.NextRead = next(r, p.Served() != "")
		var nextAt *time.Time
		if !p.NextRead.IsZero() {
			t := p.NextRead.UTC()
			nextAt = &t
		}
		// A push noted while this read ran (NoteReferencePush) keeps its
		// facts and the reference due: its commit may not be the one read.
		if pushHead != r.PushHead || pushBy != r.PushBy || !sameTime(nextNow, r.NextRead) {
			nextAt, p.NextRead = nextNow, timeOf(nextNow)
		} else if res.Err == nil {
			// A failed read (a temporary host error) keeps the push facts, so
			// the next good read of the pushed commit still moves the pin.
			pushHead, pushBy = "", ""
		}
		// Only a read that worked moves the day its text was read: a
		// failed or stopped one keeps the last good one (#1364).
		if res.Err == nil && !res.Stop {
			r.LastGood = now.UTC()
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_references SET pin = $2, pinned_text = $3, held_pin = $4, held_text = $5,
				size = $6, last_read = $7, next_read = $8, state = $9, problem = $10, push_head = $11, push_by = $12,
				last_good = $13 WHERE id = $1`,
			id, p.Pin, p.PinnedText, p.HeldPin, p.HeldText, p.Size(), p.LastRead, nextAt, p.State, p.Problem, pushHead, pushBy,
			nullTime(r.LastGood)); err != nil {
			return err
		}
		if mv && r.PushBy != "" && p.Pin != r.Pin && p.Pin == res.Version {
			repo := r.Repo
			if r.Level != RefLevelRepository {
				// The server's, an organization's or a project's: the
				// event goes with the repository it reads.
				repo, _, _, _ = sources.GitPlace(r.Address)
			}
			if repo != "" {
				words, login := events.SplitPushBy(r.PushBy)
				if _, err := tx.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, detail, by_person) VALUES ($1, $2, $3, $4, $5, $6)`,
					now.UTC(), repo, events.ReferenceMoved, login, events.ReferenceMovedDetail(r.Ref(), r.Pin, p.Pin, words), events.ByPerson(events.ReferenceMoved)); err != nil {
					return err
				}
			}
		}
		r.PushHead, r.PushBy = pushHead, pushBy
		// The repository is saved at the first read that names it, and
		// never moved by a later one: the row is locked, so two copies
		// never both set it.
		if !r.Target.Known() && target.Known() {
			if _, err := tx.Exec(ctx, `UPDATE agent_references SET ref_host = $2, ref_repo_id = $3, ref_owner_id = $4, ref_public = $5, ref_foreign = $6
					WHERE id = $1 AND ref_repo_id = ''`,
				id, target.Host, target.RepoID, target.OwnerID, target.Public, target.Foreign); err != nil {
				return err
			}
			r.Target = target
		}
		r.Pinned = p
		out, done = r, true
		return nil
	})
	if err != nil {
		return StoredReference{}, false, err
	}
	return out, done, nil
}

// sameTime is whether the saved time a is b (zero: none saved).
func sameTime(a *time.Time, b time.Time) bool {
	return timeOf(a).Equal(b)
}

// ReferencesTo are the saved references, of every level, that read the
// repository with repoID on host (their saved Target), in ID order: what a
// push to that repository or its rename is about, whatever name the
// references' addresses still give it.
func (db *DB) ReferencesTo(ctx context.Context, host, repoID string) ([]StoredReference, error) {
	host, repoID = strings.ToLower(strings.TrimSpace(host)), strings.TrimSpace(repoID)
	if host == "" || repoID == "" {
		return nil, nil
	}
	return db.queryReferences(ctx, `WHERE ref_host = $1 AND ref_repo_id = $2 ORDER BY id`, host, repoID)
}

// ReferencePins are the pins of refs as agentrules.Version hashes them
// (agentrules.PinOf), leaving out those with nothing served (nothing
// pinned yet, or stopped): a pin that moves changes rules_version, a held
// version doesn't.
func ReferencePins(refs []StoredReference) []string {
	var out []string
	for _, r := range refs {
		if p := agentrules.PinOf(r.Reference, r.Served()); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ReferencesHeld is how many bytes of pinned and held text the organization
// of level's references holds (the server's, for RefLevelServer) and its
// name for a message ("this server" or the organization), so a screen can
// refuse a new reference past agentrules.MaxReferenceBytes before saving
// (SaveReferences refuses it too, and remains the check that counts).
func (db *DB) ReferencesHeld(ctx context.Context, level, repo string) (held int64, holder string, err error) {
	_, org, err := referenceLevel(level, repo)
	if err != nil {
		return 0, "", err
	}
	err = db.pool.QueryRow(ctx, `SELECT COALESCE(sum(size), 0) FROM agent_references WHERE org = $1`, org).Scan(&held)
	return held, holderOf(org), err
}

// AcceptReference moves the pin of the reference with id to the version it
// holds (held_pin), when that is still heldPin, the version the person
// looked at: the held text becomes the pinned text and nothing is held. It
// runs under the reference's advisory lock, so it never overlaps a read or
// another copy's accept. It reports the reference as saved and whether it
// moved: false when the reference is gone, nothing is held, or what is held
// is not heldPin (a newer version came meanwhile: show it again). A move
// goes in level's audit in the same transaction, with the reference, its
// old and new pin and by, who accepted it (docs/design/projects, "Who moves
// a pin"): no move without its audit entry.
func (db *DB) AcceptReference(ctx context.Context, id int64, heldPin string, by Who, level levels.Ref) (StoredReference, bool, error) {
	if err := by.check(); err != nil {
		return StoredReference{}, false, err
	}
	if err := checkLevel(level); err != nil {
		return StoredReference{}, false, err
	}
	level = storedRef(level)
	var out StoredReference
	done := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referenceLock+`)`, id); err != nil {
			return err
		}
		r, err := scanReference(tx.QueryRow(ctx, `SELECT `+referenceColumns+` FROM agent_references WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if r.HeldPin == "" || r.HeldPin != heldPin {
			out = r
			return nil
		}
		was := r.Pin
		r.Pin, r.PinnedText, r.HeldPin, r.HeldText = r.HeldPin, r.HeldText, "", ""
		r.State, r.Problem = agentrules.StatePinned, ""
		if _, err := tx.Exec(ctx, `UPDATE agent_references SET pin = $2, pinned_text = $3, held_pin = '', held_text = '',
				size = $4, state = $5, problem = '' WHERE id = $1`,
			id, r.Pin, r.PinnedText, r.Size(), r.State); err != nil {
			return err
		}
		if err := addAudit(ctx, tx, by, level, AuditReferenceAccepted, AcceptedSummary(r.Ref(), was, r.Pin)); err != nil {
			return err
		}
		out, done = r, true
		return nil
	})
	if err != nil {
		return StoredReference{}, false, err
	}
	return out, done, nil
}

// AuditReferenceAccepted is the audit's "what" for a pin moved by a person
// accepting a held version (AcceptReference).
const AuditReferenceAccepted = "reference accepted"

// AcceptedSummary is the audit line of an accepted version: the reference
// (source:address), its old pin ("" when nothing was pinned) and its new one.
func AcceptedSummary(ref, from, to string) string {
	if from == "" {
		from = "nothing pinned"
	}
	return fmt.Sprintf("Accepted a new version of %s: pin %s → %s.", ref, from, to)
}

// moveOrgReferences moves an organization's own references and its
// projects' (agent_references, levels 'organization' and 'project'; a
// deleted project's too, as its repositories may still name them: #326, also
// one deleted more than 30 days ago, found by the repositories' own rows
// that name it) to its
// new login, with their pins, held versions and text, so a rename on the
// code host leaves them served and pins nothing again. The rows are found
// by the level's key (the organization's host and owner ID, or a project's
// ID), never by the old login, so a rename that was missed once still
// moves them. One already under the new login with the same level, source
// and address is replaced by the moved one, which holds the pin a person
// accepted. It reports how many rows were moved.
func moveOrgReferences(ctx context.Context, tx pgx.Tx, host, ownerID, login string) (int64, error) {
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referencesOrgLock+`)`, login); err != nil {
		return 0, err
	}
	// $1 host, $2 owner ID, $3 new login: the rows of this organization's
	// levels that aren't under the new login yet.
	moving := `(o.level = 'organization' AND split_part(o.repo, '/', 2) = lower($1 || ':' || $2)
			OR o.level = 'project' AND split_part(o.repo, '/', 2) IN (SELECT lower(id::text) FROM projects WHERE host = $1 AND owner_id = $2
				UNION ALL SELECT lower(id::text) FROM deleted_projects WHERE host = $1 AND owner_id = $2
				UNION ALL SELECT lower(workspace_from) FROM level_settings WHERE level_kind = 'repo' AND setting = 'references'
					AND workspace_from <> '' AND owner_id = $2 AND level_key LIKE $1 || ':%'))
		AND o.repo <> $3 || '/' || split_part(o.repo, '/', 2)`
	if _, err := tx.Exec(ctx, `DELETE FROM agent_references k USING agent_references o
		WHERE `+moving+` AND k.level = o.level AND k.source = o.source AND k.address = o.address
			AND k.repo = $3 || '/' || split_part(o.repo, '/', 2)`, host, ownerID, login); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `UPDATE agent_references o SET repo = $3 || '/' || split_part(o.repo, '/', 2), org = $3
		WHERE `+moving, host, ownerID, login)
	return tag.RowsAffected(), err
}

// deleteProjectReferences removes a deleted project's references, so they
// no longer count against its organization's size cap. Those a repository
// still names keep: a project's references were copied onto its
// repositories as values the workspace set there (migration 0216, #326),
// and they are served from the project's saved rows.
func deleteProjectReferences(ctx context.Context, tx pgx.Tx, org, projectID string) error {
	org = strings.ToLower(strings.TrimSpace(org))
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+referencesOrgLock+`)`, org); err != nil {
		return err
	}
	// By the project's ID, whatever login the rows were saved under.
	_, err := tx.Exec(ctx, `DELETE FROM agent_references WHERE level = 'project' AND split_part(repo, '/', 2) = lower($1)
		AND NOT EXISTS (SELECT 1 FROM level_settings WHERE level_kind = 'repo' AND setting = 'references' AND lower(workspace_from) = lower($1))`, projectID)
	return err
}
