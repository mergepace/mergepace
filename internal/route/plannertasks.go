package route

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// Tasks Mergepace writes for a planner run (tasks design, "One task
// format", "Mergepace writes the planner's tasks"; #625). A task opened by
// Mergepace's own account is otherwise never handed out unless a person
// with write access approved its text (appApproved). The one exception:
// Mergepace saves the start, the ref and a hash of the text before it
// writes, and the task counts while all three hold: the start was a
// planner's, Mergepace wrote the task for it (its own account opened it and
// added the task label), and the text is still the same. Any edit by
// someone else changes the hash, so the task falls back under the rule for
// edited tasks (a writer's edit approves the new text, anyone else's holds
// it). Another app's issue and an issue that only looks like one count for
// nothing. One Mergepace's own account opened and labelled whose row can't
// be read is held for a person whatever its Paths line says, at hand-out
// and at merge (plannerUnreadRow), until the row reads again or a person
// allows it.
//
// A planner reads outside text, so a task that counts only this way waits
// for a person when its Paths line is missing, can't be read, or could
// reach the agent rules, .mergepace.yml or CI, whatever the ideas setting
// says (markNeedsPerson).

// PlannerTask is what is saved about one task Mergepace writes for a
// planner start (PlannerTaskStore).
type PlannerTask struct {
	// Start is the start the task was written for; Role is that start's
	// role when the row was saved.
	Start string
	Role  string
	Title string
	// Key is the TextKey of the text Mergepace wrote, or of its own last
	// edit.
	Key string
	// Ref is the task's ref once it is written, "" until then.
	Ref string
}

// plannerRole is the role whose starts may have tasks written
// (launcher.RolePlanner).
const plannerRole = "planner"

// PlannerTaskStore keeps the tasks Mergepace writes for planner starts
// (*store.DB through the server's adapter): saved per repository, so every
// server copy and a restart count the same tasks.
type PlannerTaskStore interface {
	// PlannerTasks reads the rows of those of refs that were written.
	// A ref missing from the answer has no row.
	PlannerTasks(ctx context.Context, repo string, refs []string) (map[string]PlannerTask, error)
	// SavePlannerTask saves, before the task is written, that start (a
	// planner start of repo) asks for a task titled title with text key.
	// A retry of the same title and key returns the row saved first.
	// Refused with ErrNotPlannerStart, ErrPlannerTaskLimit or
	// ErrPlannerTitleTaken (with the row that exists).
	SavePlannerTask(ctx context.Context, repo, start, title, key string, at time.Time) (PlannerTask, error)
	// SetPlannerTaskRef saves that the task was written as ref.
	SetPlannerTaskRef(ctx context.Context, repo, start, title, ref string, at time.Time) error
	// EditPlannerTaskText saves newKey in place of oldKey for ref, only
	// while the row holds oldKey (ok false otherwise).
	EditPlannerTaskText(ctx context.Context, repo, ref, oldKey, newKey string, at time.Time) (ok bool, err error)
}

// The refusals of SavePlannerTask.
var (
	ErrNotPlannerStart   = errors.New("only a planner run's own start can have tasks written for it")
	ErrPlannerTaskLimit  = errors.New("this planner run already has the most tasks Mergepace writes for one run (5)")
	ErrPlannerTitleTaken = errors.New("this planner run already has a task with that title and other text")
)

// PlannerTaskPlace is where Mergepace writes a planner's task: one
// platform's adapter.
type PlannerTaskPlace interface {
	// Find looks for the task titled title that Mergepace wrote in repo
	// and returns its ref, "" when there is none.
	Find(ctx context.Context, repo, title string) (ref string, err error)
	// Write writes the task and returns its ref.
	Write(ctx context.Context, repo, title, body string) (ref string, err error)
}

// WritePlannerTask writes the task titled title with text body for the
// planner start start, in place: the row is saved first, then the task is
// written, then its ref is saved. A retry finds the row: when it has a ref
// that is the task; otherwise Mergepace looks on the platform for the task
// (a write whose ref wasn't saved), and only then writes. When the title is
// taken with other text, the error names the task that exists. A ref that
// can't be saved leaves the task counting for nothing (fail closed): the
// error says so and the retry saves it.
func WritePlannerTask(ctx context.Context, st PlannerTaskStore, place PlannerTaskPlace, repo, start, title, body string, at time.Time) (string, error) {
	if st == nil || place == nil {
		return "", errors.New("Mergepace can't write tasks here: no place to write them is set up")
	}
	title = strings.TrimSpace(title)
	row, err := st.SavePlannerTask(ctx, repo, start, title, TextKey(body), at)
	if errors.Is(err, ErrPlannerTitleTaken) {
		if row.Ref != "" {
			return "", errors.New(ErrPlannerTitleTaken.Error() + ": " + row.Ref + ". Change that task, or give this one another title.")
		}
		return "", errors.New(ErrPlannerTitleTaken.Error() + ", still being written. Give this one another title.")
	}
	if err != nil {
		return "", err
	}
	if row.Ref != "" {
		return row.Ref, nil
	}
	ref, err := place.Find(ctx, repo, title)
	if err != nil {
		return "", err
	}
	if ref == "" {
		if ref, err = place.Write(ctx, repo, title, body); err != nil {
			return "", err
		}
	}
	if err := st.SetPlannerTaskRef(ctx, repo, start, title, ref, at); err != nil {
		return ref, errors.New("wrote " + ref + ", but couldn't save that Mergepace wrote it, so it isn't handed out yet; try again to save it")
	}
	return ref, nil
}

