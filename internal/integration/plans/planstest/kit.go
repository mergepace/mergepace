// Package planstest is the conformance kit every plan provider runs, and a
// fake provider for tests of what uses one.
package planstest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/sign"
)

// Signer is a provider whose tests can make a correctly signed request
// for a change.
type Signer interface {
	plans.Provider
	SignedRequest(c plans.Change) *http.Request
}

// Run checks p: its Spec, that Checkout and Portal give https addresses,
// that a signed event reads back as the change it carries, and that an
// unsigned or tampered one is refused without the request's signature in
// the error. An adapter whose Checkout or Portal calls its provider's API
// makes those calls through integration.Client and also runs
// integrationtest.Run on them.
func Run(t *testing.T, p Signer) {
	t.Helper()
	for _, problem := range Problems(p) {
		t.Error(problem)
	}
}

// Problems is what Run finds wrong with p, one line each; none when p
// conforms.
func Problems(p Signer) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if err := p.Spec().Check(); err != nil {
		add("Spec: %v", err)
	}
	if p.Spec().Area != plans.AreaPlans || p.Spec().Name != p.Name() {
		add("Spec area %q name %q; want %q and %q", p.Spec().Area, p.Spec().Name, plans.AreaPlans, p.Name())
	}
	ctx := context.Background()
	for _, l := range []struct {
		what string
		link func() (string, error)
	}{
		{"Checkout", func() (string, error) { return p.Checkout(ctx, "acme", "") }},
		{"Portal", func() (string, error) { return p.Portal(ctx, "acme") }},
	} {
		s, err := l.link()
		if err != nil {
			add("%s: %v", l.what, err)
		} else if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host == "" {
			add("%s = %q; want an https:// address (Settings › Plan sends people there)", l.what, s)
		}
	}
	want := plans.Change{EventID: "evt_kit", Org: "acme", Plan: plans.Plan{Name: "Pro", MergesPerMonth: 3000, HostedChecks: 1000, Paid: true}, At: time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)}
	got, err := p.Verify(p.SignedRequest(want))
	if err != nil || got.EventID != want.EventID || got.Org != want.Org || got.Plan != want.Plan || !got.At.Equal(want.At) {
		add("Verify(signed) = %+v, %v; want %+v", got, err, want)
	}
	r := p.SignedRequest(want)
	headers := r.Header.Clone()
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(bytes.Replace(body, []byte("acme"), []byte("evil"), 1)))
	if _, err := p.Verify(r); err == nil {
		add("Verify accepted a tampered body")
	} else if leaksHeader(err, headers) {
		add("Verify's refusal %q repeats a header of the request (a signature)", err)
	}
	r = p.SignedRequest(want)
	r.Header = http.Header{}
	if _, err := p.Verify(r); err == nil {
		add("Verify accepted an unsigned request")
	}
	return out
}

// leaksHeader says whether err's text holds one of h's values long enough
// to be a signature.
func leaksHeader(err error, h http.Header) bool {
	for _, vs := range h {
		for _, v := range vs {
			if len(v) >= 16 && strings.Contains(err.Error(), v) {
				return true
			}
		}
	}
	return false
}

// Fake is a provider for tests: its events are the change as JSON, signed
// with sign.Sign in the X-Signature header.
type Fake struct{ secret []byte }

// NewFake is a fake provider signing with secret.
func NewFake(secret string) *Fake { return &Fake{secret: []byte(secret)} }

// Name is "fake".
func (f *Fake) Name() string { return "fake" }

// Spec is the fake's.
func (f *Fake) Spec() integration.Spec {
	return integration.Spec{Name: "fake", Title: "Fake plans", Area: plans.AreaPlans, Docs: "docs/guide/how-to/plan-providers.md"}
}

// Checkout is a fixed test address.
func (f *Fake) Checkout(_ context.Context, org, plan string) (string, error) {
	return "https://plans.example/checkout?org=" + org + "&plan=" + plan, nil
}

// Portal is a fixed test address.
func (f *Fake) Portal(_ context.Context, org string) (string, error) {
	return "https://plans.example/portal?org=" + org, nil
}

type event struct {
	ID   string     `json:"id"`
	Org  string     `json:"org"`
	Plan plans.Plan `json:"plan"`
	At   time.Time  `json:"at"`
}

// Verify reads a signed event.
func (f *Fake) Verify(r *http.Request) (plans.Change, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil {
		return plans.Change{}, err
	}
	if !sign.Verify(f.secret, body, r.Header.Get("X-Signature")) {
		return plans.Change{}, errors.New("the event's signature doesn't match")
	}
	var e event
	if err := json.Unmarshal(body, &e); err != nil || e.ID == "" || e.Org == "" {
		return plans.Change{}, errors.New("the event isn't a plan change")
	}
	return plans.Change{EventID: e.ID, Org: e.Org, Plan: e.Plan, At: e.At}, nil
}

// SignedRequest is a webhook request carrying c, signed.
func (f *Fake) SignedRequest(c plans.Change) *http.Request {
	body, _ := json.Marshal(event{ID: c.EventID, Org: c.Org, Plan: c.Plan, At: c.At})
	r := httptest.NewRequest(http.MethodPost, "/hooks/plans/fake", bytes.NewReader(body))
	r.Header.Set("X-Signature", sign.Sign(f.secret, body))
	return r
}
