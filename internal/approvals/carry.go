package approvals

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

// Approval carry-over, part 1 (#5061, idea #4975): whether a pull
// request's new head only merges its base branch in on top of an approved
// head, so the pull request's own changes are the same. This decides and
// saves that fact per head pair; part 2 (#5062) counts it behind the
// repository switch merge.approval_carries_over, off by default.
//
// Everything fails closed: what wasn't read, was cut short, or can't be
// told means no carry.

// CarryReason says in a few plain words why a new head does or doesn't
// carry an approved head's approval.
type CarryReason string

// The reasons Carries gives.
const (
	CarryClean         CarryReason = "only the base branch was merged in; the pull request's own changes are the same"
	CarrySameHead      CarryReason = "the new head is the approved commit itself"
	CarryNotFullSHA    CarryReason = "a commit isn't named by its full SHA"
	CarryHostCantTell  CarryReason = "the code host can't tell how the head moved"
	CarryOtherBase     CarryReason = "the facts were read against another base branch"
	CarryUnread        CarryReason = "the commits between the two heads weren't read"
	CarryNotMerge      CarryReason = "the new head isn't a merge commit on top of the approved commit"
	CarryRewritten     CarryReason = "the new head doesn't build on the approved commit (the branch was rewritten)"
	CarryNewCommit     CarryReason = "a new commit that isn't a merge was added after the approved one"
	CarryTooLong       CarryReason = "too many merge commits between the two heads"
	CarryParentUnread  CarryReason = "a merged-in commit wasn't read"
	CarryNotOnBase     CarryReason = "a merged-in commit isn't on the base branch"
	CarryDiffCut       CarryReason = "a head's own changes were cut short or not read"
	CarryFilesDiffer   CarryReason = "the pull request changes other files than when it was approved"
	CarryPatchesDiffer CarryReason = "the pull request's own changes differ (a resolved conflict or a new change)"
	CarryNoMergeBase   CarryReason = "a head's merge base with the base branch wasn't read"
	CarryBaseUnknown   CarryReason = "the base branch's head isn't known"
	CarryWaiting       CarryReason = "an earlier read of how the head moved failed; it's read again after a short wait"
)

// Carries decides from m whether head carries approved's approval on a
// pull request whose base branch is now base. It carries only when every
// one of these holds:
//   - head is a merge commit, or a chain of them along first parents, whose
//     first parent is approved (or the previous link of the chain);
//   - each other parent of each link is on the base branch;
//   - the pull request's own diff is the same: the same changed files with
//     the same patch ID each, approved against its merge base and head
//     against its own.
//
// m must have been read for exactly approved, head and base. The reason
// says why in plain words, whether or not it carries.
func Carries(m codehost.HeadMove, approved, head, base string) (bool, CarryReason) {
	switch {
	case approved == head:
		return false, CarrySameHead
	case !mergequeue.FullSHA(approved) || !mergequeue.FullSHA(head):
		return false, CarryNotFullSHA
	case m.Base == "" || m.Base != base:
		return false, CarryOtherBase
	case m.Approved != approved || m.Head != head || len(m.Links) == 0 || m.Links[0].SHA != head:
		return false, CarryUnread
	}
	for i, l := range m.Links {
		if len(l.Parents) < 2 {
			if i == 0 {
				return false, CarryNotMerge
			}
			// A commit of the pull request's own under the merges: a new
			// change since the approval, not a rewrite (#5101).
			return false, CarryNewCommit
		}
		if i+1 < len(m.Links) && l.Parents[0] != m.Links[i+1].SHA {
			return false, CarryUnread
		}
	}
	last := m.Links[len(m.Links)-1]
	if !m.LinksComplete || last.Parents[0] != approved {
		if len(m.Links) >= codehost.MaxMoveLinks {
			return false, CarryTooLong
		}
		return false, CarryRewritten
	}
	for _, l := range m.Links {
		for _, p := range l.Parents[1:] {
			on, read := m.OnBase[p]
			if !read {
				return false, CarryParentUnread
			}
			if !on {
				return false, CarryNotOnBase
			}
		}
	}
	a, h := m.ApprovedDiff, m.HeadDiff
	if !a.Complete || !h.Complete || a.Files == nil || h.Files == nil {
		return false, CarryDiffCut
	}
	if a.MergeBase == "" || h.MergeBase == "" {
		return false, CarryNoMergeBase
	}
	if len(a.Files) != len(h.Files) {
		return false, CarryFilesDiffer
	}
	for path, id := range a.Files {
		hid, ok := h.Files[path]
		if !ok {
			return false, CarryFilesDiffer
		}
		if id == "" || hid == "" {
			return false, CarryDiffCut
		}
		if id != hid {
			return false, CarryPatchesDiffer
		}
	}
	return true, CarryClean
}

