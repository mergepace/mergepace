package web

// The person's own page, /account (#1905; docs/design/trust, section 13,
// "Delete my account"): who is signed in, where they are signed in, "Sign
// out everywhere" (#978; docs/design/access, "Screens" and "Sessions"),
// and "Delete my account". Shown only with sign-in with GitHub. In the
// order of docs/design/ui, "Layout (amendment, 2026-11-20)", Account
// (#3324): the card "Signed in as <login>" with Sign out of this browser,
// Where you're signed in, Messages from Mergepace (the bell's count of new
// notifications, and the digest), and More, folds holding Sign out
// everywhere and Delete my account.
//
// "Sign out of this browser" posts to /logout and ends this browser's session only. "Sign
// out everywhere" posts to signOutEverywherePath, which internal/auth ends
// (auth.Sessions.Logout): every browser session and agent app sign-in of
// the account. It needs a sign-in less than auth.FreshSignIn old in this
// browser; when it is older, the button goes straight to a new sign-in
// and finishes when it comes back (#2774). Deleting runs while the person is still
// signed in, each step safe to run again, so a step that fails is finished
// by pressing the button again:
//  1. the launchers they added and their sealed secrets (first), each
//     launcher's CI start keys cancelled with it. They are found by
//     account ID; those saved before IDs were kept, by login only while
//     the code host says the login is still the person's account (#1929).
//     Others are listed on the confirmation, to remove on Setup;
//  2. the access keys, worker keys and start keys they made, cancelled
//     through the key list, so every server copy refuses them at once (a
//     start key also stops with its worker key);
//  3. their sign-ins (here, the connector's, mergepace login's), keys
//     waiting to be shown, notifications and followed pull requests,
//     and their login in history, which now reads "a deleted account" (in
//     the database and in this copy's memory; other copies' memory keeps
//     it until it ages out);
//  4. signing them out.
// Approvals made with their keys count only as the merge rules already say
// for cancelled keys: nothing here changes the rules, and the account IDs,
// agent names and claims' key logins (events.maker) the rules compare stay.

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsignin"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/operator"
)

// AccountStore deletes what Mergepace keeps about one person; store.DB is
// the PostgreSQL one.
type AccountStore interface {
	DeleteAccountLaunchers(ctx context.Context, a store.Account, loginIsTheirs bool) ([]launcher.Launcher, error)
	OldAccountLaunchers(ctx context.Context, a store.Account) ([]launcher.Launcher, int, error)
	AccountRepoLaunchers(ctx context.Context, a store.Account, loginIsTheirs bool) ([]launcher.Launcher, bool, error)
	DeleteAccount(ctx context.Context, a store.Account) (store.AccountDeleted, error)
}

// accountView is what the account page shows.
type accountView struct {
	uiMsg
	// PlanRows is Settings › Plan: each organization's plan and how much
	// of its cap it used (settings_plan.go); nil when the server sells no
	// plans.
	PlanRows []uiRow
	// Login is the signed-in person ("" once deleted).
	Login string
	// CanDelete: this server keeps a database, so the account can be
	// deleted here.
	CanDelete bool
	// Deleted: the account was just deleted and the person signed out.
	Deleted bool
	// Released is how many claims on files were given back when the
	// account was deleted (shown on the deleted page).
	Released int
	// Unsure are launchers added under the person's login before
	// Mergepace kept who added them, while the login now belongs to
	// another account (or to none): deleting leaves them, so the
	// confirmation names them, to remove on Setup. Only those in
	// repositories the person can open are named (#1977): they may be an
	// earlier holder's of the login.
	Unsure []accountLauncher
	// UnsureHidden counts the others, in repositories the person can't
	// open: never named.
	UnsureHidden int
	// UnsureUnchecked: there are such launchers, but which repositories
	// the person can open couldn't be read, so none is named or counted
	// as hidden (fail closed); a reload tries again.
	UnsureUnchecked bool
	// UnsureMore counts such launchers past the listed ones (the list
	// stops at store.MaxOldAccountLaunchers): never checked or named.
	UnsureMore int
	// Looser are the "Looser:" lines of deleting the account (#4944):
	// each repository where removing the person's connections makes
	// reviewer approvals count as another reviewer's (removalsCounting).
	// nil when nothing gets looser.
	Looser *uiLooser
	// Everywhere: sessions are kept in the database, so "Sign out
	// everywhere" can work here.
	Everywhere bool
	// SignIns: where the person is signed in (browsers, then agent
	// apps); SignInsUnread when that couldn't be read just now.
	SignIns       []auth.SignIn
	SignInsUnread bool
	// Recent: this browser signed in less than auth.FreshSignIn ago, so
	// "Sign out everywhere" works at once; otherwise the page says the
	// button asks for a new sign-in first.
	Recent bool
	// TooOld: "Sign out everywhere" was pressed but no fresh sign-in
	// followed (auth.SignInAgainPath), so the page says nothing was signed
	// out (#2102).
	TooOld bool
	// SignedOut is the line after Sign out on one browser's row (#3249):
	// "Signed out of Chrome on Mac." when it worked, else what went wrong
	// and what to do (SignOutFailed set).
	SignedOut     string
	SignOutFailed bool
	// EverywhereSaid is what went wrong with an htmx press of "Sign out
	// everywhere" that ended nothing (#3106), said in its fold in More.
	EverywhereSaid string
	// EverywhereOpen keeps the "Sign out everywhere" fold open: it was
	// just pressed (#3324).
	EverywhereOpen bool
	// DeleteOpen opens the "Delete my account" fold: Settings › Account
	// leads here with ?open=delete (?open=everywhere opens the other).
	DeleteOpen bool
	// Sign-in methods (#5331, accountlink.go). MethodsOn: the database
	// keeps them, so the card shows; Methods the account's, oldest first;
	// MethodsUnread when they couldn't be read just now.
	MethodsOn     bool
	Methods       []store.LinkedIdentity
	MethodsUnread bool
	// CompanyOnly: this session signed in only through a company.
	CompanyOnly bool
	// Fresh: how this session signed in lately (auth.Freshness).
	Fresh auth.Fresh
	// InUse is the GitHub identity this session signed in with (none for
	// a company-only one): it can't be unlinked here.
	InUse auth.Identity
	// GitHubLink and CompanyLink: "Link another" offers GitHub, and your
	// company.
	GitHubLink, CompanyLink bool
	// HostLinks are the other code hosts "Link another" offers.
	HostLinks []hostsignin.Button
	// MethodSaid is the line after a change, or what went wrong
	// (MethodBad).
	MethodSaid string
	MethodBad  bool
	// Notices are the changes of sign-in methods made before this
	// sign-in, shown once; Next is where the sign-in was going.
	Notices []store.AccountChange
	Next    string
	// Confirm: the page is the confirmation of a link.
	Confirm *linkConfirm
	// Swap is the block an htmx press answers with, "signins" or
	// "everywhere"; the answer carries the other one too, swapped in out of
	// band, so the list and the fold's count of places agree. "" for the
	// whole page.
	Swap string
}

