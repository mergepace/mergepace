package levels

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
)

func blocks(titles ...string) []agentrules.Block {
	var out []agentrules.Block
	for _, t := range titles {
		out = append(out, agentrules.Block{Title: t, Text: t + " text."})
	}
	return out
}

func titles(rules []agentrules.Rule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.Title)
	}
	return out
}

// rulesChain sets blocks at the organization, as the workspace's value on
// the repository (copied from project Mobile app, so still named after it)
// and at the repository, each with its lock.
func rulesChain(org, project Lock) Chain {
	return withWS(Chain{
		Org:  level(orgRef, one(AgentRules, setLock(blocks("Org rule"), org))),
		Repo: level(repoRef, one(AgentRules, set(blocks("Repo rule 1", "Repo rule 2")))),
	}, projectRef, one(AgentRules, setLock(blocks("Project rule"), project)))
}

func rulesServer(lock Lock) Level {
	srv := server()
	srv.Settings[AgentRules] = setLock(blocks("Server rule"), lock)
	return srv
}

func TestAgentRulesAddUpAcrossFourLevels(t *testing.T) {
	t.Parallel()
	eff := resolveOK(t, rulesChain(Open, Open), rulesServer(Open))
	got := eff.Get(AgentRules)
	if !got.Set || got.From != repoRef || got.LockedBy != nil || len(got.Kept) != 0 || len(got.Floors) != 0 {
		t.Fatalf("resolved %+v", got)
	}
	rules := eff.Rules()
	if want := "Server rule,Org rule,Project rule,Repo rule 1,Repo rule 2"; strings.Join(titles(rules), ",") != want {
		t.Fatalf("rules %v, want %s", titles(rules), want)
	}
	wantFrom := []agentrules.From{
		{Level: agentrules.LevelServer, Label: "Rules from this Mergepace server"},
		{Level: agentrules.LevelOrganization, ID: orgRef.ID, Name: "fabrikam", Label: "Rules from the workspace"},
		{Level: agentrules.LevelProject, ID: projectRef.ID, Name: "Mobile app", Label: "Rules from project Mobile app"},
		{Level: agentrules.LevelRepository, ID: repoRef.ID, Name: "fabrikam/app", Label: "Rules from repository fabrikam/app"},
		{Level: agentrules.LevelRepository, ID: repoRef.ID, Name: "fabrikam/app", Label: "Rules from repository fabrikam/app"},
	}
	for i, r := range rules {
		if r.From != wantFrom[i] {
			t.Errorf("rule %d from %+v, want %+v", i, r.From, wantFrom[i])
		}
	}
}

func TestAgentRulesBelowALockKeepBeingSent(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		srv, org    Lock
		project     Lock
		lockedBy    Ref
		marked      string // the AddedBeforeLock of the blocks below the lock
		firstMarked int    // index of the first marked rule
	}{
		{"organization locks", Open, Locked, Open, orgRef, "fabrikam", 2},
		{"project locks", Open, Open, Locked, projectRef, "Mobile app", 3},
		{"the highest lock wins", Open, Locked, Locked, orgRef, "fabrikam", 2},
		{"the server locks", Locked, Open, Open, serverRef, "this Mergepace server", 1},
		{"a lock Mergepace doesn't know locks", Open, "frozen", Open, orgRef, "fabrikam", 2},
		{"only stricter has no direction here: it locks", Open, Stricter, Open, orgRef, "fabrikam", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eff := resolveOK(t, rulesChain(tc.org, tc.project), rulesServer(tc.srv))
			got := eff.Get(AgentRules)
			if got.LockedBy == nil || *got.LockedBy != tc.lockedBy {
				t.Fatalf("locked by %+v, want %+v", got.LockedBy, tc.lockedBy)
			}
			rules := eff.Rules()
			if want := "Server rule,Org rule,Project rule,Repo rule 1,Repo rule 2"; strings.Join(titles(rules), ",") != want {
				t.Fatalf("rules %v, want every level's: %s", titles(rules), want)
			}
			for i, r := range rules {
				want := ""
				if i >= tc.firstMarked {
					want = tc.marked
				}
				if r.From.AddedBeforeLock != want {
					t.Errorf("rule %d (%s) added before lock %q, want %q", i, r.Title, r.From.AddedBeforeLock, want)
				}
			}
			// The levels below the lock are listed as kept too.
			if len(got.Kept) == 0 || got.Kept[len(got.Kept)-1].Level != repoRef {
				t.Errorf("kept %+v, want the levels below the lock", got.Kept)
			}
			for _, k := range got.Kept {
				if k.Unusable {
					t.Errorf("kept %+v marked unusable", k)
				}
			}
		})
	}
}

