package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/needslist"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// Notifications (#858; docs/design/launch, "A ready-made team", part 3,
// "Notifications" and "Follow a pull request"; docs/notifications.md): each
// signed-in person's list behind the bell on every page, "Follow" on pull
// request rows and the MCP tool follow_pr, GET /api/v1/notifications, and
// the watcher that turns events and Stuck now items into notifications.
// They need sign-in with GitHub (to know who each person is) and the
// database (s.Notify); without either there is no bell.

const (
	// notifyEvery is how often the watcher looks at new events; each server
	// copy starts at a random point within it, so copies don't tick together.
	notifyEvery = 30 * time.Second
	// notifyStuckEvery is how often followed repositories' Stuck now items
	// are read (they move in minutes).
	notifyStuckEvery = 2 * time.Minute
	// notifyCleanEvery is how often old notifications, ended follows and old
	// views are deleted.
	notifyCleanEvery = time.Hour
	// viewEvery: a person's view of a repository is saved at most this
	// often; viewsHeld bounds the views remembered for that.
	viewEvery = time.Hour
	viewsHeld = 10000
	// notifyRepos bounds the repositories one tick looks at.
	notifyRepos = 5000
	// notifyShown is how many notifications the page shows.
	notifyShown = 100
	// ciRedHold is how long a "Tests failed" waits, where a dispatcher
	// runs, before it is sent: one dispatch run (each repository's runs
	// once a minute) and its reads, so the run reads the failing head
	// first and a head whose CI got no runner isn't "Tests failed"
	// (headNoRunner).
	ciRedHold = 2 * time.Minute
	// heldSentFor: a limit alert (notifyHeld) delivered isn't delivered
	// again for this long, so a lasting hold doesn't run the access
	// lookups every tick only for the store to keep the one it has; an
	// admin who comes later still gets it after that. heldSentMax
	// bounds the alerts remembered.
	heldSentFor = time.Hour
	heldSentMax = 10000
)

// heldSent is the limit alerts notifyHeld delivered lately, by
// "repo|key", with when. Kept per organization (listcache.LRU): when full,
// the busiest organization gives up its oldest mark, never another's.
type heldSent struct {
	mu sync.Mutex
	at *listcache.LRU[string, time.Time]
}

// atMap makes the marks on first use (h.mu held).
func (h *heldSent) atMap() *listcache.LRU[string, time.Time] {
	if h.at == nil {
		h.at = listcache.NewLRU[string, time.Time](heldSentMax, heldSentMax, ownerOf)
	}
	return h.at
}

// recent says whether key was delivered less than heldSentFor before now.
func (h *heldSent) recent(key string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	at, ok := h.atMap().Get(key)
	return ok && now.Sub(at) < heldSentFor
}

// note remembers key as delivered at now; when full, the busiest
// organization's oldest mark goes.
func (h *heldSent) note(key string, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.atMap().Put(key, now)
}

// notifyOn says notifications work here: sign-in with GitHub and a store.
func (s *Server) notifyOn() bool { return s.Notify != nil && s.Auth != nil }

// notifyPerson is the signed-in person on r, by account ID; 0 when there is
// none (or notifications are off).
func (s *Server) notifyPerson(r *http.Request) (string, int64) {
	if !s.notifyOn() {
		return "", 0
	}
	return s.userID(r)
}

// notifyRecipients finds who the watcher's notifications go to: access
// checked now (notifyAccess), and nothing but urgent alerts while a
// repository is in away mode (notifyAway).
func (s *Server) notifyRecipients() notify.Recipients {
	return notify.Recipients{Access: s.notifyAccess, Away: s.notifyAway}
}

// notifyAway is repo's away mode now, from its saved settings (memory
// only): on while its date isn't reached, and whether the pause in force
// is the one it chose. Without saved settings it is never on, so every
// notification goes out.
func (s *Server) notifyAway(repo string) notify.Away {
	if s.Settings == nil {
		return notify.Away{}
	}
	st, ok := s.Settings.Get(repo)
	now := s.Now()
	a := st.AwayOn(now)
	if !ok || a == nil {
		return notify.Away{}
	}
	p := st.PausedAt(now)
	return notify.Away{On: true, Paused: a.Paused && p != nil && p.Until.IsZero()}
}

// notifyBack gives repo's admins the "You're back" notice once its away
// mode has ended with a stricter choice it made still on
// (settings.AwayLooser): decided from the saved date, read from memory.
// The notice's key holds the end, so the store keeps it once per person
// across server copies and restarts; a delivered one is skipped for
// heldSentFor (s.heldSent), so a lasting one doesn't run the access
// lookups every tick.
func (s *Server) notifyBack(ctx context.Context, repo string) {
	if s.Settings == nil {
		return
	}
	st, ok := s.Settings.Get(repo)
	if !ok || st.Away == nil {
		return
	}
	now := s.Now()
	d, ok := notify.AwayBack(repo, st.Away.Ends(), st.AwayLooser(now), now, s.notifyLinks())
	key := strings.ToLower(repo) + "|" + d.Key
	if !ok || s.heldSent.recent(key, now) {
		return
	}
	if _, err := notify.Deliver(ctx, s.Notify, d, notify.Recipients{Access: s.notifyAccess}, now); err != nil {
		s.notifyErr("delivering", err)
		return
	}
	s.heldSent.note(key, now)
}

// notifyLinks makes notifications' links: the pull request on the code
// host, and the repository's Overview on Mergepace (with the public address
// when it is known, so the digest's links work outside the page).
func (s *Server) notifyLinks() notify.Links {
	base := ""
	if s.Auth != nil {
		base = strings.TrimSuffix(s.Auth.PublicURL(), "/")
	}
	return notify.Links{PR: func(repo string, pr int) string { return pullURL(fullLinksOf(s, base), repo, pr) }, Repo: func(repo string) string { return base + "/r/" + repo }}
}

// bell is the header's link to the person's notifications.
// Open counts the open items, the same as Overview › Needs you and the
// Notifications card (docs/design/ui, "Patterns for every page"); Unread
// counts the new lines, which Account's "Messages from Mergepace" shows.
type bell struct {
	Open   int
	Unread int
	// list is what Open counts, for the repository menu's own numbers; nil
	// while the person's repositories aren't known for sure.
	list *needslist.List
}

// counting is b with l's count, for a page that made the list itself: its
// pill and what it shows are then one list. Nil stays nil, and with no list
// b keeps its own count.
func (b *bell) counting(l *needslist.List) *bell {
	if b == nil || l == nil {
		return b
	}
	return &bell{Open: l.Count(), Unread: b.Unread, list: l}
}

// bellFor is the bell for r, or nil when notifications are off or nobody is
// signed in. A store that can't answer shows the bell without a count.
func (s *Server) bellFor(r *http.Request) *bell {
	_, person := s.notifyPerson(r)
	if person == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	n, err := notify.Unread(ctx, s.Notify, person, s.Now())
	if err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("notifications: reading the count", "err", err)
	}
	b := &bell{Unread: n}
	// The pill is on every page, so it never waits on the git host (#260):
	// it counts from the person's last list, waiting no longer than the
	// page frame does. A saved list this copy hasn't confirmed yet, or none,
	// counts nothing (fail closed, as Home shows only names then); the next
	// page counts. What a person may see (Needs you, /notifications, access
	// checks) keeps the live list (myReposNow).
	l := s.repoListOf(r, true)
	if l.saved {
		return b
	}
	repos := l.repos
	needs := needsList(ctx, s, r, repos, nil)
	b.Open, b.list = needs.Count(), &needs
	return b
}

