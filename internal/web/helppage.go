package web

import (
	"context"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/operator/told"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/help"
)

// "Report a problem" (docs/design/operator/README.md, "Report a problem")
// lives in internal/web/help: this file gives it what it needs.

// HelpStore is the database that keeps reports, or is none here.
//
// It is spelled out here, not an alias of help.Store, because
// cmd/mergepace's storeparts test reads the methods of each part web looks
// for on Launch.Store from this package's own interface declarations.
type HelpStore interface {
	ReportFor(ctx context.Context, person, caseID int64) (store.SavedReport, bool, error)
	ReportsOf(ctx context.Context, person int64, before int64, limit int) ([]store.SavedReport, error)
	SaveReport(ctx context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error)
	AddReportMessage(ctx context.Context, m store.NewReportMessage) (int64, error)
	SolveReport(ctx context.Context, person, caseID int64, now time.Time) (solved bool, err error)
}

var _ help.Store = HelpStore(nil)

// ToldStore is what telling the operators of a new report reads, or is
// none here.
type ToldStore interface {
	OperatorCaseTimes(ctx context.Context, from time.Time) ([]store.OperatorCaseTime, error)
	OperatorPeople(ctx context.Context, logins []string, now time.Time) ([]int64, error)
}

var _ told.Store = ToldStore(nil)

// reportsOn says whether reports are kept as cases: help.ReportsEnv is
// "on", people sign in, and the database keeps them. Anything else is off,
// as before there were reports (fail closed).
func reportsOn(s *Server) bool {
	return s.Auth != nil && strings.TrimSpace(os.Getenv(help.ReportsEnv)) == "on" && helpStore(s) != nil
}

func helpStore(s *Server) HelpStore {
	db, _ := s.Launch.Store.(HelpStore)
	return db
}

// reportURL is the "Report a problem" link for the page r asks for
// (help.Link).
func (s *Server) reportURL(r *http.Request) string {
	_, person := s.userID(r)
	return help.Link(s.SupportURL, reportsOn(s), person > 0, r.URL.Path)
}

// registerHelp adds the /support pages.
func registerHelp(s *Server, mux *http.ServeMux) {
	help.Register(mux, help.Deps{
		SupportURL: func() string { return s.SupportURL },
		Hosted:     func() bool { return s.Hosted },
		Reports: func() help.Store {
			if !reportsOn(s) {
				return nil
			}
			return helpStore(s)
		},
		Person: s.userID,
		SignIn: operatorSignInAgain,
		MayOpen: func(r *http.Request, repo string) bool {
			if !validRepo(repo) {
				return false
			}
			ok, _, _ := s.firstPaintAccess(r, repo)
			return ok
		},
		CanOpen: func(r *http.Request, repo string) bool {
			if !validRepo(repo) {
				return false
			}
			open, ok := s.canOpen(r, []string{repo})
			return ok && open[strings.ToLower(repo)]
		},
		Told:        func(ctx context.Context, caseID int64) { reportTold(ctx, s, caseID) },
		Version:     s.commit,
		SecurityURL: securityContact,
		Now:         func() time.Time { return s.Now() },
		Log:         s.Log,
		IsHX:        isHX,
		Render:      func(w http.ResponseWriter, r *http.Request, v *help.View) { renderHelp(s, w, r, v) },
		NotFound:    s.notFound,
		Wrap:        s.ui,
	})
}

// reportTold tells the server's operators that the report on case caseID
// opened, as for every new case (told.Operators). A failure is logged,
// never shown: the report is saved and on their Cases list either way.
func reportTold(ctx context.Context, s *Server, caseID int64) {
	db, _ := s.Launch.Store.(ToldStore)
	if db == nil || s.Notify == nil {
		return
	}
	base := ""
	if s.Auth != nil {
		base = s.Auth.PublicURL()
	}
	if err := told.Operators(ctx, db, s.Notify, s.ServerAdmins, []int64{caseID}, s.Now(), base); err != nil {
		s.Log.Warn("report a problem: couldn't tell the operators about a new report; it is on the Cases list", "err", err)
	}
}

func renderHelp(s *Server, w http.ResponseWriter, r *http.Request, v *help.View) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.openPageData(r)
	d.Title, d.HelpPage = v.Head.Title, v
	if s.renderHX(w, r, "support", "supportblock", d) {
		return
	}
	if v.Code != 0 && v.Code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(v.Code)
	}
	s.render(w, "support", "layout.html", d)
}
