// Package approvals keeps reviewer agents' approvals made through
// Mergepace: "agent X approved commit Y of pull request Z". Most teams run
// every agent under one code host account, so the code host can't tell a
// builder from its reviewer; Mergepace can, by agent session (login/name).
package approvals

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/agentname"
)

// Approval is one reviewer agent's approval of one commit.
type Approval struct {
	Repo  string    `json:"repo"`
	PR    int       `json:"pr"`
	SHA   string    `json:"sha"`
	Agent string    `json:"agent"` // login/name, or a bare name through a key without an owner
	At    time.Time `json:"at"`
	// Base is the branch the pull request merged into when it was
	// approved (#1631): the approval counts only while that is still its
	// base, so pointing the pull request at another branch afterwards
	// can't carry the approval over to commits nobody reviewed. "" for an
	// approval saved before bases were recorded (OnBase says when those
	// count).
	Base string `json:"base,omitempty"`
	// TokenNonce and MakerID bind an approval made through an access key
	// to that token: its nonce (SharedToken for the shared token) and its
	// maker's account ID (0 when it has none). All approvals bound
	// to one token count as one reviewer. Connector sessions have neither.
	TokenNonce string `json:"token_nonce,omitempty"`
	MakerID    int64  `json:"maker_id,omitempty"`
	// Group is the key the self-review rule counts the approval as, when it
	// isn't TokenNonce itself (agenttoken.Claims.SelfKey, #654): the key's
	// setup group, or for a start key without one, its worker key. The rule
	// treats every key with the same Group as one key.
	Group string `json:"group,omitempty"`
	// RulesVersion is the version of the rules for agents (agentrules.Version)
	// Mergepace worked out for the reviewer when it approved. It only records
	// what was in force: a later change to the rules doesn't undo the approval.
	// "" for an approval saved before it was kept, or with no rules.
	RulesVersion string `json:"rules_version,omitempty"`
	// Principles are the reviewer's answers to the principles it checks
	// (#3723; docs/design/projects, "Reviewer checks"), sent with the
	// approval through approve_pr: CleanAnswers' list, none when it sent
	// none. They count only while the approval does, and the reasons are
	// outside text, shown as such and never read as instructions.
	Principles []Answer `json:"principles,omitempty"`
	// Kind is the kind of reviewer the approval was given as
	// (docs/design/kinds/README.md, "Approving"): the kind of the run's own
	// start (launcher.Start.Kind), never what the agent sent. "" is the
	// general reviewer, and every approval saved before kinds were kept.
	// One kind's approval counts only for that kind (OfKind).
	Kind string `json:"kind,omitempty"`
}

// Answer is a reviewer's answer to one reviewer-checked principle: its id
// (such as repo:p2), AnswerPass or AnswerFail, and for a fail an optional
// reason.
type Answer struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// The results an Answer holds.
const (
	AnswerPass = "pass"
	AnswerFail = "fail"
)

// Limits on the answers one approval keeps.
const (
	MaxAnswers      = 50  // answers per approval
	MaxAnswerID     = 40  // characters in an id
	MaxAnswerReason = 200 // characters in a reason
)

// AnswerError is why CleanAnswers refused a list, in words for the agent
// that sent it.
type AnswerError struct{ Msg string }

func (e *AnswerError) Error() string { return e.Msg }

// CleanAnswers checks answers as an approval takes them and returns them
// as kept: ids trimmed, results in lower case, a reason trimmed to one line
// (control characters as spaces) and kept only for a fail. Two answers for
// one id keep the fail (any fail fails the principle). It refuses an empty
// or malformed id, a result other than pass or fail, a reason or an id over
// its limit, and more than MaxAnswers answers, so nothing is cut short
// without the agent knowing. None in, none out.
func CleanAnswers(in []Answer) ([]Answer, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) > MaxAnswers {
		return nil, &AnswerError{"Send at most " + strconv.Itoa(MaxAnswers) + " principle answers: one for each principle you were asked to check."}
	}
	var out []Answer
	at := map[string]int{}
	for _, a := range in {
		id := strings.TrimSpace(a.ID)
		if id == "" || len([]rune(id)) > MaxAnswerID || strings.IndexFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return nil, &AnswerError{`Each principle answer needs "id": the principle's id as you were given it, such as repo:p2.`}
		}
		res := strings.ToLower(strings.TrimSpace(a.Result))
		if res != AnswerPass && res != AnswerFail {
			return nil, &AnswerError{`Each principle answer's "result" is pass or fail (principle ` + id + `).`}
		}
		reason := ""
		if res == AnswerFail {
			reason = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, a.Reason)), " ")
			if len([]rune(reason)) > MaxAnswerReason {
				return nil, &AnswerError{"Keep each principle answer's reason to " + strconv.Itoa(MaxAnswerReason) + " characters (principle " + id + ")."}
			}
		}
		if i, seen := at[id]; seen {
			if out[i].Result != AnswerFail && res == AnswerFail {
				out[i] = Answer{ID: id, Result: res, Reason: reason}
			}
			continue
		}
		at[id] = len(out)
		out = append(out, Answer{ID: id, Result: res, Reason: reason})
	}
	return out, nil
}

