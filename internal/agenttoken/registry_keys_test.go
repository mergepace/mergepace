package agenttoken

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Held answers from memory only: a key made on another copy isn't found
// until this copy reads it, and the Backend is never read.
func TestHeldReadsMemoryOnly(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	be, a, b := twoCopies(t, now)
	_, c, _ := s.Make("acme/app", "octo", now)
	if err := a.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if got, ok := a.Held(c.Nonce); !ok || got.By != "octo" {
		t.Fatalf("Held on the copy that made it: %+v %v", got, ok)
	}
	be.mu.Lock()
	reads := be.reads
	be.mu.Unlock()
	if _, ok := b.Held(c.Nonce); ok {
		t.Fatal("Held found another copy's key it never read")
	}
	be.mu.Lock()
	defer be.mu.Unlock()
	if be.reads != reads {
		t.Fatalf("Held read the database %d times", be.reads-reads)
	}
	var nilReg *Registry
	if _, ok := nilReg.Held(c.Nonce); ok {
		t.Fatal("a nil registry holds a key")
	}
}

// #1571: while saved keys aren't read yet, a new key is refused (try again
// in a moment) rather than kept in memory past the caps the database counts;
// once read, it is counted against them as usual.
func TestAddWhileWaitingIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)
	be := newFakeBackend()
	// The repository already has its full share of keys in the database.
	for i := range MaxPerRepo {
		_, c, _ := s.Make("acme/app", "octo", now.Add(time.Duration(i)*time.Second))
		be.rows[c.Nonce] = issuedFrom(c)
	}
	kicks := 0
	reg := &Registry{Changed: func() { kicks++ }}
	reg.WaitForSaved()
	_, c, _ := s.Make("acme/app", "octo", now.Add(time.Hour))
	if err := reg.AddNamed(c, "laptop-1", now.Add(time.Hour)); !errors.Is(err, ErrNotRead) {
		t.Fatalf("AddNamed while waiting = %v, want ErrNotRead", err)
	}
	if _, ok := reg.Held(c.Nonce); ok {
		t.Fatal("a key refused while waiting is held")
	}
	if kicks != 0 {
		t.Fatalf("Changed called %d times, want 0", kicks)
	}
	if list, _ := reg.Unsaved(now.Add(time.Hour)); len(list) != 0 {
		t.Fatalf("Unsaved = %d keys, want none to write later", len(list))
	}
	// Read: the same key now meets the repository's cap.
	if err := reg.UseBackend(context.Background(), be, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddNamed(c, "laptop-1", now.Add(time.Hour)); !errors.Is(err, ErrRepoFull) {
		t.Fatalf("AddNamed once read = %v, want ErrRepoFull", err)
	}
	// Another repository's key is made and written to the database.
	_, other, _ := s.Make("acme/web", "octo", now.Add(time.Hour))
	if err := reg.AddNamed(other, "laptop-1", now.Add(time.Hour)); err != nil {
		t.Fatalf("AddNamed for another repository: %v", err)
	}
	be.mu.Lock()
	_, ok := be.rows[other.Nonce]
	be.mu.Unlock()
	if !ok {
		t.Fatal("the key wasn't written to the database")
	}
}

