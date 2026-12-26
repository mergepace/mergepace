package route

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// Tasks already done (#64; internal/alreadydone). A builder whose task's
// Done when already holds gives the claim back with reason already_done, a
// one-line why and the proof. SaveDoneClaim saves that claim before the
// claim ends, and while it is pending (or confirmed and not ended yet):
//
//   - next_task skips the task (SkipAlreadyDone) and claim_task refuses it
//     (doneCheckClaim), for every agent;
//   - the give-back isn't counted toward "given back twice" (NoteGiveBack):
//     nothing was given up on.
//
// A reviewer Mergepace starts decides it (DecideDone). Not done: the task is
// handed out again as usual, and the answer that hands it out carries the
// reviewer's reason (AlreadyDoneRefused). Done: the caller ends the task
// through its source (EndDoneTask, or the git host for an issue).

// SkipAlreadyDone: a builder said the task is already done, and a reviewer
// checks it (or agreed and the task isn't ended yet).
const SkipAlreadyDone = "already_done"

// AlreadyDoneWaits is the Queued.WaitsFor of a task held that way.
const AlreadyDoneWaits = "a reviewer: a builder said it is already done"

// doneIO bounds one read or write of the saved claims.
const doneIO = 3 * time.Second

// ErrNoDoneClaims: this server keeps no already-done claims (no database).
var ErrNoDoneClaims = errString("Not given back: Mergepace can't keep a task as already done on this server. Give the claim back without a reason, and say in your last message what already does it. Your claim is kept.")

// DoneError is a refusal in words for the agent; the claim is kept.
type DoneError struct{ Msg string }

func (e *DoneError) Error() string { return e.Msg }

// doneClaims is repo's saved claims; ok false without a store or when they
// can't be read.
func (r *Router) doneClaims(ctx context.Context, repo string) ([]alreadydone.Claim, error) {
	if r.AlreadyDone == nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, doneIO)
	defer cancel()
	return r.AlreadyDone.DoneClaims(cctx, repo, alreadydone.MostKept)
}

// DoneClaims is repo's saved already-done claims, the newest first (none
// without a store).
func (r *Router) DoneClaims(ctx context.Context, repo string) ([]alreadydone.Claim, error) {
	return r.doneClaims(ctx, repo)
}

// SaveDoneClaim saves that l's task is already done, with why and proof
// (checked here: alreadydone.ProofProblem), as of now. It is called before
// the claim is given back, so no other agent is handed the task in between.
// A refusal (a *DoneError, or ErrNoDoneClaims) saves nothing: the caller
// keeps the claim and says so.
func (r *Router) SaveDoneClaim(ctx context.Context, l lease.Lease, why string, proof []string) error {
	if msg := alreadydone.ProofProblem(why, proof); msg != "" {
		return &DoneError{Msg: msg}
	}
	if l.Task == "" || l.Task == FixMainRef {
		return &DoneError{Msg: "Not given back: reason " + alreadydone.Reason + " is for a task; leave it out for this claim. Your claim is kept."}
	}
	if r.AlreadyDone == nil {
		return ErrNoDoneClaims
	}
	saved, err := r.doneClaims(ctx, l.Repo)
	if err != nil {
		return &DoneError{Msg: "Not given back: Mergepace couldn't read this repository's tasks already done just now. Your claim is kept: try again in a minute."}
	}
	now := r.now()
	c, ok := alreadydone.Find(saved, l.Task)
	if msg := alreadydone.AgainProblem(c, ok, now); msg != "" {
		return &DoneError{Msg: msg}
	}
	_, start, _ := launcher.StartIDFromAgent(l.Agent) // "" for a run Mergepace didn't start
	cctx, cancel := context.WithTimeout(ctx, doneIO)
	defer cancel()
	err = r.AlreadyDone.SaveDoneClaim(cctx, alreadydone.Claim{Repo: l.Repo, Task: l.Task, Agent: l.Agent, StartID: start,
		Why: strings.TrimSpace(why), Proof: alreadydone.CleanProof(proof), At: now, State: alreadydone.Pending})
	if err != nil {
		r.logger().Warn("route: couldn't save a task already done", "repo", l.Repo, "task", l.Task, "err", err)
		return &DoneError{Msg: "Not given back: Mergepace couldn't save that the task is already done just now. Your claim is kept: try again in a minute."}
	}
	return nil
}

