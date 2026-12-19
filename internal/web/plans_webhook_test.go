package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
)

type planApplies struct{ got []plans.Change }

func (a *planApplies) apply(_ context.Context, c plans.Change) (bool, error) {
	for _, g := range a.got {
		if g.EventID == c.EventID {
			return false, nil
		}
	}
	a.got = append(a.got, c)
	return true, nil
}

func TestPlansWebhookUnverified(t *testing.T) {
	t.Parallel()
	a := &planApplies{}
	h := plansWebhook(planstest.NewFake("whsec"), a.apply)
	r := httptest.NewRequest(http.MethodPost, "/hooks/plans/fake", strings.NewReader(`{"id":"e1","org":"acme","plan":{"name":"Pro"}}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || len(a.got) != 0 {
		t.Fatalf("unsigned event: status %d, saved %d; want 400 and nothing saved", w.Code, len(a.got))
	}
}

func TestPlansWebhookApplied(t *testing.T) {
	t.Parallel()
	a := &planApplies{}
	f := planstest.NewFake("whsec")
	h := plansWebhook(f, a.apply)
	at := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	for range 2 {
		r := f.SignedRequest(plans.Change{EventID: "e1", Org: "acme", Plan: plans.Plan{Name: "Pro", MergesPerMonth: 3000}, At: at})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("signed event: status %d, want 200", w.Code)
		}
	}
	if len(a.got) != 1 || a.got[0].Plan.MergesPerMonth != 3000 {
		t.Fatalf("applied %+v; want one Pro change", a.got)
	}
}

func TestPlansHookOffWithoutProvider(t *testing.T) {
	t.Parallel()
	s := &Server{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/hooks/plans/fake", strings.NewReader("{}"))
	r.SetPathValue("kind", "fake")
	s.plansHook(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("no provider: status %d, want 404", w.Code)
	}
}

type ignoringProvider struct{ *planstest.Fake }

func (ignoringProvider) Verify(*http.Request) (plans.Change, error) {
	return plans.Change{}, plans.ErrIgnored
}

// A verified event that changes no plan is answered 200, so the provider
// doesn't send it again, and saves nothing.
func TestPlansWebhookIgnored(t *testing.T) {
	t.Parallel()
	a := &planApplies{}
	h := plansWebhook(ignoringProvider{planstest.NewFake("whsec")}, a.apply)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/hooks/plans/fake", strings.NewReader("{}")))
	if w.Code != http.StatusOK || len(a.got) != 0 {
		t.Fatalf("ignored event: status %d, saved %d; want 200 and nothing", w.Code, len(a.got))
	}
}

// An oversized body is refused before any adapter reads it, and nothing is
// saved.
func TestPlansWebhookBodyLimit(t *testing.T) {
	t.Parallel()
	a := &planApplies{}
	f := planstest.NewFake("whsec")
	h := plansWebhook(f, a.apply)
	r := f.SignedRequest(plans.Change{EventID: "big", Org: strings.Repeat("a", maxPlanEventBytes+1), Plan: plans.Plan{Name: "Pro"}})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code < 400 || w.Code >= 500 || len(a.got) != 0 {
		t.Fatalf("oversized body: status %d, saved %d; want a 4xx and nothing saved", w.Code, len(a.got))
	}
}
