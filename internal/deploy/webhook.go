package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Webhook is the signed webhook any deploy tool can call to say it made a
// preview of a commit (docs/qa.md, "Previews"). Its body is one JSON object
// with the fields of webhookBody. It is signed as the task and error
// webhooks are: X-Mergepace-Timestamp, the Unix time in seconds, and
// X-Mergepace-Signature, "sha256=" and the hex HMAC-SHA256, under the
// connection's secret, of the timestamp, ".", and the raw body
// (sign.SignAt). A request signed more than WebhookWindow from now is
// refused.
type Webhook struct{}

// WebhookName is the Webhook adapter's name.
const WebhookName = "preview-webhook"

// AreaDeployTool is the area of the tools that deploy a team's app and
// report its previews. integration.Area is an open string.
const AreaDeployTool integration.Area = "deploy_tool"

// WebhookSecret is the name of the signing secret in its connection.
const WebhookSecret = "secret"

// WebhookWindow is how far a request's signed time may be from now.
const WebhookWindow = 5 * time.Minute

// HookRoute is the address a deploy tool sends to.
const HookRoute = "POST /api/v1/previews/{owner}/{name}"

// The signature headers, the same as the other signed webhooks'.
const (
	SigHeader  = "X-Mergepace-Signature"
	TimeHeader = "X-Mergepace-Timestamp"
)

// maxBody is the most of a request Hook reads.
const maxBody = 8 << 10

// Name is WebhookName.
func (Webhook) Name() string { return WebhookName }

// Spec says what the webhook is and what it keeps: one secret Mergepace
// makes and shows once.
func (Webhook) Spec() integration.Spec {
	return integration.Spec{
		Name:    WebhookName,
		Title:   "Signed preview webhook",
		Tagline: "Any deploy tool that can send a signed request when a preview is ready",
		Area:    AreaDeployTool,
		Docs:    "docs/qa.md#previews",
		Secrets: []integration.SecretSpec{{
			Key:   WebhookSecret,
			Label: "Signing secret",
			Help:  "Your deploy tool signs each preview it reports with it. Mergepace makes it and shows it once.",
			Made:  true,
		}},
	}
}

// Test reads nothing: previews come to Mergepace. It says whether the
// connection has its secret.
func (Webhook) Test(_ context.Context, c integration.Connection) (string, error) {
	if c.Secrets[WebhookSecret] == "" {
		return "", errors.New("this connection has no signing secret: make one, then send previews signed with it")
	}
	return "Ready: previews signed with this secret are used by Try the app.", nil
}

// webhookBody is the webhook's format. commit and state are needed; url is
// needed when state is ready.
type webhookBody struct {
	Commit      string `json:"commit"`
	State       string `json:"state"`
	URL         string `json:"url"`
	Environment string `json:"environment"`
}

// HookDeps are what Hook needs from the server.
type HookDeps struct {
	// Secret opens repo's connection to the webhook: its secret, and found
	// false when there is none or it has no secret. Such an address
	// answers as a wrong signature does.
	Secret func(ctx context.Context, repo string) (secret string, found bool, err error)
	// Store is where previews are kept, read for each request; nil without
	// one.
	Store func() PreviewStore
	// Blocked says whether the sender's address sent too many bad requests;
	// Failed counts one more and says whether it is still allowed.
	Blocked func(r *http.Request) bool
	Failed  func(r *http.Request) bool
	// Saved is told about each preview that changed, to wake the
	// dispatcher for repo.
	Saved      func(repo string)
	ValidRepo  func(repo string) bool
	Now        func() time.Time
	Log        func() *slog.Logger
	WriteErr   func(w http.ResponseWriter, code int, msg string)
	WriteJSON  func(w http.ResponseWriter, code int, v any)
}

