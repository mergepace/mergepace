package agenttoken

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeBackend is a Backend in memory that several registries (server
// copies) share, like the database.
type fakeBackend struct {
	mu    sync.Mutex
	rows  map[string]Issued
	clock time.Time
	fail  error // every call fails with it while set
	reads int
	asked []string // the nonces of the last Keys call
	// onRead, when set, runs once after the next Keys or Changed call
	// has read its rows, before it returns (as a save on another
	// goroutine finishing meanwhile would).
	onRead func()
	// cancelFail, while set, fails Cancel calls only; cancels counts the
	// Cancel calls.
	cancelFail error
	cancels    int
	// cancelDelay, when set, is how long each Cancel takes (or until its
	// context ends, which fails it).
	cancelDelay time.Duration
	// changedFail, while set, fails Changed calls only; changes counts
	// the Changed calls.
	changedFail error
	changes     int
}

// afterRead runs onRead once, without f.mu held.
func (f *fakeBackend) afterRead() {
	f.mu.Lock()
	h := f.onRead
	f.onRead = nil
	f.mu.Unlock()
	if h != nil {
		h()
	}
}

func newFakeBackend() *fakeBackend { return &fakeBackend{rows: map[string]Issued{}} }

func (f *fakeBackend) Insert(ctx context.Context, t Issued, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	if _, ok := f.rows[t.Nonce]; ok {
		return nil
	}
	key := LimitKey(t)
	n, live, recent, held := 0, 0, 0, 0
	for _, x := range f.rows {
		if !now.Before(x.Expires) {
			continue
		}
		held++
		if LimitKey(x) != key {
			continue
		}
		n++
		if x.Parent == t.Parent {
			recent++
			if x.Live(now) {
				live++
			}
		}
	}
	switch {
	case t.Kind == KindStart && TooManyStarts(live, recent, t.Parent):
		return ErrTooManyStarts
	case t.Kind != KindStart && n >= MaxPerRepo:
		return ErrRepoFull
	case held >= MaxHeld:
		return ErrServerFull
	}
	f.rows[t.Nonce] = t
	return nil
}

func (f *fakeBackend) Keys(ctx context.Context, nonces []string) ([]Issued, error) {
	defer f.afterRead()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.asked = append([]string(nil), nonces...)
	if f.fail != nil {
		return nil, f.fail
	}
	var out []Issued
	for _, n := range nonces {
		if t, ok := f.rows[n]; ok {
			out = append(out, t)
		}
	}
	return out, nil
}

func (f *fakeBackend) Changed(ctx context.Context, since, now time.Time) ([]Issued, time.Time, error) {
	defer f.afterRead()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	f.changes++
	if f.fail != nil {
		return nil, time.Time{}, f.fail
	}
	if f.changedFail != nil {
		return nil, time.Time{}, f.changedFail
	}
	if err := ctx.Err(); err != nil {
		return nil, time.Time{}, err // out of time, as a database read would be
	}
	var out []Issued
	for _, t := range f.rows {
		if now.Before(t.Expires) {
			out = append(out, t)
		}
	}
	return out, f.clock, nil
}

func (f *fakeBackend) Cancel(ctx context.Context, nonce, by string, byID int64, at time.Time) (Issued, bool, error) {
	f.mu.Lock()
	f.cancels++
	delay := f.cancelDelay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return Issued{}, false, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return Issued{}, false, f.fail
	}
	if f.cancelFail != nil {
		return Issued{}, false, f.cancelFail
	}
	t, ok := f.rows[nonce]
	if !ok {
		return Issued{}, false, nil
	}
	if t.Cancelled.IsZero() {
		t.Cancelled, t.CancelledBy, t.CancelledByID = at, by, byID
		f.rows[nonce] = t
	}
	return t, true, nil
}

func (f *fakeBackend) CancelParent(ctx context.Context, parent, by string, at time.Time) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, f.fail
	}
	var out []string
	for n, t := range f.rows {
		if t.Kind == KindStart && t.Parent == parent && t.Cancelled.IsZero() {
			t.Cancelled, t.CancelledBy = at, by
			f.rows[n] = t
			out = append(out, n)
		}
	}
	return out, nil
}