// accountLauncher is one launcher on the account page.
type accountLauncher struct {
	Repo string
	What string
}

// accountDeletedPath is where the browser goes once the account is deleted.
const accountDeletedPath = "/account/deleted"

// accountStore is the database that deletes accounts, or nil without one.
func (s *Server) accountStore() AccountStore {
	if db := s.signIns(); db != nil {
		if a, ok := db.(AccountStore); ok {
			return a
		}
	}
	if s.Launch.Store != nil {
		if a, ok := s.Launch.Store.(AccountStore); ok {
			return a
		}
	}
	return nil
}

// accountPage is GET /account: also for a session signed in only
// through a company (its sign-in methods, Link GitHub, Delete).
func (s *Server) accountPage(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	v := s.newAccountView(r, who)
	if n, ok := signedOutNotes[r.URL.Query().Get("signed-out")]; ok {
		v.SignedOut, v.SignOutFailed = n.line, n.failed
	}
	switch r.URL.Query().Get("open") {
	case "delete":
		v.DeleteOpen = true
	case "everywhere":
		v.EverywhereOpen = true
	}
	s.methodsOn(r, who, v, true)
	s.renderAccount(w, r, v, "")
}

// newAccountView is the account page of who, without its sign-in
// methods (methodsOn).
func (s *Server) newAccountView(r *http.Request, who accountWho) *accountView {
	v := &accountView{Login: who.Login}
	if who.companyOnly() {
		v.CompanyOnly = true
		v.CanDelete = s.linkStore() != nil
	} else if db := s.accountStore(); db != nil {
		v.CanDelete = true
		s.unsureLaunchers(r, db, store.Account{ID: who.UserID, Login: who.Login}, v)
	}
	s.signInsOn(r, v)
	s.planRowsOn(r, v)
	return v
}

// signInsOn fills v's sign-ins and whether "Sign out everywhere" may be
// pressed now.
func (s *Server) signInsOn(r *http.Request, v *accountView) {
	v.Fresh = s.Auth.Freshness(r)
	if !s.Auth.CanSignOutEverywhere() {
		return
	}
	v.Everywhere = true
	v.Recent = s.Auth.RecentSignIn(r)
	v.TooOld = !v.Recent && r.URL.Query().Get("again") == "1"
	list, err := s.Auth.SignIns(r.Context(), r)
	if err != nil {
		s.Log.Warn("account page: reading where the person is signed in", "err", err)
		v.SignInsUnread = true
		return
	}
	v.SignIns = list
}

