package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
)

// The start event's GitHub adapter: Mergepace starts one workflow with
// workflow_dispatch (docs/design/launch/README.md, "Start event for CI").
// It needs the App permission Actions: read and write, which allows much
// more than starting workflows (docs/github-app.md), so this file makes one
// write call only, POST .../actions/workflows/{file}/dispatches, on the one
// file a launcher names; the only other Actions writes are the re-run in
// rerun.go and the cancel in runcancel.go, and dispatch_test.go checks that
// the package has no fourth.

// workflowFolder is where GitHub keeps workflow files.
const workflowFolder = ".github/workflows/"

// dispatchWait is how long a 429 or a rate-limit 403 without a time backs
// the launcher off, and dispatchMaxWait caps one that names a time.
const (
	dispatchWait    = time.Hour
	dispatchMaxWait = 24 * time.Hour
)

// Dispatcher is the GitHub adapter of the start event launcher kind
// (startevent.Host): it starts a workflow on the repository's default
// branch through Client, and checks that a workflow file exists there.
type Dispatcher struct {
	Client *Client
	// Now is the clock for rate-limit times; time.Now when nil.
	Now func() time.Time
}

// splitRepo splits owner/name, refusing what isn't a repository name.
func splitRepo(repo string) (owner, name string, err error) {
	owner, name, _ = strings.Cut(repo, "/")
	if !ValidRepo(owner, name) {
		return "", "", fmt.Errorf("%q isn't a repository written as owner/name", repo)
	}
	return owner, name, nil
}

// validWorkflowFile reports whether file is a plain workflow file name.
func validWorkflowFile(file string) bool {
	return launcher.ValidTargetFile(file) && (strings.HasSuffix(file, ".yml") || strings.HasSuffix(file, ".yaml"))
}

// HasWorkflow reports whether .github/workflows/{file} is a file on repo's
// default branch. It only reads.
func (d *Dispatcher) HasWorkflow(ctx context.Context, repo, file string) (bool, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return false, err
	}
	if !validWorkflowFile(file) {
		return false, fmt.Errorf("%q isn't a workflow file name", file)
	}
	// Without ref, the contents API reads the default branch.
	var raw json.RawMessage
	err = d.Client.get(ctx, repoPath(owner, name)+"/contents/"+workflowFolder+url.PathEscape(file), &raw)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var entry struct {
		Type string `json:"type"`
	}
	// A folder answers with a list, which isn't a workflow file.
	if json.Unmarshal(raw, &entry) != nil || entry.Type != "file" {
		return false, nil
	}
	return true, nil
}

// dispatchBody is what POST .../dispatches is sent.
type dispatchBody struct {
	Ref    string            `json:"ref"`
	Inputs map[string]string `json:"inputs"`
	// ReturnRunDetails asks GitHub to answer 200 with the run's ID instead
	// of 204.
	ReturnRunDetails bool `json:"return_run_details"`
}

