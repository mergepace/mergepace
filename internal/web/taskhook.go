package web

// POST /api/v1/tasks/hook/{owner}/{name} (#254; tasks design, "Webhook
// intake"): a tracker or a planner of the team's own adds a task to the
// repository's own list, or removes one, without an access key: each
// request is signed with the repository's task webhook secret.
//
//   - Body: the JSON task, as POST /api/v1/tasks takes it, or
//     {"remove": "<ref>"}.
//   - X-Mergepace-Timestamp: the Unix time in seconds the request was
//     signed at; X-Mergepace-Signature: "sha256=" and the hex
//     HMAC-SHA256, under the secret, of the timestamp, ".", and the raw
//     body (sign.SignAt). A request signed more than 5 minutes before or
//     after now is refused, and the same signed request is acted on once,
//     so a captured one can't be sent again.
//
// It answers only while the repository's Sources has "hook" and it has a
// secret: otherwise 404, the same as an address that doesn't exist, so it
// says nothing about the repository. A repository renamed or moved since
// its secret was made answers 503 saying to make a new one (the secret was
// sealed for the old name, store.ErrTaskHookNeedsNew). The task goes
// through the same checks, limits and events as the API's
// (route.Builtin), recorded as made by "webhook". Requests whose signature fails count against the sender's
// address as the GitHub webhook's do (hookFails).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/secret"
	signature "github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// TaskHookStore keeps each repository's task webhook secret, sealed, and
// the signatures already acted on (*store.DB once the database is up).
// MakeTaskHookSecret and RotateTaskHookSecret are for the Rules screen.
type TaskHookStore interface {
	MakeTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer, now time.Time) (string, bool, error)
	RotateTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer, now time.Time) (string, error)
	OpenTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer) (string, bool, error)
	FirstTaskHookRequest(ctx context.Context, repo, sig string, at, expired time.Time) (bool, error)
	ForgetTaskHookRequest(ctx context.Context, repo, sig string) error
}

var _ TaskHookStore = (*store.DB)(nil)

const (
	// taskHookWindow is how far a request's timestamp may be from now,
	// before or after.
	taskHookWindow = 5 * time.Minute
	// taskHookSeenFor is how long a signature acted on is kept: longer
	// than a timestamp signed ahead of now (by up to the window) stays
	// accepted after it.
	taskHookSeenFor = 3 * taskHookWindow
	// taskHookBy is who a change through the webhook is recorded under.
	taskHookBy = "webhook"
	// The request's headers.
	taskHookSigHeader  = "X-Mergepace-Signature"
	taskHookTimeHeader = "X-Mergepace-Timestamp"
)

// taskHookSig and taskHookTime are the forms of the two headers, checked
// before the body is read.
var (
	taskHookSig  = regexp.MustCompile(`^sha256=[0-9a-fA-F]{64}$`)
	taskHookTime = regexp.MustCompile(`^[0-9]{1,12}$`)
)

// Answers of the task webhook.
const (
	msgTaskHookNoKey    = "This server can't check signed task requests: whoever runs Mergepace must set MERGEPACE_TOKEN_KEY and restart it."
	msgTaskHookNotFound = "There's nothing at this address. Check the address: the API's addresses start with /api/v1/."
	msgTaskHookHeaders  = "Sign the request: send X-Mergepace-Timestamp (the Unix time in seconds) and X-Mergepace-Signature (sha256= and the hex HMAC-SHA256 of the timestamp, a dot, and the body, under the repository's task webhook secret)."
	msgTaskHookCantOpen = "The repository's task webhook secret can't be opened: MERGEPACE_TOKEN_KEY changed since it was made. Make a new secret for the repository, then sign with it."
	msgTaskHookRenamed  = "This repository was renamed or moved since its task webhook secret was made, so that secret no longer works. In Rules, under Where tasks come from, press Make a new secret, then sign with the new one."
	msgTaskHookAgain    = "Mergepace already acted on this exact request, so it did nothing. To send it again, sign it again with the current time."
	msgTaskHookBusy     = "Too many task requests for this repository in the last 5 minutes. Wait a few minutes, then try again."
	msgTaskHookTooMany  = "Too many task requests with a bad signature from this address. Check the secret and how the request is signed, wait a minute, then try again."
	msgTaskHookDB       = "Mergepace couldn't reach its database just now, so nothing changed. Try again in a minute."
	msgTaskHookResign   = "Mergepace couldn't reach its database just now, so nothing changed. In a minute, sign the request again with the current time and send it."
)