// DecideDone saves v's verdict on repo's pending claim on task (Judge
// refuses the claim's own agent). Not done: the task is handed out again
// at once (the cached view is dropped). The answer is the claim as
// decided.
func (r *Router) DecideDone(ctx context.Context, repo, task string, v alreadydone.Verdict) (alreadydone.Claim, error) {
	if r.AlreadyDone == nil {
		return alreadydone.Claim{}, alreadydone.ErrNotPending
	}
	saved, err := r.doneClaims(ctx, repo)
	if err != nil {
		return alreadydone.Claim{}, err
	}
	c, ok := alreadydone.Find(saved, task)
	if !ok {
		return alreadydone.Claim{}, alreadydone.ErrNotPending
	}
	d, err := alreadydone.Judge(c, v, r.now())
	if err != nil {
		return c, err
	}
	cctx, cancel := context.WithTimeout(ctx, doneIO)
	defer cancel()
	taken, err := r.AlreadyDone.DecideDoneClaim(cctx, d)
	if err != nil {
		return c, err
	}
	if !taken {
		return c, alreadydone.ErrNotPending
	}
	r.Invalidate(repo)
	return d, nil
}

// EndDone forgets repo's claim c once its task is ended.
func (r *Router) EndDone(ctx context.Context, c alreadydone.Claim) error {
	if r.AlreadyDone == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, doneIO)
	defer cancel()
	err := r.AlreadyDone.EndDoneClaim(cctx, c.Repo, c.Task, c.At)
	r.Invalidate(c.Repo)
	return err
}

// ErrIssueTask: the task is a git host issue, which the caller closes (with
// the opt-in its writes need).
var ErrIssueTask = errors.New("route: the task is an issue; the git host closes it")

// EndDoneTask ends task, done, through the source that owns it (its Done,
// as after a merge). An issue ("#N") answers ErrIssueTask: the caller
// closes it on the git host, where the repository allows that write. A task
// no source holds any more is left alone.
func (r *Router) EndDoneTask(ctx context.Context, repo, task string) error {
	if issueNumber(task) > 0 {
		return ErrIssueTask
	}
	known, err := r.KnownRefs(ctx, repo, []string{task})
	if err != nil {
		return err
	}
	defer r.Invalidate(repo)
	for _, k := range known {
		if k.Owner == nil {
			continue
		}
		for _, src := range append([]TaskSource{k.Owner}, k.also...) {
			if err := src.Done(ctx, repo, k.Ref); err != nil {
				return err
			}
		}
	}
	return nil
}

// markDoneChecks returns tasks with those an already-done claim holds
// marked (a copy when any is). An error when the claims can't be read: the
// caller hands nothing out (fail closed).
func (r *Router) markDoneChecks(ctx context.Context, repo string, tasks []Task) ([]Task, error) {
	if r.AlreadyDone == nil || len(tasks) == 0 {
		return tasks, nil
	}
	saved, err := r.doneClaims(ctx, repo)
	if err != nil || len(saved) == 0 {
		return tasks, err
	}
	now := r.now()
	var out []Task
	for i, t := range tasks {
		c, ok := alreadydone.Find(saved, t.Ref)
		if !ok || !c.Holds(now) {
			continue
		}
		if out == nil {
			out = make([]Task, len(tasks))
			copy(out, tasks)
		}
		out[i].doneCheck = c.State
	}
	if out == nil {
		return tasks, nil
	}
	return out, nil
}

// doneCheckSkip is the Skip of a task an already-done claim holds.
func doneCheckSkip(t Task) Skip {
	with := "a builder said it is already done: a reviewer checks it"
	if t.doneCheck == alreadydone.Done {
		with = "a reviewer agreed it is already done: it is closed, or a person closes it on Today"
	}
	return Skip{Task: t.Ref, Kind: SkipAlreadyDone, With: with}
}

// doneCheckClaim answers claim_task for task when an already-done claim
// holds it (ok true): nothing is granted. When the claims can't be read,
// nothing is granted either (fail closed).
func (r *Router) doneCheckClaim(ctx context.Context, repo, task string, paths []string) (Result, bool) {
	if r.AlreadyDone == nil || task == FixMainRef {
		return Result{}, false
	}
	marked, err := r.markDoneChecks(ctx, repo, []Task{{Ref: task, Paths: paths}})
	if err != nil {
		r.logger().Warn("route: couldn't read the tasks already done; nothing is granted", "repo", repo, "task", task, "err", err)
		return holdsUnread(), true
	}
	if marked[0].doneCheck == "" {
		return Result{}, false
	}
	held := Task{Ref: task, Paths: paths}
	return Result{Status: Wait, Why: NoFreeTask, Task: &held, Skipped: []Skip{doneCheckSkip(marked[0])},
		Reason: "Task " + task + " is held: a builder said it is already done, and a reviewer checks it. Take another task with next_task, or stop here."}, true
}

