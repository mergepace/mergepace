// Package claudecode is the launcher kind that starts a Claude Code
// scheduled task through its API trigger: Mergepace POSTs to the trigger's
// Fire URL with the token the person pasted. It is a vendor adapter:
// nothing outside this package names Claude Code. Setting one up is
// described in docs/launchers/claude-code.md.
//
// Design: docs/design/launch/README.md ("Two kinds in v1", item 1, and
// "Security").
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Name is the kind's name on a launcher.
const Name = "claude_code_task"

// The headers the trigger API asks for, besides the token.
const (
	BetaHeader   = "experimental-cc-routine-2026-04-01"
	VersionValue = "2023-06-01"
)

// UserAgent names Mergepace on every call.
const UserAgent = "Mergepace-Launcher/1 (+https://github.com/mergepace/mergepace)"

// hourlyLimit is the platform's limit per scheduled task, shared with
// "Run now". The account's own limit (100 an hour) can't be seen from
// here; a 429 backs the launcher off instead.
const hourlyLimit = 30

// maxBody is how much of an answer is read. It is never logged or kept.
const maxBody = 16 << 10

// defaultWait is how long a 429 without Retry-After backs the launcher off.
const defaultWait = time.Hour

// maxWait caps a Retry-After, so one answer can't park a launcher for days.
const maxWait = 24 * time.Hour

// urlHelp is the one message for a Fire URL that doesn't match.
const urlHelp = "Paste the Fire URL from the task's API trigger on claude.ai. It starts with https://api.anthropic.com/v1/claude_code/routines/."

// fireURL is the only URL shape accepted: no port, no query, no fragment,
// nothing before or after.
var fireURL = regexp.MustCompile(`^https://api\.anthropic\.com/v1/claude_code/routines/trig_[A-Za-z0-9_-]{1,100}/fire$`)

// runID is what a session ID may look like to be recorded.
var runID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// Kind starts Claude Code scheduled tasks. The zero value is ready to use.
type Kind struct {
	// Client makes the calls (the shared integration client); when nil,
	// one built on HTTP. A fire is never sent twice: it isn't retried.
	Client *integration.Client
	// HTTP makes the calls when Client is nil; a default safehttp.Client
	// when nil. Tests set one that trusts their server.
	HTTP *safehttp.Client
	// Now is the clock for Retry-After dates; time.Now when nil.
	Now func() time.Time
	// BaseURL is for tests only: when set (e.g. https://example.com:8443),
	// the call goes there instead of https://api.anthropic.com, with the
	// same path. CheckURL still refuses anything but the Anthropic pattern.
	// Production code never sets it.
	BaseURL string
}

var (
	_ launcher.Kind        = (*Kind)(nil)
	_ launcher.StillRunner = (*Kind)(nil)
	_ launcher.HowItRunner = (*Kind)(nil)
	_ launcher.AgentKind   = (*Kind)(nil)
)

// Name returns "claude_code_task".
func (k *Kind) Name() string { return Name }

// Agent is the one agent this kind starts (launcher.AgentKind).
func (k *Kind) Agent() string { return "claude" }

// Provider is the one AI provider whose models this kind's agent runs
// (launcher.ProviderKind): its connections of one login share that
// account's credits.
func (k *Kind) Provider() string { return "anthropic" }

// Spec describes the kind on the integrations base: the task's Fire URL
// and the token the person pastes.
func (k *Kind) Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Claude Code routine", Tagline: "Claude Code in the cloud", Area: integration.AreaLauncher, Docs: "docs/launchers/claude-code.md",
		Options: []integration.Option{{
			Key: "url", Label: "Fire URL", Kind: integration.OptionURL, Help: urlHelp, Validate: k.CheckURL,
		}},
		Secrets: []integration.SecretSpec{{
			Key: "token", Label: "Token",
			Help: "The token claude.ai shows once when you create the task with an API trigger, or press Generate token on that trigger.",
		}},
		InstructionFiles: []string{"CLAUDE.md"},
		Steps:            steps(),
	}
}