// Every kind of key works only while the list of keys made holds it
// (#1628): a key the list doesn't have is refused (fail closed), so a
// cancel can't be lost by a restart without a database or a missing row
// in one.
func TestKeyNotListedIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	notListed := func(t *testing.T, reg *Registry, tok, what string) {
		t.Helper()
		_, err := reg.Check(s, tok, now)
		if !errors.Is(err, ErrNotListed) || !errors.Is(err, ErrCancelled) {
			t.Fatalf("%s: %v, want ErrNotListed (matching ErrCancelled)", what, err)
		}
		if !strings.Contains(err.Error(), "Make a new one on the repository's Agents tab.") {
			t.Fatalf("%s: %q doesn't say what to do next", what, err)
		}
	}

	t.Run("without a database", func(t *testing.T) {
		t.Parallel()
		reg := &Registry{}
		tok, c, _ := s.Make("acme/app", "octo", now)
		gone, gc, _ := s.Make("acme/app", "octo", now)
		for _, x := range []Claims{c, gc} {
			if err := reg.Add(x, now); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := reg.Cancel(gc.Nonce, "admin", now); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Check(s, tok, now); err != nil {
			t.Fatalf("listed key: %v", err)
		}
		// The server restarts: memory starts empty, so keys made before
		// are refused, the cancelled one included.
		after := &Registry{}
		notListed(t, after, tok, "key made before the restart")
		notListed(t, after, gone, "key cancelled before the restart")
		// A key made since works.
		ntok, nc, _ := s.Make("acme/app", "octo", now)
		if err := after.Add(nc, now); err != nil {
			t.Fatal(err)
		}
		if _, err := after.Check(s, ntok, now); err != nil {
			t.Fatalf("key made after the restart: %v", err)
		}
	})

	t.Run("owned key", func(t *testing.T) {
		t.Parallel()
		tok, _, _ := s.MakeOwned("acme/app", "octo", 7, now)
		notListed(t, &Registry{}, tok, "owned key never added")
	})

	t.Run("missing row with a database", func(t *testing.T) {
		t.Parallel()
		be := newFakeBackend()
		reg := &Registry{}
		if err := reg.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		tok, c, _ := s.Make("acme/app", "octo", now)
		if err := reg.Add(c, now); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.Check(s, tok, now); err != nil {
			t.Fatalf("saved key: %v", err)
		}
		// The database loses the row (restored from an older backup,
		// recreated), and the server restarts.
		be.mu.Lock()
		delete(be.rows, c.Nonce)
		be.mu.Unlock()
		after := &Registry{}
		if err := after.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		notListed(t, after, tok, "key with no row")

		// A start key whose worker key has no row is refused too.
		wtok, w, _ := s.MakeWorker([]string{"acme/app"}, RoleBuilder, "octo", 7, now)
		if err := after.Add(w, now); err != nil {
			t.Fatal(err)
		}
		stok, sc, err := s.MakeStart(w, "acme/app", "s-1", now)
		if err != nil {
			t.Fatal(err)
		}
		if err := after.Add(sc, now); err != nil {
			t.Fatal(err)
		}
		if _, err := after.Check(s, stok, now); err != nil {
			t.Fatalf("start key: %v", err)
		}
		be.mu.Lock()
		delete(be.rows, w.Nonce)
		be.mu.Unlock()
		again := &Registry{}
		if err := again.UseBackend(context.Background(), be, now); err != nil {
			t.Fatal(err)
		}
		notListed(t, again, wtok, "worker key with no row")
		notListed(t, again, stok, "start key whose worker key has no row")
	})
}

// #1704: ReadMany tells "not found" (nil error, the key left out) from
// "couldn't read" (ErrKeysUnread): a failed read, an ended context, the
// saved keys not read yet, keys past MaxGetMany. Either way it returns
// what it found, and GetMany's answer is the same without the error.
func TestReadManyTellsUnreadFromMissing(t *testing.T) {
	t.Parallel()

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
	// Found and not found: no error.
	got, err := b.ReadMany(context.Background(), []string{held.Nonce, other.Nonce, "gone"})
	if err != nil || len(got) != 2 {
		t.Fatalf("read: %+v, %v; want both keys and no error", got, err)
	}
	unread := func(when string, got map[string]Issued, err error) {
		t.Helper()
		if !errors.Is(err, ErrKeysUnread) {
			t.Fatalf("%s: error %v, want ErrKeysUnread", when, err)
		}
		if _, ok := got[held.Nonce]; !ok || len(got) != 1 {
			t.Fatalf("%s: %+v, want only the key memory holds", when, got)
		}
	}
	// A failed read.
	be.setFail(errors.New("db down"))
	got, err = b.ReadMany(context.Background(), []string{held.Nonce, "gone-1"})
	unread("failed read", got, err)
	if g := b.GetMany(context.Background(), []string{held.Nonce, "gone-1"}); len(g) != 1 {
		t.Fatalf("GetMany after a failed read: %+v", g)
	}
	be.setFail(nil)
	// An ended context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err = b.ReadMany(ctx, []string{held.Nonce, "gone-2"})
	unread("ended context", got, err)
	// Past MaxGetMany: the rest aren't read.
	nonces := []string{held.Nonce}
	for i := range MaxGetMany + 1 {
		nonces = append(nonces, fmt.Sprintf("gone-%d", i+10))
	}
	got, err = b.ReadMany(context.Background(), nonces)
	unread("past MaxGetMany", got, err)
	// Only what memory holds asked for: nothing to read, no error.
	if got, err := b.ReadMany(ctx, []string{held.Nonce}); err != nil || len(got) != 1 {
		t.Fatalf("held only: %+v, %v", got, err)
	}

	// The saved keys not read yet.
	w := &Registry{}
	w.WaitForSaved()
	if got, err := w.ReadMany(context.Background(), []string{"gone"}); !errors.Is(err, ErrKeysUnread) || len(got) != 0 {
		t.Fatalf("before the saved keys were read: %+v, %v", got, err)
	}
	// Without a Backend memory holds every key: not found is no error.
	m := &Registry{}
	if got, err := m.ReadMany(context.Background(), []string{"gone"}); err != nil || len(got) != 0 {
		t.Fatalf("without a backend: %+v, %v", got, err)
	}
	// A nil registry has none.
	var none *Registry
	if got, err := none.ReadMany(context.Background(), []string{"gone"}); err != nil || len(got) != 0 {
		t.Fatalf("nil registry: %+v, %v", got, err)
	}
}

