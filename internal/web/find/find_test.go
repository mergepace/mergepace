package find_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/featurelist"

	"github.com/mergepace/mergepace/internal/web/find"
)

func TestThings(t *testing.T) {
	t.Parallel()
	list := []find.Thing{
		{Title: "Fix the signup page", Ref: "#41"},
		{Title: "Sign people out after 41 days", Ref: "#7"},
		{Title: "Fix login on phones", Ref: "PROJ-12"},
		{Title: "Loginless preview"},
	}
	for q, want := range map[string]string{
		"login":        "Fix login on phones|Loginless preview",
		"fix":          "Fix the signup page|Fix login on phones",
		"fix the logi": "Fix login on phones",
		"#41":          "Fix the signup page|Sign people out after 41 days",
		"41":           "Fix the signup page|Sign people out after 41 days",
		"proj-12":      "Fix login on phones",
		"the":          "Fix the signup page",
		"login budget": "", "ogin": "", "": "", "#": "", " ?": "",
	} {
		var got []string
		for _, x := range find.Things(q, list, 5) {
			got = append(got, x.Title)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q finds %q, want %q", q, got, want)
		}
	}
	if got := find.Things("fix", slices.Repeat(list, 50), 3); len(got) != 3 {
		t.Errorf("%d answers, want at most 3", len(got))
	}
}

func TestRepos(t *testing.T) {
	t.Parallel()
	names := []string{"acme/web-app", "app-co/site", "acme/app", "acme/docs"}
	if got := find.Repos("App", names); !slices.Equal(got, []string{"acme/app", "app-co/site", "acme/web-app"}) {
		t.Errorf("app finds %v", got)
	}
	if got := find.Repos("", names); got != nil {
		t.Errorf("nothing typed finds %v", got)
	}
	if got := find.Repos("acme", slices.Repeat(names, 9)); len(got) != find.ReposMax {
		t.Errorf("%d repositories, want %d", len(got), find.ReposMax)
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	if got := find.Clean("  a\n\tb\x00 c\xff "); got != "a b c" {
		t.Errorf("got %q", got)
	}
	if got := find.Clean(strings.Repeat("é", 500)); len([]rune(got)) != 100 {
		t.Errorf("%d characters", len([]rune(got)))
	}
}

func TestViewLeavesEmptyGroupsOut(t *testing.T) {
	t.Parallel()
	var v find.View
	v.Add("tasks", "Tasks", nil)
	v.Add("people", "People", []find.Thing{{Title: "ana", Line: "Admin", Href: "/w/acme/people"}})
	if len(v.Groups) != 1 || v.Count() != 1 || v.Groups[0].Rows()[0].Href != "/w/acme/people" {
		t.Errorf("%+v", v)
	}
}

// Asked to stop everything, Find puts Pause first (#1814).
func TestPauseComesFirstForStopEverything(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"stop", "tonight", "everything", "all", "night", "weekend", "stop everything tonight"} {
		got := featurelist.Find(q, nil)
		if len(got) == 0 || got[0].ID != "pause" {
			t.Errorf("%q: first is %v, want pause", q, got)
		}
	}
}
