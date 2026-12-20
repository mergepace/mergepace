package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// An admin of acme sees the page, its tabs, Rules with each value's
// marker, and Change on each value they may change; How much shows its own
// card.
func TestOrgPageForAdmins(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	code, page := o.get("/w/acme")
	if code != http.StatusOK {
		t.Fatalf("GET /w/acme: %d\n%s", code, page)
	}
	wantIn(t, "rules", page, "Organization: acme", `href="/w/acme/projects"`, `href="/w/acme/rules" aria-current="page"`, `href="/w/acme/team"`,
		"1 repository you can see here follows these rules.", "Nothing is set here yet",
		"Rules for every repository here", "Nothing merges while tests fail", "Always", "🔒 Locked by this server",
		"When tests pass", "Merge safety", "Risky files", "Agents take tasks", "From this server",
		"Below this level: Repositories may set anything", "Recent changes here", "No changes yet.",
		`href="?change=mode#row-mode"`)
	wantNotIn(t, "rules", page, "How work is handed out", "Save the lock")
	if code, page := o.get("/w/acme/team"); code != http.StatusOK || !strings.Contains(page, "How much agents may do, for every repository here") ||
		strings.Contains(page, "Rules for every repository here") {
		t.Errorf("how-much: %d, want the How much card alone:\n%s", code, page)
	}
	// Change opens the value's choices and the lock question; "only
	// stricter" only where a stricter direction exists.
	_, page = o.get("/w/acme/rules?change=mode")
	wantIn(t, "change mode", page, "Watch only", "Agents take tasks, people merge", "Agents take tasks and merge",
		"Below this level: can repositories in acme change this?", `value="stricter"`, "Save the lock")
	o.fl.put(apiOrg, levels.Label, levels.Entry{Value: "agents"})
	_, page = o.get("/w/acme/rules?change=risky_files")
	wantIn(t, "change risky files", page, "Which files are risky, one on each line", `value="stricter"`, "Mergepace's built-in list (")
	if code, _ := o.get("/o/acme/settings"); code != http.StatusMovedPermanently {
		t.Errorf("GET /o/acme/settings: %d, want a redirect to Rules", code)
	}
}

