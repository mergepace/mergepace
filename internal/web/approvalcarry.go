package web

import (
	"context"
	"slices"
	"strings"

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
	if s.Approvals.Carries() == nil || sourceElsewhere(s.Router, repo) != nil { // how a head moved is read from the main host
		return "", false
	}
	approved, found, err := s.Approvals.NewestApproved(ctx, repo, pr, c.base, head)
	if err != nil || !found {
		if err != nil {
			s.Log.Warn("approval carry-over: couldn't read the pull request's approved heads; a reviewer looks at the new head", "repo", repo, "pr", pr, "err", err)
		}
		return "", false
	}
	host := s.revertHost()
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
