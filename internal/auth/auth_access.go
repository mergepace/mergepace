package auth

import (
	"context"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/par"
)

// Current returns the person signed in with GitHub, or nil. A session
// signed in only through an organization's own sign-in is nil here:
// Account returns it.
func (s *Sessions) Current(r *http.Request) *User {
	sess := s.session(r)
	if sess == nil {
		return nil
	}
	u := s.userOf(sess)
	return &u
}

// Account returns the person signed in on r with any sign-in, a session
// signed in only through an organization's own sign-in included (its ID
// and Login empty, its AccountID set), or nil. Read as Current reads: a
// request that changes something is checked with the database first.
// Use it only where such a session may be: anything that reads GitHub or
// a code host role uses Current.
func (s *Sessions) Account(r *http.Request) *User {
	sess := s.lookup(r, !safeMethod(r.Method))
	if sess == nil {
		return nil
	}
	u := s.userOf(sess)
	return &u
}

// SessionHash names the live session r has, as the database keeps it: what is
// kept with a session is found by it (internal/hosttoken). "" for none. It
// can't be used as the session.
func (s *Sessions) SessionHash(r *http.Request) string {
	c, err := r.Cookie(s.sessionName())
	if err != nil || s.Account(r) == nil {
		return ""
	}
	return hashID(c.Value)
}

// Check is Current, also saying why there is no one (NotRefused when
// there is): one check of the session decides both, so the reason given
// is the reason the request was refused (#2140). Only Check reads the
// database to tell why a session not saved there is refused; Current
// refuses it without the read.
func (s *Sessions) Check(r *http.Request) (*User, Refusal) {
	sess, why := s.lookupWhy(r, !safeMethod(r.Method), true)
	if sess == nil || !sess.gitHub() {
		if why == NotRefused {
			why = RefusedEnded // never: no session is a refusal (fail closed)
		}
		return nil, why
	}
	u := s.userOf(sess)
	return &u, NotRefused
}

// userOf copies sess's person under the lock, with its sign-ins: a check
// of the database may fill in its account and sign-ins at the same time.
func (s *Sessions) userOf(sess *session) User {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := sess.user
	u.Session = &access.Session{SignIns: slices.Clone(sess.signIns), CodeHost: sess.gitHub()}
	return u
}

// gitHub is whether sess signed in with GitHub: it has the person's
// GitHub user (and token). A session signed in only through an
// organization's own sign-in hasn't.
func (sess *session) gitHub() bool { return sess.user.ID > 0 }

// session is r's session when it signed in with GitHub, else nil: what
// everything that reads GitHub, or acts for the person there, works from.
func (s *Sessions) session(r *http.Request) *session {
	sess := s.lookup(r, !safeMethod(r.Method))
	if sess == nil || !sess.gitHub() {
		return nil
	}
	return sess
}

// Refusal is why a request that changes something got no session
// (Check).
type Refusal int

const (
	// NotRefused: the request has a session it may act with.
	NotRefused Refusal = iota
	// RefusedEnded: no session, or one that ended (signed out, expired):
	// signing in again makes a new one.
	RefusedEnded
	// RefusedUnsaved: a session known here but never saved to the
	// database where sessions are kept (#2112): it still reads pages, and
	// signing in again makes a saved one.
	RefusedUnsaved
	// RefusedOutage: the database, where sessions are kept, can't answer
	// now, so the session can't be confirmed: signing in again would fail
	// too (MsgCantSignIn); trying again in a minute may work.
	RefusedOutage
)

// unsavedRefusal is why a form with session id, not saved to the
// database, is refused: signing in again saves a new one, unless the
// database doesn't answer now, when signing in again would fail too
// (MsgCantSignIn) and trying again in a minute is the next step (#2140).
// It only reads the database to tell the two apart: the session is
// refused either way. The read takes a slot of the unknown sessions' cap
// (takeLookupSlot): with none free, it can't tell, so it says to try again.
func (s *Sessions) unsavedRefusal(ctx context.Context, id string, now time.Time) Refusal {
	db := s.backend()
	if db == nil {
		return RefusedOutage
	}
	if !s.takeLookupSlot(now, lookupExplain) {
		return RefusedOutage
	}
	defer s.giveLookupSlot()
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	if _, _, err := db.LoadSignIn(ctx, hashID(id), now); err != nil {
		s.cfg.Log.Warn("sign-in: couldn't read the session from the database", "err", err)
		return RefusedOutage
	}
	return RefusedUnsaved
}

