package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// lockBody is a lock's body: the lock, and the versions of a preview's
// answer (none for a preview).
func lockBody(t *testing.T, lock string, preview map[string]any) string {
	t.Helper()
	b := map[string]any{"lock": lock}
	if preview != nil {
		b["versions"] = preview["versions"]
	}
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// previewLines is a preview's lines.
func previewLines(m map[string]any) []string {
	var out []string
	list, _ := m["lines"].([]any)
	for _, l := range list {
		out = append(out, str(l))
	}
	return out
}

// A lock at the organization: its confirmation lists the lower levels that
// set their own value; a lock sent with versions that moved is refused
// with the new preview; the lock holds for the repository, which can't
// unlock it, and a project takes none (it holds no settings, #327); values
// below are kept, and one can be forgotten at its level; unlocking lists
// them again, looser ones first, and they apply again.
func TestLevelsAPILockAndUnlock(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	fl.put(apiOrg, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 2}})
	fl.put(apiRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 2, Most: 4}})
	const lockURL = "/api/v1/levels/settings/agents/lock?org=acme"
	const previewURL = "/api/v1/levels/settings/agents/lock/preview?org=acme"

	code, preview, _ := levelsCall(t, h, http.MethodPost, previewURL, lockBody(t, "locked", nil), signedIn)
	want := "Locking stops 1 lower level from using its own value: repository acme/app (2 to 4)."
	if code != http.StatusOK || strings.Join(previewLines(preview), "\n") != want || preview["lock"] != "open" || preview["to"] != "locked" {
		t.Fatalf("preview: %d %v", code, preview)
	}
	if v, _ := preview["versions"].([]any); len(v) != 2 {
		t.Fatalf("preview versions: %v, want this level's and the 1 below", preview["versions"])
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("the preview saved %d changes", n)
	}
	// A level below changed since the preview: refused, with the new one.
	fl.put(apiRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 2, Most: 5}})
	code, out, hd := levelsCall(t, h, http.MethodPut, lockURL, lockBody(t, "locked", preview), signedIn)
	problemOK(t, "moved", code, out, hd, http.StatusConflict, levelPreviewMovedText)
	again, _ := out["preview"].(map[string]any)
	if got := strings.Join(previewLines(again), "\n"); !strings.Contains(got, "repository acme/app (2 to 5)") {
		t.Errorf("the new preview: %q", got)
	}
	// Without versions at all: refused, never taken as "whatever is there".
	code, out, hd = levelsCall(t, h, http.MethodPut, lockURL, `{"lock": "locked"}`, signedIn)
	problemOK(t, "no versions", code, out, hd, http.StatusBadRequest, levelLockBodyText)
	if n := len(fl.savesMade()); n != 0 {
		t.Fatalf("refused locks saved %d changes", n)
	}

	code, out, _ = levelsCall(t, h, http.MethodPut, lockURL, lockBody(t, "locked", again), signedIn)
	if code != http.StatusOK || out["lock"] != "locked" || !strings.HasPrefix(str(out["message"]), "Locked.") {
		t.Fatalf("lock: %d %v", code, out)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || saves[0].changes[0].Op != store.SetLock || saves[0].changes[0].Value != nil ||
		!strings.HasPrefix(saves[0].changes[0].Summary, "Agents at the same time: locked by organization acme. Locking stops 1 lower level") {
		t.Fatalf("lock saved %+v", saves)
	}

	// The lock holds for the repository.
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/settings?repo=acme%2Fapp", "", signedIn)
	if m := inForce(t, out, levels.Agents); code != http.StatusOK || fromOf(m) != "org github.com:50 acme" || m["locked_by"] == nil {
		t.Fatalf("in force after the lock: %d %v", code, m)
	}
	// A project takes no lock any more (#326).
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/agents/lock/preview?project="+apiProjectID, lockBody(t, "locked", nil), signedIn)
	problemOK(t, "the project", code, out, hd, http.StatusGone, store.ErrProjectNoSettings.Error())
	// Kept, not deleted; "Use the locked value and forget mine" removes the
	// repository's.
	if e := fl.level(apiRepo).Level.Settings[levels.Agents]; e.Value != (levels.AgentRange{Fewest: 2, Most: 5}) {
		t.Fatalf("the repository's value after the lock: %+v, want it kept", e)
	}
	if code, out, _ := levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/agents?repo=acme%2Fapp&version=2", "", signedIn); code != http.StatusOK || out["set"] != false {
		t.Fatalf("forget mine: %d %v", code, out)
	}

	// Unlocking: the repository's 1 to 3, saved again under the lock, is
	// looser than the locked 1 to 2.
	fl.put(apiRepo, levels.Agents, levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 3}})
	code, preview, _ = levelsCall(t, h, http.MethodPost, previewURL, lockBody(t, "open", nil), signedIn)
	wantLines := []string{
		"Looser: repository acme/app's own value of agents at the same time applies again (1 to 3); it is looser than the locked value (1 to 2).",
		"Unlocking lets 1 lower level use its own value again: repository acme/app (1 to 3).",
	}
	if code != http.StatusOK || strings.Join(previewLines(preview), "\n") != strings.Join(wantLines, "\n") || preview["looser"] != true {
		t.Fatalf("unlock preview: %d %v", code, preview)
	}
	code, out, _ = levelsCall(t, h, http.MethodPut, lockURL, lockBody(t, "open", preview), signedIn)
	if code != http.StatusOK || out["lock"] != "open" {
		t.Fatalf("unlock: %d %v", code, out)
	}
	if s := fl.savesMade(); !strings.Contains(s[len(s)-1].changes[0].Summary, "Looser: repository acme/app") {
		t.Errorf("the unlock's one line has no Looser: line: %q", s[len(s)-1].changes[0].Summary)
	}
	_, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/settings?repo=acme%2Fapp", "", signedIn)
	if m := inForce(t, out, levels.Agents); fromOf(m) != "repo github.com:9 acme/app" || m["locked_by"] != nil {
		t.Fatalf("in force after the unlock: %v", m)
	}
}

