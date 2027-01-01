package reviewkinds

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func dbKind() Kind {
	return Kind{Name: "Database", Files: []string{"**/migrations/**"}, Text: "Locks.", Size: SizeStandard, Advice: true,
		Builders: &Builders{On: true, Text: "Add first, remove later."}}
}

// A lower level adds kinds and makes one stricter, never takes one away
// or softens it.
func TestAddOnlyMakesStricter(t *testing.T) {
	t.Parallel()
	server := []Kind{dbKind()}
	below := Kind{Name: " database ", Files: []string{"**/*.sql"}, Labels: []string{"db"}, Text: "Softer text.", Size: SizeStrong,
		Builders: &Builders{On: false, Text: "Other."}}
	sec := Kind{Name: "Security", Files: []string{"auth/**"}, Text: "Who may.", Size: SizeStrong}
	got := Add(server, []Kind{below, sec})
	if len(got) != 2 || got[0].Name != "Database" || got[1].Name != "Security" {
		t.Fatalf("kinds %+v", got)
	}
	db := got[0]
	if !reflect.DeepEqual(db.Files, []string{"**/migrations/**", "**/*.sql"}) || !reflect.DeepEqual(db.Labels, []string{"db"}) {
		t.Errorf("files and labels not added: %+v", db)
	}
	if !db.Needed() || db.Size != SizeStrong || db.Text != "Locks." {
		t.Errorf("not made stricter, or text softened: %+v", db)
	}
	if db.Builders == nil || !db.Builders.On || db.Builders.Text != "Add first, remove later." {
		t.Errorf("builders half: %+v", db.Builders)
	}
	// The saved lists are not changed.
	if server[0].Advice != true || len(server[0].Files) != 1 {
		t.Errorf("Add changed a level's value: %+v", server[0])
	}
	// A lower level that lists nothing takes nothing away.
	if got := Add(server, nil, []Kind{}); len(got) != 1 || got[0].Name != "Database" {
		t.Errorf("a lower level took a kind away: %+v", got)
	}
	// A lower level's advice-only copy never makes a needed kind advice.
	needed := dbKind()
	needed.Advice = false
	if got := Add([]Kind{needed}, []Kind{dbKind()}); !got[0].Needed() {
		t.Error("advice only below made a needed kind advice only")
	}
	// A review added below a kind that only told builders.
	bug := Kind{Name: "Bug fix", Labels: []string{"bug"}, NoReview: true, Builders: &Builders{On: true, Text: "A test first."}}
	got = Add([]Kind{bug}, []Kind{{Name: "Bug fix", Labels: []string{"bug"}, Text: "Is there a test?", Size: SizeStandard}})
	if got[0].NoReview || !got[0].Needed() || got[0].Text != "Is there a test?" || got[0].Builders.Text != "A test first." {
		t.Errorf("review added below: %+v", got[0])
	}
}

