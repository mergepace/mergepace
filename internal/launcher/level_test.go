package launcher

import (
	"strings"
	"testing"
	"time"
)

func orgLauncher() Launcher {
	l := good()
	l.Repo, l.Host, l.Level, l.LevelKey = "acme", "github.com", LevelOrg, "github.com:42"
	return l
}

func TestValidateLevel(t *testing.T) {
	t.Parallel()
	if err := orgLauncher().Validate(); err != nil {
		t.Fatalf("organization launcher: %v", err)
	}
	shared := orgLauncher()
	shared.Level = LevelShared
	if err := shared.Validate(); err != nil {
		t.Fatalf("shared launcher: %v", err)
	}
	// Projects hold no launchers any more (#806): one is refused.
	project := orgLauncher()
	project.Level, project.LevelKey = "project", "0190c1a2-0000-7000-8000-000000000001"
	if err := project.Validate(); err == nil || !strings.Contains(err.Error(), `"repo", "shared" or "org"`) {
		t.Fatalf("project launcher: %v, want refused", err)
	}
	repo := good()
	repo.Level = LevelRepo
	if err := repo.Validate(); err != nil {
		t.Fatalf("repository launcher with its level named: %v", err)
	}
	for name, tc := range map[string]struct {
		change func(*Launcher)
		want   string
	}{
		"unknown level":       {func(l *Launcher) { l.Level = "team" }, `"repo", "shared" or "org"`},
		"no key":              {func(l *Launcher) { l.LevelKey = "" }, "needs its level's key"},
		"key with a slash":    {func(l *Launcher) { l.LevelKey = "a/b" }, "needs its level's key"},
		"key with a newline":  {func(l *Launcher) { l.LevelKey = "github.com:4\n2" }, "needs its level's key"},
		"repository name":     {func(l *Launcher) { l.Repo = "acme/app" }, "organization's login"},
		"no code host":        {func(l *Launcher) { l.Host = "" }, "its code host and no repository ID"},
		"a repository ID":     {func(l *Launcher) { l.RepoID = "7" }, "its code host and no repository ID"},
		"worker":              {func(l *Launcher) { l.Kind, l.URL = KindWorker, "" }, "belongs to one repository"},
		"start event":         {func(l *Launcher) { l.Kind, l.URL = KindStartEvent, "mergepace.yml" }, "belongs to one repository"},
		"repository with key": {func(l *Launcher) { *l = good(); l.LevelKey = "github.com:7" }, "no level key"},
	} {
		l := orgLauncher()
		tc.change(&l)
		err := l.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to say %q", name, err, tc.want)
		}
	}
}

func TestLevelOfAndShared(t *testing.T) {
	t.Parallel()
	if l := good(); l.LevelOf() != LevelRepo || l.Shared() {
		t.Fatalf("a launcher saved before levels: %q, shared %v", l.LevelOf(), l.Shared())
	}
	if l := orgLauncher(); l.LevelOf() != LevelOrg || !l.Shared() {
		t.Fatalf("an organization's launcher: %q, shared %v", l.LevelOf(), l.Shared())
	}
	if s := orgLauncher().String(); !strings.Contains(s, "for org acme") || strings.Contains(s, "s3cret") {
		t.Fatalf("String = %q", s)
	}
}

