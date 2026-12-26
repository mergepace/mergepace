// Package alreadydonetest is an in-memory alreadydone.Store for tests,
// with the database's rules: one claim per task (any case), a verdict only
// on the pending claim it was read as, an end only through its time.
package alreadydonetest

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
)

// Mem is an alreadydone.Store in memory. Err, when set, fails every call.
type Mem struct {
	mu     sync.Mutex
	claims []alreadydone.Claim
	Err    error
}

var _ alreadydone.Store = (*Mem)(nil)

func same(a alreadydone.Claim, repo, task string) bool {
	return strings.EqualFold(a.Repo, repo) && strings.EqualFold(a.Task, task)
}

// SaveDoneClaim keeps c, replacing the claim on its task.
func (m *Mem) SaveDoneClaim(_ context.Context, c alreadydone.Claim) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	m.claims = slices.DeleteFunc(m.claims, func(o alreadydone.Claim) bool { return same(o, c.Repo, c.Task) })
	c.Proof = slices.Clone(c.Proof)
	m.claims = append(m.claims, c)
	return nil
}

// DoneClaims is repo's claims, the newest first.
func (m *Mem) DoneClaims(_ context.Context, repo string, most int) ([]alreadydone.Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return nil, m.Err
	}
	var out []alreadydone.Claim
	for i := len(m.claims) - 1; i >= 0 && len(out) < most; i-- {
		if strings.EqualFold(m.claims[i].Repo, repo) {
			c := m.claims[i]
			c.Proof = slices.Clone(c.Proof)
			out = append(out, c)
		}
	}
	return out, nil
}

// DecideDoneClaim saves c's verdict while its pending claim is saved.
func (m *Mem) DecideDoneClaim(_ context.Context, c alreadydone.Claim) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return false, m.Err
	}
	for i, o := range m.claims {
		if same(o, c.Repo, c.Task) && o.At.Equal(c.At) && o.State == alreadydone.Pending {
			m.claims[i] = c
			return true, nil
		}
	}
	return false, nil
}

// EndDoneClaim deletes the claim on task made at or before through.
func (m *Mem) EndDoneClaim(_ context.Context, repo, task string, through time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	m.claims = slices.DeleteFunc(m.claims, func(o alreadydone.Claim) bool { return same(o, repo, task) && !o.At.After(through) })
	return nil
}

// Put saves c as it is (a test's starting state).
func (m *Mem) Put(c alreadydone.Claim) { _ = m.SaveDoneClaim(context.Background(), c) }