// RequestStays says whether a request for changes given on an earlier head
// still holds on a new head (#1996), from CarryOver's answer for that pair
// (the earlier head as Approved): it holds while every commit since only
// merged the base branch in and the pull request's own changes are the same
// (c.Carries), whatever merge.approval_carries_over says, since holding
// longer is only stricter. It is lifted only when the move is known to bring
// a change of the pull request's own: a commit that isn't a merge, a merge
// of something not on the base branch, a rewritten branch, or other files or
// patches (a resolved conflict). Anything that can't be read or told (err,
// or any other reason) keeps it: the opposite side from an approval, which
// counts only when it is known to carry.
func RequestStays(c Carry, err error) bool {
	if err != nil {
		return true
	}
	if c.Carries {
		return true
	}
	switch c.Reason {
	case CarryNotMerge, CarryNewCommit, CarryRewritten, CarryNotOnBase, CarryFilesDiffer, CarryPatchesDiffer:
		return false
	}
	return true
}

// Carry is a saved decision for one head pair of one pull request.
type Carry struct {
	Carries bool
	Reason  CarryReason
	// Base is the base branch the facts were read against.
	Base string
	// BaseHead is the base branch's head SHA known when the facts were
	// read (#5110): a decision whose base head isn't the one known now
	// is unknown, so facts read before a forced push to the base never
	// count after it, even when saved after the push forgot the others.
	BaseHead string
	// Saved is when it was decided.
	Saved time.Time
}

// CarryAsk names one head pair of one pull request.
type CarryAsk struct {
	// Repo is the repository as owner/name: the saved key. RepoID is the
	// code host's stable ID for it, for the reads.
	Repo, RepoID string
	PR           int
	// Approved is the approved head, Head the new one, Base the pull
	// request's base branch now.
	Approved, Head, Base string
	// BaseHead is the base branch's head SHA known now, before the read
	// (#5110). Not a full SHA means unknown: no carry, and nothing read.
	BaseHead string
}

// CarryStore keeps decisions per (repository, pull request, approved
// head, new head), so a head pair is read once (the server's database).
type CarryStore interface {
	// ApprovalCarry returns the decision saved for the pair; ok is false
	// when there is none.
	ApprovalCarry(ctx context.Context, repo string, pr int, approved, head string) (c Carry, ok bool, err error)
	// SaveApprovalCarry saves c for the pair, unless one with the same
	// base head is saved already; one with another base head (or none) is
	// replaced (#5110).
	SaveApprovalCarry(ctx context.Context, repo string, pr int, approved, head string, c Carry) error
}

// CarryForgetter is a store that can forget the decisions saved for a
// repository's base branch (#5101): a decision says what was on the base
// branch when it was read, so once that branch is force-pushed (or deleted)
// it may no longer hold, and the next decision reads again.
type CarryForgetter interface {
	// ForgetApprovalCarries deletes repo's (any case) decisions read
	// against base.
	ForgetApprovalCarries(ctx context.Context, repo, base string) error
}

// ForgetCarries forgets the carry-over decisions saved for repo's base
// branch base, where the approvals' database keeps them (UseBackend with a
// CarryForgetter). Approvals kept in memory have no saved decisions to
// forget. An error means some may still be saved: the caller tries again.
func (s *Store) ForgetCarries(ctx context.Context, repo, base string) error {
	if s == nil || base == "" {
		return nil
	}
	f, ok := s.backend().(CarryForgetter)
	if !ok {
		return nil
	}
	return f.ForgetApprovalCarries(ctx, repo, base)
}

