package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Each level reads and sets its own value; what is in force for the
// repository says where each value comes from, and the nearest wins after
// a remove ("Use the [parent] value").
func TestLevelsAPIEachLevelNearestWins(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	inForceLabel := func() map[string]any {
		t.Helper()
		code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/settings?repo=acme%2Fapp", "", signedIn)
		if code != http.StatusOK {
			t.Fatalf("settings in force: %d %v", code, out)
		}
		return inForce(t, out, levels.Label)
	}
	if m := inForceLabel(); !strings.HasPrefix(fromOf(m), "server ") {
		t.Fatalf("before any change: %v", m)
	}

	set := func(query, label string) {
		t.Helper()
		code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?"+query, "", signedIn)
		if code != http.StatusOK || out["set"] != false {
			t.Fatalf("GET %s: %d %v", query, code, out)
		}
		code, out, _ = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?"+query, putBody(t, label, out["version"].(float64)), signedIn)
		if code != http.StatusOK || out["value"] != label || out["set"] != true || out["version"] != float64(1) || out["message"] != "Saved." {
			t.Fatalf("PUT %s: %d %v", query, code, out)
		}
	}
	set("org=acme", "org-ready")
	if m := inForceLabel(); m["value"] != "org-ready" || fromOf(m) != "org github.com:50 acme" {
		t.Fatalf("after the organization's: %v", m)
	}
	// A project holds no settings since projects became groups (#326):
	// every call that names one is gone, before anything is read.
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		code, out, hd := levelsCall(t, h, m, "/api/v1/levels/settings/label?project="+apiProjectID+"&version=0", putBody(t, "mobile-ready", 0), signedIn)
		problemOK(t, m+" at a project", code, out, hd, http.StatusGone, "Projects no longer hold settings: set it on the workspace or the repository.")
	}
	set("repo=acme%2Fapp", "app-ready")
	if m := inForceLabel(); m["value"] != "app-ready" || fromOf(m) != "repo github.com:9 acme/app" {
		t.Fatalf("after the repository's: %v", m)
	}

	// Remove the repository's: the organization's wins again.
	code, out, _ := levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/label?repo=acme%2Fapp&version=1", "", signedIn)
	if code != http.StatusOK || out["set"] != false || out["version"] != float64(2) {
		t.Fatalf("DELETE at the repository: %d %v", code, out)
	}
	if m := inForceLabel(); m["value"] != "org-ready" || fromOf(m) != "org github.com:50 acme" {
		t.Fatalf("after removing the repository's: %v", m)
	}

	// Each change was saved by the person, with its one line.
	saves := fl.savesMade()
	if len(saves) != 3 {
		t.Fatalf("%d saves, want 3", len(saves))
	}
	if s := saves[0]; s.level != apiOrg || s.who.ID != "1" || s.who.Login != "octo" || s.changes[0].Summary != "Task label: changed for organization acme." {
		t.Errorf("first save %+v", s)
	}
	if s := saves[2]; s.changes[0].Op != store.UseParent || s.changes[0].Summary != "Task label: this repository now uses the level above's value." {
		t.Errorf("remove %+v", s)
	}
}

// A change made from an older version is refused with the screen's
// sentence; nothing is saved.
func TestLevelsAPIConflict(t *testing.T) {
	t.Parallel()
	h, fl := repoLevelsSite(t)
	fl.put(apiRepo, levels.ClaimMinutes, levels.Entry{Value: 60})
	code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/claim_minutes?repo=acme/app", putBody(t, 90, 0))
	problemOK(t, "older version", code, out, hd, http.StatusConflict, "Someone else changed this at 14:02. Reload to see their change, then make yours again.")
	if len(fl.savesMade()) != 0 {
		t.Error("saved anyway")
	}
	code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/claim_minutes?repo=acme/app&version=0", "")
	problemOK(t, "older version, remove", code, out, hd, http.StatusConflict, "Someone else changed this at 14:02. Reload to see their change, then make yours again.")
	// No version at all is refused, never taken as "whatever is there".
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/claim_minutes?repo=acme/app", `{"value": 90}`)
	problemOK(t, "no version", code, out, hd, http.StatusBadRequest, levelVersionText)
	code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/claim_minutes?repo=acme/app", "")
	problemOK(t, "no version, remove", code, out, hd, http.StatusBadRequest, levelVersionText)
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/claim_minutes?repo=acme/app", putBody(t, 90, 1)); code != http.StatusOK || out["value"] != float64(90) {
		t.Fatalf("with the version read: %d %v", code, out)
	}
}