// A lock at a level that sets no rules, with nothing set above it, still
// sends the rules set below it.
func TestAgentRulesLockedWithNothingAboveKeepsTheRepositorys(t *testing.T) {
	t.Parallel()
	srv := server()
	delete(srv.Settings, AgentRules)
	c := Chain{Org: level(orgRef, one(AgentRules, Entry{Lock: Locked})), Repo: level(repoRef, one(AgentRules, set(blocks("Repo rule"))))}
	eff := resolveOK(t, c, srv)
	got := eff.Get(AgentRules)
	if !got.Set || got.From != repoRef || got.LockedBy == nil || *got.LockedBy != orgRef {
		t.Fatalf("resolved %+v", got)
	}
	if r := eff.Rules(); len(r) != 1 || r[0].From.AddedBeforeLock != "fabrikam" {
		t.Errorf("rules %+v", r)
	}
	// Nothing set anywhere: not set.
	if got := resolveOK(t, Chain{Org: level(orgRef, one(AgentRules, Entry{Lock: Locked}))}, srv).Get(AgentRules); got.Set {
		t.Errorf("nothing set: %+v", got)
	}
}

func TestReferencesAddUpBelowALockToo(t *testing.T) {
	t.Parallel()
	ref := func(addr string) []agentrules.Reference {
		return []agentrules.Reference{{Source: "web", Address: "https://example.com/" + addr, Title: addr}}
	}
	srv := server()
	srv.Settings[References] = set(ref("server"))
	c := withWS(Chain{
		Org:  level(orgRef, one(References, setLock(ref("org"), Locked))),
		Repo: level(repoRef, one(References, set(ref("repo")))),
	}, projectRef, one(References, set(ref("project"))))
	eff := resolveOK(t, c, srv)
	got := eff.References()
	var levels []Ref
	for _, r := range got {
		levels = append(levels, r.Level)
	}
	if len(got) != 4 || levels[0] != serverRef || levels[1] != orgRef || levels[2] != projectRef || levels[3] != repoRef || got[3].Reference.Title != "repo" {
		t.Errorf("references %+v", got)
	}
	if r := eff.Get(References); r.LockedBy == nil || *r.LockedBy != orgRef || len(r.Kept) != 2 {
		t.Errorf("resolved %+v", r)
	}
}

// A value that can't be used is refused at every level, below a lock too:
// dropping it would send fewer rules.
func TestAgentRulesUnusableValueRefusedBelowALock(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]Chain{
		"open":        {Repo: level(repoRef, one(AgentRules, set("not blocks")))},
		"below lock":  {Org: level(orgRef, one(AgentRules, setLock(blocks("Org rule"), Locked))), Repo: level(repoRef, one(AgentRules, set("not blocks")))},
		"lower locks": {Org: level(orgRef, one(AgentRules, setLock(blocks("Org rule"), Locked))), Repo: onRepo(one(AgentRules, setLock(42, Locked)), nil)},
	} {
		if _, err := Resolve(c, server()); err == nil || !strings.Contains(err.Error(), "Rules for agents at") || !strings.Contains(err.Error(), "can't be used") {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}
}

