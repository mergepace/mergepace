package web

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/store"
)

// "What its agent read" on a pull request's page
// (docs/design/mustread/README.md, "What a person sees"). While the lines
// of its last check are kept in memory, the page shows those. After a
// restart, and once it has merged, none are: the page then lists the saved
// receipts of its task (store.ReferenceReceipt). A receipt shows only that
// a text was received, so nothing here says that one is missing: only a
// check says that.
//
// The page never waits for another service. Which documents it may name
// depends on facts about the repository (its ID, its owner, whether it is
// private) that are kept from earlier reads. While they aren't, one read
// behind the page gets them, and the page asks again.

// factsAgain is how long after a read behind a page the next may start, so
// a page left open while the code host is down doesn't ask it over and over.
const factsAgain = time.Minute

// factRead is a repository's last read behind a page (factsBehind).
type factRead struct {
	at      time.Time
	running bool
}

// whatWasRead are the lines of "What its agent read" for pull request pr of
// task: its last check's, or else its saved receipts'. reading is true
// while the facts they depend on are being read behind the page.
func whatWasRead(ctx context.Context, s *Server, repo, task string, pr int) (lines []string, reading bool) {
	if kept := mustReadOn(s, repo, pr); len(kept) > 0 || task == "" {
		return kept, false
	}
	st, ok := s.Launch.Store.(MustReadReceiptStore)
	if !ok {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, whyReadWait)
	defer cancel()
	got, err := st.ReferenceReceipts(ctx, repo, mustReadUsedBy(task))
	if err != nil {
		s.Log.Warn("task page: reading what its agent received", "repo", repo, "task", task, "err", err)
		return nil, false
	}
	if len(got) == 0 {
		return nil, false
	}
	refs, known := keptRefs(ctx, s, repo)
	db, _ := s.Launch.Store.(MustReadStore)
	m := mustReader{db: db, log: s.Log, now: s.Now}
	cands, _ := m.cands(ctx, repo, mustReadUsedBy(task), refs)
	lines = receiptLines(cands, refs, got)
	return lines, !known && factsBehind(s, repo)
}

// receiptLines is one "✓ Read:" line for each of cands (the must-read
// references in force) that got has a receipt of, higher levels first, as
// a check lists them. A reference received at more than one version shows
// the one its task keeps, or else the newest it received.
func receiptLines(cands []mustReadCand, refs []servedRef, got []store.ReferenceReceipt) []string {
	versions := map[int64][]string{}
	for _, r := range got {
		versions[r.ReferenceID] = append(versions[r.ReferenceID], r.Version)
	}
	skill := map[int64]bool{}
	for _, r := range refs {
		skill[r.out.ID] = r.ref.IsSkill()
	}
	cands = slices.Clone(cands)
	slices.SortStableFunc(cands, func(a, b mustReadCand) int {
		return cmp.Or(cmp.Compare(a.ref.Level, b.ref.Level), strings.Compare(a.ref.Name, b.ref.Name), strings.Compare(a.ref.ID, b.ref.ID))
	})
	var out []string
	for _, c := range cands {
		vs := versions[c.id]
		if len(vs) == 0 {
			continue
		}
		line := &mustReadLine{Version: vs[len(vs)-1]}
		if slices.Contains(vs, c.ref.Version) {
			line.Version, line.Part = c.ref.Version, cutWhenRead(skill[c.id], c.text)
		}
		out = append(out, mustReadLineText(principleResult{
			Rule: agentrules.Rule{Title: c.title}, Result: principles.Result{Outcome: principles.Pass}, MustRead: line,
		}))
	}
	return out
}

// keptRefs are the references in force for repo (servedWhen) from what is
// saved and kept alone: the code host is never read. known is false while
// the repository's own facts aren't kept: then only what needs none of them
// is listed (fail closed).
func keptRefs(ctx context.Context, s *Server, repo string) (refs []servedRef, known bool) {
	ctx = keptIDsOnly(ctx)
	repo = strings.ToLower(strings.TrimSpace(repo))
	q := s.queue()
	q.mu.Lock()
	v, found := q.visible[repo]
	q.mu.Unlock()
	found = found && s.Now().Sub(v.at) < visibilityTTL
	owner := func() (int64, bool) { return v.ownerID, found && v.ownerID > 0 }
	private := func() (bool, bool) { return v.private, found }
	refs, _ = servedWhen(ctx, s, repo, owner, private, s.referenceLevels(ctx, repo, owner))
	rid := s.readRepoID(ctx, repo)
	return refs, found && v.ownerID > 0 && (!rid.byID || rid.id != "")
}

// factsBehind reads, behind the page, what keptRefs needs of repo from the
// code host, one read at a time for each repository and at most one each
// factsAgain, and says whether one is running now. A repository on another
// code host has no such read: what isn't public is never served for it.
func factsBehind(s *Server, repo string) bool {
	if s.GitHub == nil || s.RepoIDs == nil || hostInfo(s.Router, repo) != nil {
		return false
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	now := s.Now()
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	last, ok := q.factReads[repo]
	if last.running || ok && now.Sub(last.at) < factsAgain {
		return last.running
	}
	if q.factReads == nil || !ok && len(q.factReads) >= visibilityMost {
		q.factReads = map[string]factRead{}
	}
	q.factReads[repo] = factRead{at: now, running: true}
	s.goBackground("task page: the repository's facts", func() {
		defer func() {
			q.mu.Lock()
			q.factReads[repo] = factRead{at: s.Now()}
			q.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), pageWait(levelsReadWait))
		defer cancel()
		refsInForce(ctx, s, repo)
		s.repoVisibilityOf(ctx, repo, true) // also when no reference asked for the owner
	})
	return true
}
