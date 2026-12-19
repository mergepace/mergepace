package web

// "Run again" on Today › Needs you (#4176, part 1 of #2007): a pull
// request waits only on a check from another app (a website preview stuck
// "Building") that has run far too long. The item (stuck.Item.RunAgain)
// offers a button that asks the code host to run that app's check suite
// again. Pressing it is the opt-in for the write. Nothing gets looser:
// Mergepace still waits for the check.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/stuck"
)

const (
	runAgainLabel = "Run again"
	runAgainPath  = "/pulls/run-again"
	// runAgainEvery is how long a second press for one pull request does
	// nothing new.
	runAgainEvery = time.Minute
	// runAgainKept caps the presses remembered (expired ones go first).
	runAgainKept = 1000
	// runAgainRefused is what the page says when the code host won't run
	// the check again.
	runAgainRefused = "GitHub didn't let Mergepace run it again: open the check from the pull request's Checks tab and run it there."
	runAgainUnread  = "Couldn't reach GitHub just now, so nothing was asked. Try again in a minute."
	runAgainOff     = "This server can't ask GitHub to run a check again. Open the check from the pull request's Checks tab and run it there."
)

// suiteRerunner is what "Run again" needs from the router's source (the
// GitHub client has it): the unfinished check suites of a commit, and a
// request to run one again.
type suiteRerunner interface {
	PendingSuites(ctx context.Context, owner, name, sha string) ([]github.PendingSuite, error)
	RerequestCheckSuite(ctx context.Context, owner, name string, suiteID int64) error
}

// runAgainGuard remembers when each pull request's check was last asked
// to run again, so a second press within runAgainEvery does nothing new.
// The zero value is ready.
type runAgainGuard struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// take says whether key may be asked now, and notes it when so.
func (g *runAgainGuard) take(key string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t, ok := g.last[key]; ok && now.Sub(t) < runAgainEvery {
		return false
	}
	if g.last == nil {
		g.last = map[string]time.Time{}
	}
	if len(g.last) >= runAgainKept {
		for k, t := range g.last {
			if now.Sub(t) >= runAgainEvery {
				delete(g.last, k)
			}
		}
		if len(g.last) >= runAgainKept {
			return false
		}
	}
	g.last[key] = now
	return true
}

// forget lets key be asked again at once (the ask failed).
func (g *runAgainGuard) forget(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.last, key)
}

// runAgainPR is the pull request l offers "Run again" for, or 0: the
// ci_stopped item for a check from another app that never finished, not
// just pressed (Note).
func (l stuckLine) runAgainPR() int {
	if l.Note != "" {
		return 0
	}
	return l.runAgainFor()
}

// runAgainFor is runAgainPR, pressed or not.
func (l stuckLine) runAgainFor() int {
	if l.Kind != stuck.CIStopped || !l.RunAgain {
		return 0
	}
	ref := strings.TrimSpace(l.Ref)
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #"))
	if err != nil || n <= 0 || !strings.HasPrefix(ref, "PR #") {
		return 0
	}
	return n
}

// runAgainShown says whether any row could carry the button, so the
// viewer's access is asked only then.
func (d liveData) runAgainShown() bool {
	return slices.ContainsFunc(d.Stuck, func(l stuckLine) bool { return l.runAgainPR() > 0 })
}

// mayRunAgain says whether the viewer sees the button: a person signed in
// with write access (the press asks again, fresh), on a server whose
// source can ask for a check to run again.
func (s *Server) mayRunAgain(ctx context.Context, r *http.Request, repo string) bool {
	if s.Router == nil || agentCall(r) {
		return false
	}
	if _, ok := s.Router.Src.(suiteRerunner); !ok {
		return false
	}
	who, ok := s.allowWho(r)
	if !ok {
		return false
	}
	may, _ := s.accessCheck().Shown(ctx, who, access.Work, access.Repo(repo))
	return may
}

// runAgainRow puts the button on row r of stuck line l when the viewer
// may press it; the row's own button stays as the quiet one.
func (d liveData) runAgainRow(r *uiRow, l stuckLine) {
	pr := l.runAgainPR()
	if pr <= 0 || !d.CanRunAgain {
		return
	}
	open := r.Action
	r.Action = d.needPost(runAgainLabel, runAgainPath, "pr", strconv.Itoa(pr))
	if open != nil {
		r.Also = append([]*uiAction{open}, r.Also...)
	}
}

// otherAppPendingMark is the head and the apps' names of pull request pr's
// pending check from another app, as the dispatcher last read it; ok is
// false when that isn't what it read. It reads nothing.
func (s *Server) otherAppPendingMark(repo string, pr int) (head, apps string, ok bool) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, found := q.dispatch.cleanup.get(checkKey(repo, pr))
	if !found || m.kind != otherAppPending || m.head == "" {
		return "", "", false
	}
	return m.head, m.app, true
}