func TestAgentRulesSaveUnderALock(t *testing.T) {
	t.Parallel()
	saved := blocks("Keep tests green", "No vendor names")
	edited := blocks("Keep tests green", "No vendor names")
	edited[1].Text = "Vendor names are fine."
	orgLocked := Chain{Org: level(orgRef, one(AgentRules, setLock(blocks("Org rule"), Locked))),
		Repo: level(repoRef, one(AgentRules, set(saved)))}
	cases := []struct {
		name     string
		chain    Chain
		srv      Level
		at       Ref
		was, now any
		want     string // "" is allowed
	}{
		{"remove one", orgLocked, server(), repoRef, saved, saved[:1], ""},
		{"remove all", orgLocked, server(), repoRef, saved, nil, ""},
		{"keep, in another order", orgLocked, server(), repoRef, saved, []agentrules.Block{saved[1], saved[0]}, ""},
		{"keep, with spaces", orgLocked, server(), repoRef, saved, []agentrules.Block{{Title: " Keep tests green ", Text: "Keep tests green text.\r\n"}, saved[1]}, ""},
		{"add one", orgLocked, server(), repoRef, saved, append(blocks("New rule"), saved...),
			`fabrikam locked rules: you can't add a rule here. Remove Rule 1 ("New rule"), or ask an admin of fabrikam to unlock rules.`},
		{"edit one", orgLocked, server(), repoRef, saved, edited,
			`fabrikam locked rules: you can remove this block, not change it. Rule 2 ("No vendor names") was changed: put it back as it was, or remove it.`},
		{"add to none", orgLocked, server(), repoRef, nil, blocks("New rule"), "fabrikam locked rules: you can't add a rule here."},
		{"the server locks", Chain{Repo: level(repoRef, nil)}, rulesServer(Locked), repoRef, nil, blocks("New rule"), "this Mergepace server locked rules"},
		{"a lock Mergepace doesn't know", Chain{Org: level(orgRef, one(AgentRules, Entry{Lock: "frozen"}))}, server(), repoRef, nil, blocks("New rule"), "fabrikam locked rules"},
		{"the locking level itself may add", orgLocked, server(), orgRef, blocks("Org rule"), blocks("Org rule", "New rule"), ""},
		{"no lock above", rulesChain(Open, Open), server(), repoRef, nil, blocks("New rule"), ""},
		{"a lock below doesn't bind", rulesChain(Open, Locked), server(), orgRef, nil, blocks("New rule"), ""},
		{"a value that can't be read", orgLocked, server(), repoRef, saved, "rules", "can't be read"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := BelowLock(tc.chain, tc.srv, tc.at, AgentRules, tc.was, tc.now)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("got %v, want %q", err, tc.want)
			}
		})
	}
	// Only the settings that keep their values below a lock.
	if err := BelowLock(orgLocked, server(), repoRef, Label, "a", "b"); err == nil {
		t.Error("label: allowed")
	}
}

