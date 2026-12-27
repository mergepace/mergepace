package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/safe"

	"github.com/mergepace/mergepace/internal/store"
)

// orgDeleteFor is the view for repo's owner, or nil when the person may
// not delete it or there's no database. When the owner's account couldn't
// be checked, or nothing recorded ties it to the data, the view says so
// where the button would be.
func (s *Server) orgDeleteFor(ctx context.Context, r *http.Request, repo string) *orgDeleteView {
	db := s.orgDeleteStore()
	if db == nil {
		return nil
	}
	owner, _, _ := strings.Cut(repo, "/")
	switch ownerID, err := s.mayDeleteOrg(r, repo, false); {
	case errors.Is(err, errNoMembersRead):
		return s.noMembersReadView(repo, err)
	case errors.Is(err, errOwnerUnchecked):
		return &orgDeleteView{Owner: owner, Refused: ownerUncheckedText}
	case errors.Is(err, errOwnerUnrecorded):
		return s.ownerUnrecordedView(r, owner)
	case ownerID <= 0:
		return nil
	}
	v := &orgDeleteView{Owner: owner}
	ctx, cancel := context.WithTimeout(ctx, takeOnWait)
	defer cancel()
	d, found, err := db.OrgDeleteOf(ctx, owner)
	switch {
	case err != nil:
		s.Log.Warn("delete organization data: reading how far it got", "org", owner, "err", err)
		v.Unread = true
	case !found:
	case d.Deleting():
		v.Deleting, v.Done, v.Total = true, d.Done, d.Total
		// Counting is also true when a stage took too long to count
		// (store.orgDeleteCountTime): the total is then never shown, as
		// it would be too low.
		v.HasTotal = !d.Counting && d.Total > 0
		v.Retrying = d.Retrying()
		v.NoHost, v.CanFillHost = d.Host == "", s.GitHub != nil && s.GitHub.Host() != ""
		// A deletion nobody is working on (its copy stopped) goes on.
		s.kickOrgDeletes()
	case !d.Finished.IsZero():
		v.Finished = d.Finished
	case d.Started.IsZero() && d.Due.After(s.Now()):
		v.Due = d.Due
	default:
		// Due and not started yet: no total to show until it has. After an
		// uninstall, it waits for the code host to confirm the app is
		// still uninstalled; once it has, it starts at the next batch.
		v.Deleting = true
		v.Confirming = d.Reason == store.OrgDeleteUninstalled && !d.UninstallConfirmed(s.Now())
		v.Retrying = d.Retrying()
		v.NoHost, v.CanFillHost = d.Host == "", s.GitHub != nil && s.GitHub.Host() != ""
		s.kickOrgDeletes()
	}
	return v
}

// deleteOrgData is POST /r/{owner}/{name}/stop with delete=org: the
// button. Only the account's owner, asked fresh (fail closed). Once asked,
// it goes back to the page (Post/Redirect/Get), so reloading it shows how
// far the deletion got rather than offering to send the form again. What
// stops it is said in the button's card, not at the top of the page.
func (s *Server) deleteOrgData(w http.ResponseWriter, r *http.Request, repo string) {
	v := &leaveView{Left: s.stopLeft(repo), CanEdit: s.canEdit(r.Context(), r, repo)}
	owner, _, _ := strings.Cut(repo, "/")
	refuse := func(code int, ov *orgDeleteView) {
		ov.Owner = owner
		ov.Pressed = true
		v.Org = ov
		showOrgDelete(w, r)
		stopStatus(w, r, code)
		s.renderStop(w, r, repo, v, "")
	}
	db := s.orgDeleteStore()
	ownerID, err := s.mayDeleteOrg(r, repo, true)
	switch {
	case errors.Is(err, errNoMembersRead):
		// With the link to accept the permission, as the GET page.
		refuse(http.StatusForbidden, s.noMembersReadView(repo, err))
		return
	case errors.Is(err, errOwnerUnrecorded):
		// As the GET page: with the How to uninstall link when the
		// server has the app; without it, Remove below for whoever runs
		// it, or asking them.
		refuse(http.StatusForbidden, s.ownerUnrecordedView(r, owner))
		return
	case err != nil:
		refuse(http.StatusServiceUnavailable, &orgDeleteView{Refused: ownerUncheckedText})
		return
	case ownerID <= 0:
		refuse(http.StatusForbidden, &orgDeleteView{Refused: "Only the account's owner, or an admin of the workspace, can delete its data here. Sign in as one of them."})
		return
	case db == nil:
		refuse(http.StatusServiceUnavailable, &orgDeleteView{Refused: "Deleting data needs Mergepace's database, and this server has none. Ask whoever runs it."})
		return
	}
	login, _ := s.userID(r)
	host := ""
	if s.GitHub != nil {
		host = s.GitHub.Host()
	}
	ctx, cancel := context.WithTimeout(r.Context(), takeOnWait)
	defer cancel()
	// The account's own ID: a personal account's is its owner's, an
	// organization's its own.
	d, err := db.AskOrgDelete(ctx, store.OrgDelete{Org: owner, Host: host, OwnerID: strconv.FormatInt(ownerID, 10), By: login}, s.Now())
	if err != nil {
		s.Log.Warn("delete organization data: asking", "org", owner, "err", err)
		refuse(http.StatusServiceUnavailable, &orgDeleteView{Error: "Mergepace couldn't start deleting just now. Nothing was deleted: press the button again in a minute."})
		return
	}
	s.Log.Info("delete organization data: asked", "org", d.Org, "by", login)
	s.kickOrgDeletes()
	if isHX(r) {
		// Its card, now saying the deletion is under way.
		showOrgDelete(w, r)
		s.renderStop(w, r, repo, &leaveView{CanEdit: v.CanEdit, Left: v.Left, Org: s.orgDeleteFor(r.Context(), r, repo)}, "")
		return
	}
	http.Redirect(w, r, settingsAt(repo, "leave")+"#org-delete-title", http.StatusSeeOther)
}