// slotUse is why a lookup slot is wanted, so a refusal is counted and
// logged with what the person was told.
type slotUse int

const (
	// lookupUnknown: a session ID not known here; refused, the person is
	// shown as signed out.
	lookupUnknown slotUse = iota
	// lookupExplain: only to say why a form from an unsaved session is
	// refused (unsavedRefusal); refused, the person is told to try again
	// in a minute.
	lookupExplain
	slotUses
)

// takeLookupSlot takes one of the maxUnknownLookups slots for a database
// read of a session not confirmed here (unknown here, or not saved there),
// so a flood of them can't tie up the database (#1670). With none free, it
// counts the refusal under why, logs now and then, and says false. Give a
// taken slot back with giveLookupSlot as soon as the read is done.
func (s *Sessions) takeLookupSlot(now time.Time, why slotUse) bool {
	s.mu.Lock()
	if s.unknownBusy < maxUnknownLookups {
		s.unknownBusy++
		s.mu.Unlock()
		return true
	}
	s.lookupsRefused[why]++
	n, log := s.lookupsRefused[why], now.Sub(s.refusedLogged[why]) >= refusedLogEvery
	if log {
		s.lookupsRefused[why], s.refusedLogged[why] = 0, now
	}
	s.mu.Unlock()
	if !log {
		return false
	}
	if why == lookupExplain {
		s.cfg.Log.Warn("sign-in: too many unknown sessions checked at once; some people pressing Allow on an agent app's consent page were told to try again in a minute without a check (signing in again may fix it). If it keeps happening, look for a flood of made-up cookies or a slow database", "told_try_again", n)
	} else {
		s.cfg.Log.Warn("sign-in: too many unknown sessions checked at once; some people were shown as signed out without a check (they can reload the page). If it keeps happening, look for a flood of made-up cookies or a slow database", "shown_signed_out", n)
	}
	return false
}

// giveLookupSlot gives back a slot takeLookupSlot took.
func (s *Sessions) giveLookupSlot() {
	s.mu.Lock()
	s.unknownBusy--
	s.mu.Unlock()
}

// lookup finds r's session. With confirm, a saved session is checked with
// the database first, and refused when the database can't answer; one not
// saved there while sessions are kept there is refused (#2112).
func (s *Sessions) lookup(r *http.Request, confirm bool) *session {
	sess, _ := s.lookupWhy(r, confirm, false)
	return sess
}

