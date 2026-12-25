package gitlab

import (
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// TokenHeader is the header GitLab puts each project webhook's secret
// token in.
const TokenHeader = "X-Gitlab-Token"

// ErrBadToken is a webhook whose secret token is missing or wrong. It
// says nothing of either token.
var ErrBadToken = errors.New("the webhook's secret token is missing or wrong: check that the webhook on GitLab is the one Mergepace added")

// CheckWebhook checks the secret token of a webhook GitLab sent: h must
// carry exactly one TokenHeader equal to secret, the token Mergepace set
// on that repository's webhook. The compare is constant time
// (sign.TokenEqual); a missing, repeated or wrong token, or a secret that
// was never set, is ErrBadToken.
func CheckWebhook(h http.Header, secret []byte) error {
	got := h.Values(TokenHeader)
	if len(got) != 1 || !sign.TokenEqual(secret, []byte(got[0])) {
		return ErrBadToken
	}
	return nil
}

// EventRepo is the ID of the project a webhook's body names, "" when it names
// none. Only the token says whether to believe it (CheckWebhook).
func EventRepo(body []byte) string {
	var e struct {
		ProjectID json64 `json:"project_id"`
		Project   struct {
			ID json64 `json:"id"`
		} `json:"project"`
	}
	if json.Unmarshal(body, &e) != nil {
		return ""
	}
	id := string(e.Project.ID)
	if id == "" {
		id = string(e.ProjectID)
	}
	if !numeric(id) {
		return ""
	}
	return id
}

// EventAbout is the merge request, or the commit, a webhook's body is about.
func EventAbout(body []byte) codehost.Event {
	var e struct {
		Kind    string `json:"object_kind"`
		Project struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"project"`
		Attributes struct {
			IID int    `json:"iid"`
			SHA string `json:"sha"`
			changeAttributes
		} `json:"object_attributes"`
		MergeRequest struct {
			IID int `json:"iid"`
		} `json:"merge_request"`
	}
	if json.Unmarshal(body, &e) != nil {
		return codehost.Event{}
	}
	var out codehost.Event
	switch e.Kind {
	case "merge_request":
		if out.Change = max(e.Attributes.IID, 0); out.Change > 0 {
			out.Step = e.Attributes.step(e.Project.DefaultBranch)
		}
	case "note", "pipeline":
		out.Change = max(e.MergeRequest.IID, 0)
	}
	if e.Kind == "pipeline" && fullSHA(e.Attributes.SHA) {
		out.SHA = e.Attributes.SHA
	}
	return out
}

// changeAttributes is what a merge request's event says of it.
type changeAttributes struct {
	Action        string `json:"action"`
	OldRev        string `json:"oldrev"` // set when commits were pushed
	UpdatedAt     string `json:"updated_at"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	SourceBranch  string `json:"source_branch"`
	TargetBranch  string `json:"target_branch"`
	SourceProject int64  `json:"source_project_id"`
	TargetProject int64  `json:"target_project_id"`
	MergeCommit   string `json:"merge_commit_sha"`
	SquashCommit  string `json:"squash_commit_sha"`
	LastCommit    struct {
		ID string `json:"id"`
	} `json:"last_commit"`
}

// step is what the event says happened, nil for a change of its text, labels,
// reviewers or approvals.
func (a changeAttributes) step(defaultBranch string) *codehost.Step {
	what := map[string]codehost.StepKind{"open": codehost.StepOpened, "reopen": codehost.StepReopened,
		"merge": codehost.StepMerged, "close": codehost.StepClosed}[a.Action]
	if a.Action == "update" && a.OldRev != "" {
		what = codehost.StepPushed
	}
	if what == "" {
		return nil
	}
	s := &codehost.Step{What: what, Title: a.Title, Body: a.Description, Head: a.SourceBranch, Base: a.TargetBranch,
		HeadSHA: a.LastCommit.ID, FromFork: a.SourceProject <= 0 || a.SourceProject != a.TargetProject, DefaultBranch: defaultBranch}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05 MST"} { // GitLab writes either
		if at, err := time.Parse(layout, a.UpdatedAt); err == nil {
			s.At = at.UTC()
		}
	}
	if what == codehost.StepMerged {
		// A fast-forward makes no commit of its own.
		s.MergeCommit = cmp.Or(a.MergeCommit, a.SquashCommit, a.LastCommit.ID)
	}
	return s
}

// CheckEvent is CheckWebhook behind codehost.Hooker: GitLab doesn't sign
// the body, it sends the hook's token back, so body is unused.
func (*Adapter) CheckEvent(h http.Header, _, secret []byte) error {
	return CheckWebhook(h, secret)
}