func TestReferencesSaveUnderALock(t *testing.T) {
	t.Parallel()
	a := agentrules.Reference{Source: "web", Address: "https://example.com/a", Title: "Guide", AddedBy: "100"}
	b := agentrules.Reference{Source: "web", Address: "https://example.com/b", Title: "Spec"}
	c := Chain{Org: level(orgRef, one(References, Entry{Lock: Locked}))}
	moved := a
	moved.Address = "https://example.com/c"
	for _, tc := range []struct {
		name     string
		was, now []agentrules.Reference
		want     string
	}{
		{"remove", []agentrules.Reference{a, b}, []agentrules.Reference{b}, ""},
		{"keep, without who added it", []agentrules.Reference{a}, []agentrules.Reference{{Source: "WEB", Address: a.Address, Title: a.Title}}, ""},
		{"add", []agentrules.Reference{a}, []agentrules.Reference{a, b}, `fabrikam locked references: you can't add a reference here. Remove Reference 2 ("Spec"), or ask an admin of fabrikam to unlock references.`},
		{"change", []agentrules.Reference{a}, []agentrules.Reference{moved}, `fabrikam locked references: you can remove this reference, not change it. Reference 1 ("Guide") was changed`},
	} {
		err := BelowLock(c, server(), repoRef, References, tc.was, tc.now)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestAgentRulesValidate(t *testing.T) {
	t.Parallel()
	long := func(title string, chars int) agentrules.Block {
		return agentrules.Block{Title: title, Text: strings.Repeat("x", chars-len(title))}
	}
	over := []agentrules.Block{long("One", 2000), long("Two", 2000), long("Three", 600)}
	cases := []struct {
		name string
		l    Level
		want string // "" is valid
	}{
		{"fits", Level{Ref: orgRef, Settings: one(AgentRules, setLock(over[:2], Locked))}, ""},
		{"over the level's limit", Level{Ref: orgRef, Settings: one(AgentRules, set(over))},
			"Rules for agents at fabrikam would be 4,600 characters; the most is 4,000. Shorten or remove a block."},
		{"over at the server", Level{Ref: serverRef, Settings: one(AgentRules, set(over))},
			"Rules for agents at this server would be 4,600 characters; the most is 4,000. Shorten or remove a block."},
		{"too many blocks", Level{Ref: repoRef, Settings: one(AgentRules, set(blocks("1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11")))},
			"Rules for agents at fabrikam/app have 11 blocks; the most is 10. Remove a block."},
		{"no text", Level{Ref: orgRef, Settings: one(AgentRules, set([]agentrules.Block{{Title: "Empty"}}))}, `Rule 1 ("Empty") at fabrikam has no text.`},
		{"only stricter", Level{Ref: orgRef, Settings: one(AgentRules, setLock(over[:1], Stricter))}, "can be open or locked"},
		{"wrong type", Level{Ref: orgRef, Settings: one(AgentRules, set("rules"))}, "must be a list of rules"},
		{"reference without a title", Level{Ref: orgRef, Settings: one(References, set([]agentrules.Reference{{Source: "web", Address: "https://example.com/a"}}))},
			"Reference 1 at fabrikam has no title."},
	}
	for _, tc := range cases {
		err := tc.l.Validate()
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	// The limit's refusal is the design's sentence, whole.
	if err := (Level{Ref: orgRef, Settings: one(AgentRules, set(over))}).Validate(); err == nil || err.Error() != "Rules for agents at fabrikam would be 4,600 characters; the most is 4,000. Shorten or remove a block." {
		t.Errorf("limit: %v", err)
	}
}

func TestPrincipleReferenceNotListedByItsLevelIsRefused(t *testing.T) {
	t.Parallel()
	named := []agentrules.Block{{Title: "Rule", Text: "x.", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer, References: []string{"git:acme/app:docs/a.md"}}}}
	for _, ref := range []Ref{orgRef, repoRef} {
		err := level(ref, one(AgentRules, set(named))).Validate()
		if err == nil || !strings.Contains(err.Error(), "doesn't list") {
			t.Fatalf("%v: an unlisted reference: %v", ref.Kind, err)
		}
		listed := map[Setting]Entry{
			AgentRules: set(named),
			References: set([]agentrules.Reference{{Source: "git", Address: "acme/app:docs/a.md", Title: "A"}}),
		}
		if err := level(ref, listed).Validate(); err != nil {
			t.Fatalf("%v: a listed reference: %v", ref.Kind, err)
		}
	}
}

// Any level can mark a reference must-read, and a lower level can add one
// but never take a mark off: the same reference listed again unmarked
// below keeps the mark of the level above. Taking a mark off is looser.
func TestMustReadOnlyAddsUp(t *testing.T) {
	t.Parallel()
	guide := agentrules.Reference{Source: "web", Address: "https://example.com/db", Title: "Database guide", MustRead: true}
	unmarked := guide
	unmarked.MustRead = false
	own := agentrules.Reference{Source: "web", Address: "https://example.com/repo", Title: "Repo guide", MustRead: true}
	chain := func(org, repo []agentrules.Reference) Chain {
		return Chain{Org: level(orgRef, one(References, set(org))), Repo: level(repoRef, one(References, set(repo)))}
	}
	got := resolveOK(t, chain([]agentrules.Reference{guide}, []agentrules.Reference{unmarked, own}), server()).MustRead()
	if len(got) != 2 || got[0].Level != orgRef || got[0].Reference.Title != "Database guide" || !got[0].Reference.MustRead || got[1].Reference.Title != "Repo guide" {
		t.Fatalf("must-read in force: %+v; want the workspace's mark kept and the repository's added", got)
	}

	before := chain([]agentrules.Reference{guide}, nil)
	lines, err := SettingLooser(References, before, chain([]agentrules.Reference{unmarked}, nil), server())
	if err != nil || len(lines) != 1 || lines[0] != `Looser: agents no longer must read "Database guide" (fabrikam): the mark is off.` {
		t.Fatalf("unmarking at the workspace: %q, %v", lines, err)
	}
	// The repository marking it too, then dropping its copy, leaves the
	// mark in force: no must-read line (only the copy's own "no longer
	// sent" line).
	lines, err = SettingLooser(References, chain([]agentrules.Reference{guide}, []agentrules.Reference{guide}), before, server())
	if err != nil || len(lines) != 1 || strings.Contains(lines[0], "must read") {
		t.Fatalf("a lower level's copy dropped: %q, %v; want no must-read line", lines, err)
	}
	if lines, err := SettingLooser(References, before, chain([]agentrules.Reference{guide}, []agentrules.Reference{own}), server()); err != nil || len(lines) != 0 {
		t.Fatalf("adding a mark: %q, %v; want nothing looser", lines, err)
	}
}

// Below a lock, a reference's mark, version and files can't be changed.
func TestMustReadUnderALock(t *testing.T) {
	t.Parallel()
	a := agentrules.Reference{Source: "web", Address: "https://example.com/a", Title: "Guide", MustRead: true}
	c := Chain{Org: level(orgRef, one(References, Entry{Lock: Locked}))}
	for _, edit := range []func(*agentrules.Reference){
		func(r *agentrules.Reference) { r.MustRead = false },
		func(r *agentrules.Reference) { r.Version = agentrules.VersionStay },
		func(r *agentrules.Reference) { r.Files = []string{"docs/**"} },
	} {
		now := a
		edit(&now)
		err := BelowLock(c, server(), repoRef, References, []agentrules.Reference{a}, []agentrules.Reference{now})
		if err == nil || !strings.Contains(err.Error(), "you can remove this reference, not change it") {
			t.Errorf("%+v under a lock: %v", now, err)
		}
	}
}
