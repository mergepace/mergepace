package gitlab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// This file reports the merge check as a commit status (docs/design/hosts,
// "Report the merge check"). GitLab shows one status per name on a commit: a
// post changes the one there while it is pending or running, and makes a new
// one once that has ended.
//
// Mergepace's own status must never count as CI, though GitLab puts it in the
// commit's pipeline: ChangeRuns, which merge decisions read, leaves it out
// (withoutOwn). BranchRuns and QueuedRuns read whole pipelines, of branches
// Mergepace posts nothing on.

// checkName is the status name people require on GitLab.
const checkName = "mergepace"

// statusPending is GitLab's word for a status that waits.
const statusPending = "pending"

// maxDescription is GitLab's limit for a status description, in characters.
const maxDescription = 255

var _ codehost.CheckReporter = (*Adapter)(nil)

// statusBody is what ReportCheck sends.
type statusBody struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	Description string `json:"description,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
}

// statusState maps a check state to GitLab's. An unknown state is failed
// (fail closed): a pass is only ever sent for CheckPass.
func statusState(s codehost.CheckState) string {
	switch s {
	case codehost.CheckPending:
		return statusPending
	case codehost.CheckPass:
		return "success"
	}
	return "failed"
}

// statusDescription joins the title and the summary on one line and
// shortens it to GitLab's limit.
func statusDescription(title, summary string) string {
	text := strings.Join(strings.Fields(title+" "+summary), " ")
	r := []rune(text)
	if len(r) <= maxDescription {
		return text
	}
	return strings.TrimSpace(string(r[:maxDescription-1])) + "…"
}

// ReportCheck posts the merge check as the commit status "mergepace" on
// sha of repoID (a numeric project ID), replacing the one already there.
// Each call is sent once, never again on its own.
func (a *Adapter) ReportCheck(ctx context.Context, repoID, sha string, c codehost.Check) error {
	if !numeric(repoID) || !hexSHA.MatchString(sha) {
		return codehost.ErrNotFound
	}
	c = c.Valid()
	body := statusBody{
		Name: checkName, State: statusState(c.State),
		Description: statusDescription(c.Title, c.Summary),
	}
	// Only a link to a web address: the status shows it as a link.
	if strings.HasPrefix(c.URL, "https://") || strings.HasPrefix(c.URL, "http://") {
		body.TargetURL = c.URL
	}
	post := func(b statusBody) error {
		return a.call(ctx, http.MethodPost, "/projects/"+repoID+"/statuses/"+sha, b, nil)
	}
	var e *integration.Error
	err := post(body)
	if body.State == statusPending && errors.As(err, &e) && e.Status == http.StatusBadRequest {
		// A pending status can't become pending, not even with other words
		// (GitLab's Ci::CreateCommitStatusService). So the one there is ended
		// first, as canceled, which passes nothing, and a new one is made.
		if post(statusBody{Name: checkName, State: "canceled"}) == nil {
			err = post(body)
		}
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, errToken) {
		return err
	}
	if errors.As(err, &e) {
		switch e.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("GitLab didn't let Mergepace post its check: connect the group again with the api scope")
		case http.StatusNotFound:
			return fmt.Errorf("GitLab doesn't know this repository or commit, so Mergepace couldn't post its check: check the repository is still there and the commit was pushed")
		}
	}
	// Anything else (a server error, a rate limit) passes through: the
	// client's errors hold no secret.
	return err
}
