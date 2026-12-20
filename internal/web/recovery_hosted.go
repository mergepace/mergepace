package web

import (
	"context"
	"strings"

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
	// PerMonth is the most checks a month each organization gets from the
	// host's model, set by the host (the plan), never by an organization's
	// settings. 0: none, so the rules' own words are used.
	PerMonth int
}

// ChecksAMonth is the host's monthly number (recoveryAsk).
func (m *ServerModel) ChecksAMonth() int { return m.PerMonth }

// Ask asks the server's model; repo and connection don't change the call.
func (m *ServerModel) Ask(ctx context.Context, _, _, system, user string) (string, error) {
	ans, err := m.Model.Ask(ctx, m.Config, system, user)
	return ans.Text, err
}

// Name is what people see it called.
func (m *ServerModel) Name(string) string {
	if m.Title != "" {
		return m.Title
	}
	return "the hosted model"
}

// hostChecks is the host's monthly number for the hosted model (0 with
// none, or a model that gives no number).
func (s *Server) hostChecks() int {
	if h, ok := s.Recovery.Hosted.(interface{ ChecksAMonth() int }); ok {
		return h.ChecksAMonth()
	}
	return 0
}

// noHostedChecks is why the hosted model isn't asked when the plan has no
// checks (a used-up month says so where the checks are counted).
const noHostedChecks = "this organization's plan doesn't include hosted model checks; add your own model key on Rules to have a model help"

// planUnread is why the hosted model isn't asked when the plan couldn't be
// read (fail closed).
const planUnread = "Mergepace couldn't read this organization's plan just now, so the hosted model isn't asked; add your own model key on Rules to have a model help"

// hostedChecksAMonth is how many checks a month repo's organization may
// make with the hosted model (#91): the server's setting (def) without a
// plan provider, or for an organization the server file makes unlimited;
// otherwise its saved plan's HostedChecks (no saved plan, or one that
// can't be read: 0, fail closed, and the rules still tell). why says so
// when it is 0.
func (s *Server) hostedChecksAMonth(ctx context.Context, repo string, def int) (int, string) {
	if s.Plans.Provider == nil || s.Plans.Store == nil {
		return def, ""
	}
	org := strings.ToLower(ownerOf(repo))
	if s.orgCaps().Unlimited(org) {
		return def, ""
	}
	p, has, err := s.Plans.Store.PlanOf(ctx, org)
	if err != nil {
		return 0, planUnread
	}
	if !has || p.HostedChecks <= 0 {
		return 0, noHostedChecks
	}
	return p.HostedChecks, ""
}