// views remembers when each person's view of a repository was last saved,
// so a page load saves it at most once per viewEvery.
type views struct {
	mu   sync.Mutex
	last *listcache.LRU[string, time.Time] // person|repo → when saved; evicts the busiest organization's oldest
}

// viewOwner is the group of a views key ("person|owner/name"): the
// repository's owner, so one organization's pages never push out another's.
func viewOwner(key string) string {
	_, repo, _ := strings.Cut(key, "|")
	return ownerOf(repo)
}

// noteView records that the person on r opened repo's pages, with their
// access now, so alerts reach them for SeenFor (notify.Viewer). It saves at
// most once per viewEvery per person and repository; a failure is logged
// and tried again on a later page.
func (s *Server) noteView(r *http.Request, repo string) {
	login, person := s.notifyPerson(r)
	if person == 0 || !validRepo(repo) {
		return
	}
	now := s.Now()
	key := strconv.FormatInt(person, 10) + "|" + strings.ToLower(repo)
	if !s.viewDue(key, now) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	access := "read"
	if s.App != nil {
		perm, err := s.permission(ctx, login, person, repo, false)
		if err != nil {
			s.forgetView(key)
			return
		}
		access = perm
	}
	if access == "none" {
		return
	}
	if err := s.Notify.SeeRepo(ctx, notify.Viewer{Person: person, Login: login, Repo: repo, Access: access, Seen: now}); err != nil {
		s.forgetView(key)
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("notifications: saving a view", "repo", repo, "err", err)
		}
	}
}

// viewDue says whether key's view is to be saved now (none was noted within
// viewEvery), and notes it.
func (s *Server) viewDue(key string, now time.Time) bool {
	s.views.mu.Lock()
	defer s.views.mu.Unlock()
	if s.views.last == nil {
		s.views.last = listcache.NewLRU[string, time.Time](viewsHeld, viewsHeld, viewOwner)
	}
	if at, ok := s.views.last.Get(key); ok && now.Sub(at) < viewEvery {
		return false
	}
	s.views.last.Put(key, now)
	return true
}

func (s *Server) forgetView(key string) {
	s.views.mu.Lock()
	if s.views.last != nil {
		s.views.last.Delete(key)
	}
	s.views.mu.Unlock()
}

// ---- The watcher -------------------------------------------------------

// notifyWatch is the watcher's state on this server copy: how far each
// repository's events were read. Another copy reads its own events; the
// store keeps each change once per person, so both reading one is fine.
type notifyWatch struct {
	start   time.Time
	cursor  map[string]time.Time // lower-case repo → newest event read
	last    time.Time            // when the last tick started (start before the first)
	stuckAt time.Time
	cleanAt time.Time
}

func newNotifyWatch(now time.Time) *notifyWatch {
	return &notifyWatch{start: now, last: now, cursor: map[string]time.Time{}}
}

// WatchNotifications turns new events and Stuck now items into
// notifications until ctx ends. Events recorded before it started (read
// back after a restart) are not notified again.
func (s *Server) WatchNotifications(ctx context.Context) {
	if s.Notify == nil || s.Events == nil {
		return
	}
	w := newNotifyWatch(s.Now())
	w.cleanAt = w.start.Add(time.Duration(rand.Int64N(int64(notifyCleanEvery))))
	if s.requestsMode() && s.Due != nil {
		s.keepNotifyJob(ctx, w)
		return
	}
	wait := time.NewTimer(time.Duration(rand.Int64N(int64(notifyEvery))))
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		safe.Step(ctx, "notifications", func() { s.notifyTick(ctx, w) })
		wait.Reset(notifyEvery)
	}
}

// notifyJobName names the notifications watcher's due-work job and its
// saved row.
const notifyJobName = "notifications"

// keepNotifyJob is WatchNotifications in requests mode (#4895): no timer.
// The watch is one server-wide job (repository ""), due every notifyEvery,
// and its clean-up still runs at most every notifyCleanEvery inside it.
// Whichever copy holds the pair's lease runs it; the
// store keeps each change once per person, so a copy that reads events
// another copy already delivered adds nothing. It returns when ctx ends.
func (s *Server) keepNotifyJob(ctx context.Context, w *notifyWatch) {
	s.registerNotifyJob(w)
	<-ctx.Done()
}

// registerNotifyJob adds the job to the scheduler.
func (s *Server) registerNotifyJob(w *notifyWatch) {
	var mu sync.Mutex // the watch is one copy's memory: one run at a time
	err := s.Due.Register(duework.Job{
		Name: notifyJobName,
		Run: func(rctx context.Context, _ string, now time.Time) (time.Time, error) {
			mu.Lock()
			defer mu.Unlock()
			safe.Step(rctx, "notifications", func() { s.notifyTick(rctx, w) })
			if err := rctx.Err(); err != nil {
				return time.Time{}, err
			}
			return now.Add(notifyEvery), nil
		},
	})
	if err != nil {
		s.Log.Warn("notifications: couldn't register its job", "err", err)
	}
}

// notifyTick is one look at the repositories someone follows or watches.
func (s *Server) notifyTick(ctx context.Context, w *notifyWatch) {
	ctx, cancel := context.WithTimeout(ctx, notifyEvery-5*time.Second)
	defer cancel()
	now := s.Now()
	followed, err := s.Notify.FollowedRepos(ctx, now)
	if err != nil {
		s.notifyErr("reading followed pull requests", err)
		return
	}
	viewed, err := s.Notify.ViewedRepos(ctx, now.Add(-notify.SeenFor))
	if err != nil {
		s.notifyErr("reading who saw which repository", err)
		return
	}
	isFollowed := map[string]bool{}
	var repos []string
	for _, r := range followed {
		if k := strings.ToLower(r); !isFollowed[k] {
			isFollowed[k] = true
			repos = append(repos, r)
		}
	}
	for _, r := range viewed {
		if k := strings.ToLower(r); !isFollowed[k] && !containsFold(repos, r) {
			repos = append(repos, r)
		}
	}
	if len(repos) > notifyRepos {
		repos = repos[:notifyRepos]
	}
	stuckToo := !now.Before(w.stuckAt)
	if stuckToo {
		w.stuckAt = now.Add(notifyStuckEvery)
	}
	// A repository someone started following or opening since the last
	// tick starts from that tick: older events were never news to them (and
	// Deliver leaves out anyone whose interest started after a change). A
	// repository this tick doesn't reach keeps its cursor for the next one.
	kept := map[string]time.Time{}
	for _, repo := range repos {
		k := strings.ToLower(repo)
		from, ok := w.cursor[k]
		if !ok {
			from = w.last
		}
		if ctx.Err() != nil {
			kept[k] = from
			continue
		}
		kept[k] = s.notifyRepo(ctx, repo, from, isFollowed[k], stuckToo && isFollowed[k])
		if stuckToo {
			s.notifyHeld(ctx, repo)
			s.notifyBack(ctx, repo)
		}
	}
	if stuckToo {
		s.emailAlerts(ctx, repos) // problems a person must see, to the alert address
		sendChosenEmails(ctx, s)  // what each person chose to be emailed
	}
	w.cursor = kept // repositories nobody watches any more are forgotten
	w.last = now
	if !now.Before(w.cleanAt) {
		w.cleanAt = now.Add(notifyCleanEvery)
		if err := s.Notify.Clean(ctx, now); err != nil {
			s.notifyErr("deleting old notifications", err)
		}
	}
}