// SelfKey is the key the self-review rule counts a bound approval's key as:
// its setup group, or the key itself (TokenNonce). "" when unbound.
func (a Approval) SelfKey() string {
	if a.Group != "" && a.Bound() {
		return a.Group
	}
	return a.TokenNonce
}

// SharedToken is the TokenNonce of approvals made through the shared
// MERGEPACE_API_TOKEN (access key nonces are longer, so never this).
const SharedToken = "shared"

// Bound reports whether a was made through an access key (or the shared
// token) and is bound to it.
func (a Approval) Bound() bool { return a.TokenNonce != "" }

// Counts reports whether a may count at all: approvals bound to a token,
// and connector sessions (login/name). An unbound bare name was made
// through an access key before approvals were bound to it, and can't be
// told apart from a made-up name, so it doesn't count.
func (a Approval) Counts() bool {
	if a.Bound() {
		return true
	}
	login, name, ok := strings.Cut(strings.TrimSpace(a.Agent), "/")
	return ok && strings.TrimSpace(login) != "" && strings.TrimSpace(name) != ""
}

// OnBase reports whether a counts on a pull request whose base branch is
// now base, in a repository whose default branch is def (#1631). An
// approval that recorded its base counts while the base is still that
// branch. One saved before bases were recorded ("") counts only on the
// default branch, and only when the base can be shown not to have changed
// since: changedSince(t) says whether the pull request's base changed at
// or after t, or that it can't be told (both true). Any base that isn't
// known ("") counts as changed. a.At is Mergepace's clock and the changes
// are the code host's, so t is BaseChangeSkew before a.At (#1841): a
// change that the code host dates up to that much before the approval
// still ends it, in case Mergepace's clock was ahead.
func (a Approval) OnBase(base, def string, changedSince func(time.Time) bool) bool {
	if base == "" {
		return false
	}
	if a.Base != "" {
		return a.Base == base
	}
	return def != "" && base == def && changedSince != nil && !changedSince(a.At.Add(-BaseChangeSkew))
}

// BaseChangeSkew is how far Mergepace's clock may be ahead of the code
// host's when OnBase compares an approval's time with the code host's base
// changes.
const BaseChangeSkew = 5 * time.Second

// countsNow reports whether a still counts when Decide compares it: as
// Counts, except that a connector approval saved without its account
// (unbound, MakerID 0, #1633) doesn't, as the merge-time count skips it.
func (a Approval) countsNow() bool {
	return a.Counts() && (a.Bound() || a.MakerID > 0)
}

// Limits.
const (
	Keep    = 30 * 24 * time.Hour // approvals older than this are forgotten
	maxHeld = 50000
)

// Backend keeps approvals in a database every server copy shares (#919):
// an approval made on one copy counts on every copy at once.
type Backend interface {
	// Add records a, deciding with Decide over the approvals kept for its
	// pull request, in one step under that pull request's lock, so two
	// copies adding at once decide one after the other. It returns what
	// Decide said about an earlier approval.
	Add(ctx context.Context, a Approval) (earlier Approval, clash bool, err error)
	// For returns the approvals of a pull request's commit sha (Keep long).
	For(ctx context.Context, repo string, pr int, sha string) ([]Approval, error)
}

