package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// ---- Setup at once (#3344) ---------------------------------------------------

// setupQuickWait is how long a plain Setup view waits for its live reads
// before it shows the last answer. The tests' init sets it long, so their
// pages wait as before; setupfast_test.go tests the quick answer with a
// fake clock (setupParts.after).
var setupQuickWait = 300 * time.Millisecond

// setupRefreshWait is how long the page's own refresh (refreshed=1) waits
// for the reads still running; past it, the page keeps the last answer and
// says so.
const setupRefreshWait = 10 * time.Second

// setupReadFor is a live read's own deadline, apart from the request: it
// outlives a view that stopped waiting, so the refresh finds its answer.
const setupReadFor = 20 * time.Second

// setupFreshFor is how new a last answer must be for the page's own
// refresh to show it without reading again: the read the first view
// started (it asks setupReadFor at most) has just finished.
const setupFreshFor = setupReadFor + 10*time.Second

// setupLastFor is how old a last answer may be to be shown while a read is
// still running: past it, the page shows the strict view (setupStrict),
// as who may edit may have changed since.
const setupLastFor = 15 * time.Minute

// setupLastMax is how many last answers are kept (one per repository and
// person); past it, the organization with the most gives up its least
// recently used, never another organization's.
const setupLastMax = 512

// newSetupLast is the last answers' cache, grouped by the key's
// organization (the key starts with the repository, see setupKey).
func newSetupLast() *listcache.LRU[string, setupLive] {
	return listcache.NewLRU[string, setupLive](setupLastMax, setupLastMax, func(k string) string {
		repo, _, _ := strings.Cut(k, "\n")
		return ownerOf(repo)
	})
}

// setupParts are the Setup views' live reads under way and their last
// answers, per repository and person (setupKey): a person's answer is
// never shown to someone else (it holds their buttons and admin rows).
type setupParts struct {
	srv     *Server // counts the reads (goBackground)
	mu      sync.Mutex
	flights map[string]*setupFlight
	last    *listcache.LRU[string, setupLive] // safe on its own, without mu
	// after is the clock a view waits on (time.After); tests set a fake,
	// under mu.
	after func(time.Duration) <-chan time.Time
}

// setupFlight is one live read under way; done closes when v is set.
type setupFlight struct {
	done chan struct{}
	v    setupLive
	ok   bool
}

// setupParts is s's setupParts (one in a running server).
func (s *Server) setupParts() *setupParts {
	return s.per.setupParts.get(func() *setupParts {
		return &setupParts{srv: s, flights: map[string]*setupFlight{}, last: newSetupLast(), after: time.After}
	})
}

// setupQuickView says whether a view may answer from the last answer: a
// plain GET, not the page shown after a button (p), a save (saved= or
// usage=saved, read fresh) or a usage test (usage-test=1, which asks for a
// fresh answer).
func setupQuickView(r *http.Request, p setupProblem) bool {
	q := r.URL.Query()
	return r.Method == http.MethodGet && p.Text == "" && len(p.Links) == 0 && p.Usage == nil &&
		q.Get("saved") == "" && q.Get("usage-test") == "" && q.Get("usage") == ""
}

// setupKey is whose view of repo it is: the repository and the person
// signed in (nobody without sign-in).
func (s *Server) setupKey(r *http.Request, repo string) string {
	login, id := s.userID(r)
	return strings.ToLower(repo) + "\n" + strings.ToLower(login) + "\n" + strconv.FormatInt(id, 10)
}

// setupAtOnce is the Setup tab without waiting on slow reads: the live
// read (setupRead) starts, or joins the one under way for the same person;
// if it isn't done within setupQuickWait (setupRefreshWait for the page's
// own refresh), the view shows the person's last answer, not older than
// setupLastFor, or else the strict view (setupStrict), says it is still
// reading, and asks again once by itself.
func (s *Server) setupAtOnce(r *http.Request, repo string) setupLive {
	ps := s.setupParts()
	key := s.setupKey(r, repo)
	refreshed := r.URL.Query().Get("refreshed") == "1"
	if refreshed && !ps.reading(key) {
		// The read the first view started has finished: its answer is
		// this one, rather than reading all again.
		if v, ok := ps.lastOf(key, s.Now()); ok && s.Now().Sub(v.At) <= setupFreshFor {
			return v
		}
	}
	// The read keeps its own copy of the request: it may outlive this view.
	parent := context.WithoutCancel(r.Context())
	base := r.Clone(parent)
	f := ps.start(key, parent, func(ctx context.Context) setupLive { return s.setupRead(base.WithContext(ctx), repo) })
	wait := setupQuickWait
	if refreshed {
		wait = setupRefreshWait
	} else if v, ok := ps.lastOf(key, s.Now()); ok && s.Now().Sub(v.At) >= time.Minute {
		wait = 0 // after a pause the reads are due again: never quick
	}
	select {
	case <-f.done:
		if f.ok {
			return f.v
		}
	case <-ps.clock()(wait):
	case <-r.Context().Done():
	}
	select {
	case <-f.done: // it may have finished as the wait ended
		if f.ok {
			return f.v
		}
	default:
	}
	v, ok := ps.lastOf(key, s.Now())
	if !ok {
		v = s.setupStrict(r, repo)
	}
	v.Page = v.Page.clone()
	v.Page.Reading, v.Page.Refresh, v.Page.From = !refreshed, !refreshed, v.At
	v.Page.Failed = refreshed
	v.Page.Strict = !ok
	return v
}

