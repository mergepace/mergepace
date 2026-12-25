package web

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Rules for agents at levels, part 3 (#4949): the rules every agent is told
// stack the organization's and project's blocks between the server's and
// the repository's own (docs/design/projects, "Rules for agents add up").

// rulesLevelsApp is connectorApp (the caller's permission on acme/app is
// perm) reading settings at levels from a fakeLevels for acme/app, in
// organization acme and project Mobile app, with the repository's own
// rules set.
func rulesLevelsApp(t *testing.T, perm string) (*Server, *fakeLevels, func(time.Duration)) {
	t.Helper()
	_, app := connectorApp(t, perm)
	fl := &fakeLevels{version: 1}
	var later atomic.Int64
	app.Now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	// The code host names acme (ID 5) as its owner, as saved for the levels.
	app.keepRepoFacts("acme/app", false, 5)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Repo rule", Text: "From the repository."}}
	}); err != nil {
		t.Fatal(err)
	}
	return app, fl, func(d time.Duration) { later.Add(int64(d)) }
}

// setRules sets a level's rules for agents (one block titled title) with
// lock, and drops what this copy keeps, as on the copy that saved them.
func setRules(app *Server, fl *fakeLevels, l **store.StoredLevel, ref levels.Ref, title string, lock levels.Lock) {
	fl.set(l, ref, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: title, Text: "From " + ref.Name + "."}}, Lock: lock})
	app.LevelsChanged()
}

// setWorkspaceRules is setRules for the rules the workspace set on the
// repository, copied from project Mobile app (fakeLevels.setWorkspace):
// where a project's rules were before projects became groups (#327).
func setWorkspaceRules(app *Server, fl *fakeLevels, title string, lock levels.Lock) {
	fl.setWorkspace(levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: title, Text: "From " + levelsProject.Name + "."}}, Lock: lock})
	app.LevelsChanged()
}

// ruleLevels is each rule as "level: title".
func ruleLevels(rules []agentrules.Rule) []string {
	var out []string
	for _, r := range rules {
		out = append(out, r.From.Level+": "+r.Title)
	}
	return out
}

func starterThen(more ...string) []string {
	return append(starterTitles(), more...)
}

// A repository in a project gets the server's, the organization's, the
// project's and its own blocks, in that order, and rules_version changes
// when any of them changes. A lock above marks the blocks below it.
func TestRulesStackOrganizationAndProject(t *testing.T) {
	t.Parallel()
	app, fl, _ := rulesLevelsApp(t, "read")
	app.keepRepoFacts("acme/app", true, 5) // private: a reader gets them all
	ctx := connectorCtx("octo", 1)

	before := app.rulesFor(ctx, "acme/app")
	if got, want := ruleLevels(before.Rules), starterThen("repository: Repo rule"); !slices.Equal(got, want) {
		t.Fatalf("no levels' rules: %v, want %v", got, want)
	}
	setRules(app, fl, &fl.org, levelsOrg, "Org rule", "")
	withOrg := app.rulesFor(ctx, "acme/app")
	setWorkspaceRules(app, fl, "Project rule", "")
	rp := app.rulesFor(ctx, "acme/app")
	want := starterThen("organization: Org rule", "project: Project rule", "repository: Repo rule")
	if got := ruleLevels(rp.Rules); !slices.Equal(got, want) {
		t.Fatalf("rules = %v, want %v", got, want)
	}
	if rp.RulesNote != agentrules.Note {
		t.Errorf("rules_note = %q", rp.RulesNote)
	}
	org := rp.Rules[len(starterTitles())]
	if org.From.Label != "Rules from the workspace" || org.From.ID != levelsOrg.ID {
		t.Errorf("organization's block from = %+v", org.From)
	}
	if rp.RulesVersion != agentrules.Version(rp.Rules, nil) {
		t.Errorf("rules_version %q isn't the hash of the rules sent", rp.RulesVersion)
	}

	versions := []string{before.RulesVersion, withOrg.RulesVersion, rp.RulesVersion}
	setRules(app, fl, &fl.org, levelsOrg, "Org rule, changed", "")
	versions = append(versions, app.rulesFor(ctx, "acme/app").RulesVersion)
	setWorkspaceRules(app, fl, "Project rule, changed", "")
	versions = append(versions, app.rulesFor(ctx, "acme/app").RulesVersion)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Repo rule, changed", Text: "From the repository."}}
	}); err != nil {
		t.Fatal(err)
	}
	versions = append(versions, app.rulesFor(ctx, "acme/app").RulesVersion)
	for i, v := range versions {
		if v == "" || slices.Index(versions, v) != i {
			t.Fatalf("rules_version didn't change with every level: %v", versions)
		}
	}

	// The organization locks rules: the project's and the repository's
	// blocks keep being sent, marked as added before the lock.
	setRules(app, fl, &fl.org, levelsOrg, "Org rule", levels.Locked)
	locked := app.rulesFor(ctx, "acme/app")
	for _, r := range locked.Rules {
		want := ""
		if r.From.Level == agentrules.LevelProject || r.From.Level == agentrules.LevelRepository {
			want = "acme"
		}
		if r.From.AddedBeforeLock != want {
			t.Errorf("%s %q: added before lock %q, want %q", r.From.Level, r.Title, r.From.AddedBeforeLock, want)
		}
	}
	if len(locked.Rules) != len(rp.Rules) {
		t.Errorf("under a lock: %v, want every block kept", ruleLevels(locked.Rules))
	}
}

