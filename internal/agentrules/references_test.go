package agentrules

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
)

var handbook = Reference{Source: "web", Address: "https://docs.example.com/handbook", Title: "Handbook"}

// A level's references: at most ten, a known source, an address the source
// accepts, a one-line title, no document twice; each refusal says what to
// do in plain words.
func TestCheckReferences(t *testing.T) {
	t.Parallel()
	ok := []Reference{handbook, {Source: " Git ", Address: "acme/handbook:docs/rules.md", Title: "Rules"}}
	if err := CheckReferences("acme/app", ok); err != nil {
		t.Fatalf("good references refused: %v", err)
	}
	if err := CheckReferences("acme/app", nil); err != nil {
		t.Fatalf("no references refused: %v", err)
	}
	var eleven []Reference
	for i := range MaxReferences + 1 {
		eleven = append(eleven, Reference{Source: "web", Address: fmt.Sprintf("https://docs.example.com/%d", i), Title: fmt.Sprint("Doc ", i)})
	}
	if err := CheckReferences("acme/app", eleven[:MaxReferences]); err != nil {
		t.Fatalf("ten references refused: %v", err)
	}
	for _, c := range []struct {
		name string
		refs []Reference
		want string
	}{
		{"eleven", eleven, "References at acme/app are 11; the most is 10. Remove one first."},
		{"unknown source", []Reference{{Source: "wiki", Address: "x", Title: "Wiki"}}, `names "wiki", which isn't a place Mergepace reads documents from. Pick one of`},
		{"no source", []Reference{{Address: "x", Title: "Wiki"}}, "doesn't say where the document is"},
		{"no title", []Reference{{Source: "web", Address: "https://docs.example.com"}}, "has no title"},
		{"two-line title", []Reference{{Source: "web", Address: "https://docs.example.com", Title: "a\nb"}}, "on one line"},
		{"long title", []Reference{{Source: "web", Address: "https://docs.example.com", Title: strings.Repeat("a", MaxTitleChars+1)}}, "Shorten it"},
		{"no address", []Reference{{Source: "web", Title: "Doc"}}, "has no address"},
		{"bad address", []Reference{{Source: "git", Address: "nope", Title: "Doc"}}, "isn't a repository address"},
		{"twice", []Reference{handbook, {Source: "WEB", Address: handbook.Address + " ", Title: "Again"}}, "Agents already get Again: it is listed at"},
	} {
		err := CheckReferences("acme/app", c.refs)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", c.name, err, c.want)
		}
	}
}

func TestReferencesChanged(t *testing.T) {
	t.Parallel()
	other := Reference{Source: "web", Address: "https://docs.example.com/other", Title: "Other"}
	if ReferencesChanged([]Reference{handbook}, []Reference{{Source: " WEB", Address: handbook.Address, Title: "Handbook "}}) {
		t.Error("the same reference, spaced differently, counts as changed")
	}
	if !ReferencesChanged([]Reference{handbook, other}, []Reference{other, handbook}) {
		t.Error("a new order doesn't count as changed")
	}
	if !ReferencesChanged(nil, []Reference{handbook}) {
		t.Error("an added reference doesn't count as changed")
	}
}

// The first read pins; a newer version is held and the old pin kept;
// the same version again drops what was held; an error keeps the pin;
// moves pins a newer version at once.
func TestPinnedApply(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	next := now.Add(24 * time.Hour)
	room := int64(MaxReferenceBytes)
	p := Pinned{State: StateNew}

	p = p.Apply(handbook, Read{Version: "v1", Text: "one"}, false, room, "acme", now, next)
	if p.Pin != "v1" || p.PinnedText != "one" || p.State != StatePinned || p.HeldPin != "" || !p.LastRead.Equal(now) || !p.NextRead.Equal(next) {
		t.Fatalf("first read: %+v; want v1 pinned", p)
	}
	p = p.Apply(handbook, Read{Version: "v2", Text: "two"}, false, room, "acme", now, next)
	if p.Pin != "v1" || p.PinnedText != "one" || p.HeldPin != "v2" || p.HeldText != "two" || p.State != StateHeld {
		t.Fatalf("a new version: %+v; want v2 held and v1 kept", p)
	}
	p = p.Apply(handbook, Read{Err: errors.New("the page answered 503. Try again later.")}, false, room, "acme", now, next)
	if p.Pin != "v1" || p.HeldPin != "v2" || p.State != StateUnreadable || p.Problem != "can't read web:"+handbook.Address+": the page answered 503. Try again later." {
		t.Fatalf("unreadable: %+v; want the pin and the held version kept, and why", p)
	}
	p = p.Apply(handbook, Read{Version: "v1", Text: "one"}, false, room, "acme", now, next)
	if p.Pin != "v1" || p.HeldPin != "" || p.HeldText != "" || p.State != StatePinned || p.Problem != "" {
		t.Fatalf("back to the pinned version: %+v; want nothing held", p)
	}
	p = p.Apply(handbook, Read{Version: "v3", Text: "three"}, true, room, "acme", now, next)
	if p.Pin != "v3" || p.PinnedText != "three" || p.HeldPin != "" || p.State != StatePinned {
		t.Fatalf("a version the source's reviews decided: %+v; want v3 pinned", p)
	}

	// Unreadable on the first read: nothing pinned, nothing served.
	q := Pinned{State: StateNew}.Apply(handbook, Read{Err: errors.New("no such page")}, false, room, "acme", now, next)
	if q.Pin != "" || q.State != StateUnreadable || PinOf(handbook, q.Pin) != "" {
		t.Fatalf("unreadable first read: %+v; want nothing pinned", q)
	}
}

