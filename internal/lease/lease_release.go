package lease

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
)

// Release ends a lease given back by its agent. It leaves a release mark
// on its task for ReleasedFor (see ReadReleased), in the same change and
// in the backend every server copy shares, so the task isn't handed out
// again before the git host shows the pull request its agent may have
// just opened (#2214).
func (s *Store) Release(id string) error {
	now := s.now()
	first, ok, err := s.get(id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	var ended Lease
	err = s.with(func(ctx context.Context, b Backend) error {
		return b.Change(ctx, first.Repo, func(list []Lease) (Changes, error) {
			claims, marks := splitReleased(list)
			found := false
			for _, l := range claims {
				if l.ID == id {
					ended, found = l, true
					break
				}
			}
			if !found {
				return Changes{}, ErrNotFound
			}
			ch := Changes{Delete: []string{id}}
			// At most one mark per task, and none that ran out.
			for _, m := range marks {
				if m.Task == ended.Task || !m.Expires.After(now) {
					ch.Delete = append(ch.Delete, m.ID)
				}
			}
			ch.Put = []Lease{{ID: releasedPrefix + newID(), Repo: ended.Repo, Agent: ended.Agent, Task: ended.Task,
				Granted: now, Expires: now.Add(ReleasedFor), LastSeen: now, Holder: ended.Holder,
				Renewed: ended.Granted}}
			return ch, nil
		})
	})
	if err != nil {
		return err
	}
	s.event("released", ended)
	if s.GaveBack != nil {
		s.GaveBack(ended.Repo, ended.Task, now)
	}
	return nil
}

// ReleasedFor is how long a release mark lasts (see Release): long enough
// for the router's hold after a release (route's releaseGrace, 2 minutes)
// plus one read of the git host after it.
const ReleasedFor = 4 * time.Minute

// releasedPrefix starts the ID of a release mark. IDs are made here only
// (newID), never taken from a caller, so nothing from outside can make a
// claim look like a mark or a mark look like a claim.
const releasedPrefix = "released-"

// A release mark is kept in the claims' own columns: Granted is when the
// claim was given back, and Renewed when that claim was first granted (its
// Granted; zero on marks made before it was kept), so the same agent
// claiming the task again picks its claim up again (heldSince).

// heldSince is when agent, as holder, first held task, from the release
// marks: the given-back claim's grant time, if agent gave task back
// within ReleasedFor of now; else now. Names compare as SameAgent does
// (start ID included), so a later run of the same role starts afresh.
func heldSince(marks []Lease, agent, holder, task string, now time.Time) time.Time {
	first := now
	for _, m := range marks {
		if m.Task == task && SameAgent(m.Agent, agent) && m.Holder == holder && m.Expires.After(now) &&
			!m.Renewed.IsZero() && m.Renewed.Before(first) {
			first = m.Renewed
		}
	}
	return first
}

// isReleaseMark reports whether l is a release mark rather than a claim.
func isReleaseMark(l Lease) bool { return strings.HasPrefix(l.ID, releasedPrefix) }

// splitReleased parts list into the claims and the release marks. Every
// read and change of the claims goes through it, so a mark is never seen
// as a claim: it holds no files, counts as no agent and ends no claim.
func splitReleased(list []Lease) (claims, marks []Lease) {
	for _, l := range list {
		if isReleaseMark(l) {
			marks = append(marks, l)
		} else {
			claims = append(claims, l)
		}
	}
	return claims, marks
}

// Released is a claim given back a moment ago (Release).
type Released struct {
	Task   string
	Agent  string    // the session that gave it back
	Holder string    // who made the claim (see Lease.Holder); never sent
	At     time.Time // when it was given back
}

// ReadReleased lists the claims given back in repo within ReleasedFor of
// now, newest first, at most one per task, or ErrUnread. Every server copy
// reads the same ones.
func (s *Store) ReadReleased(repo string, now time.Time) ([]Released, error) {
	if repo == "" {
		return nil, nil
	}
	var list []Lease
	err := s.with(func(ctx context.Context, b Backend) error {
		var err error
		list, err = b.Active(ctx, repo, now)
		return err
	})
	if err != nil {
		return nil, unread(err)
	}
	_, marks := splitReleased(list)
	byGranted(marks)
	seen := map[string]bool{}
	var out []Released
	for i := len(marks) - 1; i >= 0; i-- { // newest first
		m := marks[i]
		if seen[m.Task] {
			continue
		}
		seen[m.Task] = true
		out = append(out, Released{Task: m.Task, Agent: m.Agent, Holder: m.Holder, At: m.Granted})
	}
	return out, nil
}

// ReleaseQuiet ends lease id, reported as kind (an OnEvent kind, e.g.
// "start_silent"), only while its agent hasn't been heard from after
// quietSince (its LastNews isn't after it): a call that came in meanwhile
// keeps it. It says whether it ended the lease.
func (s *Store) ReleaseQuiet(id string, quietSince time.Time, kind string) (bool, error) {
	var ended *Lease
	err := s.changeOne(id, func(l Lease) (Changes, error) {
		if l.LastNews().After(quietSince) {
			return Changes{}, nil
		}
		ended = &l
		return Changes{Delete: []string{id}}, nil
	})
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || ended == nil {
		return false, err
	}
	s.event(kind, *ended)
	return true, nil
}

// ReleaseTask drops every lease on task in repo (the repository name is
// matched without regard to case), reported as done. It returns how many
// were dropped.
func (s *Store) ReleaseTask(repo, task string) (int, error) {
	return s.ReleaseTaskAs(repo, task, "done")
}

// ReleaseTaskAs is ReleaseTask reporting the given kind ("done" or
// "released"). Its task was closed or finished: each claim ended leaves an
// end record EndTaskClosed (see ReleaseTaskEnded).
func (s *Store) ReleaseTaskAs(repo, task, kind string) (int, error) {
	return s.ReleaseTaskEnded(repo, task, kind, EndTaskClosed)
}

// ReleaseTaskEnded is ReleaseTaskAs saying why the task's claims end
// (reason, an End reason such as EndPRMerged): each claim ended leaves an
// end record with it, in the same change, so its agent is told to stop at
// its next renew_claim or can_merge (#2752).
func (s *Store) ReleaseTaskEnded(repo, task, kind, reason string) (int, error) {
	now := s.now()
	var ended []Lease
	err := s.change(repo, func(list []Lease) (Changes, error) {
		ended = nil
		var ends []End
		for _, l := range list {
			if l.Task == task {
				ended = append(ended, l)
				if l.Expires.After(now) {
					ends = append(ends, endOf(l, reason, now))
				}
			}
		}
		return Changes{Delete: ids(ended), End: ends}, nil
	})
	if err != nil {
		return 0, err
	}
	s.events(kind, ended)
	return len(ended), nil
}

// MarkEnded leaves an end record with reason (such as EndPRClosed) for
// each active claim on task in repo without ending it: the work stopped
// being useful, but the claim keeps its files until its agent gives it
// back or it runs out (#2752). Its agent is told to stop at its next
// renew_claim or can_merge. It returns how many were marked.
func (s *Store) MarkEnded(repo, task, reason string) (int, error) {
	now := s.now()
	n := 0
	err := s.change(repo, func(list []Lease) (Changes, error) {
		var ends []End
		for _, l := range list {
			if l.Task == task && l.Expires.After(now) {
				ends = append(ends, endOf(l, reason, now))
			}
		}
		n = len(ends)
		return Changes{End: ends}, nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// DropEnded takes back the end records with reason (such as EndPRClosed)
// of the active claims on task in repo, so their agents work on: the work
// is useful again (its pull request was reopened). Records of claims that
// ended, or with another reason, are kept. The records are read first, and
// each is dropped inside the backend's change only if it is still the one
// read (same claim, reason and time): a mark written in between (closed
// again right after the reopen) stays, so its agent is still told to stop.
// It returns how many were dropped, or ErrUnread when the records can't be
// read (then the agents are still told to stop: nothing gets looser).
func (s *Store) DropEnded(repo, task, reason string) (int, error) {
	now := s.now()
	ends, err := s.ReadEnds(repo, now)
	if err != nil {
		return 0, err
	}
	byID := map[string]End{}
	for _, e := range ends {
		if e.Task == task && e.Reason == reason {
			byID[e.ID] = e
		}
	}
	if len(byID) == 0 {
		return 0, nil
	}
	n := 0
	err = s.change(repo, func(list []Lease) (Changes, error) {
		var drop []EndRef
		for _, l := range list {
			e, ok := byID[l.ID]
			if !ok || l.Task != task || !l.Expires.After(now) {
				continue
			}
			drop = append(drop, EndRef{ID: e.ID, Reason: e.Reason, At: e.At})
		}
		n = len(drop)
		return Changes{DropEnds: drop}, nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// now is the store's clock (Now, else time.Now).
func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// EndedFor is how long an end record outlasts the claim it is about (see
// End): an agent renews before its claim's end, so a little past it is
// enough for its last renewal to hear why.
const EndedFor = ReleasedFor

// endOf is the end record of claim l ending at now for reason.
func endOf(l Lease, reason string, now time.Time) End {
	until := l.Expires
	if until.Before(now) {
		until = now
	}
	return End{ID: l.ID, Repo: l.Repo, Agent: l.Agent, Task: l.Task, Holder: l.Holder, Reason: reason,
		At: now, Expires: until.Add(EndedFor)}
}

// Ended is the end record of the claim with id (see End), if it ended a
// moment ago for a reason its agent should hear, or ErrUnread when that
// can't be read. A backend that keeps no records (not an Ender) has none.
// One whose reason isn't told yet (EndInterrupted) is none.
func (s *Store) Ended(id string, now time.Time) (End, bool, error) {
	var e End
	var ok bool
	err := s.with(func(ctx context.Context, b Backend) error {
		en, is := b.(Ender)
		if !is {
			return nil
		}
		var err error
		e, ok, err = en.Ended(ctx, id, now)
		return err
	})
	if err != nil {
		return End{}, false, unread(err)
	}
	if e.Reason == EndInterrupted {
		return End{}, false, nil
	}
	return e, ok, nil
}

// ReadEnds is repo's end records that run past now, oldest first, or
// ErrUnread. Those whose reason isn't told yet (EndInterrupted) are left
// out.
func (s *Store) ReadEnds(repo string, now time.Time) ([]End, error) {
	out, err := s.readEnds(repo, now)
	return slices.DeleteFunc(out, func(e End) bool { return e.Reason == EndInterrupted }), err
}

// readEnds is ReadEnds with every record.
func (s *Store) readEnds(repo string, now time.Time) ([]End, error) {
	if repo == "" {
		return nil, nil
	}
	var out []End
	err := s.with(func(ctx context.Context, b Backend) error {
		en, is := b.(Ender)
		if !is {
			return nil
		}
		var err error
		out, err = en.Ends(ctx, repo, now)
		return err
	})
	if err != nil {
		return nil, unread(err)
	}
	return out, nil
}

// ErrNotFound means there is no active lease with that ID.
var ErrNotFound = errors.New("no active lease with that ID")

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