// On a public repository, a read-level answer carries no organization or
// project blocks, and its rules_version hashes only what it carries; a
// caller with live write there gets them, as everyone does on a private
// one.
func TestRulesPublicReaderGetsNoOrganizationRules(t *testing.T) {
	t.Parallel()
	reader, rfl, _ := rulesLevelsApp(t, "read")
	writer, wfl, _ := rulesLevelsApp(t, "write")
	for _, a := range []struct {
		app *Server
		fl  *fakeLevels
	}{{reader, rfl}, {writer, wfl}} {
		setRules(a.app, a.fl, &a.fl.org, levelsOrg, "Org rule", "")
		setWorkspaceRules(a.app, a.fl, "Project rule", "")
		a.app.keepRepoFacts("acme/app", false, 5)
	}
	ctx := connectorCtx("octo", 1)
	all := starterThen("organization: Org rule", "project: Project rule", "repository: Repo rule")

	rp := reader.rulesFor(ctx, "acme/app")
	if got, want := ruleLevels(rp.Rules), starterThen("repository: Repo rule"); !slices.Equal(got, want) {
		t.Fatalf("public, reader: %v, want only the server's and the repository's", got)
	}
	if rp.RulesVersion != agentrules.Version(rp.Rules, nil) {
		t.Errorf("public, reader: rules_version %q isn't the hash of what it got", rp.RulesVersion)
	}
	// The shared API token or a caller-less read is no writer either.
	if got := ruleLevels(reader.rulesFor(context.Background(), "acme/app").Rules); !slices.Equal(got, starterThen("repository: Repo rule")) {
		t.Errorf("public, no caller: %v", got)
	}
	// The merge check still decides on every block in force.
	if got := ruleLevels(reader.allRulesFor(ctx, "acme/app").Rules); !slices.Equal(got, all) {
		t.Errorf("rules in force: %v, want %v", got, all)
	}

	if got := ruleLevels(writer.rulesFor(ctx, "acme/app").Rules); !slices.Equal(got, all) {
		t.Errorf("public, writer: %v, want %v", got, all)
	}
	reader.keepRepoFacts("acme/app", true, 5)
	private := reader.rulesFor(ctx, "acme/app")
	if got := ruleLevels(private.Rules); !slices.Equal(got, all) {
		t.Errorf("private, reader: %v, want %v", got, all)
	}
	if private.RulesVersion == rp.RulesVersion {
		t.Error("rules_version is the same with and without the organization's and project's blocks")
	}
}

