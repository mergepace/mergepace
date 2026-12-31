package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// skillsDB is refsDB that also keeps skill reviews, as store.DB does: one
// open per level and skill name, newest first.
type skillsDB struct {
	*refsDB
	mu      sync.Mutex
	next    int64
	open    []store.SkillReview
	decided []skillDecided
}

// skillDecided is one DecideSkillReview that closed a review: the review,
// how, and the level whose audit it went in.
type skillDecided struct {
	review   store.SkillReview
	decision string
	level    levels.Ref
}

func (f *skillsDB) AskSkillReview(_ context.Context, r store.SkillReview) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = slices.DeleteFunc(f.open, func(x store.SkillReview) bool {
		return x.Level == r.Level && x.At == r.At && x.Name == r.Name
	})
	f.next++
	r.ID = f.next
	f.open = append([]store.SkillReview{r}, f.open...)
	return nil
}

func (f *skillsDB) SkillReviews(_ context.Context, level, at string) ([]store.SkillReview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.SkillReview
	for _, r := range f.open {
		if r.Level == level && r.At == strings.ToLower(at) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f *skillsDB) DecideSkillReview(_ context.Context, level, at string, id int64, decision string, by store.Who, levelRef levels.Ref, _ time.Time) (store.SkillReview, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := slices.IndexFunc(f.open, func(x store.SkillReview) bool { return x.ID == id && x.Level == level && x.At == at })
	if i < 0 || by.Login == "" {
		return store.SkillReview{}, false, nil
	}
	r := f.open[i]
	f.open = slices.Delete(f.open, i, i+1)
	f.decided = append(f.decided, skillDecided{r, decision, levelRef})
	return r, true, nil
}

func (f *skillsDB) reviews() ([]store.SkillReview, []skillDecided) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.open), slices.Clone(f.decided)
}

var refSkill = agentrules.Reference{Source: "git", Address: "acme/skills:debugging", Title: "debugging", Kind: agentrules.KindSkill,
	Name: "debugging", When: "Before fixing any bug", Roles: []string{"builder"}}

