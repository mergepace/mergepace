package web

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/interrupted"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
)

// recordEvents notes pull requests opening, being pushed to and closing,
// reviews, and CI results and cancelled test runs on pull requests, in the
// event log. What a GitHub event means is decided here; the events stay
// generic.
func (s *Server) recordEvents(event, action, repo, defaultBranch string, pr *webhookPR, run *checkEvent, review *webhookReview) {
	s.recordEventsIn(context.Background(), event, action, repo, defaultBranch, pr, run, review)
}

// RecordHostStep records what happened to change number of a repository on
// another host, as recordEvents does for the main one, once whichever server
// copies hear of it and however often. Who opened or merged it isn't: a login
// there says nothing of the main host's.
func RecordHostStep(ctx context.Context, s *Server, repo string, number int, step codehost.Step) {
	key, action := fmt.Sprintf("host_step:%d:%s", number, step.What), string(step.What)
	switch step.What {
	case codehost.StepMerged:
		action = "closed"
	case codehost.StepPushed:
		key, action = key+":"+step.HeadSHA, "synchronize"
	case codehost.StepReopened, codehost.StepClosed: // can happen again
		// With no readable time every close would share one key and only
		// the first would be recorded. Then the minute it arrived in tells
		// two closes apart, and a delivery sent again by the host's retry
		// (seconds later) still counts once.
		at := step.At
		if at.IsZero() {
			at = s.Now().Truncate(time.Minute)
			key += ":unread"
		}
		key += ":" + at.Format(time.RFC3339)
	}
	if !s.firstEventOnce(repo, key) {
		return
	}
	pr := &webhookPR{Number: number, Title: step.Title, Body: step.Body, Merged: step.What == codehost.StepMerged, MergeCommitSHA: step.MergeCommit}
	pr.Head.Ref, pr.Head.SHA, pr.Base.Ref, pr.Base.Repo = step.Head, step.HeadSHA, step.Base, &github.Repo{FullName: repo}
	if !step.FromFork {
		pr.Head.Repo = pr.Base.Repo
	}
	s.recordEventsIn(ctx, "pull_request", action, repo, step.DefaultBranch, pr, nil, nil)
	if pr.Merged {
		s.saveMerged(repo, number, step.HeadSHA, s.Now())
	}
}

// HostClosed finishes the repository files task a change closed without
// merging names, as GitHub's webhook does (repoFilesClosed). Safe to repeat.
func HostClosed(ctx context.Context, s *Server, repo, body string) {
	s.repoFilesClosed(ctx, repo, body)
}

