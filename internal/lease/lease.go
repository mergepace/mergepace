// Package lease keeps short-lived claims on files: an agent working on a task
// holds a lease on the paths it expects to touch, so other agents are handed
// work elsewhere. Leases expire unless renewed. They live in a Backend: in
// memory, or in the database every server copy shares (UseBackend).
package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
)

// Lease is one agent's claim on some paths for one task.
type Lease struct {
	ID    string   `json:"id"`
	Repo  string   `json:"repo"`
	Agent string   `json:"agent"`
	Task  string   `json:"task"`
	Paths []string `json:"paths"`
	// Granted is when the agent first held the task: the grant, or, for a
	// claim the same agent took again after giving it back a moment ago
	// (GrantChecked) or took over from itself (TakeOverChecked), the first
	// claim's grant (#2232).
	Granted time.Time `json:"granted"`
	Expires time.Time `json:"expires"`
	// Renewed is when the claim was last renewed through renew_claim (zero
	// if never).
	Renewed time.Time `json:"renewed,omitzero"`
	// LastSeen is the last news from the claim's agent: its grant, a
	// renewal, or any other call it made (see Store.Seen). The claim ends
	// the repository's claim length after it. It is saved with the claim, so
	// a restart keeps it.
	LastSeen time.Time `json:"last_seen,omitzero"`
	// From names the session this claim was taken over from, if any, and
	// FromQuiet how long that claim had gone without news (the shortest,
	// when several were taken over). FromQuiet is for the answer's wording
	// and OnEvent only: it isn't sent or saved.
	From      string        `json:"from,omitempty"`
	FromQuiet time.Duration `json:"-"`
	// Holder is who claimed it: "token:<nonce>" for an access key,
	// "shared" for the server-wide access key, "account:<id>" for a connector
	// session, or "" when unknown (claims made before holders were kept,
	// or by a caller that names none). Only the holder renews or releases
	// the claim through the API. It is never sent: it is kept in the lease
	// file and the database only.
	Holder string `json:"-"`
	// Program is the program the claim's agent runs ("Codex", "Claude
	// Code"; agentname.Program cut it), or "" when not known (claims made
	// before it was kept, #1800). Outside text, for showing only: no rule,
	// limit or approval reads it. Like Holder it is kept in the lease file
	// and the database, never sent.
	Program string `json:"-"`
	// Machine is the name of the machine the claim's agent runs on, as
	// the waiting worker that took its start said ("build-1"; cut by
	// agentname.Program), or "" when not known (a connector session,
	// claims made before it was kept). Outside text, for showing only, like
	// Program; kept in the lease file and the database, never sent.
	Machine string `json:"-"`
}

// By is who makes a claim: its holder (see Lease.Holder), the program its
// agent runs (see Lease.Program) and the machine it runs on (see
// Lease.Machine).
type By struct {
	Holder  string
	Program string
	Machine string
}

// MayBeHeldBy reports whether a caller that is holder h may be this
// claim's holder: the same holder, or either one unknown.
func (l Lease) MayBeHeldBy(h string) bool {
	return l.Holder == "" || h == "" || l.Holder == h
}

// AccountHolder is the holder (see Lease.Holder) of the claims a person
// makes in their own name: "account:<id>", id their account ID.
func AccountHolder(id int64) string { return "account:" + strconv.FormatInt(id, 10) }

// HeldByPerson reports whether the person with account ID id and login
// made l in their own name. Logins can be renamed and taken by someone
// else, so a claim that records its holder compares only the account
// (AccountHolder); a claim made through a key ("token:…", "shared") is
// not theirs, even under their login. A claim made before holders were
// kept compares the login in front of its agent name (OwnedBy) until it
// expires.
func (l Lease) HeldByPerson(id int64, login string) bool {
	if l.Holder != "" {
		return id != 0 && l.Holder == AccountHolder(id)
	}
	return OwnedBy(l.Agent, login)
}

// fileLease is a lease as the lease file keeps it: with its holder.
type fileLease struct {
	Lease
	Holder  string `json:"holder,omitempty"`
	Program string `json:"program,omitempty"`
	Machine string `json:"machine,omitempty"`
}

// LastNews is the last time the claim's agent was heard from: the latest of
// its grant, its last renewal and LastSeen.
func (l Lease) LastNews() time.Time {
	last := l.Granted
	if l.Renewed.After(last) {
		last = l.Renewed
	}
	if l.LastSeen.After(last) {
		last = l.LastSeen
	}
	return last
}