// lookupWhy is lookup, also saying why it found no session. Only with
// explain does it read the database just to say why (unsavedRefusal);
// without it, that reason is a guess the caller throws away.
func (s *Sessions) lookupWhy(r *http.Request, confirm, explain bool) (*session, Refusal) {
	c, err := r.Cookie(s.sessionName())
	if err != nil || !ValidID(c.Value) {
		return nil, RefusedEnded
	}
	now := s.cfg.Now()
	s.mu.Lock()
	sess, ok := s.sessions[c.Value]
	idled := ok && !sess.idleUntil.IsZero() && now.After(sess.idleUntil)
	if ok && (now.After(sess.expires) || (idled && !sess.saved)) {
		// Only here: its end here is its end. A saved session idle here
		// may be in use on another copy: the database's idle end decides
		// (LoadSignIn below).
		delete(s.sessions, c.Value)
		s.mu.Unlock()
		return nil, RefusedEnded
	}
	if ok && !sess.saved && confirm && s.db != nil {
		// Sessions are kept in the database, but this one isn't there:
		// "Sign out everywhere" on another copy can't reach it, and
		// saving it now would bring back one ended there. A request that
		// changes something is refused, as while the database can't
		// answer (fail closed): signing in again makes a saved session.
		// Reading pages goes on as before (#2112).
		s.mu.Unlock()
		if !explain {
			return nil, RefusedUnsaved
		}
		return nil, s.unsavedRefusal(r.Context(), c.Value, now)
	}
	// A request that changes something (a form sent, such as Allow on an
	// agent app's consent page) is checked with the database first, so a
	// session signed out on another copy, by "Sign out everywhere" too,
	// can't act in the half minute this copy would trust it (#978).
	fresh := ok && (!sess.saved || (!idled && !confirm && now.Sub(sess.checked) < recheckAfter))
	if fresh {
		sess.idleUntil = idleEnd(now, sess.expires)
	}
	s.mu.Unlock()
	if fresh {
		return sess, NotRefused
	}
	// Without an answer from the database, a saved session already known
	// here goes on working for reading, but only for OutageMax after it
	// was last confirmed there (fail closed): it may have been signed out
	// on another copy. A request that changes something gets no such
	// grace (fail closed), so a session ended on another copy can't press
	// Allow on an agent app's consent page during an outage (#978);
	// signing out needs no session here (Logout). One signed out or
	// removed here (while the database was read, or before) stays signed
	// out.
	unanswered := func() (*session, Refusal) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.db == nil || s.ended.Has(c.Value, s.cfg.Now()) || (sess != nil && s.sessions[c.Value] != sess) {
			// Nothing kept in a database (unknown here is unknown), or
			// signed out here.
			return nil, RefusedEnded
		}
		if sess == nil || confirm || now.Sub(sess.checked) >= OutageMax || (!sess.idleUntil.IsZero() && now.After(sess.idleUntil)) {
			return nil, RefusedOutage
		}
		return sess, NotRefused
	}
	db := s.backend()
	if db == nil {
		return unanswered() // nil when unknown
	}
	h := hashID(c.Value)
	unknown := sess == nil
	if unknown {
		// Unknown here: answered from a recent "not found", and read
		// from the database only while a slot is free (#1670).
		s.mu.Lock()
		notFound := s.notFound.has(h, now)
		s.mu.Unlock()
		if notFound || !s.takeLookupSlot(now, lookupUnknown) {
			return nil, RefusedEnded
		}
	}
	saved, found, err := func() (SavedSession, bool, error) {
		if unknown {
			// The slot bounds database reads only: give it back as soon
			// as the read ends, even if it panics.
			defer s.giveLookupSlot()
		}
		ctx, cancel := context.WithTimeout(r.Context(), dbTimeout)
		defer cancel()
		return db.LoadSignIn(ctx, h, now)
	}()
	if err != nil {
		s.cfg.Log.Warn("sign-in: couldn't read the session from the database", "err", err)
		return unanswered()
	}
	idle := idleEnd(now, saved.Expires)
	if found && saved.IdleUntil.Before(idle.Add(-idleSlack)) {
		// In use: the idle end kept in the database moves on, so every
		// copy keeps the session (at most once per idleSlack). A failed
		// write is tried again at the next check.
		s.touch(r.Context(), db, h, idle)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended.Has(c.Value, s.cfg.Now()) {
		// Signed out here while the database was read.
		return nil, RefusedEnded
	}
	if !found {
		// Signed out on another copy, or ended.
		if cur := s.sessions[c.Value]; cur != nil && cur.saved {
			delete(s.sessions, c.Value)
		} else if cur == nil && sess == nil {
			// Unknown here and there: asked about again only after
			// notFoundTTL.
			s.notFound.add(h, now)
		}
		return nil, RefusedEnded
	}
	if cur := s.sessions[c.Value]; cur != nil {
		cur.checked, cur.idleUntil = now, idle
		cur.user.AccountID = saved.User.AccountID
		cur.signIns = saved.SignIns
		if !cur.gitHub() && len(cur.signIns) == 0 {
			// Its only sign-in is gone (the organization's sign-in was
			// changed or removed): the session ends with it.
			delete(s.sessions, c.Value)
			return nil, RefusedEnded
		}
		return cur, NotRefused
	}
	var tok string
	if saved.User.ID > 0 || len(saved.Token) > 0 {
		// A session with no GitHub sign-in has no token to open.
		var err error
		if tok, err = s.sealer.Open(sealID(saved.ID), saved.Token); err != nil {
			s.cfg.Log.Warn("sign-in: a saved session's token can't be opened (MERGEPACE_TOKEN_KEY changed?); signing in again fixes it")
			return nil, RefusedEnded
		}
	} else if saved.User.AccountID <= 0 || len(saved.SignIns) == 0 {
		// Neither GitHub nor an account with a sign-in: not a session.
		return nil, RefusedEnded
	}
	sess = &session{user: saved.User, token: tok, signIns: saved.SignIns, created: saved.Created, expires: saved.Expires, idleUntil: idle, saved: true, checked: now}
	s.prune(now)
	s.makeRoom(sess.user)
	s.sessions[c.Value] = sess
	return sess, NotRefused
}

// safeMethod reports whether an HTTP method only reads.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// touch moves saved session h's idle end on to idle in the database.
func (s *Sessions) touch(ctx context.Context, db Backend, h string, idle time.Time) {
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	if err := db.TouchSignIn(ctx, h, idle); err != nil {
		s.cfg.Log.Warn("sign-in: couldn't move a session's idle end on in the database; tried again at the next check", "err", err)
	}
}