// recordEventsIn is recordEvents for a delivery's ctx (addHookWork).
func (s *Server) recordEventsIn(ctx context.Context, event, action, repo, defaultBranch string, pr *webhookPR, run *checkEvent, review *webhookReview) {
	if repo == "" {
		return
	}
	switch event {
	case "pull_request":
		if pr == nil {
			return
		}
		if action == "synchronize" {
			s.forgetPhase(repo, pr.Number) // the first decision after a push is recorded
			if pr.Head.SHA == "" {
				return // no commit to show
			}
			s.Events.Add(events.Event{Repo: repo, Kind: events.PRPushed, PR: pr.Number, Detail: head12(pr.Head.SHA)})
			s.recordSize(repo, events.PRPushed+":"+pr.Head.SHA, pr)
			freshEnded(s, repo, pr.Number, s.now()) // the old head never merges: its folders are free (#1804)
			return
		}
		kind := ""
		switch {
		case action == "opened":
			kind = events.PROpened
		case action == "reopened":
			kind = events.PRReopened
		case action == "closed" && pr.Merged:
			kind = events.PRMerged
		case action == "closed":
			kind = events.PRClosed
		default:
			return
		}
		var p github.PullRequest
		p.Head.Ref, p.User.Login = pr.Head.Ref, pr.User.Login
		p.Head.Repo, p.Base.Repo = pr.Head.Repo, pr.Base.Repo // a fork's branch is never an agent's
		// Agent or person follows the lists of the repository with its
		// current ID. While those can't be read the event has no label
		// (Detail is the branch alone), rather than one from the server's
		// lists. The merge brake counts such a merge as an agent's (fail
		// closed); no agent merge, and no first merge, is noted for it.
		// Only the agent lists are read: no found entries (savedInForce),
		// as in force at levels once the switch is on.
		cfg, err := s.savedInForce(context.Background(), repo)
		who, detail := "", pr.Head.Ref
		if !settingsStop(err) {
			who = "person"
			tasks := append(pullRequestTasks(pr.Head.Ref, github.ClosedBy(pr.Body), github.PartOf(pr.Body), github.FixedTasks(pr.Body)), route.ClosingRefs(pr.Body)...)
			if replay.IsAgent(p.Neutral(), cfg) || (!p.FromFork() && s.claimedTasks(context.Background(), repo, tasks)) {
				who = "agent"
			}
			detail = who + " " + pr.Head.Ref
			if kind == events.PRMerged && pr.MergedBy != nil {
				detail += " " + mergedByMark(who, pr.User.Login, pr.MergedBy.Login, cfg.Agents.Authors)
			}
		}
		e := events.Event{Repo: repo, Kind: kind, PR: pr.Number, Agent: pr.User.Login, Detail: detail}
		if kind == events.PRMerged {
			e.Title = titleLine(pr.Title)
		}
		e.RepoPublic = kind == events.PRMerged && pr.Base.Repo != nil && pr.Base.Repo.Visibility == "public"
		if who == "agent" {
			e.Task, _ = workTask(context.Background(), s, repo, pr.Head.Ref, pr.Body)
		} else if refs := closingRefs(pr.Body); len(refs) > 0 {
			e.Task = refs[0]
		}
		if kind == events.PRReopened {
			s.forgetPhase(repo, pr.Number) // the first decision after a reopen is recorded
		}
		e.At = s.now().UTC() // as Add would: the merge and its first_merge step share it
		s.Events.Add(e)
		if kind == events.PRClosed {
			freshEnded(s, repo, pr.Number, e.At) // closed without merging: its folders are free (#1804)
		}
		if kind == events.PRMerged {
			s.recordMerge(repo, pr, who, cfg.Agents.Authors) // pr_merged's Detail stays as the stats read it
		}
		s.noteFirstMerge(e) // only a merge marked an agent's counts
		if kind == events.PRMerged && who == "agent" && pr.MergedBy != nil {
			s.noteAgentMerge(repo, pr.Number, pr.User.Login, pr.MergedBy.Login, cfg.Agents.Authors)
		}
		if kind == events.PROpened || kind == events.PRMerged {
			s.recordSize(repo, kind, pr)
			s.recordOutsidePaths(ctx, repo, kind, pr, e.Task)
		}
		if kind == events.PROpened {
			if n := revertedNumber(repo, pr.Body); n > 0 {
				s.Events.AddOnce(events.Event{Repo: repo, Kind: events.PRReverts, PR: pr.Number, Detail: strconv.Itoa(n)},
					fmt.Sprintf("pr_reverts:%d:%d", pr.Number, n), time.Time{})
			}
		}
		if kind == events.PRMerged {
			s.refreshAfterMerge(repo) // only a merge changes what the Report counts (#3504)
		}
	case "workflow_run":
		if action != "completed" || run == nil {
			return
		}
		s.recordTestRun(repo, run, defaultBranch)
		kind := events.CIFailed
		switch run.Conclusion {
		case "success":
			kind = events.CIPassed
		case "cancelled", "stale", "action_required":
			// Stopped without a verdict, so neither passed nor failed:
			// cancelled (a newer push stops it), stale (superseded or too
			// old) or waiting for a person to approve it (action_required).
			// It is kept as tests_cancelled with the whole minutes it ran.
			prs := run.prNumbers(repo)
			if len(prs) == 0 {
				return
			}
			// The name is capped so the minutes, last, always fit in Detail.
			detail := fmt.Sprintf("%s %d", capText(run.Name, 150), runMinutes(run.RunStartedAt, run.UpdatedAt))
			// A redelivery repeats the run ID and attempt: it is recorded once.
			for _, n := range prs {
				e := events.Event{Repo: repo, Kind: events.TestsCancelled, PR: n, Detail: detail}
				if run.ID == 0 {
					s.Events.Add(e) // no run ID to tell a redelivery by
					continue
				}
				key := fmt.Sprintf("tests_cancelled:%d:%d:%d", run.ID, run.RunAttempt, n)
				// After a restart, a kept event made since this attempt
				// started is this one; a later attempt starts after it.
				since := run.RunStartedAt
				if since.IsZero() {
					since = run.CreatedAt
				}
				if s.firstEventOnce(repo, key) {
					s.Events.AddOnce(e, key, since)
				}
			}
			return
		case "skipped", "neutral", "":
			return // not a verdict on the change
		}
		for _, n := range run.prNumbers(repo) {
			s.Events.Add(events.Event{Repo: repo, Kind: kind, PR: n, Detail: run.Name})
			if kind == events.CIFailed {
				// A newer failure on the head the mark was kept for (a
				// re-run that really failed this time) isn't known to
				// be clean-up only until the dispatcher reads it again:
				// the Stuck page shows it as failing until then. A late
				// failure of an older head leaves the mark alone.
				s.forgetCleanup(repo, n, run.HeadSHA)
			}
		}
	case "pull_request_review":
		// Plain comments (state commented) and dismissals are no verdict.
		if action != "submitted" || pr == nil || review == nil || review.User.Login == "" {
			return
		}
		verdict := ""
		switch strings.ToLower(review.State) {
		case "approved":
			verdict = "approved"
		case "changes_requested":
			verdict = "changes_asked"
		default:
			return
		}
		head := review.CommitID
		if head == "" {
			head = pr.Head.SHA
		}
		s.Events.Add(events.Event{Repo: repo, Kind: events.Review, PR: pr.Number, Agent: review.User.Login,
			Detail: verdict + " " + head12(head), Title: titleLine(firstLine(review.Body)),
			Link: reviewLink(repo, pr.Number, review.HTMLURL)})
	}
}