// EditPlannerTask changes the text of the task ref Mergepace wrote from
// oldBody to newBody with edit. While the task still counts (its saved
// hash is oldBody's), the new hash is saved first, so the edit keeps it
// counting; a task that no longer counts is edited all the same and still
// counts for nothing. When the hash can't be saved, nothing is edited.
func EditPlannerTask(ctx context.Context, st PlannerTaskStore, repo, ref, oldBody, newBody string, at time.Time, edit func(context.Context) error) error {
	if st != nil {
		if _, err := st.EditPlannerTaskText(ctx, repo, ref, TextKey(oldBody), TextKey(newBody), at); err != nil {
			return err
		}
	}
	return edit(ctx)
}

// plannerCounts says whether issue is a task Mergepace wrote for a planner
// start and still counts that way: row (found) is its saved row, self is
// Mergepace's own account ("…[bot]"), labellers added the task label.
// Every part must hold: the row is a planner start's, for this ref, with
// the issue's text as it is now; Mergepace's own account opened it and
// added the task label. Anything else counts for nothing: no row, a row
// that doesn't match, an issue another app opened, or one a person opened
// with the same text.
func plannerCounts(row PlannerTask, found bool, is github.Issue, self string, labellers []string) bool {
	self = strings.TrimSpace(self)
	if !found || self == "" || !isAppLogin(self) {
		return false
	}
	if row.Role != plannerRole || strings.TrimSpace(row.Start) == "" || row.Key == "" {
		return false
	}
	if row.Ref == "" || row.Ref != "#"+strconv.Itoa(is.Number) || row.Key != TextKey(is.Body) {
		return false
	}
	return ownIssue(is, self, labellers)
}

// ownIssue says whether Mergepace's own account self (an app's, "…[bot]")
// opened issue and is one of labellers, who added its task label.
func ownIssue(is github.Issue, self string, labellers []string) bool {
	self = strings.TrimSpace(self)
	if self == "" || !isAppLogin(self) || !strings.EqualFold(strings.TrimSpace(is.User.Login), self) {
		return false
	}
	for _, l := range labellers {
		if strings.EqualFold(strings.TrimSpace(l), self) {
			return true
		}
	}
	return false
}

// plannerHow is how an issue counts as a task Mergepace wrote for a
// planner start (plannerApproved).
type plannerHow uint8

const (
	// plannerNone: not that way.
	plannerNone plannerHow = iota
	// plannerWritten: its saved row says so (plannerCounts).
	plannerWritten
	// plannerUnreadRow: Mergepace's own account opened it and added its
	// task label, but its row can't be read, so whether it still counts
	// can't be told: it is listed held for a person (Task.plannerUnread),
	// so its pull request is held at merge too rather than read as no
	// task at all (fail closed).
	plannerUnreadRow
)

// plannerApproved is the trust check's answer for an issue whose task
// label no writer added and no person approved: plannerWritten when it is
// a task Mergepace wrote for a planner start (plannerCounts). When the
// store can't be read, an issue Mergepace's own account opened and
// labelled is plannerUnreadRow (held for a person); any other counts for
// nothing.
func (c *trustCheck) plannerApproved(ctx context.Context, is github.Issue, labellers []string) plannerHow {
	if c.planner == nil || c.self == nil || !slices.ContainsFunc(labellers, isAppLogin) {
		return plannerNone
	}
	self := c.selfLogin(ctx)
	if self == "" {
		return plannerNone
	}
	ref := "#" + strconv.Itoa(is.Number)
	rows, err := c.planner.PlannerTasks(ctx, c.repo, []string{ref})
	if err != nil {
		if ownIssue(is, self, labellers) {
			return plannerUnreadRow
		}
		return plannerNone
	}
	row, ok := rows[ref]
	if plannerCounts(row, ok, is, self, labellers) {
		return plannerWritten
	}
	return plannerNone
}

// selfLogin is Mergepace's own account on the host, asked once per read.
func (c *trustCheck) selfLogin(ctx context.Context) string {
	if !c.selfRead {
		c.selfRead = true
		c.selfName = strings.TrimSpace(c.self(ctx))
	}
	return c.selfName
}