// #1749, item 3: the refusal for a key Mergepace has no record of says
// that, and what to do, without guessing why.
func TestNotListedWording(t *testing.T) {
	t.Parallel()
	const want = "Mergepace has no record of this access key. Make a new one on the repository's Agents tab."
	if got := ErrNotListed.Error(); got != want {
		t.Fatalf("ErrNotListed = %q, want %q", got, want)
	}
}

// #1871: handing a key out (CheckUnused) checks it as CheckContext does but
// leaves its "last used" as it was; a cancelled key is still refused.
func TestCheckUnusedKeepsLastUsed(t *testing.T) {
	t.Parallel()

	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	reg := &Registry{}
	tok, c, _ := s.Make("acme/app", "octo", now)
	gone, gc, _ := s.Make("acme/app", "octo", now)
	for _, cl := range []Claims{c, gc} {
		if err := reg.Add(cl, now); err != nil {
			t.Fatal(err)
		}
	}
	got, err := reg.CheckUnused(context.Background(), s, tok, now.Add(time.Hour))
	if err != nil || got.Nonce != c.Nonce {
		t.Fatalf("CheckUnused: %+v %v", got, err)
	}
	if kept, _ := reg.Get(c.Nonce); !kept.LastUsed.IsZero() {
		t.Fatalf("handing the key out recorded a use: %v", kept.LastUsed)
	}
	reg.Cancel(gc.Nonce, "octo", now)
	if _, err := reg.CheckUnused(context.Background(), s, gone, now.Add(time.Hour)); err == nil {
		t.Fatal("a cancelled key passed CheckUnused")
	}
	// CheckContext still records it.
	if _, err := reg.CheckContext(context.Background(), s, tok, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if kept, _ := reg.Get(c.Nonce); !kept.LastUsed.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("CheckContext: last used %v", kept.LastUsed)
	}
}