func mustLookup(t *testing.T, s levels.Setting) levels.Def {
	t.Helper()
	d, ok := levels.Lookup(s)
	if !ok {
		t.Fatalf("no setting %s", s)
	}
	return d
}

// Locks refused: "only stricter" for a setting without a stricter
// direction, at a repository, with nothing to lock, for a person who may
// not change the level, and with an access key.
func TestLevelsAPILockRefusals(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	fl.put(apiOrg, levels.Label, levels.Entry{Value: "org-ready"})
	code, out, hd := levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", lockBody(t, "stricter", nil), signedIn)
	problemOK(t, "stricter label", code, out, hd, http.StatusUnprocessableEntity,
		"Task label has no stricter direction, so lower levels can either change it or not: lock it, or leave it open.")
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?repo=acme%2Fapp", lockBody(t, "locked", nil), signedIn)
	problemOK(t, "at a repository", code, out, hd, http.StatusUnprocessableEntity, levelRepoLockText)
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", lockBody(t, "shut", nil), signedIn)
	problemOK(t, "an unknown lock", code, out, hd, http.StatusBadRequest, levelLockBodyText)
	code, out, hd = levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/reviewers/lock/preview?org=acme", lockBody(t, "locked", nil), signedIn)
	problemOK(t, "nothing to lock", code, out, hd, http.StatusUnprocessableEntity,
		"Trusted reviewer accounts isn't set anywhere yet, so there's no value to lock. Set it here first, then lock it.")
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label/lock?org=acme", `{"lock": "locked", "versions": []}`, bearer("shared-token"))
	problemOK(t, "an access key", code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
	answer("octo", `{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`, http.StatusOK)
	if code, _, _ := levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", lockBody(t, "locked", nil), signedIn); code != http.StatusForbidden {
		t.Errorf("a member's preview: %d, want 403", code)
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Errorf("refusals saved %d changes", n)
	}
}