// A save of a level's references asks for a review of each skill it adds
// (renamed counts as added) and each whose when or roles change; a
// document, a removed skill and a skill whose title alone changed ask for
// none.
func TestSkillChanges(t *testing.T) {
	t.Parallel()
	other := refSkill
	other.Address, other.Name, other.Title = "acme/skills:review", "review", "review"
	when := refSkill
	when.When = "Before any fix"
	roles := refSkill
	roles.Roles = []string{"builder", "reviewer"}
	retitled := refSkill
	retitled.Title = "Debugging"
	renamed := refSkill
	renamed.Name = "debug"
	cases := []struct {
		name      string
		was, next []agentrules.Reference
		want      []string // name:change
	}{
		{"a skill added", []agentrules.Reference{refHandbook}, []agentrules.Reference{refHandbook, refSkill}, []string{"debugging:added"}},
		{"a document added", nil, []agentrules.Reference{refHandbook}, nil},
		{"when changed", []agentrules.Reference{refSkill, other}, []agentrules.Reference{when, other}, []string{"debugging:changed"}},
		{"roles changed", []agentrules.Reference{refSkill}, []agentrules.Reference{roles}, []string{"debugging:changed"}},
		{"title alone", []agentrules.Reference{refSkill}, []agentrules.Reference{retitled}, nil},
		{"removed", []agentrules.Reference{refSkill, other}, []agentrules.Reference{other}, nil},
		{"renamed", []agentrules.Reference{refSkill}, []agentrules.Reference{renamed}, []string{"debug:added"}},
	}
	for _, c := range cases {
		var got []string
		for _, r := range skillChanges(c.was, c.next) {
			got = append(got, r.Name+":"+r.Change)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := skillReviewTitle(store.SkillReview{Name: "debugging", Roles: []string{"builder", "reviewer"}, Change: store.SkillAdded, By: "octo"}); got != "Skill debugging added for builders and reviewers by octo" {
		t.Errorf("title: %q", got)
	}
	if got := skillFolderName("acme/skills:tools/Systematic-Debugging@main"); got != "systematic-debugging" {
		t.Errorf("folder name: %q", got)
	}
}

// skillLevelSite is the organization's page site with its references and
// skill reviews in db.
func skillLevelSite(t *testing.T) (*levelPageSite, *skillsDB) {
	t.Helper()
	o := newLevelPageSite(t)
	db := &skillsDB{refsDB: &refsDB{}}
	o.app.Launch.Store = db
	return o, db
}

// skillPost is the Keep or Remove button's form of the review id on page:
// what the page posts, so the test presses what a person sees.
func skillPost(t *testing.T, page, action string) url.Values {
	t.Helper()
	i := strings.Index(page, `value="`+action+`"`)
	if i < 0 {
		t.Fatalf("no %s button on the page:\n%s", action, page)
	}
	start := strings.LastIndex(page[:i], "<form")
	end := strings.Index(page[i:], "</form>")
	m := page[start : i+end]
	v := url.Values{}
	for _, f := range regexp.MustCompile(`(?s)<input type="hidden" name="([^"]+)" value="(.*?)">`).FindAllStringSubmatch(m, -1) {
		v.Set(f[1], f[2])
	}
	return v
}

// An organization's admin adds a skill on its Merging page: name, when,
// roles and folder, saved as a skill reference. It becomes an item for the
// level's admins, "Skill debugging added for builders by octo", with Keep
// and Remove. Keep closes it, in the organization's audit; Remove asks
// "Looser:" first, then takes the skill out of the references and closes
// its item, audited too.
func TestLevelSkillAddKeepRemove(t *testing.T) {
	t.Parallel()
	o, db := skillLevelSite(t)
	o.gh("/repos/acme/skills/collaborators/octo/permission", `{"permission":"read","user":{"login":"octo","id":1}}`)
	_, page := o.get(agentRulesPanel)
	wantIn(t, "the form", agentRulesFold(t, page), `id="new_skill_name"`, `id="new_skill_when"`, `name="new_skill_role" value="builder"`, `id="new_skill_address"`)

	add := levelRulesForm("0", "rv", "0", "new_skill_name", "debugging", "new_skill_when", "Before fixing any bug",
		"new_skill_role", "builder", "new_skill_address", "acme/skills:debugging")
	code, page := o.post("/w/acme/rules", add)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 {
		t.Fatalf("add: %d, %d saves\n%s", code, len(saves), agentRulesFold(t, page))
	}
	refs, _ := saves[0].changes[0].Value.([]agentrules.Reference)
	if len(refs) != 1 || !refs[0].IsSkill() || refs[0].Name != "debugging" || refs[0].Title != "debugging" || !slices.Equal(refs[0].Roles, []string{"builder"}) || refs[0].AddedBy != "1" {
		t.Fatalf("saved %+v", refs)
	}
	open, _ := db.reviews()
	orgAt := store.RefAt("acme", apiOrg.ID)
	if len(open) != 1 || open[0].Level != store.RefLevelOrganization || open[0].At != orgAt || open[0].Change != store.SkillAdded || open[0].By != "octo" {
		t.Fatalf("reviews: %+v", open)
	}
	// The item's Remove fold ends agentRulesFold's cut, so the page is
	// read whole from here.
	wantIn(t, "added", page, "Skills waiting for you", "Keep or remove: skill debugging added for builders by octo", `value="skill_keep"`, "Looser: documents and skills:", "Skill debugging · for builders")

	code, page = o.post("/w/acme/rules", skillPost(t, page, skillKeepAction))
	open, decided := db.reviews()
	if code != http.StatusOK || len(open) != 0 || len(decided) != 1 || decided[0].decision != store.SkillKept || decided[0].level != apiOrg {
		t.Fatalf("keep: %d, open %+v, decided %+v\n%s", code, open, decided, agentRulesFold(t, page))
	}
	wantIn(t, "kept", agentRulesFold(t, page), "Kept: agents keep getting the skill debugging.")
	wantNotIn(t, "kept", agentRulesFold(t, page), "Skills waiting for you")

	// A second one, removed.
	add = levelRulesForm("0", "rv", "1", "new_skill_when", "Before a review", "new_skill_address", "acme/skills:review")
	if code, page := o.post("/w/acme/rules", add); code != http.StatusOK {
		t.Fatalf("second add: %d\n%s", code, agentRulesFold(t, page))
	}
	_, page = o.get(agentRulesPanel)
	wantIn(t, "second", page, "Keep or remove: skill review added for every role by octo")
	rm := skillPost(t, page, skillRemoveAction)
	sent := rm.Get("confirm")
	rm.Set("confirm", "")
	if code, page := o.post("/w/acme/rules", rm); code != http.StatusConflict || !strings.Contains(page, skillReviewNoLooser) || len(o.fl.savesMade()) != 2 {
		t.Fatalf("remove without the looser line: %d, %d saves", code, len(o.fl.savesMade()))
	}
	rm.Set("confirm", sent)
	code, page = o.post("/w/acme/rules", rm)
	saves = o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 3 {
		t.Fatalf("remove: %d, %d saves\n%s", code, len(saves), agentRulesFold(t, page))
	}
	refs, _ = saves[2].changes[0].Value.([]agentrules.Reference)
	if len(refs) != 1 || refs[0].Name != "debugging" {
		t.Fatalf("after remove: %+v", refs)
	}
	if _, decided := db.reviews(); len(decided) != 2 || decided[1].decision != store.SkillRemoved || decided[1].review.Name != "review" {
		t.Fatalf("decided: %+v", decided)
	}
	wantIn(t, "removed", agentRulesFold(t, page), "Removed: agents no longer get the skill review.")
	if code, _ := o.post("/w/acme/rules", rm); code != http.StatusConflict {
		t.Errorf("a second Remove: %d, want 409", code)
	}
}

// A skill's when or roles changed through the settings API is an item
// too, and so is a held version accepted on the level's page; the page and
// the held version list the skill's files that aren't Markdown ("Has
// scripts").
func TestLevelSkillChangedAccepted(t *testing.T) {
	t.Parallel()
	o, db := skillLevelSite(t)
	o.gh("/repos/acme/skills/collaborators/octo/permission", `{"permission":"read","user":{"login":"octo","id":1}}`)
	put := func(ref agentrules.Reference, v float64) {
		t.Helper()
		if code, out, _ := levelsCall(t, o.h, http.MethodPut, "/api/v1/levels/settings/references?org=acme", putBody(t, []agentrules.Reference{ref}, v), o.signedIn); code != http.StatusOK {
			t.Fatalf("put: %d %v", code, out)
		}
	}
	put(refSkill, 0)
	changed := refSkill
	changed.Roles = []string{"reviewer"}
	put(changed, 1)
	open, _ := db.reviews()
	if len(open) != 1 || open[0].Change != store.SkillChanged || !slices.Equal(open[0].Roles, []string{"reviewer"}) {
		t.Fatalf("after the change: %+v", open)
	}

	orgAt := store.RefLevelOrganization + " " + store.RefAt("acme", apiOrg.ID)
	db.at = map[string][]store.StoredReference{orgAt: {{ID: 40, Reference: changed, Pinned: agentrules.Pinned{Pin: "pin1",
		PinnedText: "## SKILL.md\n\nHow to debug.\n\n## scripts/check.sh\n\necho ok\n\n## notes.md\n\nMore.",
		HeldPin:    "pin2", HeldText: "## SKILL.md\n\nHow.\n\n## tools/run.py\n\nprint()", State: agentrules.StateHeld}}}}
	db.accept = true
	_, page := o.get(agentRulesPanel)
	wantIn(t, "scripts", page, "Has scripts:</strong> scripts/check.sh</p>", "Has scripts:</strong> tools/run.py</p>")
	wantNotIn(t, "scripts", page, "notes.md</p>")
	code, page := o.post("/w/acme/rules", form("setting", "agent_rules", "action", "save", "v", "0", "accept", "40:pin2"))
	open, _ = db.reviews()
	if code != http.StatusOK || len(open) != 1 || open[0].Change != store.SkillAccepted || open[0].By != "octo" {
		t.Fatalf("accept: %d, %+v\n%s", code, open, agentRulesFold(t, page))
	}
	wantIn(t, "accepted", page, "Keep or remove: skill debugging updated to a new version for reviewers by octo")
}

// Someone with only a role given in Mergepace can't keep or remove a
// skill: the code host role decides, as for adding one.
func TestLevelSkillGrantAlone(t *testing.T) {
	t.Parallel()
	db := &skillsDB{refsDB: &refsDB{}}
	ps := newPeopleSite(t, func(app *Server) { app.Launch.Store = db })
	ps.makeBlind("cat")
	if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"cat","role":"admin"}`); code != http.StatusOK {
		t.Fatalf("give cat admin: %d %v", code, out)
	}
	if err := db.AskSkillReview(context.Background(), store.SkillReview{Level: store.RefLevelOrganization, At: "acme/github.com:50", Name: "debugging", Change: store.SkillAdded, Made: time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	code, page := ps.page("cat", http.MethodPost, "/w/acme/rules", form("setting", "agent_rules", "action", skillKeepAction, "skill", "1"))
	if code != http.StatusForbidden || !strings.Contains(html.UnescapeString(page), "Nothing was saved: changing house rules needs an owner of acme on GitHub.") {
		t.Errorf("cat's keep: %d\n%s", code, page)
	}
	if open, decided := db.reviews(); len(open) != 1 || len(decided) != 0 {
		t.Errorf("after cat's keep: open %+v, decided %+v", open, decided)
	}
}

// On a repository the item shows in Today's Needs you for its admins:
// adding a skill on the Merging page makes it, Keep closes it in the
// repository's audit, and Remove, with its "Looser:" line confirmed, takes
// the skill out of the repository's references. A writer who isn't an
// admin doesn't see it, and their press is refused.
func TestTodaySkillReview(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	srv, app, c, _ := heldSite(t, "admin")
	app.Launch.Store = db
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	ctx := context.Background()
	live := func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	addSkill := func(name, address string) {
		t.Helper()
		st, _ := app.Settings.Get("acme/app")
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app/rules/agent-rules", form("action", "save", "v", agentRulesVersion(st),
			"new_skill_name", name, "new_skill_when", "When it fits", "new_skill_role", "builder", "new_skill_address", address))
		if code != http.StatusOK || !strings.Contains(body, "Saved: ") {
			t.Fatalf("add %s: %d\n%s", name, code, body)
		}
	}
	// A public skill of another organization: read only while public, so
	// no read check here.
	addSkill("debugging", "other/skills:debugging")
	body := live()
	if !strings.Contains(body, "skill debugging added for builders by octo") || !strings.Contains(body, `action="/r/acme/app/skills/review"`) {
		t.Fatalf("no item on Today:\n%s", body)
	}
	got, err := db.SkillReviews(ctx, store.RefLevelRepository, "acme/app")
	if err != nil || len(got) != 1 {
		t.Fatalf("saved reviews: %+v, %v", got, err)
	}
	id := got[0].ID
	press := func(v url.Values) (int, string) {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+skillReviewPath, v)
		return code, html.UnescapeString(body)
	}
	if code, body := press(form("skill", strconv.FormatInt(id, 10), "decision", "keep")); code != http.StatusOK || strings.Contains(body, "skill debugging added") {
		t.Fatalf("keep: %d\n%s", code, body)
	}
	level := levels.Ref{Kind: levels.Repo, ID: store.RepoKey("github.com", "9"), Name: "acme/app"}
	audit, err := db.AuditFor(ctx, level, 10)
	if err != nil || len(audit) != 1 || audit[0].What != store.AuditSkillKept {
		t.Fatalf("audit after keep: %+v, %v", audit, err)
	}

	addSkill("review", "other/skills:review")
	got, _ = db.SkillReviews(ctx, store.RefLevelRepository, "acme/app")
	if len(got) != 1 || got[0].Name != "review" {
		t.Fatalf("second review: %+v", got)
	}
	rm := form("skill", strconv.FormatInt(got[0].ID, 10), "decision", "remove")
	if code, body := press(rm); code != http.StatusOK || !strings.Contains(body, skillReviewNoLooser) {
		t.Fatalf("remove without confirming: %d\n%s", code, body)
	}
	rm.Set("confirm", looserKey(skillRemoveLooser("this repository", "review")))
	if code, body := press(rm); code != http.StatusOK || strings.Contains(body, "skill review added") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	st, _ := app.Settings.Get("acme/app")
	if len(st.AgentReferences) != 1 || st.AgentReferences[0].Name != "debugging" {
		t.Fatalf("references after remove: %+v", st.AgentReferences)
	}
	if audit, _ := db.AuditFor(ctx, level, 10); len(audit) != 2 || audit[0].What != store.AuditSkillRemoved {
		t.Fatalf("audit after remove: %+v", audit)
	}
	if code, body := press(rm); code != http.StatusOK || !strings.Contains(body, skillReviewGone) {
		t.Errorf("a second remove: %d\n%s", code, body)
	}
}

// A writer who isn't an admin sees no skill item on Today, and their press
// is refused.
func TestTodaySkillReviewWriter(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	srv, app, c, _ := heldSite(t, "write")
	app.Launch.Store = db
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{refSkill}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.AskSkillReview(context.Background(), store.SkillReview{Level: store.RefLevelRepository, At: "acme/app", Name: "debugging", Change: store.SkillAdded, By: "hubot", Made: app.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(strings.ToLower(body), "skill debugging") {
		t.Fatalf("a writer sees the item:\n%s", body)
	}
	got, _ := db.SkillReviews(context.Background(), store.RefLevelRepository, "acme/app")
	code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+skillReviewPath, form("skill", strconv.FormatInt(got[0].ID, 10), "decision", "keep"))
	if code != http.StatusOK || !strings.Contains(html.UnescapeString(body), skillReviewRefused) {
		t.Fatalf("a writer's keep: %d\n%s", code, body)
	}
	if after, _ := db.SkillReviews(context.Background(), store.RefLevelRepository, "acme/app"); len(after) != 1 {
		t.Fatalf("a writer's keep closed it: %+v", after)
	}
}

// Taking a skill out with the form's Remove box also closes its item
// (#965): the skill is gone, so the item has nothing left to ask. Before,
// the item stayed and pressing its Remove then only closed it.
func TestLevelSkillRemovedByTheFormClosesItsItem(t *testing.T) {
	t.Parallel()
	o, db := skillLevelSite(t)
	o.gh("/repos/acme/skills/collaborators/octo/permission", `{"permission":"read","user":{"login":"octo","id":1}}`)
	add := levelRulesForm("0", "rv", "0", "new_skill_name", "debugging", "new_skill_when", "Before fixing any bug",
		"new_skill_role", "builder", "new_skill_address", "acme/skills:debugging")
	if code, page := o.post("/w/acme/rules", add); code != http.StatusOK {
		t.Fatalf("add: %d\n%s", code, agentRulesFold(t, page))
	}
	if open, _ := db.reviews(); len(open) != 1 {
		t.Fatalf("after the add: %+v", open)
	}
	rm := levelRulesForm("0", "rv", "1", "ref_remove.0", "1")
	_, page := o.post("/w/acme/rules", rm)
	rm.Set("confirm", rulesConfirm(t, page)) // removing is looser: asked first
	code, page := o.post("/w/acme/rules", rm)
	open, decided := db.reviews()
	if code != http.StatusOK || len(o.fl.savesMade()) != 2 || len(open) != 0 || len(decided) != 1 || decided[0].decision != store.SkillRemoved || decided[0].level != apiOrg {
		t.Fatalf("remove: %d, %d saves, open %+v, decided %+v\n%s", code, len(o.fl.savesMade()), open, decided, agentRulesFold(t, page))
	}
}

// Taking a skill out of a repository's references with the Rules form's
// Remove box closes its item on Today too, in the repository's audit
// (#965).
func TestRepositorySkillRemovedByTheFormClosesItsItem(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	srv, app, c, _ := heldSite(t, "admin")
	app.Launch.Store = db
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	ctx := context.Background()
	save := func(v ...string) (int, string) {
		t.Helper()
		st, _ := app.Settings.Get("acme/app")
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app/rules/agent-rules", form(append([]string{"action", "save", "v", agentRulesVersion(st)}, v...)...))
		return code, body
	}
	if code, body := save("new_skill_name", "debugging", "new_skill_when", "When it fits", "new_skill_role", "builder", "new_skill_address", "other/skills:debugging"); code != http.StatusOK || !strings.Contains(body, "Saved: ") {
		t.Fatalf("add: %d\n%s", code, body)
	}
	if got, err := db.SkillReviews(ctx, store.RefLevelRepository, "acme/app"); err != nil || len(got) != 1 {
		t.Fatalf("reviews after the add: %+v, %v", got, err)
	}
	rm := url.Values{"action": {"save"}, "ref_remove.0": {"1"}}
	sec := agentRulesPost(t, c, srv.URL, rm) // removing is looser: asked first
	confirm := regexp.MustCompile(`name="confirm" value="([^"]*)"`).FindStringSubmatch(sec)
	v := agentRulesVersionField.FindStringSubmatch(sec)
	if confirm == nil || v == nil {
		t.Fatalf("no confirm or version:\n%s", sec)
	}
	rm.Set("confirm", html.UnescapeString(confirm[1]))
	rm.Set("v", v[1])
	if sec = agentRulesPost(t, c, srv.URL, rm); !strings.Contains(sec, "Saved: ") {
		t.Fatalf("remove: %s", sec)
	}
	if got, _ := db.SkillReviews(ctx, store.RefLevelRepository, "acme/app"); len(got) != 0 {
		t.Fatalf("the removed skill's item is still open: %+v", got)
	}
	level := levels.Ref{Kind: levels.Repo, ID: store.RepoKey("github.com", "9"), Name: "acme/app"}
	if audit, _ := db.AuditFor(ctx, level, 10); len(audit) == 0 || audit[0].What != store.AuditSkillRemoved {
		t.Fatalf("audit after remove: %+v", audit)
	}
}

