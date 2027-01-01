package levels

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/settings"
)

func kind(name string, files ...string) reviewkinds.Kind {
	return reviewkinds.Kind{Name: name, Files: files, Text: name + " looks.", Size: reviewkinds.SizeStandard,
		Builders: &reviewkinds.Builders{On: true, Text: name + " tells builders."}}
}

func kindNames(ks []reviewkinds.Kind) string {
	var n []string
	for _, k := range ks {
		n = append(n, k.Name)
	}
	return strings.Join(n, ",")
}

func kindsChain(orgLock Lock, org, repo []reviewkinds.Kind) Chain {
	return Chain{Org: level(orgRef, one(Kinds, setLock(org, orgLock))), Repo: level(repoRef, one(Kinds, set(repo)))}
}

// A repository gets the workspace's kinds and its own; a lower level can
// add one or make one stricter, never take one away.
func TestKindsAddUp(t *testing.T) {
	t.Parallel()
	srv := server()
	srv.Settings[Kinds] = set([]reviewkinds.Kind{kind("Security", "auth/**")})
	db := kind("Database", "**/migrations/**")
	db.Advice = true
	strict := kind("database", "**/*.sql")
	eff := resolveOK(t, kindsChain(Open, []reviewkinds.Kind{db}, []reviewkinds.Kind{strict, kind("Design", "**/*.css")}), srv)
	ks := eff.Kinds()
	if got := kindNames(ks); got != "Security,Database,Design" {
		t.Fatalf("kinds %s", got)
	}
	if !ks[1].Needed() || !reflect.DeepEqual(ks[1].Files, []string{"**/migrations/**", "**/*.sql"}) || ks[1].Text != "Database looks." {
		t.Errorf("the repository didn't make Database stricter, or changed its text: %+v", ks[1])
	}
	// The repository setting none of its own takes nothing away.
	eff = resolveOK(t, kindsChain(Open, []reviewkinds.Kind{db}, []reviewkinds.Kind{}), srv)
	if got := kindNames(eff.Kinds()); got != "Security,Database" {
		t.Errorf("kinds %s", got)
	}
}