// "Restore the previous version" puts back the value before the last
// change, checked as a PUT of it; restoring again undoes it; a version
// that moved, or a last change that was to the lock, is refused.
func TestLevelsAPIRestore(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	const url = "/api/v1/levels/settings/label?org=acme"
	const restore = "/api/v1/levels/settings/label/restore?org=acme"
	for i, v := range []string{"one", "two"} {
		if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, v, float64(i)), signedIn); code != http.StatusOK {
			t.Fatalf("PUT %s: %d %v", v, code, out)
		}
	}
	code, out, hd := levelsCall(t, h, http.MethodPut, restore, `{"version": 1}`, signedIn)
	problemOK(t, "an older version", code, out, hd, http.StatusConflict, (&store.ConflictError{}).Error())
	code, out, hd = levelsCall(t, h, http.MethodPut, restore, `{}`, signedIn)
	problemOK(t, "no version", code, out, hd, http.StatusBadRequest, levelRestoreBodyText)

	code, out, _ = levelsCall(t, h, http.MethodPut, restore, `{"version": 2}`, signedIn)
	if code != http.StatusOK || out["value"] != "one" || out["version"] != float64(3) || out["message"] != "Restored the previous version." {
		t.Fatalf("restore: %d %v", code, out)
	}
	if s := fl.savesMade(); s[len(s)-1].changes[0].Summary != "Task label: restored the version before for organization acme." {
		t.Errorf("the restore's one line: %q", s[len(s)-1].changes[0].Summary)
	}
	// Undo the restore.
	if code, out, _ := levelsCall(t, h, http.MethodPut, restore, `{"version": 3}`, signedIn); code != http.StatusOK || out["value"] != "two" || out["version"] != float64(4) {
		t.Fatalf("undo the restore: %d %v", code, out)
	}
	// Back before the first value: the project uses the level above's.
	fl.put(apiOrg, levels.Instructions, levels.Entry{Value: "Be brief."})
	fl.mu.Lock()
	fl.history["org|github.com:50|instructions"] = []store.HistoryEntry{{Version: 1, LockBefore: levels.Open}}
	fl.mu.Unlock()
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/instructions/restore?org=acme", `{"version": 1}`, signedIn); code != http.StatusOK || out["set"] != false {
		t.Fatalf("restore to not set: %d %v", code, out)
	}
	// The last change was to the lock: answered by the lock question.
	_, preview, _ := levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", lockBody(t, "locked", nil), signedIn)
	if code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label/lock?org=acme", lockBody(t, "locked", preview), signedIn); code != http.StatusOK {
		t.Fatalf("lock: %d %v", code, out)
	}
	code, out, hd = levelsCall(t, h, http.MethodPut, restore, `{"version": 5}`, signedIn)
	problemOK(t, "after a lock", code, out, hd, http.StatusConflict, "Task label was last changed here by its lock. Answer the lock question again instead of restoring.")
	// Nothing earlier kept.
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/claim_minutes/restore?org=acme", `{"version": 0}`, signedIn)
	problemOK(t, "nothing kept", code, out, hd, http.StatusNotFound, "Take a task back after has no earlier version here to restore.")
}