// showOrgDelete brings the "Delete this organization's data" card into
// view once an htmx press swaps the block, as #org-delete-title does for
// the redirect without script: the swap is the form's own, with htmx's
// show modifier.
func showOrgDelete(w http.ResponseWriter, r *http.Request) {
	if isHX(r) {
		w.Header().Set("HX-Reswap", "outerHTML show:#org-delete-title:top")
	}
}

// How the batches run: orgDeleteBatch rows each, orgDeletePause apart, for
// at most orgDeleteRun per start; a deletion left over goes on at the next
// start: DeleteOrgsDue every few minutes on one server copy, or sooner
// from a page showing it or a webhook delivery (after orgDeleteKickEvery).
const (
	orgDeleteBatch     = 1000
	orgDeleteRun       = 10 * time.Minute
	orgDeleteKickEvery = 10 * time.Minute
)

// orgDeletePause is the pause between two batches, so a large organization
// doesn't slow the server. A Server may set its own (orgDeleter.pause).
const orgDeletePause = 200 * time.Millisecond

// orgDeleter is one Server's batch runner: at most one per server copy.
type orgDeleter struct {
	running  atomic.Bool
	lastKick atomic.Int64 // unix nanoseconds of the last start from a delivery
	wg       sync.WaitGroup
	// pause is this server's wait between two batches; 0 means
	// orgDeletePause. Set before the first run (tests do, on their own
	// server), never swapped while one runs.
	pause time.Duration

	mu sync.Mutex
	// checkOff is, by organization in lower case, how long a deletion
	// after an uninstall waits before the code host is asked again, after
	// checks that failed in a row (at most orgDeleteKept).
	checkOff map[string]orgBackOff
}

// orgBackOff is one organization's wait after failed checks.
type orgBackOff struct {
	fails int
	until time.Time
}

// How long a deletion after an uninstall waits before the code host is
// asked again after a check that failed: orgCheckRetry, twice as long
// after each further failure in a row, up to orgCheckRetryMax. Each server
// copy keeps its own waits, for at most orgDeleteKept organizations; a
// restart forgets them, which only asks again sooner.
const (
	orgCheckRetry    = 10 * time.Minute
	orgCheckRetryMax = 2 * time.Hour
	orgDeleteKept    = 1000
)

// checkWaits says whether org's check waits after failures at now.
func (od *orgDeleter) checkWaits(org string, now time.Time) bool {
	od.mu.Lock()
	defer od.mu.Unlock()
	b, ok := od.checkOff[strings.ToLower(org)]
	return ok && now.Before(b.until)
}

// checksWaiting is how many organizations' checks wait at now.
func (od *orgDeleter) checksWaiting(now time.Time) int {
	od.mu.Lock()
	defer od.mu.Unlock()
	n := 0
	for _, b := range od.checkOff {
		if now.Before(b.until) {
			n++
		}
	}
	return n
}

