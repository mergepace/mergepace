package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	secretpkg "github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// start opens the launcher's secret, records one start, sends the request
// and records its outcome.
//
// freed says whether a hand-out was already ended when the facts were read,
// with the reviews the merge rules count (EndedIn): the re-check under the
// hand-out lock counts no review itself (no access lookup under the lock),
// so it takes the facts' word for those.
func (r *Runner) start(ctx context.Context, repo string, s *slot, req StartRequest, p *pool, now time.Time, freed func(Handout) bool, u *usageRun, held *heldRun) {
	l := s.l
	rec := launcher.Start{
		ID:         r.newStartID(),
		Repo:       repo,
		LauncherID: l.ID,
		Role:       launcher.Role(req.Role),
		Rule:       string(req.Rule),
		Reason:     req.Reason,
		Task:       req.Task,
		PR:         req.PR,
		Head:       req.Head,
		ReviewID:   req.ReviewID,
		At:         now,
		Result:     launcher.ResultPending,
		WorkTier:   string(ParseTier(string(req.Tier))),
		Kind:       req.Kind,
	}
	log := func() *slog.Logger {
		return r.log().With("repo", repo, "launcher", l.ID, "start", rec.ID, "rule", rec.Rule)
	}
	// A reviewer start for a head takes it as a hand-out before anything is
	// sent, under the same lock as a reviewer's can_merge, so a reviewer
	// asking in between isn't handed the same head too. The lock covers only
	// the re-check and the (in-memory) hand-out event: the start is recorded
	// after it is given back, so a slow database never holds up the
	// repository's can_merge hand-outs (#884). The hand-out names the start
	// before its row exists; nothing is sent until the row is recorded, and
	// a start that can't be recorded gives the head back.
	// A reviewer of one kind (RuleReviewKind) takes no hand-out: it looks
	// beside the general reviewer, which keeps the head's.
	handout := rec.Role == launcher.RoleReviewer && rec.PR > 0 && rec.Head != "" && rec.Rule != string(RuleReviewKind)
	// endHandout gives the head back when the start didn't go out.
	endHandout := func() {
		if handout {
			r.Events.Add(HandoutEndEvent(repo, HandoutEnd{PR: rec.PR, Head: rec.Head, StartID: rec.ID, Why: EndNotStarted, At: r.now()}))
		}
	}
	// The secret is opened first: when its organization's key can't be
	// read now (the database, #983), the secret is fine, so nothing is
	// recorded (a failed start would count the launcher as failing and
	// hold back starts), nobody is asked to paste it again, and the next
	// run tries again. One that can't be opened is recorded below.
	secret, openErr := openSecret(ctx, r.Sealer, l.ID, l.Sealed)
	if openErr != nil && !errors.Is(openErr, secretpkg.ErrCantOpen) {
		log().Warn("dispatch: not started: the organization's key can't be read now; the next run tries again", "error", openErr)
		return
	}
	// The one start a held account's try makes takes the try now, and says
	// so (Broken never counts it); the platform's answer to it is kept on
	// the hold (#1468). A start that isn't recorded gives the try back.
	tried, ok := r.creditsTryOf(ctx, s, &rec, now, log())
	if !ok {
		return
	}
	recorded := false
	if tried != nil {
		defer func() {
			if !recorded {
				r.giveBackCreditsTry(ctx, *tried, now, log())
			}
		}()
	}
	// Record it before anything is sent. A start ID the repository already
	// used (40 random bits: rare) gives its hand-out back and gets a new
	// one, re-checked like the first. A launcher at a level is locked
	// across repositories and servers meanwhile, and its hourly limit
	// counted again over every repository's starts (sharedRoom).
	record := func(ctx context.Context) bool {
		var err error
		for try := 0; try < 3; try++ {
			if handout && !r.takeHandout(repo, rec, freed, log) {
				return false
			}
			var hold *usage.Hold
			if hold, err = r.addStart(ctx, rec, l, req, u); err == nil && hold == nil {
				break
			} else if hold != nil {
				// It no longer fits a budget: nothing is recorded or sent.
				endHandout()
				held.addHold(heldAtWrite(repo, req, *hold))
				log().Info("dispatch: not started: it no longer fits a usage budget", "why", hold.Why)
				return false
			}
			endHandout()
			if !errors.Is(err, store.ErrStartIDTaken) {
				break
			}
			rec.ID = r.newStartID()
		}
		if err != nil {
			log().Error("dispatch: the start couldn't be recorded, so it wasn't sent", "error", err)
			return false
		}
		return true
	}
	if lk, ok := r.Store.(LauncherLocker); ok && l.Shared() {
		ls, _ := r.Store.(LevelStore)
		lerr := lk.WithLauncherLock(ctx, l.ID, func(lctx context.Context) error {
			if ls != nil && !r.sharedRoom(lctx, repo, s, ls, now) {
				held.add("a connection shared with other repositories is at its hourly limit, counting all of them", "launcher", l.ID)
				return nil
			}
			recorded = record(lctx)
			return nil
		})
		if lerr != nil && !recorded {
			log().Warn("dispatch: not started: the lock of a connection shared with other repositories can't be taken now; the next run tries again", "error", lerr)
			return
		}
		if !recorded {
			return
		}
	} else if recorded = record(ctx); !recorded {
		return
	}

	if openErr != nil {
		s.failures++
		s.failedAt = now
		p.limit(l.ID, now.Add(FailWait(s.failures)))
		r.saveOutcome(ctx, repo, rec.ID, launcher.ResultFailed, "", "The connection's secret can't be opened: paste it again under Connections on the Agents page.")
		endHandout()
		log().Warn("dispatch: start", "result", string(launcher.ResultFailed), "why", "the connection's secret can't be opened")
		return
	}
	var estimate int64
	if u != nil {
		estimate = u.est[req.Rule]
	}
	timeout := r.startTimeout
	if timeout <= 0 {
		timeout = StartTimeout
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	out, err := s.kind.Start(sctx, l, secret, launcher.Request{
		Repo:    repo,
		Role:    rec.Role,
		Reason:  withHint(rec.Reason, estimate),
		StartID: rec.ID,
		Task:    rec.Task,
		PR:      rec.PR,
		Tier:    string(ParseTier(string(req.Tier))),
		// The estimate is a hint only.
		Estimate: estimate,
	})
	cancel()
	result := out.Result
	if !result.Valid() {
		// The kind didn't say. With no error, or no answer in time, the
		// agent may have started: pending, never sent again.
		result = launcher.ResultFailed
		if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			result = launcher.ResultPending
		}
	}
	detail := out.Detail
	if detail == "" {
		detail = defaultDetail(result)
	}
	switch result {
	case launcher.ResultLimited:
		until := r.rememberLimited(repo, rec.ID, now, out.RetryAfter)
		// Saved before the outcome: a limited start read back always
		// carries its time when it was saved; one that couldn't be saved
		// waits LimitWindow (the longest).
		r.saveRetry(ctx, repo, rec.ID, until)
		p.limit(l.ID, until)
	case launcher.ResultFailed:
		// Backed off like a limited one, so a launcher that keeps failing
		// can't use the day's budget in minutes. Not a waiting-worker
		// launcher: nobody confirmed, which frees the budget, and the next
		// waiting worker may take the next start (#470).
		// Nor a recovery start's (#171): its failure says nothing of the
		// connection's normal starts, which it mustn't hold back.
		if !WaitsForWork(s.kind) && rec.Role != launcher.RoleRecovery {
			s.failures++
			s.failedAt = now
			p.limit(l.ID, now.Add(FailWait(s.failures)))
		}
	}
	r.saveOutcome(ctx, repo, rec.ID, result, out.RunID, detail)
	if tried != nil {
		r.noteCreditsAnswer(ctx, *tried, interrupted.Answer{At: now, Start: rec.ID, Result: string(result), Detail: detail})
	}
	if out.Broken != "" {
		r.markBroken(ctx, repo, l, out.Broken)
	}
	if result == launcher.ResultFailed || result == launcher.ResultLimited {
		endHandout()
	}
	log().Info("dispatch: start", "result", string(result))
}