// The answers.
const (
	msgNotSigned = "The signature doesn't match, the request was signed more than 5 minutes from now, or this repository has no preview webhook. Check the address and the signing secret, and sign the timestamp, a dot, and the exact body just before sending."
	msgTooMany   = "Too many requests with a bad signature from this address. Check the address and the secret, wait a minute, then try again."
	msgBody      = `The body must be one JSON object with "commit" (the full commit), "state" (building, ready or failed) and, when ready, "url" (the preview's https address, with no user name or password in it).`
	msgNoDB      = "Previews are kept in the database. Whoever runs Mergepace must set DATABASE_URL and MERGEPACE_TOKEN_KEY and restart it."
	msgDB        = "Mergepace couldn't reach its database just now, so the preview wasn't saved. In a minute, sign the request again with the current time and send it."
)

// HookAnswer is what a signed request is answered.
type HookAnswer struct {
	Status  string `json:"status"` // saved or unchanged
	Message string `json:"message"`
}

// Hook is the handler at HookRoute. The signature is checked before the
// body is read as JSON, and an address that isn't connected answers as a
// wrong signature does, counted against the sender's address, so a stranger
// learns nothing. Mergepace never opens the address it is sent.
func Hook(d HookDeps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failed := func(code int, msg string) {
			if !d.Failed(r) {
				code, msg = http.StatusTooManyRequests, msgTooMany
				w.Header().Set("Retry-After", "60")
			}
			d.WriteErr(w, code, msg)
		}
		if d.Blocked(r) {
			w.Header().Set("Retry-After", "60")
			d.WriteErr(w, http.StatusTooManyRequests, msgTooMany)
			return
		}
		repo := r.PathValue("owner") + "/" + r.PathValue("name")
		if !d.ValidRepo(repo) {
			failed(http.StatusUnauthorized, msgNotSigned)
			return
		}
		st := d.Store()
		if st == nil {
			d.WriteErr(w, http.StatusServiceUnavailable, msgNoDB)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			d.WriteErr(w, http.StatusRequestEntityTooLarge, "The request is larger than 8 KB, the most Mergepace reads. Send only the commit, the state and the address.")
			return
		}
		secret, found, err := d.Secret(r.Context(), repo)
		if err != nil {
			d.Log().Warn("previews: reading the webhook's connection", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			d.WriteErr(w, http.StatusServiceUnavailable, msgDB)
			return
		}
		now := d.Now()
		if !found || secret == "" || sign.VerifyAt([]byte(secret), body, r.Header.Get(SigHeader), r.Header.Get(TimeHeader), now, WebhookWindow) != nil {
			failed(http.StatusUnauthorized, msgNotSigned)
			return
		}
		rep, ok := readBody(body)
		if !ok {
			d.WriteErr(w, http.StatusBadRequest, msgBody)
			return
		}
		if _, ok := From(repo, WebhookName, rep, now); !ok {
			d.WriteErr(w, http.StatusBadRequest, msgBody)
			return
		}
		changed, err := Note(r.Context(), st, repo, WebhookName, rep, now)
		if err != nil {
			d.Log().Warn("previews: saving a preview", "repo", repo, "err", err)
			w.Header().Set("Retry-After", "60")
			d.WriteErr(w, http.StatusServiceUnavailable, msgDB)
			return
		}
		if !changed {
			d.WriteJSON(w, http.StatusOK, HookAnswer{Status: "unchanged", Message: "Mergepace already has this: a ready preview of a commit stays as it was first reported."})
			return
		}
		d.Saved(repo)
		d.WriteJSON(w, http.StatusOK, HookAnswer{Status: "saved", Message: "Saved: Try the app uses it for this commit's pull request."})
	})
}

// readBody reads one webhookBody object; fields it doesn't have are
// skipped.
func readBody(body []byte) (Report, bool) {
	dec := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(body)))
	var b webhookBody
	if err := dec.Decode(&b); err != nil || dec.More() {
		return Report{}, false
	}
	return Report{Commit: b.Commit, State: PreviewState(strings.ToLower(strings.TrimSpace(b.State))), URL: b.URL, Environment: b.Environment}, true
}
