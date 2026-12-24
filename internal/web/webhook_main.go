package web

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// statusEvent is the part of a status event noteMainCheck needs.
type statusEvent struct {
	ID        int64     `json:"id"`
	SHA       string    `json:"sha"`
	State     string    `json:"state"`
	Context   string    `json:"context"`
	CreatedAt time.Time `json:"created_at"`
	Branches  []struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	} `json:"branches"`
}

// statusFor parses body only for a status event.
func statusFor(event string, body []byte) *statusEvent {
	if event != "status" {
		return nil
	}
	return statusOf(body)
}

// statusOf reads a status event's body; nil when it isn't one.
func statusOf(body []byte) *statusEvent {
	var st statusEvent
	if json.Unmarshal(body, &st) != nil || st.Context == "" {
		return nil
	}
	return &st
}

// noteMainCheck is noteMainRun for CI that posts check runs or commit
// statuses (Jenkins, Buildkite…) instead of GitHub Actions workflows: a
// finished check run whose commit is the default branch's head or one of
// its recent heads (onMain), or a status whose commit is the default
// branch's head. The branch name a check run's suite carries isn't enough:
// a fork's branch may be called main too (#1656). A check run listing a
// pull request from another branch never counts (one from the default
// branch itself, main into release, does), nor does one whose commit can't
// be matched to the default branch: that commit match is the real
// protection. The suite's head_repository is checked too, but GitHub
// rarely sends it on a check run's suite. GitHub Actions' own check runs
// are left out (their workflow runs say it) and so is Mergepace's.
func (s *Server) noteMainCheck(event, action, repo, defaultBranch string, cr *checkEvent, st *statusEvent) {
	s.noteMainCheckIn(context.Background(), event, action, repo, defaultBranch, cr, st)
}

// noteMainCheckIn is noteMainCheck for a delivery's ctx (addHookWork).
func (s *Server) noteMainCheckIn(ctx context.Context, event, action, repo, defaultBranch string, cr *checkEvent, st *statusEvent) {
	if s.Router == nil || repo == "" || defaultBranch == "" {
		return
	}
	switch {
	case event == "check_run" && action == "completed" && cr != nil:
		cs := cr.CheckSuite
		if cs == nil || cs.HeadBranch != defaultBranch || cr.Name == CheckName || cr.HeadSHA == "" ||
			(cs.HeadSHA != "" && !strings.EqualFold(cs.HeadSHA, cr.HeadSHA)) ||
			cr.listsOtherBranch(repo, defaultBranch) || cs.listsOtherBranch(repo, defaultBranch) ||
			// Rarely sent inside check_suite; the commit match (onMain)
			// is what keeps a fork's main out.
			(cs.HeadRepository != nil && !strings.EqualFold(cs.HeadRepository.FullName, repo)) {
			return
		}
		if cr.App != nil && (cr.App.Slug == "github-actions" || (s.App != nil && cr.App.ID == s.App.ID)) {
			return
		}
		at := cr.StartedAt
		if at.IsZero() {
			at = cr.CreatedAt
		}
		s.followMain(ctx, repo, defaultBranch, github.Run{ID: cr.ID, Kind: github.RunCheck, Name: cr.Name, HeadBranch: defaultBranch,
			HeadSHA: cr.HeadSHA, Status: "completed", Conclusion: cr.Conclusion, CreatedAt: at}, true)
	case event == "status" && st != nil:
		onHead := false
		for _, b := range st.Branches {
			onHead = onHead || (b.Name == defaultBranch && b.Commit.SHA == st.SHA)
		}
		if !onHead {
			return
		}
		r := github.Run{ID: st.ID, Kind: github.RunStatus, Name: st.Context, HeadBranch: defaultBranch, HeadSHA: st.SHA,
			Status: "completed", CreatedAt: st.CreatedAt}
		switch st.State {
		case "success":
			r.Conclusion = "success"
		case "failure", "error":
			r.Conclusion = "failure"
		default:
			return // still running
		}
		s.followMain(ctx, repo, defaultBranch, r, false)
	}
}

// onMain says whether sha is the default branch's head now or was one of
// its recent heads: pushed to it (mainHeads) or read from the code host
// here. A commit it can't match, or a head it can't read, is not on main
// (fail closed: main's state stays as it is). A commit read not to be the
// head is remembered for a while (mainNotFor), so its other check runs
// need no read, and one repository's reads at the same time share one.
func (s *Server) onMain(ctx context.Context, repo, defaultBranch, sha string) bool {
	heads := s.mainHeads()
	if heads.has(repo, sha) {
		return true
	}
	now := s.now()
	if heads.notMain(repo, sha, now) {
		return false
	}
	owner, name, ok := strings.Cut(repo, "/")
	if s.RepoFiles == nil || !ok {
		return false
	}
	branch, head, err := heads.readHead(ctx, repo, func(ctx context.Context) (string, string, error) {
		return s.RepoFiles.DefaultHead(ctx, owner, name)
	})
	if err != nil {
		s.Log.Warn("main breaks: couldn't read the default branch's head, so a check run on it is left out", "repo", repo, "err", err)
		return false
	}
	if branch != defaultBranch || head == "" {
		return false
	}
	heads.note(repo, head) // the other check runs on it need no read
	if strings.EqualFold(head, sha) || heads.has(repo, sha) {
		return true
	}
	heads.noteNotMain(repo, sha, now)
	return false
}