// A value under a lock from above is refused with locked_by; one an "only
// stricter" level would change is refused as looser.
func TestLevelsAPIRefusedUnderLock(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	fl.put(apiOrg, levels.Label, levels.Entry{Value: "org-ready", Lock: levels.Locked})
	for _, q := range []string{"repo=acme%2Fapp"} {
		code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?"+q, putBody(t, "mine", 0), signedIn)
		this := "this repository"
		problemOK(t, q, code, out, hd, http.StatusConflict, "Task label is locked by organization acme, so "+this+" can't change it. An admin of acme can unlock it.")
		lb, _ := out["locked_by"].(map[string]any)
		if lb["level"] != "org" || lb["id"] != "github.com:50" || lb["name"] != "acme" || lb["can_unlock"] != "organization admins" {
			t.Errorf("%s: locked_by %v", q, out["locked_by"])
		}
	}
	// The organization itself may change its locked value.
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "org-2", 1), signedIn); code != http.StatusOK {
		t.Fatalf("the organization's own: %d %v", code, out)
	}

	fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 2}, Lock: levels.Stricter})
	code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/agents?repo=acme%2Fapp", putBody(t, levels.AgentRange{Fewest: 1, Most: 5}, 0), signedIn)
	problemOK(t, "looser agents", code, out, hd, http.StatusConflict,
		"This repository may only make agents at the same time stricter (from organization acme): the most can only go down. Pick a stricter value.")
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/agents?repo=acme%2Fapp", putBody(t, levels.AgentRange{Fewest: 1, Most: 1}, 0), signedIn); code != http.StatusOK {
		t.Fatalf("stricter agents: %d %v", code, out)
	}
	if n := len(fl.savesMade()); n != 2 {
		t.Errorf("%d saves, want 2 (the refused ones saved nothing)", n)
	}
}

// answersRules are the lines of the three questions with answer 1 a.
func answersRules(a string) mergerule.Policy {
	return mergerule.Answers{AgentsMerge: a, Rest: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		Risky: mergerule.Outcome{Kind: mergerule.People, People: 1}, RiskyFiles: []string{mergerule.RiskyMarker}}.Lines()
}