// When the levels can't be read, only the server's rules are listed and the
// note names the levels that weren't read: nothing is dropped silently,
// and the merge check counts the rules as unread.
func TestRulesLevelsUnreadNamed(t *testing.T) {
	t.Parallel()
	app, fl, later := rulesLevelsApp(t, "read")
	app.keepRepoFacts("acme/app", true, 5)
	fl.org = &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
		levels.AgentRules: {Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}}}}}
	fl.setFail(true)
	ctx := connectorCtx("octo", 1)

	rp := app.rulesFor(ctx, "acme/app")
	if got := ruleLevels(rp.Rules); !slices.Equal(got, starterTitles()) {
		t.Fatalf("rules = %v, want only the server's", got)
	}
	if want := agentrules.Note + " " + agentRulesUnread + " " + agentRulesLevelsUnread; rp.RulesNote != want {
		t.Fatalf("rules_note = %q, want %q", rp.RulesNote, want)
	}
	if rp.unlessSent(rp.RulesVersion).RulesUnchanged {
		t.Error("an answer with levels unread was left out as unchanged")
	}
	if rep, err := app.checkPrinciples(ctx, mergeAnswer{Repo: "acme/app"}); err != nil || !rep.Unread {
		t.Errorf("merge check: %+v, %v; want unread", rep, err)
	}

	fl.setFail(false)
	later(time.Minute) // past the wait before the version is read again
	app.keepRepoFacts("acme/app", true, 5)
	if got := ruleLevels(app.rulesFor(ctx, "acme/app").Rules); !slices.Equal(got, starterThen("organization: Org rule", "repository: Repo rule")) {
		t.Fatalf("read again: %v", got)
	}
}

// reviewerPrinciple is a reviewer-checked principle numbered id.
func reviewerPrinciple(id, title, when string) agentrules.Block {
	return agentrules.Block{Title: title, Text: "Say what it means.",
		Principle: agentrules.Principle{ID: id, CheckedBy: agentrules.ByReviewer, WhenFails: when}}
}

// whenFails is each principle in rules as "id: when it fails (level whose
// override made it stricter)".
func whenFails(rules []agentrules.Rule) []string {
	var out []string
	for _, r := range rules {
		if r.ID == "" {
			continue
		}
		by := ""
		if r.StricterFrom != nil {
			by = " (" + r.StricterFrom.Level + ")"
		}
		out = append(out, r.ID+": "+r.WhenFails+by)
	}
	return out
}

// #5019: a repository's stricter overrides tighten a principle from the
// server, the organization and the project, in the rules agents get and in
// the ones the merge check decides on. Without overrides, the rules, their
// order and the lock marks are as before.
func TestRulesRepositoryOverridesTightenEveryLevel(t *testing.T) {
	t.Parallel()
	app, fl, _ := rulesLevelsApp(t, "read")
	app.keepRepoFacts("acme/app", true, 5)
	ctx := connectorCtx("octo", 1)
	app.Settings.Base.AgentRules = append(slices.Clone(app.Settings.Base.AgentRules), reviewerPrinciple("p1", "Server principle", agentrules.Warn))
	fl.set(&fl.org, levelsOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Org principle", agentrules.Warn)}, Lock: levels.Locked})
	fl.setWorkspace(levels.AgentRules, levels.Entry{Value: []agentrules.Block{reviewerPrinciple("p1", "Project principle", agentrules.Advise)}})
	app.LevelsChanged()

	before := app.rulesFor(ctx, "acme/app")
	want := starterThen("server: Server principle", "organization: Org principle", "project: Project principle", "repository: Repo rule")
	if got := ruleLevels(before.Rules); !slices.Equal(got, want) {
		t.Fatalf("rules = %v, want %v", got, want)
	}
	if got, want := whenFails(before.Rules), []string{"server:p1: warn", "org:p1: warn", "project:p1: advise"}; !slices.Equal(got, want) {
		t.Fatalf("no overrides: %v, want %v", got, want)
	}
	for _, r := range before.Rules {
		mark := ""
		if r.From.Level == agentrules.LevelProject || r.From.Level == agentrules.LevelRepository {
			mark = "acme"
		}
		if r.From.AddedBeforeLock != mark {
			t.Errorf("%s %q: added before lock %q, want %q", r.From.Level, r.Title, r.From.AddedBeforeLock, mark)
		}
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.PrincipleOverrides = []agentrules.Override{
			{Principle: "server:p1", WhenFails: agentrules.BlockMerge},
			{Principle: "org:p1", WhenFails: agentrules.SendBack},
			{Principle: "project:p1", WhenFails: agentrules.Warn},
		}
	}); err != nil {
		t.Fatal(err)
	}
	wantStricter := []string{"server:p1: block_merge (repository)", "org:p1: send_back (repository)", "project:p1: warn (repository)"}
	after := app.rulesFor(ctx, "acme/app")
	if got := whenFails(after.Rules); !slices.Equal(got, wantStricter) {
		t.Fatalf("start_info and next_task rules: %v, want %v", got, wantStricter)
	}
	if got := whenFails(app.allRulesFor(ctx, "acme/app").Rules); !slices.Equal(got, wantStricter) {
		t.Fatalf("merge check's rules: %v, want %v", got, wantStricter)
	}
	if after.RulesVersion == before.RulesVersion {
		t.Error("rules_version didn't change with the overrides")
	}
	if got := ruleLevels(after.Rules); !slices.Equal(got, want) {
		t.Errorf("overrides changed the rules sent: %v", got)
	}
}

