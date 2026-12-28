package web

// Sign-in methods on the account page (#5331, part 6 of #982;
// docs/design/access/README.md, "1. Who are you?" and "Screens"): the
// account's linked identities, "Link another" and Unlink.
//
// Linking needs proof from both sides. "Link another" is a same-origin
// POST from the account page (linkOrigin); it starts the second sign-in
// with a one-time state bound to this browser's session (GitHub:
// auth.Sessions.StartLink; another code host: hostsignin's StartLink; a
// company: companyGo with Link set). The
// second sign-in comes back to the confirmation page (auth.LinkPath)
// carrying a proof bound to the same session, never signing in or making
// an account; a same-origin POST there links it (store.LinkIdentity),
// or moves it from its own lone, empty account when the person confirms
// that. Nothing ever links by matching emails.
//
// Linking, unlinking, moving and deleting the account need a sign-in
// less than 10 minutes old in this session through the code host
// (auth.FreshCodeHost), except what a company-only account may do with
// a fresh sign-in through its company (auth.FreshCompany): link its
// first GitHub account (the store checks it is the first, and that the
// account has no grants outside that organization) and delete itself.
// Each link, unlink and move is recorded (account_changes) and shown as
// a notice on the next sign-in.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/store"
)

// The account page's sign-in method addresses (the confirmation page is
// auth.LinkPath).
const (
	linkGitHubPath  = "/account/link/github"
	linkCompanyPath = "/account/link/company"
	linkHostPath    = "/account/link/host/{host}" // another code host's config ID
	unlinkPath      = "/account/unlink"
)

// Linking's sentences.
const (
	msgNothingLinked   = " Nothing was linked."
	msgLinkExpired     = "This link has expired or was started in another browser. Press Link another to start again." + msgNothingLinked
	msgLinkNotSameSite = "This form wasn't sent from your account page." + msgNothingLinked + " Press Link another there."
)

// The sentence after a change, by the changed= query: fixed sentences,
// so a link can't put its own words on the page.
var changedNotes = map[string]string{
	"linked":   "Linked. You can sign in with it from now on.",
	"moved":    "Moved here, and your other Mergepace account was deleted. You can sign in with it from now on.",
	"unlinked": "Unlinked. Its sign-ins here have ended.",
}

// AccountLinkStore keeps an account's sign-in methods and their changes
// (store.DB).
type AccountLinkStore interface {
	AccountIdentities(ctx context.Context, account int64) ([]store.LinkedIdentity, error)
	CheckLink(ctx context.Context, req store.LinkRequest) (store.LinkPlan, error)
	LinkIdentity(ctx context.Context, req store.LinkRequest) (store.LinkPlan, error)
	UnlinkIdentity(ctx context.Context, account, identity int64, inUse auth.Identity, now time.Time) (store.LinkedIdentity, error)
	UnnoticedAccountChanges(ctx context.Context, account int64, before time.Time) ([]store.AccountChange, error)
	NoticeAccountChanges(ctx context.Context, account int64, before, now time.Time) error
	DeleteCompanyAccount(ctx context.Context, account int64, now time.Time) error
}

// linkStore is the database keeping sign-in methods, or nil without one.
func (s *Server) linkStore() AccountLinkStore {
	for _, c := range []any{s.signIns(), s.CompanySignIns, s.Launch.Store} {
		if l, ok := c.(AccountLinkStore); ok {
			return l
		}
	}
	return nil
}

// accountWho is the person on the account page: their account, and how
// this session signed in.
type accountWho struct {
	Account int64
	// Login and UserID: the GitHub sign-in ("" and 0 for a session
	// signed in only through a company).
	Login  string
	UserID int64
	// Company: for a session signed in only through a company, the
	// organization whose own sign-in it came through.
	Company access.Level
}

// companyOnly reports whether the session signed in only through a
// company.
func (a accountWho) companyOnly() bool { return a.UserID <= 0 }

// accountWho is the person signed in on r: with GitHub, or (with an
// account kept in the database) only through a company. ok is false
// without a session.
func (s *Server) accountWho(r *http.Request) (accountWho, bool) {
	if s.Auth == nil {
		return accountWho{}, false
	}
	u := s.Auth.Account(r)
	if u == nil {
		return accountWho{}, false
	}
	if u.ID > 0 {
		return accountWho{Account: u.AccountID, Login: u.Login, UserID: u.ID}, true
	}
	if u.AccountID <= 0 || u.Session == nil || u.Session.CodeHost {
		return accountWho{}, false
	}
	for _, si := range u.Session.SignIns {
		if si.Provider != "" && si.Org.Kind == access.Organization && si.Org.ID != "" {
			return accountWho{Account: u.AccountID, Company: si.Org}, true
		}
	}
	return accountWho{}, false
}

