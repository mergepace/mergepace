package lease

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestTakeOver(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	s, _ := Open("")
	var got []string
	var granted Lease
	s.OnEvent = func(kind string, l Lease) {
		got = append(got, kind+" "+l.Agent+" "+l.From)
		if kind == "granted" {
			granted = l
		}
	}
	old, _ := s.Grant("acme/app", "octo/builder-a", "#36", []string{"api/**"}, time.Hour, now)
	other, _ := s.Grant("acme/app", "octo/builder-c", "#40", []string{"web/**"}, time.Hour, now)
	got = nil

	// An ID on another task is left alone.
	at := now.Add(20 * time.Minute)
	l, err := s.TakeOver([]string{old.ID, other.ID}, "acme/app", "octo/builder-b", "#36", []string{"api/**"}, time.Hour, 15*time.Minute, at)
	if err != nil {
		t.Fatal(err)
	}
	if l.Agent != "octo/builder-b" || l.From != "octo/builder-a" || l.FromQuiet != 20*time.Minute || !l.Expires.Equal(at.Add(time.Hour)) {
		t.Fatalf("new lease = %+v", l)
	}
	if _, ok := s.Get(old.ID, now); ok {
		t.Fatal("the old claim should have ended")
	}
	if _, ok := s.Get(other.ID, now); !ok {
		t.Fatal("a claim on another task must stay")
	}
	want := []string{"taken_over octo/builder-a ", "granted octo/builder-b octo/builder-a"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %q, want %q", got, want)
	}
	if granted.FromQuiet != 20*time.Minute {
		t.Fatalf("granted event's FromQuiet = %v, want 20m", granted.FromQuiet)
	}
}

func TestOwnedBy(t *testing.T) {
	for _, c := range []struct {
		agent, owner string
		want         bool
	}{
		{"octo/b1", "octo", true},
		{"OCTO/b1", "octo", true},
		{"octo/b1", "Octo", true},
		{"octo/b1", "rival", false},
		{"octo/b1", "", false},
		{"b1", "", false},
		{"b1", "octo", false},
		{"\u212aate/b1", "kate", false},
	} {
		if got := OwnedBy(c.agent, c.owner); got != c.want {
			t.Errorf("OwnedBy(%q, %q) = %v, want %v", c.agent, c.owner, got, c.want)
		}
	}
}

func TestTakeOverSkipsAnotherOwnersClaim(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	s, _ := Open("")
	var got []string
	s.OnEvent = func(kind string, l Lease) { got = append(got, kind+" "+l.Agent) }
	theirs, _ := s.Grant("acme/app", "rival/builder-a", "#36", []string{"api/**"}, time.Hour, now)
	bare, _ := s.Grant("acme/app", "builder-a", "#36", []string{"api/**"}, time.Hour, now)
	kelvin, _ := s.Grant("acme/app", "\u212aate/builder-a", "#36", []string{"api/**"}, time.Hour, now)
	mine, _ := s.Grant("acme/app", "Kate/builder-a", "#36", []string{"api/**"}, time.Hour, now)
	got = nil

	at := now.Add(30 * time.Minute)
	l, err := s.TakeOver([]string{theirs.ID, bare.ID, kelvin.ID, mine.ID}, "acme/app", "kate/builder-b", "#36", []string{"api/**"}, time.Hour, 15*time.Minute, at)
	if err != nil {
		t.Fatal(err)
	}
	if l.From != "Kate/builder-a" {
		t.Fatalf("taken over from %q, want only the same owner's claim", l.From)
	}
	for _, id := range []string{theirs.ID, bare.ID, kelvin.ID} {
		if _, ok := s.Get(id, at); !ok {
			t.Fatalf("another owner's claim %s ended", id)
		}
	}
	want := []string{"taken_over Kate/builder-a", "granted kate/builder-b"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("events = %q, want %q", got, want)
	}
}

