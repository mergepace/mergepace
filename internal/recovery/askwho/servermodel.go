package askwho

import (
	"context"

	"github.com/mergepace/mergepace/internal/model"
)

// ServerModel is a Asker for the one model the server's host set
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

// ChecksAMonth is the host's monthly number (ChecksAMonth).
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

// ChecksAMonth is the host's monthly number for the hosted model (0 with
// none, or a model that gives no number).
func ChecksAMonth(hosted Asker) int {
	if h, ok := hosted.(interface{ ChecksAMonth() int }); ok {
		return h.ChecksAMonth()
	}
	return 0
}