// checkFailed makes org's next check wait, longer after each failure in a
// row.
func (od *orgDeleter) checkFailed(org string, now time.Time) {
	od.mu.Lock()
	defer od.mu.Unlock()
	org = strings.ToLower(org)
	if od.checkOff == nil {
		od.checkOff = map[string]orgBackOff{}
	}
	b, ok := od.checkOff[org]
	if !ok && len(od.checkOff) >= orgDeleteKept {
		// Full: drop the waits that ended, keeping their counts only
		// while they still wait; with none ended, org isn't kept and is
		// asked again at the next run.
		for k, o := range od.checkOff {
			if !now.Before(o.until) {
				delete(od.checkOff, k)
			}
		}
		if len(od.checkOff) >= orgDeleteKept {
			return
		}
	}
	b.fails++
	wait := orgCheckRetryMax
	if b.fails <= 8 {
		wait = min(orgCheckRetry<<(b.fails-1), orgCheckRetryMax)
	}
	b.until = now.Add(wait)
	od.checkOff[org] = b
}

// checkDone forgets org's failed checks.
func (od *orgDeleter) checkDone(org string) {
	od.mu.Lock()
	defer od.mu.Unlock()
	delete(od.checkOff, strings.ToLower(org))
}

// pauseOrDefault is the wait between two batches.
func (od *orgDeleter) pauseOrDefault() time.Duration {
	if od.pause > 0 {
		return od.pause
	}
	return orgDeletePause
}

func (s *Server) orgDeleter() *orgDeleter { return &s.orgDel }

// takeOrgDeletes is the database to run the batches with, and true, when
// the runner isn't running on this copy already; it is then marked running
// until the caller calls od.done.
func (s *Server) takeOrgDeletes() (OrgDeleteStore, bool) {
	db := s.orgDeleteStore()
	if db == nil {
		return nil, false
	}
	od := s.orgDeleter()
	if !od.running.CompareAndSwap(false, true) {
		return nil, false
	}
	od.wg.Add(1)
	return db, true
}

func (od *orgDeleter) done() {
	od.running.Store(false)
	od.wg.Done()
}

// kickOrgDeletes starts the batch runner unless it is running on this copy
// already. Other copies may run theirs: each batch takes its organization
// alone (store.DeleteOrgBatch). The run lives no longer than the server:
// once it starts shutting down (StopWaits), none starts and the one under
// way stops after its batch, and the rest goes on at the next start.
func (s *Server) kickOrgDeletes() {
	stop := s.stopping()
	select {
	case <-stop:
		return
	default:
	}
	db, ok := s.takeOrgDeletes()
	if !ok {
		return
	}
	safe.Go("org delete run", func() {
		defer s.orgDeleter().done()
		ctx, cancel := context.WithTimeout(context.Background(), orgDeleteRun)
		defer cancel()
		safe.Go("org delete stop", func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		})
		s.runOrgDeletes(ctx, db)
	})
}

// DeleteOrgsDue runs the batches that are due now, for at most
// orgDeleteRun, unless the runner is running on this copy already. The
// server calls it every few minutes on one copy at a time, so a deletion
// due 30 days after the app was uninstalled everywhere starts even when
// nobody opens a page and no webhook delivery comes (a server whose only
// installation was removed gets none). Another copy running batches at
// the same time is safe: each batch takes its organization alone
// (store.DeleteOrgBatch), and the check with the code host comes first.
func (s *Server) DeleteOrgsDue(ctx context.Context) {
	db, ok := s.takeOrgDeletes()
	if !ok {
		return
	}
	defer s.orgDeleter().done()
	ctx, cancel := context.WithTimeout(ctx, orgDeleteRun)
	defer cancel()
	s.runOrgDeletes(ctx, db)
}

// kickOrgDeletesNow and then: from webhook deliveries, so a deletion due
// 30 days after an uninstall starts without anyone opening a page.
func (s *Server) kickOrgDeletesNow() {
	od := s.orgDeleter()
	now := s.Now().UnixNano()
	last := od.lastKick.Load()
	if now-last < int64(orgDeleteKickEvery) || !od.lastKick.CompareAndSwap(last, now) {
		return
	}
	s.kickOrgDeletes()
}

// orgUninstallChecks is how many deletions after an uninstall one start
// of the runner checks with the code host; orgUninstallListed bounds how
// many it reads to find them, past those whose checks wait after failures.
const (
	orgUninstallChecks = 20
	orgUninstallListed = 200
)