// Repos lists the repositories the person signed in on r can open on GitHub
// where the Mergepace app is installed, sorted, reused for five minutes. A
// GitHub App's user token lists exactly those. One listing runs at a time per
// person, with its own deadline; a page that can't wait gets the previous list.
func (s *Sessions) Repos(ctx context.Context, r *http.Request) ([]string, error) {
	sess := s.session(r)
	if sess == nil {
		return nil, nil
	}
	s.mu.Lock()
	if sess.repoList == nil {
		sess.repoList = &listcache.Cache{TTL: accessTTL, FailTTL: time.Minute, Timeout: time.Minute, Now: s.cfg.Now}
	}
	c, tok := sess.repoList, sess.token
	s.mu.Unlock()
	repos, err := c.Get(ctx, func(ctx context.Context) ([]string, error) { return s.listRepos(ctx, sess, tok) })
	if err == nil && len(repos) > 0 {
		// These are known to be visible: save the access checks.
		now := s.cfg.Now()
		s.mu.Lock()
		for _, repo := range repos {
			key := strings.ToLower(repo)
			// Listed, so any single sign-on refusal is over (#378).
			if sess.sso != nil {
				sess.sso.Delete(key)
			}
			// Only while there is room: a long list never pushes out
			// answers CanSee read itself.
			if c := sess.accessCache(); c.Len() < maxAccess {
				c.Put(key, seen{ok: true, at: now})
			}
		}
		s.mu.Unlock()
	}
	return repos, err
}

// ReposChanged has the next Repos of everybody with a repository of owner
// read the list again: the code host said that somebody's access there
// changed. Only the lists this copy keeps.
func (s *Sessions) ReposChanged(owner string) {
	s.mu.Lock()
	var lists []*listcache.Cache
	for _, sess := range s.sessions {
		if sess.repoList != nil {
			lists = append(lists, sess.repoList)
		}
	}
	s.mu.Unlock()
	for _, c := range lists {
		c.ResetIf(func(list []string) bool { return hasRepoOf(list, owner) })
	}
}

func hasRepoOf(list []string, owner string) bool {
	return slices.ContainsFunc(list, func(repo string) bool {
		o, _, _ := strings.Cut(repo, "/")
		return strings.EqualFold(o, owner)
	})
}

// CanWrite reports whether the repository list last read from GitHub for
// the person signed in on r (Repos) said they may push to repo (write
// access or more), and that list is younger than accessTTL. It never asks
// GitHub: pages that show something only to people with write access read
// it on every visit. Anything it doesn't know is false (fail closed): no
// session, no list read yet or lately, a repository the list left out or
// one past the first maxWritable with write access.
func (s *Sessions) CanWrite(r *http.Request, repo string) bool {
	sess := s.session(r)
	if sess == nil {
		return false
	}
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.writableAt.IsZero() || now.Sub(sess.writableAt) >= accessTTL || now.Before(sess.writableAt) {
		return false
	}
	return sess.writable[strings.ToLower(repo)]
}

// CanSeePrivate reports whether the repository list last read from GitHub
// for the person signed in on r (Repos) holds repo and says it is private,
// and that list is younger than accessTTL: the person can see a private
// repository. Like CanWrite, it never asks GitHub, and anything it doesn't
// know is false (fail closed): no session, no list read yet or lately, a
// public repository, one the list left out or one past the first
// maxPrivate private ones.
func (s *Sessions) CanSeePrivate(r *http.Request, repo string) bool {
	sess := s.session(r)
	if sess == nil {
		return false
	}
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess.writableAt.IsZero() || now.Sub(sess.writableAt) >= accessTTL || now.Before(sess.writableAt) {
		return false
	}
	return sess.private[strings.ToLower(repo)]
}

// ReadToken is the GitHub token of the person signed in on r and their
// login, for reading repo on their behalf with their own hourly limit
// rather than the installation's (#3943). ok is false (no token) unless a
// check younger than accessTTL (Repos or CanSee) found they can open repo:
// it never asks GitHub, and anything it doesn't know gives no token. The
// token is for reads, and for the one write a person presses on their own
// behalf (their answer to a question in Today › Needs you, posted as
// them); it never answers who may do what (fail closed: access is still
// checked as before, the write's included). Never log, return or show it.
func (s *Sessions) ReadToken(r *http.Request, repo string) (login, token string, ok bool) {
	sess := s.session(r)
	if sess == nil {
		return "", "", false
	}
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	a, seen := sess.accessAnswer(strings.ToLower(repo))
	if !seen || !a.ok || now.Sub(a.at) >= accessTTL || now.Before(a.at) || sess.token == "" || sess.user.Login == "" {
		return "", "", false
	}
	return sess.user.Login, sess.token, true
}

