package launcher

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func mustPanic(t *testing.T, what string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: no panic", what)
		}
	}()
	f()
}

func TestRegistry(t *testing.T) {
	var r Registry
	if _, ok := r.KindFor("webhook"); ok {
		t.Fatal("empty registry knows webhook")
	}
	if got := r.Kinds(); len(got) != 0 {
		t.Fatalf("empty registry lists %v", got)
	}
	web, cc, other := &Fake{KindName: "webhook"}, &Fake{KindName: "claude-code"}, &Fake{KindName: "another"}
	r.Register(web)
	r.Register(cc)
	r.Register(other)
	if k, ok := r.KindFor("webhook"); !ok || k != web {
		t.Fatalf("KindFor(webhook) = %v, %v", k, ok)
	}
	if _, ok := r.KindFor("unknown"); ok {
		t.Fatal("KindFor(unknown) found a kind")
	}
	if got, want := r.Kinds(), []string{"another", "claude-code", "webhook"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Kinds() = %v, want %v", got, want)
	}

	mustPanic(t, "repeated name", func() { r.Register(&Fake{KindName: "webhook"}) })
	mustPanic(t, "empty name", func() { r.Register(emptyName{&Fake{}}) })
	mustPanic(t, "invalid name", func() { r.Register(&Fake{KindName: "Web Hook"}) })
	mustPanic(t, "nil kind", func() { r.Register(nil) })
	if got := r.Kinds(); len(got) != 3 {
		t.Fatalf("a refused Register changed the list: %v", got)
	}
}

// emptyName is a kind whose name is empty (a Fake answers "fake" then).
type emptyName struct{ *Fake }

func (emptyName) Name() string { return "" }

func TestRegistryConcurrentReads(t *testing.T) {
	var r Registry
	r.Register(&Fake{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, ok := r.KindFor("fake"); !ok {
					t.Error("fake not found")
					return
				}
				_ = r.Kinds()
			}
			if i == 0 {
				r.Register(&Fake{KindName: "late"})
			}
		}(i)
	}
	wg.Wait()
	if got := r.Kinds(); !reflect.DeepEqual(got, []string{"fake", "late"}) {
		t.Fatalf("Kinds() = %v", got)
	}
}

func TestPackageRegistry(t *testing.T) {
	saved := kinds
	kinds = new(Registry)
	t.Cleanup(func() { kinds = saved })
	f := &Fake{KindName: "test-package-registry"}
	Register(f)
	if k, ok := KindFor("test-package-registry"); !ok || k != f {
		t.Fatalf("KindFor = %v, %v", k, ok)
	}
	found := false
	for _, n := range Kinds() {
		found = found || n == "test-package-registry"
	}
	if !found {
		t.Fatalf("Kinds() = %v", Kinds())
	}
}

