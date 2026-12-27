package reviewkindsui

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/reviewkinds"
)

var tree = []string{"db/migrations/001.sql", "db/migrations/002.sql", "main.go", "web/templates/a.html"}

var pulls = Pulls{{"main.go"}, {"db/migrations/003.sql", "main.go"}, {"web/templates/b.html"}, {"README.md"}}

func TestChoicesPutFittingKindsFirstWithNumbers(t *testing.T) {
	t.Parallel()
	got := Choices(nil, tree, pulls)
	if len(got) != 7 {
		t.Fatalf("got %d choices, want the 7 ready-made kinds", len(got))
	}
	if got[0].Name != "Database" || !got[0].Fits {
		t.Fatalf("first = %+v, want Database that fits", got[0])
	}
	if got[0].ReadFiles != 1 || got[0].ReadEvery != 4 || got[0].Of != 4 {
		t.Errorf("counts = %d/%d of %d, want 1 and 4 of 4", got[0].ReadFiles, got[0].ReadEvery, got[0].Of)
	}
	if !strings.Contains(got[0].Reason, "It would have read 1 of the last 4 pull requests.") {
		t.Errorf("reason = %q", got[0].Reason)
	}
	seenRest := false
	for _, c := range got {
		if !c.Fits {
			seenRest = true
		} else if seenRest {
			t.Errorf("%s fits but comes after one that doesn't", c.Name)
		}
	}
}

func TestChoicesLeaveOutKindsAlreadyOn(t *testing.T) {
	t.Parallel()
	on, ok := TurnOn(nil, "Database", []string{"**/*.sql"}, false)
	if !ok {
		t.Fatal("turn on refused")
	}
	for _, c := range Choices(on, tree, pulls) {
		if c.Name == "Database" {
			t.Fatal("Database is on and still offered")
		}
	}
}

func TestTurnOnNeedsFilesOrEveryAndIsNeeded(t *testing.T) {
	t.Parallel()
	if _, ok := TurnOn(nil, "Speed", nil, false); ok {
		t.Error("a kind with no files was turned on")
	}
	if _, ok := TurnOn(nil, "Nope", []string{"x"}, false); ok {
		t.Error("an unknown kind was turned on")
	}
	ks, ok := TurnOn(nil, "Speed", nil, true)
	if !ok || !EveryPull(ks[0]) || !ks[0].Needed() {
		t.Fatalf("every pull request: %+v ok=%v", ks, ok)
	}
	if err := reviewkinds.ValidateList(ks); err != nil {
		t.Errorf("the saved kind doesn't validate: %v", err)
	}
	if _, ok := TurnOn(ks, "speed", nil, true); ok {
		t.Error("turned on twice")
	}
}

func TestRowsLine(t *testing.T) {
	t.Parallel()
	ks, _ := TurnOn(nil, "Database", []string{"**/*.sql"}, false)
	rows := Rows(ks, tree, pulls)
	if want := "Database · 2 files · needed · 1 of the last 4"; len(rows) != 1 || rows[0].Line != want {
		t.Fatalf("rows = %+v, want %q", rows, want)
	}
	ks = SetNeeded(ks, "Database", false)
	if got := Rows(ks, tree, nil)[0].Line; got != "Database · 2 files · advice only" {
		t.Errorf("line = %q", got)
	}
}

func TestLooserAsksForOffAdviceFewerFilesAndEveryToFiles(t *testing.T) {
	t.Parallel()
	base, _ := TurnOn(nil, "Database", []string{"**/*.sql", "db/**"}, false)
	every, _ := TurnOn(nil, "Database", nil, true)
	toFiles, _ := SetEvery(every, "Database", false, []string{"**/*.sql"})
	fewer, _ := SetEvery(base, "Database", false, []string{"**/*.sql"})
	for name, c := range map[string]struct {
		was, now []reviewkinds.Kind
		want     string
	}{
		"off":          {base, nil, "turned off"},
		"advice":       {base, SetNeeded(base, "Database", false), "advice only"},
		"fewer files":  {base, fewer, `"db/**"`},
		"every->files": {every, toFiles, "every pull request, only the files that match"},
	} {
		got := Looser(c.was, c.now)
		if len(got) != 1 || !strings.Contains(got[0], c.want) || !strings.HasPrefix(got[0], "Looser: ") {
			t.Errorf("%s: %q, want one Looser line with %q", name, got, c.want)
		}
	}
	// Stricter changes ask nothing.
	adviceOn := SetNeeded(base, "Database", false)
	if got := Looser(adviceOn, base); len(got) != 0 {
		t.Errorf("needed again asked %q", got)
	}
	if got := Looser(toFiles, every); len(got) != 0 {
		t.Errorf("files to every pull request asked %q", got)
	}
	if got := Looser(nil, base); len(got) != 0 {
		t.Errorf("turning on asked %q", got)
	}
}

func TestSetEveryNeedsFilesToGoBack(t *testing.T) {
	t.Parallel()
	every, _ := TurnOn(nil, "Tests", nil, true)
	if _, ok := SetEvery(every, "Tests", false, nil); ok {
		t.Error("went back to no files")
	}
}

func TestEditsDontChangeTheListGiven(t *testing.T) {
	t.Parallel()
	ks, _ := TurnOn(nil, "Tests", []string{"a"}, false)
	SetNeeded(ks, "Tests", false)
	SetEvery(ks, "Tests", true, nil)
	Remove(ks, "Tests")
	if !ks[0].Needed() || ks[0].Files[0] != "a" || len(Remove(ks, "tests")) != 0 {
		t.Errorf("the list changed: %+v", ks)
	}
}