func TestTakeOverRefusedWhileWorking(t *testing.T) {
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	s, _ := Open("")
	var got []string
	s.OnEvent = func(kind string, l Lease) { got = append(got, kind+" "+l.Agent) }
	old, _ := s.Grant("acme/app", "octo/builder-a", "#36", []string{"api/**"}, time.Hour, now)
	if _, err := s.Renew(old.ID, time.Hour, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got = nil

	// 40 minutes after the grant but 10 after the renewal: still working.
	_, err := s.TakeOver([]string{old.ID}, "acme/app", "octo/builder-b", "#36", []string{"api/**"}, time.Hour, 15*time.Minute, now.Add(40*time.Minute))
	var busy *StillWorkingError
	if !errors.As(err, &busy) || busy.Agent != "octo/builder-a" || !busy.LastNews.Equal(now.Add(30*time.Minute)) {
		t.Fatalf("err = %v, want still working since the renewal", err)
	}
	if _, ok := s.Get(old.ID, now.Add(40*time.Minute)); !ok || len(got) != 0 {
		t.Fatalf("a refused takeover changed something: events %q", got)
	}
	if n := len(s.Active("acme/app", now.Add(40*time.Minute))); n != 1 {
		t.Fatalf("%d claims, want only the old one", n)
	}
}

func TestTakeOverFollowsTheAccount(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := now.Add(30 * time.Minute)

	// Whoever takes over the old login (account 2) can't take over the
	// renamed account's quiet claim, and nothing changes.
	s, _ := Open("")
	old, _ := s.GrantBy("acme/app", "octo/b1", AccountHolder(1), "#5", []string{"api/**"}, time.Hour, now)
	before := len(s.Active("acme/app", at))
	_, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octo/b2", AccountHolder(2), "#5", []string{"api/**"}, time.Hour, 15*time.Minute, at)
	var notOwner *NotOwnerError
	if !errors.As(err, &notOwner) || notOwner.Agent != "octo/b1" {
		t.Fatalf("another account's takeover: err = %v, want a *NotOwnerError naming octo/b1", err)
	}
	if _, ok := s.Get(old.ID, at); !ok {
		t.Fatal("the account's claim ended")
	}
	if n := len(s.Active("acme/app", at)); n != before {
		t.Fatalf("%d active claims, want %d: no claim granted beside the active one", n, before)
	}
	// A key's claim, or one made without a holder, under the same login.
	for _, h := range []string{"token:abc", "shared", ""} {
		if _, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octo/b2", h, "#5", nil, time.Hour, 15*time.Minute, at); !errors.As(err, &notOwner) {
			t.Fatalf("holder %q: err = %v, want a *NotOwnerError", h, err)
		}
	}

	// The same account, renamed (octocat), takes over its own claim.
	l, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octocat/b2", AccountHolder(1), "#5", []string{"api/**"}, time.Hour, 15*time.Minute, at)
	if err != nil {
		t.Fatal(err)
	}
	if l.From != "octo/b1" || l.Holder != AccountHolder(1) {
		t.Fatalf("takeover = From %q Holder %q, want from octo/b1 for account:1", l.From, l.Holder)
	}
	if _, ok := s.Get(old.ID, at); ok {
		t.Fatal("the old claim is still active after its account took it over")
	}

	// Without a known maker (no KeyMaker), a key's claim is taken over
	// only by that key: refused, not skipped.
	s2, _ := Open("")
	key, _ := s2.GrantBy("acme/app", "octo/b1", "token:abc", "#5", nil, time.Hour, now)
	if _, err := s2.TakeOverBy([]string{key.ID}, "acme/app", "octo/b3", "token:def", "#5", nil, time.Hour, 15*time.Minute, at); !errors.As(err, &notOwner) {
		t.Fatalf("a key whose maker is unknown: err = %v, want a *NotOwnerError", err)
	}
	if l, err := s2.TakeOverBy([]string{key.ID}, "acme/app", "octo/b3", "token:abc", "#5", nil, time.Hour, 15*time.Minute, at); err != nil || l.From != "octo/b1" {
		t.Fatalf("the same key: From %q err %v, want taken over", l.From, err)
	}

	// Claims without an account still compare owners: another owner's is
	// skipped, the same owner's taken over.
	s3, _ := Open("")
	plain, _ := s3.GrantBy("acme/app", "octo/b1", "shared", "#5", nil, time.Hour, now)
	if l, err := s3.TakeOverBy([]string{plain.ID}, "acme/app", "octocat/b2", "shared", "#5", nil, time.Hour, 15*time.Minute, at); err != nil || l.From != "" {
		t.Fatalf("another owner's claim: From %q err %v, want skipped", l.From, err)
	}
	if l, err := s3.TakeOverBy([]string{plain.ID}, "acme/app", "octo/b3", AccountHolder(1), "#5", nil, time.Hour, 15*time.Minute, at); err != nil || l.From != "octo/b1" {
		t.Fatalf("same owner, no account: From %q err %v, want taken over", l.From, err)
	}
}

