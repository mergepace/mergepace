// Package help is "Report a problem" (docs/design/operator/README.md,
// "Report a problem", "Screens"): the link every page shows, and the pages
// at /support. It follows internal/web/operator: one Deps, one Register,
// no import of internal/web, the template drawn by the server (Render).
//
// Without reports (ReportsEnv not "on", or no database) everything is as
// before: the link goes to the support address, and /support shows a
// mailto: address to copy. With them, someone signed in gets a short form
// at /support (what happened, what they expected) and their own reports
// below it; /support/{id} shows one with its messages. Mergepace adds the
// page's route pattern (never its address, which holds names), the version
// and the time. The names on the page go only when the person ticks the
// box, and only for a repository they can open, checked again when they
// send. A report is outside text: it is data, never logged and never put in
// an error.
package help

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/pagewait"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// The server's settings for "Report a problem".
const (
	// SupportEnv is the optional support address: an https:// page or a
	// mailto: address (CheckSupportURL).
	SupportEnv = "MERGEPACE_SUPPORT_URL"
	// ReportsEnv set to "on" keeps reports as cases, when there is a
	// database. Whoever runs a shared server says first, on its privacy
	// page, what is kept and who reads it (docs/hosting.md).
	ReportsEnv = "MERGEPACE_REPORTS"
)

// Store is the part of the database the pages use; store.DB is the
// PostgreSQL one.
type Store interface {
	SaveReport(ctx context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error)
	ReportsOf(ctx context.Context, person int64, before int64, limit int) ([]store.SavedReport, error)
	ReportFor(ctx context.Context, person, caseID int64) (store.SavedReport, bool, error)
	AddReportMessage(ctx context.Context, m store.NewReportMessage) (int64, error)
	SolveReport(ctx context.Context, person, caseID int64, now time.Time) (solved bool, err error)
}

var _ Store = (*store.DB)(nil)

// Deps is all the pages take from the server.
type Deps struct {
	// SupportURL is the support address (SupportEnv), checked at start;
	// Hosted says the server is the hosted service, where the Mergepace
	// team answers, not whoever runs the server.
	SupportURL func() string
	Hosted     func() bool
	// Reports is the database that keeps reports, nil while reports are
	// off (ReportsEnv isn't "on", or there is no database).
	Reports func() Store
	// Person is the signed-in person's login and account ID, or "" and 0.
	Person func(r *http.Request) (string, int64)
	// SignIn is where to sign in, coming back to back.
	SignIn func(back string) string
	// MayOpen says, for the form's first paint, whether the person on r
	// may open repo, from a recent answer without waiting on the code host
	// longer than a page's frame does; CanOpen asks the code host now,
	// when they send. Both are false for a name that is no repository's.
	MayOpen func(r *http.Request, repo string) bool
	CanOpen func(r *http.Request, repo string) bool
	// Acts reads what operators did in a workspace, for Help from
	// Mergepace; nil, or one answering nil, is no database: every
	// workspace then says nothing was done.
	Acts func() ActStore
	// AdminOf is the workspaces the person on r is an admin of, asked on
	// every open of Help from Mergepace; nil is none.
	AdminOf func(ctx context.Context, r *http.Request) Admins
	// Told tells the operators that the report on case caseID opened, as
	// for any new case; nil tells nobody (it is on their Cases list).
	Told func(ctx context.Context, caseID int64)
	// Version is the server's version.
	Version func() string
	// SecurityURL is where security problems go, privately (SECURITY.md).
	SecurityURL string
	Now         func() time.Time
	Log         *slog.Logger
	// IsHX says r is an htmx press: a sent report then opens with
	// HX-Redirect, and a refused one swaps in the page's block.
	IsHX func(r *http.Request) bool
	// Render answers with the page, or its block for an htmx press; the
	// server owns the template.
	Render func(w http.ResponseWriter, r *http.Request, v *View)
	// NotFound answers "not found" as every page does.
	NotFound func(w http.ResponseWriter, r *http.Request)
	// Wrap protects a handler (sign-in, origin checks).
	Wrap func(h http.HandlerFunc) http.Handler
}

// Wait bounds the pages' reads of the database, and a send.
const Wait = 5 * time.Second

// Which page a View is.
const (
	// PageEmail is the support address to copy (as before reports).
	PageEmail = "email"
	// PageSignIn says how to sign in to send a report.
	PageSignIn = "signin"
	// PageForm is the form, with the person's own reports below it.
	PageForm = "form"
	// PageReport is one of the person's reports with its messages.
	PageReport = "report"
	// PageLive is only the part of a report that changes (its state and
	// answers), for the open page to swap in.
	PageLive = "live"
)

// View is what the template draws.
type View struct {
	Page string
	Head ui.PageHead
	// Code is the answer's status; 0 is 200.
	Code int
	// Who answers, in words: "the Mergepace team" on the hosted service,
	// else "whoever runs this Mergepace".
	Who string
	// Email is the support address to copy (PageEmail).
	Email *EmailView
	// SignIn is where to sign in (PageSignIn).
	SignIn string
	// Form is the form (PageForm); Reports the person's own, newest
	// first, and Unread says they couldn't be read just now.
	Form    *FormView
	Reports []ui.Row
	Unread  bool
	// Report is one report (PageReport).
	Report *ReportView
	// From is Help from Mergepace (PageFrom).
	From *FromView
	// Problem is what went wrong and what to do; Notice what happened.
	Problem string
	Notice  string
	// SecurityURL is where security problems go instead.
	SecurityURL string
}

