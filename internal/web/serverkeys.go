package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// noWriteKeyMsg is what a person without write access to repo is told when
// they try to make an access key.
func noWriteKeyMsg(repo string) string {
	return "Access keys need write access to " + repo + ". Ask an admin."
}

// keyShownHX is a made key's waiting ID (endKey) when an htmx press made
// it: shown in that answer, so nothing waits under a real ID.
const keyShownHX = "shown-in-answer"

// keysHX answers an htmx press on "Access keys" (Make the key, Cancel this
// key, Cancel every key here) with the "keys" block as d leaves it, read
// again: 200 whatever happened, with d's Error or Notice at its top. Only
// a repository the person can see (d.Tab) gets its keys; any other gets the
// problem alone. It reports false, and writes nothing, for any other
// request.
func (s *Server) keysHX(w http.ResponseWriter, r *http.Request, d pageData) bool {
	if !isHX(r) {
		return false
	}
	d.HXProblem, d.HXNotice, d.Error, d.Notice = d.Error, d.Notice, "", ""
	if d.Tab != tabAgents {
		return s.renderHX(w, r, "agents", "keys", pageData{HXProblem: d.HXProblem, HXNotice: d.HXNotice})
	}
	return s.renderHX(w, r, "agents", "keys", s.keysData(r, d))
}

// keysData is d with the access keys of its repository.
func (s *Server) keysData(r *http.Request, d pageData) pageData {
	d.APIOn, d.TokensOn = s.apiOn(), s.Tokens != nil && s.Router != nil
	d.CanWrite, _, _ = s.pageAccess(r.Context(), r, d.Repo, false)
	d.CanAdmin = s.canEdit(r.Context(), r, d.Repo)
	d.Admin = s.serverAdmin(r)
	d.Repos = s.myRepos(r)
	return s.withTokens(r, d)
}

// drawKeys answers a press on a key without script: the Agents page with the
// keys open and d's notice or problem on it, or the page about connecting
// for a repository the person can't see.
func (s *Server) drawKeys(w http.ResponseWriter, r *http.Request, d pageData) {
	if d.Tab == tabAgents && d.Repo != "" {
		drawAgents(s, w, r, d, agentspage.Keys)
		return
	}
	s.render(w, "agents", "layout.html", s.withTokens(r, s.connectPage(r, d)))
}

// keyAgainMsg is the error for a second key asked for right after one was
// made (keyAgainWait).
const keyAgainMsg = "A key was just made: use the one shown. To make another, try again in a few seconds."

const (
	// keyAgainWait is how long after a person makes an access key for a
	// repository a second one of the same kind and name is refused; maxKeyAgain
	// bounds how many are remembered at once.
	keyAgainWait = 5 * time.Second
	maxKeyAgain  = 1000
)

// keyAttempt is an access key being made, or just made (startKey).
type keyAttempt struct {
	made time.Time
	once string        // the form's "once" value ("" for none)
	wait string        // the made key's waiting ID (keepNewKey), "" for none
	done chan struct{} // closed once making it ended
	ok   bool          // it was made
}

// keyAgainKey is who makes which access key: the repository, the person
// (by account ID when signed in), whether it's repository-owned and its
// name. A double-click posts the same name; a second key on purpose has
// another one (the box starts with the next free name).
func keyAgainKey(repo, login string, id int64, owned bool, name string) string {
	who := "login:" + login
	if id != 0 {
		who = "id:" + strconv.FormatInt(id, 10)
	}
	return strings.ToLower(repo) + "\x00" + who + "\x00" + strconv.FormatBool(owned) + "\x00" + name
}