// ForgetReposdrops the repository list and the "can't see it" answers
// kept for the person signed in on r, and for nobody else, so the next
// Repos or CanSee asks GitHub again: after installing the app on a
// repository (GET /installed), it shows at once. "Can see it" answers are
// kept: installing never takes access away.
//
// It returns the last list the person's session read from GitHub (lower
// case), so the caller can tell which repository is new. full is false
// when there is none to compare with: the session never read a list (a
// fresh sign-in), or the last one was cut short or held more than
// maxAccess repositories. Then every repository could look new, and the
// caller must find the new one another way (InstallationRepos).
func (s *Sessions) ForgetRepos(r *http.Request) (known []string, full bool) {
	sess := s.session(r)
	if sess == nil {
		return nil, false
	}
	s.mu.Lock()
	c := sess.repoList
	known, full = slices.Clone(sess.listed), sess.listedOK
	sess.listed, sess.listedOK = nil, false
	if sess.access != nil {
		var gone []string
		sess.access.Range(func(key string, a seen) bool {
			if !a.ok {
				gone = append(gone, key)
			}
			return true
		})
		for _, key := range gone {
			sess.access.Delete(key)
		}
	}
	s.mu.Unlock()
	if c != nil {
		c.Reset()
	}
	return known, full
}

// maxInstallationRepos bounds the repositories InstallationRepos reads.
const maxInstallationRepos = 100

// InstallationRepos lists repositories of installation id that the person
// signed in on r can open, with their own token (at most
// maxInstallationRepos, sorted). GitHub answers only for installations the
// person has access to, so an id from a link is never trusted on its own:
// one they can't see is an error.
func (s *Sessions) InstallationRepos(ctx context.Context, r *http.Request, id int64) ([]string, error) {
	sess := s.session(r)
	if sess == nil || id <= 0 {
		return nil, errors.New("not signed in")
	}
	s.mu.Lock()
	tok := sess.token
	s.mu.Unlock()
	var batch struct {
		Repositories []struct {
			FullName string `json:"full_name"`
		} `json:"repositories"`
	}
	path := fmt.Sprintf("/user/installations/%d/repositories?per_page=%d", id, maxInstallationRepos)
	if _, _, err := s.get(ctx, tok, path, &batch); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(batch.Repositories))
	for _, r := range batch.Repositories {
		if r.FullName != "" && len(out) < maxInstallationRepos {
			out = append(out, r.FullName)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]) < strings.ToLower(out[j]) })
	return out, nil
}

// Limits on one listing.
const (
	maxInstallations = 20
	maxRepoPages     = 30 // of 100: up to 3,000 per installation
)