// A stricter value saves at once and says "Saved: X → Y" with Undo; a
// looser one asks "Looser:" first and saves nothing until "Use it". Each
// change shows in Recent changes here, with who and before → after, and
// Restore goes through the same path.
func TestOrgPageChangeValues(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	code, page := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"))
	if code != http.StatusOK {
		t.Fatalf("stricter mode: %d\n%s", code, page)
	}
	wantIn(t, "stricter", page, "Saved: Agents take tasks: Agents take tasks and merge → Watch only", ">Undo<",
		"Agents take tasks: not set → Watch only", "octo ·", "Set here")
	saves := o.fl.savesMade()
	if len(saves) != 1 || saves[0].level != apiOrg || saves[0].who.Login != "octo" || saves[0].changes[0].Value != settings.ModeWatch {
		t.Fatalf("saves: %+v", saves)
	}

	// Back to Full is looser: asked first.
	code, page = o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeFull, "v", "1"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 1 {
		t.Fatalf("looser mode: %d, %d saves; want a question and no save\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "looser", page, "Looser:", "Looser:", ">Use it<", "Keep Watch only")
	key := confirmOf(t, page)
	// A wrong key asks again.
	if _, page := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeFull, "v", "1", "confirm", "x")); len(o.fl.savesMade()) != 1 ||
		!strings.Contains(page, "Something changed since this question was shown") {
		t.Fatalf("wrong key: %d saves\n%s", len(o.fl.savesMade()), page)
	}
	code, page = o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeFull, "v", "1", "confirm", key))
	if code != http.StatusOK || len(o.fl.savesMade()) != 2 {
		t.Fatalf("Use it: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "use it", page, "Saved: Agents take tasks: Watch only → Agents take tasks and merge")

	// Restore puts Watch only back: stricter, so at once.
	code, page = o.post("/w/acme/rules", form("setting", "mode", "act", "restore", "v", "2"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 3 {
		t.Fatalf("restore: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "restore", page, "Restored: Agents take tasks: Agents take tasks and merge → Watch only")

	// A version that moved saves nothing.
	if code, page := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeHandOut, "v", "1")); code != http.StatusConflict ||
		len(o.fl.savesMade()) != 3 || !strings.Contains(page, "Someone else changed this at 14:02. Reload to see their change, then make yours again.") {
		t.Errorf("stale: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	// A choice the page doesn't offer saves nothing.
	if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", "everything", "v", "3")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 3 {
		t.Errorf("unknown choice: %d, %d saves", code, len(o.fl.savesMade()))
	}
	// Nor does a setting that isn't on the page.
	if code, _ := o.post("/w/acme/rules", form("setting", "label", "act", "set", "value", "x", "v", "0")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 3 {
		t.Errorf("other setting: %d, %d saves", code, len(o.fl.savesMade()))
	}

	// The merge rules: one of the four answers, without reviewers or the
	// brake (each a setting of its own).
	code, page = o.post("/w/acme/rules", form("setting", "merge", "act", "set", "value", "people_approve", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 4 {
		t.Fatalf("merge answer: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "merge", page, "Saved: Who may merge once tests pass:", "→ "+answerTitles["people_approve"])
	if p := o.fl.savesMade()[3].changes[0].Value; mergeCarriesOwn(p) {
		t.Errorf("merge rules saved with reviewers or the brake: %+v", p)
	}
}

// The lock question: each answer shows its confirmation (#216's preview)
// first, and changes the lock only once confirmed; an unlock lists what
// gets looser.
func TestOrgPageLockQuestion(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	code, page := o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "locked", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("lock: %d, %d saves; want the confirmation\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "lock confirm", page, "Nothing is saved yet:", ">Lock it<", "Keep it as it is")
	key := confirmOf(t, page)
	code, page = o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "locked", "v", "0", "confirm", key))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Op != store.SetLock || saves[0].changes[0].Lock != levels.Locked {
		t.Fatalf("lock confirmed: %d, %+v\n%s", code, saves, page)
	}
	wantIn(t, "locked", page, "Agents take tasks: Locked.", "Below this level: Locked", "Set here")

	// A value set below shows in the unlock's confirmation.
	o.fl.put(apiRepo, levels.Mode, levels.Entry{Value: settings.ModeFull})
	_, page = o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "open", "v", "1"))
	wantIn(t, "unlock confirm", page, ">Unlock it<", "acme/app")
	if len(o.fl.savesMade()) != 1 {
		t.Fatalf("unlock saved before it was confirmed")
	}
	// Something moved below since: asked again, nothing saved.
	key = confirmOf(t, page)
	o.fl.put(apiRepo, levels.Mode, levels.Entry{Value: settings.ModeHandOut})
	_, page = o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "open", "v", "1", "confirm", key))
	if len(o.fl.savesMade()) != 1 || !strings.Contains(page, "Something changed since this question was shown") {
		t.Fatalf("moved: %d saves\n%s", len(o.fl.savesMade()), page)
	}
	// "Only stricter" isn't offered where there's no stricter direction.
	if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "sideways", "v", "1")); code != http.StatusBadRequest {
		t.Errorf("unknown lock: %d", code)
	}
}

// Others see the answers as sentences: no Change, no lock question, and a
// post is refused whatever the page showed (fail closed), as is any
// token.
func TestOrgPageReadOnly(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.role(`{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`, http.StatusOK)
	code, page := o.get("/w/acme/rules")
	if code != http.StatusOK {
		t.Fatalf("GET: %d", code)
	}
	wantIn(t, "member", page, "Only the admins of acme on GitHub can change them.", "Below this level: Repositories may set anything")
	wantNotIn(t, "member", page, "?change=", "Save the lock")
	if _, page := o.get("/w/acme/rules?change=mode"); strings.Contains(page, "Save the lock") {
		t.Errorf("a member got the lock question")
	}
	if code, page := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("member's post: %d, %d saves\n%s", code, len(o.fl.savesMade()), page)
	}
	if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "lock", "lock", "locked", "v", "0")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("member's lock: %d", code)
	}
	o.role(acmeAdmin, http.StatusOK)
	if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"), bearer("shared-token")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
		t.Errorf("a token's post: %d, %d saves", code, len(o.fl.savesMade()))
	}
	// A code host that can't say who administers acme: no is the answer.
	o.role(`{"message":"boom"}`, http.StatusInternalServerError)
	if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusServiceUnavailable || len(o.fl.savesMade()) != 0 {
		t.Errorf("unchecked: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// The page's states, each in plain words with its one next action.
func TestOrgPageStates(t *testing.T) {
	t.Parallel()
	t.Run("no members permission", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.role(`{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		_, page := o.get("/w/acme")
		wantIn(t, "no members", page, `Mergepace can't tell who administers organization acme yet.`, `"Members: read"`)
		wantNotIn(t, "no members", page, "?change=")
	})
	t.Run("no database", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.app.UseLevels(func(context.Context) bool { return true }, nil)
		o.app.LevelsDB = nil
		code, page := o.get("/w/acme")
		if code != http.StatusOK {
			t.Fatalf("%d", code)
		}
		wantIn(t, "no database", page, levelsNoDBText)
		wantNotIn(t, "no database", page, "Rules for every repository here")
	})
	t.Run("no sign-in", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.app.Auth = nil
		_, page := o.get("/w/acme")
		wantIn(t, "no sign-in", page, levelsNeedSignInText, "Rules for every repository here")
		wantNotIn(t, "no sign-in", page, "?change=")
		if code, _ := o.post("/w/acme/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusForbidden || len(o.fl.savesMade()) != 0 {
			t.Errorf("post without sign-in: %d", code)
		}
	})
	t.Run("personal account", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		o.fl.ownerID = "1" // acme is octo's own account
		_, page := o.get("/w/acme")
		wantIn(t, "account", page, "Your account: acme", `href="?change=mode#row-mode"`)
		wantNotIn(t, "account", page, "Organization: acme")
	})
	t.Run("not one of theirs", func(t *testing.T) {
		t.Parallel()
		o := newLevelPageSite(t)
		for _, target := range []string{"/w/other", "/w/other/rules", "/w/..%2f"} {
			if code, _ := o.get(target); code != http.StatusNotFound {
				t.Errorf("GET %s: %d, want 404", target, code)
			}
		}
		if code, _ := o.post("/w/other/rules", form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0")); code != http.StatusNotFound || len(o.fl.savesMade()) != 0 {
			t.Errorf("post to another organization: %d", code)
		}
	})
}