// The save check under an organization's "only stricter" merge rules:
// three-question answers looser than the floor's are refused with the
// design's sentences ("Only docs" and "Small changes" each under the
// other); hand-written lines are saved, saying where the floor decides
// and what may be looser.
func TestLevelsAPIMergeSaveCheck(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	put := func(rules mergerule.Policy) (int, map[string]any, http.Header) {
		t.Helper()
		_, cur, _ := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/merge?repo=acme%2Fapp", "", signedIn)
		return levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/merge?repo=acme%2Fapp", putBody(t, rules, cur["version"].(float64)), signedIn)
	}
	ask := "ask an admin of organization acme to change the organization's rules."
	head := "These rules can't be saved: organization acme lets its projects and repositories only make the merge rules stricter."
	for _, tc := range []struct{ floor, now, line, choose string }{
		{mergerule.MergeOnlyDocs, mergerule.MergeEverything, `Looser: question 1 was "Only docs" (organization acme), now "Everything".`, `Choose "Only docs" or "Nothing", or ` + ask},
		{mergerule.MergeOnlyDocs, mergerule.MergeSmall, `Looser: question 1 was "Only docs" (organization acme), now "Small changes".`, `Choose "Only docs" or "Nothing", or ` + ask},
		{mergerule.MergeSmall, mergerule.MergeOnlyDocs, `Looser: question 1 was "Small changes" (organization acme), now "Only docs".`, `Choose "Small changes" or "Nothing", or ` + ask},
	} {
		fl.put(apiOrg, levels.Merge, levels.Entry{Value: answersRules(tc.floor), Lock: levels.Stricter})
		code, out, hd := put(answersRules(tc.now))
		problemOK(t, tc.floor+" under "+tc.now, code, out, hd, http.StatusConflict, head+"\n"+tc.line+"\n"+tc.choose)
		if l, _ := out["looser"].([]any); len(l) != 1 || l[0] != tc.line || out["next"] != tc.choose {
			t.Errorf("%s under %s: looser %v, next %v", tc.now, tc.floor, out["looser"], out["next"])
		}
		if q, _ := out["questions"].([]any); len(q) != 1 || q[0] != float64(1) {
			t.Errorf("%s under %s: questions %v, want [1]", tc.now, tc.floor, out["questions"])
		}
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves made by refused rules", n)
	}

	// Two questions looser: each named, with its choices.
	fl.put(apiOrg, levels.Merge, levels.Entry{Value: answersRules(mergerule.MergeOnlyDocs), Lock: levels.Stricter})
	looser := mergerule.Answers{AgentsMerge: mergerule.MergeEverything, Risky: mergerule.Outcome{Kind: mergerule.ReviewerAgent},
		RiskyFiles: []string{mergerule.RiskyMarker}}.Lines()
	code, out, _ := put(looser)
	if code != http.StatusConflict || out["next"] != `Choose "Only docs" or "Nothing" for question 1 and "1 person" or a stricter answer for question 3, or `+ask {
		t.Errorf("two questions: %d %v", code, out)
	}

	// Stricter answers are saved at once.
	if code, out, _ := put(answersRules(mergerule.MergeNothing)); code != http.StatusOK || out["message"] != "Saved." || out["looser"] != nil {
		t.Fatalf("stricter: %d %v", code, out)
	}

	// Hand-written lines: saved, with the floor's sentence and the lines
	// that may be looser.
	own := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.AgentMerges}}
	code, out, _ = put(own)
	if code != http.StatusOK || out["message"] != "Saved. Where these rules are looser, organization acme's rules decide." {
		t.Fatalf("hand-written: %d %v", code, out)
	}
	l, _ := out["looser"].([]any)
	if len(l) == 0 {
		t.Fatalf("hand-written: no lines that may be looser: %v", out)
	}
	// The floor's lines that may be looser, then what gets looser than
	// the repository's rules before ("Nothing": #3071).
	mayBe := 0
	for _, x := range l {
		s := str(x)
		if !strings.HasPrefix(s, "Looser: ") {
			t.Errorf("hand-written line %q", s)
		}
		if strings.HasSuffix(s, " (may be looser).") {
			mayBe++
		}
	}
	if mayBe == 0 || mayBe == len(l) {
		t.Errorf("hand-written: want lines that may be looser under the floor and lines looser than before, got %v", l)
	}
	saves := fl.savesMade()
	if sum := saves[len(saves)-1].changes[0].Summary; !strings.HasPrefix(sum, "Merge rules: changed for repository acme/app. Looser: ") || !strings.Contains(sum, "(may be looser).") {
		t.Errorf("summary for history and the audit log: %q", sum)
	}
}

// Changes come only from a person's web sign-in who may change the level
// (#214); tokens may read their own repository only.
func TestLevelsAPIWhoMayChange(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	for _, token := range []string{"shared-token", "mpt_abc"} {
		for _, q := range []string{"org=acme", "repo=acme/app"} {
			code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?"+q, putBody(t, "x", 0), signedIn, bearer(token))
			problemOK(t, token+" "+q, code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
			code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/label?"+q+"&version=0", "", signedIn, bearer(token))
			problemOK(t, token+" "+q+" remove", code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
		}
	}
	// A member who isn't the organization's admin.
	answer("octo", acmeMember, http.StatusOK)
	code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "x", 0), signedIn)
	problemOK(t, "member", code, out, hd, http.StatusForbidden, "Only the admins of acme on GitHub can change them.")
	// A check that fails refuses, and says to try again.
	answer("octo", `{"message":"oops"}`, http.StatusInternalServerError)
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "x", 0), signedIn)
	problemOK(t, "failed check", code, out, hd, http.StatusServiceUnavailable, accessCheckFailed)
	// Not signed in.
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "x", 0))
	problemOK(t, "not signed in", code, out, hd, http.StatusUnauthorized, levelSignInText)
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("%d saves made by refused changes", n)
	}

	// Tokens read their own repository; never an organization or project.
	if code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/settings?repo=acme/app", "", bearer("shared-token")); code != http.StatusOK || out["repo"] != "acme/app" {
		t.Errorf("token read: %d %v", code, out)
	}
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?org=acme", "", bearer("shared-token"))
	problemOK(t, "token, organization", code, out, hd, http.StatusForbidden, levelKeyOrgText)
	// A level the person can't see is missing.
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?org=other", "", signedIn)
	problemOK(t, "another organization", code, out, hd, http.StatusNotFound, "Mergepace can't find the organization other among the repositories you can open. Check the name.")
}

