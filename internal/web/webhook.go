package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostevents"
	signature "github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/slot"
)

// Webhook limits. The events Mergepace uses are small; a bigger delivery is
// refused, and routing then catches up within a minute anyway.
const (
	maxWebhookBody  = 5 << 20
	maxWebhookCalls = 8 // signed deliveries worked on at once
	// webhookSlotWait is how long after it arrives a delivery may wait for
	// one of those slots: its work may still start inside the request
	// (webhookWorkBudget), and GitHub gets its answer in time.
	webhookSlotWait = 5 * time.Second
)

// webhookReadFor bounds reading one delivery's body, so a slow sender
// can't hold a connection for the server's whole read limit. GitHub sends
// its small bodies at once. Tests shorten it.
var webhookReadFor = 10 * time.Second

var sigHeader = regexp.MustCompile(`^sha256=[0-9a-f]{64}$`)

// webhookSigned says whether sig signs body with the webhook secret or,
// during a rotation, with the old one (WebhookSecretOld). An empty secret
// never verifies anything.
func (s *Server) webhookSigned(body []byte, sig string) bool {
	if s.WebhookSecret != "" && signature.Verify([]byte(s.WebhookSecret), body, sig) {
		return true
	}
	return s.WebhookSecretOld != "" && signature.Verify([]byte(s.WebhookSecretOld), body, sig)
}

// webhook receives GitHub App events. Each one is checked against the
// webhook secret; it then refreshes what Mergepace has cached, so routing
// sees a merge or a new push at once instead of up to a minute later.
func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	// GitHub's 10 seconds count from here: a rename has renameWait from
	// the delivery's arrival, not from when it gets to it.
	arrived := s.Now()
	if s.WebhookSecret == "" {
		http.Error(w, "Webhooks are off. Set MERGEPACE_WEBHOOK_SECRET to turn them on.", http.StatusServiceUnavailable)
		return
	}
	// An address that sent too many requests with a bad signature in the
	// last minute is refused before its body is read, so senders without
	// the secret can't each make Mergepace hold up to maxWebhookBody
	// (#1768). Every request below that isn't verified counts against its
	// address; a verified delivery never does.
	if s.hookBlocked(w, r) {
		return
	}
	// Refuse obvious junk before reading the body.
	if !sigHeader.MatchString(r.Header.Get("X-Hub-Signature-256")) || r.Header.Get("X-GitHub-Event") == "" {
		s.hookFailed(w, r, http.StatusUnauthorized, "Bad signature.")
		return
	}
	// The body is read under its own short limit, before a slot is taken:
	// a slot is only for a delivery whose signature holds, so senders
	// without the secret can't keep GitHub's deliveries out (#1629). A
	// connection that can't take a deadline (a test recorder) reads as
	// before.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(webhookReadFor))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.hookFailed(w, r, http.StatusRequestEntityTooLarge, "Payload too large.")
			return
		}
		s.hookFailed(w, r, http.StatusBadRequest, "Couldn't read the payload.")
		return
	}
	if !s.webhookSigned(body, r.Header.Get("X-Hub-Signature-256")) {
		s.hookFailed(w, r, http.StatusUnauthorized, "Bad signature.")
		return
	}
	s.handleDelivery(w, r, arrived, body, false)
}