// Markers from each level: set here, from this server, locked by this
// server (as text, with no Change).
func TestOrgPageMarkers(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.fl.put(apiOrg, levels.StopAfterBreak, levels.Entry{Value: "until_person", Lock: levels.Stricter})
	cfg := config.Default()
	cfg.Lock.Modes = map[string]string{"mode": config.LockLocked}
	o.app.Config = cfg // before the first page reads the server's level
	_, page := o.get("/w/acme/rules")
	row := func(id string) string {
		i := strings.Index(page, `id="`+id+`"`)
		if i < 0 {
			t.Fatalf("no row %s:\n%s", id, page)
		}
		j := strings.Index(page[i:], "</li>")
		return page[i : i+j]
	}
	wantIn(t, "set here", row("row-merge-stop_after_break"), "Set here", "Below this level: Only stricter", "?change=")
	wantIn(t, "from server", row("row-reviewers"), "From this server", "Repositories may set anything")
	locked := row("row-mode")
	wantIn(t, "locked by server", locked, "🔒 Locked by this server", "Whoever runs the server can change it.", "(by this server)")
	wantNotIn(t, "locked by server", locked, "?change=")
	// A post that tries anyway is refused, whatever the page showed.
	for _, f := range []url.Values{
		form("setting", "mode", "act", "set", "value", settings.ModeWatch, "v", "0"),
		form("setting", "mode", "act", "lock", "lock", "stricter", "v", "0"),
	} {
		if code, page := o.post("/w/acme/rules", f); code != http.StatusConflict || len(o.fl.savesMade()) != 0 ||
			!strings.Contains(page, "locked by this server's settings") {
			t.Errorf("%s under the server's lock: %d, %d saves\n%s", f.Get("act"), code, len(o.fl.savesMade()), page)
		}
	}
}

