package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

// maxPlanEventBytes is the largest plan event read: the body is cut here
// before any adapter reads it.
const maxPlanEventBytes = 1 << 16

// plansWebhook is POST /hooks/plans/{kind} for provider p (#91): it
// verifies the event first, then saves and applies it with apply. An
// unverified or unknown event is refused with 400 and changes nothing; a
// replay answers 200 (the provider stops retrying) and changes nothing.
func plansWebhook(p plans.Provider, apply func(context.Context, plans.Change) (bool, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxPlanEventBytes {
			http.Error(w, "This event is too large, so nothing changed.", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxPlanEventBytes)
		c, err := p.Verify(r)
		if errors.Is(err, plans.ErrIgnored) {
			w.WriteHeader(http.StatusOK)
			return
		}
		if err != nil {
			http.Error(w, "This event couldn't be verified, so nothing changed.", http.StatusBadRequest)
			return
		}
		if _, err := apply(r.Context(), c); err != nil {
			http.Error(w, "The plan change couldn't be saved. The provider will send it again.", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

// Plans is a shared server's plan provider (#91): nil Provider when none
// is named, and then nothing about plans appears.
type Plans struct {
	Provider plans.Provider
	Store    PlansStore
}

// PlansStore saves plan changes and reads an organization's plan.
type PlansStore interface {
	ApplyPlanChange(ctx context.Context, c plans.Change) (bool, error)
	PlanOf(ctx context.Context, org string) (plans.Plan, bool, error)
}

// PlanStandings is a PlansStore that also says where an account stands in
// its workspace's plan (#804: one plan per workspace): whose plan is in
// use and which other accounts pay too. Settings › Plan and Upgrade use
// it when the store has it.
type PlanStandings interface {
	PlanStanding(ctx context.Context, org string) (plans.Standing, error)
}

// planStanding is org's standing, from the store's PlanStandings or, for
// a store without it, from PlanOf alone (org's plan is its own).
func (p Plans) planStanding(ctx context.Context, org string) (plans.Standing, error) {
	if ps, ok := p.Store.(PlanStandings); ok {
		return ps.PlanStanding(ctx, org)
	}
	pl, has, err := p.Store.PlanOf(ctx, org)
	if err != nil || !has {
		return plans.Standing{}, err
	}
	return plans.Standing{Plan: pl, Has: true, From: org, Own: pl, OwnHas: true}, nil
}

// plansHook is the provider's webhook, or a 404 for any other kind.
func (s *Server) plansHook(w http.ResponseWriter, r *http.Request) {
	p := s.Plans.Provider
	if p == nil || s.Plans.Store == nil || r.PathValue("kind") != p.Name() {
		http.NotFound(w, r)
		return
	}
	plansWebhook(p, s.Plans.Store.ApplyPlanChange).ServeHTTP(w, r)
}
