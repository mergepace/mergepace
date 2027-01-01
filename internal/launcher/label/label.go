// Package label is the issue label launcher kind: Mergepace starts an agent
// that the code host starts by itself when an issue gets a label. When a
// task is free, Mergepace picks it as it would for a connected agent, claims
// it under the agent's name and adds the label to the task's issue.
// Mergepace keeps no agent secret and needs no address: the launcher's URL
// field holds the label.
//
// The code host and the task queue sit behind Host, so this package names
// no vendor: each adapter implements it (cmd/mergepace builds the one for
// its code host from the router and the host client).
//
// The label counts as taken while the launcher exists (the repository's
// agents.labels, plus these: route.Router.LauncherLabels), so no one else is
// handed an issue that carries it. A builder only: an agent started by a
// label takes no reviews.
package label

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Name is the kind's name on a launcher.
const Name = launcher.KindIssueLabel

// Docs is the kind's docs page.
const Docs = "docs/launchers/issue-label.md"

// closed are the labels of agents that no longer exist, with what to say
// about a connection that names one: nothing starts on the label any more.
var closed = map[string]string{
	"jules": "Jules closed on December 31, 2026, so nothing starts on its label any more. Remove this connection, and add Google Antigravity or another agent.",
}

// Closed is why nothing starts on label any more, and what to do; "" for a
// label an agent may start on. An issue that carries a closed label isn't
// taken by anyone.
func Closed(label string) string { return closed[AgentName(label)] }

// NoLabelAccess is why a launcher is broken when the code host refuses to
// add the label.
const NoLabelAccess = "Mergepace can't manage labels here yet: turn on Issues: write (Setup, Optional)."

// ErrNoAccess is what Host.AddLabel returns when the code host refuses the
// write for lack of permission (403 or 404).
var ErrNoAccess = errors.New("the code host refused to add the label")

// Assigned is the task Host.Assign picked and claimed.
type Assigned struct {
	// Ref is the task's reference, e.g. "#42".
	Ref string
	// Issue is the number of the issue to label.
	Issue int
	// LeaseID is the claim's ID, for Release.
	LeaseID string
}

// Host is the repository's task queue and code host, as the kind needs
// them.
type Host interface {
	// Assign picks the task next_task would hand out to agent in repo and
	// claims it for agent. ok is false, with no error, when there is no
	// free task to hand out.
	Assign(ctx context.Context, repo, agent string) (a Assigned, ok bool, err error)
	// Release gives back the claim a failed Assign left (its LeaseID).
	Release(leaseID string)
	// AddLabel adds label to issue number of repo. A refusal for lack of
	// permission is ErrNoAccess (errors.Is).
	AddLabel(ctx context.Context, repo string, issue int, label string) error
}

// AccessChecker is a Host that can tell, before a launcher is added,
// whether Mergepace may add labels to repo's issues.
type AccessChecker interface {
	// CanLabel reports whether Mergepace may add labels on repo. An error
	// means it can't be told now.
	CanLabel(ctx context.Context, repo string) (bool, error)
}

// CantTellAccess is why a launcher can't be added while CanLabel can't be
// read.
const CantTellAccess = "Mergepace can't read right now whether it may add labels here. Try again in a minute."

// NoHost is why the kind can't be used on a server that didn't give it a
// Host.
const NoHost = "This server isn't connected to a host that can add labels, so label connections can't be used. Pick another kind of connection."

// Kind starts agents by labelling a free task. Without Host it starts
// nothing (fail closed).
type Kind struct {
	Host Host
}

var (
	_ launcher.Kind      = (*Kind)(nil)
	_ launcher.LabelKind = (*Kind)(nil)
)

// Name returns "issue_label".
func (k *Kind) Name() string { return Name }

// Spec describes the kind on the integrations base: one option, the label,
// and no secret.
func (k *Kind) Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Start by a label", Area: integration.AreaLauncher, Docs: Docs,
		Options: []integration.Option{{
			Key: "label", Label: "Label", Kind: integration.OptionText,
			Help:     "The label that starts the agent, e.g. my-agent. Mergepace adds it to a free task.",
			Validate: k.CheckLabel,
		}},
	}
}