// creditsTryOf is the hold whose try s's start makes (nil when it makes
// none), taken for it (takeCreditsTry) and named in rec's reason
// (launcher.CreditsTryNote); false when the try was s's to make but this
// run couldn't take it, so nothing is started.
func (r *Runner) creditsTryOf(ctx context.Context, s *slot, rec *launcher.Start, now time.Time, log *slog.Logger) (*interrupted.AccountHold, bool) {
	if !s.creditsTried {
		return nil, true
	}
	s.creditsTried = false
	h := *s.credits
	if !r.takeCreditsTry(ctx, h, now, log) {
		return nil, false
	}
	rec.Reason += launcher.CreditsTryNote
	return &h, true
}

// noteCreditsAnswer keeps a, the platform's answer to a held account's
// try, on its hold (cleaned there: interrupted.CleanAnswer), so what a
// platform answers when an account is out of credits can be learned. A
// save that fails is logged and changes nothing else.
func (r *Runner) noteCreditsAnswer(ctx context.Context, h interrupted.AccountHold, a interrupted.Answer) {
	if r.Credits == nil {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := r.Credits.NoteAccountAnswer(sctx, h.Account, h.Since, a); err != nil {
		r.log().Warn("dispatch: the answer to a start checking an account's credits couldn't be saved", "start", a.Start, "error", err)
	}
}

// markBroken marks l broken for the reason its kind gave (Outcome.Broken),
// and says so in the events when that changed it. A launcher already broken
// stays as it is; a save that fails is logged, and the next start says it
// again.
func (r *Runner) markBroken(ctx context.Context, repo string, l launcher.Launcher, reason string) {
	if l.Broken != "" {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	var changed bool
	var err error
	switch ls, shared := r.Store.(LevelStore); {
	case l.Shared() && shared:
		changed, err = ls.SetSharedBroken(sctx, l.ID, reason)
	case !l.Shared():
		bs, ok := r.Store.(BrokenStore)
		if !ok {
			return
		}
		changed, err = bs.SetLauncherBroken(sctx, repo, l.ID, reason)
	}
	if err != nil {
		r.log().Warn("dispatch: couldn't mark a connection broken", "repo", repo, "launcher", l.ID, "err", err)
		return
	}
	if changed && r.Events != nil {
		r.Events.Add(events.Event{Repo: repo, Kind: events.LauncherBroken, Agent: "Mergepace", Launcher: l.ID, Detail: l.ID + ": " + reason})
	}
}

// takeHandout records rec's head as handed out to rec, under repo's
// hand-out lock, unless the open hand-outs already hold it; it says whether
// it did. No review ends a hand-out in this re-check (no access lookup
// under the lock). A hand-out the facts already saw ended (freed: by a
// review the merge rules count, looked up before the lock) stays ended;
// one recorded since they were read holds the head. Never looser than the
// dispatcher's decision. The hand-out lasts until the run gives a verdict,
// ends or goes quiet (LiveHandouts); a start that doesn't go out gives it
// back. Nothing under the lock reads or writes the database.
func (r *Runner) takeHandout(repo string, rec launcher.Start, freed func(Handout) bool, log func() *slog.Logger) bool {
	unlock := LockHandouts(repo)
	defer unlock()
	noReview := func(string, int) bool { return false }
	if h, ok := HandoutFor(LiveHandoutsCounting(r.Events.KeptLonger(repo), r.now(), noReview), rec.PR, rec.Head); ok && (freed == nil || !freed(h)) {
		log().Info("dispatch: another reviewer was handed this head meanwhile, so no reviewer is started for it", "pr", rec.PR, "holder", h.holder())
		return false
	}
	r.Events.Add(HandoutEvent(repo, Handout{PR: rec.PR, Head: rec.Head, StartID: rec.ID, At: rec.At}))
	return true
}

// saveOutcome records a start's outcome even when the run's context has
// ended: the request may already have been sent.
func (r *Runner) saveOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if _, err := r.Store.SetStartOutcome(sctx, repo, startID, result, runID, detail); err != nil {
		r.log().Error("dispatch: the start's outcome couldn't be recorded; it stays pending", "repo", repo, "start", startID, "result", string(result), "error", err)
	}
}

// saveRetry saves until when the launcher that answered 429 to start
// startID waits (RetryStore). A save that fails is logged: this copy still
// knows the time, and any other waits LimitWindow (the longest).
func (r *Runner) saveRetry(ctx context.Context, repo, startID string, until time.Time) {
	rs, ok := r.Store.(RetryStore)
	if !ok {
		if rs, ok = r.Usage.(RetryStore); !ok {
			return
		}
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancel()
	if err := rs.SetStartRetryAt(sctx, repo, startID, until); err != nil {
		r.log().Warn("dispatch: when the connection may start again couldn't be saved; after a restart it waits an hour", "repo", repo, "start", startID, "error", err)
	}
}

func defaultDetail(r launcher.Result) string {
	switch r {
	case launcher.ResultSent:
		return "Started."
	case launcher.ResultLimited:
		return "The connection's limit is reached; it waits before the next start."
	case launcher.ResultFailed:
		return "The connection refused the start."
	}
	return "No answer in time; the agent may have started, so it isn't started again."
}

// rememberLimited keeps when a launcher that answered 429 to start startID
// at may start again, and returns that time: at+retryAfter, or
// at+LimitWindow when the launcher didn't say or said longer.
func (r *Runner) rememberLimited(repo, startID string, at time.Time, retryAfter time.Duration) time.Time {
	until := at.Add(LimitWindow)
	if retryAfter > 0 && retryAfter < LimitWindow {
		until = at.Add(retryAfter)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retry == nil {
		r.retry = make(map[string]time.Time)
	}
	// Forget answers older than the window, and keep the map bounded.
	if len(r.retry) >= maxRetryMemory {
		for k, t := range r.retry {
			if !t.After(at.Add(-LimitWindow)) || len(r.retry) >= maxRetryMemory {
				delete(r.retry, k)
			}
		}
	}
	r.retry[retryKey(repo, startID)] = until
	return until
}

// limitedUntil says until when a launcher that answered 429 to s waits:
// the time this copy remembers, else the one saved with s (limitEnd).
func (r *Runner) limitedUntil(repo string, s launcher.Start) time.Time {
	until, ok := func() (time.Time, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		u, ok := r.retry[retryKey(repo, s.ID)]
		return u, ok
	}()
	if ok {
		return until
	}
	return limitEnd(s)
}

// limitEnd is until when a launcher that answered 429 to s waits, from
// what is saved with s: its RetryAt when that is after s.At and before
// s.At+LimitWindow, else s.At+LimitWindow (none saved, or a value outside
// counts as the longest wait).
func limitEnd(s launcher.Start) time.Time {
	end := s.At.Add(LimitWindow)
	if s.RetryAt.After(s.At) && s.RetryAt.Before(end) {
		return s.RetryAt
	}
	return end
}

func retryKey(repo, startID string) string { return strings.ToLower(repo) + " " + startID }