// taskHookBody is a task webhook's body: a task, with the fields
// POST /api/v1/tasks takes, or Remove alone.
type taskHookBody struct {
	Remove     *string    `json:"remove"`
	Repo       string     `json:"repo"`
	Ref        string     `json:"ref"`
	CreatedAt  *time.Time `json:"created_at"`
	Title      *string    `json:"title"`
	URL        *string    `json:"url"`
	Paths      *[]string  `json:"paths"`
	DoneWhen   *string    `json:"done_when"`
	Priority   *int       `json:"priority"`
	What       *string    `json:"what"`
	After      *[]string  `json:"after"`
	HowToCheck *string    `json:"how_to_check"`
	NotInTask  *string    `json:"not_in_task"`
	Design     *string    `json:"design"`
}

// write is the task req sends, as the API's body: one reading of a task's
// fields for both.
func (req taskHookBody) write() taskWriteBody {
	return taskWriteBody{Ref: req.Ref, CreatedAt: req.CreatedAt, Title: req.Title, URL: req.URL, Paths: req.Paths, DoneWhen: req.DoneWhen,
		Priority: req.Priority, What: req.What, After: req.After, HowToCheck: req.HowToCheck, NotInTask: req.NotInTask, Design: req.Design}
}

// taskHookRoutes registers the task webhook. It takes no access key: the
// signature is what lets a request in.
func (s *Server) taskHookRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/tasks/hook/{owner}/{name}", s.taskHook)
}

// taskHookFailed answers a request that didn't prove it has the secret,
// and counts it against the sender's address; past the limit it answers
// 429 instead.
func (s *Server) taskHookFailed(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if ok, wait := s.limits().hookFails.allow(s.clientAddr(r), s.now()); !ok {
		taskHookTooMany(w, wait)
		return
	}
	writeErr(w, code, msg)
}

// taskHookTooMany refuses an address that sent too many bad requests.
func taskHookTooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", retryAfter(wait))
	w.Header().Set("Connection", "close")
	writeErr(w, http.StatusTooManyRequests, msgTaskHookTooMany)
}

// taskHook is POST /api/v1/tasks/hook/{owner}/{name}.
func (s *Server) taskHook(w http.ResponseWriter, r *http.Request) {
	if over, wait := s.limits().hookFails.blocked(s.clientAddr(r), s.now()); over {
		taskHookTooMany(w, wait)
		return
	}
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	if !validRepo(repo) {
		s.taskHookFailed(w, r, http.StatusNotFound, msgTaskHookNotFound)
		return
	}
	// What the server lacks says nothing about the repository.
	if s.Launch.Sealer == nil {
		writeErr(w, http.StatusServiceUnavailable, msgTaskHookNoKey)
		return
	}
	b := s.ownList()
	if b == nil || s.TaskHooks == nil {
		writeErr(w, http.StatusServiceUnavailable, msgTasksNoDB)
		return
	}
	// Off, or settings that can't be read (fail closed): as if there were
	// nothing here.
	if cfg, err := s.Router.ConfigOf(repo); err != nil || !cfg.SourceOn(config.SourceHook) {
		s.taskHookFailed(w, r, http.StatusNotFound, msgTaskHookNotFound)
		return
	}
	sig, ts := r.Header.Get(taskHookSigHeader), r.Header.Get(taskHookTimeHeader)
	if !taskHookSig.MatchString(sig) || !taskHookTime.MatchString(ts) {
		s.taskHookFailed(w, r, http.StatusUnauthorized, msgTaskHookHeaders)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(webhookReadFor))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, taskBodyMax))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			writeErr(w, http.StatusRequestEntityTooLarge, "The request body is larger than 16 KB, the most for one task. Shorten the done-when or list fewer paths.")
			return
		}
		writeErr(w, http.StatusBadRequest, "The request body couldn't be read. Send it again.")
		return
	}
	plain, found, err := s.TaskHooks.OpenTaskHookSecret(r.Context(), repo, s.Launch.Sealer)
	switch {
	case errors.Is(err, secret.ErrCantOpen):
		writeErr(w, http.StatusServiceUnavailable, msgTaskHookCantOpen)
		return
	case errors.Is(err, store.ErrTaskHookNeedsNew):
		// No secret to check a signature with: nothing is let in.
		writeErr(w, http.StatusServiceUnavailable, msgTaskHookRenamed)
		return
	case err != nil:
		s.Log.Warn("task webhook: reading the secret", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, msgTaskHookDB)
		return
	case !found:
		s.taskHookFailed(w, r, http.StatusNotFound, msgTaskHookNotFound)
		return
	}
	now := s.now()
	if err := signature.VerifyAt([]byte(plain), body, sig, ts, now, taskHookWindow); err != nil {
		msg := "The signature doesn't match. Sign the timestamp, a dot, and the exact body with the repository's task webhook secret."
		if errors.Is(err, signature.ErrOutsideWindow) {
			msg = "The request was signed more than 5 minutes from now. Sign it again just before sending, and check the sender's clock."
		}
		s.taskHookFailed(w, r, http.StatusUnauthorized, msg)
		return
	}
	first, err := s.TaskHooks.FirstTaskHookRequest(r.Context(), repo, sig, now, now.Add(-taskHookSeenFor))
	switch {
	case errors.Is(err, store.ErrTaskHookBusy):
		w.Header().Set("Retry-After", strconv.Itoa(int(taskHookWindow/time.Second)))
		writeErr(w, http.StatusTooManyRequests, msgTaskHookBusy)
		return
	case err != nil:
		s.Log.Warn("task webhook: saving the signature", "repo", repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, msgTaskHookDB)
		return
	case !first:
		writeErr(w, http.StatusConflict, msgTaskHookAgain)
		return
	}
	req, ok := decodeTaskHook(w, body, repo)
	if !ok {
		return
	}
	if req.Remove != nil {
		ref := strings.TrimSpace(*req.Remove)
		if err := b.Remove(r.Context(), repo, taskHookBy, ref); err != nil {
			s.taskHookWriteErr(w, r, repo, sig, err)
			return
		}
		writeJSON(w, http.StatusOK, apiOwnTask{Status: "removed", Ref: ref, Source: config.SourceBuiltin})
		return
	}
	in := req.write().input()
	res, err := b.Put(r.Context(), repo, taskHookBy, in)
	if err != nil {
		s.taskHookWriteErr(w, r, repo, sig, err)
		return
	}
	code := http.StatusOK
	if res.Did == route.TaskWasAdded {
		code = http.StatusCreated
	}
	writeJSON(w, code, s.ownTaskAnswer(r.Context(), b, repo, res.Ref, res.Did, in))
}