func (s *Sessions) listRepos(ctx context.Context, sess *session, tok string) ([]string, error) {
	var inst struct {
		Installations []struct {
			ID int64 `json:"id"`
		} `json:"installations"`
	}
	// GitHub leaves out the repositories of organizations whose single
	// sign-on the person hasn't authorized, and says which by ID.
	var orgs []int64
	note := func(h http.Header) {
		for _, id := range parseSSO(h).orgs {
			if len(orgs) < maxLeftOut && !containsID(orgs, id) {
				orgs = append(orgs, id)
			}
		}
	}
	_, hdr, err := s.get(ctx, tok, "/user/installations?per_page=100", &inst)
	if err != nil {
		return nil, err
	}
	note(hdr)
	cut := len(inst.Installations) > maxInstallations
	if len(inst.Installations) > maxInstallations {
		s.cfg.Log.Warn("repository list: only the first installations are read", "installations", len(inst.Installations), "read", maxInstallations)
		inst.Installations = inst.Installations[:maxInstallations]
	}
	// Side by side, a few at a time: one after another, each installation
	// made the person's pages wait longer (#1650).
	parts := make([]installationRepos, len(inst.Installations))
	for _, err := range par.Each(ctx, len(parts), installationsAtOnce, func(ctx context.Context, i int) error {
		var err error
		parts[i], err = s.installationRepos(ctx, tok, inst.Installations[i].ID)
		return err
	}) {
		if err != nil {
			return nil, err // never a list with an installation missing
		}
	}
	repos, writable, private := []string{}, []string{}, []string{}
	for _, p := range parts {
		repos = append(repos, p.repos...)
		writable = append(writable, p.writable...)
		private = append(private, p.private...)
		cut = cut || p.cut
		for _, h := range p.headers {
			note(h)
		}
	}
	sort.Slice(repos, func(i, j int) bool { return strings.ToLower(repos[i]) < strings.ToLower(repos[j]) })
	// The first maxWritable in the list's order, so every repository with
	// write access among the list's first maxWritable is kept.
	sort.Slice(writable, func(i, j int) bool { return strings.ToLower(writable[i]) < strings.ToLower(writable[j]) })
	if len(writable) > maxWritable {
		writable = writable[:maxWritable]
	}
	push := make(map[string]bool, len(writable))
	for _, r := range writable {
		push[strings.ToLower(r)] = true
	}
	// Likewise the first maxPrivate private ones.
	sort.Slice(private, func(i, j int) bool { return strings.ToLower(private[i]) < strings.ToLower(private[j]) })
	if len(private) > maxPrivate {
		private = private[:maxPrivate]
	}
	priv := make(map[string]bool, len(private))
	for _, r := range private {
		priv[strings.ToLower(r)] = true
	}
	left := s.leftOutOrgs(ctx, sess, tok, orgs)
	s.mu.Lock()
	sess.writable, sess.private, sess.writableAt = push, priv, s.cfg.Now()
	sess.leftOut = left
	sess.listed, sess.listedOK = nil, false
	if !cut && len(repos) <= maxAccess {
		sess.listed = make([]string, len(repos))
		for i, r := range repos {
			sess.listed[i] = strings.ToLower(r)
		}
		sess.listedOK = true
	}
	s.mu.Unlock()
	return repos, nil
}

// installationsAtOnce is how many installations' repositories listRepos
// reads at once.
const installationsAtOnce = 5

// installationRepos is what one installation adds to a person's list.
type installationRepos struct {
	repos, writable, private []string
	headers                  []http.Header // each page's, for what single sign-on left out
	cut                      bool          // it has more than maxRepoPages
}

// installationRepos reads the repositories of installation id the person
// with tok can open.
func (s *Sessions) installationRepos(ctx context.Context, tok string, id int64) (out installationRepos, err error) {
	for page := 1; ; page++ {
		if page > maxRepoPages {
			s.cfg.Log.Warn("repository list: installation has more repositories than are read", "installation", id, "read", maxRepoPages*100)
			out.cut = true
			return out, nil
		}
		var batch struct {
			Repositories []struct {
				FullName string `json:"full_name"`
				// Private, as GitHub gives it with the list: no
				// extra call.
				Private bool `json:"private"`
				// The person's access, as GitHub gives it with the
				// list: no extra call.
				Permissions struct {
					Admin bool `json:"admin"`
					Push  bool `json:"push"`
				} `json:"permissions"`
			} `json:"repositories"`
		}
		path := fmt.Sprintf("/user/installations/%d/repositories?per_page=100&page=%d", id, page)
		_, hdr, err := s.get(ctx, tok, path, &batch)
		if err != nil {
			return out, err
		}
		out.headers = append(out.headers, hdr)
		for _, r := range batch.Repositories {
			out.repos = append(out.repos, r.FullName)
			if r.Permissions.Push || r.Permissions.Admin {
				out.writable = append(out.writable, r.FullName)
			}
			if r.Private {
				out.private = append(out.private, r.FullName)
			}
		}
		if len(batch.Repositories) < 100 {
			return out, nil
		}
	}
}

// leftOutOrgs names the organizations GitHub left out (it gives only their
// IDs) and links each to its single sign-on page on GitHub. Answers are
// remembered for a while (orgNameTTL; orgUnknownTTL for organizations GitHub
// won't name), so a rebuild asks GitHub only about new or stale IDs.
// Organizations it can't name share one entry, so the page says it once.
func (s *Sessions) leftOutOrgs(ctx context.Context, sess *session, tok string, ids []int64) []LeftOut {
	var out []LeftOut
	unnamed := false
	for _, id := range ids {
		now := s.cfg.Now()
		s.mu.Lock()
		cached, known := sess.orgNames[id]
		s.mu.Unlock()
		login := cached.login
		if !known || !now.Before(cached.until) {
			login = s.nameOrg(ctx, sess, tok, id, now, cached)
		}
		if login == "" {
			unnamed = true
			continue
		}
		out = append(out, LeftOut{Org: login, URL: s.trustedSSOURL(s.cfg.GitHubURL + "/orgs/" + login + "/sso")})
	}
	if unnamed {
		out = append(out, LeftOut{})
	}
	return out
}