// startKey reserves making an access key for k. mine says this request may
// make it, and must call endKey after. Otherwise a is the key made for k
// moments ago (within keyAgainWait), waited for while it was being made, so
// two posts at once make one key. msg says why neither can be told now.
func (s *Server) startKey(ctx context.Context, k, once string) (a *keyAttempt, mine bool, msg string) {
	for {
		s.keyAgainMu.Lock()
		now := s.Now()
		if s.keyAgain == nil {
			s.keyAgain = map[string]*keyAttempt{}
		}
		if e := s.keyAgain[k]; e != nil {
			select {
			case <-e.done:
				if now.Sub(e.made) >= keyAgainWait {
					delete(s.keyAgain, k)
					e = nil
				}
			default: // still being made
			}
			if e != nil {
				s.keyAgainMu.Unlock()
				select {
				case <-e.done:
				case <-ctx.Done():
					return nil, false, "Couldn't make an access key. Try again."
				}
				if e.ok {
					return e, false, ""
				}
				continue // it failed (endKey dropped it): try again
			}
		}
		for old, e := range s.keyAgain {
			select {
			case <-e.done:
				if now.Sub(e.made) >= keyAgainWait {
					delete(s.keyAgain, old)
				}
			default:
			}
		}
		if len(s.keyAgain) >= maxKeyAgain {
			s.keyAgainMu.Unlock()
			return nil, false, "Mergepace is making many access keys right now. Try again in a few seconds."
		}
		a = &keyAttempt{made: now, once: once, done: make(chan struct{})}
		s.keyAgain[k] = a
		s.keyAgainMu.Unlock()
		return a, true, ""
	}
}

// endKey ends making a: made with waiting ID wait, or not made ("") and
// forgotten, so the next post makes one.
func (s *Server) endKey(a *keyAttempt, wait string) {
	s.keyAgainMu.Lock()
	a.wait, a.ok = wait, wait != ""
	if !a.ok {
		for k, e := range s.keyAgain {
			if e == a {
				delete(s.keyAgain, k)
				break
			}
		}
	}
	s.keyAgainMu.Unlock()
	close(a.done)
}

// keyNameMsg is the error for an access key name that can't be kept
// (agenttoken.CleanName).
const keyNameMsg = "Give the key a name of up to 60 characters on one line, for example laptop-1, or leave it empty."

// newKey is an access key just made, waiting to be shown once.
type newKey struct {
	Token   string
	Expires time.Time // when the key itself stops working
	Repo    string
	User    string // who made it ("" without sign-in)
	UserID  int64  // their account ID (0 without sign-in)
	Made    time.Time
}

// keyMaker is the account ID of whoever made the access key with nonce
// (lease.Store.KeyMaker): false for a key Mergepace no longer holds, 0 for
// one made before maker IDs were kept (#481). It reads memory only
// (Registry.Held): it runs inside the claims' database transaction, where a
// second read would take another connection. The key claiming was just
// checked, which read it into memory; the key holding a claim may have
// been made through another server copy and not be read here yet. That
// counts as unknown for now, which the claims treat as the stricter answer
// (only the holder itself takes it over), and the key is read from the
// database at once, apart from the transaction (loadKey), so a try a
// moment later sees who made it. Registry.KeepFresh also reads other
// copies' keys every few minutes.
func (s *Server) keyMaker(nonce string) (int64, bool) {
	t, ok := s.Issued.Held(nonce)
	if !ok {
		s.loadKey(nonce)
		return 0, false
	}
	return t.MakerID, true
}

// keyPrefetch reads the access keys with nonces that memory doesn't hold
// from the database (lease.Store.KeyPrefetch), before a take-over's
// transaction, so keyMaker knows a key made through another server copy on
// the first try. It stops when ctx ends; a key it couldn't read stays
// unknown, the stricter answer.
func (s *Server) keyPrefetch(ctx context.Context, nonces []string) {
	if s.Issued == nil {
		return
	}
	// One read for the keys memory doesn't hold (the claims ask for at
	// most 32), under the take-over's own time limit. ReadMany tells "not
	// found" from "couldn't read" (#1750): a key it couldn't read stays
	// unknown, the stricter answer, and keyMaker reads it again.
	if _, err := s.Issued.ReadMany(ctx, nonces); err != nil {
		s.Log.Debug("couldn't read some access keys before a take-over; they count as unknown", "err", err)
	}
}

// maxKeyLoads bounds the access keys keyMaker reads at once.
const maxKeyLoads = 16

// loadKey reads the access key with nonce from the database into memory,
// in the background: at most once at a time per key, and at most
// maxKeyLoads keys at once (more wait for the next try, or KeepFresh).
func (s *Server) loadKey(nonce string) {
	if s.Issued == nil || nonce == "" {
		return
	}
	s.keyLoadMu.Lock()
	if s.keyLoads[nonce] || len(s.keyLoads) >= maxKeyLoads {
		s.keyLoadMu.Unlock()
		return
	}
	if s.keyLoads == nil {
		s.keyLoads = map[string]bool{}
	}
	s.keyLoads[nonce] = true
	s.keyLoadMu.Unlock()
	s.goBackground("key maker read", func() {
		defer func() {
			s.keyLoadMu.Lock()
			delete(s.keyLoads, nonce)
			s.keyLoadMu.Unlock()
		}()
		s.Issued.Get(nonce) // reads it from the database into memory
	})
}

