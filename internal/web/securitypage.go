package web

// The Security page (#5352, part 3 of #866; docs/design/launch/README.md,
// "A ready-made team", Security reviewer; under Rules › More, ui design's
// layout amendment of 2026-11-20): /r/{owner}/{name}/security. Only the
// repository's admins open it, asked fresh from the code host (with
// sign-in off, whoever runs the server, as canEdit says: the projects
// design's "Without sign-in with GitHub"), and only from the pages: a
// request with a key is refused. It lists the findings security reviewer
// runs sent (securityfindings.go), newest first: severity, title, files
// and when, each opening to its details with Copy, so an admin can paste
// it into the code host's private report by hand, and Dismiss, which
// removes it for everyone and records who did in Recent changes. The
// title and details are opened from their seals only here, for the admin
// who asked; they go in no log, error, event or notification.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/store"
)

// SecurityFindingPage is the part of the findings store the Security page
// reads and dismisses with (store.DB's). A SecurityFindingStore without it
// shows the page's "can't be read" line.
type SecurityFindingPage interface {
	SecurityFindings(ctx context.Context, repo string) ([]store.SecurityFinding, error)
	CountSecurityFindings(ctx context.Context, repo string) (int, error)
	DismissSecurityFinding(ctx context.Context, repo, id string) (severity string, found bool, err error)
}

var _ SecurityFindingPage = (*store.DB)(nil)

// securityDismissedName is a dismissal's name in Recent changes and the
// Report; it leads back to the Security page (unsavedMoves).
const securityDismissedName = "Security finding dismissed"

// securityWait bounds the page's reads and the dismissal.
const securityWait = 20 * time.Second

// The page's words.
const (
	msgSecurityKeys     = "The Security page is for people on Mergepace's pages: access keys, the server-wide access key and the connector can't open it. Open it in your browser, signed in."
	msgSecurityAdmins   = "Only the admins of %s can open its Security page. Ask one of them."
	msgSecurityUnread   = "Security findings can't be read right now. Try again in a minute."
	msgSecurityEmpty    = "No security findings. When a security reviewer finds something, it shows here, and only admins see it."
	msgSecurityDismiss  = "Mergepace didn't know which finding to dismiss. Reload the page and press Dismiss on it again."
	msgSecurityGone     = "That finding is already dismissed. The list below is up to date."
	msgSecurityNoDB     = "Security findings are kept in Mergepace's database with its secret key (MERGEPACE_TOKEN_KEY), and this server lacks one. Whoever runs it sets them up."
	msgSecuritySealed   = "Mergepace can't open this finding: its key is gone or changed. Dismiss it."
	msgSecurityTitleBad = "A finding Mergepace can't open"
)

// securityPath is the repository's Security page.
func securityPath(repo string) string { return repoPath(repo) + notify.SecurityPath }

// securityView is the Security page's data.
type securityView struct {
	Repo   string
	Rows   []uiRow
	Empty  *uiEmpty
	Notice *uiNotice
	// Problem is why the list can't be shown, when it can't.
	Problem string
}

// securityAdmin answers r when its person may not open repo's Security
// page, and says whether they may. Fail closed: a key, a person who isn't
// an admin, or an access check that can't be answered is refused.
func (s *Server) securityAdmin(w http.ResponseWriter, r *http.Request) (string, bool) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, msgSecurityKeys, http.StatusForbidden)
		return "", false
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return "", false
	}
	w.Header().Set("Cache-Control", "no-store")
	ok, problem := s.mayEdit(r.Context(), r, repo)
	if ok {
		return repo, true
	}
	code, msg := http.StatusForbidden, fmt.Sprintf(msgSecurityAdmins, repo)
	if problem != "" {
		code, msg = http.StatusServiceUnavailable, problem
	}
	w.WriteHeader(code)
	s.render(w, "home", "layout.html", s.page(r, pageData{Title: "No access", Repos: s.myRepos(r), Error: msg}))
	return "", false
}

// securityPage is GET /r/{owner}/{name}/security.
func (s *Server) securityPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.securityAdmin(w, r)
	if !ok {
		return
	}
	v := &securityView{Repo: repo}
	if r.URL.Query().Get("done") == "dismissed" {
		v.Notice = &uiNotice{Tone: toneOK, Text: "Dismissed. It's gone for everyone, and What changed here, in Settings, shows who dismissed it."}
	}
	s.renderSecurity(w, r, v, http.StatusOK)
}

// dismissSecurityPage is POST /r/{owner}/{name}/security/dismiss: Dismiss.
func (s *Server) dismissSecurityPage(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.securityAdmin(w, r)
	if !ok {
		return
	}
	v := &securityView{Repo: repo}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	id := strings.TrimSpace(r.PostFormValue("id"))
	st := s.securityStore()
	if st == nil {
		v.Notice = &uiNotice{Tone: toneBad, Text: msgSecurityNoDB}
		s.renderSecurity(w, r, v, http.StatusServiceUnavailable)
		return
	}
	if id == "" || len(id) > 100 {
		v.Notice = &uiNotice{Tone: toneBad, Text: msgSecurityDismiss}
		s.renderSecurity(w, r, v, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), securityWait)
	defer cancel()
	sev, found, err := st.DismissSecurityFinding(ctx, repo, id)
	switch {
	case err != nil:
		s.Log.Warn("security page: dismissing a finding", "repo", repo, "err", err)
		v.Notice = &uiNotice{Tone: toneBad, Text: "Mergepace couldn't dismiss it just now. Try again in a minute."}
		s.renderSecurity(w, r, v, http.StatusServiceUnavailable)
		return
	case !found:
		v.Notice = &uiNotice{Tone: toneWarn, Text: msgSecurityGone}
		s.renderSecurity(w, r, v, http.StatusConflict)
		return
	}
	login, _ := s.userID(r)
	// The line names the finding by its severity and ID only: its title
	// and details stay sealed.
	if s.Events != nil {
		s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.SettingChanged, Agent: pagePauseBy(login),
			Detail: events.SettingChangedDetail(false, securityDismissedName+": "+sev+" finding "+id)})
	}
	http.Redirect(w, r, securityPath(repo)+"?done=dismissed", http.StatusSeeOther)
}

