// Package sentry is the error tool adapter for Sentry's issue alerts
// (docs/design/errors/README.md, "Error tools"). Sentry posts an alert's
// event to Mergepace's address, signed over the raw body with the
// integration's client secret, in Sentry-Hook-Signature.
//
// Only the fields of apperrors.Report are read. What Sentry sends about
// people and requests (user, request, contexts, breadcrumbs, local
// variables) has no field here, so it is never decoded, kept or logged.
// Sentry lists a stack's frames oldest call first, so the place an error
// happened is the last frame, taken from the app's own code when it can be.
package sentry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Name is the adapter's name.
const Name = "sentry"

// The headers Sentry sends. Its signature is the plain hex HMAC-SHA256 of
// the body, without a prefix or a time.
const (
	SigHeader      = "Sentry-Hook-Signature"
	ResourceHeader = "Sentry-Hook-Resource"
)

// Sentry is the adapter.
type Sentry struct{}

// Name is Name.
func (Sentry) Name() string { return Name }

// Spec says what Sentry keeps: the client secret the person pastes.
func (Sentry) Spec() integration.Spec {
	return integration.Spec{
		Name:    Name,
		Title:   "Sentry",
		Tagline: "Errors from Sentry issue alerts",
		Area:    integration.AreaErrorTool,
		Docs:    "docs/errors.md",
		Secrets: []integration.SecretSpec{{
			Key:   apperrors.SecretKey,
			Label: "Client secret",
			Help:  "In Sentry, Settings › Developer Settings › your internal integration › Client Secret.",
		}},
	}
}

// Test reads nothing: Sentry sends to Mergepace. It says whether the
// connection has its secret.
func (Sentry) Test(_ context.Context, c integration.Connection) (string, error) {
	if c.Secrets[apperrors.SecretKey] == "" {
		return "", errors.New("this connection has no client secret: paste the Client Secret of your Sentry integration, then send a test alert")
	}
	return "Ready: alerts signed with this client secret are counted.", nil
}

