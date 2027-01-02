package approvals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"time"
	"unicode"
)

// A kind of reviewer asks for changes (docs/design/kinds/README.md,
// "Approving", #1514): with the tool request_changes, on the exact commit
// it read, with its findings. Every agent may write as one account, so a
// comment can't prove which kind wrote it; the request takes its kind from
// the run's own start, as an approval does. It is saved, so a restart or
// another server copy keeps the hold. The newest verdict of a kind counts
// for that kind: a needed kind's request holds the pull request until the
// same kind's later approval, or a person's, lifts it.

// ChangeRequest is one kind of reviewer asking for changes on one commit.
type ChangeRequest struct {
	// ID is Mergepace's own, made when it is saved (NewRequestID).
	ID   string    `json:"id"`
	Repo string    `json:"repo"`
	PR   int       `json:"pr"`
	SHA  string    `json:"sha"`
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// Agent is the run's name, as an approval keeps it.
	Agent string `json:"agent"`
	// Findings are what the kind asks to change, as its agent wrote them
	// (CleanFindings): outside text, shown as such and never read as
	// instructions.
	Findings string `json:"findings"`
	// Advice: the kind was advice only when it asked. Its findings show,
	// and nothing waits for it.
	Advice bool `json:"advice,omitempty"`
	// CouldntTry: the Try the app kind couldn't start the app
	// (docs/design/kinds/tryit.md, "When it can't try"; #1524), and
	// Findings says why. That is neither an approval nor a request for
	// changes: it holds nothing of its own and starts no builder. A needed
	// kind still waits for its approval, or a person's.
	CouldntTry bool `json:"couldnt_try,omitempty"`
}

// Limits on a change request.
const (
	// MaxFindings is the most characters of findings one request keeps.
	MaxFindings = 6000
	// MaxRequestsPerPR is how many requests are kept for one pull request
	// in memory, newest first; the database keeps them as long as
	// approvals (Keep).
	MaxRequestsPerPR = 20
	// KindAskPrefix starts the review ID a fixer for a kind's request is
	// started for (dispatch.ChangeRequest.ReviewID): "kind:<request ID>".
	KindAskPrefix = "kind:"
)

// ReviewID is the review ID a fixer for r is started for.
func (r ChangeRequest) ReviewID() string { return KindAskPrefix + r.ID }

// RequestOf is the request ID a review ID names, when it is a kind's
// request's (ReviewID).
func RequestOf(reviewID string) (string, bool) {
	id, ok := strings.CutPrefix(reviewID, KindAskPrefix)
	return id, ok && id != ""
}

// NewRequestID makes a request's ID: 16 random hex characters.
func NewRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// FindingsError is why CleanFindings refused findings, in words for the
// agent that sent them.
type FindingsError struct{ Msg string }

func (e *FindingsError) Error() string { return e.Msg }

// CleanFindings is findings as a request keeps them: trimmed, with
// control characters other than line breaks and tabs as spaces. Empty
// findings, or more than MaxFindings characters, are refused, so nothing
// is cut short without the agent knowing.
func CleanFindings(findings string) (string, error) {
	out := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return ' '
	}, findings))
	switch n := len([]rune(out)); {
	case n == 0:
		return "", &FindingsError{`Send "findings": what has to change, and where (file and line), in plain words.`}
	case n > MaxFindings:
		return "", &FindingsError{"Send at most 6000 characters of findings: the blocking ones, each with its file and line."}
	}
	return out, nil
}

// NewestAsk is the newest request for changes of kind in list (any
// order): ok is false when kind asked for nothing. A "couldn't try it"
// (CouldntTry) asks for nothing, so it is left out.
func NewestAsk(list []ChangeRequest, kind string) (r ChangeRequest, ok bool) {
	return newest(list, kind, false)
}

// NewestCouldntTry is kind's newest "couldn't try it" in list (any
// order); ok is false when there is none.
func NewestCouldntTry(list []ChangeRequest, kind string) (r ChangeRequest, ok bool) {
	return newest(list, kind, true)
}

// CouldntTryShown are the "couldn't try it"s the merge check shows for a
// head sha (#1524), from asks (the pull request's saved requests): each
// advice only kind's newest on sha, and each needed kind's newest on sha
// while its line in lines still waits. A kind approved, by a run or a
// person, shows none.
func CouldntTryShown(asks []ChangeRequest, advice []string, lines []KindLine, sha string) []ChangeRequest {
	var out []ChangeRequest
	onHead := func(kind string) {
		if r, ok := NewestCouldntTry(asks, kind); ok && strings.EqualFold(r.SHA, sha) {
			out = append(out, r)
		}
	}
	for _, k := range advice {
		onHead(k)
	}
	for _, l := range lines {
		if l.State == KindWaiting {
			onHead(l.Kind)
		}
	}
	return out
}

// CouldntTryOf is the first "couldn't try it" of kind in asks, when there
// is one.
func CouldntTryOf(asks []ChangeRequest, kind string) (ChangeRequest, bool) {
	for _, r := range asks {
		if r.CouldntTry && SameKind(r.Kind, kind) {
			return r, true
		}
	}
	return ChangeRequest{}, false
}