// revertLine is the line GitHub writes in a revert pull request:
// "Reverts owner/repo#41".
var revertLine = regexp.MustCompile(`(?im)^\s*reverts\s+([\w.-]+/[\w.-]+)#([1-9][0-9]{0,8})\b`)

// revertedNumber is the number of the pull request a revert's text says it
// reverts, when that is in repo itself (a reference to another repository
// counts for nothing); 0 when there is none. Only the number is kept.
func revertedNumber(repo, body string) int {
	for _, m := range revertLine.FindAllStringSubmatch(body, 20) {
		if strings.EqualFold(m[1], repo) {
			n, _ := strconv.Atoi(m[2])
			return n
		}
	}
	return 0
}

// recordIssueEvents notes, for an issue (not a pull request): its closing
// with the reason, the question label set or removed on a ready task, the
// "Caused by: #N" numbers a new or edited text adds, and its Check line
// (learn.NoteCheckLine: a number and a direction, never the text). Stats
// only; each delivery is recorded once (a redelivery carries the same
// updated_at).
func (s *Server) recordIssueEvents(event, repo string, p *webhookPayload) {
	if event != "issues" || repo == "" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
		return
	}
	if x, ok := s.Usage.(checkLineSaver); ok {
		labels := make([]string, 0, len(p.Issue.Labels))
		for _, l := range p.Issue.Labels {
			labels = append(labels, l.Name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), eventOnceWait)
		err := learn.NoteCheckLine(ctx, x, repo, p.Issue.Number, p.Action, labels, p.Issue.Body, s.Now())
		cancel()
		if err != nil {
			s.Log.Warn("webhook: couldn't save an issue's Check line", "repo", repo, "issue", p.Issue.Number, "err", err)
		}
	}
	task := "#" + strconv.Itoa(p.Issue.Number)
	once := func(kind, detail string) {
		key := fmt.Sprintf("%s:%s:%s:%s:%s", kind, task, p.Action, detail, p.Issue.UpdatedAt)
		s.Events.AddOnce(events.Event{Repo: repo, Kind: kind, Task: task, Detail: detail}, key, time.Time{})
	}
	switch p.Action {
	case "opened", "reopened", "edited", "labeled", "unlabeled":
		// A change a waiting planner starts again for (#100): the action
		// only, never the text.
		once(events.IssueChanged, p.Action)
	}
	switch p.Action {
	case "closed":
		switch p.Issue.StateReason {
		case "completed", "not_planned", "duplicate": // any other reason isn't guessed
			once(events.IssueClosed, p.Issue.StateReason)
		}
	case "labeled", "unlabeled":
		if p.Label == nil {
			return
		}
		cfg, err := s.savedInForce(context.Background(), repo)
		if settingsStop(err) {
			return
		}
		question := cmp.Or(cfg.Tasks.QuestionLabel, config.DefaultQuestionLabel)
		if !strings.EqualFold(p.Label.Name, question) {
			return
		}
		ready := false // only on a task: an issue with the task label
		for _, l := range p.Issue.Labels {
			if strings.EqualFold(l.Name, cfg.Tasks.Label) {
				ready = true
			}
		}
		if !ready {
			return
		}
		detail := "set"
		if p.Action == "unlabeled" {
			detail = "removed"
		}
		once(events.TaskQuestion, detail)
	case "opened", "edited":
		var before []int
		if p.Action == "edited" {
			if p.Changes == nil || p.Changes.Body == nil {
				return // the text didn't change
			}
			before = route.ParseCausedBy(p.Changes.Body.From)
		}
		for _, n := range route.ParseCausedBy(p.Issue.Body) {
			if !slices.Contains(before, n) {
				once(events.TaskCausedBy, strconv.Itoa(n))
			}
		}
	}
}

// noteLandLabel saves that a pull request's landing label
// (merging.land_label, #1563) was put on or taken off, and by whom
// (landlabel.Event), at the time the code host says, so a delivery that comes
// twice or late never counts as a newer change. While the settings can't be
// read every label change is saved: only the label's own is ever read. One
// put on with no readable time isn't saved (it doesn't count); one taken off
// counts from now.
func (s *Server) noteLandLabel(ctx context.Context, event string, p *webhookPayload) {
	repo := repoName(p.Repository)
	if event != "pull_request" || (p.Action != "labeled" && p.Action != "unlabeled") || repo == "" || !p.fits(event) || p.Label == nil || p.PullRequest.Number <= 0 {
		return
	}
	cfg, err := s.savedInForce(ctx, repo)
	if !settingsStop(err) && (cfg.Merging.LandLabel == "" || !strings.EqualFold(strings.TrimSpace(p.Label.Name), cfg.Merging.LandLabel)) {
		return
	}
	c := landlabel.Change{Added: p.Action == "labeled"}
	if p.Sender != nil {
		c.By = p.Sender.Login
	}
	if json.Unmarshal(p.PullRequest.UpdatedAt, &c.At) != nil || c.At.IsZero() {
		if c.Added {
			return
		}
		c.At = s.Now()
	}
	e := landlabel.Event(repo, p.PullRequest.Number, p.Label.Name, c)
	key := fmt.Sprintf("%s:%d:%s:%s", e.Kind, e.PR, e.Detail, c.At.UTC().Format(time.RFC3339))
	if s.firstEventOnce(repo, key) {
		s.Events.AddOnce(e, key, c.At)
	}
}