func (f *fakeBackend) SetLostAdmin(ctx context.Context, nonce string, at time.Time) (time.Time, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return time.Time{}, false, f.fail
	}
	t, ok := f.rows[nonce]
	if !ok {
		return time.Time{}, false, nil
	}
	if at.IsZero() || t.LostAdmin.IsZero() {
		t.LostAdmin = at
		f.rows[nonce] = t
	}
	return t.LostAdmin, true, nil
}

func (f *fakeBackend) setFail(err error) {
	f.mu.Lock()
	f.fail = err
	f.mu.Unlock()
}

// twoCopies is two server copies on one Backend.
func twoCopies(t *testing.T, now time.Time) (*fakeBackend, *Registry, *Registry) {
	t.Helper()
	be := newFakeBackend()
	a, b := &Registry{}, &Registry{}
	for _, r := range []*Registry{a, b} {
		r.WaitForSaved()
		if err := r.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
	}
	return be, a, b
}

// #917: a key made on copy A works on copy B; cancelled on A, it is
// refused on B at the next check, with no save or read in between.
func TestCopiesShareKeys(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	_, a, b := twoCopies(t, now)
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check(s, tok, now); err != nil {
		t.Fatalf("copy B, key made on A: %v", err)
	}
	if got, ok := b.Get(c.Nonce); !ok || got.By != "octo" {
		t.Fatalf("copy B's Get: %+v %v", got, ok)
	}
	if _, err := a.Cancel(c.Nonce, "admin", now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check(s, tok, now); !errors.Is(err, ErrCancelled) {
		t.Fatalf("copy B after A cancelled: %v, want ErrCancelled", err)
	}
	if got, _ := b.Get(c.Nonce); got.CancelledBy != "admin" {
		t.Fatalf("copy B's record after the cancel: %+v", got)
	}
	if list, _ := a.Unsaved(now); len(list) != 0 {
		t.Fatalf("%d keys left to save: the Backend has them all", len(list))
	}

	// A worker key cancelled on B stops its start keys checked on A.
	wtok, w, _ := s.MakeWorker([]string{"acme/app"}, RoleBuilder, "octo", 7, now)
	if err := a.Add(w, now); err != nil {
		t.Fatal(err)
	}
	stok, sc, err := s.MakeStart(w, "acme/app", "s-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Add(sc, now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Check(s, stok, now); err != nil {
		t.Fatalf("start key on B: %v", err)
	}
	if _, err := b.Cancel(w.Nonce, "admin", now); err != nil {
		t.Fatal(err)
	}
	for _, tk := range []string{wtok, stok} {
		if _, err := a.Check(s, tk, now); !errors.Is(err, ErrCancelled) {
			t.Fatalf("copy A after B cancelled the worker key: %v, want ErrCancelled", err)
		}
	}
}

// The start key caps count the keys every copy made.
func TestStartCapsAcrossCopies(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	_, a, b := twoCopies(t, now)
	_, w, _ := s.MakeWorker([]string{"acme/app"}, RoleBuilder, "octo", 7, now)
	if err := a.Add(w, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxLiveStarts; i++ {
		_, sc, _ := s.MakeStart(w, "acme/app", "s-"+string(rune('a'+i)), now)
		on := a
		if i%2 == 1 {
			on = b
		}
		if err := on.Add(sc, now); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	_, sc, _ := s.MakeStart(w, "acme/app", "s-z", now)
	for _, on := range []*Registry{a, b} {
		if err := on.Add(sc, now); !errors.Is(err, ErrTooManyStarts) {
			t.Fatalf("one start key past the cap: %v, want ErrTooManyStarts", err)
		}
	}
}

// When the Backend can't be read, keys are refused for now (fail closed),
// not let through on memory's copy; a cancel is kept here and saved later.
func TestBackendDownFailsClosed(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, _ := twoCopies(t, now)
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	down := errors.New("connection refused")
	be.setFail(down)
	if _, err := a.Check(s, tok, now); !errors.Is(err, ErrNotRead) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("check with the database down: %v, want ErrUnavailable (ErrNotRead)", err)
	}
	_, c2, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c2, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("making a key with the database down: %v, want ErrUnavailable", err)
	}
	if _, err := a.Cancel(c.Nonce, "admin", now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancel with the database down: %v, want ErrUnavailable", err)
	}
	if list, _ := a.Unsaved(now); len(list) != 1 || list[0].Cancelled.IsZero() {
		t.Fatalf("the cancel isn't kept to be saved: %+v", list)
	}
	be.setFail(nil)
	// The Backend never got the cancel, yet memory's cancel holds.
	if _, err := a.Check(s, tok, now); !errors.Is(err, ErrCancelled) {
		t.Fatalf("check after the database came back: %v, want ErrCancelled", err)
	}
}

// Lists read the other copies' changes once memory's copy is older than
// listFresh, and not before.
func TestListsReadOtherCopiesChanges(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	_, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	reads := be.reads
	be.mu.Unlock()
	if n := len(b.Live(now)); n != 0 {
		t.Fatalf("copy B's list read again before listFresh: %d keys", n)
	}
	b.mu.Lock()
	b.readAt = time.Now().Add(-listFresh)
	b.mu.Unlock()
	if live := b.Live(now); len(live) != 1 || live[0].Nonce != c.Nonce {
		t.Fatalf("copy B's list after listFresh: %+v", live)
	}
	be.mu.Lock()
	if be.reads != reads+1 {
		t.Errorf("%d reads, want 1", be.reads-reads)
	}
	be.mu.Unlock()
}

// Launcher removal and loss of admin go to the Backend; a removal while
// it is down is applied at the next full read.
func TestCIStartsAndLostAdminOnBackend(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	r := Repo{Name: "acme/app", Host: "github.com", ID: "42"}
	tok1, c1, err := s.MakeCIStart(r, "l-1", "s-1", RoleBuilder, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Add(c1, now); err != nil {
		t.Fatal(err)
	}
	if n, _ := b.CancelCIStarts("l-1", "launcher removed", now); n != 1 {
		t.Fatalf("CancelCIStarts on B = %d, want 1", n)
	}
	if _, err := a.Check(s, tok1, now); !errors.Is(err, ErrCancelled) {
		t.Fatalf("removed launcher's key on A: %v", err)
	}

	tok2, c2, _ := s.MakeCIStart(r, "l-2", "s-2", RoleBuilder, "", now)
	if err := a.Add(c2, now); err != nil {
		t.Fatal(err)
	}
	be.setFail(errors.New("down"))
	b.CancelCIStarts("l-2", "launcher removed", now)
	be.setFail(nil)
	if err := b.Refresh(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if got, ok := b.Get(c2.Nonce); !ok || got.Cancelled.IsZero() {
		t.Fatalf("key of a launcher removed while the database was down: %+v %v", got, ok)
	}
	if list, _ := b.Unsaved(now); len(list) != 1 {
		t.Fatalf("its cancel isn't kept to be saved: %+v", list)
	}
	_ = tok2

	_, oc, _ := s.MakeOwned("acme/app", "octo", 7, now)
	if err := a.Add(oc, now); err != nil {
		t.Fatal(err)
	}
	lost := now.Add(-time.Hour)
	if got := b.SetLostAdmin(oc.Nonce, lost); !got.Equal(lost.UTC()) {
		t.Fatalf("SetLostAdmin on B = %v", got)
	}
	if got := a.SetLostAdmin(oc.Nonce, now); !got.Equal(lost.UTC()) {
		t.Fatalf("A's later loss = %v, want B's first one %v", got, lost)
	}
	if got := a.SetLostAdmin(oc.Nonce, time.Time{}); !got.IsZero() {
		t.Fatalf("cleared on A = %v", got)
	}
	be.mu.Lock()
	row := be.rows[oc.Nonce]
	be.mu.Unlock()
	if !row.LostAdmin.IsZero() {
		t.Fatalf("the clear didn't reach the database: %v", row.LostAdmin)
	}
}

// KeepFresh reads other copies' changes without a page view: a launcher
// removed while the database couldn't be written has its CI start keys
// cancelled at the next read, other copies' keys included, and a key made
// on another copy is held here, so the claims can tell who made it.
func TestKeepFreshAppliesRemovedLaunchers(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: KeepFresh's timer runs on fake time, and
	// synctest.Wait returns once its refresh is done.
	synctest.Test(t, func(t *testing.T) {
		s, _ := NewSigner(key)
		now := time.Now()
		be, a, b := twoCopies(t, now)
		r := Repo{Name: "acme/app", Host: "github.com", ID: "42"}
		_, c, err := s.MakeCIStart(r, "l-1", "s-1", RoleBuilder, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Add(c, now); err != nil {
			t.Fatal(err)
		}
		be.setFail(errors.New("down"))
		if _, err := b.CancelCIStarts("l-1", "launcher removed", now); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("CancelCIStarts with the database down: %v, want ErrUnavailable", err)
		}
		be.setFail(nil)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		const every = 2 * time.Millisecond
		go func() {
			defer close(done)
			b.KeepFresh(ctx, every, func() time.Time { return now }, nil)
		}()
		time.Sleep(3 * every / 2) // KeepFresh's first refresh is due by then
		synctest.Wait()
		if got, ok := b.Held(c.Nonce); !ok || got.Cancelled.IsZero() {
			t.Fatalf("A's CI start key on B after KeepFresh: %+v %v; want held and cancelled", got, ok)
		}
		cancel()
		<-done
		if list, _ := b.Unsaved(now); len(list) != 1 {
			t.Fatalf("the cancel isn't kept to be saved: %+v", list)
		}
	})
}

// RefreshCount counts the keys whose repository IDs it changed, once.
func TestRefreshCountCountsNewIDs(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	_, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if _, err := b.RefreshCount(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	row := be.rows[c.Nonce]
	row.Host, row.RepoID = "github.com", "42"
	be.rows[c.Nonce] = row
	be.mu.Unlock()
	if n, err := b.RefreshCount(context.Background(), now); err != nil || n != 1 {
		t.Fatalf("after the fill: %d, %v; want 1", n, err)
	}
	if n, err := b.RefreshCount(context.Background(), now); err != nil || n != 0 {
		t.Fatalf("again: %d, %v; want 0", n, err)
	}
}

// GetMany reads the keys memory doesn't hold in one query, at most
// MaxGetMany of them, under the caller's context; held keys aren't read
// again, and a failed read returns only what memory holds.
func TestGetManyReadsOnce(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	_, held, _ := s.Make("acme/app", "octo", now)
	_, other, _ := s.Make("acme/app", "octo", now)
	if err := b.Add(held, now); err != nil {
		t.Fatal(err)
	}
	if err := a.Add(other, now); err != nil { // made through the other copy
		t.Fatal(err)
	}
	nonces := []string{held.Nonce, other.Nonce, other.Nonce, ""}
	for i := range MaxGetMany + 8 {
		nonces = append(nonces, fmt.Sprintf("gone-%d", i))
	}
	be.mu.Lock()
	reads := be.reads
	be.mu.Unlock()
	got := b.GetMany(context.Background(), nonces)
	be.mu.Lock()
	n, asked := be.reads-reads, be.asked
	be.mu.Unlock()
	if n != 1 || len(asked) != MaxGetMany || slices.Contains(asked, held.Nonce) || !slices.Contains(asked, other.Nonce) {
		t.Fatalf("%d reads asking %d keys (%v), want one asking %d without the held key", n, len(asked), asked, MaxGetMany)
	}
	if len(got) != 2 || got[held.Nonce].Nonce != held.Nonce || got[other.Nonce].Nonce != other.Nonce {
		t.Fatalf("got %+v, want the two keys", got)
	}
	if _, ok := b.Held(other.Nonce); !ok {
		t.Fatal("the key read isn't in memory")
	}
	// Ended context: nothing is read; what memory holds is still given.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := b.GetMany(ctx, []string{held.Nonce, "gone-x"}); len(got) != 1 || be.reads != reads+1 {
		t.Fatalf("after the context ended: %+v, %d reads", got, be.reads-reads)
	}
	// A failed read: only what memory holds.
	be.setFail(errors.New("db down"))
	if got := b.GetMany(context.Background(), []string{held.Nonce, "gone-y"}); len(got) != 1 {
		t.Fatalf("failed read: %+v", got)
	}
	be.setFail(nil)
}

// drop removes the row for nonce, as a database restored from an older
// backup would.
func (f *fakeBackend) drop(nonce string) {
	f.mu.Lock()
	delete(f.rows, nonce)
	f.mu.Unlock()
}

// #1697: a running server refuses a key whose row the database no longer
// has (fail closed), as it would after a restart, and forgets it.
func TestMissingRowRefused(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, _ := twoCopies(t, now)
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Check(s, tok, now); err != nil {
		t.Fatalf("check before the row is gone: %v", err)
	}
	be.drop(c.Nonce)
	_, err := a.Check(s, tok, now)
	if !errors.Is(err, ErrNotListed) {
		t.Fatalf("check after the row is gone: %v, want ErrNotListed", err)
	}
	if !strings.Contains(err.Error(), "Make a new one on the repository's Agents tab") {
		t.Fatalf("refusal doesn't say what to do next: %q", err)
	}
	if _, ok := a.Get(c.Nonce); ok {
		t.Fatal("the key whose row is gone is still held")
	}
	if n := len(a.byRepo[LimitKey(issuedFrom(c))]); n != 0 {
		t.Fatalf("the repository still counts %d keys", n)
	}

	// A start key whose worker key's row is gone is refused too.
	_, w, _ := s.MakeWorker([]string{"acme/app"}, RoleBuilder, "octo", 7, now)
	if err := a.Add(w, now); err != nil {
		t.Fatal(err)
	}
	stok, sc, err := s.MakeStart(w, "acme/app", "s-1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Add(sc, now); err != nil {
		t.Fatal(err)
	}
	be.drop(w.Nonce)
	if _, err := a.Check(s, stok, now); !errors.Is(err, ErrNotListed) {
		t.Fatalf("start key after its worker key's row is gone: %v, want ErrNotListed", err)
	}
}

// A key made here before the database opened, whose first save hasn't
// happened yet, isn't in the database: it is refused for now (try again),
// not forgotten, and works once the save writes it.
func TestUnsavedKeyRefusedUntilSaved(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be := newFakeBackend()
	r := &Registry{}
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := r.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if err := r.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Check(s, tok, now); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("check before the first save: %v, want ErrUnavailable", err)
	}
	if _, ok := r.Get(c.Nonce); !ok {
		t.Fatal("the key not saved yet was forgotten")
	}
	list, mark := r.Unsaved(now)
	for _, k := range list {
		if err := be.Insert(context.Background(), k, now); err != nil {
			t.Fatal(err)
		}
	}
	r.Saved(mark)
	if _, err := r.Check(s, tok, now); err != nil {
		t.Fatalf("check after the save: %v", err)
	}
}

// saveAll writes r's unsaved keys to f and marks them saved, as the
// server's save does.
func saveAll(t *testing.T, f *fakeBackend, r *Registry, now time.Time) {
	t.Helper()
	list, mark := r.Unsaved(now)
	for _, k := range list {
		if err := f.Insert(context.Background(), k, now); err != nil {
			t.Error(err)
		}
	}
	r.Saved(mark)
}

// #1749, item 1: a key made here whose first save finishes while a check's
// read runs (so the read misses it) is kept and accepted, not forgotten
// as a key whose row is gone.
func TestKeySavedDuringLoadKept(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be := newFakeBackend()
	r := &Registry{}
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := r.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if err := r.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	be.onRead = func() { saveAll(t, be, r, now) }
	be.mu.Unlock()
	if _, err := r.Check(s, tok, now); err != nil && !errors.Is(err, ErrUnavailable) {
		t.Fatalf("check while the save finishes: %v, want accepted or try again", err)
	}
	if _, ok := r.Get(c.Nonce); !ok {
		t.Fatal("a key saved during the read was forgotten")
	}
	if _, err := r.Check(s, tok, now); err != nil {
		t.Fatalf("check after the save: %v", err)
	}
}

// #1749, item 2: a full read forgets a key the database no longer returns,
// so lists stop showing it; a key whose first save finishes during that
// read is kept.
func TestFullReadForgetsMissingRow(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be := newFakeBackend()
	a := &Registry{}
	_, kept, _ := s.Make("acme/web", "octo", now)
	if err := a.Add(kept, now); err != nil { // before the database: waits for its save
		t.Fatal(err)
	}
	if err := a.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	_, gone, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(gone, now); err != nil {
		t.Fatal(err)
	}
	be.drop(gone.Nonce)
	be.mu.Lock()
	be.onRead = func() { saveAll(t, be, a, now) }
	be.mu.Unlock()
	later := now.Add(fullRefreshEvery + time.Minute)
	if err := a.Refresh(context.Background(), later); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.Get(gone.Nonce); ok {
		t.Fatal("a key whose row is gone is still listed after a full read")
	}
	if slices.ContainsFunc(a.All(later), func(t Issued) bool { return t.Nonce == gone.Nonce }) {
		t.Fatal("All still lists the key whose row is gone")
	}
	if _, ok := a.Get(kept.Nonce); !ok {
		t.Fatal("a key saved during the full read was forgotten")
	}
}

// #1930: a queued cancel UseBackend couldn't write is written by the next
// Refresh, and the key is refused on every copy. The writes stop at the
// first failure and run within writeQueuedLimit in all.
func TestQueuedCancelWriteRetried(t *testing.T) {
	t.Parallel()

	s, _ := NewSigner(key)
	now := time.Now()
	be := newFakeBackend()
	other := &Registry{}
	if err := other.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	var toks []string
	var nonces []string
	r := &Registry{}
	r.WaitForSaved()
	be.mu.Lock()
	be.onRead = func() {
		// Saved by another copy while r's first read runs, then cancelled
		// on r: the read doesn't have them.
		for i := range 3 {
			tok, c, _ := s.Make("acme/app", "octo", now.Add(time.Duration(i)*time.Second))
			if err := other.Add(c, now); err != nil {
				t.Error(err)
			}
			toks, nonces = append(toks, tok), append(nonces, c.Nonce)
		}
		saveAll(t, be, other, now)
		for _, n := range nonces {
			r.CancelBy(n, "sign-in refused", 7, now)
		}
		be.mu.Lock()
		be.cancelFail = errors.New("database down")
		be.mu.Unlock()
	}
	be.mu.Unlock()
	if err := r.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	calls := be.cancels
	be.cancelFail = nil
	be.mu.Unlock()
	if calls != 1 {
		t.Fatalf("Cancel called %d times after a failure, want 1 (stop at the first)", calls)
	}
	if len(r.cancelQueue) != 3 {
		t.Fatalf("queue holds %d, want the 3 not written", len(r.cancelQueue))
	}
	// Another copy still takes them: not written yet.
	if _, err := other.Check(s, toks[0], now); err != nil {
		t.Fatalf("before the retry: %v", err)
	}

	// The next Refresh writes them.
	if err := r.Refresh(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i, tok := range toks {
		if _, err := other.Check(s, tok, now); !errors.Is(err, ErrCancelled) {
			t.Fatalf("key %d on the other copy after Refresh = %v, want ErrCancelled", i, err)
		}
		if got := be.rows[nonces[i]]; got.CancelledBy != "sign-in refused" || got.CancelledByID != 7 {
			t.Fatalf("saved as %+v", got)
		}
	}
	if len(r.cancelQueue) != 0 {
		t.Fatalf("queue left: %v", r.cancelQueue)
	}

	// One the Backend has no key for is tried once, not at every Refresh.
	r2 := &Registry{}
	r2.WaitForSaved()
	r2.CancelBy("never", "x", 0, now)
	if err := r2.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	before := be.cancels
	be.mu.Unlock()
	if err := r2.Refresh(context.Background(), now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	after := be.cancels
	be.mu.Unlock()
	if after != before {
		t.Fatalf("a cancel with no key in the database was written again (%d calls)", after-before)
	}
	if _, ok := r2.cancelQueue["never"]; !ok {
		t.Fatal("a cancel whose key may still show up was dropped early")
	}
}

// #1930: writeQueued stops once its time limit (writeQueuedLimit) passes,
// even while every write succeeds: the cancels not written stay queued,
// still to write, and the next Refresh writes them.
func TestQueuedCancelWritesStopAtLimit(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: the writes' 10ms each and the 30ms limit pass
	// on fake time.
	synctest.Test(t, func(t *testing.T) {
		s, _ := NewSigner(key)
		now := time.Now()
		be := newFakeBackend()
		other := &Registry{}
		if err := other.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		const n = 10
		var toks, nonces []string
		r := &Registry{writeLimit: 30 * time.Millisecond}
		r.WaitForSaved()
		be.mu.Lock()
		be.onRead = func() {
			// Saved by another copy while r's first read runs, then cancelled
			// on r: the read doesn't have them.
			for i := range n {
				tok, c, _ := s.Make("acme/app", "octo", now.Add(time.Duration(i)*time.Second))
				if err := other.Add(c, now); err != nil {
					t.Error(err)
				}
				toks, nonces = append(toks, tok), append(nonces, c.Nonce)
			}
			saveAll(t, be, other, now)
			for _, nonce := range nonces {
				r.CancelBy(nonce, "sign-in refused", 7, now)
			}
			be.mu.Lock()
			be.cancelDelay = 10 * time.Millisecond // 10 writes take 100 ms, over the 30 ms limit
			be.mu.Unlock()
		}
		be.mu.Unlock()
		if err := r.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		be.mu.Lock()
		calls := be.cancels
		be.cancelDelay = 0
		be.mu.Unlock()
		r.mu.Lock()
		left := len(r.cancelQueue)
		for nonce, q := range r.cancelQueue {
			if !q.write {
				t.Errorf("cancel %s left by the time limit isn't marked to write", nonce)
			}
		}
		r.writeLimit = 0
		r.mu.Unlock()
		if calls >= n || left == 0 {
			t.Fatalf("%d writes, %d left queued: the writes didn't stop at the limit", calls, left)
		}

		// The next Refresh writes the rest.
		if err := r.Refresh(context.Background(), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		for i, tok := range toks {
			if _, err := other.Check(s, tok, now); !errors.Is(err, ErrCancelled) {
				t.Fatalf("key %d on the other copy after Refresh = %v, want ErrCancelled", i, err)
			}
		}
		if len(r.cancelQueue) != 0 {
			t.Fatalf("queue left: %v", r.cancelQueue)
		}
	})
}

// #1943: Refresh gives the queued cancel writes only part of its caller's
// time, so slow writes still leave the read after them time to run; a
// key whose cancel wasn't written is still refused here.
func TestQueuedCancelWritesLeaveTimeToRead(t *testing.T) {
	t.Parallel()
	// In a synctest bubble: the slow write and the 200ms wait pass on fake
	// time.
	synctest.Test(t, func(t *testing.T) {
		s, _ := NewSigner(key)
		now := time.Now()
		be := newFakeBackend()
		other := &Registry{}
		if err := other.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		var tok, nonce string
		r := &Registry{}
		r.WaitForSaved()
		be.mu.Lock()
		be.onRead = func() {
			// Saved by another copy while r's first read runs, then cancelled
			// on r; then the database stops answering cancels.
			var c Claims
			tok, c, _ = s.Make("acme/app", "octo", now)
			if err := other.Add(c, now); err != nil {
				t.Error(err)
			}
			nonce = c.Nonce
			saveAll(t, be, other, now)
			r.CancelBy(nonce, "sign-in refused", 7, now)
			be.mu.Lock()
			be.cancelFail = errors.New("database down")
			be.mu.Unlock()
		}
		be.mu.Unlock()
		if err := r.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		// Each cancel write now takes until its time runs out.
		be.mu.Lock()
		be.cancelFail = nil
		be.cancelDelay = time.Hour
		be.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := r.Refresh(ctx, now.Add(time.Minute)); err != nil {
			t.Fatalf("Refresh after a slow cancel write = %v, want the read to have had time", err)
		}
		// The read got the key, and with it the cancel not written.
		if _, err := r.Check(s, tok, now); !errors.Is(err, ErrCancelled) {
			t.Fatalf("a key with a queued cancel = %v, want ErrCancelled", err)
		}
	})
}

// #1943: cancels refused because the queue is full are logged once per
// wait, not once each, and the log never holds a key.
func TestFullQueueLoggedOncePerWait(t *testing.T) {
	t.Parallel()

	now := time.Now()
	var logged strings.Builder
	r := &Registry{Log: slog.New(slog.NewTextHandler(&logged, nil))}
	r.WaitForSaved()
	for i := range maxCancelQueue {
		r.CancelBy(fmt.Sprintf("n%d", i), "x", 0, now)
	}
	for i := range 3 {
		if _, err := r.CancelBy(fmt.Sprintf("over%d", i), "x", 0, now); !errors.Is(err, ErrCancelNotQueued) {
			t.Fatalf("cancel %d past the cap = %v, want ErrCancelNotQueued", i, err)
		}
	}
	if n := strings.Count(logged.String(), "couldn't be queued"); n != 1 {
		t.Fatalf("logged %d times in one wait, want once: %q", n, logged.String())
	}
	if strings.Contains(logged.String(), "over") {
		t.Fatalf("logged a key: %q", logged.String())
	}
	// A new wait logs again.
	r.WaitForSaved()
	if _, err := r.CancelBy("over9", "x", 0, now); !errors.Is(err, ErrCancelNotQueued) {
		t.Fatalf("cancel past the cap in a new wait = %v, want ErrCancelNotQueued", err)
	}
	if n := strings.Count(logged.String(), "couldn't be queued"); n != 2 {
		t.Fatalf("logged %d times over two waits, want twice", n)
	}
}

// #4915: in requests mode no KeepFresh timer runs, so a check refreshes
// the keys first when the last refresh is KeepFreshEvery old or more, and
// refuses the key when that refresh fails (fail closed). In always mode a
// check never refreshes.
func TestRequestsCheckRefreshesWhenStale(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be := newFakeBackend()
	r := &Registry{Requests: true}
	r.WaitForSaved()
	if err := r.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := r.Add(c, now); err != nil {
		t.Fatal(err)
	}
	reads := func() int {
		be.mu.Lock()
		defer be.mu.Unlock()
		return be.changes
	}
	start := reads()
	if _, err := r.Check(s, tok, now.Add(KeepFreshEvery-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := reads() - start; got != 0 {
		t.Fatalf("fresh: %d refreshes in the check, want 0", got)
	}
	at := now.Add(KeepFreshEvery)
	if _, err := r.Check(s, tok, at); err != nil {
		t.Fatal(err)
	}
	if got := reads() - start; got != 1 {
		t.Fatalf("stale: %d refreshes in the check, want 1", got)
	}
	if _, err := r.Check(s, tok, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := reads() - start; got != 1 {
		t.Fatalf("just refreshed: %d refreshes in all, want still 1", got)
	}

	// The refresh fails: the key is refused for now, in requests mode only.
	be.mu.Lock()
	be.changedFail = errors.New("database down")
	be.mu.Unlock()
	late := at.Add(2 * KeepFreshEvery)
	if _, err := r.Check(s, tok, late); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stale, refresh failing: %v, want ErrUnavailable", err)
	}
	always := &Registry{}
	always.WaitForSaved()
	be.mu.Lock()
	be.changedFail = nil
	be.mu.Unlock()
	if err := always.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	be.changedFail = errors.New("database down")
	be.mu.Unlock()
	before := reads()
	if _, err := always.Check(s, tok, late); err != nil {
		t.Fatalf("always mode, stale: %v, want the key to work as before", err)
	}
	if got := reads() - before; got != 0 {
		t.Fatalf("always mode: %d refreshes in the check, want 0", got)
	}
}

// #4915: the refresh job runs Refresh, is next due at KeepFresh's pace and
// returns a failing read so the scheduler backs it off; a job that ran
// keeps checks from refreshing again.
func TestRefreshDue(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	b.Requests = true
	tok, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	at := now.Add(KeepFreshEvery)
	next, err := b.RefreshDue(context.Background(), "", at)
	if err != nil || !next.Equal(at.Add(KeepFreshEvery)) {
		t.Fatalf("RefreshDue = %v, %v; want %v, nil", next, err, at.Add(KeepFreshEvery))
	}
	if _, ok := b.Get(c.Nonce); !ok {
		t.Fatal("the key made on A isn't held on B after the job ran")
	}
	be.mu.Lock()
	start := be.changes
	be.mu.Unlock()
	if _, err := b.Check(s, tok, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	got := be.changes - start
	be.changedFail = errors.New("database down")
	be.mu.Unlock()
	if got != 0 {
		t.Fatalf("after the job: %d refreshes in the check, want 0", got)
	}
	if _, err := b.RefreshDue(context.Background(), "", at.Add(time.Hour)); err == nil {
		t.Fatal("RefreshDue with the read failing: no error")
	}
}
