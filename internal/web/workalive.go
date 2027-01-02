package web

// A computer that goes to sleep gives its task back (#1861). While a run
// goes on, its worker sends a sign of life once a minute with the run's
// own start key (POST /api/v1/work/alive), also while its agent doesn't
// call Mergepace; it doesn't make the claim longer. The sign is saved with
// the start at most once a minute (WorkerSigner), so a restart or another
// server copy starts from it. After workerstate.QuietAfter without one,
// the task says "{computer} went quiet at {time}. Its task is given to the
// next agent at {time}." with Give it back now for people who may stop a
// run; workerstate.QuietGrace later the dispatcher gives it back beside
// the claims of runs that stopped calling in (releaseSilentStarts), as a
// stalled claim: what the run pushed is kept for the next agent. A worker
// that wakes up is told at its next sign that its task isn't its own any
// more ("given_back"), and ends its agent. Runs with no sign saved (older
// workers, agents not on a worker) work as before.

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// WorkerSigner is a LauncherStore that saves and reads the runs' signs of
// life (*store.DB is one, through the server's launcherDB). Without it the
// sign is answered and not kept, and no run is ever called quiet.
type WorkerSigner interface {
	NoteWorkerSign(ctx context.Context, repo, startID string, now time.Time) (bool, error)
	WorkerSigns(ctx context.Context, repo string, starts []string) (map[string]store.WorkerSign, error)
}

// signReadWait bounds reading or saving the signs, for one call or one
// dispatcher step: the database only.
const signReadWait = 5 * time.Second

// The answers to a sign of life.
const (
	aliveWorking   = "working"
	aliveGivenBack = "given_back"
	// msgAliveGivenBack is the words with aliveGivenBack.
	msgAliveGivenBack = "This run's computer went quiet, so Mergepace gave its task to the next agent. End the agent now, before it pushes again; what it pushed before is kept for the next agent."
)

// workerSigner is the launcher store's WorkerSigner, nil when it has none.
func (s *Server) workerSigner() WorkerSigner {
	if s.Launch.Store == nil {
		return nil
	}
	ws, _ := s.Launch.Store.(WorkerSigner)
	return ws
}

// apiWorkAlive is POST /api/v1/work/alive: a run's own start key (only
// that: it names its own run) says its computer is awake. The sign is
// saved, and the answer says whether the run's task is still its own:
// "working", or "given_back" once a claim of its key was given back as
// quiet and it holds none now. A sign that can't be saved is still
// answered: the claim keeps its length either way.
func (s *Server) apiWorkAlive(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindStart || c.Start == "" {
		writeErr(w, http.StatusForbidden, "Only a run's own start key (MERGEPACE_TOKEN, from mergepace work) can send its sign of life.")
		return
	}
	now := s.Now()
	if ws := s.workerSigner(); ws != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), signReadWait)
		_, err := ws.NoteWorkerSign(ctx, c.Repo, c.Start, now)
		cancel()
		if err != nil {
			s.Log.Warn("saving a run's sign of life", "repo", c.Repo, "start", c.Start, "err", err)
		}
	}
	if s.quietGivenBack(c.Repo, "token:"+c.Nonce, now) {
		writeJSON(w, http.StatusOK, map[string]string{"status": aliveGivenBack, "message": msgAliveGivenBack})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": aliveWorking})
}

// quietGivenBack reports whether holder (a start key) holds no claim in
// repo now and one of its claims was given back as stalled: its run is to
// end. Claims that can't be read count as still held (the run goes on, as
// before).
func (s *Server) quietGivenBack(repo, holder string, now time.Time) bool {
	if s.Router == nil || s.Router.Leases == nil || holder == "token:" {
		return false
	}
	ends, err := s.Router.Leases.ReadEnds(repo, now)
	if err != nil {
		return false
	}
	ended := false
	for _, e := range ends {
		if e.Holder == holder && e.Reason == lease.EndStalled {
			ended = true
		}
	}
	if !ended {
		return false
	}
	active, err := s.Router.Leases.ReadActive(repo, now)
	if err != nil {
		return false
	}
	for _, l := range active {
		if l.Holder == holder {
			return false
		}
	}
	return true
}

