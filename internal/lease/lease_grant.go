package lease

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
)

// Grant stores a new lease valid for ttl and returns it.
func (s *Store) Grant(repo, agent, task string, paths []string, ttl time.Duration, now time.Time) (Lease, error) {
	return s.GrantBy(repo, agent, "", task, paths, ttl, now)
}

// GrantBy is Grant recording who claimed it (see Lease.Holder).
func (s *Store) GrantBy(repo, agent, holder, task string, paths []string, ttl time.Duration, now time.Time) (Lease, error) {
	return s.GrantChecked(repo, agent, holder, task, paths, ttl, now, nil)
}

// GrantChecked is GrantBy that first runs check, when set, inside the
// grant's transaction with repo's unexpired claims as they are then. An
// error from check refuses the grant: nothing changes and the error is
// returned as is. Callers check what another server copy may have granted
// since they looked: a claim on the same task, or on the same files.
//
// An agent claiming again a task it gave back a moment ago (its release
// mark is still there, see Release) picks its claim up again: the new
// claim keeps the first grant time (Granted) and counts as renewed now, so
// whatever reads Granted as "since when this agent works on the task"
// (handed-in work, route.ReleaseSilentStarts, #2232) still sees the work it
// pushed before giving the claim back.
func (s *Store) GrantChecked(repo, agent, holder, task string, paths []string, ttl time.Duration, now time.Time, check func(active []Lease) error) (Lease, error) {
	return s.GrantReserved(repo, agent, By{Holder: holder}, task, paths, ttl, now, check, nil)
}

// Within is work done in a claim's own transaction once the claim is
// written (Changes.Within): granted is the new claim, and takenOver the
// claims it takes over (none for a grant). An error refuses the claim:
// nothing changes and the error is returned as is.
type Within func(ctx context.Context, tx any, granted Lease, takenOver []Lease) error

// GrantReserved is GrantChecked that also runs within, when set, in the
// grant's own transaction (a usage reservation for the claim). The claim
// is granted only when that transaction commits: its event is sent only
// then, and on a backend without transactions (memory) a grant with
// within is refused (ErrNoTransaction). by is who claims: its holder and
// its program and machine (Lease.Program, Lease.Machine, #1800), saved
// with the claim.
func (s *Store) GrantReserved(repo, agent string, by By, task string, paths []string, ttl time.Duration, now time.Time, check func(active []Lease) error, within Within) (Lease, error) {
	var l Lease
	var expired []Lease
	holder := by.Holder
	err := s.with(func(ctx context.Context, b Backend) error {
		return b.Change(ctx, repo, func(all []Lease) (Changes, error) {
			list, marks := splitReleased(all)
			active, ended := split(list, now)
			if check != nil {
				if err := check(active); err != nil {
					return Changes{}, err
				}
			}
			l = Lease{ID: newID(), Repo: repo, Agent: agent, Task: task, Paths: paths, Granted: now, Expires: now.Add(ttl), LastSeen: now, Holder: holder, Program: by.Program, Machine: by.Machine}
			if first := heldSince(marks, agent, holder, task, now); first.Before(now) {
				l.Granted, l.Renewed = first, now
			}
			expired = ended
			ch := Changes{Put: []Lease{l}, Delete: ids(ended)}
			if within != nil {
				granted := l
				ch.Within = func(ctx context.Context, tx any) error { return within(ctx, tx, granted, nil) }
			}
			return ch, nil
		})
	})
	if err != nil {
		return Lease{}, err
	}
	s.events("expired", expired)
	s.event("granted", l)
	return l, nil
}

// change runs fn as one Backend.Change on repo.
func (s *Store) change(repo string, fn func(list []Lease) (Changes, error)) error {
	return s.with(func(ctx context.Context, b Backend) error {
		return b.Change(ctx, repo, func(list []Lease) (Changes, error) {
			claims, _ := splitReleased(list)
			return fn(claims)
		})
	})
}

// split parts list into the claims still running at now and those that ran
// out.
func split(list []Lease, now time.Time) (active, ended []Lease) {
	for _, l := range list {
		if l.Expires.After(now) {
			active = append(active, l)
		} else {
			ended = append(ended, l)
		}
	}
	return active, ended
}

func ids(list []Lease) []string {
	out := make([]string, 0, len(list))
	for _, l := range list {
		out = append(out, l.ID)
	}
	return out
}

func (s *Store) event(kind string, l Lease) {
	if s.OnEvent != nil {
		s.OnEvent(kind, l)
	}
}

func (s *Store) events(kind string, list []Lease) {
	for _, l := range list {
		s.event(kind, l)
	}
}

// TakeOver ends the leases ids (sessions of the same owner on task) and
// grants agent a new lease on task in one step, so nobody else can slip in
// between. Each old lease must have gone quiet: no news (LastNews) for at
// least quiet. Otherwise nothing changes and the error is a
// *StillWorkingError. Each old lease is reported as taken_over; the new one as granted, with From naming the sessions it
// was taken from and FromQuiet how long they had been quiet. Ids already
// gone, and leases of another owner (by login, see TakeableBy) are
// skipped: a claim is only ever taken over by its own owner. A claim of
// another account (or whose maker Mergepace can't tell) isn't skipped but
// refused, with a *NotOwnerError and nothing changed.
func (s *Store) TakeOver(ids []string, repo, agent, task string, paths []string, ttl, quiet time.Duration, now time.Time) (Lease, error) {
	return s.TakeOverBy(ids, repo, agent, "", task, paths, ttl, quiet, now)
}