// A claim made through a key follows its maker's account (#390): account 1
// made key A as octo, renamed itself octocat, and account 2 took the
// login octo.
func TestKeyClaimsFollowTheMaker(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := now.Add(30 * time.Minute)
	makers := map[string]int64{"A": 1, "B": 1, "C": 2, "old": 0}
	open := func() (*Store, Lease) {
		s, _ := Open("")
		s.KeyMaker = func(nonce string) (int64, bool) {
			id, ok := makers[nonce]
			return id, ok
		}
		l, _ := s.GrantBy("acme/app", "octo/b1", "token:A", "#5", []string{"api/**"}, time.Hour, now)
		return s, l
	}
	// Account 2, with its key or through the connector, is refused.
	for _, h := range []string{"token:C", AccountHolder(2), "", "shared", "token:gone"} {
		s, old := open()
		_, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octo/b2", h, "#5", nil, time.Hour, 15*time.Minute, at)
		var notOwner *NotOwnerError
		if !errors.As(err, &notOwner) {
			t.Fatalf("holder %q: err = %v, want a *NotOwnerError", h, err)
		}
		if _, ok := s.Get(old.ID, at); !ok || len(s.Active("acme/app", at)) != 1 {
			t.Fatalf("holder %q: the claim changed", h)
		}
	}
	// Account 1, renamed, takes it over with another key of its own or
	// through the connector.
	for _, h := range []string{"token:B", AccountHolder(1)} {
		s, old := open()
		l, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octocat/b2", h, "#5", nil, time.Hour, 15*time.Minute, at)
		if err != nil || l.From != "octo/b1" {
			t.Fatalf("holder %q: From %q err %v, want taken over", h, l.From, err)
		}
	}
}

// A key made through another server copy isn't in memory yet: KeyPrefetch
// reads it before the take-over's transaction, so the maker's other key
// takes the claim over on the first try. Without it the key is unknown and
// the take-over is refused (fail closed).
func TestTakeOverPrefetchesKeys(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	at := now.Add(30 * time.Minute)
	open := func(prefetch bool) (*Store, Lease, *[][]string) {
		s, _ := Open("")
		held := map[string]int64{"B": 1} // A was made on another copy
		var asked [][]string
		s.KeyMaker = func(nonce string) (int64, bool) {
			id, ok := held[nonce]
			return id, ok
		}
		if prefetch {
			s.KeyPrefetch = func(ctx context.Context, nonces []string) {
				asked = append(asked, nonces)
				for _, n := range nonces {
					if n == "A" {
						held["A"] = 1
					}
				}
			}
		}
		s.GrantBy("acme/app", "octo/x", "token:X", "#6", nil, time.Hour, now) //nolint:errcheck // another claim, not taken over
		l, _ := s.GrantBy("acme/app", "octo/b1", "token:A", "#5", nil, time.Hour, now)
		return s, l, &asked
	}
	s, old, _ := open(false)
	var notOwner *NotOwnerError
	if _, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octocat/b2", "token:B", "#5", nil, time.Hour, 15*time.Minute, at); !errors.As(err, &notOwner) {
		t.Fatalf("without KeyPrefetch: err = %v, want a *NotOwnerError", err)
	}
	s, old, asked := open(true)
	l, err := s.TakeOverBy([]string{old.ID}, "acme/app", "octocat/b2", "token:B", "#5", nil, time.Hour, 15*time.Minute, at)
	if err != nil || l.From != "octo/b1" {
		t.Fatalf("with KeyPrefetch: From %q err %v, want taken over", l.From, err)
	}
	if len(*asked) != 1 || strings.Join((*asked)[0], ",") != "B,A" {
		t.Fatalf("prefetched %v, want the caller's key and the claim's (not other claims')", *asked)
	}
	// Nothing to take over and no key: no read.
	s, _, asked = open(true)
	if _, err := s.TakeOverBy(nil, "acme/app", "octo/b2", AccountHolder(1), "#7", nil, time.Hour, 15*time.Minute, at); err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 0 {
		t.Fatalf("prefetched %v, want nothing", *asked)
	}
}