// CarryOver says whether ask.Head carries ask.Approved's approval: from
// the saved decision when there is one, or else read from the code host
// once, decided with Carries and saved. A host without
// codehost.HeadMover, or a commit not named by its full SHA, never
// carries; that is answered without a read and not saved. A read or a
// store that fails (a commit the host doesn't have included) is an error,
// never a carry, and nothing is saved, so the next event reads again. A
// decision saved against another base branch never carries.
//
// #5110: the facts are saved with ask.BaseHead, the base branch's head
// known before the read. A saved decision whose base head isn't
// ask.BaseHead (one saved before the base moved, by a read that started
// before a forced push, or before base heads were saved) is unknown: it
// is read again and replaced. An ask whose base head isn't known never
// carries; that is answered without a read and not saved.
func CarryOver(ctx context.Context, host codehost.Host, st CarryStore, ask CarryAsk, now time.Time) (Carry, error) {
	return carryOver(ctx, host, st, nil, nil, ask, now)
}

// CarryOver is CarryOver with s's saved decisions (Carries), waiting
// after a failed read (#5291): once the code host refuses a head pair's
// read (or its decision couldn't be saved), the pair isn't read again
// before CarryRetryFirst has passed, then twice as long after each new
// failure, up to CarryRetryMost. Meanwhile it doesn't carry
// (CarryWaiting, no error), as when the read failed, so a commit the host
// keeps refusing costs one read per wait, not one per merge decision. A
// saved decision is still used during a wait (another server copy may
// have read it), and a new head or a new base head is another pair, read
// at once. The waits are kept in memory, at most CarryWaitsCap of them
// (the oldest dropped first): a restart only costs one more read.
func (s *Store) CarryOver(ctx context.Context, host codehost.Host, ask CarryAsk, now time.Time) (Carry, error) {
	var w *carryWaits
	if s != nil {
		w = storeWaits
	}
	return carryOver(ctx, host, s.Carries(), w, s, ask, now)
}

// carryOver is CarryOver, waiting in w (nil: never) after a failed read
// of a pair asked through owner's Store.
func carryOver(ctx context.Context, host codehost.Host, st CarryStore, w *carryWaits, owner *Store, ask CarryAsk, now time.Time) (Carry, error) {
	no := func(r CarryReason) Carry { return Carry{Reason: r, Base: ask.Base, BaseHead: ask.BaseHead} }
	if ask.Approved == ask.Head {
		return no(CarrySameHead), nil
	}
	if !mergequeue.FullSHA(ask.Approved) || !mergequeue.FullSHA(ask.Head) {
		return no(CarryNotFullSHA), nil
	}
	if !mergequeue.FullSHA(ask.BaseHead) {
		return no(CarryBaseUnknown), nil
	}
	mover, ok := host.(codehost.HeadMover)
	if !ok {
		return no(CarryHostCantTell), nil
	}
	if st == nil {
		return no(CarryHostCantTell), errors.New("approval carry-over has nowhere to save its decision")
	}
	if c, ok, err := st.ApprovalCarry(ctx, ask.Repo, ask.PR, ask.Approved, ask.Head); err != nil {
		return no(CarryUnread), err
	} else if ok {
		if c.Base != ask.Base {
			return no(CarryOtherBase), nil
		}
		if c.BaseHead == ask.BaseHead {
			return c, nil
		}
		// Read against another base head, or before base heads were
		// saved: unknown, so read again.
	}
	if w.waiting(owner, ask, now) {
		return no(CarryWaiting), nil
	}
	m, err := mover.ReadHeadMove(ctx, ask.RepoID, ask.Approved, ask.Head, ask.Base)
	if err != nil {
		if ctx.Err() == nil {
			// The host refused it, not the caller giving up.
			w.failed(owner, ask, now)
		}
		return no(CarryUnread), err
	}
	carries, why := Carries(m, ask.Approved, ask.Head, ask.Base)
	c := Carry{Carries: carries, Reason: why, Base: ask.Base, BaseHead: ask.BaseHead, Saved: now}
	if err := st.SaveApprovalCarry(ctx, ask.Repo, ask.PR, ask.Approved, ask.Head, c); err != nil {
		w.failed(owner, ask, now)
		return no(CarryUnread), err
	}
	w.done(owner, ask)
	return c, nil
}

// The waits after a failed carry-over read (#5291, Store.CarryOver).
const (
	CarryRetryFirst = 5 * time.Minute
	CarryRetryMost  = time.Hour
	CarryWaitsCap   = 4096
)

// carryWait is one head pair's wait: not read before until; wait is how
// long it was, doubled on the next failure; at is when it last failed.
type carryWait struct {
	until, at time.Time
	wait      time.Duration
}