// TakeOverBy is TakeOver recording who claimed the new lease (see
// Lease.Holder).
func (s *Store) TakeOverBy(ids []string, repo, agent, holder, task string, paths []string, ttl, quiet time.Duration, now time.Time) (Lease, error) {
	return s.TakeOverChecked(ids, repo, agent, holder, task, paths, ttl, quiet, now, nil)
}

// TakeOverChecked is TakeOverBy that also runs check, when set, as
// GrantChecked does, with repo's unexpired claims other than the ones taken
// over.
func (s *Store) TakeOverChecked(want []string, repo, agent, holder, task string, paths []string, ttl, quiet time.Duration, now time.Time, check func(active []Lease) error) (Lease, error) {
	return s.TakeOverReserved(want, repo, agent, By{Holder: holder}, task, paths, ttl, quiet, now, check, nil)
}

// TakeOverReserved is TakeOverChecked that also runs within, when set, in
// the take-over's own transaction, with the claims taken over (a usage
// reservation moving to the new claim). As for GrantReserved, nothing is
// taken over unless that transaction commits. by is who takes it over, as
// for GrantReserved: the new claim keeps its program, not the old one's.
func (s *Store) TakeOverReserved(want []string, repo, agent string, by By, task string, paths []string, ttl, quiet time.Duration, now time.Time, check func(active []Lease) error, within Within) (Lease, error) {
	var l Lease
	var olds, expired []Lease
	holder := by.Holder
	s.prefetchKeys(want, repo, holder, now)
	err := s.change(repo, func(list []Lease) (Changes, error) {
		active, ended := split(list, now)
		byID := map[string]Lease{}
		for _, a := range active {
			byID[a.ID] = a
		}
		olds = nil
		gone := map[string]bool{}
		for _, id := range want {
			old, ok := byID[id]
			if !ok || old.Task != task || gone[id] {
				continue
			}
			if ok, byAccount := s.takeable(old, agent, holder); !ok {
				if byAccount {
					// Another account's claim, whatever the login in front
					// of the names: logins can be renamed and taken by
					// someone else. Refused rather than skipped, so no
					// second claim is granted beside the one still active.
					return Changes{}, &NotOwnerError{Agent: old.Agent, Expires: old.Expires}
				}
				continue
			}
			// Checked inside the change: a renewal just before this counts.
			if last := old.LastNews(); now.Sub(last) < quiet {
				return Changes{}, &StillWorkingError{Agent: old.Agent, LastNews: last}
			}
			gone[id] = true
			olds = append(olds, old)
		}
		if check != nil {
			var rest []Lease
			for _, a := range active {
				if !gone[a.ID] {
					rest = append(rest, a)
				}
			}
			if err := check(rest); err != nil {
				return Changes{}, err
			}
		}
		var from []string
		var fromQuiet time.Duration
		for i, old := range olds {
			from = append(from, old.Agent)
			if q := now.Sub(old.LastNews()); i == 0 || q < fromQuiet {
				fromQuiet = q
			}
		}
		l = Lease{ID: newID(), Repo: repo, Agent: agent, Task: task, Paths: paths, Granted: now, Expires: now.Add(ttl), LastSeen: now,
			From: strings.Join(from, ", "), FromQuiet: fromQuiet, Holder: holder, Program: by.Program, Machine: by.Machine}
		// A claim of this very agent (same name, start ID included) keeps
		// its first grant time; one taken from another agent counts from
		// now, when this agent took it (#2232).
		for _, old := range olds {
			if SameAgent(old.Agent, agent) && old.Granted.Before(l.Granted) {
				l.Granted, l.Renewed = old.Granted, now
			}
		}
		expired = ended
		ch := Changes{Put: []Lease{l}, Delete: append(ids(ended), ids(olds)...)}
		// Each session whose claim another one took tells its agent so at
		// its next call (#2752). The same agent taking its own claim again
		// works on under the new claim, so it gets none.
		for _, old := range olds {
			if !SameAgent(old.Agent, agent) {
				ch.End = append(ch.End, endOf(old, EndTakenOver, now))
			}
		}
		if within != nil {
			granted, from := l, slices.Clone(olds)
			ch.Within = func(ctx context.Context, tx any) error { return within(ctx, tx, granted, from) }
		}
		return ch, nil
	})
	if err != nil {
		return Lease{}, err
	}
	s.events("expired", expired)
	s.events("taken_over", olds)
	s.event("granted", l)
	return l, nil
}

// maxPrefetch bounds the keys one take-over reads ahead (KeyPrefetch):
// as many as one agenttoken GetMany reads, so none read ahead is dropped.
const maxPrefetch = agenttoken.MaxGetMany

// prefetchKeys calls KeyPrefetch, when set, with the keys holding the
// claims want of repo, and holder's own key, outside any transaction. The
// claims are read once more for it; a read that fails skips them (the
// take-over itself then reads them again, or fails as it would have).
func (s *Store) prefetchKeys(want []string, repo, holder string, now time.Time) {
	if s.KeyPrefetch == nil {
		return
	}
	var nonces []string
	seen := map[string]bool{}
	add := func(h string) {
		n, ok := strings.CutPrefix(h, "token:")
		if ok && n != "" && !seen[n] && len(nonces) < maxPrefetch {
			seen[n] = true
			nonces = append(nonces, n)
		}
	}
	add(holder)
	if len(want) > 0 {
		wanted := map[string]bool{}
		for _, id := range want {
			wanted[id] = true
		}
		active, _ := s.read(repo, now) // unread: prefetch the caller's key only
		for _, l := range active {
			if wanted[l.ID] {
				add(l.Holder)
			}
		}
	}
	if len(nonces) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	s.KeyPrefetch(ctx, nonces)
}
