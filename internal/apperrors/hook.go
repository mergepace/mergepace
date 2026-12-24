package apperrors

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// Route is the address an error tool sends to: the tool's name and the
// repository.
const Route = "POST /api/v1/errors/{tool}/{owner}/{name}"

// SeenFor is how long a signature counted is kept: longer than a time
// signed ahead of now (by up to Window) stays accepted after it.
const SeenFor = 3 * Window

// readFor is how long reading one request's body may take.
const readFor = 10 * time.Second

// ErrBusy is Store.FirstRequest's answer when the connection's limit of
// requests in SeenFor is reached.
var ErrBusy = errors.New("apperrors: too many requests for the connection just now")

// Connected is a repository's connection to an error tool, opened for one
// request. It never prints or logs its secret.
type Connected struct {
	ID     string // the connection's ID: each connection has its own limit
	Secret string
}

// LogValue keeps the secret out of slog.
func (c Connected) LogValue() slog.Value { return slog.StringValue(c.ID) }

// String keeps the secret out of prints.
func (c Connected) String() string { return "apperrors.Connected{" + c.ID + ", secret hidden}" }

// Store keeps the requests already counted and the kinds of error.
type Store interface {
	// FirstRequest saves that a request to the connection key signed sig
	// arrived at at, and says whether it is the first with that
	// signature since expired. ErrBusy past the connection's limit.
	FirstRequest(ctx context.Context, key, sig string, at, expired time.Time) (bool, error)
	// ForgetRequest undoes FirstRequest, for a request that wasn't saved.
	ForgetRequest(ctx context.Context, key, sig string) error
	// SaveErrors counts reports, which count (Production), under repo's
	// kinds. kept is how many were counted; full how many weren't,
	// because repo has its most kinds and theirs is a new one.
	SaveErrors(ctx context.Context, repo string, reports []Report, now time.Time) (kept, full int, err error)
}

// Deps are what Hook needs from the server.
type Deps struct {
	Tools *integration.Registry[Tool]
	// Connection opens repo's connection to the tool named tool. found
	// is false when there is none, or it has no secret (revoked): such
	// an address answers as a wrong signature does.
	Connection func(ctx context.Context, repo, tool string) (c Connected, found bool, err error)
	// CantOpen says whether an error of Connection is that the secret
	// can't be opened with this server's key (secret.ErrCantOpen).
	CantOpen func(error) bool
	// Store is where errors are kept, read for each request (the
	// database is connected after the routes are made); nil without one.
	Store func() Store
	// Blocked says whether the address sent too many bad requests;
	// Failed counts one more and says whether it is still allowed.
	Blocked func(r *http.Request) (bool, time.Duration)
	Failed  func(r *http.Request) (bool, time.Duration)
	// Ready says whether the server can check signatures (it has its
	// key) and keep errors (its database): msg says what is missing.
	Ready func() (msg string, ok bool)
	Now   func() time.Time
	Log   func() *slog.Logger
	// The server's own helpers: is a name owner/name, an error answer, a
	// JSON answer, and a wait as a Retry-After value.
	ValidRepo  func(repo string) bool
	WriteErr   func(w http.ResponseWriter, code int, msg string)
	WriteJSON  func(w http.ResponseWriter, code int, v any)
	RetryAfter func(wait time.Duration) string
}

// The answers.
const (
	msgNotSigned = "The signature doesn't match, or the request was signed more than 5 minutes from now. Check the address and the connection's signing secret, and sign the timestamp, a dot, and the exact body just before sending."
	msgHeaders   = "Sign the request: send X-Mergepace-Timestamp (the Unix time in seconds) and X-Mergepace-Signature (sha256= and the hex HMAC-SHA256 of the timestamp, a dot, and the body, under the connection's signing secret)."
	msgTooMany   = "Too many requests with a bad signature from this address. Check the address and the secret, wait a minute, then try again."
	msgBusy      = "Too many errors for this connection in the last 15 minutes. Send several in one request, or wait a few minutes, then try again."
	msgTooBig    = "The request is larger than 64 KB, the most Mergepace reads. Send fewer errors in one request, or shorten their text."
	msgUnread    = "The request body couldn't be read. Send it again."
	msgCantOpen  = "This connection's signing secret can't be opened: the server's key changed since it was made. In Connections, make a new secret for it, then sign with the new one."
	msgNoDB      = "Errors are kept in the database. Whoever runs Mergepace must set DATABASE_URL and restart it."
	msgDB        = "Mergepace couldn't reach its database just now, so nothing was counted. In a minute, sign the request again with the current time and send it."
)

// Answer is what a request that was let in is answered.
type Answer struct {
	Status     string `json:"status"` // counted or already_counted
	Counted    int    `json:"counted"`
	NotCounted int    `json:"not_counted"`
	Message    string `json:"message"`
}