// handleDelivery acts on a delivery whose signature holds, received at
// arrived. passed says another server copy received it and passed it here,
// to this repository's leader (leader.go); one received here about a
// repository another copy leads is passed to it instead.
func (s *Server) handleDelivery(w http.ResponseWriter, r *http.Request, arrived time.Time, body []byte, passed bool) {
	if s.hooks != nil {
		wait := webhookSlotWait - s.Now().Sub(arrived)
		if passed {
			wait = 0 // kept and tried again
		}
		release, ok := slot.Take(r.Context(), s.hooks, wait)
		if !ok {
			if passed {
				// Kept and tried again (actOnHandoff), which holds the
				// brake if it never gets through.
				http.Error(w, "Busy; this delivery is tried again soon.", http.StatusServiceUnavailable)
				return
			}
			// GitHub doesn't send it again, so a merge it reports may
			// never be counted: the merges-per-hour brake holds its
			// repository for an hour (fail closed).
			s.noteDroppedDelivery(deliveryRepo(body))
			http.Error(w, "Busy; this delivery is dropped and routing catches up within a minute.", http.StatusServiceUnavailable)
			return
		}
		defer release()
	}
	// In requests mode the delivery's work runs inside its slot and
	// before its reply, which waits for it (#4907).
	w, r, finish := s.startHookBatch(w, r, arrived)
	defer finish()
	s.noteWebhook() // for /healthz/deep (health.go)
	event := r.Header.Get("X-GitHub-Event")
	var p webhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "The payload isn't JSON.", http.StatusBadRequest)
		return
	}
	// The event header isn't signed: a state-changing delivery whose
	// payload doesn't fit it (an issue_comment deleted body sent as issues)
	// is refused before anything is recorded for it (#1648).
	if changesState(event, p.Action) && !p.fits(event) {
		http.Error(w, "The payload doesn't match its event.", http.StatusBadRequest)
		return
	}
	s.Log.Info("webhook", "event", event, "action", p.Action, "delivery", r.Header.Get("X-GitHub-Delivery"), "passed", passed)
	// About a repository another server copy leads: every decision for it
	// is made there, so the delivery is passed to it through the database
	// and acted on there, once (its claim below is taken there).
	if !passed && s.passDelivery(r.Context(), event, p.Action, r.Header.Get("X-GitHub-Delivery"), repoName(p.Repository), body) {
		hookReplyCode(w, http.StatusAccepted, "Passed to the server copy that runs this repository.")
		return
	}
	// A delivery that changes state (releases claims, drops tasks, frees
	// places) acts once and only while it is recent: GitHub signs only the
	// body, so an old body could otherwise be sent again at any time
	// (#1648). Its key is claimed before it is handled, so of two copies
	// given the same delivery at once only one acts, and the claim is given
	// back if handling fails, so Redeliver still works (#1808).
	if event == "installation" || event == "installation_repositories" {
		// Cached tokens go first, whatever the delivery says, even a
		// repeated or too-old one (dropping a cache changes nothing): a
		// read below, and any later one, then asks GitHub afresh.
		s.forgetInstallation(&p)
	}
	// Kept repository IDs the delivery says may be wrong now go first too,
	// for the same reason: the next read asks GitHub, so a repository
	// replaced under the same name never gets the old one's ID. Other
	// server copies are told through the database; when that fails,
	// nothing more changes and the delivery asks to be sent again, which
	// tells them again (#3163).
	if err := s.forgetRepoIDs(r.Context(), event, &p); err != nil {
		s.Log.Warn("webhook: couldn't tell the other server copies to forget repository IDs; nothing more changed", "event", event, "err", err)
		w.Header().Set("Retry-After", "60")
		http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
		return
	}
	handled, partly, key := false, false, ""
	if changesState(event, p.Action) {
		if !p.recent(event, s.Now()) {
			hookReply(w, "Too old to act on; nothing changed.")
			return
		}
		key = webhookKey(event, body)
		at, claimed, err := s.claimWebhook(r.Context(), key)
		if err != nil {
			s.Log.Warn("webhook: couldn't check whether a delivery was already handled; nothing changed", "event", event, "err", err)
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
		if !claimed {
			hookReply(w, "Already handled.")
			return
		}
		defer func() {
			if handled {
				s.doneWebhook(key)
				return
			}
			s.unclaimWebhook(key, at)
			// One line per claim given back (no payload), so a
			// delivery can be followed through its redeliveries.
			s.Log.Info("webhook: delivery not finished; its claim is given back, so a redelivery acts", "delivery", r.Header.Get("X-GitHub-Delivery"), "event", event)
		}()
	}
	// A deletion due 30 days after an uninstall starts without anyone
	// opening a page (at most once every few minutes per copy).
	s.kickOrgDeletesNow()
	if p.Sender != nil && createsContent(event, p.Action) && s.hub.counted.first(r.Header.Get("X-GitHub-Delivery")) {
		s.hub.writes.Note(p.Sender.Login, s.Now())
	}

	// Served from here on: a delivery takes its repository on against its
	// organization's cap of repositories, as a page or a call does. A
	// repository not taken on whose organization is full gets nothing
	// recorded or read for it. One "Stop using Mergepace" freed isn't
	// taken back by a delivery, and while the repositories can't be
	// counted only one known to hold a place is let through
	// (deliveryTakeOn). A rename or transfer names the repository's new
	// name, not recorded yet: it is never refused, and moves the old
	// name's place (renameRepo). A deleted repository takes no place: its
	// place is freed below.
	if repo := repoName(p.Repository); repo != "" && !(event == "repository" && (p.Action == "renamed" || p.Action == "transferred" || p.Action == "deleted")) {
		if code, msg := s.deliveryTakeOn(r.Context(), repo, repoOwnerID(p.Repository)); code != 0 {
			if code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "60")
			}
			http.Error(w, msg, code)
			return
		}
		fillOwner(r.Context(), s, p.Repository)
		nameOwner(r.Context(), s, p.Repository)
	}
	// Before anything is recorded for it: a server without the app gets
	// no installation event, so a webhook may be its first sight of a
	// repository (#1465).
	s.startNewSeen(r.Context(), repoName(p.Repository))
	s.setupWakeStopped(repoName(p.Repository))
	s.setupEvent(event, &p)
	s.accessEvent(r.Context(), event, &p)
	memberLeftEvent(s, event, &p, body)
	if repos := s.rerunAllowedRepos(event, &p); len(repos) > 0 {
		s.rerunAllowed(r.Context(), repos, arrived)
		s.rerunGranted(repos) // the re-runs on by default (#1918)
	}
	s.ownCheckEvent(r.Context(), event, &p)
	// Before the router's view is refreshed below, so it reads the run
	// this delivery reports (#3500).
	s.noteCIEvent(r.Context(), event, repoName(p.Repository), body)
	s.noteAlertEvent(r.Context(), event, repoName(p.Repository))
	s.notePush(event, &p)
	forgetShared(s.GitHub, event, &p) // what pages share of a changed repository (#1832)
	// A merge keeps its changed files for suggested files (mergedfiles.go).
	s.noteMerged(event, &p)
	// Before the check this delivery queues, which then finds a commit
	// the merge queue took out tried (noteDequeued).
	s.noteMergeQueue(r.Context(), event, &p)
	// Before the check this delivery queues, which then knows it.
	s.noteLandLabel(r.Context(), event, &p)
	if pr := p.PullRequest; pr == nil || pr.Head.Repo == nil || !fromSavedBranch(repoName(p.Repository), pr.Head.Repo.FullName, pr.Head.Ref) {
		s.queueChecks(event, p.Action, repoName(p.Repository), prNumber(p.PullRequest), p.Issue, p.CheckRun, p.CheckSuite, p.WorkflowRun, p.SHA)
		// A merged or closed pull request's check says so (check_closed.go).
		s.endCheckEvent(r.Context(), event, p.Action, repoName(p.Repository), p.PullRequest)
	}
	defaultBranch := ""
	if p.Repository != nil {
		defaultBranch = p.Repository.DefaultBranch
	}
	s.recordEventsIn(r.Context(), event, p.Action, repoName(p.Repository), defaultBranch, p.PullRequest, p.WorkflowRun, p.Review)
	if st, ok := s.Launch.Store.(FailedNamesStore); ok {
		noteFailedNames(r.Context(), st, s.Log, s.Now(), event, p.Action, repoName(p.Repository), body, p.WorkflowRun)
	}
	s.recordIssueEvents(event, repoName(p.Repository), &p)
	s.noteDecisionComment(r.Context(), event, p.Action, repoName(p.Repository), &p)
	s.noteAskedEvent(r.Context(), event, repoName(p.Repository), &p) // recovery's kept questions (recovery_asked.go)
	triaged := s.noteTriageAsked(event, repoName(p.Repository), &p)
	if p.Repository != nil {
		s.noteMainRun(r.Context(), event, p.Action, p.Repository.FullName, p.Repository.DefaultBranch, p.WorkflowRun)
		s.noteFlaky(r.Context(), event, p.Action, p.Repository.FullName, p.WorkflowRun)
		s.noteStoppedPull(r.Context(), event, p.Action, p.Repository.FullName, p.WorkflowRun)
		s.noteDeployEvent(event, p.Action, p.Repository.FullName, p.Repository.DefaultBranch, p.Ref, p.WorkflowRun)
		// A pull request's preview, for Try the app (notePreviewEvent, #1523).
		notePreviewEvent(r.Context(), s, event, p.Repository.FullName, body)
		s.noteMainCheckIn(r.Context(), event, p.Action, p.Repository.FullName, p.Repository.DefaultBranch, p.CheckRun, statusFor(event, body))
		// A fix merged, or a test's job passing on main: its flaky issue may close (#331).
		s.noteFlakyFixed(event, p.Action, p.Repository.FullName, p.Repository.DefaultBranch, body)
	}
	kick := false
	if repo := repoName(p.Repository); repo != "" && p.Repository != nil {
		// Every delivery, of any kind, says webhooks arrive: the
		// dispatcher's backstop slows down while they do (#3501).
		s.Launch.delivered(repo)
		kick = kicksDispatcher(event, p.Action, p.Ref, p.Repository.DefaultBranch) || triaged
		if kick && (s.Router == nil || !changesSnapshot(event)) {
			s.Launch.kickIfLaunchers(repo)
			kick = false // a delivery that changes the router's view kicks once its burst settles, below
		}
	}

	switch event {
	case "repository":
		if repo := repoName(p.Repository); repo != "" {
			// Visibility may have changed: read it again at the next
			// check (principlesPublic).
			s.forgetVisibility(repo)
			if slices.Contains([]string{"privatized", "deleted", "renamed", "transferred"}, p.Action) {
				livePage(s).Hide(r.Context(), repo)
			}
		}
		if p.Action == "renamed" || p.Action == "transferred" {
			if err := s.renameRepoFrom(r.Context(), arrived, p.Repository, p.Changes.oldName(p.Repository), p.Changes.oldOwnerID(), p.Action == "transferred", p.Installation != nil && p.Installation.ID > 0); err != nil {
				s.Log.Warn("webhook: a repository rename wasn't applied", "err", err)
				w.Header().Set("Retry-After", "60")
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
		// What the delivery says of its visibility is saved for what
		// pages say (#1756), under the name it has now; the checks still
		// read it again (above).
		if repo := repoName(p.Repository); validRepo(repo) && p.Action != "deleted" && p.Repository.Private != nil {
			saveVisibility(s, visibilityStore(s), repo, *p.Repository.Private, arrived)
		}
		if p.Action == "deleted" {
			// Gone from the code host: its place is free, once the code
			// host confirms it is gone.
			if repo := repoName(p.Repository); validRepo(repo) {
				if s.GitHub == nil {
					hookReply(w, "GitHub couldn't confirm this change; nothing changed.")
					return
				}
				if ok, failed := s.hookConfirmed(r.Context(), key, []repoRef{{FullName: repo}}, false); len(ok) == 0 {
					hookUnconfirmed(w, failed)
					return
				}
				if err := s.dropRepos(r.Context(), []string{repo}); err != nil {
					s.Log.Warn("webhook: couldn't free a deleted repository's place", "repo", repo, "err", err)
					w.Header().Set("Retry-After", "60")
					http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
					return
				}
				forgetSavedVisibility(r.Context(), s, []string{repo})
			}
		}
	case "organization":
		if p.Action == "renamed" {
			if err := s.renameOrg(r.Context(), arrived, &p); err != nil {
				s.Log.Warn("webhook: an organization rename wasn't applied", "err", err)
				w.Header().Set("Retry-After", "60")
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
	case "installation", "installation_repositories":
		// Each repository removed or added counts only once the code host
		// confirms it, one read each; the others change nothing. If a read
		// failed, the delivery answers 503 once those confirmed are applied,
		// so a redelivery tries the rest again.
		repos, added, removed := p.Repositories, p.RepositoriesAdded, p.RepositoriesRemoved
		if gone, back := installationChange(event, p.Action, repos, added, removed); len(gone) > 0 || len(back) > 0 {
			if s.GitHub == nil {
				hookReply(w, "GitHub couldn't confirm this change; nothing changed.")
				return
			}
			goneOK, goneFailed := s.hookConfirmed(r.Context(), key, gone, false)
			backOK, backFailed := s.hookConfirmed(r.Context(), key, back, true)
			partly = goneFailed || backFailed
			if len(goneOK) == 0 && len(backOK) == 0 {
				hookUnconfirmed(w, partly)
				return
			}
			// Added back: a removal from before, redelivered to any copy,
			// must be confirmed with GitHub again, so the database's mark
			// goes first; if it can't, nothing changes and it is retried.
			if err := s.undropRepos(r.Context(), repoNames(backOK)); err != nil {
				s.Log.Warn("webhook: couldn't note that the app was added back to repositories", "repos", len(backOK), "err", err)
				w.Header().Set("Retry-After", "60")
				http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
				return
			}
			s.noteRepoOwners(r.Context(), p, backOK)
			switch {
			case event == "installation_repositories":
				added, removed = backOK, goneOK
			case len(gone) > 0:
				repos = goneOK
			default:
				repos = backOK
			}
		}
		// The app is off there: their places are free.
		if off := s.noteInstallation(event, p.Action, repos, added, removed); len(off) > 0 {
			// Each was confirmed for this delivery: if freeing their
			// places fails, its redelivery here needn't read them again.
			s.confirmedBy(key, off)
			// Every place of the installation, paged so one statement
			// stays small.
			for page := range slices.Chunk(off, dropPage) {
				if err := s.dropRepos(r.Context(), page); err != nil {
					s.Log.Warn("webhook: couldn't free removed repositories' places", "repos", len(page), "err", err)
					w.Header().Set("Retry-After", "60")
					http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
					return
				}
				forgetSavedVisibility(r.Context(), s, page)
			}
		}
		// Uninstalled from every repository: the organization's data is
		// deleted in 30 days; installed again: kept (#1906).
		if err := s.noteOrgInstall(r.Context(), event, p, repos, added, partly); err != nil {
			s.Log.Warn("webhook: couldn't note the app's install for deleting an organization's data", "err", err)
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
	case "pull_request", "push", "workflow_run", "issues":
		if p.Repository == nil || p.Repository.FullName == "" {
			break
		}
		repo := p.Repository.FullName
		s.touch(repo)
		if event == "push" && (p.Forced || p.Deleted) {
			// A saved approval carry-over decision says what was on the
			// base branch when it was read; a rewritten (or deleted) base
			// branch may have lost it, so the next decision reads again
			// (#5101). Not forgotten: some may still say "carries", so the
			// delivery is tried again before anything else is handled.
			if branch, ok := strings.CutPrefix(p.Ref, "refs/heads/"); ok && branch != "" {
				if err := s.Approvals.ForgetCarries(r.Context(), repo, branch); err != nil {
					s.Log.Warn("webhook: couldn't forget approval carry-overs after a forced push", "repo", repo, "err", err)
					w.Header().Set("Retry-After", "60")
					http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
					return
				}
			}
		}
		if event == "push" {
			// A git reference reading this branch is read now, and its pin
			// moves on its own when the branch requires reviews (#4543).
			// Before anything else, so a delivery tried again repeats
			// little.
			if err := s.referencesAfterPush(r.Context(), &p); err != nil {
				s.Log.Warn("webhook: couldn't ask for the read of references after a push", "repo", repo, "err", err)
				w.Header().Set("Retry-After", "60")
				http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
				return
			}
			// The pickers' head comes from here, so the tree is read
			// once per head without asking for the head first.
			s.trees().Pushed(repo, p.Ref, p.Repository.DefaultBranch, p.After, pushTime(p.Repository, s.Now()))
			s.noteBranchPush(r.Context(), repo, &p)
			if p.Repository.DefaultBranch != "" && p.Ref == "refs/heads/"+p.Repository.DefaultBranch {
				// Other CI's check runs on this commit count for main
				// (noteMainCheck). A forced push takes the heads before
				// it off main: they no longer count.
				if p.Forced {
					s.mainHeads().reset(repo)
				}
				s.mainHeads().note(repo, p.After)
				s.trainCIAfterPush(r.Context(), repo, &p)
				// tasks.create_label may have just landed (first run).
				s.labelAfterPush(repo, p.Commits)
				// An "Add agents › CI" launcher may be due (cioffer.go).
				s.ciOfferAfterPush(repo, p.Commits)
				// An issue template may add an agent label now (#1753).
				s.issueTemplatesAfterPush(repo, p.Repository.DefaultBranch, p.After, p.Forced, p.Commits, pushTime(p.Repository, s.Now()))
			}
		}
		if s.Router == nil {
			break
		}
		// A task's text labelled or edited is saved before the tasks are
		// read again, so that read holds a task edited by someone without
		// write access (taskedits.go). Not saved: nothing more changes, and
		// the delivery asks to be sent again.
		if err := s.noteTaskText(r.Context(), event, repo, &p); err != nil {
			s.Log.Warn("webhook: couldn't save a task's labelled or edited text; nothing more changed", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
		// Whether an outside issue closed or got the task label is saved,
		// so its triage note leaves Needs you with no read at page load
		// (triageneeds.go). Not saved: the delivery asks to be sent again.
		if err := s.noteTriageIssue(r.Context(), event, repo, &p); err != nil {
			s.Log.Warn("webhook: couldn't save an outside issue's state for its triage note", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
		// The must-read versions a task keeps end with its work (#1364).
		// Not saved: the delivery asks to be sent again (safe to repeat).
		ender, _ := s.Launch.Store.(ReferenceUseEnder)
		if err := referenceUsesAfter(r.Context(), ender, event, repo, &p); err != nil {
			s.Log.Warn("webhook: couldn't end the must-read versions a task kept", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
		// Only what the delivery changes is read again, once per burst
		// (#3501); the dispatcher runs once that burst settles.
		if c := snapshotChange(event, &p, body); c != (route.Change{}) {
			c.Follow = kick
			if wait, follow := s.Router.Changed(repo, c); follow {
				s.kickAfter(r.Context(), repo, wait)
			}
		} else if kick {
			s.Launch.kickIfLaunchers(repo)
		}
		if event == "issues" && p.Issue != nil && p.Issue.PullRequest == nil {
			// While the settings can't be read, any label taken off counts
			// as the task label (the task is only dropped from the cached
			// lists for a couple of minutes), and no label added does: a
			// task is put back only on a label known to be the task label.
			cfg, err := s.Router.ConfigOf(repo)
			known := p.Label != nil && err == nil && strings.EqualFold(p.Label.Name, cfg.Tasks.Label)
			maybe := p.Label != nil && (err != nil || known)
			switch {
			case p.Action == "closed", p.Action == "deleted", p.Action == "transferred",
				p.Action == "unlabeled" && maybe:
				// Pulled back or gone: never hand it out from an older list.
				s.Router.DropTask(repo, p.Issue.Number)
			case p.Action == "reopened", p.Action == "labeled" && known:
				s.Router.RestoreTask(repo, p.Issue.Number)
			case err == nil && freedOnHost(&p, cfg):
				// No one has it on the git host any more (no assignee, or
				// not labelled for another agent): a check made while
				// they did may have taken it out of the lists. The change
				// itself makes the next read, which hands it out again
				// once it shows it free.
				s.Router.RestoreTask(repo, p.Issue.Number)
			}
			if err != nil || changesTasks(&p, cfg.Tasks.Label) {
				tasksAfter(r.Context(), s, repo)
			}
		}
		// Work that is finished frees its claim at once. Only a merge counts
		// for the tasks it names: a pull request closed without merging (or
		// from a fork, which anyone can open) says nothing about them. Of its body, only the
		// closing refs of tasks that exist are read, and only for a merge
		// into the default branch (endMerged). Its "#" refs aren't: anyone
		// can write "Fixes #7", even where GitHub links nothing (a code
		// block, a quote). The issues a merge really closes come as their
		// own issues closed events below; if one is missed, the claim runs
		// out at its own time.
		//
		// Each claim ended says why (#2752), so its agent stops at its next
		// renew_claim or can_merge: a merge is pr_merged, an issue closed
		// task_closed. A same-repository pull request closed without merging
		// ends no claim, but its own branch's claims (the work is that pull
		// request) are marked pr_closed, so their agents stop all the same.
		var tasks []string
		kind, reason := "done", lease.EndTaskClosed
		var merged *webhookPR // a same-repository merge: its body's tasks end after the claims below
		if pr := p.PullRequest; event == "pull_request" && p.Action == "closed" && pr != nil &&
			pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, repo) {
			switch {
			case pr.Merged:
				tasks = append(tasks, pr.Head.Ref)
				merged, reason = pr, lease.EndPRMerged
			case pr.Head.Ref != "":
				s.repoFilesClosed(r.Context(), repo, pr.Body)
				if n, err := s.Router.Leases.MarkEnded(repo, pr.Head.Ref, lease.EndPRClosed); err != nil {
					// Its agent works on, as before: nothing gets looser.
					s.Log.Warn("couldn't mark a closed pull request's claims", "repo", repo, "task", pr.Head.Ref, "err", err)
				} else if n > 0 {
					s.Log.Info("claims marked: their pull request closed", "repo", repo, "task", pr.Head.Ref)
				}
			}
		}
		// Reopened, the pull request is that work again: its branch's
		// claims marked pr_closed lose the mark, so their agents work on
		// (#3657). Only that mark: a claim on another branch, or one that
		// ended for another reason, keeps its record.
		if pr := p.PullRequest; event == "pull_request" && p.Action == "reopened" && pr != nil && pr.Head.Ref != "" &&
			pr.Head.Repo != nil && strings.EqualFold(pr.Head.Repo.FullName, repo) {
			if n, err := s.Router.Leases.DropEnded(repo, pr.Head.Ref, lease.EndPRClosed); err != nil {
				// Its agents are still told to stop: nothing gets looser.
				s.Log.Warn("couldn't unmark a reopened pull request's claims", "repo", repo, "task", pr.Head.Ref, "err", err)
			} else if n > 0 {
				s.Log.Info("claims unmarked: their pull request reopened", "repo", repo, "task", pr.Head.Ref)
			}
		}
		if event == "issues" && p.Action == "closed" && p.Issue != nil {
			tasks = append(tasks, "#"+strconv.Itoa(p.Issue.Number))
		}
		if event == "issues" && p.Issue != nil && p.Issue.StateReason == "not_planned" {
			kind = "released" // closed as not planned: the work wasn't finished
		}
		for _, t := range tasks {
			if t == "" {
				continue
			}
			if n, err := s.Router.Leases.ReleaseTaskEnded(repo, t, kind, reason); err != nil {
				s.Log.Error("releasing a claim", "repo", repo, "task", t, "err", err)
				w.Header().Set("Retry-After", "60")
				http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
				return
			} else if n > 0 {
				s.Log.Info("claim released", "repo", repo, "task", t, "event", event)
			}
		}
		// After the branch's claim, which needs only GitHub: a task source
		// that can't be read never holds that release back.
		if merged != nil && !s.endMerged(r.Context(), repo, p.Repository.DefaultBranch, merged) {
			w.Header().Set("Retry-After", "60")
			http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
			return
		}
		if merged != nil && merged.Base.Ref == p.Repository.DefaultBranch {
			for _, ref := range route.ClosingRefs(merged.Body) {
				if !strings.HasPrefix(ref, "#") { // an issue it closes comes as its own event
					tasks = append(tasks, ref)
				}
			}
		}
		s.cleanSavedBranches(repo, tasks) // once the claims ended, so nothing is saved there any more
	}
	if partly {
		// Some of it couldn't be confirmed: what was is applied, the rest
		// waits for a redelivery (the claim is given back).
		w.Header().Set("Retry-After", "60")
		http.Error(w, errHookRetry.Error(), http.StatusServiceUnavailable)
		return
	}
	handled = true
	w.WriteHeader(http.StatusNoContent)
}

// endMerged ends the tasks merged pull request pr names in its description,
// as for every host (hostevents.Ends.End). The caller has checked pr isn't
// from a fork. False: they couldn't be ended, and the delivery should come
// again.
func (s *Server) endMerged(ctx context.Context, repo, defaultBranch string, pr *webhookPR) bool {
	ends := hostevents.Ends{EndMerged: s.Router.EndMerged, Log: s.Log}
	if h, ok := s.TaskHooks.(hostevents.Fixes); ok {
		ends.Fixed = h.ErrorFixMerged
	}
	m := hostevents.Merge{DefaultBranch: defaultBranch, Base: pr.Base.Ref, Body: pr.Body, Commit: pr.MergeCommitSHA, At: s.Now()}
	if err := ends.End(ctx, repo, m); err != nil {
		s.Log.Error("ending a merged pull request's tasks", "repo", repo, "pr", pr.Number, "err", err)
		return false
	}
	return true
}

// changesSnapshot says whether a delivery of event changes the router's
// view of its repository (snapshotChange): its dispatcher kick then waits
// for the burst to settle (route.Router.Changed).
func changesSnapshot(event string) bool {
	switch event {
	case "pull_request", "push", "workflow_run", "issues":
		return true
	}
	return false
}

// snapshotChange is what a pull_request, push, workflow_run or issues
// delivery changes in the router's view of its repository, and nothing
// more (#3501):
//   - issues: the task list and that issue;
//   - pull_request: that pull request, as the payload carries it (its
//     files are read again only when its head moved); a closed one also
//     the last 24 hours' list and its open state as a prerequisite, and a
//     merged one the task list (docs and release-notes tasks follow
//     merges);
//   - workflow_run: the CI queue, and the default branch's runs when it ran
//     there (or its branch isn't known);
//   - push to the default branch (or when that isn't known): its runs and
//     the CI queue; other pushes nothing (their pull request's synchronize
//     covers them).
func snapshotChange(event string, p *webhookPayload, body []byte) route.Change {
	def := ""
	if p.Repository != nil {
		def = p.Repository.DefaultBranch
	}
	var c route.Change
	switch event {
	case "issues":
		c.Tasks = true
		if p.Issue != nil {
			c.Issue = p.Issue.Number
		}
	case "pull_request":
		if c.Pull = payloadPull(body); c.Pull == nil {
			c.Pulls = true // not readable as a pull request: list them again
		}
		if pr := p.PullRequest; pr != nil && (p.Action == "closed" || p.Action == "reopened") {
			c.Issue = pr.Number
			c.Merged = p.Action == "closed"
			c.Tasks = p.Action == "closed" && pr.Merged
		}
	case "workflow_run":
		c.Queue = true
		run := p.WorkflowRun
		c.Main = def == "" || run == nil || run.HeadBranch == "" || run.HeadBranch == def
	case "push":
		if def == "" || p.Ref == "refs/heads/"+def {
			c.Queue, c.Main = true, true
		}
	}
	return c
}

// payloadPull is the pull request a pull_request delivery carries, read as
// the git host's open list gives it (with the issues and tasks its
// description names, as github.Client.OpenPulls reads them); nil when it
// can't be read. The description is read only for those refs, never kept.
func payloadPull(body []byte) *codehost.Change {
	var v struct {
		PullRequest *struct {
			github.PullRequest
			Body string `json:"body"`
		} `json:"pull_request"`
	}
	if json.Unmarshal(body, &v) != nil || v.PullRequest == nil || v.PullRequest.Number <= 0 || v.PullRequest.State == "" {
		return nil
	}
	pr := v.PullRequest.PullRequest
	pr.Closes = github.ClosedBy(v.PullRequest.Body)
	pr.Fixes = github.FixedTasks(v.PullRequest.Body)
	pr.PartOf = github.PartOf(v.PullRequest.Body)
	pr.ClosingRefs = route.ClosingRefs(v.PullRequest.Body)
	pr.FollowUps = github.FollowUps(v.PullRequest.Body)
	change := pr.Neutral()
	return &change
}

// accessEvent drops the saved answers about access (#4009) a delivery says
// may have changed, in memory and in the database, so the next use asks
// GitHub: whether the merge rules check is required (branch protection
// and rulesets, a repository's or a whole organization's), and people's
// permissions and who can approve (collaborators, teams, organization
// members, a repository made public or private, the app installed or
// removed). Like forgetInstallation it acts on any signed delivery, even a
// repeated or too-old one: dropping an answer only makes the next use read
// it again (fail closed). The events that drop a group's answers also note
// that they arrive from that owner: once all of them have, its answers may
// be kept longer (accessEventsOn).
func (s *Server) accessEvent(ctx context.Context, event string, p *webhookPayload) {
	repo := repoName(p.Repository)
	if !validRepo(repo) {
		repo = ""
	}
	org := ""
	if p.Organization != nil && validOwner(p.Organization.Login) {
		org = p.Organization.Login
	}
	scope, owner := "", org
	switch {
	case repo != "":
		scope, owner = repo, ownerOf(repo)
	case org != "":
		scope = strings.ToLower(org) + "/"
	}
	switch event {
	case "branch_protection_rule", "branch_protection_configuration", "repository_ruleset":
		if scope == "" {
			return
		}
		s.dropAccessFacts(ctx, []string{factRequire}, scope)
		s.noteAccessEvent(ctx, event, owner)
	case "member", "membership", "team", "organization":
		if event == "team" && org != "" {
			// A team's change (its privacy, its parent, its access) can
			// reach every repository the team has, not only the one named.
			scope = strings.ToLower(org) + "/"
		}
		if scope == "" {
			return
		}
		s.dropAccessFacts(ctx, []string{factPerm, factApprovers}, scope)
		s.noteAccessEvent(ctx, event, owner)
		repoListsUnsure(s, owner)
		if p.Organization != nil {
			hostPeopleEvent(ctx, s, p.Organization.ID)
		} else {
			hostPeopleEvent(ctx, s, repoOwnerID(p.Repository))
		}
	case "repository":
		if repo != "" && (p.Action == "privatized" || p.Action == "publicized") {
			s.dropAccessFacts(ctx, []string{factPerm, factApprovers}, repo)
		}
	case "installation":
		if p.Installation != nil && p.Installation.Account != nil && validOwner(p.Installation.Account.Login) {
			s.dropAccessFacts(ctx, AccessFactKinds, strings.ToLower(p.Installation.Account.Login)+"/")
		}
	case "installation_repositories":
		for _, list := range [][]repoRef{p.RepositoriesAdded, p.RepositoriesRemoved} {
			for _, rr := range list {
				if validRepo(rr.FullName) {
					s.dropAccessFacts(ctx, AccessFactKinds, rr.FullName)
				}
			}
		}
	}
}

// rerunAllowedRepos is the repositories an installation delivery says may
// re-run failed jobs now: new permissions accepted that include Actions:
// read and write (the permission a re-run needs), for each repository the
// delivery names, or, when it names none (an install on all repositories),
// for the installation account's repositories Setup knows. Accepting any
// other permission changes nothing, so the "isn't allowed" row stays true.
func (s *Server) rerunAllowedRepos(event string, p *webhookPayload) []string {
	if event != "installation" || p.Action != "new_permissions_accepted" || p.Installation == nil || p.Installation.Permissions["actions"] != "write" {
		return nil
	}
	var repos []string
	for _, rr := range p.Repositories {
		if validRepo(rr.FullName) {
			repos = append(repos, rr.FullName)
		}
	}
	if len(p.Repositories) == 0 && p.Installation.Account != nil && validOwner(p.Installation.Account.Login) {
		if l, ok := s.Setup.(SetupListed); ok {
			repos = l.ListedUnder(p.Installation.Account.Login)
		}
	}
	return repos
}

// ownCheckEvent reads again which events the server's install receives
// (SetupOwnCheck, #4791) when the code host says its permissions changed:
// new permissions accepted, which is how an install gets a new event. A
// delivery of a merge queue's event to the install (it names one) while
// the saved answer says the install doesn't get that event reads again
// too (#4945): the delivery shows it does now, and ticking the event may
// send no new permissions. Once the read saves Yes, such deliveries read
// nothing, so it is one read per change of answer, not per delivery. Any
// other delivery reads nothing.
func (s *Server) ownCheckEvent(ctx context.Context, event string, p *webhookPayload) {
	if p.Installation == nil {
		return
	}
	own, ok := s.Setup.(SetupOwnCheck)
	if !ok {
		return
	}
	switch {
	case event == "installation" && p.Action == "new_permissions_accepted":
		own.OwnCheckChanged()
	case s.queueEvent(event) && own.OwnCheckEvent(ctx, event) == setupcheck.No:
		own.OwnCheckChanged()
	}
}

// queueEvent says whether event is the one a merge queue of the server's
// registry (Server.Queues) sends.
func (s *Server) queueEvent(event string) bool {
	if event == "" {
		return false
	}
	for _, mq := range s.queues().All() {
		if mq.Event() == event {
			return true
		}
	}
	return false
}

// validOwner says whether owner can be the owner part of a repository's
// name.
func validOwner(owner string) bool {
	return owner != "" && validRepo(owner+"/x")
}

// SetupWaker is a Setup source whose checks follow each repository's pace
// and stop after a long quiet (setupcheck.Runner.Woken).
type SetupWaker interface {
	Woken(repo string)
}

var _ SetupWaker = (*setupcheck.Runner)(nil)

// setupWakeStopped: a delivery about repo, of any kind, whose Setup checks
// stopped after a long quiet (SetupPace) starts them again (#5126), as
// opening a page of it does: the repository is noted active, which starts
// its pace again (noteRepoActive), and its Setup rows are checked once
// (Woken). It runs before the delivery notes anything else, so it sees the
// pace as the quiet left it. Only the first delivery after the quiet finds
// it stopped, so a burst wakes it once, and a delivery about a repository
// whose pace runs reads nothing.
func (s *Server) setupWakeStopped(repo string) {
	if !validRepo(repo) {
		return
	}
	w, ok := s.Setup.(SetupWaker)
	if !ok {
		return
	}
	if _, stopped := s.SetupPace(repo); !stopped {
		return
	}
	s.noteRepoActive(repo)
	w.Woken(repo)
}

// setupEvent asks for the Setup rows of the repositories an event changes
// to be checked again (not for the many events that change nothing Setup
// shows): the app's installation, a label, a ruleset or branch protection,
// the app's hook, and the first pull request and tests. A burst of them makes one check (Runner.Changed).
func (s *Server) setupEvent(event string, p *webhookPayload) {
	switch event {
	case "installation", "installation_repositories":
		if p.Action == "deleted" || p.Action == "suspend" {
			return
		}
		for _, list := range [][]repoRef{p.Repositories, p.RepositoriesAdded} {
			for _, x := range list {
				if validRepo(x.FullName) {
					s.setupChanged(x.FullName)
				}
			}
		}
	case "label", "repository_ruleset", "branch_protection_rule", "branch_protection_configuration", "meta":
		if repo := repoName(p.Repository); validRepo(repo) {
			s.setupChanged(repo)
			if event != "label" && event != "meta" {
				// Which checks the base requires may have changed: the
				// decisions and facts kept (rulesKeep) are as old.
				s.dropAnswers(repo)
			}
		}
	case "pull_request", "check_run", "workflow_run":
		// The first updates of a repository tick rows that wait for them,
		// so they don't stand until the next round (setupcheck.Ticks).
		ran := p.WorkflowRun
		if event == "check_run" {
			ran = p.CheckRun
		}
		tested := ran != nil && p.Action == "completed" && len(ran.PullRequests) > 0 && ran.Name != CheckName
		if repo := repoName(p.Repository); (event == "pull_request" || tested) && validRepo(repo) && s.Setup != nil {
			if rows, _, ok := s.Setup.Latest(repo); ok && setupcheck.Ticks(rows, tested) {
				s.setupChanged(repo)
			}
		}
	}
}

// FailedNamesStore keeps what a task's history names when tests fail
// (#26; store.DB's failed names): the failed jobs and each pull request's
// failed runs, from deliveries already received, and reads them back.
type FailedNamesStore interface {
	SaveFailedJob(ctx context.Context, repo string, j events.FailedJob, at time.Time) error
	SaveFailedRun(ctx context.Context, repo string, runID int64, attempt int, sha, name string, prs []int, at time.Time) error
	FailedRuns(ctx context.Context, repo string, pr int) ([]events.FailedRun, error)
}

// noteFailedNames saves a failed job of a completed workflow_job delivery,
// or a failed run of a completed workflow_run delivery for its pull
// requests, in st, at now. It reads nothing from the git host. The names
// are outside text: the store cuts them and they are only ever shown.
func noteFailedNames(ctx context.Context, st FailedNamesStore, log *slog.Logger, now time.Time, event, action, repo string, body []byte, run *checkEvent) {
	if action != "completed" || repo == "" {
		return
	}
	var err error
	switch event {
	case "workflow_job":
		var p struct {
			Job *struct {
				ID         int64  `json:"id"`
				RunID      int64  `json:"run_id"`
				RunAttempt int    `json:"run_attempt"`
				HeadSHA    string `json:"head_sha"`
				Name       string `json:"name"`
				Conclusion string `json:"conclusion"`
			} `json:"workflow_job"`
		}
		if json.Unmarshal(body, &p) != nil || p.Job == nil || p.Job.ID <= 0 || p.Job.RunID <= 0 || !events.FailedConclusion(p.Job.Conclusion) {
			return
		}
		err = st.SaveFailedJob(ctx, repo, events.FailedJob{ID: p.Job.ID, RunID: p.Job.RunID, Attempt: p.Job.RunAttempt, SHA: p.Job.HeadSHA, Name: p.Job.Name}, now)
	case "workflow_run":
		if run == nil || run.ID <= 0 || !events.FailedConclusion(run.Conclusion) {
			return
		}
		prs := run.prNumbers(repo)
		if len(prs) == 0 {
			return
		}
		err = st.SaveFailedRun(ctx, repo, run.ID, run.RunAttempt, run.HeadSHA, run.Name, prs, now)
	}
	if err != nil {
		log.Warn("webhook: couldn't save which CI job failed; the task's history says only that tests failed", "event", event, "repo", repo, "err", err)
	}
}

// notePreviewEvent saves what a code host's deployment status delivery
// says about a commit's preview (#1523), and wakes repo's dispatcher when it
// changed, so a Try the app run that waits for it starts on the event, not
// on a timer.
func notePreviewEvent(ctx context.Context, s *Server, event, repo string, body []byte) {
	st := previewStore(s)
	if event != "deployment_status" || repo == "" || st == nil {
		return
	}
	r, ok := github.PreviewOfStatus(body)
	if !ok {
		return
	}
	changed, err := deploy.Note(ctx, st, repo, github.PreviewSource, r, s.Now())
	if err != nil {
		s.Log.Warn("previews: couldn't save a deployment's preview", "repo", repo, "err", err)
		return
	}
	if changed {
		s.Launch.kickIfLaunchers(repo)
	}
}