func TestCleanReason(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Mergepace started you: 2 free tasks in acme/app.", "Mergepace started you: 2 free tasks in acme/app."},
		{"line one\nline two\r\nline three", "line one line two line three"},
		{"tab\there\x00and\x1bnul\x7f", "tab here and nul"},
		{"  spaces   around  ", "spaces around"},
		{"para sep end\u0085x", "para sep end x"},
		{"bad \xff byte", "bad � byte"},
		{"", ""},
	} {
		if got := CleanReason(c.in); got != c.want {
			t.Errorf("CleanReason(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	long := strings.Repeat("a", 400)
	if got := CleanReason(long); got != long[:MaxReason] {
		t.Errorf("long text: %d bytes", len(got))
	}

	// 299 ASCII bytes then a 3-byte rune: it doesn't fit, so it goes whole.
	multi := strings.Repeat("a", 299) + "€€€"
	got := CleanReason(multi)
	if got != strings.Repeat("a", 299) || !utf8.ValidString(got) {
		t.Errorf("multi-byte cut: %q (%d bytes)", got, len(got))
	}
	// Only multi-byte runes: the cut lands on a rune boundary.
	got = CleanReason(strings.Repeat("é", 200)) // 2 bytes each
	if len(got) != MaxReason || !utf8.ValidString(got) {
		t.Errorf("é cut: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	got = CleanReason(strings.Repeat("€", 200)) // 3 bytes each
	if len(got) != MaxReason || !utf8.ValidString(got) {
		t.Errorf("€ cut: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	// A space left at the cut is trimmed.
	got = CleanReason(strings.Repeat("a", 299) + " €€")
	if got != strings.Repeat("a", 299) {
		t.Errorf("space at the cut: %q", got)
	}
	// Line breaks in long text still give one line.
	got = CleanReason(strings.Repeat("ab\n", 200))
	if len(got) > MaxReason || strings.ContainsAny(got, "\r\n") {
		t.Errorf("long multi-line: %q", got)
	}
}

func TestFakeRecordsTaskAndPR(t *testing.T) {
	f := &Fake{}
	if f.Name() != "fake" {
		t.Fatalf("Name() = %q", f.Name())
	}
	l := Launcher{ID: "l-1", Repo: "acme/app", Kind: "fake", Role: RoleBuilder, URL: "https://example.com/start"}
	req := Request{Repo: "acme/app", Role: RoleBuilder, Reason: "2 free tasks", StartID: "s-0123456789", Task: "#42", PR: 7}
	o, err := f.Start(context.Background(), l, "sekrit", req)
	if err != nil || o.Result != ResultSent {
		t.Fatalf("default outcome: %+v, %v", o, err)
	}
	review := Request{Repo: "acme/app", Role: RoleReviewer, Reason: "PR waiting", StartID: "s-abcdef0123", PR: 9}
	f.SetOutcome(Outcome{Result: ResultLimited, RetryAfter: 20 * time.Minute, Detail: "limit reached"}, nil)
	if o, err := f.Start(context.Background(), l, "sekrit", review); err != nil || o.Result != ResultLimited || o.RetryAfter != 20*time.Minute {
		t.Fatalf("set outcome: %+v, %v", o, err)
	}
	calls := f.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls recorded, want 2", len(calls))
	}
	if calls[0].Request != req || calls[0].Request.Task != "#42" || calls[0].Request.PR != 7 {
		t.Errorf("first call: %+v", calls[0].Request)
	}
	if calls[1].Request != review || calls[1].Request.Task != "" || calls[1].Request.PR != 9 {
		t.Errorf("second call: %+v", calls[1].Request)
	}
	if calls[0].Secret != "sekrit" || calls[0].Launcher.ID != "l-1" {
		t.Errorf("first call's launcher or secret: %v", calls[0].Launcher)
	}

	boom := errors.New("refused")
	f.SetOutcome(Outcome{Result: ResultFailed, Detail: "the launcher refused it"}, boom)
	if o, err := f.Start(context.Background(), l, "", req); !errors.Is(err, boom) || o.Result != ResultFailed {
		t.Fatalf("error outcome: %+v, %v", o, err)
	}
}

func TestFakeSettings(t *testing.T) {
	bad := errors.New("use https")
	f := &Fake{KindName: "other", URLErr: bad, Pasted: true, Limit: 30}
	if f.Name() != "other" || !errors.Is(f.CheckURL("http://x"), bad) || !f.PastedSecret() || f.HourlyLimit() != 30 {
		t.Fatalf("settings not answered: %q %v %v %d", f.Name(), f.CheckURL(""), f.PastedSecret(), f.HourlyLimit())
	}
}

func TestFakeHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &Fake{}
		f.Hold()

		// Timeout: the context ends while held.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		o, err := f.Start(ctx, Launcher{}, "", Request{StartID: "s-1"})
		if !errors.Is(err, context.DeadlineExceeded) || o.Result != ResultPending {
			t.Fatalf("held start that timed out: %+v, %v", o, err)
		}

		// Release: a waiting start answers.
		done := make(chan Outcome, 1)
		go func() {
			o, _ := f.Start(context.Background(), Launcher{}, "", Request{StartID: "s-2"})
			done <- o
		}()
		synctest.Wait() // the second start is now held
		if n := len(f.Calls()); n != 2 {
			t.Fatalf("%d starts arrived, want 2", n)
		}
		select {
		case o := <-done:
			t.Fatalf("answered while held: %+v", o)
		default:
		}
		f.Release()
		synctest.Wait()
		select {
		case o := <-done:
			if o.Result != ResultSent {
				t.Fatalf("after release: %+v", o)
			}
		default:
			t.Fatal("still held after Release")
		}

		// No longer held.
		if o, err := f.Start(context.Background(), Launcher{}, "", Request{StartID: "s-3"}); err != nil || o.Result != ResultSent {
			t.Fatalf("after release, new start: %+v, %v", o, err)
		}
		f.Release() // releasing twice is fine
	})
}

func TestValidTargetFile(t *testing.T) {
	for name, want := range map[string]bool{
		"mergepace.yml": true, "agents_ci-1.yaml": true, ".gitlab-ci.yml": true,
		"": false, ".": false, "..": false, "a/b.yml": false, "a b.yml": false, "a\nb": false, "é.yml": false,
		strings.Repeat("a", MaxTargetFile): true, strings.Repeat("a", MaxTargetFile+1): false,
	} {
		if got := ValidTargetFile(name); got != want {
			t.Errorf("ValidTargetFile(%q) = %v, want %v", name, got, want)
		}
	}
}

type oneProviderKind struct{ *Fake }

func (oneProviderKind) Provider() string { return "acme" }

// #1736: a kind says the one provider its agent runs only by implementing
// ProviderKind; any other kind runs none Mergepace can tell.
func TestProviderOf(t *testing.T) {
	t.Parallel()
	if p := ProviderOf(oneProviderKind{&Fake{}}); p != "acme" {
		t.Fatalf("ProviderOf = %q, want acme", p)
	}
	if p := ProviderOf(&Fake{}); p != "" {
		t.Fatalf("ProviderOf of a kind that names none = %q", p)
	}
	if p := ProviderOf(nil); p != "" {
		t.Fatalf("ProviderOf(nil) = %q", p)
	}
}