// A read that may not be sent stops the reference: nothing new is kept,
// what was held is dropped (nothing under Show changes), the pin isn't
// served and the problem says why in the design's words; a later read
// that passes serves the pin again, and a newer version is held, not
// pinned, so a stop never skips Accept.
func TestPinnedApplyStop(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	room := int64(MaxReferenceBytes)
	guide := Reference{Source: "git", Address: "acme/handbook:docs", Title: "Guides"}
	p := Pinned{Pin: "c1", PinnedText: "one", HeldPin: "c2", HeldText: "two", State: StateHeld}
	if p.Served() != "c1" {
		t.Fatalf("held: served %q, want the pin", p.Served())
	}
	p = p.Apply(guide, Read{Version: "c3", Text: "three", Err: errors.New("it moved to another organization. Copy it."), Stop: true}, false, room, "acme", now, time.Time{})
	if p.State != StateStopped || p.Served() != "" || p.HeldPin != "" || p.HeldText != "" || p.Pin != "c1" ||
		p.Problem != "Can't send git:acme/handbook:docs: it moved to another organization. Copy it." {
		t.Fatalf("stopped: %+v; want nothing served or held, and why", p)
	}
	if PinOf(guide, p.Served()) != "" {
		t.Fatal("a stopped reference's pin still counts in rules_version")
	}
	// Stopped again with no reason given: still stopped, says so.
	if q := p.Apply(guide, Read{Stop: true}, false, room, "acme", now, time.Time{}); q.State != StateStopped || q.Served() != "" || !strings.HasPrefix(q.Problem, "Can't send git:") {
		t.Fatalf("stopped with no reason: %+v", q)
	}
	// A read that passes again serves the pin, and holds the new version.
	back := p.Apply(guide, Read{Version: "c4", Text: "four"}, false, room, "acme", now, time.Time{})
	if back.Served() != "c1" || back.HeldPin != "c4" || back.State != StateHeld || back.Problem != "" {
		t.Fatalf("passes again: %+v; want the pin served and the new version held", back)
	}
}

// Text that would pass the cap isn't kept: the pin stays, the problem says
// where the cap was reached, and nothing is dropped.
func TestPinnedApplyCap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	p := Pinned{State: StateNew}.Apply(handbook, Read{Version: "v1", Text: "12345"}, false, 4, "acme", now, now)
	if p.Pin != "" || p.State != StateFull || p.Problem != "References at acme already hold 10 MB. Remove one first." {
		t.Fatalf("first read past the cap: %+v", p)
	}
	p = Pinned{State: StateNew}.Apply(handbook, Read{Version: "v1", Text: "1234"}, false, 8, "acme", now, now)
	if p.Pin != "v1" || p.Size() != 4 {
		t.Fatalf("first read within the cap: %+v", p)
	}
	// Held text counts with the pinned text.
	p = p.Apply(handbook, Read{Version: "v2", Text: "12345"}, false, 8, "this server", now, now)
	if p.Pin != "v1" || p.PinnedText != "1234" || p.HeldPin != "" || p.State != StateFull || !strings.Contains(p.Problem, "this server") {
		t.Fatalf("held version past the cap: %+v; want v1 kept and nothing held", p)
	}
	p = p.Apply(handbook, Read{Version: "v2", Text: "1234"}, false, 8, "acme", now, now)
	if p.HeldPin != "v2" || p.Size() != 8 || p.State != StateHeld || p.Problem != "" {
		t.Fatalf("held version within the cap: %+v", p)
	}
}

// rules_version changes when a pin moves, not when a held version arrives.
func TestVersionFollowsPins(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	rules := Stack(Server(Starter()))
	version := func(p Pinned) string { return Version(rules, []string{PinOf(handbook, p.Pin)}) }
	p := Pinned{State: StateNew}.Apply(handbook, Read{Version: "v1", Text: "one"}, false, MaxReferenceBytes, "acme", now, now)
	v1 := version(p)
	if v1 == Version(rules, nil) {
		t.Fatal("a pin doesn't change rules_version")
	}
	held := p.Apply(handbook, Read{Version: "v2", Text: "two"}, false, MaxReferenceBytes, "acme", now, now)
	if version(held) != v1 {
		t.Error("a held version changed rules_version")
	}
	moved := held.Apply(handbook, Read{Version: "v2", Text: "two"}, true, MaxReferenceBytes, "acme", now, now)
	if version(moved) == v1 {
		t.Error("a moved pin didn't change rules_version")
	}
}