// #5019: the merge check decides a server principle with the repository's
// stricter "when it fails": a failing Warn principle leaves the verdict,
// with a Block merge override it fails the check. When the repository's
// settings can't be read, its override isn't either: only the server's
// rules, as they are, and the unread note.
func TestPrincipleCheckUsesRepositoryOverride(t *testing.T) {
	t.Parallel()
	app, h, _, _, _ := principleSite(t, nil)
	app.Settings.Base.AgentRules = append(slices.Clone(app.Settings.Base.AgentRules),
		rulePrinciple("p1", "Small pull requests", agentrules.Warn, principles.Check{Kind: principles.MaxLines, Max: 1}))
	app.forgetMerge("acme/app")
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST in_progress  Needs a person: start a reviewer" {
		t.Fatalf("Warn: posted %q", got)
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.PrincipleOverrides = []agentrules.Override{{Principle: "server:p1", WhenFails: agentrules.BlockMerge}}
	}); err != nil {
		t.Fatal(err)
	}
	app.forgetMerge("acme/app")
	run42(t, app)
	if got := lastOf(t, posted(h)); got != "POST completed failure Blocked: fails “Small pull requests”" {
		t.Fatalf("with the override: posted %q", got)
	}

	app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "", errors.New("down") }}
	rp := app.allRulesFor(context.Background(), "acme/app")
	if got, want := ruleLevels(rp.Rules), starterThen("server: Small pull requests"); !slices.Equal(got, want) {
		t.Fatalf("settings unread: %v, want %v", got, want)
	}
	if got := whenFails(rp.Rules); !slices.Equal(got, []string{"server:p1: warn"}) {
		t.Errorf("settings unread: %v, want the server's own", got)
	}
	if rp.RulesNote != agentrules.Note+" "+agentRulesUnread {
		t.Errorf("rules_note = %q", rp.RulesNote)
	}
}