// Headers says whether h has a signature of 64 hex digits and that the
// request is an alert's event.
func (Sentry) Headers(h http.Header) bool {
	sig := h.Get(SigHeader)
	if len(sig) != 64 {
		return false
	}
	for _, c := range strings.ToLower(sig) {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return h.Get(ResourceHeader) == "event_alert"
}

var errNotSigned = errors.New("not signed with the connection's secret")

// The span around now an alert's own time (data.event.datetime) must fall
// in. The hook remembers a counted signature for apperrors.SeenFor, so an
// alert sent again is refused here once the hook has forgotten it.
const (
	maxAge   = 2 * apperrors.Window
	maxAhead = apperrors.Window
)

// Signed checks the signature over the raw body. Sentry signs no time in a
// header, so a sent-again request has the same signature: the hook counts
// each once while it remembers it, and the event's time in the signed body
// must be near now, so an old alert can't be sent again later. A body
// whose time is missing or can't be read is refused.
func (Sentry) Signed(secret []byte, h http.Header, body []byte, now time.Time) (string, error) {
	sig := strings.ToLower(h.Get(SigHeader))
	if len(secret) == 0 || !sign.Verify(secret, body, sign.Prefix+sig) {
		return "", errNotSigned
	}
	var p struct {
		Data struct {
			Event struct {
				Datetime string `json:"datetime"`
			} `json:"event"`
		} `json:"data"`
	}
	if json.Unmarshal(bytes.TrimSpace(body), &p) != nil {
		return "", errNotSigned
	}
	at, err := time.Parse(time.RFC3339Nano, p.Data.Event.Datetime)
	if err != nil || at.Before(now.Add(-maxAge)) || at.After(now.Add(maxAhead)) {
		return "", errNotSigned
	}
	return sig, nil
}

// payload is the part of an alert Mergepace reads.
type payload struct {
	Data struct {
		Event *event `json:"event"`
		Issue *issue `json:"issue"`
	} `json:"data"`
}

type event struct {
	IssueID     string     `json:"issue_id"`
	Title       string     `json:"title"`
	Message     string     `json:"message"`
	Level       string     `json:"level"`
	Environment string     `json:"environment"`
	Release     string     `json:"release"`
	WebURL      string     `json:"web_url"`
	Datetime    string     `json:"datetime"`
	Tags        [][]string `json:"tags"`
	Metadata    struct {
		Type     string `json:"type"`
		Value    string `json:"value"`
		Filename string `json:"filename"`
		Function string `json:"function"`
	} `json:"metadata"`
	Exception struct {
		Values []struct {
			Type       string `json:"type"`
			Value      string `json:"value"`
			Stacktrace struct {
				Frames []frame `json:"frames"`
			} `json:"stacktrace"`
		} `json:"values"`
	} `json:"exception"`
}

type frame struct {
	Filename string `json:"filename"`
	AbsPath  string `json:"abs_path"`
	Function string `json:"function"`
	InApp    bool   `json:"in_app"`
}

// issue is the alert's issue, when Sentry sends one: its totals.
type issue struct {
	ID        json.Number `json:"id"`
	Count     json.Number `json:"count"`
	UserCount json.Number `json:"userCount"`
	Level     string      `json:"level"`
}

// Read reads an alert into one Report.
func (Sentry) Read(body []byte) ([]apperrors.Report, error) {
	var p payload
	if err := json.NewDecoder(bytes.NewReader(bytes.TrimSpace(body))).Decode(&p); err != nil || p.Data.Event == nil {
		return nil, apperrors.ErrBadBody{Msg: `This isn't a Sentry issue alert. In Sentry, add your Mergepace address as the integration's webhook, turn on "Alert Rule Action", and send alerts from an issue alert rule.`}
	}
	e := p.Data.Event
	r := apperrors.Report{Text: e.Message, Version: e.Release, Environment: e.Environment, URL: e.WebURL, Count: 1,
		Group: e.IssueID, Type: e.Metadata.Type, File: e.Metadata.Filename, Function: e.Metadata.Function,
		Fatal: e.Level == "fatal"}
	if len(e.Exception.Values) > 0 {
		// The last value is the one that was thrown; its last frame is where.
		v := e.Exception.Values[len(e.Exception.Values)-1]
		r.Type = first(v.Type, r.Type)
		r.Text = first(v.Value, r.Text)
		if f, ok := lastFrame(v.Stacktrace.Frames); ok {
			r.File, r.Function = first(f.Filename, f.AbsPath), f.Function
		}
	}
	r.Text = first(r.Text, e.Title)
	r.Type = first(r.Type, "Error")
	for _, t := range e.Tags {
		if len(t) != 2 {
			continue
		}
		switch t[0] {
		case "environment":
			r.Environment = first(r.Environment, t[1])
		case "release":
			r.Version = first(r.Version, t[1])
		}
	}
	if t, err := time.Parse(time.RFC3339, e.Datetime); err == nil {
		r.At = t
	}
	if i := p.Data.Issue; i != nil {
		r.Fatal = r.Fatal || i.Level == "fatal"
		r.Group = first(r.Group, i.ID.String())
		if n, err := strconv.ParseInt(i.Count.String(), 10, 64); err == nil && n > 1 {
			r.Count = n
		}
		if n, err := strconv.ParseInt(i.UserCount.String(), 10, 64); err == nil && n > 0 {
			r.People = n
		}
	}
	return []apperrors.Report{r}, nil
}

// lastFrame is where the error happened: Sentry lists frames oldest call
// first, so the newest is the last, preferring the app's own code.
func lastFrame(frames []frame) (frame, bool) {
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].InApp {
			return frames[i], true
		}
	}
	if len(frames) > 0 {
		return frames[len(frames)-1], true
	}
	return frame{}, false
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