func TestTakeableBy(t *testing.T) {
	s, _ := Open("")
	s.KeyMaker = func(nonce string) (int64, bool) {
		id, ok := map[string]int64{"abc": 1, "def": 1, "ghi": 2, "old": 0, "old2": 0}[nonce]
		return id, ok
	}
	held := Lease{Agent: "octo/b1", Holder: AccountHolder(1)}
	key := Lease{Agent: "octo/b1", Holder: "token:abc"}
	for _, c := range []struct {
		name          string
		l             Lease
		agent, holder string
		want          bool
	}{
		{"the account", held, "octo/b2", AccountHolder(1), true},
		{"the account, renamed", held, "octocat/b2", AccountHolder(1), true},
		{"the account's own key", held, "octocat/b2", "token:def", true},
		{"another account under the old login", held, "octo/b2", AccountHolder(2), false},
		{"another account's key under the old login", held, "octo/b2", "token:ghi", false},
		{"an old key under the same login", held, "octo/b2", "token:old", false},
		{"no holder", held, "octo/b2", "", false},
		{"a key's claim, the maker's other key, renamed", key, "octocat/b2", "token:def", true},
		{"a key's claim, the maker on the connector", key, "octocat/b2", AccountHolder(1), true},
		{"a key's claim, another account under the old login", key, "octo/b2", "token:ghi", false},
		{"a key's claim, the shared token", key, "octo/b2", "shared", false},
		{"a gone key's claim, another key", Lease{Agent: "octo/b1", Holder: "token:gone"}, "octo/b2", "token:abc", false},
		{"a gone key's claim, the same key", Lease{Agent: "octo/b1", Holder: "token:gone"}, "octo/b2", "token:gone", true},
		{"an old key's claim, same owner", Lease{Agent: "octo/b1", Holder: "token:old"}, "OCTO/b2", "token:old2", true},
		{"an old key's claim, another owner", Lease{Agent: "octo/b1", Holder: "token:old"}, "kate/b2", "token:old", false},
		{"old claim, same owner", Lease{Agent: "octo/b1"}, "octo/b2", AccountHolder(2), true},
		{"old claim, another owner", Lease{Agent: "octo/b1"}, "kate/b2", "", false},
	} {
		if got := s.TakeableBy(c.l, c.agent, c.holder); got != c.want {
			t.Errorf("%s: TakeableBy = %v, want %v", c.name, got, c.want)
		}
	}
	// Without KeyMaker no key's maker is known: only the same key.
	var bare Store
	if bare.TakeableBy(key, "octo/b2", "token:def") || !bare.TakeableBy(key, "octo/b2", "token:abc") {
		t.Error("without KeyMaker, want a key's claim taken over by that key only")
	}
}