// taskHookWriteErr answers a change the list refused. When the answer
// says to send it again (the list's rate limit, or the database), the
// signature is forgotten first, so the same signed request sent again is
// acted on rather than answered 409: nothing was done with it. A refusal
// for good (a task that isn't valid, a ref that isn't there) keeps it.
func (s *Server) taskHookWriteErr(w http.ResponseWriter, r *http.Request, repo, sig string, err error) {
	if taskHookRetry(err) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		ferr := s.TaskHooks.ForgetTaskHookRequest(ctx, repo, sig)
		cancel()
		if ferr != nil {
			// Still marked as acted on: saying "send it again" would
			// be untrue, so say to sign it again instead.
			s.Log.Warn("task webhook: forgetting the signature", "repo", repo, "err", ferr)
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, msgTaskHookResign)
			return
		}
	}
	s.taskWriteErr(w, repo, err)
}

// taskHookRetry reports whether the list refused a change for a reason
// that goes away (its rate limit, or the database): one to send again.
func taskHookRetry(err error) bool {
	var te *route.TaskError
	if errors.As(err, &te) {
		return te.Code == route.TaskRate
	}
	return true
}

// decodeTaskHook reads a verified body: one JSON object, a task or a
// removal, for repo (a "repo" sent must be the address's). It answers the
// refusal itself; ok false then.
func decodeTaskHook(w http.ResponseWriter, body []byte, repo string) (req taskHookBody, ok bool) {
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	err := dec.Decode(&req)
	if err == nil && dec.More() {
		err = errors.New("more than one value")
	}
	if err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("Mergepace doesn't know the field %q. A task's fields are %s; to remove a task, send only remove.", plainField(field), taskFieldNames))
			return req, false
		}
		writeErr(w, http.StatusBadRequest, `The request body must be one JSON object: a task, for example {"title":"Fix the login page"}, or {"remove":"LIN-482"}.`)
		return req, false
	}
	if sent := strings.TrimSpace(req.Repo); sent != "" && !strings.EqualFold(sent, repo) {
		writeErr(w, http.StatusBadRequest, `"repo" isn't the repository in the address. Leave it out: the address says which repository.`)
		return req, false
	}
	if req.Remove != nil {
		if req.Ref != "" || req.write().sendsTask() {
			writeErr(w, http.StatusBadRequest, `Removing a task takes only "remove", the task's ref. Leave the other fields out.`)
			return req, false
		}
		if strings.TrimSpace(*req.Remove) == "" {
			writeErr(w, http.StatusBadRequest, `Send "remove": the ref of the task to remove, as you sent it or as Mergepace gave it back when the task was added.`)
			return req, false
		}
	}
	return req, true
}