func TestInForce(t *testing.T) {
	t.Parallel()
	o, p, r := Launcher{ID: "l-org"}, Launcher{ID: "l-shared"}, Launcher{ID: "l-repo"}
	list := func(level string, ls ...Launcher) LevelList { return LevelList{Level: level, Launchers: ls} }
	locked := func(ll LevelList, lock string) LevelList { ll.Lock = lock; return ll }
	ids := func(ls []Launcher) string {
		var out []string
		for _, l := range ls {
			out = append(out, l.ID)
		}
		return strings.Join(out, ",")
	}
	for name, tc := range map[string]struct {
		lists     []LevelList
		want, src string
	}{
		"nothing anywhere":                  {[]LevelList{list(LevelOrg), list(LevelShared), list(LevelRepo)}, "", ""},
		"the organization's serves":         {[]LevelList{list(LevelOrg, o), list(LevelShared), list(LevelRepo)}, "l-org", LevelOrg},
		"the shared ones replace it":        {[]LevelList{list(LevelOrg, o), list(LevelShared, p), list(LevelRepo)}, "l-shared", LevelShared},
		"the repository's replaces both":    {[]LevelList{list(LevelOrg, o), list(LevelShared, p), list(LevelRepo, r)}, "l-repo", LevelRepo},
		"no shared level":                   {[]LevelList{list(LevelOrg, o), list(LevelRepo)}, "l-org", LevelOrg},
		"a locked organization wins":        {[]LevelList{locked(list(LevelOrg, o), ListLocked), list(LevelShared, p), list(LevelRepo, r)}, "l-org", LevelOrg},
		"locked and empty starts nothing":   {[]LevelList{locked(list(LevelOrg), ListLocked), list(LevelShared, p), list(LevelRepo, r)}, "", LevelOrg},
		"a locked shared list wins below":   {[]LevelList{list(LevelOrg, o), locked(list(LevelShared, p), ListLocked), list(LevelRepo, r)}, "l-shared", LevelShared},
		"the highest lock wins":             {[]LevelList{locked(list(LevelOrg, o), ListLocked), locked(list(LevelShared, p), ListLocked), list(LevelRepo, r)}, "l-org", LevelOrg},
		"an unknown lock counts as locked":  {[]LevelList{locked(list(LevelOrg, o), "stricter"), list(LevelRepo, r)}, "l-org", LevelOrg},
		"open is no lock":                   {[]LevelList{locked(list(LevelOrg, o), ListOpen), list(LevelRepo, r)}, "l-repo", LevelRepo},
		"a repository's lock binds nothing": {[]LevelList{list(LevelOrg, o), locked(list(LevelRepo), ListLocked)}, "l-org", LevelOrg},
		"lists are never merged":            {[]LevelList{list(LevelOrg, o, Launcher{ID: "l-org2"}), list(LevelShared, p), list(LevelRepo)}, "l-shared", LevelShared},
	} {
		got, src := InForce(tc.lists...)
		if ids(got) != tc.want || src != tc.src {
			t.Errorf("%s: InForce = %q from %q, want %q from %q", name, ids(got), src, tc.want, tc.src)
		}
	}
}

func TestFixedByTest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	missed := Start{At: at, Rule: "new_work", Result: ResultSent}
	test := Start{At: at.Add(time.Hour), Rule: TestRule, Result: ResultSent}
	calledIn := test
	calledIn.CalledIn = test.At.Add(time.Minute)
	later := Start{At: at.Add(2 * time.Hour), Rule: TestRule, Result: ResultSent}
	for name, tc := range map[string]struct {
		starts []Start
		want   bool
	}{
		"no start":                      {nil, false},
		"only missed starts":            {[]Start{missed}, false},
		"a Test with no call-in yet":    {[]Start{missed, test}, false},
		"a Test that called in":         {[]Start{calledIn, missed}, true},
		"a newer Test not called in":    {[]Start{missed, calledIn, later}, false},
		"a work start that called in":   {[]Start{{At: at, Rule: "new_work", CalledIn: at, Result: ResultSent}}, false},
		"newest first or last the same": {[]Start{calledIn, missed}, true},
	} {
		if got := FixedByTest(tc.starts, BrokenReason); got != tc.want {
			t.Errorf("%s: FixedByTest = %v, want %v", name, got, tc.want)
		}
	}
}

func TestPausedHere(t *testing.T) {
	t.Parallel()
	org := Launcher{ID: "l-org", Level: LevelOrg}
	shared := Launcher{ID: "l-shared", Level: LevelShared}
	atLevel := Launcher{ID: "l-paused", Level: LevelOrg, Paused: true}
	own := Launcher{ID: "l-repo"}
	in := []Launcher{org, shared, atLevel, own}
	got := PausedHere(in, map[string]bool{"l-org": true, "l-repo": true})
	want := map[string]bool{"l-org": true, "l-shared": false, "l-paused": true, "l-repo": false}
	for _, l := range got {
		if l.Paused != want[l.ID] {
			t.Errorf("%s: paused %v, want %v", l.ID, l.Paused, want[l.ID])
		}
	}
	// A copy: the launchers passed in are left as they were.
	if in[0].Paused || in[3].Paused {
		t.Fatalf("in changed: %+v", in)
	}
	if got := PausedHere(nil, map[string]bool{"l-org": true}); got != nil {
		t.Fatalf("none = %v", got)
	}
}
