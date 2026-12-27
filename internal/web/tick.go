package web

// Background work driven by requests (#4895, part 2: #4899). The server
// holds one due-work scheduler (internal/duework); the jobs of every
// background loop register on it (UseDueWork). It runs from two places:
//   - POST /internal/tick, called every minute by the host's own scheduler
//     (Cloud Scheduler, cron, a GitHub Actions schedule) with
//     MERGEPACE_TICK_SECRET as a bearer token: it runs due work within
//     tickBudget;
//   - in requests mode (MERGEPACE_BACKGROUND=requests), every normal
//     request, which runs a slice of due work (sliceBudget) before its
//     handler returns: a host that bills per request takes the CPU away
//     once the reply is finished, so work left for after it would stall.

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/integration"
	signature "github.com/mergepace/mergepace/internal/integration/sign"
)

// TickPath is the tick's address.
const TickPath = "/internal/tick"

const (
	// tickBudget is how long one tick starts new due work: well under a
	// host's request timeout (Cloud Run's is 5 minutes by default, most
	// schedulers wait a minute or more).
	tickBudget = 20 * time.Second
	// sliceBudget is how long a request starts new due work, in requests
	// mode: a small slice, so a page stays quick.
	sliceBudget = 200 * time.Millisecond
	// dueRunLimit bounds a tick's whole run: due work is started only
	// within its budget, and a job that started is never cut short before
	// this. A request's slice is bounded tighter: by sliceBudget itself.
	dueRunLimit = tickBudget + 10*time.Second
)

// UseDueWork gives the server its due-work scheduler, on which the
// background jobs register. Call it once, before serving. The replay beat
// is not a job on it: it beats this copy's own in-memory reads (beatReads).
func (s *Server) UseDueWork(d *duework.Scheduler) error {
	if d == nil {
		return nil
	}
	s.Due = d
	if s.BranchPushes != nil { // nothing else remembers a saved branch
		if err := d.Register(savedBranchesJob(s)); err != nil {
			return err
		}
	}
	return s.registerSweepJob()
}

// requestsMode reports whether background work runs only from requests.
func (s *Server) requestsMode() bool { return s.Background == duework.Requests }

// beatReads is the replay beat in requests mode, where no ticker runs: it
// writes the shared row of each read this copy runs whose last write is
// replayBeatEvery old, so the other copies know it still reads. Each copy
// beats only its own reads, which live in its memory, so it is no shared
// job: a pair leased by another copy could never beat them. The tick and
// each slice call it before their due work.
func (s *Server) beatReads() {
	if !s.requestsMode() {
		return
	}
	now := s.Now()
	s.mu.Lock()
	var beating []*job
	for _, j := range s.jobs {
		if j.beating && j.shared && now.Sub(j.wrote) >= replayBeatEvery {
			beating = append(beating, j)
		}
	}
	s.mu.Unlock()
	for _, j := range beating {
		s.share(j, true)
	}
}

// tickAnswer is the tick's short summary: how many jobs ran (failed: how
// many of them failed), how many it read as due but left for the next
// tick (more: perhaps more past what it read), and why it stopped.
type tickAnswer struct {
	Ran      int    `json:"ran"`
	Failed   int    `json:"failed"`
	StillDue int    `json:"still_due"`
	More     bool   `json:"more,omitempty"`
	Stopped  string `json:"stopped"`
	TookMS   int64  `json:"took_ms"`
	Error    string `json:"error,omitempty"`
}

// msgTickNoDatabase is the tick's answer on a server without a database,
// where background work has nowhere to be saved.
const msgTickNoDatabase = "Background work needs a database: set DATABASE_URL, then call the tick again."

// msgTickFailed is the tick's answer when some work couldn't be read or
// saved: the server log says which.
const msgTickFailed = "Some background work couldn't be read or saved. It is tried again at the next tick; the server log says why."