// madeBy reports whether the person with login and account ID id made k:
// by ID when k has one (a viewer without an ID doesn't match), else by
// login (both "" without sign-in). A new key is kept in memory for
// newKeyWait only.
func (k newKey) madeBy(login string, id int64) bool {
	if k.UserID != 0 {
		return k.UserID == id
	}
	return k.User == login
}

const (
	newKeyCookie = "mp_new_key"
	// newKeyWait is how long a just-made key waits to be shown; maxNewKeys
	// bounds how many wait at once (the oldest goes first).
	newKeyWait = 10 * time.Minute
	maxNewKeys = 1000
)

// keepNewKey keeps k on the server under a random ID and gives the browser
// only that ID, in a cookie limited to the repository's Agents tab. The key
// itself never goes into an address or a cookie. It returns that ID.
func (s *Server) keepNewKey(w http.ResponseWriter, r *http.Request, k newKey) string {
	k.Made = s.Now()
	id := newID() + newID()
	if db := s.signIns(); db != nil {
		// Shown by whichever copy the browser comes back to.
		// Sealed with its organization's key, as every organization
		// secret is: when that key can't be read or made, it isn't kept
		// in the database (never sealed with the server key in its place).
		h := signInHash(id)
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		sealed, err := s.Launch.Sealer.SealOrg(ctx, orglimits.OrgOf(k.Repo), newKeySealID(h), k.Token)
		if err == nil {
			err = db.KeepNewKey(ctx, store.NewKey{ID: h, Token: sealed, KeyExpires: k.Expires,
				Repo: k.Repo, Login: k.User, UserID: k.UserID, Made: k.Made}, maxNewKeys)
		}
		cancel()
		if err == nil {
			s.setNewKeyCookie(w, r, k.Repo, id)
			return id
		}
		s.Log.Warn("keeping a new access key in the database; it shows on this server copy only", "err", err)
	}
	s.newKeyMu.Lock()
	if s.newKeys == nil {
		s.newKeys = map[string]newKey{}
	}
	for old, o := range s.newKeys {
		if k.Made.Sub(o.Made) > newKeyWait {
			delete(s.newKeys, old)
		}
	}
	for len(s.newKeys) >= maxNewKeys {
		oldest := ""
		for old, o := range s.newKeys {
			if oldest == "" || o.Made.Before(s.newKeys[oldest].Made) {
				oldest = old
			}
		}
		delete(s.newKeys, oldest)
	}
	s.newKeys[id] = k
	s.newKeyMu.Unlock()
	s.setNewKeyCookie(w, r, k.Repo, id)
	return id
}

