package web

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// levelRefsSite is the project page site whose organization lists a
// public page and a private repository folder and whose project lists a
// repository file, all pinned in db.
func levelRefsSite(t *testing.T) (*levelPageSite, *refsDB) {
	t.Helper()
	o, _ := newProjectPageSite(t)
	o.fl.put(apiOrg, levels.References, levels.Entry{Value: []agentrules.Reference{refOrgPage, refOrgGuides}})
	o.fl.put(apiProject, levels.References, levels.Entry{Value: []agentrules.Reference{refProject}})
	orgAt, projectAt := store.RefAt("acme", apiOrg.ID), store.RefAt("acme", apiProject.ID)
	pinned := func(id int64, r agentrules.Reference) store.StoredReference {
		return store.StoredReference{ID: id, Reference: r, Pinned: agentrules.Pinned{Pin: "pin" + fmt.Sprint(id), PinnedText: "text", State: agentrules.StatePinned}}
	}
	db := &refsDB{at: map[string][]store.StoredReference{
		store.RefLevelOrganization + " " + orgAt: {pinned(20, refOrgPage), pinned(21, refOrgGuides)},
		store.RefLevelProject + " " + projectAt:  {pinned(30, refProject)},
	}}
	o.app.Launch.Store = db
	return o, db
}

// On a project's page a reference shows only to the level's admins, or to
// a viewer with live code host write on one of its repositories where it
// is served: write on a public repository shows only the public page, a
// reader sees none. The rest count as "N references not shown", with no
// titles, addresses or pins.
func TestLevelReferencesShownPerViewer(t *testing.T) {
	t.Parallel()
	o, _ := levelRefsSite(t)
	_, page := o.get(projectPage + "/rules")
	fold := agentRulesFold(t, page)
	wantIn(t, "admin", fold, "Org handbook", "Design notes", `<span class="ui-pill">from organization acme</span>`,
		`name="ref_title.0" value="Mobile architecture"`, `id="new_ref_address"`, "must be in organization acme")
	wantNotIn(t, "admin", fold, "not shown")

	// member is the section for a member of acme with perm on acme/app,
	// which is private or not.
	member := func(perm string, private bool) string {
		t.Helper()
		o, _ := levelRefsSite(t)
		o.role(acmeMember, http.StatusOK)
		o.perm(perm)
		o.app.keepRepoFacts("acme/app", private, 50)
		_, page := o.get(projectPage + "/rules")
		return agentRulesFold(t, page)
	}
	all := []string{"Org handbook", "Design notes", "Mobile architecture", "docs.example.com/org", "acme/handbook", "acme/mobile", "pin2", "pin3", "<form"}
	fold = member("read", true)
	wantIn(t, "reader", fold, "3 references not shown: only people who can push to a repository here see them.")
	wantNotIn(t, "reader", fold, all...)

	fold = member("write", false)
	wantIn(t, "writer on a public repository", fold, "Org handbook", "2 references not shown")
	wantNotIn(t, "writer on a public repository", fold, "Design notes", "Mobile architecture", "acme/handbook", "acme/mobile", "<form")

	fold = member("write", true)
	wantIn(t, "writer on a private repository", fold, "Org handbook", "Design notes", "Mobile architecture")
	wantNotIn(t, "writer on a private repository", fold, "not shown", "<form")
}