// outsideAuthor reports whether assoc, the author_association GitHub sends
// with an issue, says its author has no write access: someone with no tie
// to the repository, or one who only contributed. Everything else counts as
// write access, so no triage starts: the owner, collaborators and
// organization members (some may only read, but that can't be told from
// the event), and a value that is missing or not known (fail closed:
// outside text never starts an agent by default).
func outsideAuthor(assoc string) bool {
	switch assoc {
	case "NONE", "CONTRIBUTOR", "FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER":
		return true
	}
	return false
}

// noteTriageAsked saves, once per issue, that someone without write access
// opened an issue in repo while its triage setting is on
// (events.TriageAsked), so the dispatcher may start the triage agent for it
// (launch design, "Triage"). It reads nothing from the code host: the
// author's access comes with the event. A delivery that doesn't have the
// issues shape, or is too old (a body sent again later), saves nothing, and
// settings that can't be read count as triage off. It says whether it saved
// one, so the delivery runs the dispatcher.
func (s *Server) noteTriageAsked(event, repo string, p *webhookPayload) bool {
	if event != "issues" || p.Action != "opened" || repo == "" || !p.fits(event) {
		return false
	}
	is := p.Issue
	if is.PullRequest != nil || is.Number <= 0 || is.State != "open" || !outsideAuthor(is.AuthorAssociation) {
		return false
	}
	if !p.recent(event, s.Now()) {
		return false
	}
	if s.Router == nil {
		return false
	}
	// The settings the dispatcher reads; ones that can't be read count as
	// triage off.
	if cfg, err := s.Router.ConfigOf(repo); err != nil || cfg.TriageLevel() != config.TriageOn {
		return false
	}
	n := strconv.Itoa(is.Number)
	return s.Events.AddOnce(events.Event{Repo: repo, Kind: events.TriageAsked, Task: "#" + n, Detail: n},
		events.TriageAsked+":#"+n, s.Now().Add(-hookRecentFor))
}