// nameOrg asks GitHub for the login of organization id and remembers the
// answer. "" is remembered for orgUnknownTTL when GitHub deliberately won't
// name it (a 404, a 403 that isn't a rate limit, or a usable answer without
// a valid login). Anything else (no answer, a 5xx, a 429, a rate limit, a
// 401, a body that doesn't decode) isn't an answer, and neither is any 403
// for an organization already named: GitHub's secondary rate limit can come
// as a bare 403. Then a name already known (prev) is kept, and an
// organization with none stays unnamed; either way it's asked about again
// after orgRetryTTL plus up to orgRetryJitter, so a GitHub outage doesn't
// cost a lookup per organization on every rebuild, and the retries from one
// outage are spread out. A known name refused with orgMaxForbid 403s in a
// row (any 403, rate limits included) is asked about again only after
// orgUnknownTTL. Every wait but orgNameTTL gets up to orgRetryJitter added,
// so entries from one outage that reach orgUnknownTTL together don't all
// come due together either.
func (s *Sessions) nameOrg(ctx context.Context, sess *session, tok string, id int64, now time.Time, prev orgName) string {
	var org struct {
		Login string `json:"login"`
	}
	status, hdr, err := s.get(ctx, tok, fmt.Sprintf("/organizations/%d", id), &org)
	if err != nil {
		s.cfg.Log.Warn("repository list: naming an organization that needs single sign-on", "org_id", id, "err", err)
	}
	s.mu.Lock()
	// after is now plus wait plus up to orgRetryJitter.
	after := func(wait time.Duration) time.Time {
		randN := s.randN
		if randN == nil {
			randN = mathrand.Int64N
		}
		return now.Add(wait + time.Duration(randN(int64(orgRetryJitter))))
	}
	var entry orgName
	switch {
	case err == nil && validLogin(org.Login):
		entry = orgName{login: org.Login, until: now.Add(orgNameTTL)}
	case err == nil, status == http.StatusNotFound:
		entry = orgName{until: after(orgUnknownTTL)}
	case prev.login != "" && status == http.StatusForbidden:
		entry = orgName{login: prev.login, forbidden: prev.forbidden + 1}
		if entry.forbidden >= orgMaxForbid {
			entry.until = after(orgUnknownTTL)
		} else {
			entry.until = after(orgRetryTTL)
		}
	case prev.login != "":
		entry = orgName{login: prev.login, until: after(orgRetryTTL)}
	case status == http.StatusForbidden && hdr.Get("X-RateLimit-Remaining") != "0" && hdr.Get("Retry-After") == "":
		entry = orgName{until: after(orgUnknownTTL)}
	default:
		entry = orgName{until: after(orgRetryTTL)}
	}
	if sess.orgNames == nil {
		sess.orgNames = map[int64]orgName{}
	}
	if _, ok := sess.orgNames[id]; !ok && len(sess.orgNames) >= maxOrgNames {
		pruneOrgNames(sess, now)
	}
	sess.orgNames[id] = entry
	s.mu.Unlock()
	return entry.login
}

// pruneOrgNames drops expired organization names and, if that leaves the map
// still full, the one asked about again soonest, so a full map isn't thrown
// away in one go. Call with s.mu held.
func pruneOrgNames(sess *session, now time.Time) {
	for id, n := range sess.orgNames {
		if !now.Before(n.until) {
			delete(sess.orgNames, id)
		}
	}
	for len(sess.orgNames) >= maxOrgNames {
		first, found := int64(0), false
		for id, n := range sess.orgNames {
			if !found || n.until.Before(sess.orgNames[first].until) {
				first, found = id, true
			}
		}
		delete(sess.orgNames, first)
	}
}

// LeftOut lists the organizations whose repositories the person's last
// repository list (Repos) left out because GitHub wants them to authorize
// the organization's single sign-on first.
func (s *Sessions) LeftOut(r *http.Request) []LeftOut {
	sess := s.session(r)
	if sess == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]LeftOut(nil), sess.leftOut...)
}