// A later run takes over an earlier run's quiet claim across start IDs when
// the same known holder made both, names without an owner included.
func TestTakeOverAcrossStartIDsSameHolder(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	s, _ := Open("")
	old, _ := s.GrantBy("acme/app", "builder-a-s-1111", "shared", "#7", []string{"x/**"}, 2*time.Hour, now)
	if !s.TakeableBy(old, "builder-a-s-2222", "shared") {
		t.Fatal("the same holder's later run can't take the claim over")
	}
	for _, c := range []struct{ agent, holder string }{
		{"builder-b-s-2222", "shared"},  // another agent
		{"builder-a-s-2222", "token:x"}, // another holder
		{"builder-a-s-2222", ""},        // no holder
	} {
		if s.TakeableBy(old, c.agent, c.holder) {
			t.Fatalf("%+v may take the claim over", c)
		}
	}
	// The quiet rule still holds.
	var busy *StillWorkingError
	if _, err := s.TakeOverBy([]string{old.ID}, "acme/app", "builder-a-s-2222", "shared", "#7", nil, 2*time.Hour, 75*time.Minute, now.Add(time.Hour)); !errors.As(err, &busy) {
		t.Fatalf("err = %v, want still working", err)
	}
	l, err := s.TakeOverBy([]string{old.ID}, "acme/app", "builder-a-s-2222", "shared", "#7", nil, 2*time.Hour, 75*time.Minute, now.Add(80*time.Minute))
	if err != nil || l.From != "builder-a-s-1111" {
		t.Fatalf("takeover = %+v, %v", l, err)
	}
	// FindHeld still goes by full name.
	if _, ok := s.FindHeld("acme/app", "builder-a-s-1111", "#7", "shared", now.Add(80*time.Minute)); ok {
		t.Fatal("the old run's name still finds the claim")
	}
}

// RenewBy gives a claim with no holder the caller's holder, never changes a
// holder already set, and treats another holder's claim as missing (#419).
func TestRenewByTakesTheHolderOnce(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "leases.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := s.Grant("acme/app", "octo/b1", "#1", []string{"a/**"}, time.Hour, now)
	if l, err := s.RenewBy(old.ID, "", time.Hour, now.Add(time.Minute)); err != nil || l.Holder != "" {
		t.Fatalf("renew without a holder: %+v %v, want no holder", l, err)
	}
	l, err := s.RenewBy(old.ID, "token:a", time.Hour, now.Add(2*time.Minute))
	if err != nil || l.Holder != "token:a" || !l.Expires.Equal(now.Add(62*time.Minute)) {
		t.Fatalf("renew as token:a: %+v %v", l, err)
	}
	if _, err := s.RenewBy(old.ID, "token:b", time.Hour, now.Add(3*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renew as token:b: %v, want ErrNotFound", err)
	}
	if l, err := s.RenewBy(old.ID, "", time.Hour, now.Add(4*time.Minute)); err != nil || l.Holder != "token:a" {
		t.Fatalf("renew without a holder after: %+v %v, want holder kept", l, err)
	}
	if l, err := s.Renew(old.ID, time.Hour, now.Add(5*time.Minute)); err != nil || l.Holder != "token:a" {
		t.Fatalf("Renew: %+v %v, want holder kept", l, err)
	}
	// The holder is saved: it survives a restart.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if l, ok := s2.Get(old.ID, now.Add(6*time.Minute)); !ok || l.Holder != "token:a" {
		t.Fatalf("after a restart: %+v (ok %v), want holder token:a", l, ok)
	}
}

