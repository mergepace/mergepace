package lease

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Backend keeps the claims. A Store starts with one in memory; UseBackend
// moves it to one every server copy shares (the database, see
// store.DB.Claims), so copies never hand out the same task twice.
type Backend interface {
	// Change runs fn as one transaction holding repo's lock, so changes to
	// one repository's claims happen one at a time across every copy. fn
	// gets the repository's claims, expired ones included, oldest first,
	// and says what to change. An error from fn changes nothing and is
	// returned as is. The repository name is matched ignoring case.
	Change(ctx context.Context, repo string, fn func(list []Lease) (Changes, error)) error
	// Active is repo's claims ("" for every repository's) that run past
	// now, oldest first.
	Active(ctx context.Context, repo string, now time.Time) ([]Lease, error)
	// Get is the claim with id, expired or not.
	Get(ctx context.Context, id string) (Lease, bool, error)
	// Expire removes the claims that ran out by now and returns them. Each
	// is returned by one call only, whichever copy makes it.
	Expire(ctx context.Context, now time.Time) ([]Lease, error)
}

// Changes is what one Backend.Change writes.
type Changes struct {
	Put    []Lease  // added, or replacing the claim with the same ID
	Delete []string // the IDs of claims removed
	// Within, when set, runs in the change's own transaction once Put and
	// Delete are written (a usage reservation for the claim: the
	// reserving transaction of docs/design/usage/README.md, "Claims under
	// a budget write through"). tx is the backend's transaction (a pgx.Tx
	// for the database). An error from it changes nothing and is returned
	// as is. A backend without transactions (memory) refuses a change
	// that has it with ErrNoTransaction, changing nothing.
	Within func(ctx context.Context, tx any) error
	// End is the end records written with the change (see End): one for
	// each claim Delete ends for a reason its agent hears at its next
	// renew_claim or can_merge. A backend that keeps none (not an Ender)
	// writes nothing for them.
	End []End
	// DropEnds takes back end records (see EndRef), in the same change: each
	// goes only if the record is still the one named (same claim, reason and
	// time), so a mark written after the caller read it stays. A backend
	// that keeps none (not an Ender) has nothing to drop.
	DropEnds []EndRef
}

// EndRef names one end record: the claim it is about, its reason and the
// time it was made (End.At). A newer record for the same claim is another
// record.
type EndRef struct {
	ID     string
	Reason string
	At     time.Time
}

func (c Changes) empty() bool {
	return len(c.Put) == 0 && len(c.Delete) == 0 && c.Within == nil && len(c.End) == 0 && len(c.DropEnds) == 0
}

// End is the record of a claim that ended while its agent may still be
// working on it (#2752): its task was closed, its pull request merged or
// closed, or another session took it over. The claim's agent hears the
// reason at its next renew_claim (by the claim's ID) or can_merge (by its
// name and task), so it stops instead of working on. It lasts until a
// little after the claim itself would have ended (Expires), as long as the
// agent could still be renewing it, and no longer: the records are bounded
// by the claims that end.
type End struct {
	ID     string // the ended claim's ID
	Repo   string
	Agent  string
	Task   string
	Holder string // who made the claim (see Lease.Holder); never sent
	Reason string // EndTaskClosed, EndPRMerged, EndPRClosed or EndTakenOver
	At     time.Time
	// Expires is when the record is dropped.
	Expires time.Time
}

// The reasons an End records.
const (
	EndTaskClosed = "task_closed" // its task was closed or finished
	EndPRMerged   = "pr_merged"   // the pull request doing its task was merged
	EndPRClosed   = "pr_closed"   // the pull request doing its task was closed without merging
	EndTakenOver  = "taken_over"  // another session took the claim over
)

// Ender is a Backend that also keeps the end records (End), written in the
// change that ends the claims (Changes.End) and shared by every server
// copy. A backend that isn't one keeps none: an ended claim then just looks
// missing, as before.
type Ender interface {
	// Ended is the end record of the claim with id, if one runs past now.
	Ended(ctx context.Context, id string, now time.Time) (End, bool, error)
	// Ends is repo's end records that run past now, oldest first.
	Ends(ctx context.Context, repo string, now time.Time) ([]End, error)
}

// ErrNoTransaction is a change whose Within needs a database transaction
// made on a backend that has none (claims kept in memory): nothing is
// changed, so a claim that must reserve usage is never granted without its
// reservation.
var ErrNoTransaction = errors.New("this change needs the database: its claims are kept in memory only")