// StillWorkingError means a claim can't be taken over: its agent was heard
// from too recently.
type StillWorkingError struct {
	Agent    string    // the session holding the claim
	LastNews time.Time // when it was last heard from
}

func (e *StillWorkingError) Error() string {
	return e.Agent + " is still working on this task"
}

// NotOwnerError means a claim can't be taken over: it was made by another
// account (see Store.TakeableBy). Nothing changed.
type NotOwnerError struct {
	Agent   string    // the session holding the claim
	Expires time.Time // when its claim ends
}

func (e *NotOwnerError) Error() string {
	return e.Agent + " holds this task for another account: only a session of the same account can take it over"
}

// maker is the account ID behind holder h (see Lease.Holder), and whether
// Mergepace can tell. A claim with no holder or the server-wide access key's has no
// account (0, true). "account:<id>" is that account. "token:<nonce>" is the
// key's maker (KeyMaker): unknown without KeyMaker or for a key Mergepace
// no longer holds, 0 for a key made before maker IDs were kept.
func (s *Store) maker(h string) (int64, bool) {
	switch {
	case h == "" || h == "shared":
		return 0, true
	case strings.HasPrefix(h, "account:"):
		id, err := strconv.ParseInt(strings.TrimPrefix(h, "account:"), 10, 64)
		if err != nil || id <= 0 {
			return 0, false
		}
		return id, true
	case strings.HasPrefix(h, "token:") && s.KeyMaker != nil:
		return s.KeyMaker(strings.TrimPrefix(h, "token:"))
	}
	return 0, false
}

// TakeableBy reports whether a session named agent, claiming as holder, may
// take l over once it has gone quiet. Logins can be renamed and taken by
// someone else, so a claim whose maker's account ID is known (made in a
// person's own name, or through a key whose maker is known) is taken over
// only by a caller of the same account: a renamed login keeps its claims
// and whoever takes over the old login doesn't get them. A claim whose
// maker Mergepace can't tell (a key it no longer holds) is taken over only
// by its own holder (fail closed). Claims with no account (no holder, the
// server-wide access key, keys made before maker IDs were kept) compare the login in
// front of the agent names (SameOwner) until they expire.
func (s *Store) TakeableBy(l Lease, agent, holder string) bool {
	ok, _ := s.takeable(l, agent, holder)
	return ok
}

// takeable is TakeableBy, also saying whether the answer went by account
// (or fail closed) rather than by login.
func (s *Store) takeable(l Lease, agent, holder string) (ok, byAccount bool) {
	// A later run of the same agent (the start ID aside, see
	// agentname.Same) through the same known holder: the same key, or the
	// same account. This also covers names without an owner in front
	// ("builder-a-s-2222" after "builder-a-s-1111").
	if l.Holder != "" && l.Holder == holder && agentname.Same(l.Agent, agent) {
		return true, true
	}
	id, known := s.maker(l.Holder)
	switch {
	case !known:
		return holder != "" && holder == l.Holder, true
	case id != 0:
		cid, cknown := s.maker(holder)
		return cknown && cid == id, true
	}
	return SameOwner(l.Agent, agent), false
}

// Owner is the identity Mergepace put in front of an agent name ("octo" for
// "octo/builder-1"), or "" when the name carries none. Two sessions with the
// same owner belong to the same person or access key.
func Owner(agent string) string {
	owner, _, ok := strings.Cut(agent, "/")
	if !ok {
		return ""
	}
	return owner
}

// SameOwner reports whether two agents have the same, known owner. Names
// without an owner never match, not even each other. Owners compare
// ignoring ASCII case only, the way GitHub logins do: no Unicode case
// folding, so the Kelvin sign "K" doesn't match "k".
func SameOwner(a, b string) bool {
	return OwnedBy(a, Owner(b))
}