func TestSameAgent(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"octo/builder-a-s-1111", "octo/builder-a-s-1111", true},
		{"Octo/Builder-A-s-1111", "octo/builder-a-s-1111", true},
		{" octo/builder-a-s-1111 ", "octo/builder-a-s-1111", true},
		{"octo/builder-a-s-1111", "octo/builder-a-s-2222", false},
		{"octo/builder-a", "octo/builder-a-s-1111", false},
		{"octo/builder-a", "other/builder-a", false},
	} {
		if got := SameAgent(c.a, c.b); got != c.want {
			t.Errorf("SameAgent(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// The take-over comparisons differ from SameAgent on purpose: the same
// holder's later run ignores the start ID (agentname.Same), and the old
// no-holder fallback compares only the owner. Each ignores name case.
func TestTakeOverNameVariants(t *testing.T) {
	s, _ := Open("")
	l := Lease{Agent: "Octo/Builder-A-s-1111", Holder: "shared"}
	for _, c := range []struct {
		name          string
		agent, holder string
		want          bool
	}{
		{"other case, same holder", "octo/builder-a-s-1111", "shared", true},
		{"other start ID, same holder", "octo/builder-a-s-2222", "shared", true},
	} {
		if got := s.TakeableBy(l, c.agent, c.holder); got != c.want {
			t.Errorf("%s: TakeableBy = %v, want %v", c.name, got, c.want)
		}
	}
	if !SameOwner("Octo/b1", "octo/b2") || SameOwner("octo/b1", "kate/b1") || SameOwner("b1", "b1") {
		t.Error("SameOwner: want case-insensitive owner match, none without an owner")
	}
}

// A claim taken over from another agent counts from the take-over (#2232).
func TestTakeOverCountsFromTheTakeOver(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	t0 := time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)
	old, _ := s.Grant("acme/app", "octo/builder-s-1111aaaa", "#36", []string{"api/**"}, time.Hour, t0)
	at := t0.Add(30 * time.Minute)
	l, err := s.TakeOver([]string{old.ID}, "acme/app", "octo/builder-s-2222bbbb", "#36", []string{"api/**"}, time.Hour, 15*time.Minute, at)
	if err != nil {
		t.Fatal(err)
	}
	if !l.Granted.Equal(at) || !l.Renewed.IsZero() {
		t.Fatalf("taken over: granted %v renewed %v, want granted %v", l.Granted, l.Renewed, at)
	}
}

func TestReservedGrantAndTakeOver(t *testing.T) {
	t.Parallel()
	s, _ := Open("")
	if err := s.UseBackend(txBackend{&memory{leases: map[string]Lease{}}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	var events []string
	s.OnEvent = func(kind string, l Lease) { events = append(events, kind+" "+l.Task) }
	refuse := errors.New("doesn't fit")
	var got Lease
	var from []Lease
	within := func(_ context.Context, tx any, granted Lease, olds []Lease) error {
		if tx != "tx" {
			t.Errorf("Within ran with %v, not the change's transaction", tx)
		}
		got, from = granted, olds
		if granted.Task == "#2" {
			return refuse
		}
		return nil
	}
	l, err := s.GrantReserved("acme/app", "octo/a", By{}, "#1", []string{"a.go"}, time.Hour, now, nil, within)
	if err != nil || got.ID != l.ID || len(from) != 0 {
		t.Fatalf("grant: %v; Within saw %+v from %v; want the granted claim", err, got, from)
	}
	// A reservation that fails refuses the claim: nothing is saved and no
	// event is sent.
	if _, err := s.GrantReserved("acme/app", "octo/a", By{}, "#2", []string{"b.go"}, time.Hour, now, nil, within); !errors.Is(err, refuse) {
		t.Fatalf("refused grant: %v", err)
	}
	if n := len(s.Active("acme/app", now)); n != 1 {
		t.Errorf("%d claims after a refused grant, want 1", n)
	}
	// A take-over hands Within the claims it takes over.
	nl, err := s.TakeOverReserved([]string{l.ID}, "acme/app", "octo/b", By{}, "#1", []string{"a.go"}, 3*time.Hour, 0, now.Add(time.Minute), nil, within)
	if err != nil || got.ID != nl.ID || len(from) != 1 || from[0].ID != l.ID {
		t.Fatalf("take-over: %v; Within saw %+v from %v; want the old claim", err, got, from)
	}
	if want := []string{"granted #1", "taken_over #1", "granted #1"}; !reflect.DeepEqual(events, want) {
		t.Errorf("events %v, want %v", events, want)
	}
}