func (s *Server) notifyErr(what string, err error) {
	if !errors.Is(err, ErrNoDatabase) && !errors.Is(err, context.Canceled) {
		s.Log.Warn("notifications: "+what, "err", err)
	}
}

// notifyRepo delivers repo's events newer than from (and, with stuck, its
// Stuck now items about followed pull requests; notifyHeld gives the
// limits holding work back). It returns the newest
// event time read. Each notification is dated when it is delivered
// (s.Now() then, not when the tick started): a person who opens their list
// during a long tick still sees what is saved after as New, and so do the
// bell and the digest.
func (s *Server) notifyRepo(ctx context.Context, repo string, from time.Time, followed, stuck bool) time.Time {
	links := s.notifyLinks()
	r := s.notifyRecipients()
	evs := s.Events.Recent(repo, events.KeepPerRepo) // newest first
	newest := from
	rid := s.repoIDOnce(ctx, repo) // the repository's ID, read once if needed
	var open map[int]string        // open pull requests' heads, read once if needed
	openHead := func(pr int) string {
		if open == nil {
			open = map[int]string{}
			if s.Router != nil {
				if prs, err := s.Router.OpenPulls(ctx, repo); err == nil {
					for _, p := range prs {
						open[p.Number] = head12(p.HeadSHA)
					}
				}
			}
		}
		return open[pr]
	}
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		if !e.At.After(from) {
			continue
		}
		if e.At.After(newest) {
			newest = e.At
		}
		head := ""
		if e.Kind == events.CIFailed {
			head = headAt(evs, i, openHead)
		}
		if e.Kind == events.MainFixed && !notify.MainFixedAlone(evs, i) {
			continue // main_green says it
		}
		d, ok := notify.FromEvent(e, head, links)
		if !ok || (d.To == notify.Followers && !followed) {
			continue
		}
		if d.Kind == notify.KindCIRed && s.ciRedHeld(e, head) {
			// This event and the ones after it wait for the next tick,
			// so they still come in order; those before it are given.
			return e.At.Add(-time.Nanosecond)
		}
		if d.Kind == notify.KindCIRed && s.headNoRunner(repo, e.PR, head) {
			continue // ci_not_run says it, once the item is stuck
		}
		if d.Kind == notify.KindChangesAsked && !s.reviewerWritesOn(ctx, repo, rid, e.Agent, e.PR, reviewOf(e)) {
			continue // a verdict counts only from an account with write access
		}
		if _, err := notify.Deliver(ctx, s.Notify, d, r, s.Now()); err != nil {
			s.notifyErr("delivering", err)
			return from // try these events again next time
		}
	}
	if stuck && s.Router != nil {
		st, err := s.Router.Status(ctx, repo)
		if err != nil {
			return newest
		}
		for _, it := range s.stuckNow(ctx, repo, st, nil) {
			d, ok := notify.FromStuck(repo, notify.Stuck{Kind: it.Kind, Ref: it.Ref, Why: it.Why, Since: it.Since, NoRunner: it.NoRunner, OtherApp: it.OtherApp}, links)
			if !ok {
				continue
			}
			if _, err := notify.Deliver(ctx, s.Notify, d, r, s.Now()); err != nil {
				s.notifyErr("delivering", err)
				break
			}
		}
	}
	return newest
}

// notifyHeld tells repo's admins about the limits holding its work back,
// from the dispatcher's last run here (notify.FromHeld): most or all of
// today's start budget used, or another limit holding waiting work for
// notify.LimitHeldAfter. It reads memory only, so it runs for every
// watched repository, not just followed ones; a server copy that didn't
// run the repository's dispatcher has nothing to tell. Each hold's start
// is the one the dispatcher saved (dispatch.Runner.KeepHolds, #1457), the
// same in every copy and after a restart, so the alert's key is too and
// the store keeps one per hold and person. An alert delivered is skipped
// for heldSentFor (s.heldSent).
func (s *Server) notifyHeld(ctx context.Context, repo string) {
	if s.Launch.Held == nil {
		return
	}
	links := s.notifyLinks()
	r := s.notifyRecipients()
	now := s.Now()
	for _, h := range s.Launch.Held(repo) {
		d, ok := notify.FromHeldNotice(repo, notify.Held{Code: string(h.Code), Role: string(h.Role), Why: h.Why, Since: h.Since,
			Used: h.Used, Limit: h.Limit, Resets: h.Resets, Host: s.hostTitle()}, now, links)
		key := strings.ToLower(repo) + "|" + d.Key
		if !ok || s.heldSent.recent(key, now) {
			continue
		}
		if _, err := notify.Deliver(ctx, s.Notify, d, r, now); err != nil {
			s.notifyErr("delivering", err)
			return
		}
		// Noted even when nobody new got it: the store already had it
		// (another tick, server copy or a restart) or nobody it is for
		// looks at the repository yet, and either holds for a while.
		s.heldSent.note(key, now)
	}
}

// ciRedHeld says whether the "Tests failed" for e, a CI failure on head,
// waits (ciRedHold) for this server copy's dispatcher to read the head
// (#1381): the failure's webhook forgets the head's no-runner mark
// (forgetCleanup) until the dispatcher reads it again, and the watcher
// often comes first. Only where a dispatcher runs (s.Launch.Held is set)
// and the head is known: otherwise no read is coming, or none can match.
// It stops waiting as soon as the dispatcher has read that head's CI at or
// after the failure (ciReadSince); a head read as no runner is still never
// sent (headNoRunner). After ciRedHold it is sent unless the dispatcher read the head as CI
// that got no runner (it may read only some heads in a run).
func (s *Server) ciRedHeld(e events.Event, head string) bool {
	if s.Launch.Held == nil || head == "" || s.Now().Sub(e.At) >= ciRedHold {
		return false
	}
	return !s.ciReadSince(e.Repo, e.PR, head, e.At)
}

