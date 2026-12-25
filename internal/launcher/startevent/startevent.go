// Package startevent is the start event launcher kind: Mergepace starts
// one CI workflow in the repository through the code host it is already
// connected to, and the workflow runs the agent (`mergepace work --once`).
// Mergepace keeps no agent secret for it: the agent's sign-in is the
// person's CI secret.
//
// The code host side sits behind Host, so this package names no vendor:
// each code host adapter (GitHub's workflow_dispatch first, in
// internal/github) implements it. It is opt-in twice over: the repository
// turns it on in .mergepace.yml (launch.start_event: true), and an admin
// adds the launcher with the workflow's file name, which must exist on the
// default branch.
//
// Design: docs/design/launch/README.md ("Start event for CI: Mergepace
// starts a workflow").
package startevent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Name is the kind's name on a launcher.
const Name = launcher.KindStartEvent

// Docs is the kind's docs page.
const Docs = "docs/launchers/start-event.md"

// The inputs every start sends to the workflow. The workflow declares them
// (docs/launchers/start-event.md) and passes them to its steps only
// through env:. The reason is Mergepace's own words, never outside text.
const (
	InputRole    = "role"
	InputStartID = "start_id"
	InputReason  = "reason"
)

// Host is the repository's code host, as the start event needs it. A code
// host adapter implements it and makes no other write: Dispatch is the
// only call that changes anything.
type Host interface {
	// Dispatch starts the workflow file (a file name in the code host's
	// workflow folder) on repo's default branch with inputs. The Outcome
	// carries the run's ID when the code host gives one; its Detail is in
	// plain words, without a secret or the code host's answer. As for
	// launcher.Kind.Start, Outcome.Result says what happened even when err
	// is not nil.
	Dispatch(ctx context.Context, repo, file string, inputs map[string]string) (launcher.Outcome, error)
	// HasWorkflow reports whether the workflow file exists on repo's
	// default branch.
	HasWorkflow(ctx context.Context, repo, file string) (bool, error)
}

// RunStopper is a Host that can stop one run it started (the code host
// documents a way to cancel one workflow run): "Stop this run" asks it
// through Kind.Stop. StopRun stops the run runID only when the code host
// shows it was started from file, and is still queued or running; any
// other run is left alone. stopped is true when the code host accepted
// the stop. Its error is in plain words, without a secret or the code
// host's answer.
type RunStopper interface {
	StopRun(ctx context.Context, repo, file, runID string) (stopped bool, err error)
}

// Kind starts agents by starting a CI workflow. Without Host or Enabled it
// starts nothing and refuses new launchers (fail closed).
type Kind struct {
	// Host is the code host adapter.
	Host Host
	// Enabled reports whether repo turned the start event on
	// (launch.start_event in its settings). ctx is the caller's: a
	// cancelled start or request stops a read it needs.
	Enabled func(ctx context.Context, repo string) bool
}

var (
	_ launcher.Kind         = (*Kind)(nil)
	_ launcher.CodeHostKind = (*Kind)(nil)
	_ launcher.Stopper      = (*Kind)(nil)
)

// Name returns "code_host_event".
func (k *Kind) Name() string { return Name }

// Spec describes the kind on the integrations base: one option, the
// workflow's file name, and no secret.
func (k *Kind) Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Start event (CI workflow)", Area: integration.AreaLauncher, Docs: Docs, PutsSkills: true,
		Options: []integration.Option{{
			Key: "workflow", Label: "Workflow file", Kind: integration.OptionText,
			Help:     "The file name of the workflow Mergepace starts, e.g. mergepace.yml. It must be on the default branch.",
			Validate: k.CheckURL,
		}},
	}
}

// PastedSecret is false: the person pastes nothing. Mergepace keeps no
// agent secret for this kind (the API doesn't show one either).
func (k *Kind) PastedSecret() bool { return false }

// HourlyLimit is 0: code hosts publish no limit on starting one workflow
// (the dispatcher's own hourly cap per launcher and a 429 still apply).
func (k *Kind) HourlyLimit() int { return 0 }

// CheckURL checks the launcher's workflow file name (kept in the
// launcher's URL field): a plain .yml or .yaml file name, no folder.
func (k *Kind) CheckURL(file string) error {
	if !launcher.ValidTargetFile(file) {
		return fmt.Errorf("give the workflow's file name only, e.g. mergepace.yml: letters, digits, '.', '_' and '-', at most %d characters, no folder.", launcher.MaxTargetFile)
	}
	if !strings.HasSuffix(file, ".yml") && !strings.HasSuffix(file, ".yaml") {
		return errors.New("the workflow file must end in .yml or .yaml, e.g. mergepace.yml.")
	}
	return nil
}