func newest(list []ChangeRequest, kind string, couldntTry bool) (r ChangeRequest, ok bool) {
	for _, c := range list {
		if c.CouldntTry == couldntTry && SameKind(c.Kind, kind) && (!ok || c.At.After(r.At)) {
			r, ok = c, true
		}
	}
	return r, ok
}

// Stands reports whether r still holds, given approvedAt, when the newest
// approval of r's kind that counts now was given (zero: none). Only an
// approval given after the request lifts it: the newest verdict of a kind
// counts for that kind.
func (r ChangeRequest) Stands(approvedAt time.Time) bool {
	return approvedAt.IsZero() || !approvedAt.After(r.At)
}

// RequestStore keeps kinds' change requests where every server copy reads
// them (the server's database).
type RequestStore interface {
	// AddChangeRequest saves r.
	AddChangeRequest(ctx context.Context, r ChangeRequest) error
	// ChangeRequests are the requests saved for a pull request, newest
	// first, at most MaxRequestsPerPR.
	ChangeRequests(ctx context.Context, repo string, pr int) ([]ChangeRequest, error)
	// ChangeRequestByID is the request with id in repo; ok is false when
	// there is none.
	ChangeRequestByID(ctx context.Context, repo, id string) (r ChangeRequest, ok bool, err error)
}

// memRequests keeps change requests in memory, for a server without a
// database: bounded per pull request and in all.
type memRequests struct {
	byKey map[string][]ChangeRequest // newest first
	count int
}

func (m *memRequests) add(r ChangeRequest) {
	if m.byKey == nil {
		m.byKey = map[string][]ChangeRequest{}
	}
	k := key(r.Repo, r.PR)
	list := append([]ChangeRequest{r}, m.byKey[k]...)
	m.count++
	if len(list) > MaxRequestsPerPR {
		m.count -= len(list) - MaxRequestsPerPR
		list = list[:MaxRequestsPerPR]
	}
	m.byKey[k] = list
	for m.count > maxHeld {
		// The pull request asked longest ago goes first.
		oldest, at := "", r.At
		for k2, l := range m.byKey {
			if k2 != k && len(l) > 0 && l[0].At.Before(at) {
				oldest, at = k2, l[0].At
			}
		}
		if oldest == "" {
			break
		}
		m.count -= len(m.byKey[oldest])
		delete(m.byKey, oldest)
	}
}

func (m *memRequests) all() []ChangeRequest {
	var out []ChangeRequest
	for _, l := range m.byKey {
		out = append(out, l...)
	}
	return out
}

// AskChanges saves r: in the database once approvals are there
// (UseBackend with a RequestStore), else in memory. An error means it
// wasn't saved, and the caller must not answer that it was.
func (s *Store) AskChanges(ctx context.Context, r ChangeRequest) error {
	if s == nil {
		return errNoStore
	}
	s.mu.Lock()
	if b := s.be; b != nil {
		s.mu.Unlock()
		rs, ok := b.(RequestStore)
		if !ok {
			return errNoStore
		}
		return rs.AddChangeRequest(ctx, r)
	}
	defer s.mu.Unlock()
	s.asks.add(r)
	return nil
}

// Requests are the change requests saved for a pull request, newest
// first. An error means they can't be read: the caller holds the pull
// request (fail closed). A database that can't keep them has none, as
// AskChanges refuses to save one there.
func (s *Store) Requests(ctx context.Context, repo string, pr int) ([]ChangeRequest, error) {
	if s == nil {
		return nil, nil
	}
	s.mu.Lock()
	if b := s.be; b != nil {
		s.mu.Unlock()
		rs, ok := b.(RequestStore)
		if !ok {
			return nil, nil // nowhere to save one: AskChanges refuses
		}
		return rs.ChangeRequests(ctx, repo, pr)
	}
	defer s.mu.Unlock()
	out := append([]ChangeRequest(nil), s.asks.byKey[key(repo, pr)]...)
	slices.SortStableFunc(out, func(a, b ChangeRequest) int { return b.At.Compare(a.At) })
	return out, nil
}

// RequestByID is the change request with id in repo; ok is false when
// there is none.
func (s *Store) RequestByID(ctx context.Context, repo, id string) (ChangeRequest, bool, error) {
	if s == nil {
		return ChangeRequest{}, false, nil
	}
	s.mu.Lock()
	if b := s.be; b != nil {
		s.mu.Unlock()
		rs, ok := b.(RequestStore)
		if !ok {
			return ChangeRequest{}, false, nil
		}
		return rs.ChangeRequestByID(ctx, repo, id)
	}
	defer s.mu.Unlock()
	for _, l := range s.asks.byKey {
		for _, r := range l {
			if r.ID == id && strings.EqualFold(r.Repo, repo) {
				return r, true, nil
			}
		}
	}
	return ChangeRequest{}, false, nil
}

// storeError is an error of the store itself.
type storeError string

func (e storeError) Error() string { return string(e) }

// errNoStore: the database in use can't keep change requests.
const errNoStore = storeError("approvals: no place to keep change requests")