// Dispatch starts the workflow file on repo's default branch with inputs.
// The Outcome's RunID is the workflow run's ID when GitHub gives it. A
// start is sent at most once: it is never retried. Details never hold
// GitHub's answer or a token.
func (d *Dispatcher) Dispatch(ctx context.Context, repo, file string, inputs map[string]string) (launcher.Outcome, error) {
	fail := func(detail string) (launcher.Outcome, error) {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: detail}, errors.New(detail)
	}
	owner, name, err := splitRepo(repo)
	if err != nil {
		return fail("The start's repository isn't written as owner/name; this is a bug in Mergepace.")
	}
	if !validWorkflowFile(file) {
		return fail("The launcher's workflow file isn't a plain .yml or .yaml file name; add the launcher again with the file's name.")
	}
	r, err := d.Client.GetRepo(ctx, owner, name)
	if out, ok := limitedOutcome(err); ok {
		return out, nil // nothing was sent
	}
	if err != nil || r.DefaultBranch == "" {
		// Nothing was sent.
		return fail(fmt.Sprintf("Mergepace couldn't read %s's default branch from GitHub, so it didn't start the workflow. Check that the GitHub App can read the repository.", repo))
	}
	body, err := json.Marshal(dispatchBody{Ref: r.DefaultBranch, Inputs: inputs, ReturnRunDetails: true})
	if err != nil {
		return fail("Mergepace couldn't write the workflow's inputs; this is a bug in Mergepace.")
	}
	path := repoPath(owner, name) + "/actions/workflows/" + url.PathEscape(file) + "/dispatches"
	if out, ok := limitedOutcome(d.Client.before(ctx, path)); ok {
		return out, nil // nothing was sent
	}
	release, err := d.Client.acquire(ctx, path)
	if err != nil {
		return fail("Mergepace stopped before sending the workflow's start. Nothing was sent; try again later.")
	}
	defer release()
	d.Client.noteWrite(path)
	req, err := d.Client.newRequest(ctx, http.MethodPost, path, bytes.NewReader(body))
	if reqErr := (*RequestError)(nil); errors.As(err, &reqErr) {
		return fail("Mergepace couldn't make the request to GitHub, so it didn't start the workflow; this is a bug in Mergepace.")
	} else if err != nil {
		return fail("Mergepace couldn't get a GitHub token for this repository, so it didn't start the workflow. Check that the GitHub App is installed on it.")
	}
	resp, err := d.Client.roundTrip(ctx, d.Client.infoFor(path), req)
	if err != nil {
		if notSent(err) {
			return fail("Mergepace couldn't reach GitHub, so it didn't start the workflow. Try again later.")
		}
		detail := "GitHub didn't answer after the request was sent; the workflow may have started."
		return launcher.Outcome{Result: launcher.ResultPending, Detail: detail}, errors.New(detail)
	}
	defer resp.Body.Close()
	// Only the first 4 KB of the answer are read; it is never logged or kept.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if out, ok := limitedOutcome(d.Client.after(ctx, path, resp, raw)); ok {
		// A rate limit, also one GitHub says only in the body (a
		// secondary limit): remembered, and started again after the reset.
		out.Detail = fmt.Sprintf("GitHub answered %d (rate limit): ", resp.StatusCode) + out.Detail
		return out, nil
	}
	code := resp.StatusCode
	switch {
	case code == http.StatusOK || code == http.StatusCreated:
		var run struct {
			ID int64 `json:"workflow_run_id"`
		}
		out := launcher.Outcome{Result: launcher.ResultSent, Detail: fmt.Sprintf("GitHub started the workflow %s.", file)}
		if json.Unmarshal(raw, &run) == nil && run.ID > 0 {
			out.RunID = strconv.FormatInt(run.ID, 10)
			out.Detail = fmt.Sprintf("GitHub started the workflow %s (run %d).", file, run.ID)
		}
		return out, nil
	case code >= 200 && code < 300:
		// 204: started, but GitHub gave no run ID (an older GitHub
		// Enterprise server).
		return launcher.Outcome{Result: launcher.ResultSent, Detail: fmt.Sprintf("GitHub started the workflow %s; it gave no run ID, so the run can't sign in with its identity token.", file)}, nil
	case code == http.StatusTooManyRequests || (code == http.StatusForbidden && rateLimited(resp.Header)):
		wait := d.retryAfter(resp.Header)
		return launcher.Outcome{
			Result:     launcher.ResultLimited,
			RetryAfter: wait,
			Detail:     fmt.Sprintf("GitHub answered %d (rate limit); Mergepace waits %s before starting this workflow again.", code, integration.InWords(wait)),
		}, nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return fail(fmt.Sprintf("GitHub refused to start the workflow (%d). Check that the GitHub App has the Actions: read and write permission on %s (docs/github-app.md).", code, repo))
	case code == http.StatusNotFound:
		return fail(fmt.Sprintf("GitHub doesn't know the workflow %s in %s (404). Check that %s%s is on the default branch and that the GitHub App has the Actions permission.", file, repo, workflowFolder, file))
	case code == http.StatusUnprocessableEntity:
		return fail(fmt.Sprintf("GitHub refused the start (422). Check that %s runs on workflow_dispatch and declares the inputs role, start_id and reason (docs/launchers/start-event.md).", file))
	default:
		return fail(fmt.Sprintf("GitHub answered %d; the workflow wasn't started. Try again later.", code))
	}
}

// notSent reports whether a transport error happened before the request
// could be sent (no connection), so nothing started.
func notSent(err error) bool {
	var ie *integration.Error
	if errors.As(err, &ie) {
		return !ie.Sent
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return true
	}
	var dns *net.DNSError
	return errors.As(err, &dns)
}

// rateLimited reports whether a 403 is GitHub's rate limit rather than a
// missing permission.
func rateLimited(h http.Header) bool {
	return h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0"
}

// retryAfter is how long a rate limit backs the launcher off: what GitHub
// asks for, else an hour; at most a day.
func (d *Dispatcher) retryAfter(h http.Header) time.Duration {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	if wait, ok := integration.RetryAfter(h, now()); ok {
		return min(wait, dispatchMaxWait)
	}
	return dispatchWait
}

// limitedOutcome is the "limited" outcome for a start not made (or
// refused) because the installation's API limit is used up or its budget
// is kept for merge checks; ok is false for any other error.
func limitedOutcome(err error) (launcher.Outcome, bool) {
	l, ok := integration.AsLimit(err)
	if !ok {
		return launcher.Outcome{}, false
	}
	wait := min(max(time.Until(l.LimitedUntil()), time.Second), dispatchMaxWait)
	return launcher.Outcome{Result: launcher.ResultLimited, RetryAfter: wait,
		Detail: l.LimitText(time.Now()) + " Mergepace starts this workflow after that."}, true
}