// NeedsSSO reports whether GitHub's last answer about repo ("owner/name")
// for the person on r was a refusal until they authorize the organization's
// single sign-on, and the link to authorize on ("" when GitHub sent none
// that is an https address on the configured GitHub host).
func (s *Sessions) NeedsSSO(r *http.Request, repo string) (bool, string) {
	sess := s.session(r)
	if sess == nil {
		return false, ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, now := strings.ToLower(repo), s.cfg.Now()
	n, ok := sess.ssoAnswer(key)
	if !ok || now.Sub(n.at) >= accessTTL {
		return false, ""
	}
	// A newer answer that the person can see it wins over the refusal.
	if a, ok := sess.accessAnswer(key); ok && a.ok && now.Sub(a.at) < accessTTL {
		return false, ""
	}
	return true, n.url
}

// CanSee reports whether the person signed in on r can open repo
// ("owner/name") on GitHub with Mergepace installed. Answers are reused for
// five minutes.
func (s *Sessions) CanSee(ctx context.Context, r *http.Request, repo string) (bool, error) {
	sess := s.session(r)
	if sess == nil {
		return false, nil
	}
	key := strings.ToLower(repo)
	now := s.cfg.Now()
	s.mu.Lock()
	if a, ok := sess.accessAnswer(key); ok && now.Sub(a.at) < accessTTL {
		s.mu.Unlock()
		return a.ok, nil
	}
	tok := sess.token
	s.mu.Unlock()

	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, nil
	}
	status, hdr, err := s.get(ctx, tok, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
	// Only a 403 is a single sign-on refusal; the header on any other
	// answer (401, 5xx) says nothing about this repository.
	var sso ssoHeader
	if status == http.StatusForbidden {
		sso = parseSSO(hdr)
	}
	var allowed bool
	switch {
	case status == http.StatusOK:
		allowed = true
	case status == http.StatusForbidden && (hdr.Get("X-RateLimit-Remaining") == "0" || hdr.Get("Retry-After") != ""):
		return false, err // rate limited: not an answer, don't remember it
	case status == http.StatusForbidden && sso.required:
		// The organization wants its single sign-on first: refused, but
		// not remembered as "can't see", so a reload after authorizing on
		// GitHub works at once. Only the link is kept, to explain.
		s.mu.Lock()
		sess.ssoCache().Put(key, ssoSeen{url: s.trustedSSOURL(sso.url), at: now})
		s.mu.Unlock()
		return false, nil
	case status == http.StatusNotFound || status == http.StatusForbidden || status == http.StatusUnauthorized:
		allowed = false
	default:
		return false, err
	}
	s.mu.Lock()
	sess.accessCache().Put(key, seen{ok: allowed, at: now})
	if sess.sso != nil {
		sess.sso.Delete(key)
	}
	s.mu.Unlock()
	return allowed, nil
}

// ssoHeader is GitHub's X-GitHub-SSO header: "required; url=…" when a
// request was refused until the person authorizes an organization's single
// sign-on, "partial-results; organizations=1,2" when a list left out those
// organizations' items.
type ssoHeader struct {
	required bool
	url      string  // with required: GitHub's authorize link, not yet checked
	orgs     []int64 // with partial-results: the organizations left out
}

func parseSSO(h http.Header) ssoHeader {
	var out ssoHeader
	if h == nil {
		return out
	}
	kind, rest, _ := strings.Cut(h.Get("X-GitHub-SSO"), ";")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "required":
		out.required = true
		// The link is the rest of the value: its query may hold anything.
		if v, ok := strings.CutPrefix(rest, "url="); ok {
			out.url = strings.TrimSpace(v)
		}
	case "partial-results":
		for _, param := range strings.Split(rest, ";") {
			v, ok := strings.CutPrefix(strings.TrimSpace(param), "organizations=")
			if !ok {
				continue
			}
			for _, f := range strings.Split(v, ",") {
				var id int64
				if _, err := fmt.Sscan(strings.TrimSpace(f), &id); err == nil && id > 0 && !containsID(out.orgs, id) {
					out.orgs = append(out.orgs, id)
				}
			}
		}
	}
	return out
}

// trustedSSOURL returns raw if it is an https address on the configured
// GitHub host, else "": a link from a header is shown only if it can't send
// the person anywhere else.
func (s *Sessions) trustedSSOURL(raw string) string {
	if raw == "" || len(raw) > 2048 {
		return ""
	}
	gh, err := url.Parse(s.cfg.GitHubURL)
	if err != nil || gh.Host == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || !strings.EqualFold(u.Host, gh.Host) {
		return ""
	}
	return u.String()
}