// headNoRunner says whether the dispatcher last read pull request pr's
// head (as headAt gives it, maybe shortened) as CI that got no runner
// (cleanupHead's noRunner): nothing was tested, so "Tests failed" would be
// wrong. It reads nothing; an unknown head ("") is no. The mark is kept
// only after the dispatcher reads the head, and a new failure forgets it
// until then; ciRedHeld holds the failure for one dispatch run so the
// dispatcher reads it first.
func (s *Server) headNoRunner(repo string, pr int, head string) bool {
	if head == "" {
		return false
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.cleanup.get(checkKey(repo, pr))
	return ok && m.kind == noRunner && m.head != "" && head12(m.head) == head12(head)
}

// headAt is the head commit of the pull request of evs[i] (evs newest
// first) when it was recorded, so failing runs count once per commit:
//   - the newest pr_pushed for it at or before evs[i];
//   - with none and no push since either, the pull request's head now
//     (openHead), which is still the one it was opened with;
//   - with a push since but none before, the commit it was opened (or
//     reopened) with, named by that event, when it is kept;
//   - "" when none of these is known (the event's time stands in).
func headAt(evs []events.Event, i int, openHead func(pr int) string) string {
	e := evs[i]
	for _, o := range evs[i:] {
		if o.PR == e.PR && o.Kind == events.PRPushed && !o.At.After(e.At) {
			return o.Detail
		}
	}
	pushedSince := false
	for _, o := range evs[:i] {
		if o.PR == e.PR && o.Kind == events.PRPushed {
			pushedSince = true
			break
		}
	}
	if !pushedSince {
		if h := openHead(e.PR); h != "" {
			return h
		}
	}
	for _, o := range evs[i:] {
		if o.PR == e.PR && (o.Kind == events.PROpened || o.Kind == events.PRReopened) && !o.At.After(e.At) {
			return o.Kind + "@" + o.At.UTC().Format(time.RFC3339Nano)
		}
	}
	return ""
}

// reviewerWritesOn says a review from login on pull request pr counts
// as a verdict in repo, as for the merge rules and hand-outs
// (reviewCounts): it is one of the repository's trusted reviewer bots
// ("…[bot]"), or an account with write access now. A trusted reviewer
// that isn't a bot counts only while it has write access, as in the merge
// rules (#1652): someone else could take over a renamed or deleted login.
// An answer Mergepace can't get counts as no (fail closed), so anyone can
// review a public repository's pull requests but only those who write
// there reach its followers. With Only another person on, as in the merge
// rules (builtBy), a review on pr by one of who built it doesn't count,
// nor one on a pull request whose builders aren't known (builderReview,
// fail closed, #2124): login's reviews on pr (reviews, as builtOf takes
// them: builders kept for another head aren't known), builders matched by
// account ID first (#1989). rid reads repo's current ID (repoIDOnce: once
// per notification pass). login's access and account ID come from one
// lookup, made only when needed.
func (s *Server) reviewerWritesOn(ctx context.Context, repo string, rid func() repoIDRead, login string, pr int, reviews []reviewOn) bool {
	login = strings.TrimSpace(login)
	if login == "" {
		return false
	}
	// Rules that can't be read now (policyAt): Only another person
	// counts as on with no builder known, so no review counts (fail
	// closed, #2124).
	policy, perr := s.policyAt(ctx, repo, rid)
	if settingsStop(perr) {
		return false
	}
	var perm string
	var id int64
	var err error
	looked := false
	look := func() {
		if looked {
			return
		}
		looked = true
		switch {
		case s.GitHub == nil:
			err = errors.New("no GitHub client")
		case s.App != nil:
			perm, id, err = s.permissionWithID(ctx, login, 0, repo, false, true)
		default:
			owner, name, _ := strings.Cut(repo, "/")
			perm, id, err = s.GitHub.Permission(ctx, owner, name, login)
		}
	}
	idOf := func() int64 {
		if look(); err != nil || id < 0 {
			return 0
		}
		return id
	}
	if policy.Review.OtherPerson && s.builderReview(policy, repo, rid(), pr, login, reviews, idOf, true) {
		return false
	}
	if strings.HasSuffix(strings.ToLower(login), "[bot]") {
		for _, l := range policy.Reviewers {
			if strings.EqualFold(strings.TrimSpace(l), login) {
				return true
			}
		}
	}
	look()
	return err == nil && notify.Writes(perm)
}

// repoIDOnce reads repo's current ID (readRepoID) when first asked, and
// gives that read again after, for one pass over repo's events.
func (s *Server) repoIDOnce(ctx context.Context, repo string) func() repoIDRead {
	return sync.OnceValue(func() repoIDRead { return s.readRepoID(ctx, repo) })
}

// policyAt is policyChecked for the ID rid reads: the same rules, without
// reading the ID again.
func (s *Server) policyAt(ctx context.Context, repo string, rid func() repoIDRead) (mergerule.Policy, error) {
	return s.policyCheckedAt(ctx, repo, rid)
}

// notifyAccess is a viewer's or follower's access to the repository now (an
// alert goes only to people who still write there, a follow's changes only
// to people who can still read it). It is looked up through the GitHub App
// or, without it, with the server's own GitHub token; an answer Mergepace
// can't get is an error, so the person is left out (fail closed).
func (s *Server) notifyAccess(ctx context.Context, v notify.Viewer) (string, error) {
	if s.App != nil {
		return s.permission(ctx, v.Login, v.Person, v.Repo, false)
	}
	return s.tokenPermission(ctx, v.Login, v.Person, v.Repo)
}

// tokenPermission is a person's access to repo asked with the server's
// GitHub token (no GitHub App), kept for permTTL like the App's answers
// (under keys of its own) and shared by lookups running at once. The
// answer must be about the same account (userID), or it is "none".
func (s *Server) tokenPermission(ctx context.Context, login string, userID int64, repo string) (string, error) {
	if s.GitHub == nil {
		return "", errors.New("no GitHub client")
	}
	key := "token|" + permKey(login, userID, repo, false)
	now := s.Now()
	s.permMu.Lock()
	if e, ok := s.permsCache().Get(key); ok && now.Sub(e.at) < permTTL {
		s.permMu.Unlock()
		return e.perm, nil
	}
	s.permMu.Unlock()
	return s.sharedLookupCtx(ctx, key, func() (string, error) {
		owner, name, _ := strings.Cut(repo, "/")
		perm, id, err := s.GitHub.Permission(ctx, owner, name, login)
		if err != nil {
			return "", err
		}
		if id != userID {
			perm = "none"
		}
		s.permMu.Lock()
		if e, ok := s.permsCache().Get(key); !ok || !now.Before(e.at) {
			s.permsCache().Put(key, permEntry{perm: perm, at: now})
		}
		s.permMu.Unlock()
		return perm, nil
	})
}

// ---- Following ---------------------------------------------------------

// followErr is a follow refused, in words for the person.
type followErr struct{ msg string }

func (e *followErr) Error() string { return e.msg }

// follow starts (or renews, for another FollowFor) person's follow of pull
// request pr in repo. The pull request must be open. The caller has
// checked that the person can see repo.
func (s *Server) follow(ctx context.Context, login string, person int64, repo string, pr int) (notify.Follow, error) {
	if pr <= 0 {
		return notify.Follow{}, &followErr{"Say which pull request to follow: its number, e.g. 12."}
	}
	if s.Router != nil {
		open, err := s.Router.OpenPulls(ctx, repo)
		if err != nil {
			return notify.Follow{}, &followErr{"Couldn't read the open pull requests on " + repo + ". Try again in a minute."}
		}
		found := false
		for _, p := range open {
			found = found || p.Number == pr
		}
		if !found {
			return notify.Follow{}, &followErr{fmt.Sprintf("There's no open pull request #%d in %s: it may be merged or closed, or the number is wrong.", pr, repo)}
		}
	}
	now := s.Now()
	f := notify.Follow{Person: person, Login: login, Repo: repo, PR: pr, Since: now, Ends: now.Add(notify.FollowFor)}
	if err := s.Notify.AddFollow(ctx, f, now); err != nil {
		if errors.Is(err, notify.ErrTooManyFollows) {
			return notify.Follow{}, &followErr{err.Error()}
		}
		if errors.Is(err, ErrNoDatabase) {
			return notify.Follow{}, &followErr{"Mergepace can't reach its database right now. Try again in a minute."}
		}
		return notify.Follow{}, err
	}
	return f, nil
}

// followPage is POST /r/{owner}/{name}/follow (and …/unfollow): the
// "Follow" button on a pull request row. It goes back to where it was
// pressed. Following needs the person to see the repository; unfollowing
// doesn't.
func (s *Server) followPage(w http.ResponseWriter, r *http.Request) {
	// Unfollow only deletes the person's own follow, so it works even after
	// they lost access to the repository (pathRepo would refuse it).
	unfollow := strings.HasSuffix(r.URL.Path, "/unfollow")
	// A press on Notifications swaps the notes block (htmx drops any other
	// answer), so every refusal is said inside it.
	fromNotes := isHX(r) && r.PostFormValue("from") == "notifications"
	refuse := func(msg string, code int) {
		if fromNotes {
			s.renderNotes(w, r, msg)
			return
		}
		http.Error(w, msg, code)
	}
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	if !validRepo(repo) {
		if fromNotes {
			s.renderNotes(w, r, "There's no repository at that address. Reload the page and try again.")
			return
		}
		s.notFound(w, r)
		return
	}
	if !unfollow {
		var ok bool
		if repo, ok = s.pathRepo(w, r); !ok {
			return
		}
	}
	login, person := s.notifyPerson(r)
	if person == 0 {
		refuse("Following pull requests needs sign-in with GitHub and Mergepace's database.", http.StatusNotFound)
		return
	}
	pr, _ := strconv.Atoi(r.PostFormValue("pr"))
	var err error
	if unfollow {
		if pr <= 0 {
			err = &followErr{"Say which pull request to stop following: its number, e.g. 12."}
		} else {
			_, err = s.Notify.EndFollow(r.Context(), person, repo, pr)
		}
	} else {
		_, err = s.follow(r.Context(), login, person, repo, pr)
	}
	if err != nil {
		var fe *followErr
		msg, code := "Couldn't save that. Try again in a minute.", http.StatusInternalServerError
		if errors.As(err, &fe) {
			msg, code = fe.msg, http.StatusConflict
		} else {
			s.Log.Error("follow", "repo", repo, "err", err)
		}
		refuse(msg, code)
		return
	}
	if fromNotes {
		s.renderNotes(w, r, "")
		return
	}
	back := "/r/" + repo + "/tasks"
	if r.PostFormValue("from") == "notifications" {
		back = needsPath
	}
	if p, ok := taskBackPath(r, repo); ok { // pressed on the task page (#192)
		back = p
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// followedIn is which pull requests in repo the person on r follows (nil
// when notifications are off or the store can't answer).
func (s *Server) followedIn(r *http.Request, repo string) map[int]bool {
	_, person := s.notifyPerson(r)
	if person == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	fs, err := s.Notify.Follows(ctx, person, s.Now())
	if err != nil {
		return nil
	}
	out := map[int]bool{}
	for _, f := range fs {
		if strings.EqualFold(f.Repo, repo) {
			out[f.PR] = true
		}
	}
	return out
}

// ---- The page ----------------------------------------------------------

// notesPage is the Needs you page.
type notesPage struct {
	// Mine are the person's repositories as this page read them just now, never
	// the last known list: a task's panel opens only in one of them.
	Mine  []string
	Items []notify.Item
	Rows  []noteRow
	// NeedRows are the rows that need the person, FixedRows the rest (news
	// and fixed items, folded under More); Fixed counts the latter and
	// FixedFirst names the first few, for the fold's one line.
	NeedRows, FixedRows []noteRow
	Fixed               int
	FixedFirst          string
	Answer              string
	// Groups are the things that need the person, by repository (most
	// first), then those that aren't one repository's: the pill's number,
	// added up. First is the ID of the first, whose main button is the
	// page's filled one.
	Groups  []needslist.Group
	First   string
	Follows []notify.Follow
	// Said is what a press on this page did, or why it didn't
	// (needsAnswer), for the page's #said.
	Said template.HTML
	// NeedUI, FixedUI and FollowUI are the same lists as shared rows.
	NeedUI, FixedUI, FollowUI []uiRow
	Err                       string
	Most                      int
	Unread                    int
	// Problem is what went wrong with the press that swapped the block
	// (said inside it: htmx drops other answers).
	Problem string
	// Email is the card "Email me" (notify_email.go), drawn in Settings.
	Email *emailCard
	// Confirm is the page an emailed link opens: only that card.
	Confirm *emailCard
}

// noteRow is one line of "Latest": the notification, whether it still needs
// the person, and its one action, which leads to where the thing is dealt
// with (the setting's one home; docs/design/ui, "Patterns for every page").
type noteRow struct {
	notify.Item
	Open        bool
	Home, Label string
	// Keep: the line has "Keep it" (a looser change, #3131).
	Keep bool
	// Why is the why page of the pull request the line is about; Undo the
	// Undo this merge page, for a merge Mergepace made that nobody undid
	// (both "" when the line has none).
	Why, Undo string
}

// Head is the page's title and its question.
func (*notesPage) Head() ui.PageHead {
	return ui.PageHead{Title: "Needs you", Line: "What waits for you, everywhere?"}
}

// MarkRead clears what is new.
func (*notesPage) MarkRead() *uiAction {
	return &uiAction{Label: "Mark all read", Post: "/notifications/read", Target: "#notes"}
}

// noteUIRows makes the shared rows of notification lines: the text with
// local times, the repository and when, a pill saying if it still needs
// the person, "Keep it" when it has one and the one action to open it.
func noteUIRows(rows []noteRow) []uiRow {
	out := make([]uiRow, 0, len(rows))
	for _, r := range rows {
		pill := &uiPill{Text: "✓ Resolved", Tone: toneOK}
		if r.Open {
			pill = &uiPill{Text: "Needs you", Tone: toneWarn}
		}
		u := uiRow{
			Title: r.Text, Times: true, New: r.New, Pill: pill,
			LineHTML: cells(cellText(r.Repo+" · "), when(r.At)),
			Data:     []uiField{{Name: "kind", Value: r.Kind}, {Name: "open", Value: strconv.FormatBool(r.Open)}},
			Action:   &uiAction{Label: r.Label, Href: r.Home},
		}
		if r.Why != "" {
			u.Also = append(u.Also, needWhy(r.Why))
		}
		if r.Undo != "" {
			u.Also = append(u.Also, &uiAction{Label: "Undo this merge", Href: r.Undo, Danger: true})
		}
		if r.Keep {
			u.Also = append([]*uiAction{{Label: "Keep it", Post: "/notifications/keep", Target: "#notes", Fields: []uiField{{Name: "id", Value: strconv.FormatInt(int64(r.ID), 10)}}}}, u.Also...)
		}
		out = append(out, u)
	}
	return out
}

// followUIRows makes the shared rows of the pull requests a person follows.
func followUIRows(fs []notify.Follow) []uiRow {
	out := make([]uiRow, 0, len(fs))
	for _, f := range fs {
		out = append(out, uiRow{
			Title: "Pull request #" + strconv.Itoa(f.PR) + " in " + f.Repo, Href: whyPRPath(f.Repo, f.PR),
			LineHTML: cells(cellText("Until "), when(f.Ends), cellText(", or until it merges or closes")),
			Action: &uiAction{Label: "Unfollow", Post: "/r/" + f.Repo + "/unfollow", Target: "#notes",
				Aria:   "Stop following #" + strconv.Itoa(f.PR) + " in " + f.Repo,
				Fields: []uiField{{Name: "pr", Value: strconv.Itoa(f.PR)}, {Name: "from", Value: "notifications"}}},
		})
	}
	return out
}

// noteOpen says which kinds can still need a person; the rest are news that
// needs nothing: a merge, a close, a fix. A line of these kinds counts as
// open only while its repository has a Needs-you item now (noteRows), so
// the answer and the rows never disagree with Overview.
var noteOpen = map[string]bool{
	notify.KindChangesAsked: true, notify.KindCIRed: true, notify.KindStuck: true,
	notify.KindCINotRun: true, notify.KindOtherCheckFailed: true,
	notify.KindMainRed: true, notify.KindPaused: true, notify.KindLauncherBroken: true,
	notify.KindCINotStarted: true, notify.KindDeployMissing: true,
	notify.KindBudgetNear: true, notify.KindBudgetUsedUp: true, notify.KindLimitHeld: true,
	notify.KindSecurity: true,
}

// needyRepos is how many things each repository (lower case) has that can
// keep an alert about it open: its own, not the "Looser:" changes (of
// alerts, the person's), which are alerts themselves, nor what is Shared.
func needyRepos(l needslist.List, alerts []notify.Item) map[string]int {
	by, looser := map[string]int{}, map[string]bool{}
	for _, a := range alerts {
		if a.Kind == notify.KindSettingsLooser {
			looser[looserItemID(a)] = true
		}
	}
	for _, it := range l.Items {
		if !it.Shared && !looser[it.ID] {
			by[strings.ToLower(it.Repo)]++
		}
	}
	return by
}

// noteRows adds the state and the one action to each notification.
func noteRows(items []notify.Item, needy map[string]int, now time.Time) []noteRow {
	out := make([]noteRow, 0, len(items))
	for _, it := range items {
		r := noteRow{Item: it, Open: noteOpen[it.Kind] && needy[strings.ToLower(it.Repo)] > 0}
		repo := "/r/" + it.Repo
		switch it.Kind {
		case notify.KindOperatorCase:
			// Names no repository, and the Cases list is where what needs
			// the operator stays true, so the line is a pointer and never
			// a to-do that outlives its case. Its button opens the case.
			r.Home, r.Label = it.Link, "Open the case"
			if r.Home == "" {
				r.Home = "/admin"
			}
			if strings.HasSuffix(it.Link, notify.OperatorOrgsPath) {
				r.Label = "See the workspaces"
			}
		case notify.KindReportAnswer:
			// Names no repository: its button opens the person's report.
			r.Home, r.Label = it.Link, "Read the answer"
			if r.Home == "" {
				r.Home = "/support"
			}
		case notify.KindSettingsLooser:
			// Needs every admin until they keep it or undo it, whatever
			// Needs you says; Undo leads to Settings › What changed here.
			r.Open, r.Keep = true, true
			r.Home, r.Label = changesAt(it.Repo), "Undo"
			if it.Link != "" && !strings.HasSuffix(it.Link, "/rules#recent-changes") { // where they were
				r.Home = it.Link
			}
		case notify.KindSuggestionApplied:
			// News, not a to-do: Undo leads to the Report's line for the
			// change, where it is one press.
			r.Home, r.Label = weekrows.At(repo, 0, "applied"), "Undo"
			if it.Link != "" {
				r.Home = it.Link
			}
			// After suggestUndoFor the Report has nothing left to undo.
			if now.Sub(it.At) > suggestUndoFor {
				r.Label = "Open"
			}
		case notify.KindAwayBack:
			// The button opens the "Looser:" question on the repository's
			// page (away.go); nothing loosens until the yes button.
			r.Home, r.Label = repo+"#away-back", "See what gets looser"
		case notify.KindBudgetNear, notify.KindBudgetUsedUp: // the agent starts of a day
			r.Home, r.Label = repo+"/agents?open=z_starts", "Agent starts a day"
		case notify.KindLimitHeld:
			r.Home, r.Label = repo+"/agents?open=atonce", "Agents at once"
		case notify.KindModelChecksUsedUp:
			r.Home, r.Label = repo+"/agents?open=helper", "AI helper"
		case notify.KindLauncherBroken, notify.KindLauncherFixed:
			r.Home, r.Label = repo+"/agents?open=connections", "Connections"
		default:
			if it.PR > 0 && it.Link != "" {
				r.Home, r.Label = it.Link, "Pull request"
			} else {
				r.Home, r.Label = repo, "Today"
			}
		}
		out = append(out, r)
	}
	return out
}

// closeOver closes the rows (noteRows' of items, in the same order) whose
// problem ended, and login's own "Looser:" changes: they show under More,
// with "Undo" still on a looser change.
func closeOver(rows []noteRow, items []notify.Item, login string, now time.Time, facts func(repo string) notify.Facts) {
	over := notify.Over(items, now, facts)
	for i := range rows {
		if over[i] {
			rows[i].Open = false
		}
		if notify.OwnLooser(items[i], login) {
			rows[i].Open, rows[i].Keep = false, false
		}
	}
}

// noteFacts is what repo's alerts are about, from what is kept or saved:
// the pause, Today's cards, the deploy fact and the events. It never reads
// the code host; what isn't known keeps its alert open.
func noteFacts(ctx context.Context, s *Server, repo string) notify.Facts {
	if repo == "" {
		return notify.Facts{} // operator cases name no repository
	}
	f := notify.Facts{Ended: notify.EndedPulls(slices.Concat(s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo)))}
	if st, ok := s.settingsShown(ctx, repo); ok {
		f.Paused = notify.Known(st.PausedAt(s.Now()) != nil, true)
	}
	if d, has := todaySnap.held(s, repo); has && d.Err == "" && !d.Limited && !d.Removed {
		f.CIBlocked = notify.Known(slices.ContainsFunc(d.Stuck, func(l stuckLine) bool { return l.Kind == stuck.CINotStarted }), true)
	}
	if s.Deploys != nil {
		if d, found, err := s.Deploys.DeployFact(ctx, repo); err == nil && found {
			f.Deployed, f.Deploys = d.LastDeploy, notify.Known(d.Follows(s.Now()), true)
		}
	}
	return f
}

// noteWhyLinks adds to each line about a pull request its why page, and to
// a merge Mergepace made that nobody undid "Undo this merge" (which asks
// first). It reads only saved events (undoFacts) and posts nothing.
func (s *Server) noteWhyLinks(rows []noteRow) {
	for i := range rows {
		r := &rows[i]
		if r.PR <= 0 {
			continue
		}
		r.Why = whyPRPath(r.Repo, r.PR)
		if r.Kind == notify.KindMerged {
			if u := s.undoFacts(r.Repo, r.PR); u.Refused == "" && u.Revert == 0 {
				r.Undo = undoMergePath(r.Repo, r.PR)
			}
		}
	}
}

// looserNeedRows are the unconfirmed "Looser:" changes of repo for the
// signed-in person: the same lines /notifications lists under Needs you
// (noteRows makes both), for Today › Needs you. Keep it on Today comes
// back to the repository's page. Nothing without sign-in or a database.
func (s *Server) looserNeedRows(ctx context.Context, r *http.Request, repo string) []noteRow {
	return s.looserRows(ctx, r, func(it notify.Item) bool { return strings.EqualFold(it.Repo, repo) })
}

// looserRows are the "Looser:" changes that wait for the signed-in person
// to confirm, of those keep says to, as looserNeedRows makes them: one read
// for every repository. A change they made themselves isn't one: they saw
// what gets looser when they saved it (notify.OwnLooser).
func (s *Server) looserRows(ctx context.Context, r *http.Request, keep func(notify.Item) bool) []noteRow {
	login, person := s.notifyPerson(r)
	if person == 0 {
		return nil
	}
	now := s.Now()
	items, err := notify.List(ctx, s.Notify, person, notifyShown, now)
	if err != nil {
		return nil
	}
	var mine []notify.Item
	for _, it := range items {
		if it.Kind == notify.KindSettingsLooser && keep(it) && !notify.OwnLooser(it, login) {
			mine = append(mine, it)
		}
	}
	return noteRows(mine, nil, now)
}

// needsGroups are the items of the page as it draws them. They are Today's,
// with the same buttons; one that reads Today's cards again leads there.
func needsGroups(repos []string, needs needslist.List) []needslist.Group {
	groups := needs.Groups(repos)
	for g := range groups {
		for i := range groups[g].Items {
			it := &groups[g].Items[i]
			if it.Do != nil && it.Do.Get != "" {
				link := *it.Do // the kept one is shared
				link.Get, link.Target, link.Swap = "", "", ""
				it.Do = &link
			}
		}
	}
	return groups
}

// primaryIf is a drawn as the page's filled button when on.
func primaryIf(a *uiAction, on bool) *uiAction {
	c := *a
	c.Primary = on && !a.Danger
	return &c
}

// onNeedsPage says a press was made on Needs you, whose items have Today's
// own buttons: what answers it is this page's list.
func onNeedsPage(r *http.Request) bool {
	at, err := url.Parse(hxBackTo(r))
	return err == nil && at.Path == needsPath
}

// needsAnswer answers a press of one of Today's buttons on Needs you: what a
// says it did, and the list as it is now.
func needsAnswer(s *Server, w http.ResponseWriter, r *http.Request, a liveAnswer) bool {
	s.needLinesStale(a.Repo)
	said, err := s.partial("repo", "livesaid", a)
	if err != nil {
		s.Log.Error("needs you: drawing an answer", "repo", a.Repo, "err", err)
	}
	s.renderNotesSaid(w, r, "", said)
	return true
}

// noteAnswer is the card's plain answer, from the list's count.
func noteAnswer(open int) string {
	switch open {
	case 0:
		return "Nothing needs you"
	case 1:
		return "1 needs you"
	}
	return strconv.Itoa(open) + " need you"
}

// foldNoteRows splits rows into those that need the person and the fixed or
// news ones, and says the first few of the latter in a line (at most three,
// each cut short).
func foldNoteRows(rows []noteRow) (need, fixed []noteRow, first string) {
	// Lines of one kind about one thing show once, as the newest (rows are
	// newest first): a second "used up" or "stopped starting" line for the
	// same repository adds nothing (#4138).
	type same struct {
		repo, kind string
		pr         int
		open       bool
	}
	seen := map[same]bool{}
	for _, r := range rows {
		// A looser change always shows: each one is something to confirm.
		if r.Kind != "" && r.Kind != notify.KindSettingsLooser {
			k := same{r.Repo, r.Kind, r.PR, r.Open}
			if seen[k] {
				continue
			}
			seen[k] = true
		}
		if r.Open {
			need = append(need, r)
		} else {
			fixed = append(fixed, r)
		}
	}
	var names []string
	for _, r := range fixed {
		if len(names) == 3 {
			break
		}
		t := []rune(strings.TrimSpace(r.Text))
		if len(t) > 40 {
			t = append(t[:39], '…')
		}
		names = append(names, string(t))
	}
	return need, fixed, strings.Join(names, ", ")
}

// needsPath is the address of Needs you. /notifications, its old one, leads
// there with its query (notificationsMoved).
const needsPath = "/needs"

func notificationsMoved(w http.ResponseWriter, r *http.Request) {
	to := url.URL{Path: needsPath, RawQuery: r.URL.RawQuery}
	http.Redirect(w, r, to.String(), http.StatusSeeOther)
}

// needsPage is GET /needs: what needs the person, by repository, then what
// they were told, newest first, and the pull requests they follow. Unread
// lines are marked; "Mark all read" (markReadPage) clears them.
func (s *Server) needsPage(w http.ResponseWriter, r *http.Request) {
	s.renderNotes(w, r, "")
}

// renderNotes answers with the whole page, or, for an htmx press (Mark all
// read, Unfollow), with the notes block only. problem is said at its top.
func (s *Server) renderNotes(w http.ResponseWriter, r *http.Request, problem string) {
	s.renderNotesSaid(w, r, problem, "")
}

// renderNotesSaid is renderNotes with what a press here did (needsAnswer).
func (s *Server) renderNotesSaid(w http.ResponseWriter, r *http.Request, problem string, said template.HTML) {
	login, person := s.notifyPerson(r)
	d := pageData{Title: "Needs you", Notes: &notesPage{Most: notify.MaxFollows, Problem: problem, Said: said}}
	block := "notes"
	if said != "" {
		block = "needsanswer"
	}
	if person == 0 {
		d.Notes.Err = "Notifications need sign-in with GitHub and Mergepace's database. Ask whoever runs this server to turn them on."
		if s.serverAdmin(r) {
			d.Notes.Err = "Notifications need sign-in with GitHub and Mergepace's database (DATABASE_URL). Set them up and restart the server."
		}
		if !s.renderHX(w, r, "needs", block, s.page(r, d)) {
			s.render(w, "needs", "layout.html", s.page(r, d))
		}
		return
	}
	now := s.Now()
	var list *needslist.List
	items, err := notify.List(r.Context(), s.Notify, person, notifyShown, now)
	if err == nil {
		d.Notes.Items = items
		mine := s.myReposNow(r)
		d.Notes.Mine = mine
		needs := needsList(r.Context(), s, r, mine, nil)
		list = &needs
		needy := needyRepos(needs, items)
		needsReadAgain(s, r, mine, needy)
		d.Notes.Rows = noteRows(items, needy, now)
		closeOver(d.Notes.Rows, items, login, now, func(repo string) notify.Facts { return noteFacts(r.Context(), s, repo) })
		// A looser change of a repository not listed now isn't in the
		// list, so it asks nothing here either; Keep it and Undo stay.
		for i, row := range d.Notes.Rows {
			if row.Kind == notify.KindSettingsLooser && !containsFold(mine, row.Repo) {
				d.Notes.Rows[i].Open = false
			}
		}
		s.noteWhyLinks(d.Notes.Rows)
		d.Notes.NeedRows, d.Notes.FixedRows, d.Notes.FixedFirst = foldNoteRows(d.Notes.Rows)
		// An open looser change is an item above, with the same buttons.
		d.Notes.NeedRows = slices.DeleteFunc(d.Notes.NeedRows, func(n noteRow) bool { return n.Kind == notify.KindSettingsLooser })
		// The heading is the pill's number, and the rows under it add up
		// to it: all three are this one list.
		d.Notes.Groups, d.Notes.Answer = needsGroups(mine, needs), noteAnswer(needs.Count())
		if len(d.Notes.Groups) > 0 {
			d.Notes.First = d.Notes.Groups[0].Items[0].ID
		}
		d.Notes.Fixed = len(d.Notes.FixedRows)
		for _, it := range items {
			if it.New {
				d.Notes.Unread++
			}
		}
		d.Notes.Follows, err = s.Notify.Follows(r.Context(), person, now)
		d.Notes.NeedUI, d.Notes.FixedUI = noteUIRows(d.Notes.NeedRows), noteUIRows(d.Notes.FixedRows)
		d.Notes.FollowUI = followUIRows(d.Notes.Follows)
	}
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Error("notifications page", "err", err)
		}
		d.Notes.Err = "Mergepace can't read your notifications right now. Reload in a minute."
	}
	pd := s.page(r, d)
	pd.Head.Bell = pd.Head.Bell.counting(list)
	if !s.renderHX(w, r, "needs", block, pd) {
		s.render(w, "needs", "layout.html", pd)
	}
}