// #5087: Rules › What's on now and Merge safety say where each rule comes
// from, from the levels read: the server, a project or organization (linked
// to that level's Rules tab), the repository itself, with "· only stricter"
// when a level above lets the repository only make its rules stricter.
func TestRulesMarkersFromLevels(t *testing.T) {
	t.Parallel()

	docs, _ := mergerule.Preset("only_docs")
	people, _ := mergerule.Preset("people_approve")
	bots := levels.Entry{Value: []string{"review-bot[bot]"}}
	for _, c := range []struct {
		name  string
		set   func(fl *fakeLevels)
		want  string
		safer string // the trusted reviewers row's marker
	}{
		{"nothing above", func(*fakeLevels) {}, "", ""},
		{"organization", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: docs})
			fl.set(&fl.org, levelsOrg, levels.Reviewers, bots)
		}, "", ""},
		{"set by the workspace", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: docs})
			fl.setWorkspace(levels.Merge, levels.Entry{Value: people})
		}, "", ""},
		{"own, under only stricter", func(fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: docs, Lock: levels.Stricter})
			fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: people})
		}, "Changed here · only stricter", ""},
		{"own", func(fl *fakeLevels) {
			fl.set(&fl.repo, levelsRepo, levels.Reviewers, bots)
			fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: people})
		}, "Changed here", `<span class="ui-pill">Changed here</span>`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, fl, _ := levelsSite(t)
			c.set(fl)
			app.LevelsChanged()
			page := getPage(t, srv.URL)
			i, j := strings.Index(page, `id="rule-lines"`), strings.Index(page, `id="merge-actions"`)
			if i < 0 || j < i {
				t.Fatalf("no What's on now:\n%s", page)
			}
			lines := page[i:j]
			if c.want == "" {
				// Simply the workspace's value: nothing says so (#234).
				if strings.Contains(lines, "Changed here") || strings.Contains(lines, "From ") || strings.Contains(page, `id="rules-differs"`) {
					t.Fatalf("lines say where they come from:\n%s", lines)
				}
			} else if n, rows := strings.Count(lines, `class="ui-row-line">`+c.want), strings.Count(lines, `class="ui-row"`); n == 0 || n != rows {
				t.Fatalf("%d of %d lines say %q:\n%s", n, rows, c.want, lines)
			}
			k := strings.Index(page, `Trusted reviewer accounts</span>`)
			if k < 0 || !strings.Contains(page[k:k+300], c.safer) || c.safer == "" && strings.Contains(page[k:k+300], "ui-pill") {
				t.Fatalf("trusted reviewers row lacks %q:\n%s", c.safer, page[max(k, 0):])
			}
			if !strings.Contains(page, `href="/r/acme/app/rules/merge">Change who may merge</a>`) {
				t.Fatal("Change who may merge isn't offered")
			}
		})
	}
}

// #5087: rules locked by the organization (locked_at_org) or by the server
// (locked_by_server) show as text with who can unlock, and neither Change
// who may merge nor Advanced rules is offered, to admins and to others; a
// pick sent anyway is refused and nothing is saved.
func TestRulesLockedAbove(t *testing.T) {
	t.Parallel()

	docs, _ := mergerule.Preset("only_docs")
	people, _ := mergerule.Preset("people_approve")
	for _, c := range []struct {
		name, text string
		lock       func(app *Server, fl *fakeLevels)
	}{
		{"organization", "Set by the workspace. Only workspace admins can change this.", func(_ *Server, fl *fakeLevels) {
			fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: people, Lock: levels.Locked})
		}},
		{"server", "Fixed on this server. Whoever runs Mergepace can change it.", func(app *Server, _ *fakeLevels) {
			app.Config.Lock = config.Lock{Merge: config.MergeLock{Mode: config.LockLocked}}
			app.Settings.Base.Merge = people
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, fl, _ := levelsSite(t)
			fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: docs})
			c.lock(app, fl)
			app.LevelsChanged()
			page := getPage(t, srv.URL)
			if !strings.Contains(page, c.text) || strings.Contains(page, `href="/r/acme/app/rules/merge">Change who may merge</a>`) ||
				strings.Contains(page, `id="advanced-rules"`) || (!strings.Contains(page, ">Set by the workspace</a>") && !strings.Contains(page, "· Fixed on this server<")) {
				t.Fatalf("locked Rules:\n%s", page)
			}
			if c.name == "organization" && (!strings.Contains(page, "rules are kept but don&#39;t apply while the workspace locks them") ||
				!strings.Contains(page, `<span class="ui-pill">1 person approves</span>`) || !strings.Contains(page, "Waits for you to approve")) {
				t.Fatalf("Rules doesn't show the locked rules, or the kept note:\n%s", page)
			}
			_, change := get(t, noFollow(), srv.URL+"/r/acme/app/rules/merge")
			if !strings.Contains(change, c.text) || !strings.Contains(change, `<fieldset class="answer-list" disabled>`) || strings.Contains(change, `id="pick-selected"`) {
				t.Fatalf("Change who may merge, locked:\n%s", change)
			}
			// Without permission to change: the same sentence, nothing to press.
			req := httptest.NewRequest(http.MethodGet, "/r/acme/app/rules", nil)
			if f := app.mergeFormFor(req, "acme/app", false); f.Answers.LockText != html.UnescapeString(c.text) || f.Answers.CanEdit {
				t.Fatalf("read-only: %q, can edit %v", f.Answers.LockText, f.Answers.CanEdit)
			}
			before := len(fl.savesMade())
			resp, b := pickChange(t, noFollow(), srv.URL, "tests_pass", rulesVersionOn(t, page))
			if resp.StatusCode == http.StatusSeeOther || len(fl.savesMade()) != before || !strings.Contains(b, "Nothing was saved") {
				t.Fatalf("pick under the lock: %d, %d saves\n%s", resp.StatusCode, len(fl.savesMade())-before, b)
			}
		})
	}
}

