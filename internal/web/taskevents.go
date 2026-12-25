package web

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// maxHeldNoted bounds each of the remembered sets (task_held, and the last
// next_task answers); past it the set starts over (a skip or an answer may
// then be recorded once more, which is harmless).
const maxHeldNoted = 20000

// remember is the one place that locks and reads and writes key k of the
// set *m (Server.heldNoted or Server.askNoted, each its own map, so a
// start-over of one never empties the other or noteCanMerge's
// Server.asked), and starts the set over when it passes maxHeldNoted:
// update gets the earlier value (and whether there was one) and returns the
// value to store and whether to store it. remember returns the earlier
// value and whether there was one.
func (s *Server) remember(m *map[string]string, k string, update func(prev string, seen bool) (string, bool)) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if *m == nil || len(*m) >= maxHeldNoted {
		*m = map[string]string{}
	}
	prev, seen := (*m)[k]
	if v, store := update(prev, seen); store {
		(*m)[k] = v
	}
	return prev, seen
}

// noteTaskHeld records, after next_task, why each skipped free task was
// skipped: a task_held per repository, task and hold (route.Skip.Held),
// once (the stats read it for "Waiting for a free task"). Only file
// clashes, "After:" waits and tasks held for a person count (#2649), edited
// after they were labelled included (#5319);
// claim_task's conflicts and tier skips never reach here.
func (s *Server) noteTaskHeld(repo string, res route.Result) {
	for _, sk := range res.Skipped {
		for _, h := range sk.Held() {
			k := strings.ToLower(repo) + "|" + sk.Task + "|" + h.Key
			_, seen := s.remember(&s.heldNoted, k, func(string, bool) (string, bool) { return "held", true })
			if !seen {
				ev := events.Event{Repo: repo, Kind: events.TaskHeld, Task: sk.Task, Detail: h.Detail}
				if sk.Kind == route.SkipOneAtATime && len(sk.Blockers) > 0 {
					// The pull request changing the file: Report counts the
					// wait until it merges or closes.
					ev.PR, _ = strconv.Atoi(strings.TrimPrefix(sk.Blockers[0], "#"))
				}
				s.Events.Add(ev)
			}
		}
	}
}

// askedRepeat is how long the same next_task answer to the same agent is
// not recorded again (shorter than the stats' 30-minute visit gap).
const askedRepeat = 10 * time.Minute

// noteTaskAsked records what next_task answered agent: a task_asked with
// Detail "assigned" or the answer's Why code. The same answer again within
// askedRepeat is left out. The remembered answers are kept in
// Server.askNoted (bounded by maxHeldNoted). Each start has its own
// agent name (the start ID is part of it), so task_asked counts per start,
// not per agent; the cap keeps the remembered answers bounded.
func (s *Server) noteTaskAsked(repo, agent string, res route.Result) {
	detail, task := res.Why, ""
	if res.Task != nil {
		detail, task = "assigned", res.Task.Ref
	}
	if detail == "" {
		return // a short wait that fits no code: nothing to count
	}
	now := s.now()
	k := strings.ToLower(repo) + "|" + agent
	same := false
	s.remember(&s.askNoted, k, func(last string, seen bool) (string, bool) {
		if seen {
			d, ts, _ := strings.Cut(last, "|")
			if n, err := strconv.ParseInt(ts, 10, 64); err == nil && d == detail {
				same = now.Sub(time.Unix(0, n)) < askedRepeat
			}
		}
		return detail + "|" + strconv.FormatInt(now.UnixNano(), 10), !same
	})
	if !same {
		s.Events.Add(events.Event{Repo: repo, Kind: events.TaskAsked, Agent: agent, Task: task, Detail: detail})
	}
}