// Store holds approvals: in memory until UseBackend moves them to a
// database every server copy shares. A nil *Store holds none. Safe for
// concurrent use.
type Store struct {
	mu      sync.Mutex
	byKey   map[string][]Approval // "repo#pr" (lower case) → approvals
	pending []Approval            // not written to the database yet
	count   int
	be      Backend // nil: memory
	// asks are the kinds' change requests made in memory (changes.go),
	// moved to the database with the approvals.
	asks memRequests
}

func key(repo string, pr int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(pr)
}

// UseBackend moves the approvals to b: the ones made in memory before it
// (Pending) are written to b first; from then on every approval is written
// to b before Record answers, and read from it. On an error nothing moves
// and memory stays in use, so it can be tried again.
//
// The lock isn't held while writing, so Record and Lookup go on meanwhile:
// approvals made during a write are written in the next round, and the
// move happens once nothing is left to write.
func (s *Store) UseBackend(ctx context.Context, b Backend) error {
	for {
		s.mu.Lock()
		if s.be != nil {
			s.mu.Unlock()
			return nil
		}
		if len(s.pending) == 0 {
			// The change requests made in memory go too, when b keeps
			// them (#1514).
			if rs, ok := b.(RequestStore); ok && s.asks.count > 0 {
				asks := s.asks.all()
				s.mu.Unlock()
				for _, r := range asks {
					if err := rs.AddChangeRequest(ctx, r); err != nil {
						return err
					}
				}
				s.mu.Lock()
				// Those made meanwhile are written in the next round.
				if s.asks.count == len(asks) {
					s.asks = memRequests{}
				} else {
					written := map[string]bool{}
					for _, r := range asks {
						written[r.ID] = true
					}
					rest := memRequests{}
					for _, r := range s.asks.all() {
						if !written[r.ID] {
							rest.add(r)
						}
					}
					s.asks = rest
					s.mu.Unlock()
					continue
				}
			}
			s.be, s.byKey, s.pending, s.count = b, nil, nil, 0
			s.mu.Unlock()
			return nil
		}
		list := append([]Approval(nil), s.pending...)
		s.mu.Unlock()
		for _, a := range list {
			if _, _, err := b.Add(ctx, a); err != nil {
				return err
			}
		}
		s.mu.Lock()
		s.pending = s.pending[len(list):]
		s.mu.Unlock()
	}
}

// Shared reports whether approvals live in the shared database
// (UseBackend).
func (s *Store) Shared() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.be != nil
}

func (s *Store) backend() Backend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.be
}

// opTimeout bounds one Add or For made without a deadline of its own.
const opTimeout = 10 * time.Second

// Add is Record without a context of its own (a 10-second limit); an
// error counts as nothing recorded.
func (s *Store) Add(a Approval) (earlier Approval, clash bool) {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	earlier, clash, _ = s.Record(ctx, a)
	return earlier, clash
}

// Record records a. Approving the same commit twice under the same name
// keeps the first, with its principle answers (a review's answers on a
// commit are never changed afterwards, as an edited verdict comment
// doesn't count); earlier is then that first approval. When that name
// already approved this commit through another binding (another token, or
// a connector session and a token), a is not recorded: Record returns the earlier approval and clash true, so
// the caller can say so instead of answering "approved". With a database
// (UseBackend) a is written before Record returns; an error means it
// wasn't, and the caller must not answer "approved".
func (s *Store) Record(ctx context.Context, a Approval) (earlier Approval, clash bool, err error) {
	if s == nil {
		return Approval{}, false, nil
	}
	s.mu.Lock()
	if b := s.be; b != nil {
		s.mu.Unlock()
		return b.Add(ctx, a)
	}
	defer s.mu.Unlock()
	added, earlier, clash := s.add(a)
	if added {
		s.pending = append(s.pending, a)
	}
	return earlier, clash, nil
}

// Action is what adding an approval does (Decide).
type Action int

const (
	// Skip: nothing is recorded (the same approval is there, or a clash).
	Skip Action = iota
	// Insert: the approval is recorded as a new row.
	Insert
	// Replace: the approval takes the place of an old row under exactly
	// its name that doesn't count (Decide's at).
	Replace
)

