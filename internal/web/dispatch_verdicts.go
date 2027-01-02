package web

// Change requests and review verdicts for the dispatch decision (split from dispatch.go).

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
)

// changeRequest says whether changes are asked on p's current head, read
// as the merge decision reads them (changesAsked, #2400), per person and
// with reviews and comments apart. A verdict is a review (approved, changes
// requested or dismissed) or a comment with the line "Review on <head>:
// Approve" or one that asks for changes (asksChanges: "Review on <head>:
// Request changes", or with one word before "review"); a verdict on an older
// head doesn't count. Reviews: each person's newest verdict counts, so a
// request stands until its author's own newer review, or their own later
// unedited "Approve" comment (approvedLater), withdraws it; someone else's
// approval never lifts it. Comments count per person too (commentVerdict,
// #37): a writer's request stands until its author's own later "Approve"
// comment, whatever the reviews or anyone else's comments say.
// A comment counts only when its author may write to the repository
// (looked up, see mayWrite) and isn't a bot; the pull request's author's
// and the agent accounts' comments are checked first (see mayHaveWritten);
// an edited verdict comment asks for nothing (its text can't be trusted),
// so it only withdraws its own author's request. The answer's
// Writer says whether the request also holds the head from reviewers: a
// review asking holds only when its author may write (looked up); one from
// an account that can't write still starts a builder while it is the
// newest verdict on the head. The newest request that holds is the one
// named.
//
// Reviews and comments are read again only when the pull request's head or
// update time changed (a new review or comment updates it), or the read is
// older than dispatchSeenFor (the update time can lag a new comment). So a
// cached answer stays until then: a permission removed or a comment deleted
// afterwards isn't seen until the head or update time changes (the same as
// for reviews). Nothing is kept when a read fails, or when the permission
// lookups ran out before a comment could be checked: then the answer kept
// for the same head is used, or none, and the next run reads again. With
// 1,000 comments or more the newest can't be read, so there is no change
// request. An outsider's request for changes that couldn't be looked up
// holds the head (fail closed, #2326) and is kept, for dispatchCappedFor
// only, so the outsider is looked up soon; when nothing else asks, the
// hold starts no builder (unchecked). Outsiders found not to write are kept
// for the head (reviewSeen.cleared), so a head with more outsiders' requests
// than one run can look up gets through them over a few readings; each
// answer stands only while nobody writes on the pull request and for
// dispatchSeenFor at most, as a kept reading would.
func (s *Server) changeRequest(ctx context.Context, repo string, p codehost.Change, writers *writerChecks) (*dispatch.ChangeRequest, bool, error) {
	key := checkKey(repo, p.Number)
	q := s.queue()
	q.mu.Lock()
	prev, cached := q.dispatch.seen.get(key)
	q.mu.Unlock()
	life := dispatchSeenFor
	if prev.capped {
		life = dispatchCappedFor
	}
	if cached && prev.head == p.HeadSHA && prev.updated.Equal(p.Updated) && s.Now().Sub(prev.read) < life {
		return prev.change, prev.unchecked, nil
	}
	reader, _ := s.Router.SrcOf(repo).(reviewReader)
	if reader == nil {
		return nil, false, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	reviews, err := reader.ChangeReviews(ctx, owner, name, p.Number)
	if err != nil {
		return nil, false, err
	}
	// A request on an earlier head still holds while the head only merged
	// the base branch in since (#1996), read as the merge decision reads it.
	fold := askFoldOf(s, repo, p.Number, p.HeadSHA, keptCarryFrom(s, repo, p))
	reviews = fold.reviews(ctx, reviews, true)
	askers, newestAt := reviewAskers(reviews, p.HeadSHA)
	var asker codehost.Review // the newest asking review, for commentVerdict
	if len(askers) > 0 {
		asker = askers[0]
	}
	// Outsiders already found not to write on this head: their answer
	// stands for a while, and the next lookups go to the others first
	// (#2326).
	cleared := map[string]time.Time{}
	if cached && prev.head == p.HeadSHA {
		for l, at := range prev.cleared {
			if s.Now().Sub(at) < dispatchOutsidersKeptFor {
				cleared[l] = at
			}
		}
	}
	cv, unread, comments, read, err := s.commentVerdict(ctx, owner, name, p, asker, writers, cleared, fold)
	if err != nil {
		return nil, false, err
	}
	// The follow-ups of the verdict comments just read, from accounts
	// found to have write access (#2403).
	s.collectFollowUps(ctx, repo, p.Number, followUpsFromComments, commentFollowUps(comments, writers))
	// And their blocking findings, for the repeated findings suggestion
	// (#868).
	s.collectFindings(ctx, repo, p.Number, comments, writers)
	// commentsTooMany: the newest comments may be missing, so no comment
	// verdict counts (commentVerdict found none); the reviews don't depend
	// on the comment list, so their verdict stands.
	// The comment verdicts and the reviews count apart, as in the merge
	// decision (#2400): a review never lifts a request made by comment
	// (commentVerdict reads the comments alone), and a comment lifts a
	// review's request only when its own author approves after it
	// (approvedLater). commentVerdict only counts writers' requests.
	cvHolds := cv.found && cv.changes
	var v verdict
	if cvHolds {
		v = cv
		v.writer = true
		// Only its own author lifts it (#37): a reviewer Mergepace starts
		// posts the Approve line as the agents' account, so that helps
		// only for a request that account wrote; anyone else's is like
		// a person's review (ByReview), and no reviewer is started for it.
		v.review = writers.mayHaveWritten(codehost.Note{Login: cv.by}, p.AuthorLogin) != writerOwn
	}
	// A request from an account that can't write holds nothing, and starts
	// a builder only while it is the newest verdict on the head, as before
	// (#845): a writer's newer verdict ends that, so such an account can't
	// keep builders starting.
	newest := len(askers) > 0 && askers[0].At.Equal(newestAt) && !(cv.found && cv.at.After(askers[0].At))
	// People's requests are looked up first, newest first, and outsiders'
	// (writerOutsider) last, within their own lookups, as the merge
	// decision checks them: outsiders' reviews, which anyone can leave on
	// a public repository, can't use up the lookups people's requests
	// need, here or on other pull requests (#2400). Outsiders found not to
	// write on this head are kept (cleared), as for comments (#2326): those
	// never looked up come first, then the oldest answers.
	type ask struct {
		r   codehost.Review
		k   writerKind
		at  time.Time // when found not to write (cleared); zero if never
		top bool      // the newest asking review
	}
	var people, fresh, again []ask
	for i, r := range askers {
		k := writers.mayHaveWritten(codehost.Note{Login: r.Login, Standing: r.Standing}, p.AuthorLogin)
		a := ask{r: r, k: k, top: i == 0}
		if k != writerOutsider {
			people = append(people, a)
			continue
		}
		at, ok := cleared[strings.ToLower(r.Login)]
		switch {
		case !ok:
			fresh = append(fresh, a)
		case s.Now().Sub(at) < dispatchSeenFor && !p.Updated.After(at) && !r.At.After(at):
			// Found not to write a little earlier, and nobody has
			// written on the pull request since: the answer stands.
			if a.top && newest && !cvHolds {
				v = verdict{found: true, changes: true, review: true, id: reviewID(r.Login, r.At), at: r.At, by: r.Login}
			}
		default:
			a.at = at
			again = append(again, a)
		}
	}
	slices.SortStableFunc(again, func(x, y ask) int { return x.at.Compare(y.at) })
	ranOut := false
	outID := ""           // the review whose author's lookup ran out
	var reviewOut verdict // the newest outsider's request whose lookup ran out
	for _, a := range slices.Concat(people, fresh, again) {
		r := a.r
		if cvHolds && !r.At.After(cv.at) {
			continue // the comment's request is newer and holds
		}
		// A review asking for changes starts a builder whoever wrote it;
		// it holds the head from reviewers only when its author may write
		// (#845), and one that doesn't never lifts an older writer's
		// request. Lookups that ran out: not known this run, so nothing
		// is kept and the next run looks again; the older requests are
		// still read, as the merge decision does, since their authors
		// may be known already.
		ok, out, err := s.reviewerMayWrite(ctx, owner, name, r, a.k, writers)
		if err != nil {
			return nil, false, err
		}
		if ok && approvedLater(comments, r, p.HeadSHA) {
			continue // the writer approved by comment since: withdrawn
		}
		if ok {
			v = verdict{found: true, changes: true, writer: true, review: true, id: reviewID(r.Login, r.At), at: r.At, by: r.Login}
			break
		}
		if !v.found && a.top && newest {
			v = verdict{found: true, changes: true, review: true, id: reviewID(r.Login, r.At), at: r.At, by: r.Login}
		}
		switch {
		case out && a.k == writerOutsider:
			// An outsider may be a writer (#524): unread counts as the
			// strictest, as for their comments (#2046).
			if !reviewOut.found || r.At.After(reviewOut.at) {
				reviewOut = verdict{found: true, changes: true, review: true, id: reviewID(r.Login, r.At), at: r.At, by: r.Login}
			}
		case out:
			if outID == "" {
				ranOut = !cvHolds
				outID = reviewID(r.Login, r.At)
			}
		case a.k == writerOutsider:
			if _, kept := cleared[strings.ToLower(r.Login)]; kept || len(cleared) < dispatchOutsidersKept {
				cleared[strings.ToLower(r.Login)] = s.Now()
			}
		}
	}
	if read == commentsUnchecked && !v.writer {
		// Don't decide from part of the comments: keep the last answer
		// for this head, or none, and finish next run. A writer's review
		// request found above holds whatever the unchecked comments say
		// (only its own author's approval lifts it, and approvedLater
		// needs no lookup), so it is answered below, held (fail closed),
		// and kept only briefly (capped).
		if cached && prev.head == p.HeadSHA {
			return prev.change, prev.unchecked, nil
		}
		return nil, false, nil
	}
	var change *dispatch.ChangeRequest
	full := read == commentsTooMany
	if v.found {
		task, err := s.prTask(ctx, owner, name, p)
		if err != nil {
			return nil, false, err
		}
		change = &dispatch.ChangeRequest{PR: p.Number, ReviewID: v.id, ReviewAt: v.at, Task: task, Writer: v.writer, ByReview: v.review,
			AnsweredAt: builderAnswer(comments, p, v.at, writers)}
	}
	unchecked := false
	// Kept only for dispatchCappedFor when part of what was read couldn't
	// be looked up: an outsider's request (comment or review), or the
	// comments, under a writer's review request that holds anyway.
	capped := read == commentsOutsidersUnchecked || read == commentsUnchecked || reviewOut.found
	if read != commentsOutsidersUnchecked || (reviewOut.found && reviewOut.at.After(unread.at)) {
		unread = reviewOut // the newest outsider's request that couldn't be looked up
	}
	if capped && (change == nil || !change.Writer || ranOut) {
		// An outsider's newer request for changes (unread) couldn't be
		// looked up, and nothing known holds the head: it may be a
		// writer's (#524), and an unread value counts as the strictest,
		// so the head is held (#2326). A review that asks keeps
		// starting its builder; the last answer for this head that
		// asked stands; with neither, the hold starts no builder for a
		// request nobody could check (unchecked). The reading is kept
		// for the head, so it isn't read again on every run, but only
		// for dispatchCappedFor: the next read, while the readings that
		// used up the lookups are still kept, looks the outsider up.
		switch {
		case change != nil:
			c := *change
			c.Writer = true
			change = &c
		case cached && prev.head == p.HeadSHA && prev.change != nil && prev.change.Writer:
			// Only an earlier answer that held: one that didn't (a
			// non-writer's review) would leave the head unheld.
			change, unchecked = prev.change, prev.unchecked
		default:
			// Comment or review, not known: no reviewer is started to
			// post the Approve line for it (ByReview).
			change, unchecked = &dispatch.ChangeRequest{PR: p.Number, ReviewID: unread.id, ReviewAt: unread.at, Writer: true, ByReview: true}, true
		}
		ranOut = false
	}
	if ranOut {
		// Keep the last answer for this head when it is about the request
		// found this run, or about the review whose lookup ran out: that
		// one isn't known this run, so it isn't dropped either.
		if cached && prev.head == p.HeadSHA && prev.change != nil &&
			((change != nil && prev.change.ReviewID == change.ReviewID) || prev.change.ReviewID == outID) {
			return prev.change, prev.unchecked, nil
		}
		return change, false, nil
	}
	s.keepChangeRead(repo, p, prev, cached, reviewSeen{head: p.HeadSHA, updated: p.Updated, read: s.Now(), change: change, full: full, unchecked: unchecked,
		capped: capped, cleared: keptCleared(cleared)})
	return change, unchecked, nil
}

// reviewAskers reads reviews (oldest first) as the merge decision reads
// each person's latest review (#2400): each person's newest review verdict
// on head counts, so a request holds until the same person's newer verdict
// withdraws it, and someone else's approval, a writer's or not, never lifts
// it. askers are the requests that stand, newest first; newestAt is when
// the newest review verdict on head was given, anyone's.
func reviewAskers(reviews []codehost.Review, head string) (askers []codehost.Review, newestAt time.Time) {
	seenBy := map[string]bool{}
	for i := len(reviews) - 1; i >= 0; i-- {
		r := reviews[i]
		if st := r.Verdict; st == codehost.Comment || st == codehost.Pending || st == codehost.VerdictUnknown || r.SHA != head {
			continue
		}
		if newestAt.IsZero() {
			newestAt = r.At
		}
		l := strings.ToLower(r.Login)
		if seenBy[l] {
			continue // an older verdict of theirs: their newest stands
		}
		seenBy[l] = true
		if r.Verdict == codehost.RequestChanges {
			askers = append(askers, r)
		}
	}
	return askers, newestAt
}

// keepChangeRead keeps r, changeRequest's reading of p (prev, when cached,
// the one it replaces), and re-runs p's check when the reading holds the
// head (changesHeld) and the last one didn't, or the other way round: the
// check's "On hold" line follows only when the check runs again.
func (s *Server) keepChangeRead(repo string, p codehost.Change, prev reviewSeen, cached bool, r reviewSeen) {
	q := s.queue()
	q.mu.Lock()
	q.dispatch.seen.put(checkKey(repo, p.Number), r)
	q.mu.Unlock()
	wasHeld := cached && prev.head == p.HeadSHA && prev.change != nil && prev.change.Writer
	if nowHeld := r.change != nil && r.change.Writer; nowHeld != wasHeld {
		s.recheckHold(repo, p.Number)
	}
}

// keptCleared is cleared for reviewSeen: nil when empty, so a head with no
// outsiders keeps nothing.
func keptCleared(cleared map[string]time.Time) map[string]time.Time {
	if len(cleared) == 0 {
		return nil
	}
	return cleared
}

// verdict is one review verdict on a pull request's head.
type verdict struct {
	found   bool
	changes bool // asks for changes (else approves or dismisses)
	writer  bool // its author is known to have write access
	// review: a review on the code host, which only its author's newer
	// review lifts, or a verdict comment from an account other than the
	// agents' (#37); false for a verdict comment (`Review on <head>:
	// Request changes`) from the agents' account, which the Approve line a
	// reviewer Mergepace starts posts lifts (#2739).
	review bool
	id     string
	at     time.Time
	by     string // its author's login
}

// reviewerMayWrite looks up whether r's author, of kind k
// (writerChecks.mayHaveWritten), may write to the repository, within the
// run's lookups (writerChecks): an outsider's within the outsiders' own
// (dispatchOutsiderChecks), anyone else's within the listed people's, as
// before. A bot never counts here.
func (s *Server) reviewerMayWrite(ctx context.Context, owner, name string, r codehost.Review, k writerKind, writers *writerChecks) (ok, ranOut bool, err error) {
	reader, _ := s.Router.SrcOf(owner + "/" + name).(commentReader)
	login := r.Login
	if reader == nil || login == "" || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return false, false, nil
	}
	var c codehost.Note
	c.Login = login
	if k != writerOutsider {
		k = writerListed
	}
	return writers.mayWrite(ctx, reader, owner, name, c, k)
}

