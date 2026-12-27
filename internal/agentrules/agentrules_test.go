package agentrules

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// Rules stack server first, then nearer levels, each level's blocks in
// order; a lower level only adds.
func TestStack(t *testing.T) {
	t.Parallel()
	server := Server([]Block{{Title: "A", Text: "a"}})
	repo := Repository("acme/app", []Block{{Title: "B", Text: "b"}, {Title: "A", Text: "a again"}})
	got := Stack(server, repo)
	var titles []string
	for _, r := range got {
		titles = append(titles, r.From.Level+"/"+r.Title)
	}
	if want := []string{"server/A", "repository/B", "repository/A"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("got %v, want %v", titles, want)
	}
	if got[1].From.Name != "acme/app" || got[1].From.Label != "Rules from repository acme/app" {
		t.Fatalf("repository from: %+v", got[1].From)
	}
	if got[0].From.Label != "Rules from this Mergepace server" {
		t.Fatalf("server label: %q", got[0].From.Label)
	}
	if Server(Starter()).From.Label != StarterLabel {
		t.Fatal("the starter rules aren't shown as the starter rules")
	}
	if Stack() != nil || Stack(Server(nil)) != nil {
		t.Fatal("no blocks: want no rules")
	}
}

// The version changes with any block, its level or a pin, and is the same
// for the same rules.
func TestVersion(t *testing.T) {
	t.Parallel()
	base := Stack(Server(Starter()))
	v := Version(base, nil)
	if v == "" || v != Version(Stack(Server(Starter())), nil) {
		t.Fatalf("version %q isn't stable", v)
	}
	changed := Stack(Server(Starter()), Repository("acme/app", []Block{{Title: "X", Text: "y"}}))
	moved := Stack(Repository("acme/app", Starter()))
	edited := Stack(Server(append(Starter()[:4:4], Block{Title: "Ask when something is unclear", Text: "Ask."})))
	for name, other := range map[string]string{
		"a block added": Version(changed, nil), "another level": Version(moved, nil),
		"a text edited": Version(edited, nil), "a pin": Version(base, []string{"abc"}),
	} {
		if other == v {
			t.Errorf("%s: same version", name)
		}
	}
	if Version(nil, nil) != "" {
		t.Error("no rules: want no version")
	}
}

// The limits are refused in plain words, never cut.
func TestCheck(t *testing.T) {
	t.Parallel()
	if err := Check("this server", Starter()); err != nil {
		t.Fatalf("starter rules: %v", err)
	}
	if err := Check("this server", nil); err != nil {
		t.Fatalf("none: %v", err)
	}
	long := strings.Repeat("x", 1990)
	many := make([]Block, MaxBlocks+1)
	for i := range many {
		many[i] = Block{Title: "T", Text: "t"}
	}
	for _, c := range []struct {
		blocks []Block
		want   string
	}{
		{many, "have 11 blocks; the most is 10"},
		{[]Block{{Title: " ", Text: "t"}}, "has no title"},
		{[]Block{{Title: "T", Text: ""}}, "has no text"},
		{[]Block{{Title: "T\nU", Text: "t"}}, "line break in its title"},
		{[]Block{{Title: "T", Text: "a​b"}}, "invisible or control character"},
		{[]Block{{Title: strings.Repeat("t", MaxTitleChars+1), Text: "t"}}, "a title of 121 characters"},
		{[]Block{{Title: "Long", Text: long + "0123456789"}}, `Rule 1 ("Long") at acme/app is 2,004 characters; the most is 2,000`},
		{[]Block{{Title: "A", Text: long}, {Title: "B", Text: long}, {Title: "C", Text: long}}, "would be 5,973 characters; the most is 4,000. Shorten or remove a block."},
	} {
		err := Check("acme/app", c.blocks)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("Check = %v, want %q", err, c.want)
		}
	}
	// Line breaks and tabs are fine in a text; four levels' worth fits.
	if err := Check("acme/app", []Block{{Title: "Lists", Text: "- one\n\t- two"}, {Title: "A", Text: long}, {Title: "B", Text: long[:1990]}}); err != nil {
		t.Fatalf("within the limits: %v", err)
	}
}