// Hook is the handler at Route. The order keeps a stranger from learning
// anything: the signature is checked before the body is read as JSON, and
// an address that isn't connected answers as a wrong signature does, both
// counted against the sender's address.
func Hook(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if blocked, wait := d.Blocked(r); blocked {
			tooMany(w, d, wait)
			return
		}
		failed := func(code int, msg string) {
			if ok, wait := d.Failed(r); !ok {
				tooMany(w, d, wait)
				return
			}
			d.WriteErr(w, code, msg)
		}
		tool, known := d.Tools.Lookup(r.PathValue("tool"))
		repo := r.PathValue("owner") + "/" + r.PathValue("name")
		if !known || !d.ValidRepo(repo) {
			failed(http.StatusUnauthorized, msgNotSigned)
			return
		}
		// What the server lacks says nothing about the repository.
		if msg, ok := d.Ready(); !ok || d.Store() == nil {
			if ok {
				msg = msgNoDB
			}
			d.WriteErr(w, http.StatusServiceUnavailable, msg)
			return
		}
		if !tool.Headers(r.Header) {
			failed(http.StatusUnauthorized, msgHeaders)
			return
		}
		body, ok := readBody(w, r, d)
		if !ok {
			return
		}
		conn, found, err := d.Connection(r.Context(), repo, tool.Name())
		switch {
		case err != nil && d.CantOpen(err):
			d.WriteErr(w, http.StatusServiceUnavailable, msgCantOpen)
			return
		case err != nil:
			d.Log().Warn("app errors: reading the connection", "repo", repo, "tool", tool.Name(), "err", err)
			w.Header().Set("Retry-After", "60")
			d.WriteErr(w, http.StatusServiceUnavailable, msgDB)
			return
		}
		now := d.Now()
		var sig string
		if found {
			sig, err = tool.Signed([]byte(conn.Secret), r.Header, body, now)
		}
		if !found || err != nil {
			failed(http.StatusUnauthorized, msgNotSigned)
			return
		}
		count(w, r, d, tool, conn, repo, sig, body, now)
	})
}

// count reads a signed body and counts its errors once.
func count(w http.ResponseWriter, r *http.Request, d Deps, tool Tool, conn Connected, repo, sig string, body []byte, now time.Time) {
	reports, err := tool.Read(body)
	if err != nil {
		var bad ErrBadBody
		if !errors.As(err, &bad) {
			bad.Msg = msgUnread
		}
		d.WriteErr(w, http.StatusBadRequest, bad.Msg)
		return
	}
	var keep []Report
	skipped := 0
	for _, rep := range reports {
		rep, ok := rep.tidy(now)
		switch {
		case !ok:
			d.WriteErr(w, http.StatusBadRequest, `Each error needs "type": the kind of error, for example TypeError. Nothing in this request was counted.`)
			return
		case !rep.Production():
			skipped++
		default:
			keep = append(keep, rep)
		}
	}
	st := d.Store()
	first, err := st.FirstRequest(r.Context(), conn.ID, sig, now, now.Add(-SeenFor))
	switch {
	case errors.Is(err, ErrBusy):
		w.Header().Set("Retry-After", strconv.Itoa(int(Window/time.Second)))
		d.WriteErr(w, http.StatusTooManyRequests, msgBusy)
		return
	case err != nil:
		d.Log().Warn("app errors: saving the signature", "repo", repo, "connection", conn, "err", err)
		w.Header().Set("Retry-After", "60")
		d.WriteErr(w, http.StatusServiceUnavailable, msgDB)
		return
	case !first:
		// A tool sending the same request again (no answer reached it):
		// counted already, so it needs nothing more.
		d.WriteJSON(w, http.StatusOK, Answer{Status: "already_counted", Message: "Mergepace already counted this exact request."})
		return
	}
	kept, full := 0, 0
	if len(keep) > 0 {
		kept, full, err = st.SaveErrors(r.Context(), repo, keep, now)
		if err != nil {
			d.Log().Warn("app errors: saving errors", "repo", repo, "connection", conn, "err", err)
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			ferr := st.ForgetRequest(ctx, conn.ID, sig)
			cancel()
			if ferr != nil {
				d.Log().Warn("app errors: forgetting the signature", "repo", repo, "connection", conn, "err", ferr)
			}
			w.Header().Set("Retry-After", "60")
			d.WriteErr(w, http.StatusServiceUnavailable, msgDB)
			return
		}
	}
	d.WriteJSON(w, http.StatusOK, answer(kept, skipped, full))
}

// answer says what was counted, and why the rest wasn't.
func answer(kept, skipped, full int) Answer {
	a := Answer{Status: "counted", Counted: kept, NotCounted: skipped + full}
	var why []string
	if skipped > 0 {
		why = append(why, strconv.Itoa(skipped)+" not from production: only errors from production, or from no environment named, count")
	}
	if full > 0 {
		why = append(why, strconv.Itoa(full)+" of a new kind: this repository has "+strconv.Itoa(MaxKinds)+" kinds of error already, the most kept, and the old ones go 400 days after they were last seen")
	}
	a.Message = "Counted " + strconv.Itoa(kept) + "."
	if len(why) > 0 {
		a.Message = "Counted " + strconv.Itoa(kept) + ". Not counted: " + strings.Join(why, "; ") + "."
	}
	return a
}

// readBody reads at most MaxBody bytes of r's body; it answers the
// refusal itself.
func readBody(w http.ResponseWriter, r *http.Request, d Deps) ([]byte, bool) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(readFor))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			d.WriteErr(w, http.StatusRequestEntityTooLarge, msgTooBig)
			return nil, false
		}
		d.WriteErr(w, http.StatusBadRequest, msgUnread)
		return nil, false
	}
	return body, true
}

// tooMany refuses an address that sent too many bad requests.
func tooMany(w http.ResponseWriter, d Deps, wait time.Duration) {
	w.Header().Set("Retry-After", d.RetryAfter(wait))
	w.Header().Set("Connection", "close")
	d.WriteErr(w, http.StatusTooManyRequests, msgTooMany)
}