func TestLooser(t *testing.T) {
	t.Parallel()
	needed := dbKind()
	needed.Advice, needed.Size = false, SizeStrong
	needed.Labels = []string{"db"}
	off := func(k Kind) Kind { k.Advice = true; return k }
	cases := []struct {
		name     string
		was, now []Kind
		want     []string
	}{
		{"turned off", []Kind{needed}, nil, []string{"Looser: the Database reviewer is turned off, so nothing reviews its files any more."}},
		{"advice only", []Kind{needed}, []Kind{off(needed)}, []string{"Looser: the Database reviewer's approval is advice only, so pull requests no longer wait for it."}},
		{"files taken away", []Kind{needed}, []Kind{func() Kind { k := needed; k.Files = nil; k.Labels = nil; return k }()},
			[]string{`Looser: the Database reviewer no longer reads "**/migrations/**".`, `Looser: the Database reviewer is no longer called by the label "db".`}},
		{"smaller", []Kind{needed}, []Kind{func() Kind { k := needed; k.Size = SizeStandard; return k }()},
			[]string{"Looser: the Database reviewer no longer needs a strong agent."}},
		{"no longer reviews", []Kind{needed}, []Kind{func() Kind { k := needed; k.NoReview = true; return k }()},
			[]string{"Looser: the Database reviewer no longer reviews: it only tells builders."}},
		{"added", nil, []Kind{needed}, nil},
		{"stricter", []Kind{off(needed)}, []Kind{needed}, nil},
		{"builders off", []Kind{needed}, []Kind{func() Kind { k := needed; k.Builders = &Builders{}; return k }()}, nil},
		{"builder-only removed", []Kind{{Name: "Clean-up", Labels: []string{"chore"}, NoReview: true, Builders: &Builders{On: true, Text: "x"}}}, nil, nil},
		{"renamed by case only", []Kind{needed}, []Kind{func() Kind { k := needed; k.Name = "DATABASE"; return k }()}, nil},
	}
	for _, c := range cases {
		if got := Looser(c.was, c.now); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// Advice only before: turning it off still names it, as nothing reads
	// its files any more.
	if got := Looser([]Kind{off(needed)}, nil); len(got) != 1 || !strings.Contains(got[0], "turned off") {
		t.Errorf("advice kind turned off: %q", got)
	}
}

// A list that fails its checks counts as the strictest it can be read as:
// every kind kept, and needed.
func TestStrictest(t *testing.T) {
	t.Parallel()
	bad := []Kind{{Name: "", Text: "x", Size: "huge", Advice: true, Files: []string{"a/**"}},
		{Name: "Clean-up", NoReview: true, Labels: []string{"chore"}}}
	if Usable(bad) {
		t.Fatal("a kind with no name and an unknown size counts as usable")
	}
	got := Strictest(bad)
	if len(got) != 2 || got[0].Name != "Kind 1" || !got[0].Needed() || got[0].Size != SizeStrong || got[1].Size != "" {
		t.Fatalf("strictest %+v", got)
	}
	if !Usable(got) || bad[0].Name != "" {
		t.Errorf("strictest isn't usable, or changed the saved list: %+v", got)
	}
}

// Every pull request reads all the files a list names: picking it takes none
// away, and going back from it is looser.
func TestLooserEveryPullRequest(t *testing.T) {
	t.Parallel()
	k := func(files ...string) []Kind {
		return []Kind{{Name: "Database", Files: files, Text: "x", Size: SizeStrong}}
	}
	if got := Looser(k("a/**", "b/**"), k(EveryPull)); got != nil {
		t.Errorf("to every pull request asks %q", got)
	}
	if got := Looser(k("a/**", EveryPull), k("b/**", EveryPull)); got != nil {
		t.Errorf("other files under every pull request asks %q", got)
	}
	want := "Looser: the Database reviewer no longer reads every pull request, only those that change its files."
	if got := Looser(k("a/**", EveryPull), k("a/**")); len(got) != 1 || got[0] != want {
		t.Errorf("back to files asks %q, want %q", got, want)
	}
	if got := Called(k(EveryPull), Changes{Files: []string{".hidden/x", "README"}, Whole: true}); len(got) != 1 {
		t.Error("every pull request doesn't call it")
	}
}

// A kind on for builders at two levels is on in the repository since the
// first that turned it on; unknown when an on level doesn't know when.
func TestAddKeepsOnSince(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	at := func(on bool, since time.Time) Kind {
		k := dbKind()
		k.Builders = &Builders{On: on, Text: "x", OnSince: since}
		return k
	}
	for _, c := range []struct {
		name         string
		above, below Kind
		want         time.Time
	}{
		{"earlier below", at(true, t0.Add(time.Hour)), at(true, t0), t0},
		{"earlier above", at(true, t0), at(true, t0.Add(time.Hour)), t0},
		{"off above", at(false, time.Time{}), at(true, t0), t0},
		{"off below", at(true, t0), at(false, time.Time{}), t0},
		{"unknown below", at(true, t0), at(true, time.Time{}), time.Time{}},
	} {
		got := Add([]Kind{c.above}, []Kind{c.below})
		if len(got) != 1 || !got[0].Builders.OnSince.Equal(c.want) {
			t.Errorf("%s: %+v, want since %v", c.name, got[0].Builders, c.want)
		}
	}
}
