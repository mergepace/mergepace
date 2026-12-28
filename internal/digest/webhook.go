package digest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Name is the digest webhook's registered name.
const Name = "digest_webhook"

// The digest webhook's option and secret keys.
const (
	OptionURL  = "url"
	OptionAt   = "send_at"
	OptionZone = "time_zone"
	// OptionWeekly is "on" (the default) or "off": whether the Monday digest
	// carries "This week".
	OptionWeekly = "weekly_summary"
	SecretKey    = "signing_secret"
)

// SignatureHeader carries "sha256=" and the hex HMAC-SHA256 of the exact
// body, keyed with the signing secret: as the webhook launcher signs.
const SignatureHeader = "X-Mergepace-Signature"

// UserAgent names Mergepace on every send.
const UserAgent = "Mergepace-Digest/1 (+https://github.com/mergepace/mergepace)"

// maxBody is how much of an answer is read when Webhook makes its own
// client; the answer is never logged or kept.
const maxBody = 4 << 10

// Webhook sends a repository's digest once a day, as signed JSON, to an
// HTTPS address an admin gives: a notifier on the integrations base. The
// zero value is ready to use.
type Webhook struct {
	// Client makes the calls; when nil, one of its own (safehttp: public
	// addresses only, no redirects, time limits).
	Client *integration.Client
	// Now is the clock for sent_at; time.Now when nil.
	Now func() time.Time
}

var _ integration.Connectable = (*Webhook)(nil)

// Name returns "digest_webhook".
func (w *Webhook) Name() string { return Name }

// Spec describes the digest webhook: the address, the send time and time
// zone, and the signing secret Mergepace makes and shows once.
func (w *Webhook) Spec() integration.Spec {
	return integration.Spec{
		Name: Name, Title: "A daily message to a chat tool", Area: integration.AreaNotifier, Docs: "docs/digest.md",
		Options: []integration.Option{
			{Key: OptionURL, Label: "Send to", Kind: integration.OptionURL, Validate: CheckURL,
				Help: "The https:// address that gets the digest, e.g. a chat tool's incoming webhook."},
			{Key: OptionAt, Label: "Send at", Kind: integration.OptionChoice, Choices: Times, Default: DefaultAt,
				Help: "Once a day, at this time. Nothing is sent on a day when nothing happened and nothing is stuck."},
			{Key: OptionZone, Label: "Time zone", Kind: integration.OptionChoice, Choices: Zones, Default: DefaultZone},
			{Key: OptionWeekly, Label: "Weekly summary", Kind: integration.OptionChoice, Choices: []string{"on", "off"}, Default: "on",
				Help: "On Mondays, add \"This week\": the numbers against last week and the top 3 suggestions."},
		},
		Secrets: []integration.SecretSpec{{
			Key: SecretKey, Label: "Signing secret", Made: true,
			Help: "Mergepace makes it and shows it once; your receiver can check each message's " + SignatureHeader + " with it.",
		}},
	}
}

// CheckURL accepts an https:// address to a host name, a public IP
// address or one the server's operator allows (outbound.allow), without a
// user name, password or #part: integration.CheckPublicURLAs.
func CheckURL(raw string) error {
	return integration.CheckPublicURLAs(raw, integration.URLWords{Example: "https://example.com/digest"})
}

// message is what is sent: the digest, its text at the top for chat tools
// (most incoming webhooks show "text"), and when it was sent.
type message struct {
	Kind   string  `json:"kind"` // "digest", or "test" for Send a test
	Text   string  `json:"text"`
	SentAt string  `json:"sent_at"`
	Digest *Digest `json:"digest,omitempty"`
}

// Send posts d, signed, to the connection's address. Any 2xx is sent; the
// error says what failed in plain words, never the address's path or
// query, the secret or the answer's body.
func (w *Webhook) Send(ctx context.Context, c integration.Connection, d Digest) error {
	_, err := w.post(ctx, c, message{Kind: "digest", Text: d.Text(), Digest: &d})
	return err
}

// Test sends a test message, signed, and says how the address answered.
func (w *Webhook) Test(ctx context.Context, c integration.Connection) (string, error) {
	code, err := w.post(ctx, c, message{Kind: "test", Text: "Mergepace test message: the daily digest will be sent here."})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Sent a test message; the address answered %d.", code), nil
}

func (w *Webhook) post(ctx context.Context, c integration.Connection, m message) (int, error) {
	addr := c.Options[OptionURL]
	if err := CheckURL(addr); err != nil {
		return 0, errors.New("The digest's address can't be used: " + err.Error() + ". Change it under What reaches you in Settings.")
	}
	secret := c.Secrets[SecretKey]
	if secret == "" {
		return 0, errors.New("The digest has no signing secret. Save it again under What reaches you in Settings, and Mergepace makes one.")
	}
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	m.SentAt = now().UTC().Format(time.RFC3339)
	payload, err := json.Marshal(m)
	if err != nil {
		return 0, errors.New("Mergepace couldn't write the digest; this is a bug in Mergepace.")
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	header.Set("User-Agent", UserAgent)
	header.Set(SignatureHeader, sign.Sign([]byte(secret), payload))
	// Idempotent: a digest sent twice harms nothing (sent_at and the
	// digest's since and until tell them apart), so a failed try is tried
	// again as the client allows.
	resp, err := w.client().Do(ctx, integration.Request{Method: http.MethodPost, URL: addr, Header: header, Body: payload, Idempotent: true})
	if err != nil {
		return 0, err
	}
	switch code := resp.Status; {
	case code >= 200 && code < 300:
		return code, nil
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return code, fmt.Errorf("The digest's address answered %d: check that it accepts Mergepace's messages, and the signing secret if it checks it.", code)
	default:
		return code, fmt.Errorf("The digest's address answered %d.", code)
	}
}

func (w *Webhook) client() *integration.Client {
	if w.Client != nil {
		return w.Client
	}
	return &integration.Client{Name: Name, Title: "The digest's address", MaxBody: maxBody}
}

// WeeklyOn says whether a connection's options keep the weekly summary on:
// it is, unless set to "off".
func WeeklyOn(options map[string]string) bool {
	return options[OptionWeekly] != "off"
}