// #5087 (stricter_refused): under an organization that lets its
// repositories only make the merge rules stricter, a looser answer on
// Change who may merge is refused with the save check's sentences, the
// answer marked (aria-invalid, aria-describedby, focus) and nothing saved;
// a stricter answer saves.
func TestChangeMergeOnlyStricterRefused(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	docs, _ := mergerule.Preset("only_docs")
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: docs, Lock: levels.Stricter})
	app.LevelsChanged()
	page := getPage(t, srv.URL)
	if !strings.Contains(page, `May only be made stricter`) {
		t.Fatalf("no only-stricter marker:\n%s", page)
	}
	v := rulesVersionOn(t, page)
	before := len(fl.savesMade())
	resp, b := pickChange(t, noFollow(), srv.URL, "tests_pass", v)
	for _, want := range []string{
		htmlText("These rules can't be saved: workspace acme lets its repositories only make the merge rules stricter."),
		"Looser: question 1",
		htmlText(`or ask an admin of the workspace to change its rules.`),
		`value="answer:tests_pass" aria-invalid="true" aria-describedby="answers-refused" autofocus data-focus`,
		`<div id="answers-refused">`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("refusal lacks %q", want)
		}
	}
	if resp.StatusCode != http.StatusConflict || len(fl.savesMade()) != before {
		t.Fatalf("looser answer: %d, %d saves\n%s", resp.StatusCode, len(fl.savesMade())-before, b)
	}
	if strings.Count(b, `aria-invalid="true"`) != 1 {
		t.Errorf("more than the refused answer is marked:\n%s", b)
	}
	// A stricter answer is no looser than the organization's: it saves.
	if resp, b := pickChange(t, noFollow(), srv.URL, "people_approve", v); resp.StatusCode != http.StatusSeeOther || len(fl.savesMade()) == before {
		t.Fatalf("stricter answer: %d\n%s", resp.StatusCode, b)
	}
}

// #5087: hand-written rules under an "only stricter" organization save,
// and Customize then says where the organization's rules decide, with the
// lines that may be looser; the merge decision still follows the
// organization's floor, so the save never makes merging looser than it.
func TestCustomizeUnderOnlyStricter(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	floor := mergerule.Policy{Rules: []mergerule.Rule{
		{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		{Name: "Web", When: mergerule.Cond{Touches: []string{"web/**"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 1}},
	}, Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}}
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: floor, Lock: levels.Stricter})
	app.LevelsChanged()
	c := noFollow()
	v := customizeFields(t, customizePage(t, c, srv.URL))
	n := v.Get("n")
	v.Set("r"+n+"_then", mergerule.AgentMerges) // the Web line: the agent merges it
	resp, b := postCustomize(t, c, srv.URL, v, "save")
	if resp.StatusCode == http.StatusConflict && strings.Contains(b, "Use it") {
		resp, b = postCustomize(t, c, srv.URL, customizeFields(t, b), "save")
	}
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, b)
	}
	_, saved := get(t, c, srv.URL+"/r/acme/app/rules/customize?saved=1")
	if !strings.Contains(saved, "Saved. Where these rules are looser, workspace acme&#39;s rules decide.") || !strings.Contains(saved, "(may be looser).") {
		t.Fatalf("saved page lacks the floor's notes:\n%s", saved)
	}
	app.LevelsChanged()
	code, out := canMerge(t, srv.URL, 42) // changes web/app.ts, tests pass
	if code != http.StatusOK || out["allowed"] != false || outcomeKind(out) != mergerule.People || !strings.Contains(str(out["why"]), "workspace acme") {
		t.Fatalf("decision after the save: %d %v, want 1 person from the workspace", code, out)
	}
}