// steps returns the 4 setup steps of "Add an agent" for this kind
// (docs/design/ui, "Layout (amendment, 2026-11-20)", and the AddAgent
// mockup): the connector, one routine made with the copied prompt (one
// act a line, in the order of claude.ai's own help page for creating one,
// checked 2027-01-02), its Fire URL and token pasted,
// then Save and test.
func steps() []integration.Step {
	return []integration.Step{
		{
			Title:  "The Mergepace connector",
			Text:   "Add it on claude.ai once, so the routine can ask Mergepace for its tasks. On claude.ai: Settings, Connectors, Add custom connector, then paste this address.",
			Status: integration.StatusConnector,
			Copy:   integration.CopyConnectorAddress,
			Open:   &integration.Link{Label: "Open claude.ai connectors", URL: "https://claude.ai/settings/connectors"},
		},
		{
			Title:     "Make one routine on claude.ai",
			Text:      "One routine starts every role.",
			Copy:      integration.CopyPrompt,
			CopyLabel: "Copy the prompt",
			Open:      &integration.Link{Label: "Open claude.ai routines", URL: "https://claude.ai/code/routines"},
			Acts: []string{
				"Press New task and paste the prompt.",
				"Trigger: pick API.",
				"Repository: pick {repo}. Without it the runs can't work.",
				"Connectors, under Advanced settings: keep only Mergepace.",
				"Press Create. Copy the token now. claude.ai shows it once. If you lose it, press Regenerate on the API trigger and paste the new one here.",
				"Open the menu next to its name, press Edit, and copy the Fire URL from the API trigger.",
			},
		},
		{
			Title: "Paste its Fire URL and token",
			Fills: []string{"url", "token"},
			Picks: []integration.PickKey{integration.PickRunsAs, integration.PickRoles, integration.PickTier},
		},
		{
			Title: "Save and test",
			Test: &integration.TestTexts{
				Testing:    "Testing…",
				Connected:  "Connected",
				Failed:     "Test failed: Claude Code refused the Fire URL or token",
				NoCallBack: "No call-back after 5 min: check the prompt and the connector",
			},
		},
	}
}

// NoCodeFix says where the routine gets its repository
// (launcher.NoCodeFixer).
func (k *Kind) NoCodeFix() string {
	return "on claude.ai, open the routine, press Edit, pick this repository under Repository and press Save changes."
}

// StillRuns says what a paused launcher of this kind leaves running: the
// task's own schedule, if the person gave it one.
func (k *Kind) StillRuns() string {
	return "A scheduled task you made yourself still wakes up and uses your plan; pause it in Claude Code too."
}

// HowItRuns is "Claude Code, cloud": a scheduled task runs in Claude
// Code's cloud sessions.
func (k *Kind) HowItRuns() string { return "Claude Code, cloud" }

// Routine is true: this kind starts the one routine the Agents page leads
// with (its prompt is the setup line, for every role), so the page shows
// this kind's Spec (Fire URL and Token) as the form to connect it.
func (k *Kind) Routine() bool { return true }

// PastedSecret is true: the person pastes the trigger's token.
func (k *Kind) PastedSecret() bool { return true }

// HourlyLimit is 30: the platform's limit per scheduled task.
func (k *Kind) HourlyLimit() int { return hourlyLimit }

// CheckURL accepts exactly
// https://api.anthropic.com/v1/claude_code/routines/<trigger ID>/fire, where
// the trigger ID is trig_ followed by letters, digits, _ or -. Anything
// else (another host, http, a port, a query, a #part, extra path) is
// refused.
func (k *Kind) CheckURL(raw string) error {
	if !fireURL.MatchString(raw) {
		return errors.New(urlHelp)
	}
	return nil
}

// body is what the trigger receives.
type body struct {
	Text string `json:"text"`
}