// securityStore is the findings store the page reads, nil when there is
// none (no database) or no sealer to open them with.
func (s *Server) securityStore() SecurityFindingPage {
	if s.SecurityFindings == nil || s.Launch.Sealer == nil {
		return nil
	}
	st, _ := s.SecurityFindings.(SecurityFindingPage)
	return st
}

// securityWaits is how many findings of repo wait, for Needs you: 0 for
// anyone but the admins who may open the page, and when they can't be read.
// Where the code host isn't asked (keptHost), only an answer it gave within
// permTTL counts; the page itself always asks again.
func securityWaits(ctx context.Context, s *Server, r *http.Request, repo string) int {
	st := s.securityStore()
	if st == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(runsAsReadWait))
	defer cancel()
	n, err := st.CountSecurityFindings(ctx, repo)
	if err != nil {
		s.Log.Warn("needs you: counting security findings", "repo", repo, "err", err)
		return 0
	}
	if n == 0 {
		return 0 // nothing to ask about
	}
	if ok, err := s.editAccess(ctx, r, repo, false); err != nil || !ok {
		return 0
	}
	return n
}

func (s *Server) renderSecurity(w http.ResponseWriter, r *http.Request, v *securityView, code int) {
	ctx, cancel := context.WithTimeout(r.Context(), securityWait)
	defer cancel()
	st := s.securityStore()
	switch {
	case st == nil:
		v.Problem = msgSecurityNoDB
	default:
		list, err := st.SecurityFindings(ctx, v.Repo)
		if err != nil {
			s.Log.Warn("security page: reading findings", "repo", v.Repo, "err", err)
			v.Problem = msgSecurityUnread
			break
		}
		if len(list) == 0 {
			v.Empty = &uiEmpty{Text: msgSecurityEmpty}
		}
		for _, f := range list {
			v.Rows = append(v.Rows, s.securityRow(ctx, f))
		}
	}
	d := s.page(r, pageData{Title: "Security in " + v.Repo, Repo: v.Repo, Tab: tabRules, Security: v})
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "security", "layout.html", d)
}

// securityTones are the severities' pill tones.
var securityTones = map[string]string{"critical": toneBad, "high": toneBad, "medium": toneWarn}

// securityRow is one finding as a row: its title, files and when, its
// severity as a pill, its details folded with Copy, and Dismiss. A finding
// whose seal won't open says so, and can still be dismissed.
func (s *Server) securityRow(ctx context.Context, f store.SecurityFinding) uiRow {
	title, terr := s.Launch.Sealer.OpenContext(ctx, store.SecurityFindingSealID(f.ID, "title"), f.SealedTitle)
	details, derr := s.Launch.Sealer.OpenContext(ctx, store.SecurityFindingSealID(f.ID, "details"), f.SealedDetails)
	files := "no files named"
	if len(f.Files) > 0 {
		files = strings.Join(f.Files[:min(len(f.Files), 3)], ", ")
		if n := len(f.Files) - 3; n > 0 {
			files += fmt.Sprintf(" and %d more", n)
		}
	}
	row := uiRow{Title: title, LineHTML: cells(cellText(files+" · "), when(f.At)), ID: "finding-" + f.ID,
		Pill: &uiPill{Text: strings.ToUpper(f.Severity[:1]) + f.Severity[1:], Tone: securityTones[f.Severity]},
		Action: &uiAction{Label: "Dismiss", Post: securityPath(f.Repo) + "/dismiss", Plain: true,
			Fields: []uiField{{Name: "id", Value: f.ID}}, Aria: "Dismiss this finding for everyone"}}
	if terr != nil || derr != nil {
		// The reason is the sealer's (a key gone, or the database): it
		// holds none of the finding's text.
		s.Log.Warn("security page: opening a finding", "repo", f.Repo, "id", f.ID, "err", errors.Join(terr, derr))
		row.Title, row.Note = msgSecurityTitleBad, &uiNotice{Tone: toneWarn, Text: msgSecuritySealed}
		return row
	}
	extra, err := s.partial("security", "finding-details", struct{ ID, Text string }{"finding-" + f.ID + "-text", securityDetailsText(f, title, details)})
	if err != nil {
		s.Log.Error("security page: drawing a finding", "repo", f.Repo, "id", f.ID, "err", err)
		row.Note = &uiNotice{Tone: toneWarn, Text: msgSecuritySealed}
		return row
	}
	row.Extra = extra
	return row
}

// securityDetailsText is a finding's details as one text to copy into the
// code host's private report. The page's own template draws it (escaped).
func securityDetailsText(f store.SecurityFinding, title, details string) string {
	var b strings.Builder
	b.WriteString("Security finding in " + f.Repo + "\n")
	b.WriteString("Title: " + title + "\n")
	b.WriteString("Severity: " + f.Severity + "\n")
	if len(f.Files) > 0 {
		b.WriteString("Files: " + strings.Join(f.Files, ", ") + "\n")
	}
	b.WriteString("Found: " + f.At.UTC().Format("2 Jan 2006 15:04 UTC") + "\n")
	if details != "" {
		b.WriteString("\n" + details + "\n")
	}
	return b.String()
}