// Decide says what adding a does, given rows, the approvals already kept
// for its pull request. A counting row of the same stable name on this
// commit comes first: agentname.Same, as the merge-time count compares
// names, so a name with another start ID is the same reviewer there.
// Through another binding it is a clash (earlier is that row); through the
// same one, the same approval (Skip).
//
// An old row that doesn't count (an unbound bare name saved before
// approvals were bound to a token) blocks nothing. A new approval under
// exactly its text (the database's primary key: repo, pr, sha, agent)
// takes its place (Replace, rows[at]); the same unbound row again is kept
// once. Another case or start ID is a row of its own. The repository needs
// no check: rows are the pull request's already.
//
// A connector approval (login/name, unbound) saved without its account
// (MakerID 0, before approvals through the connector were bound to the
// code host account, #1633) no longer counts either: it blocks nothing, and
// the same session approving again replaces it with one that counts.
//
// A row given on another base (#1631) is stale: it no longer counts, so it
// blocks nothing either, and a new approval under exactly its text takes
// its place, so the reviewer can approve the same commit again once the
// pull request points at another branch.
//
// Only rows of a's kind (Kind, #1234) are compared: an approval of one kind
// is never the same approval as another kind's or the general reviewer's,
// and one name may approve a commit once for each kind.
func Decide(rows []Approval, a Approval) (act Action, at int, earlier Approval, clash bool) {
	for _, old := range rows {
		if !SameKind(old.Kind, a.Kind) {
			continue
		}
		if old.countsNow() && old.SHA == a.SHA && old.Base == a.Base && agentname.Same(old.Agent, a.Agent) {
			return Skip, -1, old, old.TokenNonce != a.TokenNonce
		}
	}
	for i, old := range rows {
		if old.SHA != a.SHA || old.Agent != a.Agent || !SameKind(old.Kind, a.Kind) {
			continue
		}
		if !old.countsNow() {
			if !a.countsNow() {
				return Skip, -1, old, false
			}
			return Replace, i, Approval{}, false
		}
		if old.Base != a.Base {
			return Replace, i, Approval{}, false
		}
	}
	return Insert, -1, Approval{}, false
}

// add records a in memory (under mu): added says whether it was, and clash
// whether the same name already approved this commit through another
// binding (earlier).
func (s *Store) add(a Approval) (added bool, earlier Approval, clash bool) {
	if s.byKey == nil {
		s.byKey = map[string][]Approval{}
	}
	k := key(a.Repo, a.PR)
	act, at, earlier, clash := Decide(s.byKey[k], a)
	switch act {
	case Skip:
		return false, earlier, clash
	case Replace:
		s.byKey[k][at] = a
		return true, Approval{}, false
	}
	if s.count >= maxHeld {
		s.prune(time.Now())
		if s.count >= maxHeld {
			return false, Approval{}, false
		}
	}
	s.byKey[k] = append(s.byKey[k], a)
	s.count++
	return true, Approval{}, false
}

func (s *Store) prune(now time.Time) {
	for k, list := range s.byKey {
		var keep []Approval
		for _, a := range list {
			if now.Sub(a.At) < Keep {
				keep = append(keep, a)
			}
		}
		s.count -= len(list) - len(keep)
		if len(keep) == 0 {
			delete(s.byKey, k)
		} else {
			s.byKey[k] = keep
		}
	}
}

// For is Lookup without a context of its own (a 10-second limit); an
// error gives none (fail closed: fewer approvals count).
func (s *Store) For(repo string, pr int, sha string) []Approval {
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	out, _ := s.Lookup(ctx, repo, pr, sha)
	return out
}

// Lookup returns the approvals of a pull request's commit sha: from the
// database once approvals are there (UseBackend), so approvals made on
// every server copy count. On an error the caller counts none.
func (s *Store) Lookup(ctx context.Context, repo string, pr int, sha string) ([]Approval, error) {
	if s == nil {
		return nil, nil
	}
	if b := s.backend(); b != nil {
		return b.For(ctx, repo, pr, sha)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Approval
	for _, a := range s.byKey[key(repo, pr)] {
		if a.SHA == sha {
			out = append(out, a)
		}
	}
	return out, nil
}

// Pending returns the approvals made in memory, not written to a database
// yet (UseBackend writes them).
func (s *Store) Pending() []Approval {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Approval(nil), s.pending...)
}

// Restore brings approvals into memory (a copy of the server without a
// database); they aren't written anywhere.
func (s *Store) Restore(list []Approval) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range list {
		s.add(a)
	}
}