// Merge rules at a level carry neither trusted reviewer accounts nor the
// brake nor auto-revert: those are settings of their own, with their own locks.
func TestLevelsAPIMergeRulesHoldNoOwnSettings(t *testing.T) {
	t.Parallel()
	autoRevertOn := true
	h, fl := repoLevelsSite(t)
	for name, p := range map[string]mergerule.Policy{
		"reviewers":        {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Reviewers: []string{"helper[bot]"}},
		"max_per_hour":     {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, MaxPerHour: 50},
		"stop_after_break": {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, StopAfterBreak: mergerule.StopOff},
		"auto_revert":      {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, AutoRevert: &autoRevertOn},
	} {
		code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/merge?repo=acme/app", putBody(t, p, 0))
		problemOK(t, name, code, out, hd, http.StatusUnprocessableEntity, levelMergeOwnText)
	}
	if len(fl.savesMade()) != 0 {
		t.Error("saved anyway")
	}
	ok := mergerule.Policy{Rules: answersRules(mergerule.MergeNothing).Rules, Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/merge?repo=acme/app", putBody(t, ok, 0)); code != http.StatusOK {
		t.Errorf("rules alone: %d %v", code, out)
	}
	// A restore is checked as a PUT of the same value (#3010): history
	// holding rules with any of them is refused with the same sentence.
	for name, p := range map[string]mergerule.Policy{
		"reviewers":        {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Reviewers: []string{"helper[bot]"}},
		"max_per_hour":     {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, MaxPerHour: 50},
		"stop_after_break": {Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, StopAfterBreak: mergerule.StopOff},
	} {
		fl.mu.Lock()
		fl.history["repo|"+apiRepo.ID+"|merge"] = []store.HistoryEntry{{Version: 1, ValueBefore: p, LockBefore: levels.Open}}
		fl.mu.Unlock()
		code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/merge/restore?repo=acme/app", `{"version": 1}`)
		problemOK(t, "restore "+name, code, out, hd, http.StatusUnprocessableEntity, levelMergeOwnText)
	}
	if n := len(fl.savesMade()); n != 1 {
		t.Errorf("%d saves, want only the PUT's", n)
	}
	fl.mu.Lock()
	fl.history["repo|"+apiRepo.ID+"|merge"] = []store.HistoryEntry{{Version: 1, ValueBefore: ok, LockBefore: levels.Open}}
	fl.mu.Unlock()
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/merge/restore?repo=acme/app", `{"version": 1}`); code != http.StatusOK {
		t.Errorf("restore rules alone: %d %v", code, out)
	}
}

