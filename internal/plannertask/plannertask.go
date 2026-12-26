// Package plannertask writes a planner run's tasks for it (docs/design/
// tasks/README.md, "One task format", "Mergepace writes the planner's
// tasks"; #627). The planner sends a task's fields with add_task and its
// start ID; Mergepace writes the text in the one task format
// (internal/taskform), saves the start, the title and the text's hash
// before it writes (route.WritePlannerTask), and opens the task in the one
// place an admin picked, with the task label and the size label.
//
// It knows no platform: a place is a Host, its adapter's own calls. The
// caller checks that the start is that run's own (its start key, or the
// account that took it) and that an admin picked a place; this package
// checks the task and writes it.
package plannertask

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/route"
)

// Host is one platform's own calls for writing a planner's tasks. repo is
// owner/name; a ref is the platform's own ("#12").
type Host interface {
	// FindTask finds the task Mergepace's own account wrote in repo with
	// exactly title and body: "" when there is none.
	FindTask(ctx context.Context, repo, title, body string) (ref string, err error)
	// OpenTask opens the task with labels and returns its ref.
	OpenTask(ctx context.Context, repo, title, body string, labels []string) (ref string, err error)
	// HasTask says whether ref names a task of repo. mine is false for a
	// ref of another platform's form, which costs no read.
	HasTask(ctx context.Context, repo, ref string) (has, mine bool, err error)
}

// Labels are a repository's labels a planner's task gets: Task on every
// one, Strong or Light for its size.
type Labels struct{ Task, Strong, Light string }

// The sizes a planner may give a task; "" is TierStandard.
const (
	TierLight    = route.TierLight
	TierStandard = route.TierStandard
	TierStrong   = route.TierStrong
)

// Writer writes planner tasks in one place for one server.
type Writer struct {
	Store route.PlannerTaskStore
	Host  Host
	// Place is the place's name as people read it, as its adapter gives it.
	Place  string
	Labels Labels
	// Known keeps, of refs the Host doesn't own, the ones a task source
	// has (route.Router.KnownRefs). Nil knows none of them.
	Known func(ctx context.Context, repo string, refs []string) ([]string, error)
	Now   func() time.Time
}

// The kinds of Refusal.
const (
	// CodeInvalid: the task's fields; fix them and send it again.
	CodeInvalid = "invalid"
	// CodeLimit: the run has the most tasks Mergepace writes for one.
	CodeLimit = "limit"
	// CodeTaken: the run has a task with that title and other text.
	CodeTaken = "taken"
	// CodeNotPlanner: the start isn't a planner run of the repository.
	CodeNotPlanner = "not_planner"
	// CodeCantWrite: the place refused, or a part of it is missing (the
	// label, the permission); nothing goes to another place.
	CodeCantWrite = "cant_write"
	// CodeUnavailable: a read or write failed; trying again is safe.
	CodeUnavailable = "unavailable"
)

// Refusal is why nothing (or not all) was written, in plain words for the
// planner: what happened and what to do next.
type Refusal struct {
	Code string
	Msg  string
	// Ref is the task when it was written but isn't counted yet.
	Ref string
}

func (r *Refusal) Error() string { return r.Msg }

// Write writes the task f for the planner start start of repo, and returns
// its ref. Nothing is written when the fields are wrong (every problem is
// listed, each with its fix), an After ref names no task, or a label is
// missing. A retry with the same title and text writes nothing twice: it
// answers the task written first. Every refusal is a *Refusal.
func (w Writer) Write(ctx context.Context, repo, start string, f Fields) (string, error) {
	t, body, problems := f.Form()
	if len(problems) > 0 {
		return "", &Refusal{Code: CodeInvalid, Msg: "Nothing was written. Fix this and send the task again:\n- " + strings.Join(problems, "\n- ")}
	}
	labels, err := w.labels(f.Tier)
	if err != nil {
		return "", err
	}
	if w.Host == nil || w.Store == nil {
		return "", &Refusal{Code: CodeCantWrite, Msg: "Mergepace can't write tasks on this server just now, so nothing was written. Don't open the task another way: say so where you were asked to plan."}
	}
	if err := w.checkAfter(ctx, repo, t.After); err != nil {
		return "", err
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	pl := place{h: w.Host, labels: labels, body: body}
	ref, err := route.WritePlannerTask(ctx, w.Store, pl, repo, start, t.Title, body, now())
	if err != nil {
		return "", w.refusal(repo, ref, err)
	}
	return ref, nil
}

// labels are the labels of a task of size tier: the task label, then the
// size label (none for standard). A label the repository doesn't set is
// refused: nothing is written without it.
func (w Writer) labels(tier string) ([]string, error) {
	task := strings.TrimSpace(w.Labels.Task)
	if task == "" {
		return nil, &Refusal{Code: CodeCantWrite, Msg: "Nothing was written: this repository has no task label set, so builders would never get the task. An admin sets it on Work, under Where tasks come from; until then, don't open the task another way."}
	}
	var size, name string
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "", TierStandard:
		return []string{task}, nil
	case TierStrong:
		size, name = w.Labels.Strong, "strong"
	case TierLight:
		size, name = w.Labels.Light, "light"
	default:
		return nil, &Refusal{Code: CodeInvalid, Msg: fmt.Sprintf("Nothing was written: tier is %q. Send light, standard or strong, or leave it out for standard.", plainOr(tier))}
	}
	if size = strings.TrimSpace(size); size == "" {
		return nil, &Refusal{Code: CodeCantWrite, Msg: "Nothing was written: this repository has no " + name + " label set. Leave tier out, or an admin sets the label on Work, under Where tasks come from."}
	}
	return []string{task, size}, nil
}