// accountUI is s.ui for the account page and its forms, also open to a
// session signed in only through a company (its account page: sign-in
// methods, linking its first GitHub account, deleting it), same-origin
// for anything that changes something. Everything else goes through ui.
func (s *Server) accountUI(h http.HandlerFunc) http.Handler {
	gated := s.ui(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Auth != nil && s.Auth.Current(r) == nil {
			if who, ok := s.accountWho(r); ok && who.companyOnly() {
				s.sameOrigin(h).ServeHTTP(w, r)
				return
			}
		}
		gated.ServeHTTP(w, r)
	})
}

// linkOrigin is accountUI for linking's forms, which also need the
// browser to say the form came from this site (Origin, or
// Sec-Fetch-Site same-origin): a form sent with neither is refused, so
// another site can never start or confirm a link (fail closed).
func (s *Server) linkOrigin(h http.HandlerFunc) http.Handler {
	return s.accountUI(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if (origin == "" && r.Header.Get("Sec-Fetch-Site") != "same-origin") || (origin != "" && !s.ownOrigin(r, origin)) {
			s.accountAnswer(w, r, http.StatusForbidden, msgLinkNotSameSite)
			return
		}
		h(w, r)
	})
}

// methodsOn fills v's sign-in methods for who: the list, what may be
// pressed now, and, when notices, the changes made before this sign-in
// not shown yet (then marked shown).
func (s *Server) methodsOn(r *http.Request, who accountWho, v *accountView, notices bool) {
	db := s.linkStore()
	if db == nil || who.Account <= 0 {
		return
	}
	v.MethodsOn = true
	v.CompanyOnly = who.companyOnly()
	at, inUse, _ := s.Auth.SignedIn(r)
	v.InUse = inUse
	ctx, cancel := context.WithTimeout(r.Context(), accountWriteWait)
	defer cancel()
	list, err := db.AccountIdentities(ctx, who.Account)
	if err != nil {
		s.Log.Warn("account page: reading the sign-in methods", "err", err)
		v.MethodsUnread = true
	} else {
		v.Methods = list
		hasGitHub := false
		for _, m := range list {
			hasGitHub = hasGitHub || m.Identity.Provider == auth.ProviderGitHub
		}
		v.GitHubLink = !who.companyOnly() || !hasGitHub
		v.CompanyLink = !who.companyOnly() && s.companyAvailable()
		if !who.companyOnly() {
			v.HostLinks = s.MoreSignIns.Hosts.LinkButtons(strings.TrimSuffix(linkHostPath, "{host}"))
		}
		if who.companyOnly() && v.Login == "" && len(list) > 0 {
			v.Login = list[0].Identity.Display
		}
	}
	if q := r.URL.Query(); notices {
		if n, ok := changedNotes[q.Get("changed")]; ok {
			v.MethodSaid = n
		}
		if next := q.Get("next"); next != "/" && auth.SafeNext(next) {
			v.Next = next
		}
		changes, err := db.UnnoticedAccountChanges(ctx, who.Account, at)
		if err != nil {
			s.Log.Warn("account page: reading changes of the sign-in methods", "err", err)
			return
		}
		v.Notices = changes
		if len(changes) > 0 {
			if err := db.NoticeAccountChanges(ctx, who.Account, at, s.now()); err != nil {
				s.Log.Warn("account page: marking changes of the sign-in methods shown; they show again next time", "err", err)
			}
		}
	}
}

// mayChange says whether who may change sign-in methods now: with a
// fresh code host sign-in, or, when companyOK (linking GitHub to a
// company-only account, or deleting it), a fresh sign-in through its
// company. Otherwise again is where to sign in anew, coming back to back: the press changes nothing, and the person presses again
// once signed in (one step, as "Sign out everywhere", #2774).
func (s *Server) mayChange(r *http.Request, who accountWho, companyOK bool, back string) (ok bool, again string) {
	switch f := s.Auth.Freshness(r); {
	case f == auth.FreshCodeHost:
		return true, ""
	case who.companyOnly() && companyOK && f == auth.FreshCompany:
		return true, ""
	case who.companyOnly():
		// The company's sign-in for what it may do; GitHub for the rest.
		if companyOK {
			return false, "/login?next=" + url.QueryEscape(back)
		}
	}
	return false, "/login/github?next=" + url.QueryEscape(back)
}