func (s *Server) setNewKeyCookie(w http.ResponseWriter, r *http.Request, repo, id string) {
	http.SetCookie(w, &http.Cookie{Name: newKeyCookie, Value: id, Path: agentsPath(repo), MaxAge: int(newKeyWait / time.Second),
		HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
}

// newKeySealID is what a waiting key's sealed copy is bound to.
func newKeySealID(hash string) string { return "new-key:" + hash }

// savedNewKey reads the key waiting under the browser's cookie value id
// from the database: found says the database has it, so memory needn't be
// asked. err says the database didn't answer: the key may be waiting
// there, so it mustn't be taken for gone.
//
// take removes it, once: it says whether this request removed it (and so
// may show it), and its error that the database didn't answer, so the key
// may still be there and must not be taken for gone.
func (s *Server) savedNewKey(r *http.Request, id string) (k newKey, found bool, take func() (bool, error), err error) {
	db := s.signIns()
	if db == nil {
		return newKey{}, false, nil, nil
	}
	h := signInHash(id)
	ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
	defer cancel()
	saved, ok, err := db.GetNewKey(ctx, h)
	if err != nil {
		s.Log.Warn("access key shown once: couldn't read it from the database", "err", err)
		return newKey{}, false, nil, err
	}
	if !ok {
		return newKey{}, false, nil, nil
	}
	// A key no key opens (sealed for another record, changed, or its
	// organization's key deleted) is never shown: take removes it and the
	// page says it can't be shown any more. When its organization's key
	// can't be read now, it may open later: it stays, as when the
	// database doesn't answer.
	tok, err := s.Launch.Sealer.OpenContext(ctx, newKeySealID(h), saved.Token)
	if errors.Is(err, secret.ErrCantOpen) {
		tok = ""
	} else if err != nil {
		s.Log.Warn("access key shown once: couldn't read its organization's key", "err", err)
		return newKey{}, false, nil, err
	}
	k = newKey{Token: tok, Expires: saved.KeyExpires, Repo: saved.Repo, User: saved.Login, UserID: saved.UserID, Made: saved.Made}
	return k, true, func() (bool, error) {
		ctx, cancel := context.WithTimeout(r.Context(), signInTimeout)
		defer cancel()
		gone, err := db.DeleteNewKey(ctx, h)
		if err != nil {
			s.Log.Warn("access key shown once: couldn't remove it from the database", "err", err)
			return false, err
		}
		return gone && tok != "", nil
	}, nil
}

// cookieSecure reports whether cookies set on r are marked Secure.
func (s *Server) cookieSecure(r *http.Request) bool {
	return (s.Auth != nil && s.Auth.Secure()) || s.pwSecure(r) || r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// takeNewKey hands the Agents tab of repo the key just made in this
// browser, for this person, and forgets it: the first page after making it
// shows it, a reload doesn't. Call it only once the page has loaded the
// repository, so a failed read leaves the key waiting for the next try. A
// HEAD request never takes it. gone reports that the browser holds a
// cookie for a key that can't be shown any more (Mergepace restarted,
// another copy answered, the wait passed, or the oldest was dropped). When
// the database that keeps it doesn't answer, nothing is shown and the
// cookie stays, so the next visit shows the key once it answers, and err
// says so.
func (s *Server) takeNewKey(w http.ResponseWriter, r *http.Request, repo string) (k newKey, ok, gone bool, err error) {
	if r.Method != http.MethodGet {
		return newKey{}, false, false, nil
	}
	c, cerr := r.Cookie(newKeyCookie)
	if cerr != nil || c.Value == "" {
		return newKey{}, false, false, nil
	}
	k, found, take, err := s.savedNewKey(r, c.Value)
	if err != nil {
		return newKey{}, false, false, err
	}
	if found {
		if !strings.EqualFold(k.Repo, repo) || !k.madeBy(s.userID(r)) {
			return newKey{}, false, false, nil // not this page's or this person's key
		}
		// Only the one request that removes it shows it. When the
		// database doesn't answer, the key may still be there: the
		// cookie stays, as when it can't be read.
		taken, err := take()
		if err != nil {
			return newKey{}, false, false, err
		}
		ok = taken && s.Now().Sub(k.Made) <= newKeyWait
		http.SetCookie(w, &http.Cookie{Name: newKeyCookie, Value: "", Path: agentsPath(repo), MaxAge: -1,
			HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
		if !ok {
			return newKey{}, false, true, nil
		}
		return k, true, false, nil
	}
	s.newKeyMu.Lock()
	k, found = s.newKeys[c.Value]
	switch {
	case !found:
		gone = true
	case !strings.EqualFold(k.Repo, repo) || !k.madeBy(s.userID(r)):
		// Not this page's or this person's key: leave it alone.
		s.newKeyMu.Unlock()
		return newKey{}, false, false, nil
	default:
		delete(s.newKeys, c.Value)
		if s.Now().Sub(k.Made) > newKeyWait {
			gone = true
		} else {
			ok = true
		}
	}
	s.newKeyMu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: newKeyCookie, Value: "", Path: agentsPath(repo), MaxAge: -1,
		HttpOnly: true, Secure: s.cookieSecure(r), SameSite: http.SameSiteStrictMode})
	if !ok {
		return newKey{}, false, gone, nil
	}
	return k, true, false, nil
}

// sourceElsewhere is the reader of a repository that isn't on the main host, nil
// for one that is.
func sourceElsewhere(rt *route.Router, repo string) route.Source {
	if rt == nil || rt.SourceOf == nil {
		return nil
	}
	return rt.SourceOf(repo)
}

// pullReads is what reads repo's pull requests for a merge decision or an
// approval: its own code host, never the main one in its place.
func pullReads(s *Server, repo string) github.PullReads {
	if src := sourceElsewhere(s.Router, repo); src != nil {
		return github.NewHostPulls(src)
	}
	return s.GitHub
}

// hostActs is what Mergepace does on a repository's own host
// (hostsource.Repo).
type hostActs interface {
	Merge(ctx context.Context, number int, sha string) error
	ReportCheck(ctx context.Context, sha string, c codehost.Check) error
	OpenedBy(ctx context.Context, number int, user int64) (bool, error)
}

// actsElsewhere is what acts on repo when it isn't on the main host; elsewhere
// is false for one that is. An error is a host nothing can be done on.
func actsElsewhere(s *Server, repo string) (acts hostActs, elsewhere bool, err error) {
	src := sourceElsewhere(s.Router, repo)
	if src == nil {
		return nil, false, nil
	}
	acts, ok := src.(hostActs)
	if !ok {
		return nil, true, codehost.ErrUnsupported
	}
	return acts, true, nil
}

// repoIdent is a reader that knows its repository's code host and stable ID
// without asking the host (hostsource.Repo).
type repoIdent interface {
	Ident(ctx context.Context) (host, id string, err error)
}

// identElsewhere is the code host and ID of a repository that isn't on the
// main host (Router.SourceOf); elsewhere is false for one that is. Both are ""
// when they can't be read: the main host is never asked in its place, as it
// can have another repository by that name.
func identElsewhere(ctx context.Context, rt *route.Router, repo string) (host, id string, elsewhere bool) {
	src := sourceElsewhere(rt, repo)
	if src == nil {
		return "", "", false
	}
	if r, ok := src.(repoIdent); ok {
		if h, i, err := r.Ident(ctx); err == nil && h != "" && i != "" {
			return h, i, true
		}
	}
	return "", "", true
}

// CurrentRepoID is repo's current code host and ID, read from the code host
// (kept for a few minutes); both "" when they can't be read (deleted, the
// app not installed, or the code host unreachable). Without RepoIDs, both
// are "".
func (s *Server) CurrentRepoID(ctx context.Context, repo string) (host, id string) {
	if h, i, elsewhere := identElsewhere(ctx, s.Router, repo); elsewhere {
		return h, i
	}
	if s.RepoIDs == nil || s.GitHub == nil {
		return "", ""
	}
	host = s.GitHub.Host()
	if host == "" {
		return "", ""
	}
	id, err := s.RepoIDs.Current(ctx, repo)
	if err != nil {
		return "", ""
	}
	return host, id
}

// errRepoIDNow is the refusal to make a token or launcher while the
// repository's ID can't be read: one made without it would be used for
// no repository (fail closed).
const errRepoIDNow = "Mergepace can't read this repository's ID from GitHub right now, and needs it to make this. Check that GitHub is reachable and the Mergepace app is installed on the repository, then try again in a minute."

// repoRef names repo with its current ID for a new token or launcher. ok is
// false when RepoIDs is set and the ID can't be read: make nothing then.
// Without RepoIDs (tests) the name alone.
func (s *Server) repoRef(ctx context.Context, repo string) (agenttoken.Repo, bool) {
	if s.RepoIDs == nil {
		return agenttoken.Repo{Name: repo}, true
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	host, id := s.CurrentRepoID(ctx, repo)
	if host == "" || id == "" {
		return agenttoken.Repo{}, false
	}
	return agenttoken.Repo{Name: repo, Host: host, ID: id}, true
}

// tokenMaker is who makes an access key for repo: the signed-in person,
// who must have write access to repo, asked fresh (not from the cache), as
// taking work through the connector needs. Without sign-in, nobody ("", 0).
// msg says why not.
func (s *Server) tokenMaker(r *http.Request, repo string) (login string, id int64, msg string) {
	if s.Auth == nil {
		return "", 0, ""
	}
	u := s.Auth.Current(r)
	if u == nil {
		return "", 0, "Sign in to make an access key."
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	ok, err := s.hasWrite(ctx, repo, u.Login, u.ID)
	if err != nil {
		s.Log.Warn("making an access key: access check", "repo", repo, "err", err)
		return "", 0, "Couldn't check your access to " + repo + " with GitHub. Try again in a minute."
	}
	if !ok {
		return "", 0, noWriteKeyMsg(repo)
	}
	return u.Login, u.ID, ""
}

// agentRow is one agent on the Agents page.
type agentRow struct {
	Name, Status, Class, Detail string
	// Slot is "builder · standard", the role and task size (what is known).
	Slot   string
	Paused bool
	// Now is agentStatus's: what it works on, for its card.
	Now string
	// Runs is agentStatus's: how many runs it is working on (0 when none).
	Runs int
	// Also and StillRuns are agentStatus's: each its own line under
	// Detail.
	Also      []string
	StillRuns string
	// IsLauncher is agentStatus's: a launcher's row, with no Pause or
	// Resume.
	IsLauncher bool
	// CanTest: a launcher's row, with a Test button (disabled unless admin).
	CanTest bool
	// SetUpAgain is agentStatus's: a stopped launcher's row offers Set up
	// again (to admins) instead of Test; "" for none.
	SetUpAgain string
	// StopStart is agentStatus's RunStart: the run "Stop this run" stops
	// (#1020), "" for no button.
	StopStart string
	// MoreStarts is agentStatus's: its other runs, each with its own stop.
	MoreStarts []string
	// Label is what the row shows as its name when that isn't Name: a
	// launcher's role and task size ("Builder launcher · standard"), with
	// its ID (Name) under details. "" shows Name.
	Label string
	// LastSeen is agentStatus's (zero when unknown).
	LastSeen time.Time
	// Older: no activity for over agentsOlderAfter and not working, so the
	// page folds it under "Older (N)".
	Older bool
	// Past: a finished connector session (agentPast); the page lists it
	// under "Past sessions", apart from the agents and connections.
	Past bool
	// Connector and RanAs are agentStatus's: it came in through the
	// connector (its own group), and the other names its launcher's runs
	// used, folded into this row.
	Connector bool
	RanAs     []string
	// Same flags a launcher that matches an earlier one (agentStatus.Same).
	Same string
	// SkillsTold is agentStatus.SkillsTold: the launcher only tells skills.
	SkillsTold bool
	// Where is where it runs ("Launcher: Webhook", "Machine: laptop"), set
	// by groupAgents; "" shows nothing.
	Where string
}

// RoleWord is the row's role ("builder", "reviewer"): the first part of
// Slot, which is "role · size" (#3050, Remove's "stops starting <role>
// agents"). "" when the row has no slot.
func (r agentRow) RoleWord() string {
	role, _, _ := strings.Cut(r.Slot, " · ")
	return role
}

// RanAsText is the row's "Also ran as: …" line, "" when nothing is folded
// into it.
func (r agentRow) RanAsText() string {
	if len(r.RanAs) == 0 {
		return ""
	}
	return "Also ran as: " + namesText(r.RanAs)
}

// tokenRow is one working access key on the Agents page.
type tokenRow struct {
	Nonce     string
	Repo      string
	By        string
	Made      time.Time
	Expires   time.Time
	CanCancel bool
	// Name is what the key is for; Shown its short ID (never any of the
	// key itself, "" for keys made before it was kept); LastUsed when an
	// agent last used it (zero: not since it was kept).
	Name     string
	Shown    string
	LastUsed time.Time
	// Owned: a repository-owned key (listed apart, docs/design/access).
	Owned bool
	// Stopped: its maker no longer has write access, so it is refused
	// (#388); "" while it works or when that can't be told now.
	Stopped string
}

// withTokens adds the working access keys of repositories the person on r
// can see: with sign-in, the repositories in their own list (d.Repos), so
// the page doesn't check every repository that has a token.
func (s *Server) withTokens(r *http.Request, d pageData) pageData {
	d = s.withTokenList(r, d)
	d.KeyDefault = nextKeyName(d.TokenList, d.Repo)
	d.KeyOnce = newID() + newID()
	return d
}

// nextKeyName is the name a new key for repo starts with: "laptop-1", or
// the next number no working key of repo has.
func nextKeyName(keys []tokenRow, repo string) string {
	used := map[string]bool{}
	for _, k := range keys {
		if strings.EqualFold(k.Repo, repo) {
			used[strings.ToLower(k.Name)] = true
		}
	}
	for n := 1; ; n++ {
		if name := "laptop-" + strconv.Itoa(n); !used[name] {
			return name
		}
	}
}

func (s *Server) withTokenList(r *http.Request, d pageData) pageData {
	if !d.TokensOn {
		return d
	}
	live := s.Issued.Live(s.Now())
	if len(live) == 0 {
		return d
	}
	seen := map[string]bool{}
	if s.Auth == nil {
		for _, t := range live {
			seen[strings.ToLower(t.Repo)] = true
		}
	} else {
		for _, repo := range d.Repos {
			seen[strings.ToLower(repo)] = true
		}
	}
	admin := map[string]bool{}
	for _, t := range live {
		key := strings.ToLower(t.Repo)
		// Start keys last one run; worker keys are listed by the login
		// pages (#466). Neither is an access key row.
		if !seen[key] || t.Kind != "" || (d.Tab == tabAgents && d.Repo != "" && !strings.EqualFold(t.Repo, d.Repo)) {
			continue
		}
		row := tokenRow{Nonce: t.Nonce, Repo: t.Repo, By: t.By, Made: t.Issued, Expires: t.Expires, Owned: t.Owned,
			Name: t.Name, Shown: t.Shown, LastUsed: t.LastUsed}
		if s.madeBy(r, t) {
			row.CanCancel = true
		} else {
			ok, asked := admin[key]
			if !asked {
				ok = s.canEdit(r.Context(), r, t.Repo)
				admin[key] = ok
			}
			row.CanCancel = ok
		}
		row.Stopped = s.tokenStopped(r.Context(), t)
		d.TokenList = append(d.TokenList, row)
	}
	// Repository-owned keys are listed apart, first.
	sort.SliceStable(d.TokenList, func(i, j int) bool { return d.TokenList[i].Owned && !d.TokenList[j].Owned })
	return d
}

// mayCancel says whether the person on r may cancel t: its maker, or an
// admin of its repository, asked fresh from GitHub. When they may not, it
// returns the status and what to tell them.
func (s *Server) mayCancel(r *http.Request, t agenttoken.Issued) (code int, msg string) {
	if s.madeBy(r, t) {
		return 0, ""
	}
	ok, problem := s.mayEdit(r.Context(), r, t.Repo)
	switch {
	case problem != "":
		return http.StatusServiceUnavailable, problem
	case !ok:
		return http.StatusForbidden, "Only the person who made this access key or the admins of " + t.Repo + " can cancel it. Ask one of them."
	}
	return 0, ""
}

// madeBy reports whether the signed-in person made t: by account ID, or by
// login for a token saved before its maker's ID was kept
// (agenttoken.Issued.MadeBy).
func (s *Server) madeBy(r *http.Request, t agenttoken.Issued) bool {
	login, id := s.userID(r)
	return t.MadeBy(id, login)
}

// cancelToken stops one access key from working, for good. Its maker and
// the repository's admins may (whoever runs the server, without sign-in).
func (s *Server) cancelToken(w http.ResponseWriter, r *http.Request) {
	if s.Tokens == nil || s.Router == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	nonce := r.FormValue("token")
	w.Header().Set("Cache-Control", "no-store")
	d := pageData{}
	code := http.StatusOK
	login, id := s.userID(r)
	t, ok := s.Issued.Get(nonce)
	if ok && s.canSee(r, t.Repo) {
		d.Repo, d.Tab = t.Repo, tabAgents
	}
	// A token of a repository the person can't see looks the same as a
	// missing one.
	if !ok || nonce == "" || !t.Live(s.Now()) || !s.canSee(r, t.Repo) {
		code, d.Error = http.StatusNotFound, "This access key is already cancelled or has expired, so there's nothing to cancel. Reload the page to see the working ones."
	} else if c, msg := s.mayCancel(r, t); msg != "" {
		code, d.Error = c, msg
	} else if got, err := s.Issued.CancelBy(nonce, login, id, s.Now()); errors.Is(err, agenttoken.ErrUnavailable) {
		// Before ErrNotRead, which it also matches.
		code, d.Error = http.StatusServiceUnavailable, "Mergepace can't reach its database right now. Try again in a minute."
	} else if errors.Is(err, agenttoken.ErrNotRead) {
		code, d.Error = http.StatusServiceUnavailable, "Mergepace is still reading its saved access keys. Try again in a minute."
	} else if err != nil {
		code, d.Error = http.StatusNotFound, "This access key is already cancelled or has expired, so there's nothing to cancel. Reload the page to see the working ones."
	} else {
		s.Log.Info("access key cancelled", "repo", t.Repo, "by", s.user(r))
		s.recordKeyCancelled(got, t, login)
		d.Repo, d.Tab = t.Repo, tabAgents
		d.Notice = "The access key for " + t.Repo + " made " + whenText(t.Issued) + " is cancelled. An agent still using it is refused from now on."
		d.Notice += s.giveBackClaims(t.Repo, 0, "cancelling an access key")
	}
	if d.Tab == "" {
		// A key gone already: an htmx press shows the keys of the page it
		// came from (the form's repo), when this person can see it. Only
		// what is shown changes; who may cancel was checked above.
		if repo := strings.TrimSpace(r.FormValue("repo")); isHX(r) && validRepo(repo) && s.canSee(r, repo) {
			d.Repo, d.Tab = repo, tabAgents
		}
	}
	if s.keysHX(w, r, d) {
		return
	}
	w.WriteHeader(code)
	s.drawKeys(w, r, d)
}

// recordKeyCancelled logs token_cancelled once for each repository the
// cancelled key covered, for the audit log: who pressed Cancel and the
// key's role in plain words. Nothing of the key (not its nonce) goes in.
func (s *Server) recordKeyCancelled(got, t agenttoken.Issued, login string) {
	repos := got.Repos
	if len(repos) == 0 {
		repos = []string{cmp.Or(got.Repo, t.Repo)}
	}
	what := "access key"
	if got.Role != "" {
		what = got.Role + " " + what
	}
	for _, repo := range repos {
		s.Events.Add(events.Event{Repo: repo, Kind: events.TokenCancelled, Agent: pagePauseBy(login), Detail: what})
	}
}

// cancelAllTokens is POST /r/{owner}/{name}/agents/keys/cancel-all:
// "Cancel every key here" on the Agents page, for a key that leaked. It
// stops every working access key of the repository at once, for good
// (other repositories' keys keep working), and logs one event with who
// and how many. Write access, asked fresh (without sign-in, whoever runs
// the server).
func (s *Server) cancelAllTokens(w http.ResponseWriter, r *http.Request) {
	if s.Tokens == nil || s.Router == nil {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "Press Cancel every key here on Agents.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	w.Header().Set("Cache-Control", "no-store")
	d := pageData{Repo: repo, Tab: tabAgents}
	code := http.StatusOK
	may, login, problem := s.pageAccess(r.Context(), r, repo, true)
	_, id := s.userID(r)
	switch {
	case problem != "":
		code, d.Error = http.StatusServiceUnavailable, problem
	case !may:
		code, d.Error = http.StatusForbidden, "Only people with write access to "+repo+" can cancel every key here. Ask someone who has it."
	default:
		n, err := s.Issued.CancelRepoBy(repo, login, id, s.Now())
		if n > 0 {
			// Logged even when the database couldn't take them all: these
			// were cancelled. Under the name the keys keep (the
			// repository's own), not the case typed in the address, as
			// cancelling one key does.
			name := cmp.Or(s.Issued.RepoName(repo), repo)
			s.Events.Add(events.Event{Repo: name, Kind: events.TokenCancelledAll, Agent: pagePauseBy(login), Detail: keysText(n)})
			s.Log.Info("every access key cancelled", "repo", name, "by", s.user(r), "count", n)
		}
		switch {
		case errors.Is(err, agenttoken.ErrUnavailable):
			// Before ErrNotRead, which it also matches.
			code, d.Error = http.StatusServiceUnavailable, "Mergepace can't reach its database right now, so some keys may still work. Try again in a minute."
		case errors.Is(err, agenttoken.ErrNotRead):
			code, d.Error = http.StatusServiceUnavailable, "Mergepace is still reading its saved access keys. Try again in a minute."
		case err != nil:
			s.Log.Error("cancelling every access key", "repo", repo, "err", err)
			code, d.Error = http.StatusInternalServerError, "Couldn't cancel the keys. Try again."
		case n == 0:
			d.Notice = repo + " has no working access keys, so there was nothing to cancel."
		default:
			d.Notice = keysText(n) + " for " + repo + " cancelled. Agents still using them are refused from now on; give each agent a new key."
			d.Notice += s.giveBackClaims(cmp.Or(s.Issued.RepoName(repo), repo), 0, "cancelling every access key")
		}
	}
	if s.keysHX(w, r, d) {
		return
	}
	w.WriteHeader(code)
	s.drawKeys(w, r, d)
}

// keysText is "1 access key" or "N access keys".
func keysText(n int) string {
	if n == 1 {
		return "1 access key"
	}
	return strconv.Itoa(n) + " access keys"
}

// StopStarts are the runs the row offers "Stop this run" for, each its own
// button: the run its Detail names, then its other runs (#61).
func (a agentRow) StopStarts() []string {
	if a.StopStart == "" {
		return nil
	}
	return append([]string{a.StopStart}, a.MoreStarts...)
}
