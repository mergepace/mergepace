package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The adapter's third Actions write call: POST .../actions/runs/{run_id}/
// cancel, which stops a workflow run that is queued or running. Mergepace
// uses it only for the CI of a merge train that ended without landing, on
// that train's own branch and exact head (#936): nothing can merge from it
// any more, and its jobs take runners the next train waits for. Like the
// re-run in rerun.go it needs the App permission Actions: read and write;
// dispatch_test.go lists the Actions writes the package may make.

// maxCancelRuns is the most runs one cancel reads and stops: a train's head
// has one run per workflow that runs on train branches.
const maxCancelRuns = 30

// ErrCancelNotAllowed: GitHub refused to stop a run (403 or 404), most
// likely because the App lacks Actions: read and write on the repository.
var ErrCancelNotAllowed = errors.New("GitHub didn't let Mergepace stop the run: the GitHub App needs Actions: read and write (docs/github-app.md)")

// cancelRun is a workflow run as the cancel reads it: only what decides
// whether it may be stopped.
type cancelRun struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`
	HeadBranch string `json:"head_branch"`
	HeadSHA    string `json:"head_sha"`
}

// stoppable says whether run is one CancelBranchRuns may stop: on exactly
// branch and sha, and queued or running. A run whose branch or commit
// doesn't match exactly, or isn't given, is left alone.
func (r cancelRun) stoppable(branch, sha string) bool {
	if r.ID <= 0 || r.HeadBranch != branch || !strings.EqualFold(r.HeadSHA, sha) {
		return false
	}
	switch r.Status {
	case "queued", "in_progress", "requested", "pending", "waiting":
		return true
	}
	return false
}

// CancelBranchRuns stops the GitHub Actions runs of commit sha on branch of
// owner/name that are queued or running, and no other: it reads the runs of
// that branch and commit, and asks GitHub to stop each that matches both
// exactly. It answers how many GitHub accepted. ErrCancelNotAllowed when
// GitHub refuses the read or a stop with 403 or 404 (Actions off, or not
// given to the App); then nothing more is asked. A run that finished
// meanwhile (409) is no error. Errors never hold GitHub's answer or a
// token.
func (c *Client) CancelBranchRuns(ctx context.Context, owner, name, branch, sha string) (int, error) {
	if !ValidRepo(owner, name) || branch == "" || !fullSHA(sha) {
		return 0, errors.New("The CI runs to stop aren't named exactly; this is a bug in Mergepace.")
	}
	var list struct {
		Runs []cancelRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("%s/actions/runs?branch=%s&head_sha=%s&per_page=%d", repoPath(owner, name), url.QueryEscape(branch), url.QueryEscape(sha), maxCancelRuns)
	if err := c.get(ctx, path, &list); err != nil {
		var ge *Error
		if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) &&
			!strings.Contains(strings.ToLower(ge.Body), "rate limit") {
			return 0, ErrCancelNotAllowed
		}
		return 0, fmt.Errorf("Mergepace couldn't read the CI runs to stop on %s/%s: %w", owner, name, err)
	}
	stopped := 0
	for _, run := range list.Runs {
		if !run.stoppable(branch, sha) {
			continue
		}
		ok, err := c.cancelRun(ctx, owner, name, run.ID)
		if err != nil {
			return stopped, err
		}
		if ok {
			stopped++
		}
	}
	return stopped, nil
}

// cancelRun asks GitHub to stop workflow run id, once, never retried. ok
// is true when GitHub accepted (202); a run that finished meanwhile (409)
// is false with no error.
func (c *Client) cancelRun(ctx context.Context, owner, name string, id int64) (bool, error) {
	path := repoPath(owner, name) + "/actions/runs/" + strconv.FormatInt(id, 10) + "/cancel"
	if err := c.before(ctx, path); err != nil {
		return false, fmt.Errorf("Mergepace didn't stop run %d in %s/%s: %w", id, owner, name, err)
	}
	req, err := c.newRequest(ctx, http.MethodPost, path, nil)
	if err != nil {
		// newRequest has already taken the call back; do it once only.
		return false, fmt.Errorf("Mergepace couldn't get a GitHub token for %s/%s, so it didn't stop run %d. Check that the GitHub App is installed on it.", owner, name, id)
	}
	release, err := c.acquire(ctx, path)
	if err != nil {
		return false, errors.New("Mergepace stopped before asking GitHub to stop a CI run. Nothing was sent.")
	}
	defer release()
	c.noteWrite(path)
	resp, err := c.roundTrip(ctx, c.infoFor(path), req)
	if err != nil {
		return false, fmt.Errorf("Mergepace couldn't reach GitHub to stop run %d in %s/%s; it may still be running.", id, owner, name)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10)) // never logged or kept
	code := resp.StatusCode
	if code == http.StatusAccepted {
		c.after(ctx, path, resp, nil)
		return true, nil
	}
	if lerr := c.after(ctx, path, resp, raw); lerr != nil {
		return false, fmt.Errorf("GitHub's rate limit stopped Mergepace from stopping run %d in %s/%s; it runs to its end.", id, owner, name)
	}
	switch code {
	case http.StatusConflict:
		return false, nil // finished meanwhile: nothing to stop
	case http.StatusForbidden, http.StatusNotFound:
		return false, ErrCancelNotAllowed
	}
	return false, fmt.Errorf("GitHub answered %d; run %d in %s/%s wasn't stopped and runs to its end.", code, id, owner, name)
}
