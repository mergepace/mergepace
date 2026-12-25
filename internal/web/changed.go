package web

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// Pages learn that something changed from Mergepace's own events (#3503):
// each open Overview holds one light stream (server-sent events) to
// /r/<repo>/changes and asks for its live part again only when a claim, a
// release, a merge, a check, a start or a webhook changed something in that
// repository. A slow backstop poll stays for when the stream drops.
const (
	// changesPerRepo and changesTotal cap the open streams, so memory stays
	// bounded however many tabs are open; one over the cap is told no, and
	// that page keeps its backstop poll.
	changesPerRepo = 200
	changesTotal   = 5000
	// changesBeat is how often a quiet stream sends a comment, so proxies
	// don't close it as idle.
	changesBeat = 25 * time.Second
	// changesMaxAge is how long one stream lasts: the page opens a new one
	// by itself, so a server copy that went away is never waited for. It
	// stays under the host's request time limit (300 s on Cloud Run), so
	// the stream ends cleanly instead of being cut.
	changesMaxAge = 240 * time.Second
)

// changeHub tells the open streams of a repository that something changed.
// It keeps only repositories that have streams open. A burst of events
// makes one wake-up per stream (the channel holds one).
type changeHub struct {
	mu    sync.Mutex
	subs  map[string]map[chan struct{}]struct{}
	total int
	// endAfter is time.After outside tests: when a stream reaches
	// changesMaxAge.
	endAfter func(time.Duration) <-chan time.Time
}

// has reports whether repo has a stream open.
func (h *changeHub) has(repo string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[strings.ToLower(repo)]) > 0
}

// subscribe returns a channel that gets a value after a change in repo, and
// the function that ends the subscription; ok is false over the caps.
func (h *changeHub) subscribe(repo string) (ch chan struct{}, end func(), ok bool) {
	key := strings.ToLower(repo)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total >= changesTotal || len(h.subs[key]) >= changesPerRepo {
		return nil, nil, false
	}
	if h.subs == nil {
		h.subs = map[string]map[chan struct{}]struct{}{}
	}
	if h.subs[key] == nil {
		h.subs[key] = map[chan struct{}]struct{}{}
	}
	ch = make(chan struct{}, 1)
	h.subs[key][ch] = struct{}{}
	h.total++
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, in := h.subs[key][ch]; !in {
			return
		}
		delete(h.subs[key], ch)
		if len(h.subs[key]) == 0 {
			delete(h.subs, key)
		}
		h.total--
	}, true
}

// notify wakes every stream of repo. It never blocks.
func (h *changeHub) notify(repo string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[strings.ToLower(repo)] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// changedSkip are the event kinds that don't change what the Overview
// shows: the stats-only kinds.
var changedSkip = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range events.StatsOnly() {
		m[k] = true
	}
	return m
}()

// eventChanged is called with each event recorded (events.Log.OnAdd): it
// must not block or take the server's locks. When the repository's cards
// are kept and its pages listen, the streams hear of it once the cards are
// read again (liveStale), so every open tab gets the same new cards and
// none starts a read of its own.
func (s *Server) eventChanged(e events.Event) {
	if e.Repo == "" {
		return
	}
	if ownTaskKinds[e.Kind] {
		// A change to Mergepace's own list (a press on Work, the
		// connector, the API or the task webhook) changes the cards of
		// Work and Today only (#838): they are read again and the open
		// pages told. Nothing else is read, and not the git host's list:
		// the cards' read makes one read of the saved list.
		cardsAgain(s, s.changes.notify, e.Repo)
		return
	}
	if changedSkip[e.Kind] {
		return
	}
	pagesStale(s, e.Repo)
}

// ownTaskKinds are the events of a change to the repository's own task
// list. They are kept only for the numbers (events.StatsOnly), yet they
// change what Work and Today show.
var ownTaskKinds = map[string]bool{events.TaskAdded: true, events.TaskChanged: true, events.TaskRemoved: true, events.TaskDone: true}

// pagesStale has what pages keep of repo read again, and tells its open
// ones: once it is in, or at once when nothing is kept.
func pagesStale(s *Server, repo string) {
	s.homeStale(repo)
	s.needLinesStale(repo)
	teamSnap.stale(s, repo)  // Team's "Needs you" is read again (teamsnap.go)
	rulesSnap.stale(s, repo) // Rules' pull request list too (rulessnap.go)
	if !s.liveStale(repo) {
		s.changes.notify(repo)
	}
}

// watchEvents sends the events' changes to the streams, after whatever
// already listens (the stats worker). Routes calls it once, before serving.
func (s *Server) watchEvents() {
	if s.Router != nil {
		// The cards were made on the last snapshot while a fresh read ran
		// (route.ShowLast): once it is in, they are read again and the
		// open streams told, as after an event.
		s.Router.OnRebuilt(func(repo string) { pagesStale(s, repo) })
		// The pending hand-offs a decision left waiting get their pull
		// request opened, with handoff.open_pull_request on (#6283).
		s.Router.OnHandoffsWaiting(s.handoffsWaiting)
	}
	if s.Events == nil {
		return
	}
	prev := s.Events.OnAdd
	s.Events.OnAdd = func(e events.Event) {
		if prev != nil {
			prev(e)
		}
		s.eventChanged(e)
	}
}

// repoChanges is GET /r/<owner>/<name>/changes: a stream that says
// "changed" when something in the repository did, and nothing else.
func (s *Server) repoChanges(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	fl, can := w.(http.Flusher)
	if !can {
		http.Error(w, "This connection can't stream. The page asks again by itself every minute.", http.StatusNotImplemented)
		return
	}
	ch, end, ok := s.changes.subscribe(repo)
	if !ok {
		http.Error(w, "Too many pages are open. This one asks again by itself every minute.", http.StatusServiceUnavailable)
		return
	}
	defer end()
	// The server's write time limit would end a stream that is quiet.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	fmt.Fprint(w, "retry: 5000\n\n")
	fl.Flush()
	beat := time.NewTicker(changesBeat)
	defer beat.Stop()
	after := s.changes.endAfter
	if after == nil {
		after = time.After
	}
	end2 := after(changesMaxAge)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-end2:
			return
		case <-ch:
			fmt.Fprint(w, "event: changed\ndata: 1\n\n")
		case <-beat.C:
			fmt.Fprint(w, ": still here\n\n")
		}
		fl.Flush()
	}
}
