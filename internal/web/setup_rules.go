package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// The Setup rows "Rules for agents" and "References" (docs/design/projects,
// "Finding the gaps" › Repository). Both are optional: warnings that never
// count against "Setup is done" and block no task or merge. They are made
// from what is saved (the levels' rules, the references' saved states), so
// showing them reads nothing from the code host.

// setupRulesView is what the two rows offer.
type setupRulesView struct {
	// Links are the Rules for agents row's buttons.
	Links []setupLink
}

// rulesPageHere is where the repository's own rules for agents are added.
func rulesPageHere(repo string) string {
	return knowledgeAt(repo, "addrule")
}

// setupRulesRows are the two rows for repo, and what the first offers the
// viewer. A level that can't be read adds no row (fail closed: nothing
// is said that isn't known).
func (s *Server) setupRulesRows(r *http.Request, repo string, canEdit bool) ([]setupcheck.Row, *setupRulesView) {
	if s.Settings == nil {
		return nil, nil
	}
	ctx := r.Context()
	var rows []setupcheck.Row
	var view *setupRulesView
	server := agentrules.Server(s.serverAgentRules())
	if lv, ok := s.rulesLevels(ctx, repo, server); ok {
		if line, only := onlyServerRules(agentrules.Stack(lv...)); only {
			rows = append(rows, setupcheck.RulesRow(line))
			view = &setupRulesView{}
			if canEdit {
				view.Links = append(view.Links, setupLink{Text: "Add rules here", Href: rulesPageHere(repo)})
				// Not on a press's answer: the organization link asks the code
				// host who the person is there, and the next load shows it (#846).
				if r.Method != http.MethodPost && s.viewerOrgAdmin(ctx, r, repo) {
					view.Links = append(view.Links, setupLink{Text: "Set rules for the workspace", Href: s.orgPageKept(ctx, repo) + "/knowledge?open=addrule"})
				}
			}
		}
	}
	// References show to people who may change them, as on the Merging page;
	// the check is the viewer's own edit right, already known (no read).
	if canEdit {
		if row, ok := setupcheck.ReferencesRow(s.unreadableRefs(ctx, repo)); ok {
			rows = append(rows, row)
		}
	}
	return rows, view
}

// viewerOrgAdmin says whether the signed-in viewer is an admin of repo's
// organization (a personal account's owner counts). Without sign-in, or
// when it can't be told, it is no.
func (s *Server) viewerOrgAdmin(ctx context.Context, r *http.Request, repo string) bool {
	login, id := s.userID(r)
	if id <= 0 {
		return false
	}
	if strings.EqualFold(login, ownerOf(repo)) {
		return true
	}
	if keptHost(ctx) { // only the answers kept: never a call to the code host
		admin, _ := keptOrgAdmin(s, login, id, repo)
		return admin
	}
	admin, err := s.orgAdminOf(ctx, login, id, repo, false)
	return err == nil && admin
}

// keptOrgAdmin is orgAdminOf from the answers kept; known is false when they
// don't say.
func keptOrgAdmin(s *Server, login string, id int64, repo string) (admin, known bool) {
	if s.App == nil || login == "" || id <= 0 {
		return false, true
	}
	kept := func(key string) (string, bool) {
		s.permMu.Lock()
		defer s.permMu.Unlock()
		e, ok := s.permsCache().Get(key)
		age := s.Now().Sub(e.at)
		return e.perm, ok && age >= 0 && age < permTTL
	}
	if perm, ok := kept(permKey(login, id, repo, false)); !ok || perm != "admin" {
		return false, ok
	}
	role, ok := kept(orgRoleKey(ownerOf(repo), login, id))
	return ok && role == github.OrgAdmin, ok
}

// orgAdminKnown says whether viewerOrgAdmin can answer from what is kept.
func orgAdminKnown(s *Server, r *http.Request, repo string) bool {
	login, id := s.userID(r)
	if id <= 0 || strings.EqualFold(login, ownerOf(repo)) {
		return true
	}
	_, known := keptOrgAdmin(s, login, id, repo)
	return known
}

// unreadableRefs are the references in force for repo whose last saved
// read failed (agentrules.StateUnreadable), with the reason saved, and the
// page of the level that lists each. A level whose saved references can't
// be read lists none.
func (s *Server) unreadableRefs(ctx context.Context, repo string) []setupcheck.UnreadableRef {
	db := s.referenceStore()
	if db == nil {
		return nil
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	var out []setupcheck.UnreadableRef
	for _, lv := range s.referenceLevels(ctx, repo, s.repoOwnerOnce(ctx, repo)) {
		saved, err := db.References(ctx, lv.level, lv.at)
		if err != nil {
			s.Log.Warn("setup: couldn't read saved references", "repo", repo, "level", lv.level, "err", err)
			continue
		}
		listed := lv.listed
		if lv.level == store.RefLevelServer {
			listed = s.serverRefsShown(ctx, repo, listed, saved)
		}
		for _, ref := range listed {
			for _, st := range saved {
				if st.Reference.Key() != ref.Key() || st.State != agentrules.StateUnreadable {
					continue
				}
				out = append(out, setupcheck.UnreadableRef{Ref: ref.Ref(), Why: st.Problem, Level: lv.level,
					Name: lv.from.Name, Href: s.refLevelPage(ctx, repo, lv)})
			}
		}
	}
	return out
}

// refLevelPage is the Rules page of the level that lists a reference.
func (s *Server) refLevelPage(ctx context.Context, repo string, lv refLevel) string {
	switch lv.level {
	case store.RefLevelOrganization:
		return s.orgPageKept(ctx, repo) + "/knowledge?open=docs2"
	case store.RefLevelProject:
		return s.orgPageKept(ctx, repo) + "/p/" + url.PathEscape(lv.from.ID)
	}
	return knowledgeAt(repo, "docs2")
}

// refWhere says whose level lists a reference, in words.
func refWhere(u setupcheck.UnreadableRef) string {
	switch u.Level {
	case store.RefLevelOrganization:
		return "the workspace"
	case store.RefLevelProject:
		return "group " + u.Name
	case store.RefLevelServer:
		return "this server"
	}
	return "this repository"
}

// referencesWords is the References row's detail: each reference that
// can't be read, where it is listed and why.
func referencesWords(r setupcheck.Row) string {
	if r.Refs == nil {
		return r.Detail
	}
	var b strings.Builder
	for _, u := range r.Refs.Refs {
		b.WriteString(capitalize(strings.TrimRight(u.Why, ".")) + " (" + refWhere(u) + "). ")
	}
	return strings.TrimSpace(b.String() + r.Detail)
}

// referencesLinks are the References row's buttons: one "Fix the
// reference" for each level with one that can't be read.
func referencesLinks(r setupcheck.Row, edit bool) []setupLink {
	if r.Refs == nil || !edit {
		return nil
	}
	var out []setupLink
	seen := map[string]bool{}
	for _, u := range r.Refs.Refs {
		if seen[u.Href] {
			continue
		}
		seen[u.Href] = true
		text := "Fix the reference"
		if len(r.Refs.Refs) > 1 {
			text += " at " + refWhere(u)
		}
		out = append(out, setupLink{Text: text, Href: u.Href})
	}
	return out
}