// skillsAt are open reviews of added skills, all in one save by octo at
// made, the names given; scripty ones bring scripts (skillPinned).
func skillsAt(made time.Time, by string, names ...string) []store.SkillReview {
	var out []store.SkillReview
	for i, n := range names {
		out = append(out, store.SkillReview{ID: int64(i + 1), Name: n, RefKey: n, Roles: []string{"builder"}, Change: store.SkillAdded, By: by, Made: made})
	}
	return out
}

// Skills added in one save are one item; one that brings scripts, one
// changed or updated, and one added in another save are asked on their
// own. Counting the items counts a group once.
func TestGroupSkillReviews(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	rs := skillsAt(at, "octo", "a", "b", "scripty", "c")
	rs = append(rs, skillsAt(at.Add(time.Minute), "octo", "d")...)
	rs[4].ID = 5
	changed := skillsAt(at, "octo", "e")[0]
	changed.ID, changed.Change = 6, store.SkillChanged
	rs = append(rs, changed)
	other := skillsAt(at, "hubot", "f")[0]
	other.ID = 7
	rs = append(rs, other)
	alone := func(r store.SkillReview) bool { return r.Name == "scripty" }

	var sizes []int
	for _, g := range groupSkillReviews(rs, alone) {
		sizes = append(sizes, len(g))
	}
	if want := []int{3, 1, 1, 1, 1}; !slices.Equal(sizes, want) {
		t.Fatalf("group sizes %v, want %v", sizes, want)
	}
	// a, b and c are one group, the scripts' one is its own item.
	if g := skillGroupOf(rs, alone, 4); len(g) != 3 || slices.ContainsFunc(g, func(x store.SkillReview) bool { return x.Name == "scripty" }) {
		t.Fatalf("group of c: %+v", g)
	}
	if g := skillGroupOf(rs, alone, 3); g != nil {
		t.Fatalf("a skill with scripts is in a group: %+v", g)
	}
	if n := len(skillNeedItems(rs, alone, false)); n != 5 {
		t.Errorf("%d items, want 5 (a group counts once)", n)
	}
	if n := len(skillNeedItems(rs, alone, true)); n != len(rs) {
		t.Errorf("one by one: %d items, want %d", n, len(rs))
	}
	if got := skillGroupTitle(rs[:3]); got != "3 skills added for builders by octo" {
		t.Errorf("title %q", got)
	}
}

