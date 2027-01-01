package reviewkinds

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

func withBuilders(k Kind, text string) Kind {
	k.Builders = &Builders{On: true, Text: text}
	return k
}

func names(ks []Kind) []string {
	var n []string
	for _, k := range ks {
		n = append(n, k.Name)
	}
	return n
}

func TestBuildersHalfIsValidated(t *testing.T) {
	t.Parallel()
	if err := withBuilders(db(), "add first").Validate(); err != nil {
		t.Fatal(err)
	}
	if err := withBuilders(db(), strings.Repeat("é", MaxTextLen)).Validate(); err != nil {
		t.Fatalf("1,500 characters fit: %v", err)
	}
	for name, b := range map[string]*Builders{
		"too long":     {On: true, Text: strings.Repeat("x", MaxTextLen+1)},
		"on, no text":  {On: true, Text: " "},
		"bad size":     {On: true, Text: "t", Size: "huge"},
		"long connect": {On: true, Text: "t", Connection: strings.Repeat("c", MaxConnLen+1)},
	} {
		k := db()
		k.Builders = b
		if k.Validate() == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	k := db()
	k.Builders = &Builders{On: false, Size: SizeStrong, Connection: "browser"}
	if err := k.Validate(); err != nil {
		t.Fatalf("off with no text is fine: %v", err)
	}
}

func TestRecordWithoutBuildersReadsAsReviewersOnly(t *testing.T) {
	t.Parallel()
	var k Kind
	old := `{"name":"Database","files":["**/*.sql"],"text":"locks","size":"strong"}`
	if err := json.Unmarshal([]byte(old), &k); err != nil {
		t.Fatal(err)
	}
	if k.Builders != nil || k.Validate() != nil || !k.Needed() {
		t.Fatalf("an older record is a reviewer kind: %+v", k)
	}
	if got := ForTask([]Kind{k}, Task{Paths: []string{"db/x.sql"}}); len(got) != 0 {
		t.Fatalf("reviewers only tells builders nothing: %v", names(got))
	}
	b, _ := json.Marshal(k)
	if strings.Contains(string(b), "builders") || strings.Contains(string(b), "no_review") {
		t.Fatalf("an unchanged record saves as before: %s", b)
	}
}

func TestForTaskMatchesPathsAndLabels(t *testing.T) {
	t.Parallel()
	design := Kind{Name: "Design", Files: []string{"**/templates/**"}, Text: "t", Size: SizeStandard}
	bug := BuilderOnly("bug", "")[0] // called by the label "bug"
	off := db()
	off.Name = "Off"
	off.Builders = &Builders{Text: "x"}
	ks := []Kind{withBuilders(db(), "add first"), withBuilders(design, "words"), bug, off}
	for _, tc := range []struct {
		name string
		t    Task
		want []string
	}{
		{"nothing matches", Task{Paths: []string{"internal/web/server.go"}}, nil},
		{"a path pattern", Task{Paths: []string{"internal/store/migrations/*.sql"}}, []string{"Database"}},
		{"a plain file", Task{Paths: []string{"/internal/web/templates/a.html"}}, []string{"Design"}},
		{"in the list's order", Task{Paths: []string{"internal/web/templates/a.html", "db/x.sql"}}, []string{"Database", "Design"}},
		{"label only, no files", Task{Labels: []string{"schema"}}, []string{"Database"}},
		{"label of a builders-only kind", Task{Paths: []string{"a.go"}, Labels: []string{"BUG"}}, []string{"Bug fix"}},
		{"off for builders", Task{Labels: []string{"schema"}, Paths: []string{"x.sql"}}, []string{"Database"}},
	} {
		if got := names(ForTask(ks, tc.t)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestForTaskGivesAtMostThree(t *testing.T) {
	t.Parallel()
	var ks []Kind
	for _, n := range []string{"A", "B", "C", "D", "E"} {
		k := withBuilders(db(), "t")
		k.Name = n
		ks = append(ks, k)
	}
	got := names(ForTask(ks, Task{Paths: []string{"x.sql"}}))
	if !slices.Equal(got, []string{"A", "B", "C"}) {
		t.Fatalf("got %v", got)
	}
}

func TestEveryReadyMadeKindTellsBuilders(t *testing.T) {
	t.Parallel()
	for _, k := range ReadyMade() {
		if k.Builders == nil || !k.Builders.On || k.Builders.Text == "" || utf8.RuneCountInString(k.Builders.Text) > MaxTextLen {
			t.Errorf("%s: needs a text for builders within %d characters: %+v", k.Name, MaxTextLen, k.Builders)
		}
	}
	for _, o := range Offers([]string{"go.mod", "a.sql", "x_test.go", "t/a.html", "api/x.go"}) {
		if o.Kind.Builders == nil || !o.Kind.Builders.On {
			t.Errorf("%s: an offer keeps its text for builders", o.Kind.Name)
		}
	}
}

func TestBuilderOnlyKindsAreCalledByALabel(t *testing.T) {
	t.Parallel()
	ks := BuilderOnly("bug", "tidy")
	if got := names(ks); !slices.Equal(got, []string{"Bug fix", "Clean-up"}) {
		t.Fatalf("got %v", got)
	}
	for _, k := range ks {
		if err := k.Validate(); err != nil {
			t.Errorf("%s: %v", k.Name, err)
		}
		if k.Needed() || len(k.Files) != 0 {
			t.Errorf("%s: builders only, called by a label", k.Name)
		}
		if len(Called([]Kind{k}, Changes{Labels: k.Labels, Whole: true})) != 0 || len(Called([]Kind{k}, Changes{})) != 0 {
			t.Errorf("%s: never calls a reviewer", k.Name)
		}
	}
	if len(BuilderOnly("", " ")) != 0 {
		t.Error("a kind with no label is left out")
	}
	bad := ks[0]
	bad.Builders = &Builders{}
	if bad.Validate() == nil {
		t.Error("a kind with neither half says nothing")
	}
}

// When a kind was turned on for builders is Mergepace's (#1737): kept while
// it stays on, whatever else changes; new when it is turned on again, is
// new or was saved before the time existed; none while off; never what was
// sent.
func TestStampOn(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	at := t0.Add(48*time.Hour + 500*time.Millisecond)
	on := func(name, text string, since time.Time) Kind {
		return Kind{Name: name, Files: []string{"**/*.sql"}, Text: "Locks", Size: SizeStandard, Builders: &Builders{On: true, Text: text, OnSince: since}}
	}
	off := func(k Kind) Kind { k.Builders.On = false; return k }
	forged := t0.AddDate(-1, 0, 0)
	was := []Kind{on("Database", "Add first", t0), on("Old", "Saved before", time.Time{}), off(on("Tests", "Fail first", t0)), on("Speed", "Cap lists", t0)}
	now := []Kind{
		on(" database ", "Add first, remove later", forged),                          // text changed, time sent
		on("Old", "Saved before", forged),                                            // no time saved yet
		on("Tests", "Fail first", forged),                                            // off, then on again
		on("Design", "Use its words", forged),                                        // new
		off(on("Speed", "Cap lists", t0)),                                            // turned off
		{Name: "Labels only", Labels: []string{"db"}, Text: "x", Size: SizeStandard}, // nothing for builders
	}
	got := StampOn(was, now, at)
	want := []time.Time{t0, at.Truncate(time.Second), at.Truncate(time.Second), at.Truncate(time.Second), {}}
	for i, w := range want {
		if g := got[i].Builders.OnSince; !g.Equal(w) {
			t.Errorf("%s: since %v, want %v", now[i].Name, g, w)
		}
	}
	if got[5].Builders != nil {
		t.Errorf("a kind for reviewers only got %+v", got[5].Builders)
	}
	if !now[0].Builders.OnSince.Equal(forged) {
		t.Error("StampOn changed the list it was given")
	}
	if StampOn(was, nil, at) != nil {
		t.Error("no kinds stamped into some")
	}
	if !Same(now[0], got[0]) || Same(now[0], now[1]) {
		t.Error("Same should leave the time out, and only the time")
	}
}

// The time is never read from .mergepace.yml, and a saved record keeps it.
func TestOnSinceFromFileAndRecord(t *testing.T) {
	t.Parallel()
	var k Kind
	if err := yaml.Unmarshal([]byte("name: Database\nfiles: ['**/*.sql']\nbuilders: {on: true, text: Add first, on_since: 2020-01-01T00:00:00Z}\n"), &k); err != nil {
		t.Fatal(err)
	}
	if k.Builders == nil || !k.Builders.OnSince.IsZero() {
		t.Fatalf("read from the file: %+v", k.Builders)
	}
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	k.Builders.OnSince = t0
	b, _ := json.Marshal(k)
	var back Kind
	if err := json.Unmarshal(b, &back); err != nil || !back.Builders.OnSince.Equal(t0) {
		t.Fatalf("saved and read again: %+v %v", back.Builders, err)
	}
	k.Builders.OnSince = time.Time{}
	if b, _ := json.Marshal(k); strings.Contains(string(b), "on_since") {
		t.Errorf("no time saved as one: %s", b)
	}
}