// Next reads are spread over the day by reference ID, at least an hour
// away; a source that tells Mergepace of changes isn't read on a timer once
// pinned.
func TestNextRead(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	seen := map[time.Duration]bool{}
	for id := int64(1); id <= 50; id++ {
		next := NextRead(id, sources.ChangesDaily, true, now)
		if d := next.Sub(now); d < time.Hour || d > 25*time.Hour {
			t.Fatalf("reference %d next read in %v; want between an hour and a day", id, d)
		}
		if again := NextRead(id, sources.ChangesDaily, true, now.Add(time.Minute)); again.Sub(next) != 0 && again.Sub(next) != 24*time.Hour {
			t.Errorf("reference %d: its time of day moved (%v, then %v)", id, next, again)
		}
		seen[next.Sub(next.Truncate(24*time.Hour))/time.Hour] = true
	}
	if len(seen) < 12 {
		t.Errorf("50 references read in only %d hours of the day; want them spread", len(seen))
	}
	if !NextRead(7, sources.ChangesEvent, true, now).IsZero() {
		t.Error("a pinned reference from a source with change events is read on a timer")
	}
	if NextRead(7, sources.ChangesEvent, false, now).IsZero() {
		t.Error("an unpinned reference from a source with change events is never read again")
	}
}

// The must-read fields: cleaned as saves keep them, known values only, a
// document may have roles, and a change to any of them is a change.
func TestCheckMustReadFields(t *testing.T) {
	t.Parallel()
	doc := handbook
	doc.MustRead, doc.Version, doc.Roles, doc.Files = true, " Stay ", []string{"Builder", "builder"}, []string{" internal/store/** ", "", "internal/store/**"}
	clean := CleanReferences([]Reference{doc})[0]
	if !clean.Stays() || len(clean.Roles) != 1 || clean.Roles[0] != "builder" || len(clean.Files) != 1 || clean.Files[0] != "internal/store/**" {
		t.Fatalf("cleaned: %+v", clean)
	}
	if follow := CleanReferences([]Reference{{Version: "FOLLOW"}})[0]; follow.Version != "" || follow.Stays() {
		t.Fatalf("follow is kept as %q; want the default, empty", follow.Version)
	}
	if err := CheckReferences("acme/app", []Reference{doc}); err != nil {
		t.Fatalf("a must-read document with roles and files refused: %v", err)
	}
	var many []string
	for i := range MaxReferenceFiles + 1 {
		many = append(many, fmt.Sprintf("dir%d/**", i))
	}
	for _, c := range []struct {
		name string
		edit func(*Reference)
		want string
	}{
		{"version", func(r *Reference) { r.Version = "latest" }, `says version "latest"; use follow to follow the source or stay`},
		{"role", func(r *Reference) { r.Roles = []string{"tester"} }, `names the role "tester"`},
		{"files", func(r *Reference) { r.Files = many }, "lists 21 file patterns; the most is 20"},
		{"two-line file", func(r *Reference) { r.Files = []string{"a\nb"} }, "a file pattern Mergepace can't use"},
	} {
		r := doc
		c.edit(&r)
		if err := CheckReferences("acme/app", []Reference{r}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v; want %q", c.name, err, c.want)
		}
	}
	for _, edit := range []func(*Reference){
		func(r *Reference) { r.MustRead = false },
		func(r *Reference) { r.Version = "" },
		func(r *Reference) { r.Files = nil },
	} {
		r := doc
		edit(&r)
		if !ReferencesChanged([]Reference{doc}, []Reference{r}) {
			t.Errorf("%+v counts as unchanged from %+v", r, doc)
		}
	}
}

// The settings file takes the three fields as the API does.
func TestMustReadFromTheSettingsFile(t *testing.T) {
	t.Parallel()
	var got struct {
		Refs []Reference `yaml:"agent_references"`
	}
	in := "agent_references:\n  - source: web\n    address: https://docs.example.com/db\n    title: Database guide\n    must_read: true\n    version: stay\n    roles: [builder]\n    files: [internal/store/**]\n"
	if err := yaml.Unmarshal([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	r := CleanReferences(got.Refs)[0]
	if !r.MustRead || !r.Stays() || len(r.Files) != 1 || len(r.Roles) != 1 {
		t.Fatalf("read %+v", r)
	}
	if err := CheckReferences("this server", []Reference{r}); err != nil {
		t.Fatal(err)
	}
}

// "Stay on this one" never moves by itself: a version the source's own
// reviews decided is held, offered to a person, and the pin kept.
func TestPinnedApplyStayNeverMoves(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	stay := handbook
	stay.Version = VersionStay
	p := Pinned{State: StateNew}.Apply(stay, Read{Version: "v1", Text: "one"}, true, MaxReferenceBytes, "acme", now, now)
	if p.Pin != "v1" {
		t.Fatalf("first read: %+v; want v1 pinned", p)
	}
	p = p.Apply(stay, Read{Version: "v2", Text: "two"}, true, MaxReferenceBytes, "acme", now, now)
	if p.Pin != "v1" || p.HeldPin != "v2" || p.State != StateHeld {
		t.Fatalf("a reviewed push: %+v; want v1 kept and v2 offered", p)
	}
}
