// Package webhook is the launcher kind that starts any agent: Mergepace
// POSTs a small JSON body, signed with the launcher's secret, to an HTTPS
// URL the person gives. A CI job, a GitHub Actions relay or a script then
// starts the agent. The receiver's side is described in
// docs/launchers/webhook.md.
//
// Design: docs/design/launch/README.md ("Two kinds in v1", item 2, and
// "Security").
package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/integration/sign"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Name is the kind's name on a launcher.
const Name = "webhook"

// SignatureHeader carries "sha256=" and the hex HMAC-SHA256 of the exact
// body, keyed with the launcher's secret.
const SignatureHeader = "X-Mergepace-Signature"

// UserAgent names Mergepace on every call.
const UserAgent = "Mergepace-Webhook/1 (+https://github.com/mergepace/mergepace)"

// maxBody is how much of an answer is read when the kind makes its own
// client (no Client set); a Client passed in reads up to its own MaxBody.
// The answer is never logged or kept.
const maxBody = 4 << 10

// defaultWait is how long a 429 without Retry-After backs the launcher off.
const defaultWait = time.Hour

// maxWait caps a Retry-After, so one answer can't park a launcher for days.
const maxWait = 24 * time.Hour

// Kind starts agents through a signed webhook. The zero value is ready to
// use.
type Kind struct {
	// Client makes the calls (the shared integration client); when nil,
	// one built on HTTP. A start is never sent twice: it isn't retried.
	Client *integration.Client
	// HTTP makes the calls when Client is nil; a default safehttp.Client
	// when nil. Tests set one that trusts their server.
	HTTP *safehttp.Client
	// Now is the clock for sent_at; time.Now when nil.
	Now func() time.Time
}

var _ launcher.Kind = (*Kind)(nil)

// Name returns "webhook".
func (k *Kind) Name() string { return Name }

// Spec describes the kind on the integrations base: the URL the person
// gives and the signing secret Mergepace makes and shows once.
func (k *Kind) Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "Webhook", Area: integration.AreaLauncher, Docs: "docs/launchers/webhook.md",
		Options: []integration.Option{{
			Key: "url", Label: "Address", Kind: integration.OptionURL,
			Help:     "The https:// address Mergepace sends the signed message to, e.g. https://example.com/start.",
			Validate: k.CheckURL,
		}},
		Secrets: []integration.SecretSpec{{
			Key: "signing_secret", Label: "Signing secret", Made: true,
			Help: "Mergepace makes it and shows it once; your receiver checks each message's " + SignatureHeader + " with it.",
		}},
		Steps: steps(),
	}
}

// steps returns the webhook's setup steps in "Add an agent: other ways"
// (docs/design/ui, "Layout (amendment, 2026-11-20)", and the AddAgentOther
// mockup): the address, the roles it starts, the signing secret shown
// once, then the test Mergepace runs by itself.
func steps() []integration.Step {
	return []integration.Step{
		{
			Title: "Address that starts an agent",
			Text:  "Private addresses are refused.",
			Fills: []string{"url"},
		},
		{
			Title: "It starts",
			Picks: []integration.PickKey{integration.PickRoles},
		},
		{
			Title:     "Signing secret (shown once)",
			Text:      "Shown when you save. Copy it now; it's never shown again. Mergepace signs every call with this secret.",
			ShowsOnce: "signing_secret",
		},
		{
			Title: "Test",
			Text:  "Mergepace sends one test start by itself once it's saved.",
			Test: &integration.TestTexts{
				Testing:    "Testing…",
				Connected:  "Connected",
				Failed:     "Test failed: your service refused the call",
				NoCallBack: "No call-back after 5 min: check that your service starts an agent with the text it's sent",
			},
		},
	}
}

// PastedSecret is false: Mergepace makes the signing secret and shows it
// once.
func (k *Kind) PastedSecret() bool { return false }

// HourlyLimit is 0: a webhook has no known limit (a 429 still backs off).
func (k *Kind) HourlyLimit() int { return 0 }

// CheckURL accepts an https:// URL to a host name or an IP address that is
// public or that the server's operator allows (integration.CheckPublicURLAs,
// as the calls check it), without a user name, password or #fragment, with
// a port from 1 to 65535 if it names one. A host that looks like an IP
// address written in a short or unusual form (127.1, 2130706433,
// 0x7f.0.0.1) is refused here, so the person sees it when saving rather
// than at the first start.
func (k *Kind) CheckURL(raw string) error {
	if err := integration.CheckPublicURLAs(raw, integration.URLWords{Address: "the URL", Example: "https://example.com/start", Sentence: true}); err != nil {
		return err
	}
	u, _ := url.Parse(raw) // CheckPublicURLAs read it
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return errors.New("The URL's port must be a number from 1 to 65535; check the part after the colon.")
		}
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err != nil && numericLooking(strings.ToLower(strings.TrimSuffix(host, "."))) {
		return errors.New("The URL's host looks like an IP address written in a short or unusual form; write it as four numbers (like 8.8.8.8) or use a host name.")
	}
	return nil
}