// markReadPage is POST /notifications/read: "Mark all read". It moves the
// person's read time to now, never back, and goes back to the list.
func (s *Server) markReadPage(w http.ResponseWriter, r *http.Request) {
	_, person := s.notifyPerson(r)
	if person == 0 {
		http.Error(w, "Notifications need sign-in with GitHub and Mergepace's database.", http.StatusNotFound)
		return
	}
	if err := s.Notify.MarkRead(r.Context(), person, s.Now()); err != nil {
		s.notifyErr("marking read", err)
		if isHX(r) {
			s.renderNotes(w, r, "Couldn't save that. Try again in a minute.")
			return
		}
		http.Error(w, "Couldn't save that. Try again in a minute.", http.StatusInternalServerError)
		return
	}
	if isHX(r) {
		s.renderNotes(w, r, "")
		return
	}
	http.Redirect(w, r, needsPath, http.StatusSeeOther)
}

// keepLooserPage is POST /notifications/keep: "Keep it" on a looser change.
// It clears that notice, and the older ones for the same setting, for this
// person only.
func (s *Server) keepLooserPage(w http.ResponseWriter, r *http.Request) {
	_, person := s.notifyPerson(r)
	if person == 0 {
		http.Error(w, "Notifications need sign-in with GitHub and Mergepace's database.", http.StatusNotFound)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	if _, err := notify.Keep(r.Context(), s.Notify, person, id, s.Now()); err != nil {
		s.notifyErr("keeping a change", err)
		if isHX(r) {
			s.renderNotes(w, r, "Couldn't save that. Try again in a minute.")
			return
		}
		http.Error(w, "Couldn't save that. Try again in a minute.", http.StatusInternalServerError)
		return
	}
	if isHX(r) {
		s.renderNotes(w, r, "")
		return
	}
	// Today's Keep it comes back to its repository's page.
	if back := r.FormValue("back"); strings.HasPrefix(back, "/r/") && !strings.ContainsAny(back, "\\\r\n") && !strings.HasPrefix(back, "//") {
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, needsPath, http.StatusSeeOther)
}

// ---- The API -----------------------------------------------------------

// notificationsAnswer is GET /api/v1/notifications.
type notificationsAnswer struct {
	Notifications []notify.Item `json:"notifications"`
}

// apiNotifications is GET /api/v1/notifications: the newest notifications
// of the person who made the key, for its repositories only (an access
// key's one repository, a worker key's list). ?limit=N (1 to 500, default
// 100).
func (s *Server) apiNotifications(w http.ResponseWriter, r *http.Request) {
	if s.Notify == nil {
		writeErr(w, http.StatusServiceUnavailable, "Notifications are off on this server: they need Mergepace's database (DATABASE_URL) and sign-in with GitHub.")
		return
	}
	c, key := keyClaims(r)
	// A person's own keys only: an access key for one repository, or the
	// worker key mergepace login makes (its repositories). The shared
	// token, start keys and repository-owned keys (handed to a
	// repository's agents or CI, and working on after their maker leaves)
	// belong to no one person.
	personal := key && c.ID != 0 && !c.Owned &&
		((c.Kind == "" && c.Repo != "") || (c.Kind == agenttoken.KindWorker && len(c.Repos) > 0))
	if !personal {
		writeErr(w, http.StatusForbidden, "Notifications are a person's own: call with the key mergepace login made for you while signed in with GitHub, not the server-wide access key, a repository's own key or an agent's start key.")
		return
	}
	serves := func(repo string) bool {
		if c.Kind == agenttoken.KindWorker {
			return c.Serves(repo)
		}
		return strings.EqualFold(repo, c.Repo)
	}
	limit := notifyShown
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > notify.MaxPerPerson {
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(`"limit" must be a number from 1 to %d.`, notify.MaxPerPerson))
			return
		}
		limit = n
	}
	items, err := notify.List(r.Context(), s.Notify, c.ID, notify.MaxPerPerson, s.Now())
	if err != nil {
		if errors.Is(err, ErrNoDatabase) {
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Mergepace can't reach its database right now. Try again in a minute.")
			return
		}
		s.Log.Error("notifications", "err", err)
		writeErr(w, http.StatusInternalServerError, "Couldn't read the notifications. Try again in a minute.")
		return
	}
	out := notificationsAnswer{Notifications: []notify.Item{}}
	for _, it := range items {
		if serves(it.Repo) && len(out.Notifications) < limit {
			out.Notifications = append(out.Notifications, it)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- MCP ---------------------------------------------------------------

// mcpFollow is the connector's follow_pr: from a person's own session, it
// follows a pull request for them. Runs Mergepace started (an agent name
// ending in a start ID) are refused: a role start follows nothing.
func (s *Server) mcpFollow(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		Repo, Agent string
		PR          int
	}
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if _, _, ok := launcher.StartIDFromAgent(strings.TrimSpace(a.Agent)); ok {
		return nil, &mcp.UserError{Msg: "follow_pr is for a person's own session: runs Mergepace started can't follow pull requests. Stop here; your work is tracked already."}
	}
	u := mcpUser(ctx)
	if u == nil || u.ID == 0 {
		return nil, &mcp.UserError{Msg: signInAgain}
	}
	if s.Notify == nil {
		return nil, &mcp.UserError{Msg: "Following pull requests is off on this server: it needs Mergepace's database (DATABASE_URL)."}
	}
	agent, err := optionalAgentName(ctx, a.Agent)
	if err != nil {
		return nil, err
	}
	repo, err := s.pickRepo(ctx, a.Repo, agent, false)
	if err != nil {
		return nil, err
	}
	f, err := s.follow(ctx, u.Login, u.ID, repo, a.PR)
	if err != nil {
		var fe *followErr
		if errors.As(err, &fe) {
			return nil, &mcp.UserError{Msg: fe.msg}
		}
		return nil, err
	}
	return map[string]any{"repo": f.Repo, "pr": f.PR, "ends": f.Ends,
		"text": fmt.Sprintf("Following #%d in %s: you get one notification on each change (merged, closed, changes asked, tests failing, stuck) until it merges or closes, or for 7 days. See them in Mergepace, in the bar at the top.", f.PR, f.Repo)}, nil
}