// accountAnswer answers a sign-in method form that went wrong: the
// account page, saying problem in its Sign-in methods card, with code;
// with 200 to a boosted form's press (htmx swaps in no other answer).
// Without a session, the Sign in page says it.
func (s *Server) accountAnswer(w http.ResponseWriter, r *http.Request, code int, problem string) {
	who, ok := s.accountWho(r)
	if !ok {
		s.renderSignin(w, r, code, signinData{Next: settingsAt("", "signin"), GitHubProblem: problem})
		return
	}
	v := s.newAccountView(r, who)
	s.methodsOn(r, who, v, false)
	v.MethodSaid, v.MethodBad = problem, true
	w.Header().Set("Cache-Control", "no-store")
	if isHX(r) {
		code = http.StatusOK
	}
	w.WriteHeader(code)
	s.renderAccount(w, r, v)
}

// linkGitHub is POST linkGitHubPath: "Link another", GitHub.
func (s *Server) linkGitHub(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	if !ok || s.linkStore() == nil {
		http.NotFound(w, r)
		return
	}
	if ok, again := s.mayChange(r, who, true, settingsAt("", "signin")); !ok {
		goTo(w, r, again)
		return
	}
	to, err := s.Auth.StartLink(w, r)
	if err != nil {
		s.accountAnswer(w, r, http.StatusBadRequest, err.Error())
		return
	}
	goTo(w, r, to)
}

// linkHostRoutes serves linking another code host's sign-in, and says what
// goes wrong with a link on the account page, and with a GitHub sign-in on the
// Sign in page.
func linkHostRoutes(s *Server, mux *http.ServeMux) {
	mux.Handle("POST "+linkHostPath, s.linkOrigin(linkHost(s)))
	if s.Auth != nil {
		s.Auth.LinkProblem = s.accountAnswer
		s.Auth.Problem = func(w http.ResponseWriter, r *http.Request, code int, next, problem string) {
			if next == "/" {
				next = "" // the home page: nothing to say about it
			}
			s.renderSignin(w, r, code, signinData{Next: next, GitHubProblem: problem})
		}
	}
	if h := s.MoreSignIns.Hosts; h != nil {
		h.LinkProblem = func(w http.ResponseWriter, r *http.Request, code int, problem string) {
			s.accountAnswer(w, r, code, problem+msgNothingLinked)
		}
	}
}

// linkHost is POST linkHostPath: "Link another", another code host.
func linkHost(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := s.accountWho(r)
		if !ok || s.linkStore() == nil {
			http.NotFound(w, r)
			return
		}
		// A company-only account links only GitHub through its company.
		if ok, again := s.mayChange(r, who, false, settingsAt("", "signin")); !ok {
			goTo(w, r, again)
			return
		}
		switch to, listed, problem := s.MoreSignIns.Hosts.StartLink(w, r, r.PathValue("host")); {
		case !listed:
			http.NotFound(w, r)
		case problem != "":
			s.accountAnswer(w, r, http.StatusInternalServerError, problem+msgNothingLinked)
		default:
			goTo(w, r, to)
		}
	}
}

// linkCompany is POST linkCompanyPath: "Link another", your company: the
// organization typed, then its own sign-in, in link mode.
func (s *Server) linkCompany(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	if !ok || s.linkStore() == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form is too large. Reload the page and try again.", http.StatusRequestEntityTooLarge)
		return
	}
	// A company-only account links only GitHub through its company.
	if ok, again := s.mayChange(r, who, false, settingsAt("", "signin")); !ok {
		goTo(w, r, again)
		return
	}
	name := strings.TrimSpace(r.PostForm.Get("org"))
	if problem, code := s.companyGo(w, r, name, companyPending{Link: true}); problem != "" {
		s.accountAnswer(w, r, code, problem)
	}
}

// linkConfirm is the confirmation of a link (the person on the account,
// the identity the second sign-in proved, and what linking does).
type linkConfirm struct {
	Method, Display string
	Move            bool
	Made            time.Time
}