// commentsRead says how far commentVerdict got.
type commentsRead int

const (
	commentsChecked   commentsRead = iota // every comment that could win was checked
	commentsUnchecked                     // the permission lookups ran out first
	commentsTooMany                       // the list is full, so the newest comments are missing
	// commentsOutsidersUnchecked: every comment but an outsider's request
	// for changes was checked; the lookups ran out before one newer than
	// the verdict found (#2046).
	commentsOutsidersUnchecked
)

// commentsMax is the most comments the git host's PullComments returns
// (oldest first); a list this long may be missing the newest.
const commentsMax = 1000

// commentVerdict is the review verdict written as a comment on p's current
// head that counts, read from the comments alone: a review, whoever gave
// it and whenever, never lifts a request made by comment, as in the merge
// decision (commentAskingFirst, #2400). Each account's newest verdict
// comment counts (standingAsks, the rule the merge decision shares, #37): a
// request stands until the same account writes "Review on <head>: Approve"
// (or an edited verdict, which asks for nothing), so someone else's
// approval never lifts it.
//
// First it finds the newest verdict by a writer, as it always has: it
// looks verdicts up newest first, in passes, each only for comments newer
// than the verdict found so far (by its place in the list, not its time: of
// two verdicts written in the same second, the one GitHub lists later is
// the newer): the pull request's author and the agent accounts (#776),
// then listed people and contributors, then an association not sent or not
// known (#2326), so each can't run out of lookups before the earlier ones
// are checked. When a pass runs out of lookups, the later passes still read
// the comments newer than the one it couldn't look up: a writer's unedited
// request found there is the newest verdict and holds; anything else gives
// commentsUnchecked. A request found holds (best). An approval found
// doesn't hold, and is best still: a writer spoke after the reviews older
// than it, so one from an account that can't write starts no builder
// (#845). Then, with no request found, the other requests that stand are
// looked up (standingWriterAsk), in the same passes: the first a writer
// wrote holds; a lookup that ran out with none found gives
// commentsUnchecked.
//
// Outsiders' (writerOutsider) requests that stand are looked up last (a
// writer can show as an outsider, #524; their approvals need no lookup,
// #2046), unless the head is already held by the newest review (asker):
// its author didn't approve by comment since (approvedLater) and may
// write. When an outsider's request can't be looked up there
// (commentsOutsidersUnchecked), unread is it. cleared holds the outsiders
// already found not to write on this head (lower-case login → when). Such
// an answer stands without a lookup only while it is younger than
// dispatchSeenFor and neither the outsider nor anyone else has written on
// the pull request since (its update time and their newest request are no
// later than the lookup), as a kept reading would. Otherwise they are
// looked up again, after the outsiders never looked up, oldest answer
// first, and a lookup that runs out holds the head as for any outsider.
// Each outsider found not to write is added or renewed (up to
// dispatchOutsidersKept), so the next reading looks up the others (#2326).
// When more than one outsider may write, the first one found holds the head.
// The comments are read through fold (askFold.notes, #1996): a request on an
// earlier head that still holds reads as written on the head.
func (s *Server) commentVerdict(ctx context.Context, owner, name string, p codehost.Change, asker codehost.Review, writers *writerChecks, cleared map[string]time.Time, fold *askFold) (best, unread verdict, comments []codehost.Note, read commentsRead, err error) {
	reader, _ := s.Router.SrcOf(owner + "/" + name).(commentReader)
	if reader == nil {
		return verdict{}, verdict{}, nil, commentsChecked, nil
	}
	comments, err = reader.ChangeNotes(ctx, owner, name, p.Number)
	if err != nil {
		return verdict{}, verdict{}, nil, commentsChecked, err
	}
	if len(comments) >= commentsMax {
		return verdict{}, verdict{}, nil, commentsTooMany, nil
	}
	comments = fold.notes(ctx, comments)
	approve := "Review on " + p.HeadSHA + ": Approve"
	passes := []func(writerKind) bool{
		func(k writerKind) bool { return k == writerOwn },
		func(k writerKind) bool { return k == writerListed || k == writerContributor },
		func(k writerKind) bool { return k == writerUnknown },
	}
	stop := -1 // the place of the verdict found so far: older ones can't win
	// ranOutAt is the place of the comment an earlier pass couldn't look
	// up: the later passes still read the comments newer than it, since
	// a verdict found there is newer than everything left unchecked.
	ranOutAt := -1
	for pass, in := range passes {
		for i := len(comments) - 1; i > max(stop, ranOutAt); i-- {
			c := comments[i]
			k := writers.mayHaveWritten(c, p.AuthorLogin)
			if !in(k) {
				continue
			}
			asks := asksChanges(c.Body, p.HeadSHA, !c.Unedited)
			if !asks && !hasLine(c.Body, approve) {
				continue
			}
			ok, ranOut, err := writers.mayWrite(ctx, reader, owner, name, c, k)
			if err != nil {
				return verdict{}, verdict{}, nil, commentsChecked, err
			}
			if ranOut {
				if pass == len(passes)-1 && best.changes {
					// A writer's request found stands: a newer verdict
					// that couldn't be looked up may lift it, so it holds
					// (fail closed), and the next read looks again.
					return best, verdict{}, comments, commentsChecked, nil
				}
				if pass < len(passes)-1 {
					// The later passes still read what is newer than
					// this comment: a writer's request there holds.
					ranOutAt = i
					break
				}
				return verdict{}, verdict{}, comments, commentsUnchecked, nil
			}
			if !ok {
				continue
			}
			best = verdict{found: true, changes: asks, id: reviewID(c.Login, c.At), at: c.At, by: c.Login}
			// An edited comment may have been changed by someone else
			// with write access, so it proves nothing: it clears, never
			// asks.
			if !c.Unedited {
				best.changes = false
			}
			stop = i
			break
		}
		if ranOutAt >= 0 && stop > ranOutAt {
			// Found newer than the comment that couldn't be looked up: a
			// writer's request holds; anything else could be lifted or
			// replaced by what is unchecked, so it doesn't count.
			if best.changes {
				return best, verdict{}, comments, commentsChecked, nil
			}
			return verdict{}, verdict{}, comments, commentsUnchecked, nil
		}
	}
	if ranOutAt >= 0 {
		return verdict{}, verdict{}, comments, commentsUnchecked, nil
	}
	// The newest writer's verdict asks for nothing: each account's newest
	// verdict counts (#37), so another writer's request that still stands
	// holds the head. Only those are looked up, in the same passes.
	if best.changes {
		return best, verdict{}, comments, commentsChecked, nil
	}
	standing := standingAsks(comments, p.HeadSHA)
	held, err := standingWriterAsk(ctx, reader, owner, name, p, comments, standing, passes, writers)
	if err != nil {
		return verdict{}, verdict{}, nil, commentsChecked, err
	}
	switch {
	case held.found && held.changes:
		return held, verdict{}, comments, commentsChecked, nil
	case held.found:
		// A request that stands couldn't be looked up: it may be a
		// writer's, so the answer can't be told this run.
		return verdict{}, verdict{}, comments, commentsUnchecked, nil
	}
	reviewerWrites := func(r codehost.Review, k writerKind) (bool, error) {
		ok, _, err := s.reviewerMayWrite(ctx, owner, name, r, k, writers)
		return ok, err
	}
	return outsiderAsks(ctx, reader, owner, name, p, comments, standing, best, asker, writers, cleared, s.Now(), reviewerWrites)
}