// An organization's admin adds a reference through the repository's form:
// saved as the organization's references setting with who added it set by
// Mergepace, and saved for reading where its references are kept. A
// repository file of another organization is refused, and so is one the
// person can't be shown to read; removing one asks "Looser:" first.
func TestLevelReferencesAdd(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	db := &refsDB{}
	o.app.Launch.Store = db
	add := levelRulesForm("0", "rv", "0", "new_ref_source", "web", "new_ref_address", "https://docs.example.com/h", "new_ref_title", "Handbook")
	code, page := o.post("/w/acme/rules", add)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || len(saves[0].changes) != 1 || saves[0].changes[0].Setting != levels.References {
		t.Fatalf("add: %d, %+v\n%s", code, saves, page)
	}
	refs, _ := saves[0].changes[0].Value.([]agentrules.Reference)
	if len(refs) != 1 || refs[0].Title != "Handbook" || refs[0].AddedBy != "1" {
		t.Fatalf("saved %+v; want the handbook, added by octo (1)", refs)
	}
	if got := db.savedRefs(); len(got) != 1 || got[0].level != store.RefLevelOrganization || got[0].at != "acme/github.com:50" || len(got[0].refs) != 1 {
		t.Fatalf("saved for reading: %+v", got)
	}
	wantIn(t, "added", agentRulesFold(t, page), "Saved.", `name="ref_title.0" value="Handbook"`, `name="rv" value="1"`)

	for _, address := range []string{"other/handbook:docs", "acme/handbook:docs"} {
		code, page := o.post("/w/acme/rules", levelRulesForm("0", "rv", "1", "new_ref_source", "git", "new_ref_address", address, "new_ref_title", "Guides"))
		if code == http.StatusOK || len(o.fl.savesMade()) != 1 || !strings.Contains(page, "Nothing was saved.") {
			t.Errorf("%s: %d, %d saves", address, code, len(o.fl.savesMade()))
		}
		if address == "other/handbook:docs" && !strings.Contains(page, "other belongs to another organization. Copy the document into acme.") {
			t.Errorf("another organization's: %s", agentRulesFold(t, page))
		}
	}

	rm := levelRulesForm("0", "rv", "1", "ref_remove.0", "1")
	_, page = o.post("/w/acme/rules", rm)
	if len(o.fl.savesMade()) != 1 || !strings.Contains(agentRulesFold(t, page), "Looser:") {
		t.Fatalf("removed before Use it:\n%s", agentRulesFold(t, page))
	}
	rm.Set("confirm", rulesConfirm(t, page))
	if code, _ := o.post("/w/acme/rules", rm); code != http.StatusOK || len(o.fl.savesMade()) != 2 {
		t.Fatalf("remove: %d, %d saves", code, len(o.fl.savesMade()))
	}
	if got := db.savedRefs(); len(got) != 2 || len(got[1].refs) != 0 {
		t.Fatalf("after removing: %+v", got)
	}
	if code, _ := o.post("/w/acme/rules", levelRulesForm("0", "rv", "0", "new_ref_source", "web", "new_ref_address", "https://docs.example.com/x", "new_ref_title", "Late")); code != http.StatusConflict {
		t.Errorf("an old references version: %d, want 409", code)
	}
}

// The settings API saves an organization's references through the same
// checks: who added one is set by Mergepace, never as sent.
func TestLevelReferencesAPISetsAddedBy(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	db := &refsDB{}
	o.app.Launch.Store = db
	sent := []agentrules.Reference{{Source: "web", Address: "https://docs.example.com/h", Title: "Handbook", AddedBy: "999"}}
	code, out, _ := levelsCall(t, o.h, http.MethodPut, "/api/v1/levels/settings/references?org=acme", putBody(t, sent, 0), o.signedIn)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 {
		t.Fatalf("put: %d %v", code, out)
	}
	if refs, _ := saves[0].changes[0].Value.([]agentrules.Reference); len(refs) != 1 || refs[0].AddedBy != "1" {
		t.Fatalf("saved %+v; want added by octo (1)", refs)
	}
	if len(db.savedRefs()) != 1 {
		t.Fatalf("not saved for reading: %+v", db.savedRefs())
	}
	other := []agentrules.Reference{{Source: "git", Address: "other/handbook:docs", Title: "Guides"}}
	if code, _, _ := levelsCall(t, o.h, http.MethodPut, "/api/v1/levels/settings/references?org=acme", putBody(t, other, 1), o.signedIn); code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 1 {
		t.Errorf("another organization's: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// A held version of the organization's own reference is accepted on its
// page, with the move's audit at the organization's level.
func TestLevelReferencesAccept(t *testing.T) {
	t.Parallel()
	o, db := levelRefsSite(t)
	orgAt := store.RefLevelOrganization + " " + store.RefAt("acme", apiOrg.ID)
	db.at[orgAt][0].HeldPin, db.at[orgAt][0].HeldText, db.at[orgAt][0].State = "new1", "newer", agentrules.StateHeld
	db.accept = true
	_, page := o.get("/w/acme/rules")
	wantIn(t, "held", agentRulesFold(t, page), "New version of Org handbook waiting", `name="accept" value="20:new1"`)
	code, page := o.post("/w/acme/rules", form("setting", "agent_rules", "action", "save", "v", "0", "accept", "20:new1"))
	if code != http.StatusOK || len(db.accepted) != 1 || db.accepted[0] != apiOrg {
		t.Fatalf("accept: %d, %+v\n%s", code, db.accepted, agentRulesFold(t, page))
	}
	wantIn(t, "accepted", agentRulesFold(t, page), "now uses the new version")
	if code, _ := o.post("/w/acme/rules", form("setting", "agent_rules", "action", "save", "v", "0", "accept", "30:x")); code != http.StatusConflict {
		t.Errorf("accepting the project's reference on the organization's page: %d, want 409", code)
	}
}