// pinnedSkillsDB is the database with the repository's saved references
// given, as read.
type pinnedSkillsDB struct {
	*store.DB
	refs []store.StoredReference
}

func (d *pinnedSkillsDB) References(context.Context, string, string) ([]store.StoredReference, error) {
	return d.refs, nil
}

// Keep all on a repository's Today keeps the skills added together and
// leaves the one with scripts, which is asked on its own; until kept, each
// is an item as a new skill is. Open them one by one with ?skills=each.
func TestTodaySkillKeepAll(t *testing.T) {
	t.Parallel()
	real := sharedDB(t)
	db := &pinnedSkillsDB{DB: real}
	srv, app, c, _ := heldSite(t, "admin")
	app.Launch.Store = db
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	ctx := context.Background()
	made := app.Now()
	var refs []store.StoredReference
	for _, n := range []string{"one", "two", "three", "scripty"} {
		ref := refSkill
		ref.Address, ref.Name, ref.Title = "acme/skills:"+n, n, n
		text := "## SKILL.md\n\nHow."
		if n == "scripty" {
			text += "\n\n## scripts/check.sh\n\necho ok"
		}
		refs = append(refs, store.StoredReference{ID: int64(len(refs) + 1), Reference: ref, Pinned: agentrules.Pinned{Pin: "pin", PinnedText: text}})
		if err := db.AskSkillReview(ctx, store.SkillReview{Level: store.RefLevelRepository, At: "acme/app", Name: n, RefKey: ref.Key(), Roles: ref.Roles, Change: store.SkillAdded, By: "octo", Made: made}); err != nil {
			t.Fatal(err)
		}
	}
	db.refs = refs
	live := func(q string) string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live"+q)
		return html.UnescapeString(body)
	}
	body := live("")
	wantIn(t, "group", body, "Keep or remove: 3 skills added for builders by octo", "Keep all", "Keep or remove: skill scripty added for builders by octo")
	wantNotIn(t, "group", body, "skill one added", "skill two added")
	open, _ := real.SkillReviews(ctx, store.RefLevelRepository, "acme/app")
	if len(open) != 4 {
		t.Fatalf("nothing is kept until pressed: %+v", open)
	}
	wantIn(t, "one by one", live("?skills=each"), "skill one added for builders", "skill two added for builders", "skill three added for builders")

	var id int64
	for _, r := range open {
		if r.Name == "two" {
			id = r.ID
		}
	}
	code, _, out := postHX(t, c, srv.URL, "/r/acme/app"+skillReviewPath, form("skill", strconv.FormatInt(id, 10), "decision", "keep_all"))
	if code != http.StatusOK {
		t.Fatalf("keep all: %d\n%s", code, out)
	}
	open, _ = real.SkillReviews(ctx, store.RefLevelRepository, "acme/app")
	if len(open) != 1 || open[0].Name != "scripty" {
		t.Fatalf("after Keep all: open %+v", open)
	}
	// The one with scripts is never in Keep all, even asked for by its ID.
	code, _, out = postHX(t, c, srv.URL, "/r/acme/app"+skillReviewPath, form("skill", strconv.FormatInt(open[0].ID, 10), "decision", "keep_all"))
	if after, _ := real.SkillReviews(ctx, store.RefLevelRepository, "acme/app"); len(after) != 1 || !strings.Contains(html.UnescapeString(out), skillReviewGone) {
		t.Errorf("Keep all on a skill with scripts: %d, open %+v\n%s", code, after, out)
	}
}