// byGranted sorts claims oldest first (by ID when granted together), the
// order every Backend returns.
func byGranted(list []Lease) {
	sort.Slice(list, func(i, j int) bool {
		if !list[i].Granted.Equal(list[j].Granted) {
			return list[i].Granted.Before(list[j].Granted)
		}
		return list[i].ID < list[j].ID
	})
}

// memory is the Backend of one server copy alone: a map, and the lease
// file when path is set.
type memory struct {
	path    string
	mu      sync.Mutex
	leases  map[string]Lease
	ends    map[string]End // end records by claim ID, never saved to the file
	version uint64         // bumped on every change
}

func (m *memory) Change(_ context.Context, repo string, fn func(list []Lease) (Changes, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var list []Lease
	for _, l := range m.leases {
		if strings.EqualFold(l.Repo, repo) {
			list = append(list, l)
		}
	}
	byGranted(list)
	ch, err := fn(list)
	if err != nil || ch.empty() {
		return err
	}
	if ch.Within != nil {
		return ErrNoTransaction
	}
	for _, id := range ch.Delete {
		delete(m.leases, id)
	}
	for _, l := range ch.Put {
		m.leases[l.ID] = l
	}
	m.putEnds(ch.End)
	for _, r := range ch.DropEnds {
		if e, ok := m.ends[r.ID]; ok && e.Reason == r.Reason && e.At.Equal(r.At) {
			delete(m.ends, r.ID)
		}
	}
	return m.save()
}

// putEnds keeps ends, dropping the records that ran out (by the newest
// record's time, so no clock is read here). Callers hold m.mu.
func (m *memory) putEnds(ends []End) {
	if len(ends) == 0 {
		return
	}
	if m.ends == nil {
		m.ends = map[string]End{}
	}
	now := ends[0].At
	for id, e := range m.ends {
		if !e.Expires.After(now) {
			delete(m.ends, id)
		}
	}
	for _, e := range ends {
		m.ends[e.ID] = e
	}
}

func (m *memory) Ended(_ context.Context, id string, now time.Time) (End, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.ends[id]
	if !ok || !e.Expires.After(now) {
		return End{}, false, nil
	}
	return e, true, nil
}

func (m *memory) Ends(_ context.Context, repo string, now time.Time) ([]End, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []End
	for _, e := range m.ends {
		if strings.EqualFold(e.Repo, repo) && e.Expires.After(now) {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *memory) Active(_ context.Context, repo string, now time.Time) ([]Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Lease
	for _, l := range m.leases {
		if (repo == "" || strings.EqualFold(l.Repo, repo)) && l.Expires.After(now) {
			out = append(out, l)
		}
	}
	byGranted(out)
	return out, nil
}

func (m *memory) Get(_ context.Context, id string) (Lease, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.leases[id]
	return l, ok, nil
}

func (m *memory) Expire(_ context.Context, now time.Time) ([]Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var gone []Lease
	for id, l := range m.leases {
		if !l.Expires.After(now) {
			delete(m.leases, id)
			gone = append(gone, l)
		}
	}
	for id, e := range m.ends {
		if !e.Expires.After(now) {
			delete(m.ends, id)
		}
	}
	if len(gone) > 0 {
		byGranted(gone)
		m.save() //nolint:errcheck // memory is right; the file catches up at the next change
	}
	return gone, nil
}

// byRepo is the unexpired claims by repository.
func (m *memory) byRepo(now time.Time) map[string][]Lease {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string][]Lease{}
	for _, l := range m.leases {
		if l.Expires.After(now) {
			k := strings.ToLower(l.Repo)
			out[k] = append(out[k], l)
		}
	}
	return out
}

// clear drops every claim held here.
func (m *memory) clear() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ends = nil
	if len(m.leases) == 0 {
		return nil
	}
	m.leases = map[string]Lease{}
	return m.save()
}

// save writes the file atomically. Callers hold m.mu.
func (m *memory) save() error {
	m.version++
	if m.path == "" {
		return nil
	}
	list := make([]fileLease, 0, len(m.leases))
	for _, l := range m.leases {
		list = append(list, fileLease{Lease: l, Holder: l.Holder, Program: l.Program, Machine: l.Machine})
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(m.path), ".leases-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), m.path)
}