// The kinds of CheckTarget's errors, for callers that keep a fixed reason
// rather than the error's words (errors.Is).
var (
	// ErrOff: the repository hasn't turned the start event on, or this
	// server has no code host that can start workflows.
	ErrOff = errors.New("the start event is off")
	// ErrNoWorkflow: the workflow file isn't on the default branch.
	ErrNoWorkflow = errors.New("the workflow file isn't on the default branch")
	// ErrUnchecked: the code host couldn't be asked whether it is.
	ErrUnchecked = errors.New("the workflow file couldn't be checked")
)

// errKind is an error that reads as msg and is kind (errors.Is).
type errKind struct {
	msg  string
	kind error
}

func (e *errKind) Error() string { return e.msg }
func (e *errKind) Unwrap() error { return e.kind }

// off says why repo can't use the kind right now ("" when it can).
func (k *Kind) off(ctx context.Context, repo string) string {
	switch {
	case k.Host == nil:
		return "This server isn't connected to a host that can start workflows, so start event connections can't be used. Pick another kind of connection."
	case k.Enabled == nil || !k.Enabled(ctx, repo):
		return fmt.Sprintf("The start event is off for %s. Turn it on in .mergepace.yml (launch: start_event: true), then try again.", repo)
	}
	return ""
}

// CheckTarget says whether a launcher naming file can be added for repo:
// the repository turned the start event on, and the file exists on its
// default branch. Its errors are ErrOff, ErrNoWorkflow or ErrUnchecked
// (errors.Is), or say what is wrong with the file's name.
func (k *Kind) CheckTarget(ctx context.Context, repo, file string) error {
	if msg := k.off(ctx, repo); msg != "" {
		return &errKind{msg, ErrOff}
	}
	if err := k.CheckURL(file); err != nil {
		return err
	}
	ok, err := k.Host.HasWorkflow(ctx, repo, file)
	if err != nil {
		// The code host's answer stays out: it is outside text.
		return &errKind{fmt.Sprintf("Mergepace couldn't check that the workflow %s is on %s's default branch. Check that Mergepace can read the repository, then try again.", file, repo), ErrUnchecked}
	}
	if !ok {
		return &errKind{fmt.Sprintf("The workflow %s isn't on %s's default branch. Add it there first (see %s), then add the connection.", file, repo, Docs), ErrNoWorkflow}
	}
	return nil
}

// Start starts the launcher's workflow on the repository's default branch
// with the inputs role, start_id and reason. secret is unused: this kind
// has none. The run's ID comes back in Outcome.RunID for the start record.
func (k *Kind) Start(ctx context.Context, l launcher.Launcher, _ string, req launcher.Request) (launcher.Outcome, error) {
	fail := func(detail string) (launcher.Outcome, error) {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: detail}, errors.New(detail)
	}
	if msg := k.off(ctx, l.Repo); msg != "" {
		return fail(msg)
	}
	if err := k.CheckURL(l.URL); err != nil {
		return fail("The connection's workflow file can't be used: " + err.Error())
	}
	if req.Repo == "" || req.StartID == "" || !req.Role.StartRole() {
		return fail("The start is missing its repository, role or start ID; this is a bug in Mergepace.")
	}
	if !strings.EqualFold(req.Repo, l.Repo) {
		return fail("Something broke in Mergepace: the start is for another repository than its connection. Nothing was started.")
	}
	inputs := map[string]string{
		InputRole:    string(req.Role),
		InputStartID: req.StartID,
		InputReason:  launcher.CleanReason(req.Reason),
	}
	out, err := k.Host.Dispatch(ctx, l.Repo, l.URL, inputs)
	if !out.Result.Valid() {
		// An adapter that says nothing: the workflow may have started.
		out.Result = launcher.ResultPending
		if out.Detail == "" {
			out.Detail = "The code host gave no clear answer; the workflow may have started."
		}
	}
	return out, err
}

// Stop stops the stopped start's own workflow run on the code host
// (launcher.Stopper), when the Host can (RunStopper): only the run runID,
// started from the launcher's workflow file, never another run of the
// launcher. secret and startID are unused: the run ID names the run. With
// a Host that can't, or no run ID (a code host that gave none), nothing is
// asked and the error says so: the run then stops at its next call to
// Mergepace. Stopping needs no start event switch: it only ends a run that
// is already refused.
func (k *Kind) Stop(ctx context.Context, l launcher.Launcher, _, _, runID string) error {
	rs, ok := k.Host.(RunStopper)
	switch {
	case !ok:
		return errors.New("this code host can't stop a workflow run, so the run stops at its next call to Mergepace")
	case runID == "":
		return errors.New("the code host gave no run ID for this start, so the run stops at its next call to Mergepace")
	case k.CheckURL(l.URL) != nil:
		return errors.New("the connection's workflow file can't be used, so the run stops at its next call to Mergepace")
	}
	_, err := rs.StopRun(ctx, l.Repo, l.URL, runID)
	return err
}