// A repository-level change runs the Settings page's checks across
// settings (#2901): one that gives the repository a task label equal to its
// question label is refused with the page's sentence and nothing is saved;
// a valid one saves as before. Organization and project levels are
// unchanged.
func TestLevelsAPIRepoChecksAcrossSettings(t *testing.T) {
	t.Parallel()
	const clash = "The question label must differ from the task, urgent, strong and light labels: an issue with it is never handed out."

	t.Run("repository", func(t *testing.T) {
		t.Parallel()
		app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
		app.Settings = &settings.Store{Base: config.Default()}
		// The saved row: its own question label, which levels don't hold.
		row := settings.From("acme/app", config.Default())
		row.QuestionLabel = "ask-me"
		if n, _ := app.Settings.Restore([]settings.Settings{row}); n != 1 {
			t.Fatal("the saved row wasn't kept")
		}
		h, fl := levelsAPIServer(t, app)

		code, out, hd := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?repo=acme%2Fapp", putBody(t, "ASK-ME", 0))
		problemOK(t, "task label = question label", code, out, hd, http.StatusUnprocessableEntity, clash)
		if n := len(fl.savesMade()); n != 0 {
			t.Fatalf("%d saves after a refused change, want none", n)
		}

		if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?repo=acme%2Fapp", putBody(t, "app-ready", 0)); code != http.StatusOK || out["value"] != "app-ready" {
			t.Fatalf("a valid label: %d %v", code, out)
		}
		if n := len(fl.savesMade()); n != 1 {
			t.Fatalf("%d saves, want 1", n)
		}

		// "Use the level above's value" is checked too: the server's task
		// label would equal the question label.
		fl.put(apiRepo, levels.Label, levels.Entry{Value: "app-ready"})
		later := row
		later.Label, later.QuestionLabel = "row-label", config.Default().Tasks.Label
		later.UpdatedAt = time.Date(2026, 11, 19, 15, 0, 0, 0, time.UTC)
		if n, _ := app.Settings.Restore([]settings.Settings{later}); n != 1 {
			t.Fatal("the later row wasn't kept")
		}
		code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/label?repo=acme%2Fapp&version=2", "")
		problemOK(t, "use the level above's into a clash", code, out, hd, http.StatusUnprocessableEntity, clash)
		if n := len(fl.savesMade()); n != 1 {
			t.Errorf("%d saves after a refused remove, want 1", n)
		}
	})

	t.Run("organization", func(t *testing.T) {
		t.Parallel()
		h, fl, answer, signedIn := ownerLevelsSite(t)
		answer("octo", acmeAdmin, http.StatusOK)
		for _, q := range []string{"org=acme"} {
			if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?"+q, putBody(t, config.DefaultQuestionLabel, 0), signedIn); code != http.StatusOK {
				t.Errorf("%s: %d %v, want saved as before", q, code, out)
			}
		}
		if n := len(fl.savesMade()); n != 1 {
			t.Errorf("%d saves, want 1", n)
		}
	})
}

// grantLevels is the People API's test site with roles given in Mergepace
// at acme: ana an Admin, bob a Viewer (both members of acme on the code
// host, not its owners); owner owns acme on the code host.
func grantLevels(t *testing.T) *peopleSite {
	t.Helper()
	ps := newPeopleSite(t)
	for login, role := range map[string]string{"ana": "admin", "bob": "viewer"} {
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, fmt.Sprintf(`{"login":%q,"role":%q}`, login, role)); code != http.StatusOK {
			t.Fatalf("give %s %s: %d %v", login, role, code, out)
		}
	}
	return ps
}

// grantPut sets setting at q to value as login, with the version read
// first; grantLock answers the lock question there, after its preview.
func grantPut(t *testing.T, ps *peopleSite, login, q string, s levels.Setting, value any) (int, map[string]any) {
	t.Helper()
	path := "/api/v1/levels/settings/" + string(s) + "?" + q
	code, cur := ps.call("owner", http.MethodGet, path, "")
	if code != http.StatusOK {
		t.Fatalf("read %s: %d %v", path, code, cur)
	}
	return ps.call(login, http.MethodPut, path, putBody(t, value, cur["version"].(float64)))
}

func grantLock(t *testing.T, ps *peopleSite, login, q string, s levels.Setting, lock string) (preview map[string]any, code int, out map[string]any) {
	t.Helper()
	path := "/api/v1/levels/settings/" + string(s) + "/lock"
	code, preview = ps.call(login, http.MethodPost, path+"/preview?"+q, lockBody(t, lock, nil))
	if code != http.StatusOK {
		t.Fatalf("%s's preview of %s at %s: %d %v", login, lock, q, code, preview)
	}
	code, out = ps.call(login, http.MethodPut, path+"?"+q, lockBody(t, lock, preview))
	return preview, code, out
}

// The value of setting s at q as saved there.
func grantValue(t *testing.T, ps *peopleSite, q string, s levels.Setting) any {
	t.Helper()
	code, out := ps.call("owner", http.MethodGet, "/api/v1/levels/settings/"+string(s)+"?"+q, "")
	if code != http.StatusOK {
		t.Fatalf("read %s at %s: %d %v", s, q, code, out)
	}
	return out["value"]
}