// mainHeadsKept is how many recent heads of its default branch are kept
// per repository, and mainHeadsRepos how many repositories: the least
// recently pushed one goes first.
// mainNotKept is how many commits found not to be on main are kept per
// repository, each for mainNotFor.
const (
	mainHeadsKept  = 10
	mainHeadsRepos = 2000
	mainNotKept    = 50
	mainNotFor     = 10 * time.Minute
)

// recentHeads are the recent heads of each repository's default branch,
// pushed to it or read, newest last, for noteMainCheck, and the commits
// recently read not to be its head. Memory only: after a restart the head
// is read again.
type recentHeads struct {
	mu    sync.Mutex
	repos map[string][]string    // lower-case repository → heads, newest last
	not   map[string][]notMainAt // lower-case repository → commits not on main, newest last
	order []string               // repositories, least recently noted first
	reads map[string]*headRead   // lower-case repository → the head read under way
}

// notMainAt is a commit read not to be the default branch's head, and when.
type notMainAt struct {
	sha string
	at  time.Time
}

// headRead is one read of a repository's default head, shared by the
// callers that ask while it's under way.
type headRead struct {
	done         chan struct{}
	waiting      int // callers sharing it, under recentHeads.mu
	branch, head string
	err          error
}

var mainHeadsOf sync.Map // *Server → *recentHeads

func (s *Server) mainHeads() *recentHeads {
	v, _ := mainHeadsOf.LoadOrStore(s, &recentHeads{})
	return v.(*recentHeads)
}

// now is s.Now, or the clock when it isn't set.
func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// touch makes key the most recently noted repository, dropping the least
// recently noted ones over mainHeadsRepos. h.mu is held.
func (h *recentHeads) touch(key string) {
	if i := slices.Index(h.order, key); i >= 0 {
		h.order = append(h.order[:i], h.order[i+1:]...)
	}
	h.order = append(h.order, key)
	for len(h.order) > mainHeadsRepos {
		delete(h.repos, h.order[0])
		delete(h.not, h.order[0])
		h.order = h.order[1:]
	}
}

// reset forgets repo's heads and the commits found not on main: after a
// forced push to the default branch the heads before it are no longer
// main's.
func (h *recentHeads) reset(repo string) {
	key := strings.ToLower(repo)
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.repos, key)
	delete(h.not, key)
	if i := slices.Index(h.order, key); i >= 0 {
		h.order = append(h.order[:i], h.order[i+1:]...)
	}
}

// note records sha as a head of repo's default branch.
func (h *recentHeads) note(repo, sha string) {
	sha = strings.ToLower(sha)
	if repo == "" || sha == "" || strings.Trim(sha, "0") == "" {
		return
	}
	key := strings.ToLower(repo)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.repos == nil {
		h.repos = map[string][]string{}
	}
	heads := h.repos[key]
	if i := slices.Index(heads, sha); i >= 0 {
		heads = append(heads[:i], heads[i+1:]...)
	}
	heads = append(heads, sha)
	if len(heads) > mainHeadsKept {
		heads = heads[len(heads)-mainHeadsKept:]
	}
	h.repos[key] = heads
	// Now a head: no longer "not on main".
	if not, ok := h.not[key]; ok {
		if not = slices.DeleteFunc(not, func(n notMainAt) bool { return n.sha == sha }); len(not) > 0 {
			h.not[key] = not
		} else {
			delete(h.not, key)
		}
	}
	h.touch(key)
}

// noteNotMain records sha as read not to be repo's default head at now.
func (h *recentHeads) noteNotMain(repo, sha string, now time.Time) {
	sha = strings.ToLower(sha)
	if repo == "" || sha == "" {
		return
	}
	key := strings.ToLower(repo)
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(h.repos[key], sha) {
		return // pushed meanwhile
	}
	if h.not == nil {
		h.not = map[string][]notMainAt{}
	}
	list := slices.DeleteFunc(h.not[key], func(n notMainAt) bool { return n.sha == sha || now.Sub(n.at) >= mainNotFor })
	list = append(list, notMainAt{sha: sha, at: now})
	if len(list) > mainNotKept {
		list = list[len(list)-mainNotKept:]
	}
	h.not[key] = list
	h.touch(key)
}