// PastedSecret is false: the person pastes nothing, and Mergepace keeps
// no secret for this kind.
func (k *Kind) PastedSecret() bool { return false }

// HourlyLimit is 0: starts are bounded by the free tasks and the
// dispatcher's own cap.
func (k *Kind) HourlyLimit() int { return 0 }

// CheckLabel checks the label a launcher names.
func (k *Kind) CheckLabel(label string) error {
	if !launcher.ValidLabel(label) {
		return fmt.Errorf("give the label that starts the agent, e.g. my-agent: 1 to %d characters, no commas.", launcher.MaxLabel)
	}
	return nil
}

// CheckURL checks the launcher's label (kept in its URL field).
func (k *Kind) CheckURL(label string) error { return k.CheckLabel(label) }

// CheckAdd says whether a launcher naming label can be added for repo now:
// the kind has a Host, an agent may still start on the label (Closed), and a
// Host that can tell (AccessChecker) says Mergepace may add labels there. Its
// error says what to do; a Host that can't tell lets it be added, and the
// first start then says so (NoLabelAccess). Nothing is written.
func (k *Kind) CheckAdd(ctx context.Context, repo, label string) error {
	if k.Host == nil {
		return errors.New(NoHost)
	}
	if why := Closed(label); why != "" {
		return errors.New(why)
	}
	ac, ok := k.Host.(AccessChecker)
	if !ok {
		return nil
	}
	can, err := ac.CanLabel(ctx, repo)
	switch {
	case err != nil:
		return errors.New(CantTellAccess)
	case !can:
		return errors.New(NoLabelAccess + " Then add " + label + " again.")
	}
	return nil
}

// AgentName is the name the agent holds its claim under: the label, so the
// board shows that name working a task.
func AgentName(label string) string { return strings.ToLower(strings.TrimSpace(label)) }

// Start picks a free task, claims it for the agent and adds the label to
// its issue. secret is unused. With no free task nothing is labelled and
// the start fails with a plain reason (and no claim is left). A refused
// write marks the launcher broken (Outcome.Broken).
func (k *Kind) Start(ctx context.Context, l launcher.Launcher, _ string, req launcher.Request) (launcher.Outcome, error) {
	fail := func(detail string) (launcher.Outcome, error) {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: detail}, errors.New(detail)
	}
	switch {
	case k.Host == nil:
		return fail(NoHost)
	case req.Role != launcher.RoleBuilder:
		return fail("A label connection starts builders only: an agent started by a label takes tasks, never reviews.")
	case !strings.EqualFold(req.Repo, l.Repo):
		return fail("Something broke in Mergepace: the start is for another repository than its connection. Nothing was started.")
	case k.CheckLabel(l.URL) != nil:
		return fail("The connection's label can't be used: " + k.CheckLabel(l.URL).Error())
	}
	if why := Closed(l.URL); why != "" {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: why, Broken: why}, errors.New(why)
	}
	agent := AgentName(l.URL)
	a, ok, err := k.Host.Assign(ctx, l.Repo, agent)
	if err != nil {
		// The task queue's answer stays out: it is outside text.
		return fail("Couldn't pick a task to label. Mergepace tries again on the next start.")
	}
	if !ok {
		return fail("There is no free task to start " + l.URL + " on, so no label was added.")
	}
	if err := k.Host.AddLabel(ctx, l.Repo, a.Issue, l.URL); err != nil {
		if !errors.Is(err, ErrNoAccess) && ctx.Err() != nil {
			// No answer in time: the label may have been added, so the claim
			// stays and the agent may have started.
			return launcher.Outcome{Result: launcher.ResultPending, Detail: "No answer in time; the label may have been added, so it isn't added again."}, ctx.Err()
		}
		k.Host.Release(a.LeaseID)
		if errors.Is(err, ErrNoAccess) {
			return launcher.Outcome{Result: launcher.ResultFailed, Detail: NoLabelAccess, Broken: NoLabelAccess}, errors.New(NoLabelAccess)
		}
		return fail("Couldn't add the label " + l.URL + " to " + a.Ref + ". Mergepace tries again on the next start.")
	}
	return launcher.Outcome{Result: launcher.ResultSent, Detail: "Added the label " + l.URL + " to " + a.Ref + "."}, nil
}
