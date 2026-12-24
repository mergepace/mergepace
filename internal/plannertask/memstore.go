package plannertask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/route"
)

// MemStore is route.PlannerTaskStore in memory, for tests, with the
// database's rules (store.DB's SavePlannerTask): only a planner start it
// was given, the same title and text answer the row saved first, other
// text is refused with the row that exists, and a start has at most 5
// rows. A server keeps the rows in its database; this is never one.
type MemStore struct {
	mu      sync.Mutex
	planner map[string]bool
	rows    []route.PlannerTask
	saves   int
}

// NewMemStore is an empty MemStore whose planner starts are starts.
func NewMemStore(starts ...string) *MemStore {
	m := &MemStore{planner: map[string]bool{}}
	for _, s := range starts {
		m.planner[s] = true
	}
	return m
}

// memPerStart is the most rows of one start, as the database keeps it.
const memPerStart = 5

// PlannerTasks reads the rows of refs.
func (m *MemStore) PlannerTasks(_ context.Context, _ string, refs []string) (map[string]route.PlannerTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]route.PlannerTask{}
	for _, r := range m.rows {
		if r.Ref != "" && slices.Contains(refs, r.Ref) {
			out[r.Ref] = r
		}
	}
	return out, nil
}

// SavePlannerTask saves a row before the task is written.
func (m *MemStore) SavePlannerTask(_ context.Context, _, start, title, key string, _ time.Time) (route.PlannerTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	if !m.planner[start] {
		return route.PlannerTask{}, route.ErrNotPlannerStart
	}
	n := 0
	for _, r := range m.rows {
		if r.Start != start {
			continue
		}
		n++
		if r.Title == strings.TrimSpace(title) {
			if r.Key == key {
				return r, nil
			}
			return r, route.ErrPlannerTitleTaken
		}
	}
	if n >= memPerStart {
		return route.PlannerTask{}, route.ErrPlannerTaskLimit
	}
	r := route.PlannerTask{Start: start, Role: "planner", Title: strings.TrimSpace(title), Key: key}
	m.rows = append(m.rows, r)
	return r, nil
}

// SetPlannerTaskRef saves the ref of a saved row.
func (m *MemStore) SetPlannerTaskRef(_ context.Context, _, start, title, ref string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.Start == start && r.Title == title && (r.Ref == "" || r.Ref == ref) {
			m.rows[i].Ref = ref
			return nil
		}
	}
	return errors.New("plannertask: no saved row to give that ref")
}

// EditPlannerTaskText saves newKey for ref while its row holds oldKey.
func (m *MemStore) EditPlannerTaskText(_ context.Context, _, ref, oldKey, newKey string, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.Ref == ref && r.Key == oldKey {
			m.rows[i].Key = newKey
			return true, nil
		}
	}
	return false, nil
}

// Add keeps r as if it had been saved: a write whose ref wasn't saved.
func (m *MemStore) Add(r route.PlannerTask) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, r)
}

// Rows are the rows kept, in the order saved.
func (m *MemStore) Rows() []route.PlannerTask {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rows)
}

// Saves counts the calls of SavePlannerTask.
func (m *MemStore) Saves() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.saves
}