// notMain says whether sha was read not to be repo's default head less
// than mainNotFor before now.
func (h *recentHeads) notMain(repo, sha string, now time.Time) bool {
	sha = strings.ToLower(sha)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.not[strings.ToLower(repo)] {
		if n.sha == sha {
			return now.Sub(n.at) < mainNotFor
		}
	}
	return false
}

// readHead reads repo's default branch and head with read, or waits for
// the read already under way for repo and takes its answer, so check runs
// finishing together cost one read.
func (h *recentHeads) readHead(ctx context.Context, repo string, read func(context.Context) (string, string, error)) (string, string, error) {
	key := strings.ToLower(repo)
	h.mu.Lock()
	if r, ok := h.reads[key]; ok {
		r.waiting++
		h.mu.Unlock()
		select {
		case <-r.done:
			return r.branch, r.head, r.err
		case <-ctx.Done():
			return "", "", ctx.Err()
		}
	}
	if h.reads == nil {
		h.reads = map[string]*headRead{}
	}
	r := &headRead{done: make(chan struct{})}
	h.reads[key] = r
	h.mu.Unlock()
	r.branch, r.head, r.err = read(ctx)
	h.mu.Lock()
	delete(h.reads, key)
	h.mu.Unlock()
	close(r.done)
	return r.branch, r.head, r.err
}

// has says whether sha is one of repo's recent heads.
func (h *recentHeads) has(repo, sha string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Index(h.repos[strings.ToLower(repo)], strings.ToLower(sha)) >= 0
}

// followMain hands a finished default-branch result to Router.NoteMainRun
// apart from the delivery, and records the event it makes. With onMain it
// counts r only when its commit is on the default branch (onMain may read
// the code host, so it runs apart from the delivery too).
func (s *Server) followMain(ctx context.Context, repo, defaultBranch string, r github.Run, onMain bool) {
	// One read per commit and check: a burst of deliveries about it (a
	// redelivery, a re-run) waits as one, keeping the newest, and one that
	// comes during the read is read once more after it. Different checks
	// on the commit each count, so they aren't merged.
	key := fmt.Sprintf("main|%s|%s|%s|%s", strings.ToLower(repo), strings.ToLower(r.HeadSHA), r.Kind, r.Name)
	s.addHookWork(ctx, hookWork{Repo: repo, Key: key, Kind: "main", Again: true,
		Facts: &mainFacts{DefaultBranch: defaultBranch, Run: hookRunOf(r), OnMain: onMain}})
}

// mainFacts is what followMain's read needs: the default branch, the
// result, and whether its commit must be checked to be on the branch.
type mainFacts struct {
	DefaultBranch string  `json:"default_branch"`
	Run           hookRun `json:"run"`
	OnMain        bool    `json:"on_main,omitempty"`
}

func (f *mainFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	r := f.Run.run()
	if f.OnMain && !s.onMain(ctx, repo, f.DefaultBranch, r.SHA) {
		return
	}
	e, err := s.Router.NoteMainRun(ctx, repo, f.DefaultBranch, r, func() (bool, bool) { return lastMainRecorded(s.Events, repo) })
	if err != nil {
		s.Log.Warn("main breaks: couldn't tell whether the default branch was red; the next run tries again", "repo", repo, "err", err)
		return
	}
	if e != nil {
		s.Events.Add(*e)
		// Main turned red or green: the brake may now hold or let go
		// (mainHold, the stop after a bad merge), so look again now
		// rather than at the next sweep.
		s.mainTurned(repo)
		// A merge Mergepace made broke main: undo it by itself when
		// merge.auto_revert is on (autorevert.go), from this event.
		s.autoRevert(ctx, repo, *e)
		// Main turned green: pull requests whose tests failed while it
		// was red get their branch updated, once (mainredupdate.go).
		s.updateAfterMainGreen(ctx, repo, *e)
	}
}

var mainFollowingOf sync.Map // *Server → *sync.WaitGroup

// mainFollowing counts the default-branch results followMainIf is still
// handling, so a test can wait for them rather than sleep.
func (s *Server) mainFollowing() *sync.WaitGroup {
	v, _ := mainFollowingOf.LoadOrStore(s, &sync.WaitGroup{})
	return v.(*sync.WaitGroup)
}

// lastMainRecorded says whether the newest main_red / main_green in the
// event log for repo is main_red; known is false when the log has none.
func lastMainRecorded(log *events.Log, repo string) (red, known bool) {
	if ts := mainTurns(log, repo); len(ts) > 0 {
		return ts[0].Kind == events.MainRed, true
	}
	return false, false
}