// An Admin given in Mergepace makes a setting with a stricter direction
// stricter, as its value, a lock or a restore, when it is stricter on
// every repository below; anything looser, anything Mergepace can't
// compare exactly, unlocking, and settings with no stricter direction or
// that steer merges still need an owner of the organization on the code
// host, who keeps today's behaviour (#4366).
func TestLevelsAPIGrantsStricterOnly(t *testing.T) {
	t.Parallel()
	ps := grantLevels(t)
	org := peopleOrg
	needsOwner := "Only an owner of acme on GitHub can make this change."
	unsure := "Mergepace can't tell whether these rules are stricter. Only an owner of acme on GitHub can save them."
	agents := func(fewest, most int) levels.AgentRange { return levels.AgentRange{Fewest: fewest, Most: most} }
	saved := func(q string, want levels.AgentRange) {
		t.Helper()
		got, _ := grantValue(t, ps, q, levels.Agents).(map[string]any)
		if got["fewest"] != float64(want.Fewest) || got["most"] != float64(want.Most) {
			t.Fatalf("agents at %s: %v, want %v", q, got, want)
		}
	}

	if code, out := grantPut(t, ps, "owner", org, levels.Agents, agents(1, 6)); code != http.StatusOK {
		t.Fatalf("the code host's owner sets agents: %d %v", code, out)
	}
	// Stricter: saved.
	if code, out := grantPut(t, ps, "ana", org, levels.Agents, agents(1, 4)); code != http.StatusOK || out["message"] != "Saved." {
		t.Fatalf("ana, stricter: %d %v", code, out)
	}
	saved(org, agents(1, 4))
	// Looser: refused, saying what gets looser and who can.
	code, out := grantPut(t, ps, "ana", org, levels.Agents, agents(1, 8))
	if d := str(out["detail"]); code != http.StatusForbidden ||
		!strings.HasPrefix(d, "This change makes the repositories in this organization looser, so only an owner of acme on GitHub can make it.\nLooser: ") {
		t.Errorf("ana, looser: %d %v", code, out)
	}
	if l, _ := out["looser"].([]any); len(l) == 0 {
		t.Errorf("ana, looser: no looser lines: %v", out)
	}
	// Restoring the looser version before is a looser change too.
	code, cur := ps.call("ana", http.MethodGet, "/api/v1/levels/settings/agents?"+org, "")
	if code != http.StatusOK {
		t.Fatalf("ana reads: %d %v", code, cur)
	}
	code, out = ps.call("ana", http.MethodPut, "/api/v1/levels/settings/agents/restore?"+org, fmt.Sprintf(`{"version":%d}`, int64(cur["version"].(float64))))
	if code != http.StatusForbidden || !strings.HasPrefix(str(out["detail"]), "This change makes the repositories in this organization looser") {
		t.Errorf("ana restores a looser version: %d %v", code, out)
	}
	saved(org, agents(1, 4))

	// No stricter direction, or one that steers merges: never a grant's.
	for _, tc := range []struct {
		s     levels.Setting
		value any
	}{{levels.Label, "agent-task"}, {levels.Instructions, "Be brief."}, {levels.Reviewers, []string{"robot"}}} {
		if code, out := grantPut(t, ps, "ana", org, tc.s, tc.value); code != http.StatusForbidden || out["detail"] != needsOwner {
			t.Errorf("ana sets %s: %d %v", tc.s, code, out)
		}
	}

	// Merge rules: stricter answers to the three questions are saved;
	// hand-written rules can't be compared exactly.
	if code, out := grantPut(t, ps, "owner", org, levels.Merge, answersRules(mergerule.MergeOnlyDocs)); code != http.StatusOK {
		t.Fatalf("owner sets merge rules: %d %v", code, out)
	}
	if code, out := grantPut(t, ps, "ana", org, levels.Merge, answersRules(mergerule.MergeNothing)); code != http.StatusOK {
		t.Errorf("ana, stricter merge rules: %d %v", code, out)
	}
	if code, out := grantPut(t, ps, "ana", org, levels.Merge, answersRules(mergerule.MergeEverything)); code != http.StatusForbidden ||
		!strings.HasPrefix(str(out["detail"]), "This change makes the repositories in this organization looser") {
		t.Errorf("ana, looser merge rules: %d %v", code, out)
	}
	own := mergerule.Policy{Rules: []mergerule.Rule{{Name: "Tests not passing", When: mergerule.Cond{CI: mergerule.NotPassing}, Then: mergerule.Outcome{Kind: mergerule.Never}}},
		Default: mergerule.Outcome{Kind: mergerule.Never}}
	if code, out := grantPut(t, ps, "ana", org, levels.Merge, own); code != http.StatusForbidden || out["detail"] != unsure {
		t.Errorf("ana, hand-written merge rules: %d %v", code, out)
	}

	// Locks.
	// "Only stricter" only adds a floor: saved.
	if preview, code, out := grantLock(t, ps, "ana", org, levels.Agents, "stricter"); preview["blocked"] != nil || code != http.StatusOK {
		t.Errorf("ana, only stricter: %v; %d %v", preview, code, out)
	}
	// Unlocking is never a grant's.
	if _, code, out := grantLock(t, ps, "ana", org, levels.Agents, "open"); code != http.StatusForbidden || out["detail"] != needsOwner {
		t.Errorf("ana unlocks: %d %v", code, out)
	}
	// With nothing below stricter than acme's value, locking is stricter.
	if preview, code, out := grantLock(t, ps, "ana", org, levels.Agents, "locked"); preview["blocked"] != nil || code != http.StatusOK {
		t.Errorf("ana locks, nothing looser: %v; %d %v", preview, code, out)
	}
	// A lock on a setting with no stricter direction replaces the values
	// below: never a grant's.
	if code, out := grantPut(t, ps, "owner", org, levels.Label, "agent-task"); code != http.StatusOK {
		t.Fatalf("owner sets the label: %d %v", code, out)
	}
	if preview, code, out := grantLock(t, ps, "ana", org, levels.Label, "locked"); preview["blocked"] != needsOwner || code != http.StatusForbidden || out["detail"] != needsOwner {
		t.Errorf("ana locks the label: %v; %d %v", preview, code, out)
	}

	// Roles reach down: ana makes the repository stricter, and not
	// looser.
	if code, out := grantPut(t, ps, "ana", "repo=acme/app", levels.MaxPerHour, 1); code != http.StatusOK {
		t.Errorf("ana, the repository: %d %v", code, out)
	}
	if code, out := grantPut(t, ps, "ana", "repo=acme/app", levels.Label, "x"); code != http.StatusForbidden || out["detail"] != "Only an admin of acme/app on GitHub can make this change." {
		t.Errorf("ana, the repository's label: %d %v", code, out)
	}

	// A Viewer reads the level and changes nothing.
	if code, out := ps.call("bob", http.MethodGet, "/api/v1/levels/settings/agents?"+org, ""); code != http.StatusOK {
		t.Errorf("bob reads: %d %v", code, out)
	}
	if code, out := grantPut(t, ps, "bob", org, levels.Agents, agents(1, 2)); code != http.StatusForbidden || out["detail"] != "Only the admins of acme on GitHub can change them." {
		t.Errorf("bob, stricter: %d %v", code, out)
	}
	saved(org, agents(1, 4))

	// The code host's owner keeps today's behaviour: looser is saved, with
	// its "Looser:" lines.
	if code, out := grantPut(t, ps, "owner", org, levels.Agents, agents(1, 8)); code != http.StatusOK || out["looser"] == nil {
		t.Errorf("owner, looser: %d %v", code, out)
	}
}