// #5087: with the server's minimum on, Customize says failing tests block
// every merge whatever the order of the lines; with lock.merge open, the
// notice says only that the tests line moves up on Save.
func TestCustomizeServerMinimumComesFirst(t *testing.T) {
	t.Parallel()

	const first = "Failing tests still block every merge: this server&#39;s minimum comes first."
	for _, c := range []struct {
		name string
		lock config.Lock
		want bool
	}{
		{"minimum on", config.DefaultLock(), true},
		{"open", config.Lock{Merge: config.MergeLock{Mode: config.LockOpen}}, false},
	} {
		srv, app, _ := mergeSite(t)
		app.Config.Lock = c.lock
		saveLines(t, app, mergerule.Policy{Rules: []mergerule.Rule{
			{Name: "Risky files", When: mergerule.Cond{Touches: []string{"auth/**"}}, Then: mergerule.Outcome{Kind: mergerule.People, People: 1}},
			{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}},
		}, Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 1}})
		b := customizePage(t, noFollow(), srv.URL)
		if got := strings.Contains(b, first); got != c.want || !strings.Contains(b, "wasn&#39;t your first rule. It goes to the top when you save") {
			t.Errorf("%s: minimum's notice %v, want %v\n%s", c.name, got, c.want, b)
		}
	}
	v := &customizeView{ServerFirst: true}
	if got := v.TestsNote(); !strings.HasSuffix(got, html.UnescapeString(first)) || !strings.HasPrefix(got, "Your rules don't start with") {
		t.Errorf("without Save: %q", got)
	}
}

// #5087: while the levels above can't be read, What's on now and Merge
// safety show no marker rather than a wrong one, and a save is refused
// (fail closed).
func TestMergeHoldUnread(t *testing.T) {
	t.Parallel()
	h := mergeHold{levels: true, unread: true}
	if m := h.marker("acme/app", true); m != nil {
		t.Errorf("marker %+v, want none", m)
	}
	if _, ok := h.safetyMarker("acme/app", levels.Reviewers); ok {
		t.Error("a Merge safety marker while unread")
	}
	_, app := connectorApp(t, "admin")
	if _, p := h.check(app, mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}); p == nil || p.code != http.StatusServiceUnavailable || !strings.Contains(p.detail, "Nothing changed") {
		t.Errorf("save while unread: %+v", p)
	}
	f := mergeForm{Repo: "acme/app", Custom: true, hold: h}
	for k, r := range f.safetyRows() {
		if r.Pill != nil {
			t.Errorf("%s: pill %+v while unread", k, r.Pill)
		}
	}
}

// #5235: "Needs no tests" is saved under the same "only stricter" check as
// Change who may merge: a repository whose own rules are looser than an
// organization's floor gets the refusal (which level, what to pick), with
// nothing saved, not a "Saved" for a value that has no effect.
func TestNoTestsUnderOnlyStricterRefused(t *testing.T) {
	t.Parallel()

	srv, app, _, fl, _ := levelsSite(t)
	app.pickerHost = noTestsTree()
	fl.set(&fl.org, levelsOrg, levels.Merge, levels.Entry{Value: answersRules(mergerule.MergeOnlyDocs), Lock: levels.Stricter})
	fl.set(&fl.repo, levelsRepo, levels.Merge, levels.Entry{Value: answersRules(mergerule.MergeEverything)})
	app.LevelsChanged()
	resp, body := noTestsSend(t, noFollow(), srv.URL, noTestsAdd, nil, "docs/**")
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "These rules can&#39;t be saved: workspace acme lets") || !strings.Contains(body, "only make the merge rules stricter.") {
		t.Fatalf("add: %d, want the refusal:\n%s", resp.StatusCode, body)
	}
	if p, _ := fl.repo.Level.Settings[levels.Merge].Value.(mergerule.Policy); len(p.NeedsNoTests) != 0 {
		t.Fatalf("saved %v despite the refusal", p.NeedsNoTests)
	}
}

