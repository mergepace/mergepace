// Package agenttoken makes and checks access keys that work on one
// repository only.
//
// A token is signed, not stored: it carries its repository, who made it and
// when it expires, plus an HMAC-SHA256 signature under the server's key.
// Checking one needs no database. All tokens are revoked at once by
// changing the key; a token also stops working when it expires, when it is
// cancelled on its own (Registry, the list of tokens made), and (checked by
// the server) when the GitHub App is removed from its repository.
package agenttoken

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Prefix starts every access key, so it is easy to spot (and for secret
// scanners to find) if one leaks.
const Prefix = "mpt_"

// MinKeyBytes is the shortest signing key accepted.
const MinKeyBytes = 32

// Lifetime is how long a new token works.
const Lifetime = 90 * 24 * time.Hour

// Worker and start keys (docs/design/launch, "Fewer steps to start
// agents"): a worker key serves one role on chosen repositories and is
// only used to wait for work and get start keys; the agent gets a start
// key for one start, which ends when its claim is given back or after
// StartLifetime.
const (
	KindWorker    = "worker"
	KindStart     = "start"
	RoleBuilder   = "builder"
	RoleReviewer  = "reviewer"
	RolePlanner   = "planner"  // answers questions and plans; takes no tasks, never approves
	RoleImprover  = "improver" // reads the team report and files issues; takes no tasks, never approves
	RoleQA        = "qa"       // uses the app like a person and files bug issues; takes no tasks, never approves
	RoleSecurity  = "security" // sends security findings to Mergepace only; takes no tasks, never approves
	RoleTriage    = "triage"   // sorts outside issues; takes no tasks, never approves, reports no checks
	StartLifetime = 3 * time.Hour
	// MaxWorkerRepos bounds a worker key's repositories (the token's size).
	MaxWorkerRepos = 50
)

// ErrWorkerKey is returned by MakeWorker and MakeStart for keys that
// can't be made as asked.
var ErrWorkerKey = errors.New("a computer's key needs one role (builder, reviewer, planner, improver, qa, security or triage) and 1 to 50 repositories")

// ValidRole reports whether role is a worker or start key's role:
// RoleBuilder, RoleReviewer, RolePlanner, RoleImprover, RoleQA,
// RoleSecurity or RoleTriage.
func ValidRole(role string) bool {
	switch role {
	case RoleBuilder, RoleReviewer, RolePlanner, RoleImprover, RoleQA, RoleSecurity, RoleTriage:
		return true
	}
	return false
}

// Claims is what a token says about itself.
type Claims struct {
	Repo    string `json:"r"`
	By      string `json:"u"` // GitHub login of whoever made it ("" without sign-in)
	Issued  int64  `json:"i"`
	Expires int64  `json:"e"`
	Nonce   string `json:"n"`
	// ID is the maker's account ID (0 without sign-in, and in tokens
	// made before it was added). Approving through a token with a maker
	// needs it: the maker's write access is checked against this account,
	// not the login, which can be renamed and taken by someone else.
	ID int64 `json:"id,omitempty"`
	// Owned: a repository-owned key, made by an admin. It doesn't stop at
	// once when its maker leaves: see OwnedGrace.
	Owned bool `json:"o,omitempty"`
	// Kind is "" for an access key, KindWorker or KindStart
	// (docs/design/launch, "Fewer steps to start agents").
	Kind string `json:"k,omitempty"`
	// Role is a worker or start key's one role: "builder", "reviewer",
	// "planner", "improver", "qa", "security" or "triage".
	Role string `json:"ro,omitempty"`
	// Repos are a worker key's repositories (Repo is empty for it).
	Repos []string `json:"rs,omitempty"`
	// Parent is a start key's worker key (its nonce); Start its start ID.
	Parent string `json:"p,omitempty"`
	Start  string `json:"s,omitempty"`
	// Host and RepoID name Repo by its code host's stable ID (e.g.
	// "github.com" and "4242"); RepoIDs are a worker key's, one for each of
	// Repos, all on Host. The token works only for the repository with that
	// ID, whatever its name now (UsableFor). Tokens made before IDs were
	// kept have none: the Registry's record, filled in from the code host,
	// stands in for them (Registry.CheckFor).
	Host    string   `json:"h,omitempty"`
	RepoID  string   `json:"ri,omitempty"`
	RepoIDs []string `json:"ris,omitempty"`
	// Tier is a start key's highest tier ("light", "standard", "strong";
	// empty: no limit): next_task hands it only tasks of that tier or
	// below (#82, #468).
	Tier string `json:"t,omitempty"`
	// Group is the setup group of a worker key and of its start keys (#654;
	// docs/design/launch, "Keys from one approval are one setup group"):
	// keys approved together share it, and the self-review rule treats a
	// group as one key. Empty: the key is a group of its own (every key
	// until one approval can make several, #640). See SelfKey.
	Group string `json:"g,omitempty"`
	// RunAs is the account ID a reviewer's approval key (FromLauncher,
	// #2375) is bound to: the account its launcher runs as (runs_as),
	// which called start_info for it. Only that account's connector
	// session may use it. 0 for every other key.
	RunAs int64 `json:"ra,omitempty"`
}

// SelfKey is the key the self-review rule counts c as (#520, #654): its
// setup group when it has one, otherwise a start key's worker key (its
// Parent) or the key's own nonce. Two keys with the same SelfKey are one
// key for self-review: a task claimed through one blocks approvals
// through the other.
func (c Claims) SelfKey() string {
	return selfKey(c.Group, c.Kind, c.Parent, c.Nonce)
}

func selfKey(group, kind, parent, nonce string) string {
	switch {
	case group != "":
		return group
	case kind == KindStart && parent != "":
		return parent
	}
	return nonce
}

// Errors from Check.
var (
	ErrMalformed = errors.New("not an access key")
	ErrSignature = errors.New("access key signature doesn't match")
	ErrExpired   = errors.New("access key has expired")
)

// Signer makes tokens with one key and checks them with it, and also with
// the old key while a rotation of MERGEPACE_TOKEN_KEY runs
// (NewSignerWithOld; docs/design/trust, "Rotating server secrets").
type Signer struct {
	key []byte
	// old is the key derived from MERGEPACE_TOKEN_KEY_OLD (nil: none).
	// It only checks: nothing is ever made with it.
	old []byte
}

// ErrOldKey is NewSignerWithOld's answer for an old key it can't use. It
// never contains the key.
var ErrOldKey = errors.New("MERGEPACE_TOKEN_KEY_OLD must be the previous MERGEPACE_TOKEN_KEY (64 hex characters or at least 32 characters of text); set it to that value, or remove it if no rotation is running")

// NewSigner takes the key as 64 hex characters (from `openssl rand -hex 32`)
// or as at least 32 characters of other text. Keys made of one repeated
// character are refused.
func NewSigner(key string) (*Signer, error) {
	root, err := ParseKey(key)
	if err != nil {
		return nil, err
	}
	return &Signer{key: DeriveKey(root, signerPurpose)}, nil
}

const signerPurpose = "mergepace agent tokens v1"

// NewSignerWithOld is NewSigner for a server rotating MERGEPACE_TOKEN_KEY:
// key is the current value and old the previous one
// (MERGEPACE_TOKEN_KEY_OLD). New tokens are always made with key; Check
// accepts a token made with either, with every other check unchanged. An
// empty old, or one equal to key, is the same as NewSigner(key).
func NewSignerWithOld(key, old string) (*Signer, error) {
	s, err := NewSigner(key)
	if err != nil || old == "" {
		return s, err
	}
	root, err := ParseKey(old)
	if err != nil {
		return nil, ErrOldKey
	}
	if o := DeriveKey(root, signerPurpose); !hmac.Equal(o, s.key) {
		s.old = o
	}
	return s, nil
}

// ParseKey checks MERGEPACE_TOKEN_KEY and returns the secret bytes every
// key is derived from: the decoded bytes for 64 or more hex characters, the
// text itself otherwise. Keys shorter than MinKeyBytes or made of one
// repeated character are refused.
func ParseKey(key string) ([]byte, error) {
	k := []byte(key)
	if b, err := hex.DecodeString(key); err == nil && len(b) >= MinKeyBytes {
		k = b
	}
	if len(k) < MinKeyBytes || strings.Count(string(k), string(k[:1])) == len(k) {
		return nil, errors.New("MERGEPACE_TOKEN_KEY must be 64 hex characters or at least 32 characters of text; make one with: openssl rand -hex 32")
	}
	return k, nil
}

// DeriveKey returns a key for one purpose only (e.g. "mergepace agent
// tokens v1"), so the same secret can't be reused to forge anything else.
// Every key Mergepace signs with comes from ParseKey's bytes through here.
func DeriveKey(root []byte, purpose string) []byte {
	mac := hmac.New(sha256.New, root)
	mac.Write([]byte(purpose))
	return mac.Sum(nil)
}

// Make returns a new token for repo, made by login, valid for Lifetime.
// It carries no account ID, so if login isn't "" it can't approve: use
// MakeBy.
func (s *Signer) Make(repo, login string, now time.Time) (string, Claims, error) {
	return s.MakeBy(repo, login, 0, now)
}

// MakeBy returns a new token for repo, made by login with GitHub account
// ID id (0 without sign-in), valid for Lifetime.
func (s *Signer) MakeBy(repo, login string, id int64, now time.Time) (string, Claims, error) {
	return s.make(repo, login, id, false, now)
}

func (s *Signer) make(repo, login string, id int64, owned bool, now time.Time) (string, Claims, error) {
	return s.MakeFor(Repo{Name: repo}, login, id, owned, now)
}

// Repo names a repository: its name (owner/name) and its code host's
// stable ID, read from the code host when the token is made.
type Repo struct {
	Name, Host, ID string
}

// ErrRepoID is returned when a repository's code host and ID don't go
// together or can't be stored.
var ErrRepoID = errors.New("a repository's code host and ID go together (both or neither), at most 100 characters each, without spaces or slashes")

// RepoIDGone is the repository ID recorded on a token whose name the code
// host didn't have when its ID was filled in (FillRepoID): it is usable for
// no repository and never filled in again (the same value as
// settings.RepoIDGone).
const RepoIDGone = "-"

func validRepoID(host, id string) bool {
	return (host == "") == (id == "") && len(host) <= 100 && len(id) <= 100 &&
		!strings.ContainsAny(host+id, " /\t\r\n")
}

// MakeFor returns a new access key for repository r, made by login with
// account ID id (0 without sign-in), valid for Lifetime; owned makes it a
// repository-owned key (Claims.Owned). It works only for the repository
// with r's ID.
func (s *Signer) MakeFor(r Repo, login string, id int64, owned bool, now time.Time) (string, Claims, error) {
	if !validRepoID(r.Host, r.ID) {
		return "", Claims{}, ErrRepoID
	}
	c, err := newClaims(r.Name, login, id, now, now.Add(Lifetime))
	if err != nil {
		return "", Claims{}, err
	}
	c.Owned, c.Host, c.RepoID = owned, r.Host, r.ID
	return s.seal(c)
}

func newClaims(repo, login string, id int64, now, expires time.Time) (Claims, error) {
	n := make([]byte, 12)
	if _, err := rand.Read(n); err != nil {
		return Claims{}, err
	}
	return Claims{Repo: repo, By: login, ID: id, Issued: now.Unix(), Expires: expires.Unix(),
		Nonce: base64.RawURLEncoding.EncodeToString(n)}, nil
}

func (s *Signer) seal(c Claims) (string, Claims, error) {
	body, err := json.Marshal(c)
	if err != nil {
		return "", Claims{}, err
	}
	payload := base64.RawURLEncoding.EncodeToString(body)
	return Prefix + payload + "." + s.sign(payload), c, nil
}

// MakeWorker returns a worker key for role on repos, made by login with
// account ID id, valid for Lifetime.
func (s *Signer) MakeWorker(repos []string, role, login string, id int64, now time.Time) (string, Claims, error) {
	refs := make([]Repo, len(repos))
	for i, r := range repos {
		refs[i] = Repo{Name: r}
	}
	return s.MakeWorkerFor(refs, role, login, id, now)
}

// MakeWorkerFor is MakeWorker for repositories named with their IDs, all
// on one code host (or all without an ID).
func (s *Signer) MakeWorkerFor(repos []Repo, role, login string, id int64, now time.Time) (string, Claims, error) {
	return s.MakeWorkerInGroup(repos, role, login, id, "", now)
}

// MakeWorkerInGroup is MakeWorkerFor for a key in setup group group (the
// keys made by one approval, Claims.Group; "": a group of its own).
func (s *Signer) MakeWorkerInGroup(repos []Repo, role, login string, id int64, group string, now time.Time) (string, Claims, error) {
	if !ValidRole(role) || len(repos) == 0 || len(repos) > MaxWorkerRepos {
		return "", Claims{}, ErrWorkerKey
	}
	host := repos[0].Host
	names, ids := make([]string, len(repos)), make([]string, len(repos))
	for i, r := range repos {
		if !validRepoID(r.Host, r.ID) || r.Host != host {
			return "", Claims{}, ErrRepoID
		}
		names[i], ids[i] = r.Name, r.ID
	}
	c, err := newClaims("", login, id, now, now.Add(Lifetime))
	if err != nil {
		return "", Claims{}, err
	}
	c.Kind, c.Role, c.Repos, c.Group = KindWorker, role, names, group
	if host != "" {
		c.Host, c.RepoIDs = host, ids
	}
	return s.seal(c)
}

// MakeStart returns a start key for one start (startID) of worker key w
// on repo, one of w's repositories: same maker and role, ending after
// StartLifetime or when w does, whichever is first.
func (s *Signer) MakeStart(w Claims, repo, startID string, now time.Time) (string, Claims, error) {
	return s.MakeStartTier(w, repo, startID, "", now)
}

// MakeStartTier is MakeStart for a run that serves tasks of tier or below.
func (s *Signer) MakeStartTier(w Claims, repo, startID, tier string, now time.Time) (string, Claims, error) {
	i := w.repoIndex(repo)
	if w.Kind != KindWorker || i < 0 || startID == "" || (tier != "" && tier != "light" && tier != "standard" && tier != "strong") {
		return "", Claims{}, ErrWorkerKey
	}
	end := now.Add(StartLifetime)
	if we := time.Unix(w.Expires, 0); we.Before(end) {
		end = we
	}
	c, err := newClaims(repo, w.By, w.ID, now, end)
	if err != nil {
		return "", Claims{}, err
	}
	c.Kind, c.Role, c.Parent, c.Start, c.Tier, c.Group = KindStart, w.Role, w.Nonce, startID, tier, w.Group
	if i < len(w.RepoIDs) {
		c.Host, c.RepoID = w.Host, w.RepoIDs[i]
	}
	return s.seal(c)
}

// CIParentPrefix starts the Parent of a start key a CI job got with its
// identity token (POST /api/v1/ci-login, docs/design/launch, "CI jobs sign
// in to Mergepace without a key"): "ci:" plus the ID of the launcher that
// started the run. Such a key has no worker key; the launcher stands in for
// one, so its starts count as one agent (e.g. for the self-review rule).
const CIParentPrefix = "ci:"

// ErrCIStart is returned by MakeCIStart for a key that can't be made as
// asked.
var ErrCIStart = errors.New("a CI start key needs the repository's code host and ID, the launcher, the start ID and one role (builder, reviewer, planner, improver, qa, security or triage)")

// MakeCIStart returns a start key for one start (startID) that launcher
// launcherID made on repository r, for the CI job that proved with its
// identity token that it is the run Mergepace started. The role and tier
// come from the start record, never from the job. It has no maker (nobody
// pasted a key) and ends after StartLifetime.
func (s *Signer) MakeCIStart(r Repo, launcherID, startID, role, tier string, now time.Time) (string, Claims, error) {
	if r.Name == "" || r.Host == "" || r.ID == "" || !validRepoID(r.Host, r.ID) ||
		launcherID == "" || len(launcherID) > 100 || strings.ContainsAny(launcherID, " \t\r\n") ||
		startID == "" || !ValidRole(role) ||
		(tier != "" && tier != "light" && tier != "standard" && tier != "strong") {
		return "", Claims{}, ErrCIStart
	}
	c, err := newClaims(r.Name, "", 0, now, now.Add(StartLifetime))
	if err != nil {
		return "", Claims{}, err
	}
	c.Kind, c.Role, c.Parent, c.Start, c.Tier = KindStart, role, CIParentPrefix+launcherID, startID, tier
	c.Host, c.RepoID = r.Host, r.ID
	return s.seal(c)
}

// FromCI reports whether c is a start key a CI job got with its identity
// token (MakeCIStart).
func (c Claims) FromCI() bool {
	return c.Kind == KindStart && strings.HasPrefix(c.Parent, CIParentPrefix)
}

// LauncherParentPrefix starts the Parent of a reviewer's approval key
// (MakeLauncherStart, #2375): "launcher:" plus the ID of the launcher that
// started the run. Such a key has no worker key; the launcher stands in for
// one, so all its reviewer starts count as one reviewer, as a CI launcher's
// do (docs/design/launch, "Keys and roles").
const LauncherParentPrefix = "launcher:"

// ErrLauncherStart is returned by MakeLauncherStart for a key that can't be
// made as asked.
var ErrLauncherStart = errors.New("an approval key needs the repository's code host and ID, the launcher, the start ID, the account its run runs as, an end after now and its maker's login and account ID together")

// MakeLauncherStart returns a reviewer's approval key for one reviewer
// start (startID) that launcher launcherID made on repository r, for the
// run that took that start through the connector (start_info, #2375). Its
// role is always reviewer. by and byID are the person who added the
// launcher (both empty without one): the key counts as theirs. runAs is
// the account ID the launcher runs as, the only account whose connector
// session may use the key (Claims.RunAs). It ends at end (the start's own
// end), at most StartLifetime from now.
func (s *Signer) MakeLauncherStart(r Repo, launcherID, startID string, runAs int64, by string, byID int64, end, now time.Time) (string, Claims, error) {
	if r.Name == "" || r.Host == "" || r.ID == "" || !validRepoID(r.Host, r.ID) || runAs <= 0 ||
		launcherID == "" || len(launcherID) > 100 || strings.ContainsAny(launcherID, " \t\r\n") ||
		startID == "" || len(startID) > 40 || !end.After(now) || (by == "") != (byID == 0) {
		return "", Claims{}, ErrLauncherStart
	}
	if most := now.Add(StartLifetime); end.After(most) {
		end = most
	}
	c, err := newClaims(r.Name, by, byID, now, end)
	if err != nil {
		return "", Claims{}, err
	}
	c.Kind, c.Role, c.Parent, c.Start = KindStart, RoleReviewer, LauncherParentPrefix+launcherID, startID
	c.Host, c.RepoID, c.RunAs = r.Host, r.ID, runAs
	return s.seal(c)
}

// FromLauncher reports whether c is a reviewer's approval key a launcher's
// start got through start_info (MakeLauncherStart).
func (c Claims) FromLauncher() bool {
	return c.Kind == KindStart && strings.HasPrefix(c.Parent, LauncherParentPrefix)
}

// noWorker reports whether c is a start key with no worker key behind it:
// a CI job's (FromCI) or a reviewer's approval key (FromLauncher).
func (c Claims) noWorker() bool { return c.FromCI() || c.FromLauncher() || c.Recovery() }

// Serves reports whether a worker key covers repo (any case).
func (c Claims) Serves(repo string) bool { return c.repoIndex(repo) >= 0 }

// repoIndex is repo's place in a worker key's Repos (any case), -1 if none.
func (c Claims) repoIndex(repo string) int {
	for i, r := range c.Repos {
		if strings.EqualFold(r, repo) {
			return i
		}
	}
	return -1
}

// Errors from UsableFor and Registry.CheckFor.
var (
	// ErrReplaced: the token was made for an earlier repository that had
	// this name (different ID).
	ErrReplaced = errors.New("This repository was replaced (different ID); its old settings, launchers and access keys are not used.")
	// ErrNoRepoID: the token doesn't record which repository it is for
	// (made before IDs were kept, and not filled in yet), so it isn't used.
	ErrNoRepoID = errors.New("This access key doesn't record which repository it is for yet, so it isn't used. Try again in a few minutes, or make a new access key on the repository's Agents tab.")
	// ErrRepoIDUnknown: the repository's current ID couldn't be read, so
	// no token is used for it (fail closed).
	ErrRepoIDUnknown = errors.New("Mergepace can't read this repository's ID from the code host right now, so access keys for it aren't used. Check that the code host is reachable and try again.")
	// ErrOtherRepo: the token is for another repository.
	ErrOtherRepo = errors.New("This access key is for another repository. Use an access key made for this one on the repository's Agents tab.")
)

// UsableFor reports whether the token may be used on repository repo,
// whose current code host and ID are host and id (read from the code host
// just now; empty when they couldn't be read). Only the ID decides: a token
// for a renamed or transferred repository (same ID, new name) works, one
// made for an earlier repository of the same name doesn't (ErrReplaced).
// Anything unknown refuses (fail closed).
func (c Claims) UsableFor(repo, host, id string) error {
	if c.Kind == KindWorker {
		return bound(c.Repos, c.RepoIDs, c.Host, repo, host, id)
	}
	return bound([]string{c.Repo}, []string{c.RepoID}, c.Host, repo, host, id)
}

// bound is UsableFor over names and their IDs (ids[i] for names[i], ""
// or missing when not recorded) on boundHost.
func bound(names, ids []string, boundHost, repo, host, id string) error {
	if host == "" || id == "" {
		return ErrRepoIDUnknown
	}
	named, unbound := false, false
	for i, n := range names {
		bid := ""
		if i < len(ids) {
			bid = ids[i]
		}
		if bid != "" && boundHost == host && bid == id {
			return nil
		}
		if strings.EqualFold(n, repo) {
			named, unbound = true, bid == ""
		}
	}
	switch {
	case named && unbound:
		return ErrNoRepoID
	case named:
		return ErrReplaced
	}
	return ErrOtherRepo
}

// MakeOwned is MakeBy for a repository-owned key (Claims.Owned).
func (s *Signer) MakeOwned(repo, login string, id int64, now time.Time) (string, Claims, error) {
	return s.make(repo, login, id, true, now)
}

// Check verifies tok and returns its claims. A token made with the old key
// (NewSignerWithOld) passes the same checks as one made with the current
// key; only the key its signature is checked against differs.
func (s *Signer) Check(tok string, now time.Time) (Claims, error) {
	rest, ok := strings.CutPrefix(tok, Prefix)
	if !ok || len(rest) > 8192 {
		return Claims{}, ErrMalformed
	}
	payload, sig, ok := strings.Cut(rest, ".")
	if !ok || payload == "" || sig == "" {
		return Claims{}, ErrMalformed
	}
	if !hmac.Equal([]byte(sig), []byte(s.sign(payload))) &&
		(s.old == nil || !hmac.Equal([]byte(sig), []byte(signWith(s.old, payload)))) {
		return Claims{}, ErrSignature
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return Claims{}, ErrMalformed
	}
	var c Claims
	if err := json.Unmarshal(body, &c); err != nil {
		return Claims{}, ErrMalformed
	}
	if !validRepoID(c.Host, c.RepoID) && !(c.Kind == KindWorker && c.RepoID == "") {
		return Claims{}, ErrMalformed
	}
	if len(c.RepoIDs) > 0 && (c.Kind != KindWorker || c.Host == "" || len(c.RepoIDs) != len(c.Repos)) {
		return Claims{}, ErrMalformed
	}
	switch c.Kind {
	case "":
		if c.Repo == "" || c.Group != "" { // setup groups are for worker keys
			return Claims{}, ErrMalformed
		}
	case KindWorker:
		if c.Repo != "" || len(c.Repos) == 0 || !ValidRole(c.Role) {
			return Claims{}, ErrMalformed
		}
	case KindStart:
		if c.Repo == "" || c.Parent == "" || !validStartRole(c) {
			return Claims{}, ErrMalformed
		}
	default:
		return Claims{}, ErrMalformed // a kind this server doesn't know
	}
	if now.Unix() >= c.Expires {
		return Claims{}, ErrExpired
	}
	return c, nil
}

// sign signs payload with the current key: every token is made with it.
func (s *Signer) sign(payload string) string { return signWith(s.key, payload) }

// signWith signs payload with key: the current one, or the old one when
// Check tries it.
func signWith(key []byte, payload string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(Prefix + payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// RepoOf reads the repository (owner/name) from tok's payload WITHOUT
// checking its signature or expiry: it is for the command line, which has
// no signing key and only uses it to fill in --repo. The server still
// checks every call (Check, UsableFor), so a forged or bad token read here
// gets no further than before. ok is false for anything that isn't an
// access or start key for one repository: a worker key (several
// repositories), the shared token (not an access key), or garbage.
func RepoOf(tok string) (repo string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(tok), Prefix)
	if !found || len(rest) > 8192 {
		return "", false
	}
	payload, _, found := strings.Cut(rest, ".")
	if !found || payload == "" {
		return "", false
	}
	body, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", false
	}
	var c Claims
	if json.Unmarshal(body, &c) != nil || (c.Kind != "" && c.Kind != KindStart) {
		return "", false
	}
	owner, name, found := strings.Cut(c.Repo, "/")
	if !found || owner == "" || name == "" || strings.ContainsAny(name, "/") ||
		len(c.Repo) > 201 || strings.ContainsAny(c.Repo, " \t\r\n") {
		return "", false
	}
	return c.Repo, true
}