// OwnedBy reports whether agent's owner is owner (ignoring ASCII case
// only). An empty owner, or a name without one, never matches.
func OwnedBy(agent, owner string) bool {
	oa := Owner(agent)
	if oa == "" || len(oa) != len(owner) {
		return false
	}
	for i := 0; i < len(oa); i++ {
		if lowerASCII(oa[i]) != lowerASCII(owner[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// Store keeps the claims through a Backend: in memory (and, when Path is
// set, in a JSON file so they survive a restart) until UseBackend moves
// them to one every server copy shares, such as the database. Every change
// is one Backend.Change: one transaction under the repository's lock, so
// two copies never hand out the same task.
type Store struct {
	Path string
	// OnEvent, when set, hears about claims starting and ending: kind is
	// "granted", "released" (given back), "done" (its task finished),
	// "expired" (no news from its agent for the claim length) or
	// "start_silent" (ReleaseQuiet: the start that made it went silent).
	// A claim taken over by another session of the same owner (TakeOver)
	// is reported as the old claim "taken_over", and the new one "granted"
	// with From set. It is called once the change is saved, by the copy
	// that made it; it must not call back.
	OnEvent func(kind string, l Lease)
	// GaveBack, when set, hears about each claim given back (Release, not
	// ReleaseQuiet or an expiry) once the change is saved: its repository,
	// task and when (#5114: a task given back twice in a row with no pull
	// request is set aside). Set it before the store is used; it must not
	// call back.
	GaveBack func(repo, task string, at time.Time)
	// KeyMaker, when set, gives the account ID of whoever made the access
	// key with nonce (a claim's holder "token:<nonce>"), so a claim made
	// through a key is taken over by its maker's account, not by whoever
	// has the login now (see TakeableBy). ok is false for a key Mergepace
	// no longer holds; id is 0 for a key made before maker IDs were kept.
	// Set it before the store is used; it is called inside a change, so it
	// must not call back.
	KeyMaker func(nonce string) (id int64, ok bool)
	// KeyPrefetch, when set, reads the access keys with these nonces into
	// what KeyMaker answers from, before a take-over's transaction: KeyMaker
	// runs inside it and reads memory only, so a key made through another
	// server copy would count as unknown (only its holder takes the claim
	// over) until it is read. TakeOverChecked calls it with the keys
	// holding the claims it is asked to take over, and the caller's own, so
	// a take-over across copies works on the first try. A read that fails
	// changes nothing: KeyMaker then answers unknown, the stricter answer.
	// It must not call back. The web server sets it next to KeyMaker. It
	// costs one more read of the repository's claims per take-over (to
	// find the keys holding them), and take-overs are rare: an agent
	// coming back for its own quiet claim.
	KeyPrefetch func(ctx context.Context, nonces []string)
	// Now, when set, is the store's clock for Release (time.Now when nil),
	// so tests with a fake clock see the release at their time.
	Now func() time.Time

	mem *memory
	// bmu guards be; every call holds it for reading, so UseBackend
	// switches only between calls.
	bmu sync.RWMutex
	be  Backend // nil: mem
}

// opTimeout bounds one call to the backend.
const opTimeout = 10 * time.Second

// with runs fn with the store's backend.
func (s *Store) with(fn func(ctx context.Context, b Backend) error) error {
	s.bmu.RLock()
	defer s.bmu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	var b Backend = s.mem
	if s.be != nil {
		b = s.be
	}
	return fn(ctx, b)
}

// UseBackend moves the claims to b (a database every server copy shares),
// bringing along the unexpired claims held in memory that b doesn't have
// yet. From then on every read and change goes to b, and the lease file
// (Path) is emptied, so a restart doesn't bring back claims ended
// meanwhile. On error nothing changes and the store keeps working from
// memory. Once on a backend, later calls change nothing.
func (s *Store) UseBackend(b Backend, now time.Time) error {
	s.bmu.Lock()
	defer s.bmu.Unlock()
	if s.be != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	for repo, list := range s.mem.byRepo(now) {
		err := b.Change(ctx, repo, func(saved []Lease) (Changes, error) {
			have := map[string]bool{}
			for _, l := range saved {
				have[l.ID] = true
			}
			var ch Changes
			for _, l := range list {
				if !have[l.ID] {
					ch.Put = append(ch.Put, l)
				}
			}
			return ch, nil
		})
		if err != nil {
			return err
		}
	}
	s.be = b
	s.mem.clear() //nolint:errcheck // the claims are in b now; a stale file only brings back what b already has
	return nil
}

// Version changes whenever the claims held in memory change.
func (s *Store) Version() uint64 {
	s.mem.mu.Lock()
	defer s.mem.mu.Unlock()
	return s.mem.version
}

// Open loads a store from path. An empty path keeps leases in memory only.
func Open(path string) (*Store, error) {
	m := &memory{path: path, leases: map[string]Lease{}}
	s := &Store{Path: path, mem: m}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var list []fileLease
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	for _, f := range list {
		l := f.Lease
		l.Holder, l.Program, l.Machine = f.Holder, f.Program, f.Machine
		m.leases[l.ID] = l
	}
	return s, nil
}

// ErrUnread means the claims couldn't be read (the database didn't answer).
// Callers deciding anything from the claims treat it as "try again", never
// as "no claims": that would hand out a second task, start agents over the
// pace target, or tell an agent its claim is gone (fail closed).
var ErrUnread = errors.New("couldn't read the claims")

// unread wraps a backend's read error as ErrUnread.
func unread(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrUnread, err)
}

// read reads repo's unexpired claims ("" for every repository), oldest
// first.
func (s *Store) read(repo string, now time.Time) ([]Lease, error) {
	var out []Lease
	err := s.with(func(ctx context.Context, b Backend) error {
		var err error
		out, err = b.Active(ctx, repo, now)
		return err
	})
	if err != nil {
		return nil, unread(err)
	}
	out, _ = splitReleased(out)
	return out, nil
}

// ReadActive returns the unexpired leases for repo, oldest first, or
// ErrUnread. Use it wherever a decision is made from the claims.
func (s *Store) ReadActive(repo string, now time.Time) ([]Lease, error) {
	if repo == "" {
		return nil, nil
	}
	return s.read(repo, now)
}

// ReadAll is ReadActive across repositories.
func (s *Store) ReadAll(now time.Time) ([]Lease, error) {
	return s.read("", now)
}

// Active is ReadActive for display only: claims that can't be read show
// as none (and are logged). Never decide anything from it.
func (s *Store) Active(repo string, now time.Time) []Lease {
	out, err := s.ReadActive(repo, now)
	if err != nil {
		slog.Warn("claims: couldn't read them", "repo", repo, "err", err)
	}
	return out
}

// AllActive is ReadAll for display only (see Active).
func (s *Store) AllActive(now time.Time) []Lease {
	out, err := s.ReadAll(now)
	if err != nil {
		slog.Warn("claims: couldn't read them", "err", err)
	}
	return out
}

// Find returns the active lease an agent holds for a task, if any.
func (s *Store) Find(repo, agent, task string, now time.Time) (Lease, bool) {
	return s.FindHeld(repo, agent, task, "", now)
}

// FindHeld is Find for a caller that is holder (display only: claims
// that can't be read show as none; see ReadHeld) (see Lease.Holder): leases
// another known holder made don't count. agent is compared by full name,
// ignoring case and spaces around it as Seen does, start ID included
// ("builder-a-s-7f3c"): two runs of one role working at
// once are two agents, each with its own claims. A later run with an owner
// ("octo/builder-a-s-2222") gets an earlier run's quiet claim through
// TakeOver, which goes by owner, so start IDs don't stand in its way. A
// name without an owner ("builder-a-s-2222") never matches SameOwner, so it
// can't take over "builder-a-s-1111"'s claim and waits until that claim
// expires, unless the same known holder made both (see TakeableBy).
func (s *Store) FindHeld(repo, agent, task, holder string, now time.Time) (Lease, bool) {
	l, ok, err := s.ReadHeld(repo, agent, task, holder, now)
	if err != nil {
		slog.Warn("claims: couldn't read them", "repo", repo, "err", err)
	}
	return l, ok
}

// ReadHeld is FindHeld that returns ErrUnread when the claims can't be
// read, for callers deciding from the answer.
func (s *Store) ReadHeld(repo, agent, task, holder string, now time.Time) (Lease, bool, error) {
	list, err := s.ReadActive(repo, now)
	if err != nil {
		return Lease{}, false, err
	}
	l, ok := HeldIn(list, agent, task, holder)
	return l, ok, nil
}

// HeldIn is FindHeld over list, claims already read.
func HeldIn(list []Lease, agent, task, holder string) (Lease, bool) {
	for _, l := range list {
		if SameAgent(l.Agent, agent) && l.Task == task && l.MayBeHeldBy(holder) {
			return l, true
		}
	}
	return Lease{}, false
}

// Expire drops leases that ran out (reporting each as expired). With a
// shared backend each one is reported once, by whichever copy removes it.
func (s *Store) Expire(now time.Time) {
	var gone []Lease
	err := s.with(func(ctx context.Context, b Backend) error {
		var err error
		gone, err = b.Expire(ctx, now)
		return err
	})
	gone, _ = splitReleased(gone) // a release mark ending is no claim ending
	if err != nil {
		slog.Warn("claims: couldn't remove the ones that ran out; trying again later", "err", err)
	}
	s.events("expired", gone)
}

// Get returns an unexpired lease by ID, for display only: a claim that
// can't be read shows as missing. Use Lookup to decide anything.
func (s *Store) Get(id string, now time.Time) (Lease, bool) {
	l, ok, err := s.Lookup(id, now)
	if err != nil {
		slog.Warn("claims: couldn't read one", "err", err)
	}
	return l, ok
}

// Lookup returns an unexpired lease by ID, or ErrUnread when the claims
// can't be read (not "missing": the claim may well still be there).
func (s *Store) Lookup(id string, now time.Time) (Lease, bool, error) {
	l, ok, err := s.get(id)
	if err != nil || !ok || !l.Expires.After(now) {
		return Lease{}, false, err
	}
	return l, true, nil
}

// get reads the lease with id, expired or not.
func (s *Store) get(id string) (Lease, bool, error) {
	var l Lease
	var ok bool
	err := s.with(func(ctx context.Context, b Backend) error {
		var err error
		l, ok, err = b.Get(ctx, id)
		return err
	})
	if err != nil {
		return Lease{}, false, unread(err)
	}
	if ok && isReleaseMark(l) {
		return Lease{}, false, nil
	}
	return l, ok, nil
}

// changeOne runs fn as one change on the claim with id (expired or not)
// in its repository. fn gets that claim as it is inside the change; a claim
// gone by then is ErrNotFound; claims that can't be read are ErrUnread.
func (s *Store) changeOne(id string, fn func(l Lease) (Changes, error)) error {
	first, ok, err := s.get(id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return s.change(first.Repo, func(list []Lease) (Changes, error) {
		for _, l := range list {
			if l.ID == id {
				return fn(l)
			}
		}
		return Changes{}, ErrNotFound
	})
}

// Renew extends a lease by ttl from now.
func (s *Store) Renew(id string, ttl time.Duration, now time.Time) (Lease, error) {
	return s.RenewBy(id, "", ttl, now)
}

// RenewBy is Renew for a caller that is holder (see Lease.Holder). A claim
// with no holder takes holder, so from then on only that holder renews or
// releases it (#419): a claim made before holders were kept keeps the
// looser rule only until it expires or a known holder renews it. A claim
// that has a holder never changes it, and one another known holder made
// looks missing (ErrNotFound), checked inside the change. A caller with no
// holder ("") renews as Renew does.
func (s *Store) RenewBy(id, holder string, ttl time.Duration, now time.Time) (Lease, error) {
	var out Lease
	err := s.changeOne(id, func(l Lease) (Changes, error) {
		if !l.Expires.After(now) || !l.MayBeHeldBy(holder) {
			return Changes{}, ErrNotFound
		}
		if l.Holder == "" {
			l.Holder = holder
		}
		l.Expires = now.Add(ttl)
		l.Renewed, l.LastSeen = now, now
		out = l
		return Changes{Put: []Lease{l}}, nil
	})
	if err != nil {
		return Lease{}, err
	}
	return out, nil
}

// AddPaths adds paths to the active claim id, for a caller that is holder
// (the same holder rule as RenewBy: a claim one known holder made looks
// missing, ErrNotFound, to another, and a claim with no holder takes the
// caller's). Paths the claim already lists are left out; the others are
// appended in the order given, and are returned as added. check, when set,
// runs inside the change with the claim as it is then and repo's other
// unexpired claims, so another server copy's claim on the same files made
// since the caller looked refuses the change: nothing changes and check's
// error is returned as is. It changes neither the claim's times nor its
// expiry. Nothing is reported to OnEvent: the caller records the files
// added.
func (s *Store) AddPaths(id, holder string, paths []string, now time.Time, check func(l Lease, others []Lease) error) (Lease, []string, error) {
	first, ok, err := s.get(id)
	if err != nil {
		return Lease{}, nil, err
	}
	if !ok {
		return Lease{}, nil, ErrNotFound
	}
	var out Lease
	var added []string
	err = s.change(first.Repo, func(list []Lease) (Changes, error) {
		active, _ := split(list, now)
		var l Lease
		found := false
		var others []Lease
		for _, a := range active {
			if a.ID == id {
				l, found = a, true
				continue
			}
			others = append(others, a)
		}
		if !found || !l.MayBeHeldBy(holder) {
			return Changes{}, ErrNotFound
		}
		if check != nil {
			if err := check(l, others); err != nil {
				return Changes{}, err
			}
		}
		have := make(map[string]bool, len(l.Paths)+len(paths))
		for _, p := range l.Paths {
			have[p] = true
		}
		added = nil
		next := slices.Clone(l.Paths)
		for _, p := range paths {
			if !have[p] {
				have[p] = true
				next = append(next, p)
				added = append(added, p)
			}
		}
		if l.Holder == "" {
			l.Holder = holder
		}
		l.Paths = next
		out = l
		return Changes{Put: []Lease{l}}, nil
	})
	if err != nil {
		return Lease{}, nil, err
	}
	return out, added, nil
}

// seenEvery is how often Seen records news for one claim: calls closer
// together than this change nothing, so an agent's every call doesn't
// write the claims.
const seenEvery = time.Minute

// seenDue reports whether l is a claim of agent, as holder, that Seen
// should record news for at now. Names compare ignoring case, trimmed, but
// with the start ID kept (not agentname.Same): a later run of the same role
// never keeps an earlier run's claims alive.
func seenDue(l Lease, agent, holder string, now time.Time) bool {
	return SameAgent(l.Agent, agent) && l.Holder == holder && l.Expires.After(now) && now.Sub(l.LastNews()) >= seenEvery
}

// SameAgent says whether a and b name one agent: the full name, start ID
// included, ignoring case and spaces around it. Every agent-name comparison
// in lease and route goes through it (Seen, HeldIn, and route's mine and
// exactly), so a claim is found and kept alive under any case of its name.
func SameAgent(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// Seen records news from agent, calling as holder (see Lease.Holder), in
// repo: every active claim of that agent (by full name, any case) and exact holder
// gets LastSeen = now and lasts until now+ttl, ttl being the repository's
// claim length. Any call an agent makes counts, so a claim ends ttl after
// its agent was last heard from. A claim seen less than seenEvery ago is
// left as it is. It returns how many claims changed. The agent name is
// compared ignoring case, start ID included (see seenDue).
//
// Rule for news: it is recorded only after the same checks as every other
// call (the caller's key, and for a started run its role). Entry points
// such as the status page's ?agent= do not add their own; they call Seen
// and it is written down here once.
func (s *Store) Seen(repo, agent, holder string, ttl time.Duration, now time.Time) (int, error) {
	if ttl <= 0 {
		return 0, nil
	}
	return s.SeenEach(repo, agent, holder, func(Lease) time.Duration { return ttl }, now)
}

// SeenEach is Seen with a length per claim: ttlOf(l) is how long claim l
// lasts from now (as route.Router.RenewTTL works it out while the
// repository's settings can't be read: the length the claim was last
// given). A claim it gives no length (0 or less) is left as it is.
func (s *Store) SeenEach(repo, agent, holder string, ttlOf func(Lease) time.Duration, now time.Time) (int, error) {
	if agent == "" || ttlOf == nil || repo == "" {
		return 0, nil
	}
	due := func(l Lease) (time.Duration, bool) {
		if !seenDue(l, agent, holder, now) {
			return 0, false
		}
		ttl := ttlOf(l)
		return ttl, ttl > 0
	}
	// A read first: most calls have nothing to record, and a read takes no
	// lock.
	active, err := s.ReadActive(repo, now)
	if err != nil {
		return 0, err
	}
	found := false
	for _, l := range active {
		if _, ok := due(l); ok {
			found = true
			break
		}
	}
	if !found {
		return 0, nil
	}
	n := 0
	err = s.change(repo, func(list []Lease) (Changes, error) {
		var ch Changes
		for _, l := range list {
			ttl, ok := due(l)
			if !ok {
				continue
			}
			l.LastSeen, l.Expires = now, now.Add(ttl)
			ch.Put = append(ch.Put, l)
		}
		n = len(ch.Put)
		return ch, nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