// skipKindsOf names the kinds of skip in res for a start_empty event's
// Detail, sorted and each once: files, after, person (held for a person),
// edited (edited after it was labelled by someone without write access),
// tier (needs a stronger agent) and leased (its claim was just given
// back). Other skips (a Paths line that can't be read, the usage budget)
// have no name here; "-" says none was named.
func skipKindsOf(res route.Result) string {
	seen := map[string]bool{}
	for _, sk := range res.Skipped {
		switch {
		case sk.Kind == route.SkipFiles, sk.Kind == route.SkipAfter:
			seen[sk.Kind] = true
		case sk.Kind == route.SkipNeedsPerson:
			seen["person"] = true
		case sk.Kind == route.SkipEditedAfterLabel:
			seen["edited"] = true
		case strings.HasPrefix(sk.With, "needs a "):
			seen["tier"] = true
		case strings.Contains(sk.With, "just given back"):
			seen["leased"] = true
		}
	}
	kinds := make([]string, 0, len(seen))
	for k := range seen {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	if len(kinds) == 0 {
		return "-"
	}
	return strings.Join(kinds, ",")
}

// skipsOf names up to events.MaxStartEmptySkips of the skipped tasks in
// res for a start_empty event: the task number, the kind of skip (as
// skipKindsOf names it) and what held it, from what the router already
// answered. Only GitHub-style "#N" tasks are named, and only numbers and
// fixed words are kept, never text from the task.
func skipsOf(res route.Result) []events.StartEmptySkip {
	var out []events.StartEmptySkip
	for _, sk := range res.Skipped {
		if len(out) == events.MaxStartEmptySkips {
			break
		}
		n, err := strconv.Atoi(strings.TrimPrefix(sk.Task, "#"))
		if err != nil || !strings.HasPrefix(sk.Task, "#") || n <= 0 {
			continue
		}
		e := events.StartEmptySkip{Task: n}
		blocker := 0
		if len(sk.Blockers) > 0 && strings.HasPrefix(sk.Blockers[0], "#") {
			blocker, _ = strconv.Atoi(sk.Blockers[0][1:])
		}
		switch {
		case sk.Kind == route.SkipFiles:
			e.Kind, e.Holder = "files", "claim"
			if strings.HasPrefix(sk.With, "PR #") && blocker > 0 {
				e.Holder = "pr" + strconv.Itoa(blocker)
			}
		case sk.Kind == route.SkipAfter:
			e.Kind = "after"
			if blocker > 0 {
				e.Holder = "t" + strconv.Itoa(blocker)
			}
		case sk.Kind == route.SkipNeedsPerson:
			e.Kind = "person"
		case sk.Kind == route.SkipEditedAfterLabel:
			e.Kind = "edited"
		case strings.HasPrefix(sk.With, "needs a ") && strings.HasSuffix(sk.With, " agent"):
			e.Kind, e.Holder = "tier", strings.TrimSuffix(strings.TrimPrefix(sk.With, "needs a "), " agent")
		case strings.Contains(sk.With, "just given back"):
			e.Kind = "leased"
		default:
			continue
		}
		out = append(out, e)
	}
	return out
}

// startEmptyLookBack is how far back noteStartEmpty looks in the saved
// claims for one the start already held: longer than a run lasts (3 hours
// at most).
const startEmptyLookBack = 4 * time.Hour

// noteStartEmpty records a start_empty (#3079) when agent is a launcher
// start (its name ends with a start ID), the answer gave it no task and
// the saved claims show it never held one: the start was wasted, and this
// says why (the tier it runs at and what kept the free tasks from it).
// "Never held one" is read from the saved claims (events.Log.ClaimedBy),
// so a restart or another server copy decides the same; when they can't be
// read it is unknown and nothing is recorded. Only an answer from the
// router counts: a stop for the run limit, a pause or a stop by a person
// never gets here. A start that asks again and again after an empty answer
// is recorded once per server copy (AddOnce's key is in memory); a start
// normally stops there.
func (s *Server) noteStartEmpty(ctx context.Context, repo, agent string, res route.Result) {
	if _, id, ok := launcher.StartIDFromAgent(agent); !ok || id == "" {
		return
	}
	if res.Task != nil || res.Status == route.Assigned {
		return
	}
	now := s.now()
	held, err := s.Events.ClaimedBy(ctx, repo, agent, now.Add(-startEmptyLookBack), now.Add(time.Minute))
	if err != nil || held {
		return
	}
	tier := route.MaxTierFrom(s.withAgentTier(ctx, repo, agent))
	if tier == "" {
		tier = "-"
	}
	s.Events.AddOnce(events.Event{Repo: repo, Kind: events.StartEmpty, Agent: agent, Detail: events.StartEmptyDetailFor(tier, skipKindsOf(res), skipsOf(res), s.startRuleOf(ctx, repo, agent), res.EmptyWhy())},
		"start_empty|"+strings.ToLower(agent), time.Time{})
}