// linkPage is GET auth.LinkPath: "Link Ana Lima (fabrikam's company sign-in)
// to your Mergepace account?", with what linking does. A refusal is said
// on the account page, and the proof goes.
func (s *Server) linkPage(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	db := s.linkStore()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	id, ok := s.Auth.LinkProofOf(r)
	if !ok {
		s.accountAnswer(w, r, http.StatusBadRequest, msgLinkExpired)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountWriteWait)
	defer cancel()
	plan, err := db.CheckLink(ctx, s.linkRequest(who, id, false))
	if err != nil {
		s.Auth.EndLinkProof(w)
		s.linkRefused(w, r, err)
		return
	}
	v := s.newAccountView(r, who)
	v.Confirm = &linkConfirm{Method: plan.Method, Display: id.Display, Move: plan.Move, Made: plan.MovesFrom}
	s.renderAccount(w, r, v)
}

// linkRequest is the link of id to who's account.
func (s *Server) linkRequest(who accountWho, id auth.Identity, move bool) store.LinkRequest {
	req := store.LinkRequest{Account: who.Account, Identity: id, Move: move, Now: s.now()}
	if who.companyOnly() {
		req.CompanyOrg = who.Company.ID
	}
	return req
}

// linkRefused says why a link was refused on the account page: the
// store's refusals say what to do; anything else is a database that
// can't answer now.
func (s *Server) linkRefused(w http.ResponseWriter, r *http.Request, err error) {
	var move *store.MoveNeeded
	for _, known := range []error{store.ErrIdentityHere, store.ErrIdentityElsewhere, store.ErrTooManyIdentities,
		store.ErrCompanyOnlyLink, store.ErrCompanyOnlyGrants, store.ErrNoSuchIdentity} {
		if errors.Is(err, known) {
			s.accountAnswer(w, r, http.StatusConflict, err.Error()+msgNothingLinked)
			return
		}
	}
	if errors.As(err, &move) {
		s.accountAnswer(w, r, http.StatusConflict, err.Error())
		return
	}
	s.Log.Warn("link: the database couldn't link the sign-in", "err", err)
	w.Header().Set("Retry-After", "60")
	s.accountAnswer(w, r, http.StatusServiceUnavailable, "Mergepace can't reach its database just now."+msgNothingLinked+" Press Link another again in a minute.")
}

// confirmLink is POST auth.LinkPath: Link (or Move it here), or Cancel.
func (s *Server) confirmLink(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	db := s.linkStore()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if r.PostFormValue("cancel") == "1" {
		s.Auth.EndLinkProof(w)
		http.Redirect(w, r, settingsAt("", "signin"), http.StatusSeeOther)
		return
	}
	if ok, again := s.mayChange(r, who, true, settingsAt("", "signin")); !ok {
		s.Auth.EndLinkProof(w)
		goTo(w, r, again)
		return
	}
	id, ok := s.Auth.LinkProofOf(r)
	if !ok {
		s.accountAnswer(w, r, http.StatusBadRequest, msgLinkExpired)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountWriteWait)
	defer cancel()
	plan, err := db.LinkIdentity(ctx, s.linkRequest(who, id, r.PostFormValue("move") == "1"))
	var move *store.MoveNeeded
	if err != nil && !errors.As(err, &move) {
		s.Auth.EndLinkProof(w) // refused, or to start again
	}
	if err != nil {
		s.linkRefused(w, r, err)
		return
	}
	s.Auth.EndLinkProof(w)
	s.Auth.Recheck(plan.From) // the moved account's sessions ended
	s.Log.Info("sign-in method linked", "moved", plan.Move)
	changed := "linked"
	if plan.Move {
		changed = "moved"
	}
	next := settingsAt("", "signin") + "&changed=" + changed
	if at := s.MoreSignIns.Hosts.Page(id.Provider, next); at != "" {
		// The code host's sign-in was only read to prove it: signing in with it
		// once more, which asks nothing, keeps it with this session.
		next = at
	}
	goTo(w, r, next)
}