// #2134: LiveFor answers one repository's working keys, newest first: its
// access keys and the worker keys that list it, first or not, and no start
// keys, cancelled keys or other repositories' keys. After a rename they
// are listed under the new name only, and nothing is left under the old.
func TestLiveForOneRepository(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	r := &Registry{}
	app := Repo{Name: "acme/app", Host: "github.com", ID: "42"}
	web := Repo{Name: "acme/web", Host: "github.com", ID: "7"}
	add := func(_ string, c Claims, err error) Claims {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Add(c, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		return c
	}
	mine := add(s.MakeFor(app, "octo", 1, false, now))
	theirs := add(s.MakeFor(web, "octo", 1, false, now))
	second := add(s.MakeWorkerFor([]Repo{web, app}, RoleReviewer, "octo", 1, now))
	first := add(s.MakeWorkerFor([]Repo{app}, RoleBuilder, "octo", 1, now))
	add(s.MakeStart(first, "acme/app", "s-1", now))
	gone := add(s.MakeFor(app, "octo", 1, false, now))
	if _, err := r.Cancel(gone.Nonce, "octo", now); err != nil {
		t.Fatal(err)
	}
	nonces := func(list []Issued) string {
		var out []string
		for _, k := range list {
			out = append(out, k.Nonce)
		}
		return strings.Join(out, " ")
	}
	want := strings.Join([]string{first.Nonce, second.Nonce, mine.Nonce}, " ")
	if got := nonces(r.LiveFor("ACME/App", now)); got != want {
		t.Errorf("LiveFor = %s, want %s", got, want)
	}
	if got, want := nonces(r.LiveFor("acme/web", now)), strings.Join([]string{second.Nonce, theirs.Nonce}, " "); got != want {
		t.Errorf("acme/web: %s, want its worker key then its access key: %s", got, want)
	}
	if got := r.LiveFor("acme/app", now.Add(Lifetime*2)); len(got) != 0 {
		t.Errorf("expired keys listed: %+v", got)
	}

	if n := r.Rename("github.com", "42", "acme/new"); n != 5 {
		t.Fatalf("Rename changed %d keys, want 5", n)
	}
	if got := r.LiveFor("acme/app", now); len(got) != 0 {
		t.Errorf("the old name still lists keys: %s", nonces(got))
	}
	if got := nonces(r.LiveFor("acme/new", now)); got != want {
		t.Errorf("the new name: %s, want %s", got, want)
	}
	r.mu.Lock()
	if _, ok := r.listed["acme/app"]; ok {
		t.Errorf("the old name's entries were kept: %v", r.listed)
	}
	r.mu.Unlock()

	var nilReg *Registry
	if nilReg.LiveFor("acme/app", now) != nil {
		t.Error("nil registry listed keys")
	}
}

// #2171: a listed worker key whose repositories are gone (a path that
// skipped moveLocked) is left out of LiveFor rather than panicking.
func TestLiveForListedKeyWithoutRepos(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	r := &Registry{}
	_, c, err := s.MakeWorkerFor([]Repo{{Name: "acme/web", Host: "github.com", ID: "7"}, {Name: "acme/app", Host: "github.com", ID: "42"}}, RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Add(c, now); err != nil {
		t.Fatal(err)
	}
	if got := r.LiveFor("acme/app", now); len(got) != 1 {
		t.Fatalf("LiveFor = %+v, want the worker key", got)
	}
	r.mu.Lock()
	r.byNonce[c.Nonce].Repos = nil
	r.mu.Unlock()
	if got := r.LiveFor("acme/app", now); len(got) != 0 {
		t.Errorf("a key with no repositories listed: %+v", got)
	}
}

// #2134 review: listed holds only keys in memory. Worker keys listing
// [acme/a, acme/b] made and expiring round after round (pruned at
// MaxPerRepo), renamed, or forgotten by a full Backend read leave nothing
// behind under acme/b.
func TestListedBounded(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	r := &Registry{}
	a := Repo{Name: "acme/a", Host: "github.com", ID: "1"}
	b := Repo{Name: "acme/b", Host: "github.com", ID: "2"}
	listedB := func() int {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.listed["acme/b"])
	}
	for round := range 3 {
		for range MaxPerRepo {
			_, c, err := s.MakeWorkerFor([]Repo{a, b}, RoleReviewer, "octo", 1, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Add(c, now); err != nil {
				t.Fatal(err)
			}
		}
		if got := listedB(); got > MaxPerRepo {
			t.Fatalf("round %d: listed[acme/b] holds %d, more than the %d live keys", round, got, MaxPerRepo)
		}
		now = now.Add(Lifetime + time.Minute)
	}

	// A rename of acme/b moves its entries; nothing stays under the old name.
	if n := r.Rename("github.com", "2", "acme/c"); n != MaxPerRepo {
		t.Fatalf("Rename changed %d keys, want %d", n, MaxPerRepo)
	}
	r.mu.Lock()
	old, renamed := len(r.listed["acme/b"]), len(r.listed["acme/c"])
	r.mu.Unlock()
	if old != 0 || renamed != MaxPerRepo {
		t.Fatalf("after the rename: %d under acme/b, %d under acme/c; want 0 and %d", old, renamed, MaxPerRepo)
	}

	// A full Backend read forgets a key the database no longer has.
	be := newFakeBackend()
	f := &Registry{}
	if err := f.UseBackend(context.Background(), be, now); err != nil {
		t.Fatal(err)
	}
	_, c, err := s.MakeWorkerFor([]Repo{a, b}, RoleReviewer, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Add(c, now); err != nil {
		t.Fatal(err)
	}
	be.drop(c.Nonce)
	if err := f.Refresh(context.Background(), now.Add(fullRefreshEvery+time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	left := f.listed["acme/b"]
	f.mu.Unlock()
	if len(left) != 0 {
		t.Fatalf("a forgotten key is still listed under acme/b: %v", left)
	}
}

// #3202: a launcher's approval keys last their start's whole window, so a
// reviewer launcher that reviews more than MaxLiveStarts pull requests in
// it still gets a key for each start; MaxRecentStarts still caps them.
func TestLauncherApprovalKeysPastLiveCap(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	r := &Registry{}
	now := time.Now()
	repo := Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	end := now.Add(StartLifetime)
	for i := 0; i < MaxRecentStarts; i++ {
		_, c, err := s.MakeLauncherStart(repo, "l-1", fmt.Sprintf("s-3000%04x", i), 1, "octo", 1, end, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Add(c, now); err != nil {
			t.Fatalf("approval key %d: %v", i, err)
		}
	}
	_, c, _ := s.MakeLauncherStart(repo, "l-1", "s-3000ffff", 1, "octo", 1, end, now)
	if err := r.Add(c, now); !errors.Is(err, ErrTooManyStarts) {
		t.Fatalf("approval key past MaxRecentStarts: %v", err)
	}
	if TooManyStarts(MaxLiveStarts, MaxLiveStarts, "worker-nonce") != true {
		t.Fatal("a worker key's start keys keep the live cap")
	}
}