// standingWriterAsk looks up, in passes (commentVerdict's), the authors of
// the requests that stand (standing, newest first): the first a writer
// wrote holds (found and changes). found without changes: a lookup ran
// out before any writer's request was found, so it can't tell.
func standingWriterAsk(ctx context.Context, reader commentReader, owner, name string, p codehost.Change, comments []codehost.Note, standing []int, passes []func(writerKind) bool, writers *writerChecks) (verdict, error) {
	ranOut := false
	for _, in := range passes {
		for _, i := range standing {
			c := comments[i]
			k := writers.mayHaveWritten(c, p.AuthorLogin)
			if !in(k) {
				continue
			}
			ok, out, err := writers.mayWrite(ctx, reader, owner, name, c, k)
			if err != nil {
				return verdict{}, err
			}
			if ok {
				return commentAsk(c), nil
			}
			ranOut = ranOut || out
		}
	}
	return verdict{found: ranOut}, nil
}

// commentAsk is the verdict of c, a request for changes that holds.
func commentAsk(c codehost.Note) verdict {
	return verdict{found: true, changes: true, id: reviewID(c.Login, c.At), at: c.At, by: c.Login}
}

// outsiderAsks is commentVerdict's last pass: the outsiders' requests that
// stand (standing, newest first), looked up within their own lookups, those
// never looked up first, then those whose answer is too old to stand
// (oldest answer first), so a head with more of them than one run can look
// up gets through them all over a few readings. best is what the earlier
// passes found (no request held). now is the time of the reading;
// reviewerWrites looks up whether the asker may write (reviewerMayWrite).
func outsiderAsks(ctx context.Context, reader commentReader, owner, name string, p codehost.Change, comments []codehost.Note, standing []int, best verdict, asker codehost.Review, writers *writerChecks, cleared map[string]time.Time, now time.Time, reviewerWrites func(codehost.Review, writerKind) (bool, error)) (verdict, verdict, []codehost.Note, commentsRead, error) {
	type ask struct {
		c     codehost.Note
		login string
		at    time.Time // when found not to write (cleared); zero if never
	}
	var fresh, again []ask
	for _, i := range standing {
		c := comments[i]
		if writers.mayHaveWritten(c, p.AuthorLogin) != writerOutsider {
			continue
		}
		login := strings.ToLower(c.Login)
		at, ok := cleared[login]
		switch {
		case !ok:
			fresh = append(fresh, ask{c, login, time.Time{}})
		case now.Sub(at) < dispatchSeenFor && !p.Updated.After(at) && !c.At.After(at):
			// Found not to write a little earlier, and neither they nor
			// anyone else has written on the pull request since: the
			// answer stands as long as a reading of it would (#2326).
		default:
			again = append(again, ask{c, login, at})
		}
	}
	slices.SortStableFunc(again, func(x, y ask) int { return x.at.Compare(y.at) })
	for n, a := range append(fresh, again...) {
		if n == 0 && asker.Login != "" && !approvedLater(comments, asker, p.HeadSHA) {
			// The newest review asks: changeRequest looks its author up
			// anyway, and the answer is kept for the run.
			k := writers.mayHaveWritten(codehost.Note{Login: asker.Login, Standing: asker.Standing}, p.AuthorLogin)
			ok, err := reviewerWrites(asker, k)
			if err != nil {
				return verdict{}, verdict{}, nil, commentsChecked, err
			}
			if ok {
				break
			}
		}
		ok, ranOut, err := writers.mayWrite(ctx, reader, owner, name, a.c, writerOutsider)
		if err != nil {
			return verdict{}, verdict{}, nil, commentsChecked, err
		}
		if ranOut {
			return best, commentAsk(a.c), comments, commentsOutsidersUnchecked, nil
		}
		if ok {
			return commentAsk(a.c), verdict{}, comments, commentsChecked, nil
		}
		if _, kept := cleared[a.login]; cleared != nil && (kept || len(cleared) < dispatchOutsidersKept) {
			cleared[a.login] = now
		}
	}
	return best, verdict{}, comments, commentsChecked, nil
}