// unlink is POST unlinkPath: Unlink on one sign-in method.
func (s *Server) unlink(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	db := s.linkStore()
	if !ok || db == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	// Never through a company alone (docs/design/access, "Company-only
	// accounts").
	if ok, again := s.mayChange(r, who, false, settingsAt("", "signin")); !ok {
		goTo(w, r, again)
		return
	}
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.accountAnswer(w, r, http.StatusBadRequest, store.ErrNoSuchIdentity.Error())
		return
	}
	_, inUse, _ := s.Auth.SignedIn(r)
	ctx, cancel := context.WithTimeout(r.Context(), accountWriteWait)
	defer cancel()
	if _, err := db.UnlinkIdentity(ctx, who.Account, id, inUse, s.now()); err != nil {
		for _, known := range []error{store.ErrLastIdentity, store.ErrIdentityInUse, store.ErrNoSuchIdentity} {
			if errors.Is(err, known) {
				s.accountAnswer(w, r, http.StatusConflict, err.Error())
				return
			}
		}
		s.Log.Warn("unlink: the database couldn't unlink the sign-in", "err", err)
		w.Header().Set("Retry-After", "60")
		s.accountAnswer(w, r, http.StatusServiceUnavailable, "Mergepace can't reach its database just now. Nothing was unlinked. Try again in a minute.")
		return
	}
	s.Auth.Recheck(who.Account) // the sessions signed in through it ended
	s.Log.Info("sign-in method unlinked")
	http.Redirect(w, r, settingsAt("", "signin")+"&changed=unlinked", http.StatusSeeOther)
}

// MethodRows are the account's sign-in methods as shared rows: each one's
// name and since when, with Unlink when more than one remains, the
// session may change them, and it isn't the one this browser is signed
// in with.
func (v *accountView) MethodRows() []uiRow {
	rows := make([]uiRow, 0, len(v.Methods))
	for _, m := range v.Methods {
		r := uiRow{Title: m.Identity.Display + " (" + m.Method + ")"}
		r.LineHTML = cells(cellText("Linked "), when(m.LinkedAt))
		inUse := m.Identity.Provider == v.InUse.Provider && m.Identity.Issuer == v.InUse.Issuer && m.Identity.Subject == v.InUse.Subject
		switch {
		case inUse:
			r.LineHTML = cells(r.LineHTML, cellText(" · You're signed in with it here"))
		case len(v.Methods) > 1 && v.MayUnlink():
			r.Action = &uiAction{Label: "Unlink", Post: unlinkPath, Fields: []uiField{{Name: "id", Value: strconv.FormatInt(m.ID, 10)}},
				Plain: true, Danger: true, Aria: "Unlink " + m.Identity.Display + " (" + m.Method + ")"}
		}
		rows = append(rows, r)
	}
	return rows
}

// MayChange: this session may change sign-in methods now (a fresh code
// host sign-in).
func (v *accountView) MayChange() bool { return v.Fresh == auth.FreshCodeHost }

// AsksFirst: pressing a button of the card goes to a new sign-in first
// (the session's is 10 minutes old or more).
func (v *accountView) AsksFirst() bool {
	if v.CompanyOnly {
		return v.Fresh != auth.FreshCompany
	}
	return !v.MayChange()
}

// MayUnlink: the card offers Unlink (a session signed in with the code
// host; a company's alone never unlinks).
func (v *accountView) MayUnlink() bool { return !v.CompanyOnly }

// MethodNotice is the line after a sign-in method change, or what went
// wrong.
func (v *accountView) MethodNotice() *uiNotice {
	switch {
	case v.MethodSaid == "":
		return nil
	case v.MethodBad:
		return v.Bad(v.MethodSaid)
	}
	return v.Notice(v.MethodSaid)
}

// NoticeLines are the notices of the changes made since the last
// sign-in, as the design words them (the method first, then the name it
// shows: "GitHub octo was linked on ..."), then where to continue.
func (v *accountView) NoticeLines() []*uiNotice {
	var out []*uiNotice
	for _, c := range v.Notices {
		what := c.Method + " " + c.Display
		day := c.At.UTC().Format("Jan 2, 2006")
		text := what + " was linked on " + day + ". Not you? Unlink it and sign out everywhere."
		switch c.Kind {
		case store.ChangeUnlinked:
			text = what + " was unlinked on " + day + ". Not you? Sign out everywhere."
		case store.ChangeMoved:
			text = what + " was moved here from another Mergepace account on " + day + ". Not you? Unlink it and sign out everywhere."
		}
		out = append(out, v.Warn(text))
	}
	if v.Next != "" {
		out = append(out, &uiNotice{Text: "Your sign-in methods changed since you last signed in.", Action: &uiAction{Label: "Continue", Href: v.Next}})
	}
	return out
}
