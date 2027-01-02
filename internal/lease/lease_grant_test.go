package lease

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// An agent claiming again a task it gave back a moment ago keeps its first
// grant time, renewed now; another agent, another holder, or a claim after
// the mark ran out starts afresh (#2232).
func TestGrantAgainKeepsFirstGrant(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	t0 := time.Date(2026, 11, 15, 0, 55, 0, 0, time.UTC)
	clock := t0
	s.Now = func() time.Time { return clock }
	grant := func(agent, holder string) Lease {
		t.Helper()
		l, err := s.GrantBy("acme/app", agent, holder, "#2207", []string{"a.go"}, time.Hour, clock)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	release := func(l Lease) {
		t.Helper()
		if err := s.Release(l.ID); err != nil {
			t.Fatal(err)
		}
	}
	first := grant("octo/builder-s-b0b3491a94", "token:A")
	clock = t0.Add(4 * time.Minute)
	release(first)
	clock = clock.Add(24 * time.Second)
	again := grant("Octo/Builder-s-b0b3491a94", "token:A") // any case of its name
	if !again.Granted.Equal(t0) || !again.Renewed.Equal(clock) || !again.Expires.Equal(clock.Add(time.Hour)) {
		t.Fatalf("claimed again: granted %v renewed %v expires %v; want granted %v, renewed and an hour from %v", again.Granted, again.Renewed, again.Expires, t0, clock)
	}
	// Given back and claimed again once more: still the first grant.
	release(again)
	if l := grant("octo/builder-s-b0b3491a94", "token:A"); !l.Granted.Equal(t0) {
		t.Fatalf("claimed a third time: granted %v, want %v", l.Granted, t0)
	} else {
		release(l)
	}
	for name, l := range map[string]Lease{
		"another start":  grant("octo/builder-s-0123abcd", "token:A"),
		"another holder": grant("octo/builder-s-b0b3491a94", "token:B"),
	} {
		if !l.Granted.Equal(clock) || !l.Renewed.IsZero() {
			t.Errorf("%s: granted %v renewed %v, want a fresh grant at %v", name, l.Granted, l.Renewed, clock)
		}
		release(l)
	}
	// The marks ran out: a fresh grant.
	clock = clock.Add(ReleasedFor)
	if l := grant("octo/builder-s-b0b3491a94", "token:A"); !l.Granted.Equal(clock) {
		t.Fatalf("after the mark ran out: granted %v, want %v", l.Granted, clock)
	}
}

// AddPaths adds only new paths to the caller's own active claim, saves them
// (they survive a restart), runs check with the other claims inside the
// change, and treats another holder's claim, or an ended one, as missing.
func TestAddPaths(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "leases.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := s.GrantBy("acme/app", "octo/b1", "account:1", "#1", []string{"a.go"}, time.Hour, now)
	other, _ := s.GrantBy("acme/app", "octo/b2", "account:2", "#2", []string{"b.go"}, time.Hour, now)
	var seen []string
	l, added, err := s.AddPaths(mine.ID, "account:1", []string{"a.go", "a_test.go", "c/**", "a_test.go"}, now.Add(time.Minute),
		func(l Lease, others []Lease) error {
			for _, o := range others {
				seen = append(seen, o.ID)
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a_test.go", "c/**"}; !reflect.DeepEqual(added, want) {
		t.Errorf("added %v, want %v", added, want)
	}
	if want := []string{"a.go", "a_test.go", "c/**"}; !reflect.DeepEqual(l.Paths, want) {
		t.Errorf("paths %v, want %v", l.Paths, want)
	}
	if !l.Expires.Equal(mine.Expires) {
		t.Errorf("expires %v, want unchanged %v", l.Expires, mine.Expires)
	}
	if !reflect.DeepEqual(seen, []string{other.ID}) {
		t.Errorf("check saw %v, want only the other claim %s", seen, other.ID)
	}
	// A refusal from check changes nothing.
	refused := errors.New("clash")
	if _, _, err := s.AddPaths(mine.ID, "account:1", []string{"d.go"}, now, func(Lease, []Lease) error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("refused add: %v, want check's error", err)
	}
	// Another holder's claim, and an ended one, look missing.
	if _, _, err := s.AddPaths(mine.ID, "account:2", []string{"e.go"}, now, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another holder: %v, want ErrNotFound", err)
	}
	if _, _, err := s.AddPaths(mine.ID, "account:1", []string{"e.go"}, now.Add(2*time.Hour), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ended claim: %v, want ErrNotFound", err)
	}
	if _, _, err := s.AddPaths("nope", "account:1", []string{"e.go"}, now, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown ID: %v, want ErrNotFound", err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := s2.Get(mine.ID, now.Add(3*time.Minute))
	if want := []string{"a.go", "a_test.go", "c/**"}; !ok || !reflect.DeepEqual(got.Paths, want) {
		t.Fatalf("after a restart: %+v (ok %v), want paths %v", got, ok, want)
	}
}

// txBackend is the memory backend with transactions: a change's Within runs
// before its claims are written, and an error from it writes nothing, as in
// the database.
type txBackend struct{ *memory }

func (b txBackend) Change(ctx context.Context, repo string, fn func(list []Lease) (Changes, error)) error {
	return b.memory.Change(ctx, repo, func(list []Lease) (Changes, error) {
		ch, err := fn(list)
		if err != nil || ch.Within == nil {
			return ch, err
		}
		if err := ch.Within(ctx, "tx"); err != nil {
			return Changes{}, err
		}
		ch.Within = nil
		return ch, nil
	})
}

func TestReservedGrantNeedsTransaction(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	var events []string
	s.OnEvent = func(kind string, l Lease) { events = append(events, kind+" "+l.Task) }
	ran := false
	within := func(context.Context, any, Lease, []Lease) error { ran = true; return nil }
	// Claims kept in memory can't reserve: nothing is granted.
	if _, err := s.GrantReserved("acme/app", "octo/a", By{}, "#1", []string{"a.go"}, time.Hour, now, nil, within); !errors.Is(err, ErrNoTransaction) {
		t.Fatalf("grant with a reservation in memory: %v; want ErrNoTransaction", err)
	}
	if ran || len(s.Active("acme/app", now)) != 0 || len(events) != 0 {
		t.Errorf("a refused grant changed something: ran %v, %d claims, events %v", ran, len(s.Active("acme/app", now)), events)
	}
	// Without one it is granted as before.
	if _, err := s.GrantReserved("acme/app", "octo/a", By{}, "#1", []string{"a.go"}, time.Hour, now, nil, nil); err != nil {
		t.Fatal(err)
	}
}