// numericLooking reports whether a host that isn't a valid IP address
// would still be read as one by some programs: its last label is all
// digits, or a whole label is a hex number (0x and hex digits only). A
// name such as 0xide.example.com is fine.
func numericLooking(h string) bool {
	labels := strings.Split(h, ".")
	last := labels[len(labels)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	for _, l := range labels {
		if hex, ok := strings.CutPrefix(l, "0x"); ok && strings.Trim(hex, "0123456789abcdef") == "" {
			return true
		}
	}
	return false
}

// body is what a webhook receives. The field order is the order on the
// wire.
type body struct {
	Repo    string `json:"repo"`
	Role    string `json:"role"`
	Reason  string `json:"reason"`
	StartID string `json:"start_id"`
	Task    string `json:"task,omitempty"`
	PR      int    `json:"pr,omitempty"`
	Tier    string `json:"tier,omitempty"`
	SentAt  string `json:"sent_at"`
}

// Sign returns the X-Mergepace-Signature value for payload: "sha256="
// and the hex HMAC-SHA256 of payload keyed with secret (sign.Sign).
func Sign(secret string, payload []byte) string {
	return sign.Sign([]byte(secret), payload)
}

// Start POSTs the signed body to the launcher's URL.
//
// Any 2xx is sent. 429 is limited, for Retry-After or one hour. No answer
// after the request was written (a timeout or a cut connection) is
// pending: the agent may have started. Anything else is failed, with the
// status code in Detail. A transport problem is also returned as err, and
// so is a 3xx (failed, wrapping safehttp.ErrRedirect: redirects are never
// followed); any other HTTP answer is not an error.
func (k *Kind) Start(ctx context.Context, l launcher.Launcher, secret string, req launcher.Request) (launcher.Outcome, error) {
	fail := func(detail string) (launcher.Outcome, error) {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: detail}, errors.New(detail)
	}
	if secret == "" {
		return fail("This connection has no signing secret; make a new one on the Agents tab.")
	}
	if err := k.CheckURL(l.URL); err != nil {
		return fail(err.Error())
	}
	if req.Repo == "" || req.StartID == "" || !req.Role.StartRole() {
		return fail("The start is missing its repository, role or start ID; this is a bug in Mergepace.")
	}
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	payload, err := json.Marshal(body{
		Repo:    req.Repo,
		Role:    string(req.Role),
		Reason:  launcher.CleanReason(req.Reason),
		StartID: req.StartID,
		Task:    req.Task,
		PR:      req.PR,
		Tier:    req.Tier,
		SentAt:  now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fail("Mergepace couldn't write the webhook body; this is a bug in Mergepace.")
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("User-Agent", UserAgent)
	header.Set(SignatureHeader, Sign(secret, payload))

	client := k.client()
	limit := attemptTimeout(client)
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < limit {
		limit = time.Until(dl)
	}
	// Not Idempotent: the start is sent at most once.
	resp, err := client.Do(ctx, integration.Request{Method: http.MethodPost, URL: l.URL, Header: header, Body: payload})
	if err != nil {
		var ie *integration.Error
		if errors.As(err, &ie) && ie.Sent && !errors.Is(err, safehttp.ErrRedirect) {
			detail := "The webhook didn't answer after the request was sent; the agent may have started."
			if ie.Timeout {
				detail = fmt.Sprintf("The webhook didn't answer within %s; the agent may have started.", inWords(limit))
			}
			return launcher.Outcome{Result: launcher.ResultPending, Detail: detail}, err
		}
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: err.Error()}, err
	}
	// Only the client's MaxBody of the answer is read (the rest is
	// dropped): 16 KB with the shared launcher client the server passes
	// in (cmd/mergepace/kinds.go), maxBody (4 KB) without one. The answer
	// is never logged or kept.

	code := resp.Status
	switch {
	case code >= 200 && code < 300:
		return launcher.Outcome{Result: launcher.ResultSent, Detail: fmt.Sprintf("The webhook answered %d.", code)}, nil
	case code == http.StatusTooManyRequests:
		wait := retryAfter(resp.Header, now())
		return launcher.Outcome{
			Result:     launcher.ResultLimited,
			RetryAfter: wait,
			Detail:     fmt.Sprintf("The webhook answered 429 (too many starts); Mergepace waits %s before starting through it again.", inWords(wait)),
		}, nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: fmt.Sprintf("The webhook answered %d: check that it uses the signing secret Mergepace made for this connection.", code)}, nil
	default:
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: launcher.RefusedLine("The webhook", code, resp.Body)}, nil
	}
}

// client is the integration client calls go through.
func (k *Kind) client() *integration.Client {
	if k.Client != nil {
		return k.Client
	}
	return &integration.Client{Name: Name, Title: "The webhook", HTTP: k.HTTP, MaxBody: maxBody}
}

// attemptTimeout is the time limit of one call through c.
func attemptTimeout(c *integration.Client) time.Duration {
	if c.HTTP != nil && c.HTTP.Timeout > 0 {
		return c.HTTP.Timeout
	}
	return safehttp.DefaultTimeout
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
