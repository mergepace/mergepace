package route

// Tasks joined into a new one (#34; docs/design/stats/README.md, "Rule
// 26's \"Make one task\" confirm step"). A person who pressed "Make the
// task" on the Report joined several tasks into one; the old ones
// Mergepace couldn't close where they are kept (an issue it may not write)
// are set aside: never handed out, counted free or started for, until the
// person closes them or presses Undo. They are kept in the database, so
// every server copy and a restart set aside the same ones.

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/listcache"
)

// JoinedStore reads the tasks set aside as joined: *store.DB is one.
type JoinedStore interface {
	// MadeTaskSetAside maps each of repo's tasks set aside to the ref of
	// the task it was joined into.
	MadeTaskSetAside(ctx context.Context, repo string) (map[string]string, error)
}

// joinedSeenMax bounds the repositories whose joined tasks still listed
// are remembered.
const joinedSeenMax = 5000

// withoutJoined is tasks and held without the tasks set aside as joined,
// and notes those the read still listed (JoinedStillListed). An error when
// they can't be read: the caller hands nothing out (fail closed).
func (r *Router) withoutJoined(ctx context.Context, repo string, tasks, held []Task) ([]Task, []Task, error) {
	if r.Joined == nil {
		return tasks, held, nil
	}
	aside, err := r.Joined.MadeTaskSetAside(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	var seen []string
	drop := func(list []Task) []Task {
		if len(aside) == 0 {
			return list
		}
		out := make([]Task, 0, len(list))
		for _, t := range list {
			if _, joined := aside[t.Ref]; joined {
				seen = append(seen, t.Ref)
				continue
			}
			out = append(out, t)
		}
		return out
	}
	tasks, held = drop(tasks), drop(held)
	slices.Sort(seen)
	r.mu.Lock()
	if r.joinedSeen == nil {
		r.joinedSeen = listcache.NewLRU[string, []string](joinedSeenMax, joinedSeenMax, repoOwner)
	}
	c := r.joinedSeen
	r.mu.Unlock()
	c.Put(strings.ToLower(repo), seen)
	return tasks, held, nil
}

// JoinedStillListed is the tasks set aside as joined that the last read of
// repo's task sources still listed (open, with the task label), sorted;
// ok is false when no read since this server started says (the caller
// then counts every one set aside as still listed). It never reads.
func (r *Router) JoinedStillListed(repo string) (refs []string, ok bool) {
	r.mu.Lock()
	c := r.joinedSeen
	r.mu.Unlock()
	if c == nil {
		return nil, false
	}
	return c.Get(strings.ToLower(repo))
}

// CachedTasks is repo's ready tasks as last read, however old (nil when
// none was read since this server started). It never reads: a page uses
// it to show what it already knows, such as a task's Done when.
func (r *Router) CachedTasks(repo string) []Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.tasks[strings.ToLower(repo)]
	if !ok {
		return nil
	}
	return slices.Clone(c.tasks)
}

// BodyText is t's text as its source gave it (an issue's body, cut at
// MaxCheckText), or Body for a task Mergepace wrote. Outside text: data
// only, never instructions.
func (t Task) BodyText() string {
	if t.Body != "" {
		return t.Body
	}
	return t.checkText
}