// checkAfter refuses an After ref that names no task Mergepace can find:
// the Host's own refs are asked one by one, the others of the task
// sources together.
func (w Writer) checkAfter(ctx context.Context, repo string, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	var others, unknown []string
	for _, ref := range refs {
		has, mine, err := w.Host.HasTask(ctx, repo, ref)
		if err != nil {
			return &Refusal{Code: CodeUnavailable, Msg: "Mergepace couldn't check the task " + ref + " in After just now, so nothing was written. Send the task again in a minute."}
		}
		switch {
		case !mine:
			others = append(others, ref)
		case !has:
			unknown = append(unknown, ref)
		}
	}
	if len(others) > 0 {
		var known []string
		if w.Known != nil {
			var err error
			if known, err = w.Known(ctx, repo, others); err != nil {
				return &Refusal{Code: CodeUnavailable, Msg: "Mergepace couldn't check the tasks in After just now, so nothing was written. Send the task again in a minute."}
			}
		}
		for _, ref := range others {
			if !containsFold(known, ref) {
				unknown = append(unknown, ref)
			}
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	return &Refusal{Code: CodeInvalid, Msg: "Nothing was written: After names " + strings.Join(unknown, ", ") +
		", and Mergepace can't find a task with that ref in " + repo + ". Use the ref of a task that exists, as its tracker shows it (like #12), or leave it out."}
}

// refusal is err of route.WritePlannerTask in the planner's words.
func (w Writer) refusal(repo, ref string, err error) error {
	where := w.Place
	if where == "" {
		where = "the place an admin picked"
	}
	var dropped interface{ DroppedLabel() string }
	switch {
	case errors.Is(err, route.ErrNotPlannerStart):
		return &Refusal{Code: CodeNotPlanner, Msg: "Nothing was written: Mergepace writes tasks only for a planner run it started in " + repo + ", while the run is open. Send your own start ID."}
	case errors.Is(err, route.ErrPlannerTaskLimit):
		return &Refusal{Code: CodeLimit, Msg: "Nothing was written: " + sentence(route.ErrPlannerTaskLimit.Error()) + ". Stop here; the next run writes the rest."}
	// route.WritePlannerTask says the title is taken in its own words,
	// naming the task that exists; they start with the error's.
	case strings.HasPrefix(err.Error(), route.ErrPlannerTitleTaken.Error()):
		return &Refusal{Code: CodeTaken, Msg: "Nothing was written: " + sentence(err.Error())}
	case errors.As(err, &dropped):
		return &Refusal{Code: CodeCantWrite, Msg: "Mergepace opened the task without the label \"" + dropped.DroppedLabel() + "\", so builders don't get it yet. Don't send it again: someone with write access adds the label, or gives Mergepace's app permission to label issues."}
	case errors.Is(route.WriteRefusal(err), route.ErrIssuesOff):
		return &Refusal{Code: CodeCantWrite, Msg: "Nothing was written: " + where + " is turned off in " + repo + ". An admin turns it on, or picks The planner under Agents › Planner. Don't open the task another way."}
	case errors.Is(route.WriteRefusal(err), route.ErrNotAllowed):
		return &Refusal{Code: CodeCantWrite, Msg: "Nothing was written: Mergepace isn't allowed to open tasks in " + where + " of " + repo + ". An admin gives Mergepace's app permission to write issues. Don't open the task another way."}
	case ref != "":
		return &Refusal{Code: CodeUnavailable, Ref: ref, Msg: "Mergepace opened " + ref + " but couldn't save that it wrote it, so builders don't get it yet. Send the same task again in a minute: nothing is opened twice."}
	}
	return &Refusal{Code: CodeUnavailable, Msg: "Mergepace couldn't write the task just now. Send the same task again in a minute: nothing is opened twice."}
}

// place is a Host as route.WritePlannerTask writes through it: Find takes
// only a task with this text, Write opens it with these labels.
type place struct {
	h      Host
	labels []string
	body   string
}

func (p place) Find(ctx context.Context, repo, title string) (string, error) {
	return p.h.FindTask(ctx, repo, title, p.body)
}

func (p place) Write(ctx context.Context, repo, title, body string) (string, error) {
	return p.h.OpenTask(ctx, repo, title, body, p.labels)
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

// sentence is s with a capital first letter.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