// readSigns is the saved signs of repo's runs starts, by lower-case start
// ID (route.QuietSigns), with their computers' names.
func (s *Server) readSigns(ctx context.Context, repo string, starts []string) (map[string]store.WorkerSign, error) {
	ws := s.workerSigner()
	if ws == nil {
		return map[string]store.WorkerSign{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, signReadWait)
	defer cancel()
	return ws.WorkerSigns(ctx, repo, starts)
}

// signTimes is the times of signs, for route.QuietOf.
func signTimes(signs map[string]store.WorkerSign) map[string]time.Time {
	out := make(map[string]time.Time, len(signs))
	for id, w := range signs {
		out[id] = w.At
	}
	return out
}

// releaseQuiet gives back repo's claims whose run's computer went quiet
// (route.Router.ReleaseQuiet), counting from when this copy started. Signs
// that can't be read give nothing back: it tries again next time.
func (s *Server) releaseQuiet(ctx context.Context, repo string) []lease.Lease {
	if s.Router == nil || s.workerSigner() == nil {
		return nil
	}
	read := func(repo string, starts []string) (map[string]time.Time, error) {
		signs, err := s.readSigns(ctx, repo, starts)
		return signTimes(signs), err
	}
	gone, err := s.Router.ReleaseQuiet(repo, read, s.started)
	if err != nil {
		s.Log.Warn("dispatch: couldn't check for claims whose computer went quiet; trying next time", "repo", repo, "err", err)
	}
	for _, l := range gone {
		s.Log.Info("dispatch: gave back a claim: its computer went quiet", "repo", repo, "task", l.Task, "agent", l.Agent)
	}
	return gone
}

// taskQuietFor is the task page's line for a task whose run's computer went
// quiet (workerstate.QuietLine, its times in UTC for localTimes), "" when
// none is quiet or it can't be read.
func taskQuietFor(ctx context.Context, s *Server, repo, task string) string {
	if s.Router == nil || s.Router.Leases == nil || task == "" || s.workerSigner() == nil {
		return ""
	}
	now := s.Now()
	active, err := s.Router.Leases.ReadActive(repo, now)
	if err != nil {
		return ""
	}
	var held []lease.Lease
	for _, l := range active {
		if strings.EqualFold(l.Task, task) {
			held = append(held, l)
		}
	}
	starts := route.RunStarts(held)
	if len(starts) == 0 {
		return ""
	}
	signs, err := s.readSigns(ctx, repo, starts)
	if err != nil {
		s.Log.Warn("task page: reading the runs' signs of life", "repo", repo, "err", err)
		return ""
	}
	for _, l := range held {
		v, ok := route.QuietOf(l, signTimes(signs), s.started, now)
		if !ok || (v.Presence != workerstate.Quiet && v.Presence != workerstate.GiveBack) {
			continue
		}
		_, id, _ := launcher.StartIDFromAgent(l.Agent)
		computer := signs[strings.ToLower(id)].Computer
		if computer == "" {
			computer = "Its computer"
		}
		return quietLineUTC(computer, v.WentQuiet, v.GiveBackAt)
	}
	return ""
}

// quietLineUTC is workerstate.QuietLine with each time marked as UTC, so
// the page shows it in the viewer's own time (localTimes).
func quietLineUTC(computer string, wentQuiet, giveBackAt time.Time) string {
	a, b := wentQuiet.UTC(), giveBackAt.UTC()
	line := workerstate.QuietLine(computer, a, b)
	line = strings.Replace(line, " went quiet at "+a.Format("15:04")+".", " went quiet at "+a.Format("15:04")+" UTC.", 1)
	return strings.Replace(line, " next agent at "+b.Format("15:04")+".", " next agent at "+b.Format("15:04")+" UTC.", 1)
}
