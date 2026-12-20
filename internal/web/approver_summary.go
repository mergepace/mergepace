package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/recovery"
)

// The approver summary in the server (docs/design/recovery/README.md,
// "Other uses of the helper"; #161): for a pull request that waits for a
// person's approval, the repository's helper writes at most five short
// lines from Mergepace's own facts (recovery.ApproverFacts: no title,
// body, comment or diff). It is made once per head: the answer is kept
// for that key, so a page that shows it again, or another run, never asks
// again and spends no second check. It counts against the same monthly
// checks as recovery (askPicks), is plain text a page escapes, and never
// approves or changes a decision. Only the hosted model and an
// organization's own model key are asked; with rules only (or an agent
// helper) there is no summary and nothing is shown.

const (
	// approverMemory bounds how many summaries one server copy keeps.
	approverMemory = 2000
	// approverRetryAfter is how long a head whose helper didn't answer
	// waits before one more try.
	approverRetryAfter = 10 * time.Minute
	// approverTimeout bounds one ask, the helper's answer included.
	approverTimeout = 30 * time.Second
)

// ApproverSummary is a made summary: its lines (plain text, at most
// recovery.MaxSummaryLines) and who suggested them ("the hosted model").
type ApproverSummary struct {
	Lines []string
	By    string
}

// Label is the words shown with the lines.
func (a ApproverSummary) Label() string { return "Suggested by " + a.By }

type approverEntry struct {
	sum  ApproverSummary
	made bool      // the lines are there; false: tried, none
	at   time.Time // when it was tried
	// final: nothing to retry (no helper offered, or an answer that could
	// not be shown); a failed ask is retried after approverRetryAfter.
	final bool
}

// approverMem is the summaries made on this copy, and the keys being made.
type approverMem struct {
	cache  *listcache.LRU[string, approverEntry]
	making map[string]bool
}

// approverMemory is the summaries' memory, made when missing; the caller
// holds recoveryMemory().mu.
func (m *recoveryMem) approverMemory() *approverMem {
	if m.approver == nil {
		m.approver = &approverMem{
			cache:  listcache.NewLRU[string, approverEntry](approverMemory, approverMemory, func(string) string { return "" }),
			making: map[string]bool{},
		}
	}
	return m.approver
}

// approverSummaryKey is the cache key of repo's summary: the pull request and its
// head, so a new push is a new summary.
func approverSummaryKey(repo string, f recovery.ApproverFacts) string {
	return strings.ToLower(repo) + "|" + recovery.ApproverKey(f)
}

// ApproverSummaryKept is the summary already made for f's pull request at
// its head, with no ask and no read of any other service: what a page
// shows first. ok is false when none was made.
func (s *Server) ApproverSummaryKept(repo string, f recovery.ApproverFacts) (ApproverSummary, bool) {
	m := s.recoveryMemory()
	e, ok := recoveryCacheGet(m, func() *listcache.LRU[string, approverEntry] { return m.approverMemory().cache }, approverSummaryKey(repo, f))
	return e.sum, ok && e.made
}

// MakeApproverSummary makes f's summary when none is kept for its head
// and the repository's helper is a model (the hosted model or the
// organization's own key) with checks left this month, then keeps and
// returns it. It asks at most once per head (a helper that didn't answer
// is tried again after approverRetryAfter). It waits for the helper, so it
// is never called on a page's request path: a caller runs it in the
// background (goBackground). ok is false when there is nothing to show.
func (s *Server) MakeApproverSummary(ctx context.Context, repo string, f recovery.ApproverFacts) (ApproverSummary, bool) {
	if f.PR <= 0 || f.Head == "" || s.Recovery.Store == nil || s.Router == nil {
		return ApproverSummary{}, false
	}
	key, now := approverSummaryKey(repo, f), s.Now()
	rm := s.recoveryMemory()
	rm.mu.Lock()
	m := rm.approverMemory()
	if e, ok := m.cache.Get(key); ok && (e.made || e.final || now.Sub(e.at) < approverRetryAfter) {
		rm.mu.Unlock()
		return e.sum, e.made
	}
	if m.making[key] {
		rm.mu.Unlock()
		return ApproverSummary{}, false
	}
	m.making[key] = true
	rm.mu.Unlock()

	e := s.askApprover(ctx, repo, f)
	e.at = now
	rm.mu.Lock()
	delete(m.making, key)
	m.cache.Put(key, e)
	rm.mu.Unlock()
	return e.sum, e.made
}

// askApprover asks the helper once for f's summary.
func (s *Server) askApprover(ctx context.Context, repo string, f recovery.ApproverFacts) approverEntry {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return approverEntry{} // settings unreadable: nothing asked (fail closed), tried again later
	}
	helper, conn := s.recoveryDefault(cfg).RecoveryHelper()
	picks, why := s.recoveryPicks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: a summary has no rules' words
	if len(picks) == 0 {
		return approverEntry{final: why == ""}
	}
	ctx, cancel := context.WithTimeout(ctx, approverTimeout)
	defer cancel()
	pick, raw, _ := s.askPicks(ctx, s.Recovery.Store, repo, picks, why, recovery.ApproverInstructions, recovery.ApproverCase(f))
	if raw == "" {
		return approverEntry{} // no answer or no checks left: tried again later
	}
	lines := recovery.CheckSummary(raw)
	if len(lines) == 0 {
		return approverEntry{final: true} // an answer that can't be shown: not asked again for this head
	}
	return approverEntry{made: true, final: true, sum: ApproverSummary{Lines: lines, By: recoveryPickName(pick)}}
}