// builderAnswer is when p's builder answered the review given at at without
// pushing (dispatch.ChangeRequest.AnsweredAt), from p's comments (oldest
// first): the newest comment after at, leaving out bots and accounts GitHub
// lists as none of the repository's (whose comments never change what
// Mergepace does) and review notes (one naming p's head and a review, such
// as "Reviewing <head>" or "Second review on <head>"), is by p's author or
// an agent account and isn't a builder's refused claim ("Can't claim this
// task yet"). Zero otherwise. Only who wrote it and when count, never what
// it asks: it only starts one more reviewer for the same head.
func builderAnswer(comments []codehost.Note, p codehost.Change, at time.Time, writers *writerChecks) time.Time {
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if !c.At.After(at) {
			break
		}
		k := writers.mayHaveWritten(c, p.AuthorLogin)
		if k == writerNone || k == writerOutsider {
			continue
		}
		if k != writerOwn {
			return time.Time{} // someone else spoke last
		}
		body := strings.ToLower(c.Body)
		if strings.Contains(body, "review") && strings.Contains(body, strings.ToLower(p.HeadSHA)) {
			// A reviewer's note on this head ("Reviewing <head>", "Second
			// review on <head>: Approve") isn't an answer, and doesn't
			// hide the builder's answer before it: the reviewer started
			// to look again after that answer always posts one (#2736).
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(body), "can't claim this task yet") {
			return time.Time{}
		}
		return c.At
	}
	return time.Time{}
}

// reviewID names a review: GitHub's review list as read here has no ID, so
// it is the reviewer and the time, which don't change.
func reviewID(login string, at time.Time) string {
	return login + "@" + at.UTC().Format(time.RFC3339)
}