func TestClean(t *testing.T) {
	t.Parallel()
	got := Clean([]Block{{Title: "  T ", Text: " a\r\nb \n"}})
	if want := []Block{{Title: "T", Text: "a\nb"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if Clean(nil) != nil || Clean([]Block{}) == nil {
		t.Fatal("Clean must keep nil and empty apart")
	}
}

func TestStarterPathsRuleAllowsAddFiles(t *testing.T) {
	t.Parallel()
	const want = "Change only the files you hold. If you need another file, add it with add_files; ask on the task only for files it refuses."
	b := Starter()[0]
	if b.Title != "Stay inside the task's Paths" || b.Text != want {
		t.Fatalf("first starter rule = %q: %q, want the add_files wording", b.Title, b.Text)
	}
}

func TestRolesCleanedAndChecked(t *testing.T) {
	t.Parallel()
	got := Clean([]Block{{Title: "T", Text: "t", Roles: []string{" Planner", "planner", "BUILDER"}}, {Title: "U", Text: "u", Roles: []string{}}})
	if !slices.Equal(got[0].Roles, []string{"planner", "builder"}) || got[1].Roles != nil {
		t.Fatalf("clean: %+v", got)
	}
	if err := Check("x", got); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"deputy", ""} {
		err := Check("x", []Block{{Title: "T", Text: "t", Roles: []string{bad}}})
		if err == nil || !strings.Contains(err.Error(), "builder, reviewer, planner or improver") {
			t.Errorf("role %q: %v", bad, err)
		}
	}
	// roles don't count toward the cap, and the cap still applies with them.
	ok := Block{Title: "T", Text: strings.Repeat("a", MaxBlockChars-1), Roles: []string{"builder", "planner"}}
	if err := Check("x", []Block{ok}); err != nil {
		t.Fatal(err)
	}
	ok.Text += "aa"
	if err := Check("x", []Block{ok}); err == nil {
		t.Fatal("a block over the cap with roles was accepted")
	}
}

func TestRoleFilters(t *testing.T) {
	t.Parallel()
	rules := Stack(Server([]Block{{Title: "a", Text: "a"}, {Title: "p", Text: "p", Roles: []string{"planner"}}}),
		Repository("o/r", []Block{{Title: "r", Text: "r", Roles: []string{"reviewer", "improver"}}}))
	titles := func(rs []Rule) string {
		s := ""
		for _, r := range rs {
			s += r.Title
		}
		return s
	}
	for role, want := range map[string]string{"builder": "a", "reviewer": "ar", "planner": "ap", "improver": "ar"} {
		if got := titles(ForRole(rules, role)); got != want {
			t.Errorf("%s: %q, want %q", role, got, want)
		}
	}
	if got := titles(ForAnswers(rules)); got != "ar" {
		t.Errorf("answers: %q", got)
	}
	if Text(nil) != "" {
		t.Error("no rules should add no text")
	}
}

// The four levels stack in the design's order, server first, each with its
// label, whatever order they're set in each level.
func TestStackFourLevels(t *testing.T) {
	t.Parallel()
	got := Stack(
		Server([]Block{{Title: "S", Text: "s"}}),
		Organization("fabrikam", []Block{{Title: "O", Text: "o"}}),
		Project("Mobile app", []Block{{Title: "P", Text: "p"}}),
		Repository("fabrikam/app", []Block{{Title: "R", Text: "r"}}),
	)
	var lines []string
	for _, r := range got {
		lines = append(lines, r.From.Level+"/"+r.Title+"/"+r.From.Label)
	}
	want := []string{
		"server/S/Rules from this Mergepace server",
		"organization/O/Rules from the workspace",
		"project/P/Rules from project Mobile app",
		"repository/R/Rules from repository fabrikam/app",
	}
	if !reflect.DeepEqual(lines, want) {
		t.Fatalf("got %v, want %v", lines, want)
	}
	if got[1].From.Name != "fabrikam" || got[2].From.Name != "Mobile app" {
		t.Fatalf("names: %+v %+v", got[1].From, got[2].From)
	}
	if !strings.Contains(Text(got), "server, then workspace, then project, then repository") {
		t.Fatalf("text heading doesn't name the four levels: %q", Text(got))
	}
}

// A principle from the organization is tightened by a stricter override
// from the project or the repository below; an override from the
// organization of a project's principle (above it) changes nothing.
func TestStackOverrideFromLowerLevel(t *testing.T) {
	t.Parallel()
	orgP := reviewerP("Org principle", Warn)
	orgP.ID = "p1"
	projP := reviewerP("Project principle", Warn)
	projP.ID = "p1"
	org := Organization("fabrikam", []Block{orgP})
	org.Overrides = []Override{{Principle: "project:p1", WhenFails: SendBack}}
	proj := Project("Mobile app", []Block{projP})
	proj.Overrides = []Override{{Principle: "org:p1", WhenFails: BlockMerge}}
	repo := Repository("fabrikam/app", nil)
	repo.Overrides = []Override{{Principle: "org:p1", WhenFails: SendBack}}
	got := Stack(Server(nil), org, proj, repo)
	if len(got) != 2 || got[0].ID != "org:p1" || got[1].ID != "project:p1" {
		t.Fatalf("rules: %+v", got)
	}
	if got[0].WhenFails != SendBack || got[0].StricterFrom == nil || got[0].StricterFrom.Level != LevelRepository {
		t.Fatalf("org principle: when fails %q, stricter from %+v; want Send back from the repository", got[0].WhenFails, got[0].StricterFrom)
	}
	if got[1].WhenFails != Warn || got[1].StricterFrom != nil {
		t.Fatalf("project principle changed by an override from above: %q %+v", got[1].WhenFails, got[1].StricterFrom)
	}
}

// Four levels each at their limits pass Check and are sent whole: every
// block, every character, nothing cut.
func TestFourFullLevelsSentWhole(t *testing.T) {
	t.Parallel()
	full := func(tag string) []Block {
		// MaxLevelChars over the fewest blocks that hold it, each at MaxBlockChars.
		var blocks []Block
		for i := 0; i < MaxLevelChars/MaxBlockChars; i++ {
			title := tag + string(rune('A'+i))
			blocks = append(blocks, Block{Title: title, Text: strings.Repeat("x", MaxBlockChars-len(title))})
		}
		return blocks
	}
	levels := []Level{Server(full("S")), Organization("fabrikam", full("O")), Project("Mobile app", full("P")), Repository("fabrikam/app", full("R"))}
	sent := 0
	var want []Block
	for _, l := range levels {
		if err := Check(l.From.Label, l.Blocks); err != nil {
			t.Fatalf("a full level is refused: %v", err)
		}
		want = append(want, l.Blocks...)
	}
	got := Stack(levels...)
	if len(got) != len(want) {
		t.Fatalf("%d rules sent, want %d", len(got), len(want))
	}
	for i, r := range got {
		if r.Title != want[i].Title || r.Text != want[i].Text {
			t.Fatalf("rule %d cut or changed: %q", i+1, r.Title)
		}
		sent += Block{Title: r.Title, Text: r.Text}.Chars()
	}
	if sent != 4*MaxLevelChars {
		t.Fatalf("sent %d characters, want %d", sent, 4*MaxLevelChars)
	}
	if text := Text(got); utf8.RuneCountInString(text) < sent {
		t.Fatalf("role text has %d characters, fewer than the %d in the rules", utf8.RuneCountInString(text), sent)
	}
}

// A level's Resolved rules (worked out by an earlier Stack) are sent as
// they are, before its blocks, and a stricter override from below tightens
// them as it does blocks; an override from their own level or above
// doesn't. Without overrides the result is exactly the one Stack over the
// blocks gives, marks included.
func TestStackResolvedLevels(t *testing.T) {
	t.Parallel()
	orgP := reviewerP("Org principle", Warn)
	orgP.ID = "p1"
	projP := reviewerP("Project principle", Advise)
	projP.ID = "p1"
	orgBlocks := Organization("fabrikam", []Block{orgP, {Title: "Org plain", Text: "o"}})
	orgBlocks.Lock = Locked
	projBlocks := Project("Mobile app", []Block{projP})
	whole := Stack(Server(Starter()), orgBlocks, projBlocks)
	org := Level{From: From{Level: LevelOrganization}, Resolved: whole[len(Starter()) : len(Starter())+2], Lock: Locked}
	org.From.Name = "fabrikam"
	proj := Level{From: From{Level: LevelProject}, Resolved: whole[len(Starter())+2:]}
	repo := Repository("fabrikam/app", []Block{{Title: "R", Text: "r"}})

	plain := Stack(Server(Starter()), org, proj, repo)
	want := Stack(Server(Starter()), orgBlocks, projBlocks, repo)
	if !reflect.DeepEqual(plain, want) {
		t.Fatalf("resolved levels:\n%+v\nwant the blocks' stack:\n%+v", plain, want)
	}
	if got := plain[len(plain)-1].From.AddedBeforeLock; got != "fabrikam" {
		t.Fatalf("repository block below the lock: added before lock %q", got)
	}

	proj.Overrides = []Override{{Principle: "project:p1", WhenFails: SendBack}} // its own level: ignored
	repo.Overrides = []Override{{Principle: "org:p1", WhenFails: BlockMerge}, {Principle: "project:p1", WhenFails: Warn}}
	got := Stack(Server(Starter()), org, proj, repo)
	o, p := got[len(Starter())], got[len(Starter())+2]
	if o.ID != "org:p1" || o.WhenFails != BlockMerge || o.StricterFrom == nil || o.StricterFrom.Level != LevelRepository {
		t.Errorf("organization's resolved principle: %+v", o)
	}
	if p.ID != "project:p1" || p.WhenFails != Warn || p.StricterFrom == nil || p.StricterFrom.Level != LevelRepository {
		t.Errorf("project's resolved principle: %+v", p)
	}
	if whole[len(Starter())].WhenFails != Warn || whole[len(Starter())].StricterFrom != nil {
		t.Errorf("the resolved rules given were changed: %+v", whole[len(Starter())])
	}
}

// A reviewer of one kind is named reviewer/<kind> (docs/design/kinds,
// "Data"): blocks and references may name it, reviewer still means every
// reviewer, kinds included, and a plain reviewer never reads what names
// only one kind.
func TestKindRoles(t *testing.T) {
	t.Parallel()
	if got := KindRole("  API   Compatibility "); got != "reviewer/api compatibility" {
		t.Fatalf("KindRole: %q", got)
	}
	if KindRole("  ") != "" {
		t.Fatal("an empty kind has a role")
	}
	got := Clean([]Block{{Title: "T", Text: "t", Roles: []string{" Reviewer/Database ", "reviewer/database"}}})
	if !slices.Equal(got[0].Roles, []string{"reviewer/database"}) {
		t.Fatalf("clean: %+v", got[0].Roles)
	}
	if err := Check("x", got); err != nil {
		t.Fatalf("reviewer/database refused: %v", err)
	}
	for _, bad := range []string{"reviewer/", "builder/", "planner/x", "reviewer/" + strings.Repeat("a", 61)} {
		if err := Check("x", []Block{{Title: "T", Text: "t", Roles: []string{bad}}}); err == nil || !strings.Contains(err.Error(), "reviewer/<kind>") {
			t.Errorf("role %q: %v", bad, err)
		}
	}
	rules := Stack(Repository("o/r", []Block{{Title: "a", Text: "a"}, {Title: "r", Text: "r", Roles: []string{"reviewer"}},
		{Title: "d", Text: "d", Roles: []string{"reviewer/database"}}, {Title: "b", Text: "b", Roles: []string{"builder"}}}))
	titles := func(rs []Rule) string {
		s := ""
		for _, r := range rs {
			s += r.Title
		}
		return s
	}
	for role, want := range map[string]string{"reviewer": "ar", "reviewer/database": "ard", "reviewer/security": "ar", "builder": "ab", "builder/database": "ab"} {
		if got := titles(ForRole(rules, role)); got != want {
			t.Errorf("%s: %q, want %q", role, got, want)
		}
	}
	skill := Reference{Kind: KindSkill, Name: "db", Roles: []string{"reviewer/database"}}
	if !skill.ForRole("reviewer/database") || skill.ForRole("reviewer") || skill.ForRole("reviewer/security") {
		t.Fatal("a skill for one kind went to another reviewer")
	}
	if all := (Reference{Kind: KindSkill, Name: "r", Roles: []string{"reviewer"}}); !all.ForRole("reviewer/database") || !all.ForRole("reviewer") {
		t.Fatal("a skill for reviewer must reach every reviewer, each kind included")
	}
}

// builder/<kind> names one kind of work for builders: a task given that kind
// is offered it, and a task given none never is; builder still means all.
func TestBuilderKindRoles(t *testing.T) {
	t.Parallel()
	if got := BuilderKindRole(" Data  Base "); got != "builder/data base" || BuilderKindRole(" ") != "" {
		t.Fatalf("BuilderKindRole: %q", got)
	}
	// A rule naming one kind of builder would be saved and never sent: refused.
	if err := Check("x", []Block{{Title: "T", Text: "t", Roles: []string{"builder/database"}}}); err == nil || !strings.Contains(err.Error(), "skills and documents") {
		t.Fatalf("a rule for builder/database: %v", err)
	}
	if err := Check("x", []Block{{Title: "T", Text: "t", Roles: []string{"builder", "reviewer/database"}}}); err != nil {
		t.Fatalf("builder or reviewer/<kind> rule refused: %v", err)
	}
	db := Reference{Kind: KindSkill, Name: "db", Roles: []string{"builder/database"}}
	all := Reference{Kind: KindSkill, Name: "all", Roles: []string{"builder"}}
	none := Reference{Kind: KindSkill, Name: "none"}
	for _, c := range []struct {
		ref   Reference
		kinds []string
		want  bool
	}{
		{db, nil, false}, {db, []string{"Design"}, false}, {db, []string{"Design", "database"}, true},
		{all, nil, true}, {all, []string{"Design"}, true}, {none, nil, true},
	} {
		if got := c.ref.ForRoles(BuilderRoles(c.kinds)...); got != c.want {
			t.Errorf("%s for kinds %v: %v, want %v", c.ref.Name, c.kinds, got, c.want)
		}
	}
	if db.ForRoles(RoleReviewer) || db.ForRole(RoleBuilder) {
		t.Fatal("a builder/<kind> skill reached a reviewer or a plain builder")
	}
}

// A role that names a kind not in force is refused, with the kinds that are.
func TestCheckKindRoles(t *testing.T) {
	t.Parallel()
	err := CheckKindRoles("Skill x", []string{"builder/databse"}, []string{"Database", "API compatibility"})
	if err == nil || !strings.Contains(err.Error(), "Database, API compatibility") || !strings.Contains(err.Error(), "builder/databse") {
		t.Fatalf("unknown kind: %v", err)
	}
	if err := CheckKindRoles("Skill x", []string{"reviewer/api compatibility", "builder", "planner"}, []string{"Database", "API  Compatibility"}); err != nil {
		t.Fatalf("a kind in force refused: %v", err)
	}
	if err := CheckKindRoles("Skill x", []string{"reviewer/database"}, nil); err == nil || !strings.Contains(err.Error(), "no kind of work is on") {
		t.Fatalf("no kinds: %v", err)
	}
	refs := []Reference{{Title: "Guide", Source: "git", Address: "acme/handbook:doc.md", Roles: []string{"builder/gone"}}}
	if err := CheckReferenceKinds("this level", refs, []string{"Database"}); err == nil || !strings.Contains(err.Error(), "Guide") {
		t.Fatalf("reference: %v", err)
	}
}

// Only references whose roles are new or changed are checked against kinds.
func TestChangedRoleReferences(t *testing.T) {
	t.Parallel()
	a := Reference{Title: "A", Source: "git", Address: "acme/h:a.md", Roles: []string{"builder/db"}}
	b := Reference{Title: "B", Source: "git", Address: "acme/h:b.md"}
	b2 := b
	b2.Roles = []string{"builder/gone"}
	got := ChangedRoleReferences([]Reference{a, b}, []Reference{a, b2})
	if len(got) != 1 || got[0].Title != "B" {
		t.Fatalf("changed: %+v", got)
	}
	if got := ChangedRoleReferences(nil, []Reference{a}); len(got) != 1 {
		t.Fatalf("new: %+v", got)
	}
	if got := ChangedRoleReferences([]Reference{a}, []Reference{a}); len(got) != 0 {
		t.Fatalf("same: %+v", got)
	}
}