// savedDoneClaim says whether a claim that holds task is saved in repo
// (NoteGiveBack: such a give-back isn't counted). Unread counts as none.
func (r *Router) savedDoneClaim(repo, task string) bool {
	if r.AlreadyDone == nil {
		return false
	}
	saved, err := r.doneClaims(context.Background(), repo)
	if err != nil {
		return false
	}
	c, ok := alreadydone.Find(saved, task)
	return ok && c.Holds(r.now())
}

// doneRefusedFor sets res.AlreadyDoneRefused when res hands out a task a
// reviewer said isn't done yet. A read that fails leaves res as it is.
func (r *Router) doneRefusedFor(ctx context.Context, repo string, res Result) Result {
	if r.AlreadyDone == nil || res.Status != Assigned || res.Task == nil {
		return res
	}
	saved, err := r.doneClaims(ctx, repo)
	if err != nil {
		return res
	}
	if c, ok := alreadydone.Find(saved, res.Task.Ref); ok {
		if _, refused := c.Refused(r.now()); refused {
			res.AlreadyDoneRefused = alreadydone.RefusedLine(c)
		}
	}
	return res
}

// PendingDoneChecks is repo's claims that wait for a reviewer's verdict and
// whose task is still in the cached ready list (a task closed meanwhile
// needs no reviewer), oldest first: the dispatcher's DoneChecks. Saved rows
// and the cached list only, no call to the git host.
func (r *Router) PendingDoneChecks(ctx context.Context, repo string) ([]alreadydone.Claim, error) {
	saved, err := r.doneClaims(ctx, repo)
	if err != nil {
		return nil, err
	}
	now := r.now()
	var out []alreadydone.Claim
	for i := len(saved) - 1; i >= 0; i-- {
		c := saved[i]
		if c.State != alreadydone.Pending || !c.Holds(now) {
			continue
		}
		if _, ok := r.cachedFull(repo, c.Task); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// DoneToClose is repo's claims a reviewer confirmed whose task isn't ended
// yet, the newest first, at most most: what a person closes on Today.
func (r *Router) DoneToClose(ctx context.Context, repo string, most int) ([]alreadydone.Claim, error) {
	saved, err := r.doneClaims(ctx, repo)
	if err != nil {
		return nil, err
	}
	now := r.now()
	var out []alreadydone.Claim
	for _, c := range saved {
		if c.State == alreadydone.Done && c.Holds(now) && len(out) < most {
			out = append(out, c)
		}
	}
	return out, nil
}

// IssueCloser writes comment on issue n of owner/name and closes it.
type IssueCloser func(ctx context.Context, owner, name string, n int, comment string) error

// ErrDoneNeedsPerson: the confirmed task is an issue and Mergepace may not
// close it here; a person does.
var ErrDoneNeedsPerson = errors.New("route: a person closes this issue")

// EndConfirmed ends c's task, confirmed done, through its own source: an
// issue with closeIssue and alreadydone.CloseComment (nil: Mergepace may
// not write there, ErrDoneNeedsPerson), any other task with its source's
// Done. Then c is forgotten. An error leaves c saved and its task held.
func (r *Router) EndConfirmed(ctx context.Context, c alreadydone.Claim, closeIssue IssueCloser) error {
	err := r.EndDoneTask(ctx, c.Repo, c.Task)
	if errors.Is(err, ErrIssueTask) {
		owner, name, ok := strings.Cut(c.Repo, "/")
		switch {
		case closeIssue == nil:
			return ErrDoneNeedsPerson
		case !ok:
			return errors.New("route: not a repository: " + c.Repo)
		}
		err = closeIssue(ctx, owner, name, issueNumber(c.Task), alreadydone.CloseComment(c))
	}
	if err != nil {
		return err
	}
	if err := r.EndDone(ctx, c); err != nil {
		r.logger().Warn("route: couldn't forget an ended task's already-done claim; it ends by itself", "repo", c.Repo, "task", c.Task, "err", err)
	}
	return nil
}
