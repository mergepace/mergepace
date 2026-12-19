package web

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/model"
)

// ServerModel is a RecoveryAsker for the one model the server's host set
// (the hosted service's model): a model adapter and its connection, read
// from the server's settings at start. Its key is the host's, never an
// organization's, and is never shown.
type ServerModel struct {
	Model  model.Model
	Config model.Config
	// Title is what people see it called; "the hosted model" when empty.
	Title string
	// InPerMTok and OutPerMTok are what the host pays, in cents per
	// million tokens read and written; with both 0 nothing is metered.
	InPerMTok, OutPerMTok int64
	// Spend saves each organization's use (nil: not saved).
	Spend ModelSpend
	// Now is the clock (nil: time.Now).
	Now func() time.Time
}

// ModelSpend saves and reads each organization's hosted model use a month,
// in cents (store.DB).
type ModelSpend interface {
	AddModelSpend(ctx context.Context, org string, at time.Time, cents int64) error
	ModelSpend(ctx context.Context, org string, at time.Time) (int64, error)
}

// metered says whether m counts what its answers cost.
func (m *ServerModel) metered() bool {
	return m != nil && m.Spend != nil && (m.InPerMTok > 0 || m.OutPerMTok > 0)
}

func (m *ServerModel) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Ask asks the server's model and, when metered, adds what the answer cost
// to repo's organization.
func (m *ServerModel) Ask(ctx context.Context, repo, _, system, user string) (string, error) {
	ans, err := m.Model.Ask(ctx, m.Config, system, user)
	if m.metered() {
		if c := model.Cents(ans.Usage, m.InPerMTok, m.OutPerMTok); c > 0 {
			_ = m.Spend.AddModelSpend(ctx, strings.ToLower(ownerOf(repo)), m.now(), c)
		}
	}
	return ans.Text, err
}

// Name is what people see it called.
func (m *ServerModel) Name(string) string {
	if m.Title != "" {
		return m.Title
	}
	return "the hosted model"
}

// creditUsedUp is why the hosted model isn't asked once a plan's included
// use is spent.
const creditUsedUp = "this month's hosted model use is used up; add your own model key on Rules to keep a model helping"

// hostedCreditLeft says whether repo's organization may use the hosted
// model now (#91): always without a plan provider or metering; with them,
// only while this month's use is under its plan's included cents (no saved
// plan: none, so rules only). Anything that can't be read is no (fail
// closed: the rules still tell).
func (s *Server) hostedCreditLeft(ctx context.Context, repo string) (bool, string) {
	m, ok := s.Recovery.Hosted.(*ServerModel)
	if !ok || !m.metered() || s.Plans.Provider == nil || s.Plans.Store == nil {
		return true, ""
	}
	org := strings.ToLower(ownerOf(repo))
	if s.orgCaps().Unlimited(org) {
		return true, "" // the server file's unlimited: no plan, no limit
	}
	p, has, err := s.Plans.Store.PlanOf(ctx, org)
	if err != nil || !has || p.CreditCents <= 0 {
		return false, creditUsedUp
	}
	spent, err := m.Spend.ModelSpend(ctx, org, s.Now())
	if err != nil || spent >= int64(p.CreditCents) {
		return false, creditUsedUp
	}
	return true, ""
}