// A restore by someone who may read the level but not change it, or with
// an access key, is refused as a lock is, before any history is read: no
// "no earlier version", "changed by its lock" or version answer (#4358).
func TestLevelsAPIRestoreRefusedFirst(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	const url = "/api/v1/levels/settings/label?org=acme"
	for i, v := range []string{"one", "two"} {
		if code, out, _ := levelsCall(t, h, http.MethodPut, url, putBody(t, v, float64(i)), signedIn); code != http.StatusOK {
			t.Fatalf("PUT %s: %d %v", v, code, out)
		}
	}
	saved := len(fl.savesMade())
	answer("octo", acmeMember, http.StatusOK)
	// The text a member's refused lock gets.
	lcode, lock, _ := levelsCall(t, h, http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", lockBody(t, "locked", nil), signedIn)
	if lcode != http.StatusForbidden || lock["detail"] == "" {
		t.Fatalf("a member's lock: %d %v", lcode, lock)
	}
	fl.mu.Lock()
	fl.noHistory = t
	fl.mu.Unlock()
	for _, tc := range []struct{ name, setting, body string }{
		{"the version now", "label", `{"version": 2}`},
		{"an older version", "label", `{"version": 1}`},
		{"nothing kept", "claim_minutes", `{"version": 0}`},
	} {
		target := "/api/v1/levels/settings/" + tc.setting + "/restore?org=acme"
		code, out, hd := levelsCall(t, h, http.MethodPut, target, tc.body, signedIn)
		problemOK(t, "member, "+tc.name, code, out, hd, http.StatusForbidden, str(lock["detail"]))
		code, out, hd = levelsCall(t, h, http.MethodPut, target, tc.body, signedIn, bearer("shared-token"))
		problemOK(t, "access key, "+tc.name, code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
	}
	if n := len(fl.savesMade()); n != saved {
		t.Errorf("refused restores saved %d changes", n-saved)
	}
}

// "Use the parent value" at the level that locks the setting is refused
// with the sentence saying what to do, 409 and no "try again" (#216), by
// DELETE and by a restore back to not set; and the store's own refusal
// (store.ErrLockNeedsValue) is answered the same way.
func TestLevelsAPIUseParentUnderOwnLock(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	const want = "Organization acme locks Task label, and a lock needs a value here. Unlock it first, then use the level above's value."
	fl.put(apiOrg, levels.Label, levels.Entry{Value: "two", Lock: levels.Locked})
	saves := len(fl.savesMade())
	code, out, hd := levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/label?org=acme&version=1", "", signedIn)
	problemOK(t, "DELETE at the locking level", code, out, hd, http.StatusConflict, want)
	if hd.Get("Retry-After") != "" {
		t.Errorf("DELETE at the locking level: Retry-After %q, want none", hd.Get("Retry-After"))
	}
	// A restore back to before the first value, at the locking level.
	fl.mu.Lock()
	fl.history["org|github.com:50|label"] = []store.HistoryEntry{{Version: 1, LockBefore: levels.Locked}}
	fl.mu.Unlock()
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label/restore?org=acme", `{"version": 1}`, signedIn)
	problemOK(t, "restore to not set at the locking level", code, out, hd, http.StatusConflict, want)
	if n := len(fl.savesMade()); n != saves {
		t.Errorf("%d saves made, want none", n-saves)
	}
	fl.mu.Lock()
	e := fl.level(apiOrg).Level.Settings[levels.Label]
	fl.mu.Unlock()
	if e.Value != "two" || e.Lock != levels.Locked {
		t.Errorf("the project's label is now %+v, want kept", e)
	}
	// The store's refusal, as when the lock was set meanwhile.
	fl.mu.Lock()
	fl.saveErr = store.UseParentUnderOwnLock(apiOrg, "Task label")
	fl.mu.Unlock()
	fl.put(apiOrg, levels.Instructions, levels.Entry{Value: "Be brief."})
	code, out, hd = levelsCall(t, h, http.MethodDelete, "/api/v1/levels/settings/instructions?org=acme&version=1", "", signedIn)
	problemOK(t, "the store's refusal", code, out, hd, http.StatusConflict, want)
	if hd.Get("Retry-After") != "" {
		t.Errorf("the store's refusal: Retry-After %q, want none", hd.Get("Retry-After"))
	}
}

// A project's rules for agents and references are set by the workspace
// on each of its repositories since projects became groups (#326): the
// project's own take no change, before anything is read.
func TestLevelsAPIProjectRulesGone(t *testing.T) {
	t.Parallel()
	h, fl, answer, signedIn := ownerLevelsSite(t)
	answer("octo", acmeAdmin, http.StatusOK)
	a := agentrules.Block{Title: "Tests first", Text: "Every change ships with its tests."}
	style := agentrules.Reference{Source: "web", Address: "https://example.com/style", Title: "Style guide"}
	for _, tc := range []struct {
		setting string
		body    any
	}{{"agent_rules", []agentrules.Block{a}}, {"references", []agentrules.Reference{style}}} {
		for _, m := range []string{http.MethodGet, http.MethodPut} {
			code, out, hd := levelsCall(t, h, m, "/api/v1/levels/settings/"+tc.setting+"?project="+apiProjectID, putBody(t, tc.body, 0), signedIn)
			problemOK(t, m+" "+tc.setting, code, out, hd, http.StatusGone, store.ErrProjectNoSettings.Error())
		}
	}
	if n := len(fl.savesMade()); n != 0 {
		t.Errorf("%d saves, want none", n)
	}
}