// Start fires the scheduled task once.
//
// Any 2xx is sent, with RunID from the answer's claude_code_session_id.
// 429 is limited, for Retry-After or one hour. 401 and 403 are failed: the
// token was refused. No answer after the request was written (a timeout
// or a cut connection) is pending: the run may have started. Anything else
// is failed, with the status code in Detail. A transport problem is also
// returned as err, and so is a 3xx (failed, wrapping safehttp.ErrRedirect:
// redirects are never followed); any other HTTP answer is not an error.
// The answer's body is never logged or put in Detail.
func (k *Kind) Start(ctx context.Context, l launcher.Launcher, secret string, req launcher.Request) (launcher.Outcome, error) {
	fail := func(detail string) (launcher.Outcome, error) {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: detail}, errors.New(detail)
	}
	if secret == "" {
		return fail("The connection has no token: paste the token from the task's API trigger on claude.ai.")
	}
	if strings.IndexFunc(secret, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fail("The token contains a space, line break or other invisible character; paste it again on one line.")
	}
	if err := k.CheckURL(l.URL); err != nil {
		return fail(err.Error())
	}
	if req.StartID == "" {
		return fail("The start is missing its start ID; this is a bug in Mergepace.")
	}
	target := l.URL
	if k.BaseURL != "" {
		target = strings.TrimRight(k.BaseURL, "/") + strings.TrimPrefix(l.URL, "https://api.anthropic.com")
	}
	payload, err := json.Marshal(body{Text: fireText(req)})
	if err != nil {
		return fail("Mergepace couldn't write the fire text; this is a bug in Mergepace.")
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+secret)
	header.Set("anthropic-beta", BetaHeader)
	header.Set("anthropic-version", VersionValue)
	header.Set("Content-Type", "application/json")
	header.Set("User-Agent", UserAgent)

	client := k.client()
	limit := safehttp.DefaultTimeout
	if client.HTTP != nil && client.HTTP.Timeout > 0 {
		limit = client.HTTP.Timeout
	}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < limit {
		limit = time.Until(dl)
	}
	// Not Idempotent: the fire is sent at most once.
	resp, err := client.Do(ctx, integration.Request{Method: http.MethodPost, URL: target, Header: header, Body: payload})
	if err != nil {
		var ie *integration.Error
		if errors.As(err, &ie) && ie.Sent && !errors.Is(err, safehttp.ErrRedirect) {
			detail := "Claude Code didn't answer after the request was sent; the task may have started."
			if ie.Timeout {
				detail = fmt.Sprintf("Claude Code didn't answer within %s; the task may have started.", inWords(limit))
			}
			return launcher.Outcome{Result: launcher.ResultPending, Detail: detail}, err
		}
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: err.Error()}, err
	}
	// Only the first 16 KB of the answer are read, for the session ID; it
	// is never logged or kept.
	raw := resp.Body
	if len(raw) > maxBody {
		raw = raw[:maxBody]
	}

	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	code := resp.Status
	switch {
	case code >= 200 && code < 300:
		return launcher.Outcome{Result: launcher.ResultSent, RunID: sessionID(raw), Detail: fmt.Sprintf("Claude Code answered %d: the task started.", code)}, nil
	case code == http.StatusTooManyRequests:
		wait := retryAfter(resp.Header, now())
		return launcher.Outcome{
			Result:     launcher.ResultLimited,
			RetryAfter: wait,
			Detail:     fmt.Sprintf("Claude Code answered 429 (too many starts this hour); Mergepace waits %s before starting this task again.", inWords(wait)),
		}, nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: "The token was refused; it may have been regenerated on claude.ai. Paste the new one."}, nil
	default:
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: launcher.RefusedLine("Claude Code", code, raw)}, nil
	}
}

// fireText is the reason, cleaned, followed by the start ID.
func fireText(req launcher.Request) string {
	end := "Start ID: " + req.StartID + "."
	if r := launcher.CleanReason(req.Reason); r != "" {
		return r + " " + end
	}
	return end
}

// sessionID reads claude_code_session_id from a fire answer; empty when
// the answer has none or it doesn't look like an ID.
func sessionID(raw []byte) string {
	var out struct {
		SessionID string `json:"claude_code_session_id"`
	}
	if json.Unmarshal(raw, &out) != nil || !runID.MatchString(out.SessionID) {
		return ""
	}
	return out.SessionID
}

// client is the integration client calls go through.
func (k *Kind) client() *integration.Client {
	if k.Client != nil {
		return k.Client
	}
	return &integration.Client{Name: Name, Title: "Claude Code", HTTP: k.HTTP, MaxBody: maxBody}
}

// inWords writes a duration the way a person would (integration.InWords).
func inWords(d time.Duration) string { return integration.InWords(d) }

// retryAfter is how long a 429 backs the launcher off: what the answer
// asks for (integration.RetryAfter: Retry-After or the rate-limit
// headers), else one hour; at most a day.
func retryAfter(h http.Header, now time.Time) time.Duration {
	if d, ok := integration.RetryAfter(h, now); ok {
		return min(d, maxWait)
	}
	return defaultWait
}