// #5357: the organization's and project's rules for agents go to a
// repository only while the code host names, on this answer, the owner
// they were saved for (levelsOwnerStill, the check references use too).
// Once it names another owner, or its owner can't be read, their blocks
// are left out (fail closed), the note says why, and the merge check holds
// rather than deciding on fewer principles. The owner comes from the
// visibility answer kept: no code host read is added per answer.
func TestRulesFromAboveHeldWhileRepositoryMoved(t *testing.T) {
	t.Parallel()
	app, fl, _ := rulesLevelsApp(t, "read")
	setRules(app, fl, &fl.org, levelsOrg, "Org rule", "")
	setWorkspaceRules(app, fl, "Project rule", "")
	var reads atomic.Int64
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		githubtest.Routes{}.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	ctx := connectorCtx("octo", 1)
	all := starterThen("organization: Org rule", "project: Project rule", "repository: Repo rule")
	held := starterThen("repository: Repo rule")
	moved := "Rules from the workspace of acme aren't sent: this repository moved. They come back once Mergepace has seen the move."

	// Still acme's (ID 5, as saved): every block, as before.
	app.keepRepoFacts("acme/app", true, 5)
	for range 3 {
		rp := app.rulesFor(ctx, "acme/app")
		if got := ruleLevels(rp.Rules); !slices.Equal(got, all) || rp.RulesNote != agentrules.Note {
			t.Fatalf("owner unchanged: %v, %q; want %v", got, rp.RulesNote, all)
		}
		if got := ruleLevels(app.allRulesFor(ctx, "acme/app").Rules); !slices.Equal(got, all) {
			t.Fatalf("owner unchanged, in force: %v", got)
		}
	}
	if rep, err := app.checkPrinciples(ctx, mergeAnswer{Repo: "acme/app"}); err != nil || rep.Unread {
		t.Fatalf("merge check, owner unchanged: %+v, %v", rep, err)
	}

	for _, c := range []struct {
		name string
		set  func()
	}{
		{"moved to another owner", func() { app.keepRepoFacts("acme/app", true, 6) }},
		{"owner can't be read", func() { app.forgetVisibility("acme/app") }},
	} {
		c.set()
		rp := app.rulesFor(ctx, "acme/app")
		if got := ruleLevels(rp.Rules); !slices.Equal(got, held) {
			t.Errorf("%s: %v, want none of acme's", c.name, got)
		}
		if want := agentrules.Note + " " + moved; rp.RulesNote != want {
			t.Errorf("%s: rules_note = %q, want %q", c.name, rp.RulesNote, want)
		}
		if rp.RulesVersion != agentrules.Version(rp.Rules, nil) {
			t.Errorf("%s: rules_version isn't the hash of what was sent", c.name)
		}
		if got := ruleLevels(app.allRulesFor(ctx, "acme/app").Rules); !slices.Equal(got, held) {
			t.Errorf("%s: in force: %v", c.name, got)
		}
		if rep, err := app.checkPrinciples(ctx, mergeAnswer{Repo: "acme/app"}); err != nil || !rep.Unread {
			t.Errorf("%s: merge check %+v, %v; want held as unread", c.name, rep, err)
		}
	}

	// Back with acme: sent again.
	app.keepRepoFacts("acme/app", true, 5)
	if got := ruleLevels(app.rulesFor(ctx, "acme/app").Rules); !slices.Equal(got, all) {
		t.Errorf("back with acme: %v", got)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("the code host was called %d times, want none beyond the kept answer", n)
	}
}