// start is the live read under way for key, or a new one running fn on
// its own deadline (setupReadFor) under parent, which never ends by itself.
// Its answer is kept as key's last.
func (ps *setupParts) start(key string, parent context.Context, fn func(context.Context) setupLive) *setupFlight {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if f, ok := ps.flights[key]; ok {
		return f
	}
	f := &setupFlight{done: make(chan struct{})}
	ps.flights[key] = f
	ps.srv.goBackground("setup page read", func() {
		ctx, cancel := context.WithTimeout(parent, setupReadFor)
		defer cancel()
		defer func() {
			ps.mu.Lock()
			delete(ps.flights, key)
			if f.ok {
				ps.keep(key, f.v)
			}
			ps.mu.Unlock()
			close(f.done)
		}()
		f.v = fn(ctx)
		f.ok = true
	})
	return f
}

// reading says whether a live read for key is under way.
func (ps *setupParts) reading(key string) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	_, ok := ps.flights[key]
	return ok
}

// clock is what a view waits on (after).
func (ps *setupParts) clock() func(time.Duration) <-chan time.Time {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.after
}

// keep is v as key's last answer, the least recently used one of the
// fullest organization dropped past setupLastMax.
func (ps *setupParts) keep(key string, v setupLive) {
	ps.last.Put(key, v)
}

// lastOf is key's last answer, when it isn't older than setupLastFor.
func (ps *setupParts) lastOf(key string, now time.Time) (setupLive, bool) {
	v, ok := ps.last.Get(key)
	if !ok || now.Sub(v.At) > setupLastFor || v.At.After(now) {
		return setupLive{}, false
	}
	return v, true
}

// setupStrict is the Setup part from what this copy holds in memory only,
// for a view with no last answer while its reads run: the latest check's
// rows (the task label's left out unless the repository's ID is kept, as
// setupTab counts it), and nothing that depends on a read not done yet:
// no buttons (who may edit isn't known), no admin lines, no first run.
func (s *Server) setupStrict(r *http.Request, repo string) setupLive {
	v := setupLive{At: s.Now()}
	sd := setupData{Repo: repo, NoApp: s.Setup == nil}
	if s.Setup != nil {
		if rows, checked, ok := s.Setup.Latest(repo); ok {
			ctx := keptIDsOnly(r.Context())
			if s.setupIDStop(ctx, repo) != nil {
				rows = withoutLabelRow(rows)
			}
			if row, gap := s.agentPlanRow(repo); gap {
				rows = append(slices.Clone(rows), row)
			}
			putOff := s.putOff(ctx, repo)
			if row, ok := s.agentsTakeTasksRow(ctx, repo, putOff); ok {
				rows = append(slices.Clone(rows), row)
			}
			rows = s.withNoTestsWaiting(ctx, repo, rows)
			sd = setupRows(s.webBase(), repo, s.ciDocsURL(), rows, setupCan{}, putOff)
			sd.bind(s)
			sd.Repo, sd.Checked, sd.Ready, sd.CanEdit = repo, checked, true, false
			if len(sd.Todo) == 0 {
				// Steps still being read may be left: never "All set".
				// The reading notice says "Still reading" once.
				sd.Headline = "Some steps aren't read yet"
			}
		}
	}
	v.Page = sd
	return v
}

// setupIDStop is the error that stops the Setup page's settings while
// repo's current ID can't be read (settingsStop), or nil. Under
// keptIDsOnly an ID not kept in memory counts as one that can't be read.
func (s *Server) setupIDStop(ctx context.Context, repo string) error {
	if s.Settings == nil {
		return nil
	}
	if _, _, err := s.settingsChecked(ctx, repo); settingsStop(err) {
		return err
	}
	return nil
}
