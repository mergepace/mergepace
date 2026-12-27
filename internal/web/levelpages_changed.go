package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Everything changed here (#5086; trust design section 6,
// docs/design/projects "History and audit") ----
//
// Under Recent changes here, a section lists every audit entry of the level
// kept (store.AuditKeep), 50 at a time with "Show older": who, when and
// what. Restore stays on Recent changes. It shows to whoever may open the
// workspace's pages, filtered per viewer: an entry's free text (a move's preview
// lines, "Looser:" lines, a deleted project's note) can name repositories,
// rules for agents and budget amounts the viewer may not see, so it shows
// in full to the level's admins only (the code host role, asked fresh,
// which sees all of them); everyone else gets its first, fixed words, and
// an entry about a repository they can't read (or one Mergepace can't
// tell) says "A repository you can't see was moved" with no name. Nothing
// unknown shows more than its kind (fail closed).

// Words of the fold.
const (
	auditNone       = "Nothing has changed here yet."
	auditUnreadable = "Couldn't read the changes. Reload the page in 1 minute."
	auditCutHint    = "Some entries are shortened here: the admins of %s see each one in full."
)

// auditStore is what the fold reads (store.DB).
type auditStore interface {
	AuditPage(ctx context.Context, level levels.Ref, before store.AuditCursor, limit int) ([]store.AuditLine, store.AuditCursor, error)
}

// auditView is the fold, or one page of it ("Show older" swaps the next
// page in for its link).
type auditView struct {
	uiMsg
	Rows    []uiRow
	Problem string
	None    string
	// Hint says some entries were shortened for this viewer.
	Hint string
	// Open is true when the address asked for a page (a plain "Show
	// older"), so the fold shows open.
	Open bool
	// MoreHref is "Show older" without script, MorePart with htmx (the
	// next page alone); "" at the end.
	MoreHref, MorePart string
	// Download is Download (CSV): every entry of the fold, as this viewer
	// reads them (export.go, levelExport).
	Download string
	// NotInPlan shows in place of Download when the plan doesn't include
	// the audit log download (#719), or can't be read. The fold itself
	// stays for every plan.
	NotInPlan *uiNotice
}

// levelAudit is the fold at c's level for this viewer, from the page the
// address's audit names (the newest without one); nil when this server
// keeps no audit (no database). admin is the fresh code host role check
// (the page's CanEdit); place names the level ("workspace acme") and at is the
// address of a page of it, up to its cursor (auditPageAt).
func (s *Server) levelAudit(ctx context.Context, r *http.Request, c *levelCall, at string, admin bool, place string) *auditView {
	db := c.db
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	as, ok := db.(auditStore)
	if !ok {
		return nil
	}
	before := store.AuditCursor(r.URL.Query().Get("audit"))
	v := &auditView{None: auditNone, Open: r.URL.Query().Has("audit"), Download: levelExportHref(c)}
	ctx, cancel := context.WithTimeout(ctx, recentChangesWait)
	defer cancel()
	if n := planNotice(c.target.Owner, plans.AuditLog, planIncludes(ctx, s.orgCaps(), s.Plans, c.target.Owner, plans.AuditLog)); n != nil {
		v.Download, v.NotInPlan = "", n
	}
	list, next, err := as.AuditPage(ctx, c.ref, before, store.AuditPageMost)
	if err != nil {
		s.Log.Warn("level page: couldn't read the audit", "owner", c.target.Owner, "err", err)
		v.Problem = auditUnreadable
		return v
	}
	cut := false
	for _, e := range list {
		text, short := s.auditText(r, e, admin)
		cut = cut || short
		v.Rows = append(v.Rows, uiRow{Title: text, LineHTML: cells(cellText(recentWho(e.By)+" · "), when(e.At))})
	}
	if cut {
		v.Hint = fmt.Sprintf(auditCutHint, place)
	}
	if next != "" {
		q := "audit=" + url.QueryEscape(string(next))
		v.MoreHref, v.MorePart = at+q+"#audit", at+q
	}
	return v
}

// levelExportHref is the download of c's level's changes as CSV.
func levelExportHref(c *levelCall) string {
	q := url.Values{"org": {c.target.Owner}, "what": {"audit"}, "format": {"csv"}}
	if c.ref.Kind == levels.Group {
		q.Set("project", c.ref.ID)
	}
	return "/api/v1/export?" + q.Encode()
}

// auditRepoWhat are the entries about repositories, with the words of one
// the viewer can't see.
var auditRepoWhat = map[string]string{
	"repository added":       "A repository you can't see was added.",
	"repository removed":     "A repository you can't see was removed.",
	"repository moved":       "A repository you can't see was moved.",
	"repository left":        "A repository you can't see left this group.",
	"repository transferred": "A repository you can't see was transferred.",
	"repository renamed":     "A repository you can't see was renamed.",
	"settings copy given up": "Mergepace couldn't move the saved settings of a repository you can't see.",
	"settings copy done":     "Mergepace moved the saved settings of a repository you can't see.",
	"launchers paused":       "The launchers of a repository you can't see were paused.",
}

// auditFixed are the entries whose words are fixed and name nothing a
// viewer of the level can't see (project names show on Projects).
var auditFixed = map[string]bool{
	"project made": true, "project renamed": true, "project gone": true,
	"organization renamed": true, "app uninstalled": true, "app installed again": true, "launcher secrets deleted": true,
}

// auditText is entry e's words for this viewer, and whether they are
// shorter than the entry (see the fold's comment above).
func (s *Server) auditText(r *http.Request, e store.AuditLine, admin bool) (string, bool) {
	if admin {
		return e.Summary, false
	}
	if hidden, ok := auditRepoWhat[e.What]; ok {
		names, known := auditRepos(e)
		if !known || len(s.levelRepos(r, names)) != len(names) {
			return hidden, true
		}
		text := e.Summary
		switch e.What {
		case "repository added", "repository removed", "repository left":
			// Fixed words naming only the repository and the project.
		case "repository moved":
			text = "Moved " + strings.Join(names, ", ") + "."
		case "repository transferred":
			text = "Transferred " + strings.Join(names, ", ") + "."
		default:
			text = upperFirst(e.What) + ": " + strings.Join(names, ", ") + "."
		}
		return text, text != e.Summary
	}
	if d, ok := levels.Lookup(levels.Setting(e.What)); ok {
		head := auditSettingHead(e.Level, d, e.Summary)
		return head, head != e.Summary
	}
	switch {
	case auditFixed[e.What]:
		return e.Summary, false
	case e.What == "project deleted":
		return "Deleted group " + auditProject(e) + ".", true
	case e.What == "project brought back":
		return "Brought back group " + auditProject(e) + ".", true
	}
	return upperFirst(e.What) + ".", true
}

// auditRepos is the repositories entry e is about, by the name it had then;
// known is false when Mergepace can't tell them all.
func auditRepos(e store.AuditLine) (names []string, known bool) {
	if e.What == "repository left" {
		// Written at the project only: its words start with the name.
		name, _, ok := strings.Cut(e.Summary, " left group ")
		if !ok { // as written while groups were called projects
			name, _, ok = strings.Cut(e.Summary, " left project ")
		}
		owner, repo, _ := strings.Cut(name, "/")
		if !ok || !github.ValidRepo(owner, repo) {
			return nil, false
		}
		return []string{name}, true
	}
	if e.AlsoCut {
		return nil, false
	}
	for _, l := range e.Also {
		if l.Kind == levels.Repo {
			names = append(names, l.Name)
		}
	}
	return names, len(names) > 0
}

// auditProject names the project of a project's entry: the level's own,
// or at the organization the project the same entry was written at.
func auditProject(e store.AuditLine) string {
	if e.Level.Kind == levels.Group {
		return e.Level.Name
	}
	for _, l := range e.Also {
		if l.Kind == levels.Group {
			return l.Name
		}
	}
	return "(name not known)"
}

// auditSettingHead is a setting entry's first, fixed words: the words a
// value, a lock, a restore or the copy to levels starts with (levelSummary,
// lockSummary), without the lines after them; "Name: changed." when it
// starts with none of them.
func auditSettingHead(at levels.Ref, d levels.Def, summary string) string {
	heads := []string{
		levelSummary(at, d, store.SetValue, nil), levelSummary(at, d, store.UseParent, nil),
		lockSummary(at, d, levels.Locked), lockSummary(at, d, levels.Stricter), lockSummary(at, d, levels.Open),
		d.Name + ": restored the version before for " + levelName(at) + ".", levels.CopySummary,
	}
	if at.Kind == levels.Group { // as written while groups were called projects
		summary = strings.Replace(summary, "project "+at.Name, levelName(at), 1)
	}
	for _, h := range heads {
		if summary == h || strings.HasPrefix(summary, h+" ") {
			return h
		}
	}
	return d.Name + ": changed."
}