// loginIsTheirs says whether a's login belongs to a's account on the code
// host now, so launchers saved under the login before Mergepace kept who
// added them (created_by_id 0) can be taken as theirs. false without a
// code host client or when it has no such account; an error when it can't
// be read.
func (s *Server) loginIsTheirs(ctx context.Context, a store.Account) (bool, error) {
	if s.GitHub == nil || a.Login == "" || a.ID == 0 {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := s.GitHub.UserID(ctx, a.Login)
	switch {
	case errors.Is(err, github.ErrNoSuchAccount):
		return false, nil
	case err != nil:
		return false, err
	}
	return got == a.ID, nil
}

// unsureLaunchers fills v's Unsure, UnsureHidden, UnsureUnchecked and
// UnsureMore: the
// launchers deleting a's account would leave because Mergepace can't tell
// they are a's. None while the code host can't be read: deleting then asks
// to try again. They may be an earlier holder's of a's login, so only
// those in repositories the person signed in on r can open are named
// (#1977).
//
// It fills v's Looser too (deleteLooser), counting the launchers saved by
// a's login as a's only when the code host said the login is a's.
func (s *Server) unsureLaunchers(r *http.Request, db AccountStore, a store.Account, v *accountView) {
	ctx := r.Context()
	theirs := false
	defer func() { v.Looser = s.deleteLooser(ctx, db, a, theirs) }()
	list, total, err := db.OldAccountLaunchers(ctx, a)
	if err != nil {
		s.Log.Warn("account page: reading launchers saved by login", "err", err)
		return
	}
	if len(list) == 0 {
		return
	}
	theirs, err = s.loginIsTheirs(ctx, a)
	if err != nil {
		s.Log.Warn("account page: reading the login's account", "err", err)
		theirs = false
		return
	}
	s.nameUnsure(r, list, total, theirs, v)
}

// deleteLooserUnread is the "Looser:" line when deleteLooser can't judge
// (fail closed): what to do next.
const deleteLooserUnread = "Mergepace couldn't check whether removing your connections makes reviewer approvals count as another reviewer. Reload this page in a minute to check again."

// deleteLooser is the "Looser:" lines of deleting a's launchers (theirs:
// those saved by a's login count as a's, as DeleteAccountLaunchers takes
// them): each line after its repository's name, repositories in name
// order. nil when nothing gets looser; deleteLooserUnread when the
// launchers can't all be read. It asks nothing new: typing the account
// name and the button stay the only steps.
func (s *Server) deleteLooser(ctx context.Context, db AccountStore, a store.Account, theirs bool) *uiLooser {
	all, cut, err := db.AccountRepoLaunchers(ctx, a, theirs)
	if err != nil || cut {
		if err != nil {
			s.Log.Warn("account page: reading the launchers of the person's repositories", "err", err)
		}
		return uiLooserAsk("delete-looser", nil, nil, deleteLooserUnread)
	}
	mine := slices.DeleteFunc(slices.Clone(all), func(l launcher.Launcher) bool { return !accountMade(l, a, theirs) })
	lines, _ := removalsCounting(all, mine, true)
	if len(lines) == 0 {
		return nil
	}
	repos := slices.Sorted(maps.Keys(lines))
	var out []string
	for _, repo := range repos {
		for _, l := range lines[repo] {
			out = append(out, "In "+repo+": "+l)
		}
	}
	return uiLooserAsk("delete-looser", nil, nil, out...)
}

// accountMade reports whether DeleteAccountLaunchers deletes l for a: a
// added it (by account ID), or, when theirs, it was saved by a's login
// before IDs were kept.
func accountMade(l launcher.Launcher, a store.Account, theirs bool) bool {
	return l.CreatedByID == a.ID || theirs && l.CreatedByID == 0 && l.CreatedBy != "" && strings.EqualFold(l.CreatedBy, a.Login)
}

// nameUnsure is unsureLaunchers from what it read: list, the first of
// total launchers saved by a's login, and theirs, whether the login is
// still a's (then none is unsure).
func (s *Server) nameUnsure(r *http.Request, list []launcher.Launcher, total int, theirs bool, v *accountView) {
	if theirs || len(list) == 0 {
		return
	}
	v.UnsureMore = max(total-len(list), 0)
	repos := make([]string, 0, len(list))
	for _, l := range list {
		repos = append(repos, l.Repo)
	}
	canOpen, ok := s.canOpen(r, repos)
	if !ok {
		v.UnsureUnchecked = true
		return
	}
	var named []launcher.Launcher
	for _, l := range list {
		if !canOpen[strings.ToLower(l.Repo)] {
			v.UnsureHidden++
			continue
		}
		named = append(named, l)
	}
	labels := s.connectionLabels(named)
	for i, l := range named {
		v.Unsure = append(v.Unsure, accountLauncher{Repo: l.Repo, What: labels[i]})
	}
}

// connectionLabels names each of list for the person deleting their
// account, never by its internal ID, kind name or secret: the host it
// starts agents at, or its kind's title (its Spec's) when it has no
// address, "a connection" when neither is known. When two in the same
// repository would read the same, each adds what it starts in plain words
// ("agents.example, starts reviewers"; #3216).
func (s *Server) connectionLabels(list []launcher.Launcher) []string {
	labels := make([]string, len(list))
	seen := map[string]int{}
	key := func(i int) string { return strings.ToLower(list[i].Repo) + " " + strings.ToLower(labels[i]) }
	for i, l := range list {
		labels[i] = strings.ToLower(urlHost(l.URL))
		if labels[i] == "" {
			labels[i] = s.kindTitle(l.Kind)
		}
		if labels[i] == "" {
			labels[i] = "a connection"
		}
		seen[key(i)]++
	}
	for i, l := range list {
		if seen[key(i)] > 1 {
			labels[i] += ", starts " + startsWords(l.Serves())
		}
	}
	return labels
}

// startsWords says roles in plain words, e.g. "builders and reviewers".
func startsWords(roles []launcher.Role) string {
	words := make([]string, 0, len(roles))
	for _, r := range roles {
		switch r {
		case launcher.RoleBuilder:
			words = append(words, "builders")
		case launcher.RoleReviewer:
			words = append(words, "reviewers")
		case launcher.RolePlanner:
			words = append(words, "planners")
		case launcher.RoleImprover:
			words = append(words, "improvers")
		default:
			words = append(words, "agents")
		}
	}
	return andList(words)
}

// canOpen says which of repos the person signed in on r can open on the
// code host, keyed in lower case. ok is false when any of them couldn't
// be checked (an error or out of time): then nothing may be named. Unlike
// visible, it doesn't ask whether Mergepace is installed: naming a
// repository the person can open tells them nothing new.
func (s *Server) canOpen(r *http.Request, repos []string) (map[string]bool, bool) {
	out, err := s.access(r, repos, false)
	if err != nil {
		s.Log.Warn("account page: checking access", "err", err)
		return nil, false
	}
	return out, true
}

// accountDeleted is GET /account/deleted: the page after deleting, signed
// out.
func (s *Server) accountDeleted(w http.ResponseWriter, r *http.Request) {
	if s.Auth == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	released, _ := strconv.Atoi(r.URL.Query().Get("claims"))
	s.renderAccount(w, r, &accountView{Deleted: true, Released: min(max(released, 0), 1000)}, "")
}

func (s *Server) renderAccount(w http.ResponseWriter, r *http.Request, v *accountView, problem string) {
	s.render(w, "account", "layout.html", s.page(r, pageData{Title: "Account", Account: v, Error: problem, Help: "/docs/what-mergepace-keeps"}))
}

// answerAccount answers a press on the account page that went wrong:
// an htmx press (Delete my account) gets the block only, with the problem
// said inside it and 200 (htmx drops other answers); anything else the
// whole page with code, as without script.
func (s *Server) answerAccount(w http.ResponseWriter, r *http.Request, code int, v *accountView, problem string) {
	if s.renderHX(w, r, "account", "deleteaccount", s.page(r, pageData{Title: "Account", Account: v, Error: problem})) {
		return
	}
	w.WriteHeader(code)
	s.renderAccount(w, r, v, problem)
}

// msgDeleteAgain ends every message of a step that failed.
const msgDeleteAgain = " Nothing is lost: press Delete my account again in a minute to finish."

// deleteAccount is POST /account/delete: the button. It needs a sign-in
// less than 10 minutes old in this session through GitHub (#5331;
// docs/design/access, "Linking and unlinking"), or, for a company-only
// account, through its company (deleteCompanyAccount).
func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if who.companyOnly() {
		s.deleteCompanyAccount(w, r, who)
		return
	}
	// Nothing is deleted without a fresh sign-in: the press goes to one,
	// and the person presses again (mayChange).
	if ok, again := s.mayChange(r, who, false); !ok {
		goTo(w, r, again)
		return
	}
	login, id := who.Login, who.UserID
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	v := &accountView{Login: login}
	s.signInsOn(r, v) // shown again if a step fails
	db := s.accountStore()
	if db == nil {
		s.answerAccount(w, r, http.StatusServiceUnavailable, v, "Deleting your account needs Mergepace's database, and this server has none. Ask whoever runs it.")
		return
	}
	v.CanDelete = true
	a := store.Account{ID: id, Login: login}
	// The person types their account name first: a wrong or missing one
	// deletes nothing (#2933).
	if !strings.EqualFold(strings.TrimSpace(r.PostFormValue("confirm")), login) {
		s.unsureLaunchers(r, db, a, v)
		s.answerAccount(w, r, http.StatusBadRequest, v, "Type "+login+" to delete your account.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	d, failed := deleteAccountData(ctx, s, db, a)
	if failed != nil {
		// The page shown again lists the launchers deleting leaves, as it
		// did before the press, from what step 1 read: the code host isn't
		// asked twice. Read again as GET /account reads it when step 1
		// couldn't read them.
		switch {
		case d.read:
			s.nameUnsure(r, d.old, d.oldTotal, d.theirs, v)
			v.Looser = s.deleteLooser(ctx, db, a, d.theirs)
		case d.oldUnread:
			s.unsureLaunchers(r, db, a, v)
		}
		s.answerAccount(w, r, http.StatusServiceUnavailable, v, failed.yours+msgDeleteAgain)
		return
	}
	s.takeKeyNotices(r) // notes kept for the person's next page go too

	// 4. Signed out, then the page that says it's done.
	s.Auth.Logout(redirectTo{ResponseWriter: w, path: accountDeletedPath + claimsQuery(d.released), hx: isHX(r)}, r)
}

// deleteCompanyAccount is Delete my account for a session signed in only
// through a company: with a fresh sign-in through it and the account's
// name typed, the account goes with its sign-ins and the roles given to
// it (store.DeleteCompanyAccount), then the person is signed out. One
// tied to agent keys, approvals or connections (made through a GitHub
// sign-in it once had) is refused, saying what to do first.
func (s *Server) deleteCompanyAccount(w http.ResponseWriter, r *http.Request, who accountWho) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	v := s.newAccountView(r, who)
	s.methodsOn(r, who, v, false)
	db := s.linkStore()
	if db == nil {
		s.answerAccount(w, r, http.StatusServiceUnavailable, v, "Deleting your account needs Mergepace's database, and this server has none. Ask whoever runs it.")
		return
	}
	if ok, again := s.mayChange(r, who, true); !ok {
		goTo(w, r, again)
		return
	}
	if v.Login == "" || !strings.EqualFold(strings.TrimSpace(r.PostFormValue("confirm")), v.Login) {
		s.answerAccount(w, r, http.StatusBadRequest, v, "Type "+v.Login+" to delete your account.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountWriteWait)
	defer cancel()
	if err := db.DeleteCompanyAccount(ctx, who.Account, s.now()); err != nil {
		if errors.Is(err, store.ErrNotCompanyOnly) || errors.Is(err, store.ErrCompanyAccountMade) {
			s.answerAccount(w, r, http.StatusConflict, v, err.Error())
			return
		}
		s.Log.Warn("delete account: deleting a company-only account", "err", err)
		s.answerAccount(w, r, http.StatusServiceUnavailable, v, "Mergepace couldn't delete your account just now."+msgDeleteAgain)
		return
	}
	s.Log.Info("company-only account deleted")
	s.Auth.Logout(redirectTo{ResponseWriter: w, path: accountDeletedPath, hx: isHX(r)}, r)
}

// claimsQuery is the query the deleted page reads to say how many claims
// on files were given back ("" for none).
func claimsQuery(n int) string {
	if n <= 0 {
		return ""
	}
	return "?claims=" + strconv.Itoa(n)
}

// accountWriteWait bounds how long deleting waits for this copy's events
// to be written (about every 2 seconds), so their login is renamed in the
// database too.
const accountWriteWait = 10 * time.Second

// accountRenameRetries are the waits before each retry of renaming the
// database's events in the background, when the wait for this copy's
// writes ran out or the rename failed: a few tries, then a log line.
// Together they stay well inside events' renameAddKeep, so events
// recorded meanwhile are renamed as they are recorded.
var accountRenameRetries = []time.Duration{15 * time.Second, 45 * time.Second, 2 * time.Minute}

// accountRenameLimit bounds the background retries (renameLater) as a
// whole: their waits and tries (about 3.5 minutes) fit inside it, and it
// stays inside events' renameAddKeep (5 minutes).
const accountRenameLimit = 4 * time.Minute

// errNotWritten is renameWritten's when this copy's events weren't
// written in time.
var errNotWritten = errors.New("this copy's events weren't written in time")

// renameInMemory puts "a deleted account" in place of a's login in the
// page events this copy holds (DeleteAccount renamed the database's):
// history merges both, so renaming one side only would show the login,
// and the event twice. Events recorded from then on are renamed as they
// are recorded. An event recorded before, by anyone, may be written
// after DeleteAccount's rename with the login (#2286, #2315), so once
// every one is written the database's copies are renamed again; if that
// can't be done now, it is retried in the background (renameLater).
// Other copies keep their own recent events until they age out (the
// guide says so).
func (s *Server) renameInMemory(ctx context.Context, db AccountStore, a store.Account) {
	mark := s.Events.RenameAgent(store.PageEventKinds(), a.Login, store.DeletedAccount)
	if mark == 0 {
		return
	}
	err := s.renameWritten(ctx, db, a, mark, accountWriteWait)
	if err == nil {
		return
	}
	s.Log.Warn("delete account: renaming events written meanwhile, trying again in the background", "err", err)
	// The request ends now, so the retries get their own deadline.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), accountRenameLimit)
	safe.Go("delete account: rename", func() {
		defer cancel()
		s.renameLater(lctx, db, a, mark, accountWriteWait, time.After)
	})
}

// renameWritten waits up to wait for every event this copy recorded up
// to mark to be written, then renames a's login in the database's events
// again, and in what this copy read of them in between.
func (s *Server) renameWritten(ctx context.Context, db AccountStore, a store.Account, mark uint64, wait time.Duration) error {
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if !s.Events.WaitWritten(wctx, mark) {
		return errNotWritten
	}
	if _, err := db.DeleteAccount(ctx, a); err != nil {
		return err
	}
	s.Events.RenameAgent(store.PageEventKinds(), a.Login, store.DeletedAccount) // reads made in between
	return nil
}

// renameLater retries renameWritten for one deletion, after each of
// accountRenameRetries' waits (after gives them; time.After but in
// tests), so a's login never stays in history silently. It stops when
// ctx ends (renameInMemory gives it accountRenameLimit, not the
// request's). It says whether it was done; after the last try or once
// ctx ends it only logs.
func (s *Server) renameLater(ctx context.Context, db AccountStore, a store.Account, mark uint64, wait time.Duration, after func(time.Duration) <-chan time.Time) bool {
	var err error
	for _, d := range accountRenameRetries {
		select {
		case <-ctx.Done():
			s.Log.Error("delete account: events written meanwhile may keep the deleted login", "err", ctx.Err())
			return false
		case <-after(d):
		}
		if err = s.renameWritten(ctx, db, a, mark, wait); err == nil {
			return true
		}
	}
	s.Log.Error("delete account: events written meanwhile may keep the deleted login", "tries", len(accountRenameRetries), "err", err)
	return false
}

// cancelAccountKeys cancels every working key a made (by account ID, or by
// login for keys saved before IDs were kept), and reports how many. It
// reads the keys other server copies changed first. With a
// database the cancel is written there, so every server copy refuses the
// key at its next check; start keys made under a cancelled worker key stop
// with it.
func (s *Server) cancelAccountKeys(ctx context.Context, a store.Account) (int, error) {
	if s.Issued == nil {
		return 0, nil
	}
	now := s.Now()
	// Keys another copy made lately too, not only those listed here.
	if err := s.Issued.Refresh(ctx, now); err != nil {
		return 0, err
	}
	n := 0
	perRepo := map[string]int{}
	var first error
	for _, t := range s.Issued.Live(now) {
		if t.MakerID != a.ID && (t.MakerID != 0 || t.By == "" || !strings.EqualFold(t.By, a.Login)) {
			continue
		}
		if _, err := s.Issued.CancelBy(t.Nonce, store.DeletedAccount, 0, now); err != nil {
			if !errors.Is(err, agenttoken.ErrUnknown) && first == nil {
				first = err
			}
			continue
		}
		n++
		if t.Repo != "" {
			perRepo[t.Repo]++
		}
	}
	for repo, k := range perRepo {
		s.Events.Add(events.Event{Repo: repo, Kind: events.TokenCancelledAll, Agent: store.DeletedAccount, Detail: keysText(k)})
	}
	return n, first
}

// redirectTo is a ResponseWriter whose redirect (a sign-out's) goes to
// path instead.
type redirectTo struct {
	http.ResponseWriter
	path string
	hx   bool // an htmx press: HX-Redirect, so the whole page changes
}

func (r redirectTo) WriteHeader(code int) {
	if code == http.StatusSeeOther || code == http.StatusFound {
		r.Header().Set("Location", r.path)
		if r.hx {
			// htmx would swap the next page into the block: the browser
			// goes there instead.
			r.Header().Set("HX-Redirect", r.path)
			code = http.StatusOK
		}
	}
	r.ResponseWriter.WriteHeader(code)
}

// Sign out on one browser's row of "Where you're signed in" (#3249;
// docs/design/ui, "Layout (amendment, 2026-11-20)", Account). The form
// posts the row's ID (auth.SignIn.ID, the session's hash, which is no
// key to anything) to signOutBrowserPath; auth.Sessions.SignOutBrowser
// ends it only when it is one of the signed-in person's own browser
// sign-ins, and never this browser's (the page's own Sign out does that).
// Any other ID answers 404, saying the same whether it ended already or
// was never theirs, so nothing about other people's sign-ins shows. It
// asks for no fresh sign-in: ending a sign-in gives no one more access,
// as with Sign out, and the access design names only account changes and
// Sign out everywhere for that. The answer is the account page itself,
// with the line saying what happened above the list.
//
// Disconnect on an agent app's row (#3554) posts to the same path with
// the row's ID as app instead of id: auth.Sessions.DisconnectApp ends
// that one agent app sign-in of the person's (its tokens stop at once on
// every server copy), and nothing else; any other ID answers 404 as
// above. It asks for no fresh sign-in either: it only takes access away.
const signOutBrowserPath = "/account/sign-out-browser"

// Lines of Sign out on one browser's row.
const (
	msgBrowserGone      = "That browser isn't signed in any more, so there was nothing to sign out. The list shows where you're signed in now."
	msgBrowserIsThis    = "That's this browser: use Sign out of this browser at the top of the page to sign out here."
	msgBrowserNeedsDB   = "Signing out of one browser needs Mergepace's database, and this server has none. Ask whoever runs it."
	msgBrowserCantReach = "Couldn't sign that browser out: Mergepace can't reach its database right now. Nothing was ended. Try again in a minute."
)

// Lines of Disconnect on an agent app's row (#3554).
const (
	msgAppGone      = "That agent app isn't connected any more, so there was nothing to disconnect. The list shows where you're signed in now."
	msgAppNeedsDB   = "Disconnecting an agent app needs Mergepace's database, and this server has none. Ask whoever runs it."
	msgAppCantReach = "Couldn't disconnect that agent app: Mergepace can't reach its database right now. Nothing was ended. Try again in a minute."
)

// disconnectedLine is the line after Disconnect worked, naming the app
// (the name it registered with: outside text, escaped where shown).
func disconnectedLine(app string) string {
	if app == "" {
		app = "that agent app"
	}
	return "Disconnected " + app + ". It's signed out now: to use it again, connect it again from the app."
}

// signedOutNotes are the lines /account?signed-out=<key> shows after Sign
// out or Disconnect without script: the POST redirects there, so a reload
// asks nothing twice. Only a key from this list counts; text in the
// address is never shown.
var signedOutNotes = map[string]struct {
	line   string
	failed bool
}{
	"browser":        {"Signed out of that browser.", false},
	"app":            {disconnectedLine(""), false},
	"gone":           {msgBrowserGone, true},
	"this":           {msgBrowserIsThis, true},
	"needs-db":       {msgBrowserNeedsDB, true},
	"cant-reach":     {msgBrowserCantReach, true},
	"app-gone":       {msgAppGone, true},
	"app-needs-db":   {msgAppNeedsDB, true},
	"app-cant-reach": {msgAppCantReach, true},
}

// signOutBrowser is POST signOutBrowserPath.
// A company-only account (#5800) signs out its own other browsers and
// disconnects its own agent apps the same way: auth checks the sign-in
// is its account's by Mergepace's account ID.
func (s *Server) signOutBrowser(w http.ResponseWriter, r *http.Request) {
	who, ok := s.accountWho(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	// An agent app's row sends app, a browser's id (#3554).
	appID := r.PostFormValue("app") // parses the form
	_, isApp := r.PostForm["app"]
	var got auth.SignIn
	var err error
	if isApp {
		got, err = s.Auth.DisconnectApp(r.Context(), r, appID)
	} else {
		got, err = s.Auth.SignOutBrowser(r.Context(), r, r.PostFormValue("id"))
	}
	v := &accountView{Login: who.Login, CompanyOnly: who.companyOnly(), SignOutFailed: err != nil}
	gone, needsDB, cantReach := msgBrowserGone, msgBrowserNeedsDB, msgBrowserCantReach
	if isApp {
		gone, needsDB, cantReach = msgAppGone, msgAppNeedsDB, msgAppCantReach
	}
	code := http.StatusOK
	prefix := ""
	if isApp {
		prefix = "app-"
	}
	key := ""
	switch {
	case err == nil && isApp:
		key, v.SignedOut = "app", disconnectedLine(got.Where)
	case err == nil:
		key, v.SignedOut = "browser", "Signed out of that browser."
		if got.Where != "" {
			v.SignedOut = "Signed out of " + got.Where + "."
		}
	case errors.Is(err, auth.ErrNoSuchSignIn):
		key, code, v.SignedOut = prefix+"gone", http.StatusNotFound, gone
	case errors.Is(err, auth.ErrThisBrowser):
		key, code, v.SignedOut = "this", http.StatusBadRequest, msgBrowserIsThis
	case errors.Is(err, auth.ErrNotSignedIn):
		goTo(w, r, "/login?next=%2Faccount")
		return
	case errors.Is(err, auth.ErrNoDatabase) && !s.Auth.CanSignOutEverywhere():
		key, code, v.SignedOut = prefix+"needs-db", http.StatusServiceUnavailable, needsDB
	default:
		if isApp {
			s.Log.Warn("disconnect an agent app: couldn't end the sign-in", "err", err)
		} else {
			s.Log.Warn("sign out of one browser: couldn't end the sign-in", "err", err)
		}
		w.Header().Set("Retry-After", "60")
		key, code, v.SignedOut = prefix+"cant-reach", http.StatusServiceUnavailable, cantReach
	}
	if s.signInsHX(w, r, v, "signins") {
		return
	}
	// Without script: the answer is a redirect to the page, not the page
	// itself, so a reload doesn't send the form again (the line comes from
	// signedOutNotes by key, not from the address).
	if _, known := signedOutNotes[key]; known {
		w.Header().Del("Retry-After")
		http.Redirect(w, r, "/account?signed-out="+key, http.StatusSeeOther)
		return
	}
	page := s.newAccountView(r, who)
	page.SignedOut, page.SignOutFailed = v.SignedOut, v.SignOutFailed
	s.methodsOn(r, who, page, false)
	w.WriteHeader(code)
	s.renderAccount(w, r, page, "")
}

// No reloads (#3106): Sign out on a browser's row answers an htmx press
// with the "Where you're signed in" block, and "Sign out everywhere" with
// its fold in More (#3324), each with the other block out of band
// (signInsHX), 200 whatever happened, with the same line as without
// script said inside it. Where the browser must go to another page (Sign
// in, the code host for a fresh sign-in), goTo sends it there with
// HX-Redirect, so that page isn't swapped into the block.

// signInsHX answers an htmx press with block ("signins" or "everywhere")
// as v leaves it, the list read again, and the other block out of band.
// It reports false, and writes nothing, for any other request.
func (s *Server) signInsHX(w http.ResponseWriter, r *http.Request, v *accountView, block string) bool {
	if !isHX(r) {
		return false
	}
	tooOld := v.TooOld
	s.signInsOn(r, v)
	v.TooOld = v.TooOld || tooOld
	v.Swap = block
	v.EverywhereOpen = block == "everywhere"
	return s.renderHX(w, r, "account", block+"hx", v)
}

// goTo sends the browser to path: a redirect, or for an htmx press
// HX-Redirect (200), so the whole page changes.
func goTo(w http.ResponseWriter, r *http.Request, path string) {
	if isHX(r) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("HX-Redirect", path)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

// heldAnswer keeps an answer (auth.Sessions.Logout's) to look at before
// sending it on: its headers, code and body.
type heldAnswer struct {
	h    http.Header
	code int
	body strings.Builder
}

func (a *heldAnswer) Header() http.Header { return a.h }
func (a *heldAnswer) WriteHeader(code int) {
	if a.code == 0 {
		a.code = code
	}
}
func (a *heldAnswer) Write(b []byte) (int, error) {
	if a.code == 0 {
		a.code = http.StatusOK
	}
	if a.body.Len() < 4<<10 { // a line of text; more is never shown
		a.body.Write(b[:min(len(b), 4<<10-a.body.Len())])
	}
	return len(b), nil
}

// everywhereHX is endEverywhere for an htmx press. Logout's cookies (this
// browser's sign-in ended) are kept. Its redirect to the account page
// saying to sign in again first shows that line in the block; any other
// redirect (the Sign in page saying what ended) is followed by the whole
// browser; a problem (the database can't be reached) is its own line,
// said in the block.
func (s *Server) everywhereHX(w http.ResponseWriter, r *http.Request, login string) {
	a := &heldAnswer{h: http.Header{}}
	s.endEverywhere(a, r)
	for _, c := range a.h.Values("Set-Cookie") {
		w.Header().Add("Set-Cookie", c)
	}
	if ra := a.h.Get("Retry-After"); ra != "" {
		w.Header().Set("Retry-After", ra)
	}
	v := &accountView{Login: login}
	switch to := a.h.Get("Location"); {
	case a.code == http.StatusSeeOther || a.code == http.StatusFound:
		if to != auth.SignInAgainPath {
			goTo(w, r, to)
			return
		}
		v.TooOld = true
	case a.code >= http.StatusBadRequest:
		v.EverywhereSaid = strings.TrimSpace(a.body.String())
		if v.EverywhereSaid == "" {
			v.EverywhereSaid = msgEverywhereFailed
		}
	default:
		// Logout answers only with a redirect or a problem; anything else
		// says nothing ended.
		v.EverywhereSaid = msgEverywhereFailed
	}
	s.signInsHX(w, r, v, "everywhere")
}

// msgEverywhereFailed is said when "Sign out everywhere" ended without a
// line of its own.
const msgEverywhereFailed = "Couldn't sign you out everywhere. Nothing was ended. Try again in a minute."

// "Sign out everywhere" in one step (#2774). The account page's button
// posts to signOutEverywherePath. With a sign-in in this browser less
// than auth.FreshSignIn old, auth.Sessions.Logout signs out everywhere at
// once. Otherwise the browser goes straight to a new sign-in with the code
// host, which comes back to the same path with a GET that finishes it:
// only when this browser pressed the button within auth.FreshSignIn (the
// everywhereCookie, set by the same-origin POST and naming the account)
// and the sign-in is fresh now. Logout itself checks the sign-in's age
// again, so the fresh sign-in rule stays where it is (#2102).
const (
	signOutEverywherePath = "/account/sign-out-everywhere"
	everywhereCookie      = "mergepace_sign_out_everywhere"
)

// signOutEverywhere is POST signOutEverywherePath.
func (s *Server) signOutEverywhere(w http.ResponseWriter, r *http.Request) {
	login, id := s.userID(r)
	if s.Auth == nil || id == 0 {
		http.NotFound(w, r)
		return
	}
	if !s.Auth.CanSignOutEverywhere() {
		if s.signInsHX(w, r, &accountView{Login: login, EverywhereSaid: auth.MsgEverywhereNeedsDB}, "everywhere") {
			return
		}
		http.Error(w, auth.MsgEverywhereNeedsDB, http.StatusServiceUnavailable)
		return
	}
	if s.Auth.RecentSignIn(r) {
		if isHX(r) {
			s.everywhereHX(w, r, login)
			return
		}
		s.endEverywhere(w, r)
		return
	}
	http.SetCookie(w, s.everywhereCookie(strconv.FormatInt(id, 10), int(auth.FreshSignIn/time.Second)))
	goTo(w, r, "/login/github?next="+url.QueryEscape(signOutEverywherePath))
}

// finishSignOutEverywhere is GET signOutEverywherePath, where the new
// sign-in comes back to. Without the button pressed in this browser by
// the same account, nothing happens; with a sign-in still too old (it
// didn't finish), the account page says nothing was signed out.
func (s *Server) finishSignOutEverywhere(w http.ResponseWriter, r *http.Request) {
	_, id := s.userID(r)
	if s.Auth == nil || id == 0 {
		http.NotFound(w, r)
		return
	}
	c, err := r.Cookie(everywhereCookie)
	if err != nil || c.Value != strconv.FormatInt(id, 10) {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	// Single use, whatever happens next.
	http.SetCookie(w, s.everywhereCookie("", -1))
	if !s.Auth.CanSignOutEverywhere() || !s.Auth.RecentSignIn(r) {
		http.Redirect(w, r, auth.SignInAgainPath, http.StatusSeeOther)
		return
	}
	s.endEverywhere(w, r)
}

// endEverywhere hands r to auth.Sessions.Logout as the form "Sign out
// everywhere" sends (everywhere=1), which checks the sign-in again.
func (s *Server) endEverywhere(w http.ResponseWriter, r *http.Request) {
	form := url.Values{"everywhere": {"1"}}
	s.forgetRepoList(r)
	r2 := r.Clone(r.Context())
	r2.Method = http.MethodPost
	r2.Body = http.NoBody
	r2.Form, r2.PostForm = form, form
	s.Auth.Logout(w, r2)
}

// everywhereCookie is the cookie saying this browser pressed "Sign out
// everywhere" (value: the account's code host user ID; not a secret),
// kept maxAge seconds (-1 removes it).
func (s *Server) everywhereCookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: everywhereCookie, Value: value, Path: signOutEverywherePath, MaxAge: maxAge,
		HttpOnly: true, Secure: s.Auth.Secure(), SameSite: http.SameSiteLaxMode}
}

// maxAppNameRunes is the longest app name the account page shows.
const maxAppNameRunes = 60

// shortAppName is an agent app's registered name, trimmed and cut to
// maxAppNameRunes letters (an older grant may hold a longer one).
func shortAppName(name string) string {
	name = strings.TrimSpace(name)
	if r := []rune(name); len(r) > maxAppNameRunes {
		name = strings.TrimSpace(string(r[:maxAppNameRunes]))
	}
	return name
}

// SignInRows are the places the person is signed in, as shared rows: each
// one's Sign out (a browser's) or Disconnect (an agent app's) swaps only
// the "Where you're signed in" block.
func (v *accountView) SignInRows() []uiRow {
	rows := make([]uiRow, 0, len(v.SignIns))
	for _, si := range v.SignIns {
		r := uiRow{}
		post := func(label, field, aria string) *uiAction {
			return &uiAction{Label: label, Post: signOutBrowserPath, Target: "#signins", Aria: aria, Fields: []uiField{{Name: field, Value: si.ID}}}
		}
		if si.Connector {
			// The app's own name (outside text: escaped when drawn, cut to
			// a short length), or, for a grant saved without one, the plain
			// title only: the line never says it again (#5662).
			r.Title = "An agent app you connected"
			if name := shortAppName(si.Where); name != "" {
				r.Title = name
			}
			r.LineHTML = cells(cellText("Connected "), when(si.Created), cellText(", until "), when(si.Ends), cellText(" at the latest"))
			r.Line = ""
			r.Action = post("Disconnect", "app", "Disconnect "+cmp.Or(shortAppName(si.Where), "that agent app"))
		} else {
			switch {
			case si.This:
				r.Title = "This browser"
				if si.Where != "" {
					r.Title += " (" + si.Where + ")"
				}
			case si.Where != "":
				r.Title = si.Where
			default:
				r.Title = "Another browser"
			}
			r.LineHTML = cells(cellText("Signed in "), when(si.Created))
			if !si.This {
				r.Action = post("Sign out", "id", "Sign out of "+cmp.Or(si.Where, "that browser"))
			}
		}
		rows = append(rows, r)
	}
	return rows
}

// SignedNotice is the line after Sign out or Disconnect on a row: an error
// when it failed, else a plain note.
func (v *accountView) SignedNotice() *uiNotice {
	if v.SignOutFailed {
		return v.Bad(v.SignedOut)
	}
	return v.Notice(v.SignedOut)
}

// MessageRows are the two kinds of message Mergepace keeps for the person:
// the bell's notifications (the count says what needs them) and the digest.
func (p pageData) MessageRows() []uiRow {
	line := "Off on this server"
	if b := p.Head.Bell; b != nil {
		line = "Nothing needs you"
		if b.Open > 0 {
			line = strconv.Itoa(b.Open) + " need you"
		}
	}
	return []uiRow{
		{Title: "Notifications", Line: line, Action: &uiAction{Label: "Open", Href: "/notifications"}},
		{Title: "Your digest", Line: "What happened in your repositories since the last daily digest", Action: &uiAction{Label: "Open", Href: "/account/digest"}},
	}
}

// Deleting one account's data, steps 1 to 3 of "Delete my account"
// (above): the person's own press and an operator's Delete account
// on a person's page (internal/web/operator) run the same steps, so both
// delete the same things.

// accountDeletion is what deleteAccountData read and did, so a press that
// stopped partway can show the page again without asking twice.
type accountDeletion struct {
	// old are the launchers saved by login (oldTotal of them), and theirs
	// whether the login is still the account's; read: they were read.
	// oldUnread: they couldn't be read at all.
	old       []launcher.Launcher
	oldTotal  int
	theirs    bool
	read      bool
	oldUnread bool
	// released is how many claims on files were given back.
	released int
}

// deleteStep is the step that failed, said to the person deleting their
// own account (yours) and to an operator deleting someone's (theirs).
// Each step is safe to run again.
type deleteStep struct{ yours, theirs string }

var (
	stepConnections = &deleteStep{"Mergepace couldn't remove your connections just now.", "Mergepace couldn't remove their connections just now."}
	stepLogin       = &deleteStep{"Mergepace couldn't check your " + hostName + " account just now.", "Mergepace couldn't check their " + hostName + " account just now."}
	stepKeys        = &deleteStep{"Mergepace couldn't cancel all your access keys just now, so some may still work.", "Mergepace couldn't cancel all their access keys just now, so some may still work."}
	stepSignIns     = &deleteStep{"Mergepace couldn't delete your sign-ins just now.", "Mergepace couldn't delete their sign-ins just now."}
	stepClaims      = &deleteStep{"Mergepace couldn't give back the tasks you hold just now.", "Mergepace couldn't give back the tasks they hold just now."}
)

// deleteAccountData runs steps 1 to 3 of deleting a's account: launchers
// and their sealed secrets first, then keys, then sign-ins, connections
// and notifications, with their login in history renamed, and their
// claims given back. failed is the step that stopped it (nil when all
// ran); pressing again finishes it.
func deleteAccountData(ctx context.Context, s *Server, db AccountStore, a store.Account) (d accountDeletion, failed *deleteStep) {
	// 1. Launchers and their sealed secrets, first: by account ID, and
	// those saved by login only while the login is still theirs.
	// The code host is asked only when there are such launchers.
	old, oldTotal, err := db.OldAccountLaunchers(ctx, a)
	if err != nil {
		s.Log.Warn("delete account: reading launchers saved by login", "err", err)
		d.oldUnread = true
		return d, stepConnections
	}
	d.old, d.oldTotal = old, oldTotal
	if len(old) > 0 {
		d.theirs, err = s.loginIsTheirs(ctx, a)
	}
	if err != nil {
		s.Log.Warn("delete account: reading the login's account", "err", err)
		d.theirs = false
		return d, stepLogin
	}
	d.read = true
	gone, failed := deleteAccountLaunchers(ctx, s, db, a, d.theirs)
	if failed != nil {
		return d, failed
	}

	// 2. Their keys, refused everywhere from now on.
	n, err := s.cancelAccountKeys(ctx, a)
	if err != nil {
		s.Log.Warn("delete account: cancelling keys", "cancelled", n, "err", err)
		return d, stepKeys
	}

	// 3. Sign-ins, connections, notifications; history renamed. Events
	// by their login this copy hasn't written yet may be written after
	// the database's rename: renameInMemory runs it again once they are.
	got, err := db.DeleteAccount(ctx, a)
	if err != nil {
		s.Log.Warn("delete account: deleting sign-ins and history names", "err", err)
		return d, stepSignIns
	}
	s.renameInMemory(ctx, db, a)
	// A key made in the meantime (another browser or a connector still
	// signed in until its next check) is cancelled too.
	more, err := s.cancelAccountKeys(ctx, a)
	n += more
	if err != nil {
		s.Log.Warn("delete account: cancelling keys made meanwhile", "cancelled", more, "err", err)
		return d, stepKeys
	}
	// Claims on files held by the account's keys and connector sessions are
	// given back at once, not left until they run out (#3065).
	d.released, err = s.releaseCancelledClaims("", a.ID)
	if err != nil {
		s.Log.Warn("delete account: giving back claims", "given_back", d.released, "err", err)
		return d, stepClaims
	}
	s.Log.Info("account deleted", "launchers", len(gone), "keys", n, "claims", d.released, "sign_ins", got.SignIns, "connections", got.Connections, "renamed", got.Renamed)
	return d, nil
}

// deleteAccountLaunchers is step 1's removal: a's launchers go, each
// launcher's CI start keys cancelled with it, and a removal that makes
// reviewer approvals count says so (#4944).
func deleteAccountLaunchers(ctx context.Context, s *Server, db AccountStore, a store.Account, theirs bool) ([]launcher.Launcher, *deleteStep) {
	// What deleting them makes looser is read first, so each removal's
	// event can say it (removalsCounting); deleting doesn't wait on it.
	before, cut, berr := db.AccountRepoLaunchers(ctx, a, theirs)
	if berr != nil {
		s.Log.Warn("delete account: reading the launchers of the person's repositories; each builder removed counts as making approvals count", "err", berr)
	}
	gone, err := db.DeleteAccountLaunchers(ctx, a, theirs)
	if err != nil {
		s.Log.Warn("delete account: removing launchers", "err", err)
		return nil, stepConnections
	}
	_, counts := removalsCounting(before, gone, berr == nil && !cut)
	for _, l := range gone {
		if s.Issued != nil {
			if _, err := s.Issued.CancelCIStarts(l.ID, "launcher "+l.ID+" removed", s.Now()); err != nil {
				s.Log.Warn("delete account: its CI start keys are cancelled at the next read of the keys", "launcher", l.ID, "err", err)
			}
		}
		// A removal that makes reviewer approvals count says so, so Today ›
		// Needs you shows it (#4944).
		s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherRemoved, Agent: store.DeletedAccount, Launcher: l.ID, Detail: removedDetail(l, counts[l.ID])})
		s.forgetSameAccount(l.Repo) // a removed launcher holds nothing
	}
	return gone, nil
}

// msgOperatorDeleteAgain ends every message of an operator's Delete
// account that stopped partway.
const msgOperatorDeleteAgain = " Nothing is lost: press Delete account again in a minute to finish."

// operatorDeleteAccount is an operator's Delete account on p's page: the
// same steps as the person's own Delete my account, for each of p's
// GitHub sign-ins, or, for an account that signs in only through a
// company, the same as theirs (store.DeleteCompanyAccount, which refuses
// one tied to keys, approvals or connections). This copy's sessions of p
// are read again at once; other copies refuse them at their next check.
// It answers "" when done, else what stopped it and what to do.
func operatorDeleteAccount(ctx context.Context, s *Server, p store.OperatorPersonDetail) string {
	if s.Auth != nil {
		defer s.Auth.Recheck(p.ID)
	}
	if len(p.CodeHost) == 0 {
		return operatorDeleteCompany(ctx, s, p.ID)
	}
	db := s.accountStore()
	if db == nil {
		return "Deleting an account needs Mergepace's database, and this server has none."
	}
	for _, g := range p.CodeHost {
		if _, failed := deleteAccountData(ctx, s, db, store.Account{ID: g.UserID, Login: g.Login}); failed != nil {
			return failed.theirs + msgOperatorDeleteAgain
		}
	}
	return ""
}

func operatorDeleteCompany(ctx context.Context, s *Server, account int64) string {
	db := s.linkStore()
	if db == nil {
		return "Deleting an account needs Mergepace's database, and this server has none."
	}
	err := db.DeleteCompanyAccount(ctx, account, s.now())
	switch {
	case err == nil:
		return ""
	case errors.Is(err, store.ErrNotCompanyOnly):
		return "This account has a " + hostName + " sign-in now. Reload the page, then press Delete account again."
	case errors.Is(err, store.ErrCompanyAccountMade):
		return "This account was used with a " + hostName + " sign-in that made agent keys, approvals or connections, so it can't be deleted from here. Once they sign in with that " + hostName + " account, delete it again."
	}
	s.Log.Warn("operator: deleting a company-only account", "err", err)
	return "Mergepace couldn't delete the account just now." + msgOperatorDeleteAgain
}

// signInEnder ends every sign-in of an account (store.DB, as auth's
// Backend has it).
type signInEnder interface {
	EndAccountSignIns(ctx context.Context, accountID, userID int64, now time.Time) (auth.EndedSignIns, error)
}

// operatorSignOut is an operator's Sign out everywhere on p's page: the
// same store function the person's own Sign out everywhere ends their
// sign-ins with (every browser and agent app, by account and by each
// GitHub sign-in). This copy reads p's sessions again at once; other
// copies refuse them at their next check. Without sign-ins kept in a
// database, or for an account with no GitHub sign-in, there is nothing it
// can end (as for the person's own): operator.ErrNoSignOut.
func operatorSignOut(ctx context.Context, s *Server, p store.OperatorPersonDetail) error {
	var db signInEnder
	for _, c := range []any{s.signIns(), s.Launch.Store} {
		if e, ok := c.(signInEnder); ok {
			db = e
			break
		}
	}
	if db == nil || len(p.CodeHost) == 0 || s.Auth == nil || !s.Auth.CanSignOutEverywhere() {
		return operator.ErrNoSignOut
	}
	defer s.Auth.Recheck(p.ID)
	for _, g := range p.CodeHost {
		if _, err := db.EndAccountSignIns(ctx, p.ID, g.UserID, s.Now()); err != nil {
			return err
		}
	}
	return nil
}