// EmailView is the support address: Address to copy, and Open, the
// mailto: link with a subject and body that hold the page path and the
// server's version only (no query string, no names, no settings, no
// tokens).
type EmailView struct {
	Address, Open string
}

// Register adds the pages' routes. The route pattern of the page a report
// comes from is read from mux, so it is always one of the server's own.
func Register(mux *http.ServeMux, d Deps) {
	h := &handler{Deps: d, mux: mux}
	mux.HandleFunc("GET /support", h.support)
	mux.Handle("GET "+FromPath, h.Wrap(h.fromPage))
	mux.Handle("POST /support", h.whenOn(h.send))
	mux.Handle("GET /support/{id}", h.whenOn(h.report))
	mux.Handle("GET /support/{id}/live", h.whenOn(h.live))
	mux.Handle("POST /support/{id}", h.whenOn(h.answer))
	mux.Handle("POST /support/{id}/solved", h.whenOn(h.solved))
}

type handler struct {
	Deps
	mux *http.ServeMux
}

// whenOn is next behind Wrap while reports are on, else "not found", as
// before there were any.
func (h *handler) whenOn(next http.HandlerFunc) http.Handler {
	wrapped := h.Wrap(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.store() == nil {
			h.NotFound(w, r)
			return
		}
		wrapped.ServeHTTP(w, r)
	})
}

func (h *handler) store() Store {
	if h.Reports == nil {
		return nil
	}
	return h.Reports()
}

func (h *handler) ctx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), pagewait.For(Wait))
}

func (h *handler) who() string {
	if h.Hosted != nil && h.Hosted() {
		return "the Mergepace team"
	}
	return "whoever runs this Mergepace"
}

// whoAnswers is who answers, at the start of a sentence.
func (h *handler) whoAnswers() string {
	if h.Hosted != nil && h.Hosted() {
		return "The Mergepace team"
	}
	return "Whoever runs this Mergepace"
}

func (h *handler) person(r *http.Request) (string, int64) {
	if h.Person == nil {
		return "", 0
	}
	return h.Person(r)
}

func (h *handler) render(w http.ResponseWriter, r *http.Request, v *View) {
	v.Who, v.SecurityURL = h.who(), h.SecurityURL
	h.Render(w, r, v)
}

// support is GET /support: the form for someone signed in while reports
// are on; else the support address to copy when it is a mailto: one, how
// to sign in while reports are on, or "not found".
func (h *handler) support(w http.ResponseWriter, r *http.Request) {
	from := CleanFrom(r.URL.Query().Get("from"))
	db := h.store()
	if _, id := h.person(r); db != nil && id > 0 {
		h.form(w, r, db, &FormView{From: from}, "", 0)
		return
	}
	if v, ok := h.emailView(from); ok {
		h.render(w, r, v)
		return
	}
	if db == nil || h.SignIn == nil {
		h.NotFound(w, r)
		return
	}
	h.render(w, r, &View{Page: PageSignIn, Head: ui.PageHead{Title: "Report a problem", Line: "Sign in to send a report: it shows who sent it, so the answer comes back to you."},
		SignIn: h.SignIn("/support?from=" + url.QueryEscape(from))})
}

// emailView is the support address page for a report about the page at
// from; false without a mailto: address.
func (h *handler) emailView(from string) (*View, bool) {
	v := ""
	if h.SupportURL != nil {
		v = strings.TrimSpace(h.SupportURL())
	}
	if !strings.HasPrefix(strings.ToLower(v), "mailto:") {
		return nil, false
	}
	to, _, _ := strings.Cut(v, "?")
	q := url.Values{}
	q.Set("subject", "Mergepace: problem on "+from)
	q.Set("body", "Page: "+from+"\nMergepace version: "+h.version()+"\n\nWhat happened:\n")
	return &View{Page: PageEmail, Head: ui.PageHead{Title: "Report a problem"}, Email: &EmailView{
		Address: to[len("mailto:"):],
		Open:    to + "?" + strings.ReplaceAll(q.Encode(), "+", "%20"),
	}}, true
}

func (h *handler) version() string {
	if h.Version == nil {
		return ""
	}
	return h.Version()
}

// CheckSupportURL says whether v can be the support address: empty (the
// link is left out), an https:// page or a mailto: address.
func CheckSupportURL(v string) error {
	if v == "" {
		return nil
	}
	l := strings.ToLower(v)
	if (strings.HasPrefix(l, "https://") && len(v) > len("https://")) || (strings.HasPrefix(l, "mailto:") && len(v) > len("mailto:")) {
		return nil
	}
	return errors.New(SupportEnv + " must start with https:// or mailto:. Set it to your support page or address, or unset it to leave the link out.")
}

// Link is the "Report a problem" link for the page at path. While reports
// are on and the person is signed in it opens the form (/support); else it
// is the support address: an https one as it is, a mailto: one through the
// /support page that shows the address to copy, and none ("") without an
// address.
func Link(support string, reports, signedIn bool, path string) string {
	v := strings.TrimSpace(support)
	switch {
	case reports && signedIn:
	case v == "":
		return ""
	case !strings.HasPrefix(strings.ToLower(v), "mailto:"):
		return v
	}
	return "/support?from=" + url.QueryEscape(CleanFrom(path))
}

// fromMax is the longest page path a report keeps.
const fromMax = 200

// CleanFrom is the page path a report is about: it must be a path on this
// server (starts with one "/"), has no query string and is at most fromMax
// characters; anything else is "/".
func CleanFrom(p string) string {
	p, _, _ = strings.Cut(p, "?")
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\r\n\\") {
		return "/"
	}
	if len(p) > fromMax {
		p = p[:fromMax]
	}
	return p
}