// A level's Rules for agents section does the same: skills added together
// are one row with Keep all, and a skill whose files weren't read yet is
// asked on its own (fail closed).
func TestLevelSkillKeepAll(t *testing.T) {
	t.Parallel()
	o, db := skillLevelSite(t)
	ctx := context.Background()
	orgAt := store.RefLevelOrganization + " " + store.RefAt("acme", apiOrg.ID)
	made := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	var refs []store.StoredReference
	for i, n := range []string{"one", "two", "unread"} {
		ref := refSkill
		ref.Address, ref.Name, ref.Title = "acme/skills:"+n, n, n
		pin := "pin"
		if n == "unread" {
			pin = ""
		}
		refs = append(refs, store.StoredReference{ID: int64(i + 1), Reference: ref, Pinned: agentrules.Pinned{Pin: pin, PinnedText: "## SKILL.md\n\nHow."}})
		if err := db.AskSkillReview(ctx, store.SkillReview{Level: store.RefLevelOrganization, At: store.RefAt("acme", apiOrg.ID), Name: n, RefKey: ref.Key(), Change: store.SkillAdded, By: "octo", Made: made}); err != nil {
			t.Fatal(err)
		}
	}
	db.at = map[string][]store.StoredReference{orgAt: refs}
	_, page := o.get(agentRulesPanel)
	wantIn(t, "group", agentRulesFold(t, page), "Keep or remove: 2 skills added for every role by octo", `value="skill_keep_all"`, "Keep or remove: skill unread added")
	code, page := o.post("/w/acme/rules", form("setting", "agent_rules", "action", skillKeepAllAction, "skill", "1"))
	open, decided := db.reviews()
	if code != http.StatusOK || len(open) != 1 || open[0].Name != "unread" || len(decided) != 2 {
		t.Fatalf("keep all: %d, open %+v, decided %+v\n%s", code, open, decided, agentRulesFold(t, page))
	}
}