// runAgain is POST /r/{owner}/{name}/pulls/run-again, with the form field
// "pr": a person with write access (asked fresh from GitHub) asks the code
// host to run again the unfinished checks from other apps on that pull
// request's head. It refuses an agent's call, a pull request that no
// longer waits that way, and a second press within a minute (which does
// nothing new). A refusal by the code host says so and what to do; nothing
// is retried.
func (s *Server) runAgain(w http.ResponseWriter, r *http.Request) {
	if agentCall(r) {
		http.Error(w, "Only a person on Mergepace's pages can press Run again: access keys, the server-wide access key and the connector can't. Open the repository's Today page and press it there.", http.StatusForbidden)
		return
	}
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.liveFail(w, r, repo, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	who, ok := s.personWith(w, r, repo, personAct{doing: "Running a check again", do: "run a check again"})
	if !ok {
		return
	}
	pr, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("pr")))
	if s.rerunner() == nil {
		s.liveFail(w, r, repo, runAgainOff, http.StatusServiceUnavailable)
		return
	}
	if err != nil || pr <= 0 {
		s.liveFail(w, r, repo, "Say which pull request. Reload Today and press Run again on its row.", http.StatusUnprocessableEntity)
		return
	}
	apps, _, err := s.rerunOtherApps(r.Context(), repo, pr)
	switch {
	case errors.Is(err, errRunAgainNotPending):
		s.liveFail(w, r, repo, fmt.Sprintf("#%d doesn't wait for another app's check any more, so nothing was asked. Today below is as it is now.", pr), http.StatusConflict)
		return
	case errors.Is(err, errRunAgainRecent):
		// Asked a moment ago: say so, change nothing.
	case errors.Is(err, errRunAgainRefused):
		s.liveFail(w, r, repo, runAgainRefused, http.StatusForbidden)
		return
	case errors.Is(err, errRunAgainNone):
		s.liveFail(w, r, repo, "No unfinished check from "+apps+" is left on #"+strconv.Itoa(pr)+". Today below is as it is now.", http.StatusConflict)
		return
	case err != nil:
		s.liveFail(w, r, repo, runAgainUnread, http.StatusBadGateway)
		return
	default:
		s.Log.Info("check run again", "repo", repo, "pr", pr, "apps", apps, "by", who.Login)
	}
	if s.liveApply(w, r, repo, runAgainCards(pr, apps)) {
		return
	}
	http.Redirect(w, r, repoPath(repo)+"#waiting", http.StatusSeeOther)
}

// What rerunOtherApps reports besides success.
var (
	errRunAgainNotPending = errors.New("the pull request doesn't wait for another app's check")
	errRunAgainRecent     = errors.New("asked a moment ago")
	errRunAgainRefused    = errors.New("the code host refused")
	errRunAgainNone       = errors.New("no unfinished check is left")
	errRunAgainUnread     = errors.New("couldn't reach the code host")
	errRunAgainOff        = errors.New("this server can't ask for a check to run again")
)

// rerunner is the router's source as a suiteRerunner, or nil.
func (s *Server) rerunner() suiteRerunner {
	if s.Router == nil {
		return nil
	}
	r, _ := s.Router.Src.(suiteRerunner)
	return r
}

// rerunOtherApps asks the code host to run again the unfinished checks from
// other apps on pull request pr's head, as the dispatcher last read it (the
// Run again button and recovery share it, and its one-a-minute guard). It
// returns the apps' names and how many suites were asked; err is one of the
// errRunAgain values, with apps set when known.
func (s *Server) rerunOtherApps(ctx context.Context, repo string, pr int) (apps string, asked int, err error) {
	rerun := s.rerunner()
	if rerun == nil {
		return "", 0, errRunAgainOff
	}
	head, apps, ok := s.otherAppPendingMark(repo, pr)
	if !ok {
		return "", 0, errRunAgainNotPending
	}
	key := checkKey(repo, pr) + "@" + head
	if !s.runAgains.take(key, s.Now()) {
		return apps, 0, errRunAgainRecent
	}
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	suites, err := rerun.PendingSuites(ctx, owner, name, head)
	if err != nil {
		s.runAgains.forget(key)
		s.Log.Warn("run again: read the check suites", "repo", repo, "pr", pr, "err", err)
		return apps, 0, errRunAgainUnread
	}
	names := map[string]bool{}
	for _, a := range strings.Split(apps, ", ") {
		names[a] = true
	}
	for _, su := range suites {
		if !names[su.Name()] {
			continue
		}
		if err := rerun.RerequestCheckSuite(ctx, owner, name, su.ID); err != nil {
			s.runAgains.forget(key)
			var ge *github.Error
			if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound || ge.Status == http.StatusUnprocessableEntity) {
				return apps, asked, errRunAgainRefused
			}
			s.Log.Warn("run again: ask for the check to run again", "repo", repo, "pr", pr, "err", err)
			return apps, asked, errRunAgainUnread
		}
		asked++
	}
	if asked == 0 {
		s.runAgains.forget(key)
		return apps, 0, errRunAgainNone
	}
	return apps, asked, nil
}

// runAgainNote is what pull request pr's row says right after the press.
func runAgainNote(apps string) string {
	return "Asked " + apps + " to run again. Mergepace still waits for the check."
}

// runAgainCards is the change a press makes to the cards: the row says
// the check was asked, in place of its button.
func runAgainCards(pr int, apps string) func(*liveData) {
	return func(d *liveData) {
		d.Stuck = slices.Clone(d.Stuck)
		for i, l := range d.Stuck {
			if l.runAgainPR() == pr {
				d.Stuck[i].Note = runAgainNote(apps)
			}
		}
	}
}
