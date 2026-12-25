package gitlab

import (
	"encoding/json"
	"errors"
	"net/http"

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
		Kind       string `json:"object_kind"`
		Attributes struct {
			IID int    `json:"iid"`
			SHA string `json:"sha"`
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
		out.Change = max(e.Attributes.IID, 0)
	case "note", "pipeline":
		out.Change = max(e.MergeRequest.IID, 0)
	}
	if e.Kind == "pipeline" && fullSHA(e.Attributes.SHA) {
		out.SHA = e.Attributes.SHA
	}
	return out
}

// CheckEvent is CheckWebhook behind codehost.Hooker: GitLab doesn't sign
// the body, it sends the hook's token back, so body is unused.
func (*Adapter) CheckEvent(h http.Header, _, secret []byte) error {
	return CheckWebhook(h, secret)
}
