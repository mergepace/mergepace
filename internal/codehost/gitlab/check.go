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
// "Report the merge check"). GitLab keeps one status per name on a commit:
// posting the same name again replaces the earlier one.
//
// Mergepace's own status must never count as CI, though GitLab puts it in the
// commit's pipeline: ChangeRuns, which merge decisions read, leaves it out
// (withoutOwn). BranchRuns and QueuedRuns read whole pipelines, of branches
// Mergepace posts nothing on.

// checkName is the status name people require on GitLab.
const checkName = "mergepace"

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
		return "pending"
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
// The call is sent once, never again on its own.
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
	err := a.postStatus(ctx, repoID, sha, body)
	if err == nil {
		return nil
	}
	if errors.Is(err, errToken) {
		return err
	}
	var e *integration.Error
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

// postStatus sends the status. GitLab changes a status only while it is
// pending or running, and only forward: pending to running, never back, and
// never to the state it already has (400). So when a waiting check whose
// words changed is refused, the old status is ended as canceled (never a
// pass) and the new words are posted as a fresh waiting status. That works
// any number of times on one commit. A passed or failed check is sent once
// and a refusal of it is returned as it is.
func (a *Adapter) postStatus(ctx context.Context, repoID, sha string, body statusBody) error {
	path := "/projects/" + repoID + "/statuses/" + sha
	err := a.call(ctx, http.MethodPost, path, body, nil)
	if err == nil || (body.State != "pending" && body.State != "running") {
		return err
	}
	var e *integration.Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return err
	}
	ended := body
	ended.State = "canceled"
	if a.call(ctx, http.MethodPost, path, ended, nil) != nil {
		return err
	}
	return a.call(ctx, http.MethodPost, path, body, nil)
}
