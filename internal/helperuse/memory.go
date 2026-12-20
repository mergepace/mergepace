package helperuse

import (
	"context"
	"sync"
	"time"
)

// Memory is Store in memory (the database's stand-in for tests), recording every call that changes a
// suggestion's state.
type Memory struct {
	mu      sync.Mutex
	next    int64
	rows    []Suggestion
	runs    map[string]time.Time
	decides int
	failRun error
}

func (m *Memory) SaveSuggestion(_ context.Context, s Suggestion, _ time.Time) (Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	s.ID = m.next
	m.rows = append(m.rows, s)
	return s, nil
}

func (m *Memory) Suggestions(_ context.Context, repo string, use Use, state State, limit int) ([]Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Suggestion
	for i := len(m.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if r := m.rows[i]; r.Repo == repo && r.Use == use && r.State == state {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *Memory) DecideSuggestion(_ context.Context, repo string, id int64, state State, by string, now time.Time) (Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decides++
	for i, r := range m.rows {
		if r.ID == id && r.Repo == repo && r.State == StateWaiting {
			r.State, r.DecidedBy, r.DecidedAt = state, by, now
			m.rows[i] = r
			return r, nil
		}
	}
	return Suggestion{}, ErrDecided
}

func (m *Memory) LastRun(_ context.Context, repo string, use Use) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.runs[repo+" "+string(use)]
	return at, ok, nil
}

func (m *Memory) MarkRun(_ context.Context, repo string, use Use, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRun != nil {
		return m.failRun
	}
	if m.runs == nil {
		m.runs = map[string]time.Time{}
	}
	m.runs[repo+" "+string(use)] = at
	return nil
}