// "Try it" first asks which repository, then shows the page's rules as
// they combine for it, each with where its value comes from; a repository
// that isn't one of the level's is refused, never read.
func TestLevelPageTryIt(t *testing.T) {
	t.Parallel()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.Mode, levels.Entry{Value: settings.ModeHandOut, Lock: levels.Locked})
	o.fl.put(apiProject, levels.StopAfterBreak, levels.Entry{Value: "until_person"})
	o.fl.put(apiRepo, levels.Reviewers, levels.Entry{Value: []string{"rev-bot"}})
	_, page := o.get(projectPage + "/rules")
	wantIn(t, "question", page, "Try it: see these rules for one repository", `<option value="acme/app" selected>acme/app</option>`, `action="`+projectPage+`/rules#try-it"`)
	wantNotIn(t, "question", page, "these rules apply:")

	_, page = o.get(projectPage + "/rules?try=ACME/app")
	wantIn(t, "project try", page, "For acme/app, these rules apply:", "Locked by organization acme", "From project Mobile app",
		"Set by the repository itself", "rev-bot", `href="/r/acme/app/rules#try-it"`)

	_, page = o.get("/w/acme/rules?try=acme/app")
	wantIn(t, "org try", page, "For acme/app, these rules apply:", "Locked by organization acme")

	for _, target := range []string{projectPage + "/rules?try=acme/other", "/w/acme/rules?try=other/app"} {
		_, page := o.get(target)
		wantIn(t, target, page, "Pick one of the repositories here.")
		wantNotIn(t, target, page, "these rules apply:")
	}
}

// "Wait for a fresh base before merging" has a row on the organization's
// Rules tab, so a level can set it without the API: off is looser (asked
// first), on is stricter (#4908).
func TestOrgPageFreshBaseRow(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/rules")
	wantIn(t, "row", rowOf(t, page, "row-merge-fresh_base"), "Wait for a fresh base before merging", "<strong>On</strong>", "From this server")
	_, page = o.get("/w/acme/rules?change=merge.fresh_base")
	wantIn(t, "choices", rowOf(t, page, "row-merge-fresh_base"), "On", "Off")
	code, page := o.post("/w/acme/rules", form("setting", "merge.fresh_base", "act", "set", "value", "off", "v", "0"))
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
		t.Fatalf("off: %d, %d saves; want a question and no save\n%s", code, len(o.fl.savesMade()), page)
	}
	wantIn(t, "off asks", page, "Looser:", ">Use it<")
	code, page = o.post("/w/acme/rules", form("setting", "merge.fresh_base", "act", "set", "value", "off", "v", "0", "confirm", confirmOf(t, page)))
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Value != false {
		t.Fatalf("Use it: %d, saves %+v\n%s", code, saves, page)
	}
	if code, _ := o.post("/w/acme/rules", form("setting", "merge.fresh_base", "act", "set", "value", "maybe", "v", "1")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 1 {
		t.Errorf("unknown choice: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// "An approval counts after main is merged in" (#5062) and "Undo the merge
// by itself" (#5306) have a row on the organization's Rules tab too: off by
// default, on is looser (asked first, with its "Looser:" line), and a
// choice it doesn't know saves nothing.
func TestOrgPageOffSwitchRows(t *testing.T) {
	t.Parallel()
	for setting, title := range map[string]string{
		"merge.approval_carries_over": "An approval counts after main is merged in",
		"merge.auto_revert":           "Undo the merge by itself",
	} {
		o := newLevelPageSite(t)
		row := "row-" + strings.ReplaceAll(setting, ".", "-")
		_, page := o.get("/w/acme/rules")
		wantIn(t, setting+" row", rowOf(t, page, row), title, "<strong>Off</strong>", "From this server")
		code, page := o.post("/w/acme/rules", form("setting", setting, "act", "set", "value", "on", "v", "0"))
		if code != http.StatusOK || len(o.fl.savesMade()) != 0 {
			t.Fatalf("%s on: %d, %d saves; want a question and no save\n%s", setting, code, len(o.fl.savesMade()), page)
		}
		wantIn(t, setting+" on asks", page, "Looser:", ">Use it<")
		code, page = o.post("/w/acme/rules", form("setting", setting, "act", "set", "value", "on", "v", "0", "confirm", confirmOf(t, page)))
		saves := o.fl.savesMade()
		if code != http.StatusOK || len(saves) != 1 || saves[0].changes[0].Value != true {
			t.Fatalf("%s Use it: %d, saves %+v\n%s", setting, code, saves, page)
		}
		if code, _ := o.post("/w/acme/rules", form("setting", setting, "act", "set", "value", "maybe", "v", "1")); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 1 {
			t.Errorf("%s unknown choice: %d, %d saves", setting, code, len(o.fl.savesMade()))
		}
	}
}