// tick is POST /internal/tick: it runs due work for up to tickBudget and
// answers with a short summary. It is off (404) until MERGEPACE_TICK_SECRET
// is set, and needs it as a bearer token (401 without it, with no detail).
func (s *Server) tick(w http.ResponseWriter, r *http.Request) {
	if s.TickSecret == "" {
		http.NotFound(w, r)
		return
	}
	// The scheme is case-insensitive (RFC 7235); the token is not.
	scheme, got, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || !signature.TokenEqual([]byte(s.TickSecret), []byte(got)) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	if s.Due == nil {
		writeErr(w, http.StatusServiceUnavailable, msgTickNoDatabase)
		return
	}
	start := s.Now()
	s.lastTick.Store(start.UnixNano())
	s.beatReads()
	rep, err := s.runDue(r.Context(), "background tick", tickBudget)
	a := tickAnswer{Ran: len(rep.Ran), StillDue: len(rep.StillDue), More: rep.More, Stopped: rep.Stopped, TookMS: s.Now().Sub(start).Milliseconds()}
	for _, x := range rep.Ran {
		if x.Err != nil {
			a.Failed++
		}
	}
	// One bounded line per tick: counts only, never a repository list.
	s.Log.Info("background tick", "ran", a.Ran, "failed", a.Failed, "still_due", a.StillDue, "more", a.More, "stopped", a.Stopped, "took", s.Now().Sub(start))
	code := http.StatusOK
	if err != nil {
		s.Log.Warn("background tick: some work couldn't be read or saved", "err", err)
		a.Error, code = msgTickFailed, http.StatusInternalServerError
	}
	writeJSON(w, code, a)
}

// runDue runs due work for budget, past the end of the request that asked
// (a caller that gives up never stops a job half-way), within dueRunLimit;
// a slice's budget is its limit too: a job still running when it passes
// gets its context cancelled, so a page answer is never held past it.
func (s *Server) runDue(ctx context.Context, caller string, budget time.Duration) (duework.Report, error) {
	limit := dueRunLimit
	if budget <= sliceBudget {
		limit = budget
		ctx = context.WithValue(ctx, sliceKey{}, true)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	s.background.Add(1) // WaitBackground waits for the run (#6144)
	defer s.background.Done()
	ctx = integration.WithPriority(integration.WithCaller(ctx, caller), integration.Background)
	return s.Due.RunDue(ctx, budget)
}

// dueSlice runs, in requests mode, a slice of due work after each normal
// request's handler and before it returns, while the host still gives the
// request CPU. One slice runs at a time on a copy: a request that finds
// one running doesn't wait for it. In always mode it changes nothing.
func (s *Server) dueSlice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		if !s.requestsMode() || noSlice(r) {
			return
		}
		s.beatReads()
		if s.Due == nil || !s.sliceRunning.CompareAndSwap(false, true) {
			return
		}
		defer s.sliceRunning.Store(false)
		if _, err := s.runDue(r.Context(), "background slice", sliceBudget); err != nil {
			s.Log.Warn("background work after a request: some work couldn't be read or saved; it is tried again later", "err", err)
		}
	})
}

// noSlice reports whether r runs no slice of due work: the tick itself
// (it runs due work already), the streams that stay open (a page's live
// changes, an agent's wait, the connector's stream), health checks (a
// host's probe must answer at once) and static files (many per page).
func noSlice(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case p == TickPath, strings.HasPrefix(p, "/static/"):
		return true
	case healthPath(r):
		return true
	case r.Method == http.MethodGet && (p == "/api/v1/work/wait" || p == "/mcp" || (strings.HasPrefix(p, "/r/") && strings.HasSuffix(p, "/changes"))):
		return true
	}
	return false
}

// sliceKey marks the context of a request's slice of due work (runDue).
type sliceKey struct{}

// inSlice says whether ctx is a request's slice of due work: a job still
// running when the slice's ~200 ms end gets its context cancelled.
func inSlice(ctx context.Context) bool {
	on, _ := ctx.Value(sliceKey{}).(bool)
	return on
}

// tickWithin is how recent this copy's last tick must be for work that
// needs more than a slice to leave itself to the next tick.
const tickWithin = 5 * time.Minute

// tickRecently says whether this copy ran a tick within tickWithin, so
// the next one is expected within a minute.
func (s *Server) tickRecently() bool {
	at := s.lastTick.Load()
	return at != 0 && s.Now().Sub(time.Unix(0, at)) < tickWithin
}
