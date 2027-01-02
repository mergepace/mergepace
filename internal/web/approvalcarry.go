package web

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Approval carry-over, part 2 (#5062): with merge.approval_carries_over on,
// an approval through Mergepace on a pull request's earlier head counts for
// a new head that only merges the base branch in, when the pull request's
// own changes are the same (part 1's saved fact, approvals.CarryOver).
// Every read of a head's approvals goes through headApprovals, so there is
// one carry check. Everything else about an approval (its key, its
// reviewer's write access and claims, its base) is checked as before by
// whoever counts it, and CI must still pass on the new head: carry-over
// only stands in for a review, and Mergepace still merges only that exact
// commit.

// carryFrom is what a read of a head's approvals needs to look past the
// head. The zero value carries nothing over.
type carryFrom struct {
	// on: merge.approval_carries_over in force for the repository (off
	// when the settings couldn't be read).
	on bool
	// base is the pull request's base branch now, and baseSHA its head as
	// the pull request last saw it: a saved decision read against another
	// base head is unknown (#5110), so a forced push to the base branch
	// whose webhook was missed can't leave a stale "carries" standing.
	base, baseSHA string
	// kind is the kind of reviewer whose approvals are read (#1234): ""
	// for the general reviewer. Only approvals given as that kind are
	// read (approvals.OfKind), so one kind's never counts as another's
	// or as the general reviewer's, and a kind's approvals never carry
	// over here: they have their own way to stay (kindStays, #1235).
	kind string
}

// carryFrom is what ans was decided with, for the reads after it.
func (a mergeAnswer) carryFrom() carryFrom {
	return carryFrom{on: a.carryOn, base: a.base, baseSHA: a.baseSHA}
}

// headApprovals is the one read of the approvals through Mergepace that
// stand for pull request pr's head: those given on head itself, or, when
// none there may count (approvals.Approval.Counts) and carry-over is on
// (from.on), those of the pull request's newest approved head on its base
// branch when head carries that head's approval (carriedOver). from names
// that head when its approvals stand in ("" otherwise): the approvals keep
// their own SHA. An error reading head's own approvals is an error, as
// before; anything about the carry-over that can't be read or told means
// no carry (no error: head's own read was fine, and has none).
//
// Only approvals given as c.kind are read: the general reviewer's when it
// is "", and a kind's own, never carried over, when it isn't.
func (s *Server) headApprovals(ctx context.Context, repo string, pr int, head string, c carryFrom) (list []approvals.Approval, from string, err error) {
	list, err = s.Approvals.Lookup(ctx, repo, pr, head)
	if err != nil {
		return approvals.OfKind(list, c.kind), "", err
	}
	list, from = s.standFor(ctx, repo, pr, head, c, approvals.OfKind(list, c.kind))
	return list, from, nil
}

// standFor is headApprovals once head's own approvals of c.kind (own) are
// read: own, or for the general reviewer, those carried over to head.
func (s *Server) standFor(ctx context.Context, repo string, pr int, head string, c carryFrom, own []approvals.Approval) ([]approvals.Approval, string) {
	if !c.on || c.kind != "" || slices.ContainsFunc(own, approvals.Approval.Counts) {
		return own, ""
	}
	approved, ok := s.carriedOver(ctx, repo, pr, head, c)
	if !ok {
		return own, ""
	}
	carried, err := s.Approvals.Lookup(ctx, repo, pr, approved)
	carried = approvals.OfKind(carried, "")
	if err != nil || len(carried) == 0 {
		return own, ""
	}
	return carried, approved
}

// headApprovalsAll is headApprovals for the general reviewer (c), with the
// approvals every kind of reviewer gave on head itself (#1234), from one
// read of head's approvals: what a kept merge decision compares to tell
// that an approval of any kind came in since (approvedSince).
func (s *Server) headApprovalsAll(ctx context.Context, repo string, pr int, head string, c carryFrom) ([]approvals.Approval, error) {
	own, err := s.Approvals.Lookup(ctx, repo, pr, head)
	if err != nil {
		return nil, err
	}
	c.kind = ""
	list, _ := s.standFor(ctx, repo, pr, head, c, approvals.OfKind(own, ""))
	for _, a := range own {
		if a.Kind != "" {
			list = append(list, a)
		}
	}
	return list, nil
}

// carriedOver is the pull request's newest approved head on c.base, when
// head carries its approval (approvals.Store.CarryOver: from the saved
// decision, or read from the code host once and saved). ok is false
// whenever it can't be told: no approved head, approvals kept in memory (no
// decision can be saved), no code host or one that can't tell how the head
// moved, a base head that isn't known, or a read that fails, and then
// until a short wait has passed (#5291), so a pair the host keeps refusing
// isn't read again (with the repository lookup) on every merge decision.
func (s *Server) carriedOver(ctx context.Context, repo string, pr int, head string, c carryFrom) (approved string, ok bool) {
	if c.base == "" || !mergequeue.FullSHA(head) || !mergequeue.FullSHA(c.baseSHA) {
		return "", false
	}
	if s.Approvals.Carries() == nil {
		return "", false
	}
	approved, found, err := s.Approvals.NewestApproved(ctx, repo, pr, c.base, head)
	if err != nil || !found {
		if err != nil {
			s.Log.Warn("approval carry-over: couldn't read the pull request's approved heads; a reviewer looks at the new head", "repo", repo, "pr", pr, "err", err)
		}
		return "", false
	}
	host := s.hostFor(repo)
	if host == nil {
		return "", false
	}
	if _, can := host.(codehost.HeadMover); can {
		host = repoMover{Host: host, path: repo}
	}
	got, err := s.Approvals.CarryOver(ctx, host, approvals.CarryAsk{
		Repo: repo, RepoID: repo, PR: pr, Approved: approved, Head: head, Base: c.base, BaseHead: c.baseSHA,
	}, s.Now())
	if err != nil {
		s.Log.Warn("approval carry-over: couldn't tell whether the new head only merges the base branch in; a reviewer looks at it", "repo", repo, "pr", pr, "err", err)
		return "", false
	}
	return approved, got.Carries
}

// repoMover is a code host that reads how a head moved by the
// repository's path: the host's stable ID for it is looked up only when
// a head pair is really read, so a saved decision costs no read.
type repoMover struct {
	codehost.Host
	path string
}

// ReadHeadMove looks up the repository's ID, then asks the host.
func (m repoMover) ReadHeadMove(ctx context.Context, _, approved, head, base string) (codehost.HeadMove, error) {
	r, err := m.Host.Repo(ctx, m.path)
	if err != nil {
		return codehost.HeadMove{Approved: approved, Head: head, Base: base}, err
	}
	return m.Host.(codehost.HeadMover).ReadHeadMove(ctx, r.ID, approved, head, base)
}

// carriedText is the one plain line the merge decision and the pull
// request's check run add when an approval carried over from approved.
func carriedText(approved, base string) string {
	if base == "" {
		base = "the base branch"
	}
	return "Approved on " + short(approved) + "; since then only `" + base + "` was merged in."
}

// noteKindVersion saves which version of its kind a, just recorded, was
// given for, so it can stay after a new commit (kindStays). When it can't
// be read or saved, the approval counts as before and the next commit asks
// the kind again.
func (s *Server) noteKindVersion(ctx context.Context, a approvals.Approval) {
	st := s.Approvals.Kinds()
	if st == nil {
		return
	}
	kinds, err := kindReadsOf(ctx, s, a.Repo).kinds(a.Repo)
	if err == nil {
		i := slices.IndexFunc(kinds, func(k reviewkinds.Kind) bool { return approvals.SameKind(k.Name, a.Kind) })
		if i < 0 {
			return
		}
		err = st.SaveKindVersion(ctx, a, kinds[i].Version())
	}
	if err != nil {
		s.Log.Warn("couldn't save which version of its kind an approval was given for; the next commit asks that kind again", "repo", a.Repo, "pr", a.PR, "kind", a.Kind, "err", err)
	}
}

// kindStays is the earlier commit whose approval by kind k still stands on
// pull request pr's head (#1235), "" when there is none: the kind's newest
// approved commit on base, when head builds on it, every file changed
// between the two is known, none of them is one of the kind's
// (reviewkinds.Covers), and counts says that an approval there counts now
// and was given for the kind as it is. Anything that can't be told or read
// asks the kind again.
func (s *Server) kindStays(ctx context.Context, repo string, pr int, base, head string, k reviewkinds.Kind, counts func(sha string, ok func(approvals.Approval) bool) bool) string {
	st := s.Approvals.Kinds()
	if st == nil || base == "" {
		return ""
	}
	unread := func(err error) string {
		s.Log.Warn("couldn't tell whether a kind's approval of an earlier commit stays; that kind is asked again", "repo", repo, "pr", pr, "kind", k.Name, "err", err)
		return ""
	}
	approved, found, err := st.NewestKindApproved(ctx, repo, pr, base, head, k.Name, s.Now())
	if err != nil {
		return unread(err)
	} else if !found {
		return ""
	}
	m, err := s.Approvals.KindMoved(ctx, approvals.KindMoveAsk{Repo: repo, PR: pr, Approved: approved, Head: head}, func(ctx context.Context) (approvals.KindMove, error) {
		owner, name, _ := strings.Cut(repo, "/")
		c, err := pullReads(s, repo).CompareCommits(ctx, owner, name, approved, head)
		return approvals.KindMove{Builds: c.Status == "ahead", Files: c.Files, Whole: c.FilesComplete}, err
	}, s.Now())
	if err != nil {
		return unread(err)
	}
	if !reviewkinds.Covers(k, m.Files, m.Known()) {
		return ""
	}
	same := func(a approvals.Approval) bool {
		v, err := st.KindVersion(ctx, a)
		if err != nil {
			unread(err)
		}
		return err == nil && v == k.Version()
	}
	if !counts(approved, same) {
		return ""
	}
	return approved
}

// Requests for changes over a commit that only merges the base branch in
// (#1996): a request given on an earlier head of the pull request still
// holds on its head while every commit since only merged the base branch
// in and the pull request's own changes are the same, the same fact an
// approval's carry-over reads (approvals.CarryOver), whatever
// merge.approval_carries_over says: holding longer is only stricter. Where
// that can't be read or told, the request holds too (approvals.RequestStays).
// The merge decision and the dispatcher read reviews and comments through
// one askFold, so the merge check, can_merge, Stuck, the merge groups and
// the builder started for the findings agree. Only a pull request with a
// request on an earlier head that still stands there reads anything.

// askFoldMax is the most earlier heads with a request one reading asks
// about, newest first. Older ones past it hold without a read (fail closed).
const askFoldMax = 4

// askHold is what an askFold found for one earlier head: whether its
// requests still hold on the head (holds), and why, in the carry-over's
// words (clean: only the base branch was merged in since).
type askHold struct {
	holds, clean bool
	reason       approvals.CarryReason
}

// askFold is one reading's view of which earlier heads' requests for
// changes still hold on pull request pr's head. Each earlier head is
// asked about once per reading. Not safe for concurrent use.
type askFold struct {
	s    *Server
	repo string
	pr   int
	head string
	c    carryFrom
	held map[string]askHold
	// folded is the requests read as given on the head, by their
	// reviewID, each with the earlier head it was asked on: the hold's
	// words name it (note).
	folded map[string]string
}

// askFoldOf is the askFold for pull request pr's head, whose base branch is
// c.base at c.baseSHA (unknown: every earlier request holds).
func askFoldOf(s *Server, repo string, pr int, head string, c carryFrom) *askFold {
	return &askFold{s: s, repo: repo, pr: pr, head: head, c: c, held: map[string]askHold{}, folded: map[string]string{}}
}

// holdsOn says whether a request for changes on sha, an earlier head,
// still holds on f's head.
func (f *askFold) holdsOn(ctx context.Context, sha string) bool {
	h, done := f.held[sha]
	if !done {
		h = f.read(ctx, sha)
		f.held[sha] = h
	}
	return h.holds
}

// read asks whether the pull request's head only merged the base branch in
// on top of sha (approvals.Store.CarryOver: the saved decision, or one
// read from the code host, saved).
func (f *askFold) read(ctx context.Context, sha string) askHold {
	if len(f.held) >= askFoldMax {
		return askHold{holds: true, reason: approvals.CarryTooLong}
	}
	host := f.s.hostFor(f.repo)
	if host == nil {
		return askHold{holds: true, reason: approvals.CarryHostCantTell}
	}
	if _, can := host.(codehost.HeadMover); can {
		host = repoMover{Host: host, path: f.repo}
	}
	got, err := f.s.Approvals.CarryOver(ctx, host, approvals.CarryAsk{
		Repo: f.repo, RepoID: f.repo, PR: f.pr, Approved: sha, Head: f.head, Base: f.c.base, BaseHead: f.c.baseSHA,
	}, f.s.Now())
	if err != nil {
		f.s.Log.Warn("couldn't tell whether a pull request's new head only merges the base branch in; the request for changes on the earlier head still holds", "repo", f.repo, "pr", f.pr, "err", err)
	}
	return askHold{holds: approvals.RequestStays(got, err), clean: err == nil && got.Carries, reason: got.Reason}
}

// reviews is reviews (oldest first) where the requests for changes that
// still stand on an earlier head (reviewAskers: each person's newest
// verdict on that head asks), when they still hold on f's head, read as
// given on f's head. Nothing else moves: an approval of an earlier head
// never lifts a request on f's head, and never counts as an approval here.
// An earlier head is asked about only when someone's newest verdict review
// asks for changes on it, so a pull request with none costs no read.
func (f *askFold) reviews(ctx context.Context, reviews []codehost.Review) []codehost.Review {
	newest := map[string]codehost.Review{}
	for _, r := range reviews {
		switch r.Verdict {
		case codehost.Approve, codehost.RequestChanges, codehost.Dismissed:
			if r.Login != "" {
				newest[strings.ToLower(r.Login)] = r
			}
		}
	}
	asked := map[string]time.Time{}
	for _, r := range newest {
		if r.Verdict == codehost.RequestChanges && r.SHA != f.head && mergequeue.FullSHA(r.SHA) && r.At.After(asked[r.SHA]) {
			asked[r.SHA] = r.At
		}
	}
	if len(asked) == 0 {
		return reviews
	}
	type key struct {
		login, sha string
		at         time.Time
	}
	move := map[key]bool{}
	for sha, holds := range f.holding(ctx, asked) {
		if !holds {
			continue
		}
		askers, _ := reviewAskers(reviews, sha)
		for _, r := range askers {
			move[key{strings.ToLower(r.Login), r.SHA, r.At}] = true
		}
	}
	if len(move) == 0 {
		return reviews
	}
	out := slices.Clone(reviews)
	for i, r := range out {
		if r.Verdict == codehost.RequestChanges && move[key{strings.ToLower(r.Login), r.SHA, r.At}] {
			f.folded[reviewID(r.Login, r.At)] = r.SHA
			out[i].SHA = f.head
		}
	}
	return out
}

// notes is comments (oldest first) where the requests for changes that
// still stand on an earlier head (standingAsks: "Review on <sha>: Request
// changes" not withdrawn by its author's later verdict on that head), when
// they still hold on f's head, read as written on f's head. Nothing else
// moves, so an earlier head's "Approve" line never lifts a request on f's
// head. Comments that aren't read at all (a full list, commentsMax) are
// left as they are.
func (f *askFold) notes(ctx context.Context, comments []codehost.Note) []codehost.Note {
	if len(comments) >= commentsMax {
		return comments // the readers count none of them (commentsTooMany)
	}
	asked := map[string]time.Time{}
	standing := map[string][]int{}
	for _, c := range comments {
		for _, sha := range fullSHAsIn(c.Body) {
			if sha == f.head || !asksChanges(c.Body, sha, !c.Unedited) {
				continue
			}
			if _, seen := standing[sha]; seen {
				continue
			}
			st := standingAsks(comments, sha)
			standing[sha] = st
			if len(st) > 0 {
				asked[sha] = comments[st[0]].At
			}
		}
	}
	if len(asked) == 0 {
		return comments
	}
	out := slices.Clone(comments)
	moved := false
	for sha, holds := range f.holding(ctx, asked) {
		if !holds {
			continue
		}
		for _, i := range standing[sha] {
			c := out[i]
			f.folded[reviewID(c.Login, c.At)] = sha
			out[i].Body = strings.ReplaceAll(c.Body, sha, f.head)
			moved = true
		}
	}
	if !moved {
		return comments
	}
	return out
}

// holding asks about each earlier head in asked (sha → when the newest
// request on it was made), newest first, so the cap (askFoldMax) leaves the
// oldest unread, and gives those whose requests hold.
func (f *askFold) holding(ctx context.Context, asked map[string]time.Time) map[string]bool {
	shas := make([]string, 0, len(asked))
	for sha := range asked {
		shas = append(shas, sha)
	}
	slices.SortFunc(shas, func(a, b string) int {
		if c := asked[b].Compare(asked[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	hold := map[string]bool{}
	for _, sha := range shas {
		hold[sha] = f.holdsOn(ctx, sha)
	}
	return hold
}

// noteFor is the one plain line a hold adds when the request that holds,
// by login at at, was asked on an earlier head, "" when it wasn't: what
// happened since, so the reason says why a new commit didn't lift it.
func (f *askFold) noteFor(login string, at time.Time) string {
	if f == nil || login == "" {
		return ""
	}
	from, ok := f.folded[reviewID(login, at)]
	if !ok {
		return ""
	}
	return askedEarlierText(from, f.c.base, f.held[from].clean)
}

// askedEarlierText is the line for a request asked on from, an earlier
// head, that still holds: since then only base was merged in (clean), or
// Mergepace can't tell.
func askedEarlierText(from, base string, clean bool) string {
	if base == "" {
		base = "the base branch"
	}
	if clean {
		return "They asked on " + short(from) + ", and since then only `" + base + "` was merged in, so the request still holds."
	}
	return "They asked on " + short(from) + ", and Mergepace can't tell whether the commits since only merged `" + base + "` in, so the request still holds."
}

// fullSHAsIn is every full commit SHA (mergequeue.FullSHA) in body, each
// once, in order.
func fullSHAsIn(body string) []string {
	var out []string
	run := 0
	flush := func(end int) {
		if sha := body[end-run : end]; mergequeue.FullSHA(sha) && !slices.Contains(out, sha) {
			out = append(out, sha)
		}
		run = 0
	}
	for i := 0; i < len(body); i++ {
		if c := body[i]; '0' <= c && c <= '9' || 'a' <= c && c <= 'f' {
			run++
			continue
		}
		if run > 0 {
			flush(i)
		}
	}
	if run > 0 {
		flush(len(body))
	}
	return out
}

// changesAskedEarlierWords is changesAskedWords' why for a request by by
// ("" when not known) asked on an earlier head that still holds, with
// note (askFold.noteFor) saying why a new commit didn't lift it.
func changesAskedEarlierWords(by, note string) string {
	if by == "" {
		by = "A reviewer"
	}
	return by + " asked for changes: the builder pushes a fix first. " + note
}

// keptCarryFrom is the base branch and its head for the dispatcher's
// reading of p (#1996): from the merge decision kept for p's head, which
// read them from the pull request; without one, p's base with its head
// unknown, so a request on an earlier head holds until a decision is kept.
func keptCarryFrom(s *Server, repo string, p codehost.Change) carryFrom {
	if ans, _, ok := s.keptDecision(repo, p.Number); ok && ans.Head == p.HeadSHA && ans.base != "" {
		return carryFrom{base: ans.base, baseSHA: ans.baseSHA}
	}
	return carryFrom{base: p.Base}
}

// changesAskedSkip is why Mergepace doesn't bring a pull request with
// changes asked up to date itself.
const changesAskedSkip = "changes are asked on it, so its builder pushes a fix first"

// changesAskedKept reports whether changes are asked on pull request pr's
// head, from what is kept (no read): the merge decision kept for that head
// (changesHeld), or else the dispatcher's reading of it. Mergepace's own
// branch updates leave such a pull request alone (#1996): its builder
// fixes what was asked, and an update would only run its tests again.
func changesAskedKept(s *Server, repo string, pr int, head string) bool {
	if ans, _, ok := s.keptDecision(repo, pr); ok && ans.Head == head {
		return s.changesHeld(ans)
	}
	r, ok := s.reviewSeenOn(mergeAnswer{Repo: repo, PR: pr, Head: head})
	return ok && r.change != nil && r.change.Writer
}