// A grant can't compare a value it can't be sure of: usage budgets, which
// add up across levels, count as not sure.
func TestGrantCompare(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		s            levels.Setting
		from, to     any
		looser, sure bool
	}{
		{"fewer agents", levels.Agents, levels.AgentRange{Fewest: 1, Most: 4}, levels.AgentRange{Fewest: 1, Most: 3}, false, true},
		{"more agents", levels.Agents, levels.AgentRange{Fewest: 1, Most: 4}, levels.AgentRange{Fewest: 1, Most: 5}, true, true},
		{"risky files added to none", levels.RiskyFiles, nil, []string{"db/**"}, false, true},
		{"risky files removed", levels.RiskyFiles, []string{"db/**"}, []string{}, true, true},
		{"a number set nowhere before", levels.MaxPerHour, nil, 3, true, false},
		{"budgets", levels.UsageBudgets, nil, nil, true, false},
		{"merge rules read back", levels.Merge, answersRules(mergerule.MergeOnlyDocs), answersRules(mergerule.MergeNothing), false, true},
		{"merge rules hand-written", levels.Merge, answersRules(mergerule.MergeOnlyDocs), mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.Never}}, true, false},
	} {
		if looser, sure := grantCompare(tc.s, tc.from, tc.to); looser != tc.looser || sure != tc.sure {
			t.Errorf("%s: looser %v sure %v, want %v %v", tc.name, looser, sure, tc.looser, tc.sure)
		}
	}
}