// checkOrgUninstalls asks the code host again, before a deletion after an
// uninstall starts, whether the App reaches any of the repositories it was
// removed from, so a reinstall whose delivery was lost (or whose
// OrgInstalled failed) still keeps everything. Reaching any calls the
// deletion off; reaching none lets it start within the hour; a read that
// fails, or no code host to ask, leaves it waiting (fail closed). One that
// failed isn't asked again for a while (orgCheckRetry, longer after each
// failure in a row), and the next ones are asked meanwhile, so a few that
// keep failing don't hold the others up.
func (s *Server) checkOrgUninstalls(ctx context.Context, db OrgDeleteStore) {
	if s.GitHub == nil {
		return
	}
	od := s.orgDeleter()
	now := s.Now()
	limit := min(orgUninstallChecks+od.checksWaiting(now), orgUninstallListed)
	qctx, cancel := context.WithTimeout(ctx, time.Minute)
	due, err := db.OrgUninstallsToCheck(qctx, now, limit)
	cancel()
	if err != nil {
		s.Log.Warn("delete organization data: couldn't list the deletions after an uninstall; they wait", "err", err)
		return
	}
	checked := 0
	for _, d := range due {
		if ctx.Err() != nil || checked >= orgUninstallChecks {
			return
		}
		if od.checkWaits(d.Org, now) {
			continue
		}
		checked++
		repos := make([]repoRef, 0, len(d.Repos))
		for _, r := range d.Repos {
			repos = append(repos, repoRef{FullName: r})
		}
		reached, failed := s.hookConfirmed(ctx, "", repos, true)
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		switch {
		case len(reached) > 0:
			if _, err := db.OrgInstalled(cctx, d.Org); err != nil {
				s.Log.Warn("delete organization data: the App is installed again, but calling the deletion off failed; it waits", "org", d.Org, "err", err)
				od.checkFailed(d.Org, now)
			} else {
				s.Log.Info("app installed again: the organization's data is kept", "org", d.Org)
				od.checkDone(d.Org)
			}
		case failed || len(repos) == 0:
			s.Log.Warn("delete organization data: GitHub couldn't confirm the app is still uninstalled; the deletion waits", "org", d.Org)
			od.checkFailed(d.Org, now)
		default:
			if err := db.OrgUninstallChecked(cctx, d.Org, s.Now()); err != nil {
				s.Log.Warn("delete organization data: couldn't note the check; the deletion waits", "org", d.Org, "err", err)
				od.checkFailed(d.Org, now)
			} else {
				od.checkDone(d.Org)
			}
		}
		cancel()
	}
}

// orgDeleteFailsInARow is how many failed batches in a row end a run of
// runOrgDeletes: one failing organization waits on its own
// (store.DeleteOrgBatch) while the others go on, but a database that
// fails every batch isn't asked again and again.
const orgDeleteFailsInARow = 3

// orgDeleteBatchMargin is how much longer than the store's own limit
// (store.OrgDeleteBatchTime) runOrgDeletes gives each batch, so the
// store's ends first: a batch that runs out of its own time failed and its
// organization waits, while one cut off by the runner's didn't fail.
const orgDeleteBatchMargin = 10 * time.Second

// runOrgDeletes runs batches until none is due or ctx ends. Deletions
// after an uninstall are checked with the code host first
// (checkOrgUninstalls). A deletion that waits for its code host
// (WaitsForHost) isn't a failure: the other due deletions go on.
func (s *Server) runOrgDeletes(ctx context.Context, db OrgDeleteStore) {
	s.checkOrgUninstalls(ctx, db)
	fails := 0
	for ctx.Err() == nil {
		bctx, cancel := context.WithTimeout(ctx, store.OrgDeleteBatchTime+orgDeleteBatchMargin)
		d, ok, err := db.DeleteOrgBatch(bctx, s.Now(), orgDeleteBatch)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			fails++
			if fails >= orgDeleteFailsInARow {
				s.Log.Warn("delete organization data: a batch failed; the rest goes on at the next start", "org", d.Org, "err", err)
				return
			}
			s.Log.Warn("delete organization data: a batch failed; that organization waits, the others go on", "org", d.Org, "err", err)
			continue
		}
		fails = 0
		if !ok {
			return
		}
		switch {
		case d.WaitsForHost:
			s.Log.Info("delete organization data: everything else is deleted; its projects and repository settings wait until it is removed from /admin on a server connected to its code host", "org", d.Org, "retry_after", d.RetryAfter)
		case !d.Finished.IsZero():
			s.Log.Info("delete organization data: done", "org", d.Org, "reason", d.Reason, "rows", d.Done)
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.orgDeleter().pauseOrDefault()):
		}
	}
}