// carryWaitKey names one head pair as asked through one Store: a new
// head or base head is another key.
type carryWaitKey struct {
	owner                          *Store
	repo, repoID                   string
	pr                             int
	approved, head, base, baseHead string
}

func waitKey(owner *Store, a CarryAsk) carryWaitKey {
	return carryWaitKey{owner, strings.ToLower(a.Repo), a.RepoID, a.PR, a.Approved, a.Head, a.Base, a.BaseHead}
}

// carryWaits keeps the waits, at most max of them, safe for concurrent
// use. A nil one never waits.
type carryWaits struct {
	mu  sync.Mutex
	max int
	m   map[carryWaitKey]carryWait
}

func (w *carryWaits) waiting(owner *Store, a CarryAsk, now time.Time) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e, ok := w.m[waitKey(owner, a)]
	return ok && now.Before(e.until)
}

func (w *carryWaits) failed(owner *Store, a CarryAsk, now time.Time) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	k := waitKey(owner, a)
	e, ok := w.m[k]
	switch {
	case ok && now.Before(e.until):
		// Another read failed during the wait: it stands.
		return
	case ok:
		e.wait = min(2*e.wait, CarryRetryMost)
	default:
		if w.m == nil {
			w.m = map[carryWaitKey]carryWait{}
		}
		for len(w.m) >= max(w.max, 1) {
			w.dropOldest()
		}
		e.wait = CarryRetryFirst
	}
	e.at, e.until = now, now.Add(e.wait)
	w.m[k] = e
}

// dropOldest drops the wait that failed longest ago. w.mu is held.
func (w *carryWaits) dropOldest() {
	var oldest carryWaitKey
	var at time.Time
	first := true
	for k, e := range w.m {
		if first || e.at.Before(at) {
			oldest, at, first = k, e.at, false
		}
	}
	delete(w.m, oldest)
}

func (w *carryWaits) done(owner *Store, a CarryAsk) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.m, waitKey(owner, a))
}

func (w *carryWaits) size() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.m)
}

// storeWaits holds the waits of every Store, keyed by the Store too, so
// one cap bounds them all (more than one Store runs only in tests).
var storeWaits = &carryWaits{max: CarryWaitsCap}

// NewestApprover is a Backend that can tell a pull request's newest
// approved head (#5062): the approvals' database.
type NewestApprover interface {
	// NewestApproved is Store.NewestApproved, read from the database.
	NewestApproved(ctx context.Context, repo string, pr int, base, head string) (sha string, ok bool, err error)
}

// NewestOf is the commit of the general reviewer's newest approval in list
// that may count at all (Approval.Counts), younger than Keep at now, given
// while the pull request merged into base, on a commit other than head; ok
// is false when there is none. An approval that didn't record its base
// never counts here (fail closed): it can't be told it was about this base
// branch. Nor does one given as a kind (NewestOfKind): it would hide the
// general reviewer's own on an earlier commit (#1235).
func NewestOf(list []Approval, base, head string, now time.Time) (sha string, ok bool) {
	return newestOf(OfKind(list, ""), base, head, now)
}

func newestOf(list []Approval, base, head string, now time.Time) (sha string, ok bool) {
	var newest Approval
	for _, a := range list {
		if a.SHA == head || a.Base == "" || a.Base != base || !a.countsNow() || now.Sub(a.At) >= Keep {
			continue
		}
		if !ok || a.At.After(newest.At) {
			newest, ok = a, true
		}
	}
	return newest.SHA, ok
}