// Both halves of a kind are saved and read back: what reviewers look for
// and what builders are told.
func TestKindsKeepBothHalves(t *testing.T) {
	t.Parallel()
	k := kind("Database", "**/migrations/**")
	eff := resolveOK(t, Chain{Repo: level(repoRef, one(Kinds, set([]reviewkinds.Kind{k})))}, server())
	got := eff.Kinds()
	if len(got) != 1 || got[0].Text != "Database looks." || got[0].Builders == nil || got[0].Builders.Text != "Database tells builders." || !got[0].Builders.On {
		t.Fatalf("kinds %+v", got)
	}
	st := settings.From("fabrikam/app", config.Default())
	st.Kinds = []reviewkinds.Kind{k}
	lvl, err := Copy(repoRef, st, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := lvl.Settings[Kinds].Value.([]reviewkinds.Kind)
	if !reflect.DeepEqual(saved, st.Kinds) {
		t.Fatalf("copied %+v, want %+v", saved, st.Kinds)
	}
	if back := Overlay(settings.Settings{}, lvl, config.Default()); !reflect.DeepEqual(back.Kinds, st.Kinds) {
		t.Errorf("overlay %+v", back.Kinds)
	}
	if kept := KeepHeld(settings.Settings{}, st); !reflect.DeepEqual(kept.Kinds, st.Kinds) {
		t.Errorf("KeepHeld dropped the saved kinds: %+v", kept.Kinds)
	}
}

// Locks work as for rules for agents: kinds set below a locked level keep
// counting, and the lock only stops new or changed ones.
func TestKindsBelowALock(t *testing.T) {
	t.Parallel()
	own := []reviewkinds.Kind{kind("Design", "**/*.css")}
	chain := kindsChain(Locked, []reviewkinds.Kind{kind("Database", "**/*.sql")}, own)
	got := resolveOK(t, chain, server()).Get(Kinds)
	if got.LockedBy == nil || *got.LockedBy != orgRef || len(got.Kept) != 1 {
		t.Fatalf("resolved %+v", got)
	}
	if names := kindNames(got.Value.([]reviewkinds.Kind)); names != "Database,Design" {
		t.Errorf("kinds below the lock don't count: %s", names)
	}
	if err := BelowLock(chain, server(), repoRef, Kinds, own, []reviewkinds.Kind{}); err != nil {
		t.Errorf("removing one below a lock: %v", err)
	}
	if err := BelowLock(chain, server(), repoRef, Kinds, own, own); err != nil {
		t.Errorf("keeping them below a lock: %v", err)
	}
	// Mergepace's time turned on (#1737) isn't a change: kept as it was,
	// with a time now or none, it stays allowed.
	stamped := reviewkinds.StampOn(nil, own, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	if err := BelowLock(chain, server(), repoRef, Kinds, own, stamped); err != nil {
		t.Errorf("keeping them, stamped, below a lock: %v", err)
	}
	added := append([]reviewkinds.Kind{}, own...)
	added = append(added, kind("Tests", "**/*_test.go"))
	if err := BelowLock(chain, server(), repoRef, Kinds, own, added); err == nil || !strings.Contains(err.Error(), "can't add a kind here. Remove Tests") {
		t.Errorf("adding one below a lock: %v", err)
	}
	changed := []reviewkinds.Kind{kind("Design", "**/*.scss")}
	if err := BelowLock(chain, server(), repoRef, Kinds, own, changed); err == nil || !strings.Contains(err.Error(), "not change it. Design was changed") {
		t.Errorf("changing one below a lock: %v", err)
	}
	// Open above: nothing to decide here.
	if err := BelowLock(kindsChain(Open, nil, own), server(), repoRef, Kinds, own, added); err != nil {
		t.Errorf("open: %v", err)
	}
	// Stricter isn't a lock kinds have.
	l := Level{Ref: orgRef, Settings: one(Kinds, setLock([]reviewkinds.Kind{}, Stricter))}
	if err := l.Validate(); err == nil {
		t.Error("a stricter lock on kinds was accepted")
	}
}

// A value that can't be read counts as the strictest: a list that fails its
// checks keeps every kind, needed; one of another type is refused at every
// level, below a lock too, so the settings read last stay in use.
func TestKindsUnreadable(t *testing.T) {
	t.Parallel()
	bad := []reviewkinds.Kind{{Name: "", Files: []string{"**/*.sql"}, Text: "x", Size: "huge", Advice: true}}
	eff := resolveOK(t, Chain{Repo: level(repoRef, one(Kinds, set(bad)))}, server())
	ks := eff.Kinds()
	if len(ks) != 1 || !ks[0].Needed() || ks[0].Size != reviewkinds.SizeStrong {
		t.Fatalf("a list that fails its checks: %+v", ks)
	}
	for _, c := range []Chain{
		{Repo: level(repoRef, one(Kinds, set("Database")))},
		kindsChain(Locked, nil, nil),
	} {
		if c.Org != nil {
			c.Repo = level(repoRef, one(Kinds, set(42)))
		}
		if _, err := Resolve(c, server()); err == nil || !strings.Contains(err.Error(), "can't be used") {
			t.Errorf("a value of another type: %v", err)
		}
	}
}

// A save is refused over the limits, at each level and across the chain.
func TestKindsValidate(t *testing.T) {
	t.Parallel()
	l := Level{Ref: repoRef, Settings: one(Kinds, set([]reviewkinds.Kind{{Name: "Database", Files: []string{"a"}, Size: "standard"}}))}
	if err := l.Validate(); err == nil || !strings.Contains(err.Error(), "needs a text") {
		t.Errorf("a kind with no text: %v", err)
	}
	var org, repo []reviewkinds.Kind
	for i := range 5 {
		org = append(org, kind(string(rune('A'+i)), "a/**"))
		repo = append(repo, kind(string(rune('K'+i)), "b/**"))
	}
	if err := kindsChain(Open, org, repo).Validate(server()); err == nil || !strings.Contains(err.Error(), "at most 8 kinds of work") {
		t.Errorf("10 kinds across levels: %v", err)
	}
	// The same names below add up to the same kinds: still 5.
	if err := kindsChain(Open, org, org).Validate(server()); err != nil {
		t.Errorf("the same kinds again below: %v", err)
	}
}

// Turning one off, making it advice only and taking files away are
// "Looser:" lines.
func TestKindsLooserLines(t *testing.T) {
	t.Parallel()
	db := kind("Database", "**/migrations/**", "**/*.sql")
	before := Chain{Repo: level(repoRef, one(Kinds, set([]reviewkinds.Kind{db})))}
	after := func(ks ...reviewkinds.Kind) Chain { return Chain{Repo: level(repoRef, one(Kinds, set(ks)))} }
	advice := db
	advice.Advice = true
	fewer := db
	fewer.Files = []string{"**/*.sql"}
	for name, c := range map[string]struct {
		after Chain
		want  string
	}{
		"off":         {Chain{Repo: level(repoRef, map[Setting]Entry{})}, "turned off"},
		"advice only": {after(advice), "advice only"},
		"files":       {after(fewer), `no longer reads "**/migrations/**"`},
	} {
		lines, err := SettingLooser(Kinds, before, c.after, server())
		if err != nil || len(lines) != 1 || !strings.Contains(lines[0], c.want) || !strings.HasPrefix(lines[0], "Looser:") {
			t.Errorf("%s: %q, %v", name, lines, err)
		}
	}
	if lines, err := SettingLooser(Kinds, before, after(db, kind("Design", "**/*.css")), server()); err != nil || len(lines) != 0 {
		t.Errorf("adding one: %q, %v", lines, err)
	}
	p, err := MovePreview(Move{Before: before, After: after(advice, kind("Design", "**/*.css"))}, server())
	if err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(p.Lines, "\n"); !p.Looser || !strings.Contains(all, "advice only") || !strings.Contains(all, "Kinds of work: added Design.") {
		t.Errorf("preview %+v", p)
	}
}

// None is on by default, and an update turns none on: the server's file
// sets none, and moving a repository's saved settings to levels adds none.
func TestKindsNoneByDefault(t *testing.T) {
	t.Parallel()
	if k := config.Default().Kinds; len(k) != 0 {
		t.Fatalf("default kinds %+v", k)
	}
	if got := resolveOK(t, Chain{}, server()).Kinds(); len(got) != 0 {
		t.Errorf("kinds in force with nothing set: %+v", got)
	}
	lvl, err := Copy(repoRef, settings.From("fabrikam/app", config.Default()), config.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lvl.Settings[Kinds]; ok {
		t.Errorf("the copy set kinds: %+v", lvl.Settings[Kinds])
	}
	never := func(Setting) bool { return true }
	if l := CopyLater(repoRef, settings.Settings{}, config.Default(), never); len(l.Settings) != 0 {
		t.Errorf("the later copy set %+v", l.Settings)
	}
	// The server's kinds over a repository with none of its own: nothing
	// to move, and no refusal.
	base := config.Default()
	base.Kinds = []reviewkinds.Kind{kind("Database", "**/*.sql")}
	lvl, err = Copy(repoRef, settings.From("fabrikam/app", base), base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := lvl.Settings[Kinds]; ok {
		t.Errorf("the copy set the server's kinds at the repository: %+v", lvl.Settings[Kinds])
	}
}