// capText is s cut to at most n bytes, on a character boundary.
func capText(s string, n int) string {
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// runMinutes is the whole minutes a run ran, from its own start and end
// times; 0 when either is missing or the end isn't after the start.
func runMinutes(started, ended time.Time) int {
	if started.IsZero() || ended.IsZero() || !ended.After(started) {
		return 0
	}
	return int(ended.Sub(started) / time.Minute)
}

// recordSize notes a pull request's size from its payload, when the
// payload has all four numbers. A redelivery of the same action on the same
// pull request is recorded once (in memory only: after a restart, or on a
// second running copy, a redelivery adds a second row).
func (s *Server) recordSize(repo, kind string, pr *webhookPR) {
	if pr.Additions == nil || pr.Deletions == nil || pr.ChangedFiles == nil || pr.Commits == nil {
		return
	}
	detail := fmt.Sprintf("+%d -%d files %d commits %d", *pr.Additions, *pr.Deletions, *pr.ChangedFiles, *pr.Commits)
	key := fmt.Sprintf("pr_size:%d:%s:%s", pr.Number, kind, detail)
	s.Events.AddOnce(events.Event{Repo: repo, Kind: events.PRSize, PR: pr.Number, Detail: detail}, key, time.Time{})
}

// workTask is the task an agent's pull request is for, from its branch and
// description, or "" when it names none Mergepace knows: the issue it says
// it closes ("Fixes #12"), the Mergepace task it fixes ("Fixes
// mergepace:fix-main"), its branch when it is "Part of #12" (the claim is
// for the task itself or for the branch, so the stats find the hand-off),
// or else a task an agent claimed, from a connected tracker ("LIN-482"),
// Mergepace's own list or named by the agent itself: the one its branch is
// named after, or the first one it says it finishes. That is read from the
// saved claims, not from the lists as prTask does: a claim ends once the
// pull request is open, a task being worked on may leave its list, and
// nothing here waits for a tracker to answer. An error says the claims
// couldn't be read.
func workTask(ctx context.Context, s *Server, repo, branch, body string) (string, error) {
	if refs := closingRefs(body); len(refs) > 0 {
		return refs[0], nil
	}
	if fixes := github.FixedTasks(body); len(fixes) > 0 {
		return fixes[0], nil
	}
	if len(github.PartOf(body)) > 0 {
		return branch, nil
	}
	return claimedTask(ctx, s, repo, append([]string{branch}, route.ClosingRefs(body)...))
}

// claimedTask is the first of names an agent claimed in repo, as its newest
// claim spells it, or "" when none was: names from a description are only
// candidates ("Fixes the login bug" names "the"). All are looked up in one
// read; its error comes back only when no claim was found.
func claimedTask(ctx context.Context, s *Server, repo string, names []string) (string, error) {
	key := func(name string) string { return strings.ToLower(strings.TrimSpace(name)) }
	claimed := map[string]string{}
	_, err := s.taskClaimedWhere(ctx, repo, names, func(e events.Event) bool {
		if claimed[key(e.Task)] == "" {
			claimed[key(e.Task)] = e.Task
		}
		return key(e.Task) == key(names[0]) // nothing goes before the first: stop there
	})
	for _, name := range names {
		if task := claimed[key(name)]; task != "" {
			return task, nil
		}
	}
	return "", err
}

// recordOutsidePaths notes how many of a pull request's changed files fall
// outside the Paths of its task (events.PROutsidePaths). The task's Paths
// are read in the background work from saved state (taskPathsNow: the ready
// task's, or else its first saved claim, plus the files added to its claims),
// never from the events kept in memory, so a restart loses nothing; with none
// (or no task) nothing is recorded. The file list is the router's,
// kept per head commit, so a head it already read costs no host call. A
// read may take many pages, so it runs apart from the delivery, like
// followMainIf, and is waited on through mainFollowing.
func (s *Server) recordOutsidePaths(ctx context.Context, repo, kind string, pr *webhookPR, task string) {
	if s.Router == nil || task == "" || pr.Head.SHA == "" {
		return
	}
	// A burst of deliveries for one pull request's head makes one read:
	// one waiting takes the newest Paths, one running drops the rest.
	work := fmt.Sprintf("outside|%s|%d|%s|%s", strings.ToLower(repo), pr.Number, strings.ToLower(pr.Head.SHA), kind)
	s.addHookWork(ctx, hookWork{Repo: repo, Key: work, Kind: "outside", Facts: &outsideFacts{Kind: kind, PR: pr.Number, Head: pr.Head.SHA, Task: task}})
}

// outsideFacts is what recordOutsidePaths's read needs: the event's kind,
// the pull request, its head and its task.
type outsideFacts struct {
	Kind string `json:"kind"`
	PR   int    `json:"pr"`
	Head string `json:"head"`
	Task string `json:"task"`
}

func (f *outsideFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	// The task's Paths come from saved state, once per burst, apart
	// from the delivery: none readable means nothing is recorded.
	paths, ok := s.taskPathsNow(ctx, repo, f.Task)
	if !ok || len(paths) == 0 {
		return
	}
	var p github.PullRequest
	p.Number, p.Head.SHA = f.PR, f.Head
	outside, total, atLeast, ok, err := s.Router.OutsidePaths(ctx, repo, p.Neutral(), paths)
	if err != nil || !ok {
		return // not read: nothing is guessed
	}
	detail := fmt.Sprintf("%d of %d", outside, total)
	if atLeast {
		detail = "at least " + detail
	}
	key := fmt.Sprintf("pr_outside_paths:%d:%s:%s", f.PR, f.Kind, detail)
	s.Events.AddOnce(events.Event{Repo: repo, Kind: events.PROutsidePaths, PR: f.PR, Task: f.Task, Detail: detail}, key, time.Time{})
}

// mergePaths is paths followed by the added ones it lacks, each once.
func mergePaths(paths, added []string) []string {
	out := slices.Clone(paths)
	seen := make(map[string]bool, len(paths)+len(added))
	for _, p := range paths {
		seen[p] = true
	}
	for _, p := range added {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// EventOnce is the database's record of events recorded once
// (store.DB.ClaimEventOnce). Server.EventOnce holds it; while there is no
// database it returns ErrNoDatabase, and nil means in memory only.
type EventOnce interface {
	ClaimEventOnce(ctx context.Context, repo, key string, now time.Time) (bool, error)
}

// eventOnceWait caps the database call that de-duplicates one event, so a
// slow database can't hold the webhook delivery.
const eventOnceWait = 2 * time.Second

// firstEventOnce says whether the event with key in repo is new across
// server copies and restarts: it claims key on the database. Without a
// database, or when the database can't answer, it says true and the
// in-memory de-duplication (events.Log.AddOnce) alone decides.
func (s *Server) firstEventOnce(repo, key string) bool {
	db := s.EventOnce
	if db == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), eventOnceWait)
	defer cancel()
	first, err := db.ClaimEventOnce(ctx, repo, key, s.Now())
	if errors.Is(err, ErrNoDatabase) {
		return true // not connected: in memory only, as without a database
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't check whether an event was already recorded; recording it if this copy hasn't", "repo", repo, "err", err)
		return true
	}
	return first
}

// recordTestRun notes a finished test run with its conclusion and minutes,
// on each pull request it lists, or (PR 0, with the branch) when a push to
// the default branch started it. Only names, conclusions and times are read.
func (s *Server) recordTestRun(repo string, run *checkEvent, defaultBranch string) {
	if run.Conclusion == "" {
		return
	}
	// The name is capped so the conclusion and minutes always fit in Detail.
	// Cut at 150 bytes: with the conclusion (30), minutes and branch (100)
	// the whole Detail stays under the 300-byte cut in events.
	detail := fmt.Sprintf("%s %s %d", capText(run.Name, 150), capText(run.Conclusion, 30), runMinutes(run.RunStartedAt, run.UpdatedAt))
	since := run.RunStartedAt
	if since.IsZero() {
		since = run.CreatedAt
	}
	// A redelivery repeats the run ID and attempt: it is recorded once.
	once := func(pr int, d string) {
		e := events.Event{Repo: repo, Kind: events.TestRun, PR: pr, Detail: d}
		if run.ID == 0 {
			s.Events.Add(e) // no run ID to tell a redelivery by
			return
		}
		key := fmt.Sprintf("test_run:%d:%d:%d", run.ID, run.RunAttempt, pr)
		if !s.firstEventOnce(repo, key) {
			return // another copy, or this one before a restart, recorded it
		}
		// The key is claimed on the database before the event is saved (the
		// persister saves later), and AddOnce can't report a failed save: a
		// crash or failed flush in between loses this row for
		// store.KeepEventOnce. Rare, and only the stats: accepted. (#848)
		// After a restart, a kept event made since this attempt started is
		// this one; a later attempt starts after it (as for tests_cancelled).
		// test_run is stats-only, so none is kept in memory to match
		// today: since is ignored and only the key counts (see AddOnce).
		s.Events.AddOnce(e, key, since)
	}
	prs := run.prNumbers(repo)
	for _, n := range prs {
		once(n, detail)
	}
	// Test runs are de-duplicated on the database when there is one
	// (firstEventOnce), so a redelivery after a restart or to a second copy
	// adds no second row; without one, in memory only.
	// A default-branch run is a push to this repository's default branch.
	// A fork's pull request lists no pull requests and may come from the
	// fork's own "main", so the event and the head repository are checked.
	if len(prs) == 0 && defaultBranch != "" && run.HeadBranch == defaultBranch &&
		run.Event == "push" && run.HeadRepository != nil && strings.EqualFold(run.HeadRepository.FullName, repo) {
		once(0, detail+" "+capText(run.HeadBranch, 100))
	}
}

// webhookPayload is the part of a webhook delivery Mergepace reads.
type webhookPayload struct {
	Action       string       `json:"action"`
	Repository   *webhookRepo `json:"repository"`
	Installation *struct {
		ID int64 `json:"id"`
		// SuspendedAt is set on installation suspend: when it was
		// suspended (#1648).
		SuspendedAt json.RawMessage `json:"suspended_at"`
		// Permissions are what the installation allows now, as the
		// delivery says them ("actions": "write").
		Permissions map[string]string `json:"permissions"`
		// Account is the organization or person it is installed on.
		Account *struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
			// Type is "Organization" or "User".
			Type string `json:"type"`
		} `json:"account"`
	} `json:"installation"`
	PullRequest *webhookPR     `json:"pull_request"`
	Review      *webhookReview `json:"review"` // pull_request_review
	Issue       *webhookIssue  `json:"issue"`
	Label       *webhookLabel  `json:"label"` // issues and pull requests labeled / unlabeled
	CheckRun    *checkEvent    `json:"check_run"`
	CheckSuite  *checkEvent    `json:"check_suite"`
	WorkflowRun *checkEvent    `json:"workflow_run"`
	SHA         string         `json:"sha"` // status events
	// MergeGroup is set on merge_group events: the commit the merge queue
	// tests (mergeGroupCheck).
	MergeGroup *webhookMergeGroup `json:"merge_group"`
	// Reason is why the merge queue took a pull request out (pull_request
	// dequeued): only matched against known reasons, never shown.
	Reason              string          `json:"reason"`
	Ref                 string          `json:"ref"`     // push events: "refs/heads/main"
	Before              string          `json:"before"`  // push events: the branch's head before the push
	After               string          `json:"after"`   // push events: the branch's new head
	Forced              bool            `json:"forced"`  // push events: the branch was force-pushed
	Deleted             bool            `json:"deleted"` // push events: the branch was deleted
	Commits             []webhookCommit `json:"commits"` // push events: the files each commit added and changed
	Repositories        []repoRef       `json:"repositories"`
	RepositoriesAdded   []repoRef       `json:"repositories_added"`
	RepositoriesRemoved []repoRef       `json:"repositories_removed"`
	// HeadCommit is, on push events, the branch's new head: its message is
	// read only on a claim's saved branch (noteSavedStop).
	HeadCommit *struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	} `json:"head_commit"`
	// Comment is checked for, and read only for a "Decision:" suggestion
	// (decisionsuggest.go): never followed.
	Comment json.RawMessage `json:"comment"`
	// Changes says, on repository renamed and transferred, what the
	// repository was called before.
	Changes *repoChanges `json:"changes"`
	// Organization is, on organization events, the organization as it is
	// now (other events may carry it too; only those read it).
	Organization *struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"organization"`
	// Sender is the account whose action sent the event.
	Sender *struct {
		Login string `json:"login"`
	} `json:"sender"`
}

// fits says whether the payload has the shape of event: the event header
// isn't signed, so another event's body sent under it must not act as it
// (#1648). The webhook checks it for state-changing deliveries; events
// whose shape isn't checked fit.
func (p *webhookPayload) fits(event string) bool {
	comment := present(p.Comment)
	switch event {
	case "issues":
		return p.Issue != nil && !comment
	case "issue_comment":
		return p.Issue != nil && comment
	case "pull_request":
		return p.PullRequest != nil && p.Review == nil && !comment
	case "pull_request_review":
		return p.PullRequest != nil && p.Review != nil && !comment
	case "pull_request_review_comment":
		return p.PullRequest != nil && comment
	case "repository":
		return p.Repository != nil && p.Issue == nil && p.PullRequest == nil
	case "installation":
		return p.Installation != nil && p.RepositoriesAdded == nil && p.RepositoriesRemoved == nil
	case "installation_repositories":
		return p.Installation != nil && p.Repositories == nil
	case "organization":
		return p.Organization != nil && p.Repository == nil && p.Issue == nil && p.PullRequest == nil
	}
	return true
}

// present says whether a field was sent with a value.
func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// changesState says whether event and action change what Mergepace holds
// (claims, tasks handed out, repositories and their places): such a
// delivery acts once, and only while it is recent (#1648).
func changesState(event, action string) bool {
	switch event {
	case "installation", "installation_repositories":
		return true
	case "repository":
		return action == "deleted" || action == "renamed" || action == "transferred"
	case "organization":
		return action == "renamed"
	case "issues":
		switch action {
		case "closed", "deleted", "transferred", "reopened", "labeled", "unlabeled":
			return true
		}
	case "pull_request":
		return action == "closed"
	}
	return false
}

// hookRecentFor is how old a state-changing delivery's own time may be:
// GitHub keeps deliveries for 3 days, so a redelivery from the app's
// settings still acts.
const hookRecentFor = 3 * 24 * time.Hour

// hookAheadMax is how far ahead of now a state-changing delivery's own
// time may be (clocks differ a little): a time further ahead is made up,
// and counts as too old (#1808).
const hookAheadMax = time.Hour

// recent says whether a state-changing delivery's signed time is within
// hookRecentFor of now: an issue's updated_at, a closed pull request's
// closed_at, a suspended installation's suspended_at. A time missing,
// unreadable or more than hookAheadMax ahead counts as too old. Other deliveries carry no such time and
// are recent.
func (p *webhookPayload) recent(event string, now time.Time) bool {
	var at json.RawMessage
	switch {
	case event == "issues":
		if p.Issue == nil {
			return false
		}
		at = p.Issue.UpdatedAt
	case event == "pull_request" && p.Action == "closed":
		if p.PullRequest == nil {
			return false
		}
		at = p.PullRequest.ClosedAt
	case event == "installation" && p.Action == "suspend":
		if p.Installation == nil {
			return false
		}
		at = p.Installation.SuspendedAt
	default:
		return true
	}
	var text string
	if json.Unmarshal(at, &text) != nil {
		return false
	}
	t, err := time.Parse(time.RFC3339, text)
	return err == nil && !t.Before(now.Add(-hookRecentFor)) && !t.After(now.Add(hookAheadMax))
}

// titleLine is outside text cut for an event's Title (a merged pull
// request's title, a review's first line): one line, at most
// events.TitleMax characters.
func titleLine(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if r := []rune(t); len(r) > events.TitleMax {
		t = string(r[:events.TitleMax-1]) + "…"
	}
	return t
}

// accountHolder keeps an account out of credits, and reads the holds of
// accounts (the launcher store, *store.DB, is one).
type accountHolder interface {
	HoldAccount(ctx context.Context, h interrupted.AccountHold) (interrupted.AccountHold, error)
	AccountHolds(ctx context.Context, accounts, launchers []string) ([]interrupted.AccountHold, error)
}

// noteSavedStop reads why a run stopped from its last save
// (docs/design/resume/README.md, sections 2 and 5; #1472, #1759): the fixed
// lines of the message of the commit pushed to branch, which the push event
// itself carries, so nothing is read from the git host. They count only on
// the saved branch Mergepace named for a claim, pushed by the account that
// claim's run called in as, and only to hold that account's starts while it
// is out of credits (interrupted.HoldFromSave): the provider's account of
// the launcher of the start Mergepace saved for that claim, else that
// launcher alone, else the whole login. A stop a final report already held
// makes no second hold (interrupted.AccountHold.HeldElsewhere). Anything
// else, and anything that can't be read, changes nothing: the silence rules
// then decide, as for a run that left no word.
func (s *Server) noteSavedStop(ctx context.Context, repo, branch string, p *webhookPayload) {
	if !savework.Named(branch) || p.Sender == nil || p.HeadCommit == nil || p.HeadCommit.ID != p.After {
		return
	}
	holder, ok := s.Launch.Store.(accountHolder)
	said := savework.Parse(p.HeadCommit.Message)
	if !ok || said.Reason == "" {
		return
	}
	run, err := s.savedBranchRun(ctx, repo, branch)
	if err != nil {
		s.Log.Warn("saved work: couldn't read whose saved branch was pushed to, so why its run stopped isn't used", "repo", repo, "err", err)
		return
	}
	if run.Account == "" || !strings.EqualFold(run.Account, p.Sender.Login) || !strings.EqualFold(run.Start, said.StartID) {
		return
	}
	s.Log.Info("saved work: a run's last save says why it stopped", "repo", repo, "start", run.Start, "why", said.Reason)
	provider := func(string) string { return "" }
	if run.Launcher != "" {
		run.Launcher, provider = s.savedRunLauncher(ctx, repo, run.Launcher)
	}
	h, ok := interrupted.HoldFromSave(said, repo, run, provider, pushTime(p.Repository, s.Now()))
	if !ok {
		return
	}
	held, err := holder.AccountHolds(ctx, []string{h.Account}, nil)
	if err != nil {
		s.Log.Warn("saved work: couldn't read the holds of an account out of credits", "repo", repo, "start", run.Start, "err", err)
		return
	}
	if h.HeldElsewhere(held) {
		return
	}
	if _, err := holder.HoldAccount(ctx, h); err != nil {
		s.Log.Warn("saved work: couldn't hold the starts of an account out of credits", "repo", repo, "start", run.Start, "err", err)
		return
	}
	s.Launch.kickIfLaunchers(repo) // so the account's next try is planned
}

// savedRunLauncher is launcher id among repo's launchers (its own and those
// of its organization or project in force for it, from saved data only) and
// the provider its kind runs (launcher.ProviderOf), as the dispatcher tells
// it. id is "" when the launchers can't be read or id is gone: the stop then
// holds the whole login, the strictest.
func (s *Server) savedRunLauncher(ctx context.Context, repo, id string) (string, func(string) string) {
	none := func(string) string { return "" }
	ls, err := s.launchersOf(ctx, repo, false)
	if err != nil {
		s.Log.Warn("saved work: couldn't read the launchers, so a run out of credits holds its whole login", "repo", repo, "err", err)
		return "", none
	}
	i := slices.IndexFunc(ls, func(l launcher.Launcher) bool { return l.ID == id })
	if i < 0 {
		return "", none
	}
	name := ""
	if k, ok := s.Launch.kindFor(ls[i].Kind); ok {
		name = launcher.ProviderOf(k)
	}
	return id, func(string) string { return name }
}

// savedBranchRun is the run whose claim branch was named for
// (savework.IsFor), among repo's claims now and those that ended lately: its
// start's ID, the account it called in as and the launcher it went through,
// as Mergepace saved the start. All are "" when there is none, it wasn't
// started by Mergepace, or it never called in.
func (s *Server) savedBranchRun(ctx context.Context, repo, branch string) (interrupted.SavedRun, error) {
	if s.Router == nil || s.Router.Leases == nil {
		return interrupted.SavedRun{}, nil
	}
	now := s.Now()
	claims, err := s.Router.Leases.ReadActive(repo, now)
	if err != nil {
		return interrupted.SavedRun{}, err
	}
	ends, err := s.Router.Leases.ReadEveryEnd(repo, now)
	if err != nil {
		return interrupted.SavedRun{}, err
	}
	agent := ""
	for _, l := range claims {
		if savework.IsFor(branch, l.Task, l.ID) {
			agent = l.Agent
		}
	}
	for _, e := range ends {
		if savework.IsFor(branch, e.Task, e.ID) {
			agent = e.Agent
		}
	}
	_, id, ok := launcher.StartIDFromAgent(agent)
	if !ok {
		return interrupted.SavedRun{}, nil
	}
	st, found, err := s.findStart(ctx, repo, id, now)
	if err != nil || !found {
		return interrupted.SavedRun{}, err
	}
	return interrupted.SavedRun{Start: st.ID, Account: st.MCPLogin, Launcher: st.LauncherID}, nil
}

// firstLine is the first line of text that isn't blank, or "" when there
// is none.
func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// reviewAnchor is the fragment of a review's address on the code host.
var reviewAnchor = regexp.MustCompile(`^pullrequestreview-[0-9]{1,20}$`)

// reviewLink is a review's address as a delivery gave it (#1948), kept only
// when it is plainly that review of pull request pr in repo: https, no
// account or query, the path /<repo>/pull/<pr> and a review's anchor.
// Anything else, or one longer than events.LinkMax, is "": the event is
// recorded without a link, as before.
func reviewLink(repo string, pr int, raw string) string {
	if raw == "" || len(raw) > events.LinkMax {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Opaque != "" {
		return ""
	}
	if !strings.EqualFold(u.EscapedPath(), "/"+repo+"/pull/"+strconv.Itoa(pr)) || !reviewAnchor.MatchString(u.Fragment) {
		return ""
	}
	return u.String()
}
