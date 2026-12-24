package web

// The facts the flow suggestions read, recorded when they happen (#6464;
// docs/design/stats/README.md, "Flow suggestions (amendment,
// 2026-12-12)"): a folder wait at the merge gate (freshHold), a merge train
// formed or skipped (mergetrain.go), a deploy of the default branch
// (checkDeploy) and the time a test run's first job waited for a test
// machine (noteCIEvent). Each is a stats-only event (internal/events),
// recorded once across server copies and restarts (firstEventOnce), and
// rolled up daily by the stats worker (stats.FlowDays). Nothing here reads
// the code host.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
)

const (
	// flowWaitsMax and flowWaitsPerRepo bound the folder waits remembered
	// as going on (so their end is recorded); one forgotten ends at its pull
	// request's next push, merge or close in the roll-up.
	flowWaitsMax     = 5000
	flowWaitsPerRepo = 500
	// flowKeysMax and flowKeysPerRepo bound the keys remembered as
	// recorded, so a repeat doesn't ask the database again.
	flowKeysMax     = 10000
	flowKeysPerRepo = 1000
)

// flowWait is a folder wait going on: the head held, the pull request
// ahead of it and the folder.
type flowWait struct {
	head   string
	other  int
	folder string
}

// flowState is one server's memory of the flow facts.
type flowState struct {
	waits *listcache.LRU[string, flowWait] // "repo#pr" (lower case) → its wait
	keys  *listcache.LRU[string, bool]     // "repo#key" (lower case) → recorded
}

func (s *Server) flow() *flowState {
	return s.per.flow.get(func() *flowState {
		return &flowState{
			waits: listcache.NewLRU[string, flowWait](flowWaitsMax, flowWaitsPerRepo, trainMarkRepo),
			keys:  listcache.NewLRU[string, bool](flowKeysMax, flowKeysPerRepo, trainMarkRepo),
		}
	})
}

// recordFlowOnce records e once under key (in e's repository): not again
// on this copy, and not when another copy, or this one before a restart,
// recorded it (firstEventOnce). e.At is now when not set.
func (s *Server) recordFlowOnce(e events.Event, key string) {
	if s.Events == nil || e.Repo == "" || key == "" {
		return
	}
	mem := strings.ToLower(e.Repo) + "#" + key
	st := s.flow()
	if _, done := st.keys.Get(mem); done {
		return
	}
	st.keys.Put(mem, true)
	if e.At.IsZero() {
		e.At = s.Now()
	}
	if !s.firstEventOnce(e.Repo, key) {
		return
	}
	s.Events.AddOnce(e, key, e.At)
}

// noteFolderWait records that the fresh-base rule holds pr of repo on head
// because other, in the same folders (dirs, or the whole repository with
// all), goes first: a folder_wait "on", once per head and pull request
// ahead.
func (s *Server) noteFolderWait(repo string, pr int, head string, other int, dirs []string, all bool) {
	if repo == "" || pr <= 0 || head == "" {
		return
	}
	w := flowWait{head: head, other: other, folder: events.WaitFolder(dirs, all)}
	s.flow().waits.Put(strings.ToLower(repo)+"#"+strconv.Itoa(pr), w)
	s.recordFlowOnce(events.Event{Repo: repo, Kind: events.FolderWait, PR: pr,
		Detail: events.FolderWaitDetail(w.head, w.other, w.folder, true)}, folderWaitKey(pr, w, "on"))
}

// noteFolderWaitEnd records that a folder wait this copy saw for pr of
// repo is over (the merge gate decided it again without one): a
// folder_wait "off". Nothing is recorded when none was seen.
func (s *Server) noteFolderWaitEnd(repo string, pr int) {
	if repo == "" || pr <= 0 {
		return
	}
	k := strings.ToLower(repo) + "#" + strconv.Itoa(pr)
	st := s.flow()
	w, ok := st.waits.Get(k)
	if !ok {
		return
	}
	st.waits.Delete(k)
	s.recordFlowOnce(events.Event{Repo: repo, Kind: events.FolderWait, PR: pr,
		Detail: events.FolderWaitDetail(w.head, w.other, w.folder, false)}, folderWaitKey(pr, w, "off"))
}

func folderWaitKey(pr int, w flowWait, state string) string {
	head := w.head
	if len(head) > 12 {
		head = head[:12]
	}
	return fmt.Sprintf("folder_wait:%d:%s:%d:%s", pr, head, w.other, state)
}

// noteTrainFormed records that train n formed in repo with pulls pull
// requests.
func (s *Server) noteTrainFormed(repo string, n, pulls int) {
	s.recordFlowOnce(events.Event{Repo: repo, Kind: events.TrainFormed, Detail: events.TrainFormedDetail(n, pulls)},
		"train_formed:"+strconv.Itoa(n))
}

// noteTrainSkipped records that no train formed in repo for code
// (events.TrainSkipCodes; anything else is unknown), at most once per code
// and hour.
func (s *Server) noteTrainSkipped(repo, code string) {
	code = events.TrainSkipCode(code)
	now := s.Now()
	hour := events.TrainSkipHour(now)
	s.recordFlowOnce(events.Event{Repo: repo, Kind: events.TrainSkipped, At: now, Detail: code},
		"train_skipped:"+code+":"+strconv.FormatInt(hour.Unix(), 10))
}

// trainOffCode is why no train may run for repo now, as a train_skipped
// code: the code host can't build one, or what the train's facts say
// (mergequeue.TrainFacts.Off). "" when merge.train is off or the code
// host's own queue is on (no train is meant to run), so nothing counts as
// skipped. It reads what trainOn reads: the settings and the Setup facts.
func (s *Server) trainOffCode(ctx context.Context, repo string) string {
	if h := s.trainHost(); h == nil || !h.Caps().Has(codehost.CapTrain) {
		return events.TrainSkipHost
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		return ""
	}
	if off := s.trainFacts(ctx, repo).Off(); off != "" {
		return string(off)
	}
	return events.TrainSkipUnknown
}

// noteTestQueued records how long a test run's first job waited for a test
// machine, from a workflow job delivery of repo: once per run and attempt,
// for a job that started (not one skipped or cancelled before it did).
func (s *Server) noteTestQueued(repo string, job github.CIJob) {
	if repo == "" || job.RunID <= 0 || job.StartedAt == nil || job.CreatedAt.IsZero() {
		return
	}
	switch {
	case job.Status == "in_progress":
	case job.Status == "completed" && job.Conclusion != "skipped" && job.Conclusion != "cancelled":
	default:
		return
	}
	attempt := max(job.RunAttempt, 1)
	s.recordFlowOnce(events.Event{Repo: repo, Kind: events.TestQueued, At: *job.StartedAt,
		Detail: events.TestQueuedDetail(job.RunID, attempt, job.StartedAt.Sub(job.CreatedAt))},
		fmt.Sprintf("test_queued:%d:%d", job.RunID, attempt))
}
