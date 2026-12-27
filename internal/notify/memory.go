package notify

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Memory is a Store in memory: for tests, and the behaviour the database
// store follows. It keeps the same limits.
type Memory struct {
	mu      sync.Mutex
	nextID  int64
	items   map[int64][]Item // person → newest first
	reads   map[int64]time.Time
	follows []Follow
	viewers map[string]Viewer // person|lower(repo)
}

var _ Store = (*Memory)(nil)

// NewMemory is an empty Memory.
func NewMemory() *Memory {
	return &Memory{items: map[int64][]Item{}, reads: map[int64]time.Time{}, viewers: map[string]Viewer{}}
}

func sameRepo(a, b string) bool { return strings.EqualFold(a, b) }

func (m *Memory) AddItems(_ context.Context, items []Item) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, it := range items {
		list := m.items[it.Person]
		if slices.ContainsFunc(list, func(o Item) bool { return o.Key == it.Key && sameRepo(o.Repo, it.Repo) }) {
			continue
		}
		if fam, _, ok := looserKey(KindSettingsLooser, it.Key); ok && it.Kind == KindSettingsLooser {
			// A new looser-change notice replaces the person's older
			// one for the same setting by the same maker (#3771).
			list = slices.DeleteFunc(list, func(o Item) bool {
				ofam, _, ook := looserKey(KindSettingsLooser, o.Key)
				return o.Kind == KindSettingsLooser && ook && ofam == fam && sameRepo(o.Repo, it.Repo) && !o.At.After(it.At)
			})
		}
		m.nextID++
		it.ID = m.nextID
		list = append(list, it)
		slices.SortStableFunc(list, func(a, b Item) int {
			if c := b.At.Compare(a.At); c != 0 {
				return c
			}
			return int(b.ID - a.ID)
		})
		if len(list) > MaxPerPerson {
			list = list[:MaxPerPerson]
		}
		m.items[it.Person] = list
		if slices.ContainsFunc(list, func(o Item) bool { return o.ID == it.ID }) {
			n++
		}
	}
	return n, nil
}

func (m *Memory) Items(_ context.Context, person int64, since time.Time, limit int) ([]Item, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Item
	for _, it := range m.items[person] {
		if len(out) >= limit {
			break
		}
		if !it.At.Before(since) {
			out = append(out, it)
		}
	}
	return out, nil
}

func (m *Memory) ReadUntil(_ context.Context, person int64) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads[person], nil
}

func (m *Memory) MarkRead(_ context.Context, person int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.After(m.reads[person]) {
		m.reads[person] = at
	}
	return nil
}

func (m *Memory) AddFollow(_ context.Context, f Follow, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	running := 0
	for i, o := range m.follows {
		if o.Person != f.Person || !o.Ends.After(now) {
			continue
		}
		if sameRepo(o.Repo, f.Repo) && o.PR == f.PR {
			m.follows[i].Ends, m.follows[i].Login = f.Ends, f.Login
			return nil
		}
		running++
	}
	if running >= MaxFollows {
		return ErrTooManyFollows
	}
	m.follows = slices.DeleteFunc(m.follows, func(o Follow) bool {
		return o.Person == f.Person && sameRepo(o.Repo, f.Repo) && o.PR == f.PR
	})
	m.follows = append(m.follows, f)
	return nil
}

func (m *Memory) EndFollow(_ context.Context, person int64, repo string, pr int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	before := len(m.follows)
	m.follows = slices.DeleteFunc(m.follows, func(o Follow) bool {
		return o.Person == person && sameRepo(o.Repo, repo) && o.PR == pr
	})
	return len(m.follows) < before, nil
}

func (m *Memory) EndFollows(_ context.Context, repo string, pr int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.follows = slices.DeleteFunc(m.follows, func(o Follow) bool { return sameRepo(o.Repo, repo) && o.PR == pr })
	return nil
}

func (m *Memory) Follows(_ context.Context, person int64, now time.Time) ([]Follow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Follow
	for _, f := range m.follows {
		if f.Person == person && f.Ends.After(now) {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b Follow) int { return b.Since.Compare(a.Since) })
	return out, nil
}

func (m *Memory) Followers(_ context.Context, repo string, pr int, now time.Time) ([]Follow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Follow
	for _, f := range m.follows {
		if sameRepo(f.Repo, repo) && (pr == 0 || f.PR == pr) && f.Ends.After(now) {
			out = append(out, f)
		}
	}
	return out, nil
}

func (m *Memory) FollowedRepos(_ context.Context, now time.Time) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, f := range m.follows {
		if k := strings.ToLower(f.Repo); f.Ends.After(now) && !seen[k] {
			seen[k] = true
			out = append(out, f.Repo)
		}
	}
	return out, nil
}

func viewerKey(person int64, repo string) string {
	return strconv.FormatInt(person, 10) + "|" + strings.ToLower(repo)
}

func (m *Memory) SeeRepo(_ context.Context, v Viewer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := viewerKey(v.Person, v.Repo)
	if v.First.IsZero() || v.First.After(v.Seen) {
		v.First = v.Seen
	}
	if old, ok := m.viewers[k]; ok {
		if old.First.Before(v.First) {
			v.First = old.First
		}
		if old.Seen.After(v.Seen) {
			v.Seen = old.Seen
		}
	}
	m.viewers[k] = v
	return nil
}

func (m *Memory) Viewers(_ context.Context, repo string, since time.Time) ([]Viewer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Viewer
	for _, v := range m.viewers {
		if sameRepo(v.Repo, repo) && !v.Seen.Before(since) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b Viewer) int { return b.Seen.Compare(a.Seen) })
	return out, nil
}

func (m *Memory) ViewedRepos(_ context.Context, since time.Time) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for _, v := range m.viewers {
		if k := strings.ToLower(v.Repo); !v.Seen.Before(since) && !seen[k] {
			seen[k] = true
			out = append(out, v.Repo)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (m *Memory) Clean(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for p, list := range m.items {
		list = slices.DeleteFunc(list, func(it Item) bool { return it.At.Before(now.Add(-KeepFor)) })
		if len(list) == 0 {
			delete(m.items, p)
		} else {
			m.items[p] = list
		}
	}
	m.follows = slices.DeleteFunc(m.follows, func(f Follow) bool { return !f.Ends.After(now) })
	for k, v := range m.viewers {
		if v.Seen.Before(now.Add(-SeenFor)) {
			delete(m.viewers, k)
		}
	}
	return nil
}
