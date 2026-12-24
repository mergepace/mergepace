package apperrors

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Webhook is Mergepace's own format, for any tool: a signed JSON body
// with the fields of webhookError, one error or a list of them. It is
// signed as the task webhook is: X-Mergepace-Timestamp, the Unix time in
// seconds, and X-Mergepace-Signature, "sha256=" and the hex HMAC-SHA256,
// under the connection's secret, of the timestamp, ".", and the raw body
// (sign.SignAt). A request signed more than Window from now is refused.
type Webhook struct{}

// WebhookName is the Webhook adapter's name.
const WebhookName = "error-webhook"

// Window is how far a request's signed time may be from now, before or
// after (the task webhook's).
const Window = 5 * time.Minute

// The signature headers.
const (
	SigHeader  = "X-Mergepace-Signature"
	TimeHeader = "X-Mergepace-Timestamp"
)

// Name is WebhookName.
func (Webhook) Name() string { return WebhookName }

// Spec says what the webhook is and what it keeps: one secret Mergepace
// makes and shows once.
func (Webhook) Spec() integration.Spec {
	return integration.Spec{
		Name:    WebhookName,
		Title:   "Signed webhook",
		Tagline: "Any error tool that can send a signed request",
		Area:    integration.AreaErrorTool,
		Docs:    "docs/errors.md",
		Secrets: []integration.SecretSpec{{
			Key:   SecretKey,
			Label: "Signing secret",
			Help:  "Your error tool signs each error with it. Mergepace makes it and shows it once.",
			Made:  true,
		}},
	}
}

// Test reads nothing: errors come to Mergepace. It says whether the
// connection has its secret.
func (Webhook) Test(_ context.Context, c integration.Connection) (string, error) {
	if c.Secrets[SecretKey] == "" {
		return "", errors.New("this connection has no signing secret: make one, then send errors signed with it")
	}
	return "Ready: errors signed with this secret are counted.", nil
}

// Headers says whether h has the two signature headers, each short.
func (Webhook) Headers(h http.Header) bool {
	sig, ts := h.Get(SigHeader), h.Get(TimeHeader)
	return strings.HasPrefix(sig, "sha256=") && len(sig) == len("sha256=")+64 && ts != "" && len(ts) <= 12
}

// errNotSigned is every way a signature fails.
var errNotSigned = errors.New("not signed with the connection's secret")

// Signed checks the signature over the timestamp and body.
func (Webhook) Signed(secret []byte, h http.Header, body []byte, now time.Time) (string, error) {
	sig := h.Get(SigHeader)
	if len(secret) == 0 || sign.VerifyAt(secret, body, sig, h.Get(TimeHeader), now, Window) != nil {
		return "", errNotSigned
	}
	return strings.ToLower(sig), nil
}

// webhookError is one error in the webhook's format. Only type is needed.
type webhookError struct {
	Type        string    `json:"type"`
	File        string    `json:"file"`
	Function    string    `json:"function"`
	Text        string    `json:"text"`
	Fatal       bool      `json:"fatal"`
	Version     string    `json:"version"`
	Environment string    `json:"environment"`
	Group       string    `json:"group"`
	People      int64     `json:"people"`
	Count       int64     `json:"count"`
	At          time.Time `json:"at"`
	URL         string    `json:"url"`
}

// ErrBadBody is Read's error for a body that isn't the format; its text
// says what to send.
type ErrBadBody struct{ Msg string }

func (e ErrBadBody) Error() string { return e.Msg }

// Read reads one error object or a list of them. Fields the format
// doesn't have are skipped, never kept.
func (Webhook) Read(body []byte) ([]Report, error) {
	body = bytes.TrimSpace(body)
	var list []webhookError
	var err error
	if len(body) > 0 && body[0] == '[' {
		err = decodeOne(body, &list)
	} else {
		var one webhookError
		err = decodeOne(body, &one)
		list = []webhookError{one}
	}
	if err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return nil, ErrBadBody{fmt.Sprintf("The field %q has the wrong kind of value. Send people and count as whole numbers, fatal as true or false, at as a time such as 2026-12-24T10:00:00Z, and the rest as text.", te.Field)}
		}
		return nil, ErrBadBody{`The body must be one JSON object, or a list of them, each with at least "type", for example {"type":"TypeError","file":"app/cart.js","function":"total"}.`}
	}
	if len(list) == 0 || len(list) > MaxPerRequest {
		return nil, ErrBadBody{fmt.Sprintf("Send 1 to %d errors in one request.", MaxPerRequest)}
	}
	out := make([]Report, 0, len(list))
	for _, e := range list {
		out = append(out, Report{Type: e.Type, File: e.File, Function: e.Function, Group: e.Group, Text: e.Text,
			Fatal: e.Fatal, Version: e.Version, Environment: e.Environment, People: e.People, Count: e.Count, At: e.At, URL: e.URL})
	}
	return out, nil
}

// decodeOne decodes exactly one JSON value from body into v.
func decodeOne(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one value")
	}
	return nil
}