// NewestApproved returns the pull request's newest approved head other
// than head (NewestOf), for approval carry-over (#5062): from the
// database once approvals are there, or else from memory. An error means
// it couldn't be read: the caller carries nothing over.
func (s *Store) NewestApproved(ctx context.Context, repo string, pr int, base, head string) (sha string, ok bool, err error) {
	if s == nil {
		return "", false, nil
	}
	if b := s.backend(); b != nil {
		n, can := b.(NewestApprover)
		if !can {
			return "", false, errors.New("the approvals' database can't tell a pull request's approved heads")
		}
		return n.NewestApproved(ctx, repo, pr, base, head)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sha, ok = NewestOf(s.byKey[key(repo, pr)], base, head, time.Now())
	return sha, ok, nil
}

// Carries is where carry-over decisions are saved: the approvals'
// database when it keeps them (UseBackend with a CarryStore), else nil:
// approvals kept in memory have nowhere to save a decision, so nothing
// carries over (CarryOver fails closed without one).
func (s *Store) Carries() CarryStore {
	if s == nil {
		return nil
	}
	st, _ := s.backend().(CarryStore)
	return st
}

// A kind's approval after a new commit (#1235; docs/design/kinds/README.md,
// "Approving"): a kind of reviewer is asked again only when one of its own
// files changed since it approved. Unlike the general reviewer's carry-over
// above, it needs no switch and allows new commits: what decides is the list
// of files changed between the approved commit and the head. It never stands
// in for the general reviewer.

// KindMove is what changed between an approved commit and a new head.
type KindMove struct {
	// Builds is true when the new head builds on the approved commit.
	Builds bool
	// Files are the files changed between them, both names of a renamed
	// one; Whole is false when some may be missing.
	Files []string
	Whole bool
	// Saved is when it was read.
	Saved time.Time
}

// Known reports whether m tells every file changed since the approval:
// only then may a kind's approval stay.
func (m KindMove) Known() bool { return m.Builds && m.Whole }

// KindMoveAsk names one approved commit and one new head of a pull request.
type KindMoveAsk struct {
	Repo           string
	PR             int
	Approved, Head string
}

// KindStore keeps what a kind's approval needs to stay after a new commit
// (the server's database).
type KindStore interface {
	// NewestKindApproved is the newest commit other than head that kind
	// approved on base (NewestOfKind).
	NewestKindApproved(ctx context.Context, repo string, pr int, base, head, kind string, now time.Time) (sha string, ok bool, err error)
	// KindMove returns what was saved for ask; ok is false when nothing was.
	KindMove(ctx context.Context, ask KindMoveAsk) (m KindMove, ok bool, err error)
	// SaveKindMove saves m for ask, unless one is saved already.
	SaveKindMove(ctx context.Context, ask KindMoveAsk, m KindMove) error
	// KindVersion is the version of its kind a was given for, "" when none
	// was saved.
	KindVersion(ctx context.Context, a Approval) (string, error)
	// SaveKindVersion saves version for a.
	SaveKindVersion(ctx context.Context, a Approval, version string) error
}

// Kinds is where what a kind's approval needs to stay is saved: the
// approvals' database when it keeps it (UseBackend with a KindStore), else
// nil: then no kind's approval stays after a new commit.
func (s *Store) Kinds() KindStore {
	if s == nil {
		return nil
	}
	st, _ := s.backend().(KindStore)
	return st
}

// NewestOfKind is NewestOf for the approvals given as kind, one that isn't
// the general reviewer: for "" there is never one.
func NewestOfKind(list []Approval, base, head, kind string, now time.Time) (sha string, ok bool) {
	if SameKind(kind, "") {
		return "", false
	}
	return newestOf(OfKind(list, kind), base, head, now)
}

// KindMoved is what changed between ask's two commits: what was saved, or
// else read once and saved. Commits not named by their full SHA, the same
// commit twice, and approvals with nowhere to save give a move that isn't
// Known, with no read. After a read that failed, the pair waits as a
// carry-over's does (Store.CarryOver): meanwhile the move isn't Known.
func (s *Store) KindMoved(ctx context.Context, ask KindMoveAsk, read func(ctx context.Context) (KindMove, error), now time.Time) (KindMove, error) {
	st := s.Kinds()
	if st == nil || ask.Approved == ask.Head || !mergequeue.FullSHA(ask.Approved) || !mergequeue.FullSHA(ask.Head) {
		return KindMove{}, nil
	}
	if m, ok, err := st.KindMove(ctx, ask); err != nil {
		return KindMove{}, err
	} else if ok {
		return m, nil
	}
	// A carry-over's wait always names a base branch, so the two never
	// share one.
	wait := CarryAsk{Repo: ask.Repo, PR: ask.PR, Approved: ask.Approved, Head: ask.Head}
	if storeWaits.waiting(s, wait, now) {
		return KindMove{}, nil
	}
	m, err := read(ctx)
	if err == nil {
		m.Saved = now
		if !m.Known() {
			m.Files = nil
		}
		err = st.SaveKindMove(ctx, ask, m)
	}
	if err != nil {
		if ctx.Err() == nil {
			storeWaits.failed(s, wait, now)
		}
		return KindMove{}, err
	}
	storeWaits.done(s, wait)
	return m, nil
}
