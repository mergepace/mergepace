package web

// The Report's "What Mergepace would have done" (trust design, section 1;
// #1016): in Watch only, and for 7 days after switching away from it, each
// decision Mergepace recorded as "would have" (mode.go), with what actually
// happened next to it, and totals at the top: the merges it would have
// made, how many people merged too, and the time that would have saved.
// While the repository is in Watch only an admin can turn Mergepace on from
// here: "Turn on: hand out work" is the filled button once there are 24
// hours of data, and both are there at any time (on demand). Turning on
// goes through the Rules page's mode change, so "Looser:" comes first.
//
// Everything comes from the kept-longer events (events.Log.KeptLonger), so
// the section asks the code host nothing.

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/settings"
)

const (
	// wouldHaveAfter is how long after leaving Watch only the section
	// still shows.
	wouldHaveAfter = 7 * 24 * time.Hour
	// wouldHaveReady is how much data makes "Turn on" the filled button.
	wouldHaveReady = 24 * time.Hour
	// wouldHaveRows bounds the rows shown (the newest); the totals count
	// every decision kept.
	wouldHaveRows = 50
)

// wouldHaveView is the Report's "What Mergepace would have done".
type wouldHaveView struct {
	uiMsg
	Repo string
	Days int
	// Watching: the repository is in Watch only now (else it left it in
	// the last 7 days).
	Watching bool
	// Merges: the pull requests it would have merged; Matched: how many of
	// them were merged; Saved: the hours between "would have merged" and
	// the merge, summed over those.
	Merges, Matched int
	Saved           float64
	Rows            []wouldRow
	// More: rows left out (wouldHaveRows). Partial: the kept events are as
	// many as Mergepace keeps and don't reach back to the period's start,
	// so older decisions may be missing.
	More    int
	Partial bool
	// CanTurnOn: an admin looks at it while in Watch only; Ready: there
	// are 24 hours of data, so "Turn on: hand out work" is filled.
	CanTurnOn, Ready bool
	// RoleUnread: whether they are an admin isn't known yet, so the section
	// says nothing about who can turn it on (reportBodyOf asks again).
	RoleUnread bool
}

// wouldRow is one decision and what happened.
type wouldRow struct {
	At time.Time
	// Text is the decision ("Would have merged #12 (rule: Small
	// changes)"); Then is what happened, "" when there is nothing to
	// compare.
	Text, Then string
	// Match: what happened agrees with the decision; Miss: it didn't.
	Match, Miss bool
}

// wouldHaveFor is the section for repo over the last days days, or nil
// when it isn't shown (not in Watch only, and not in the 7 days after, or
// the mode can't be told from what Mergepace keeps just now).
func (s *Server) wouldHaveFor(r *http.Request, repo string, days int) *wouldHaveView {
	if s.Settings == nil || s.Events == nil {
		return nil
	}
	// What the page shows: the mode read with the kept ID, never waiting
	// on the code host (#3373).
	mode, known := s.modeShown(r.Context(), repo)
	if !known {
		return nil
	}
	v := buildWouldHave(s.Events.KeptLonger(repo), mode, s.Now(), days)
	if v == nil {
		return nil
	}
	v.Repo = repo
	if v.Watching {
		may, err := s.editAccess(r.Context(), r, repo, false)
		v.CanTurnOn, v.RoleUnread = may, err != nil
	}
	return v
}

// buildWouldHave works the section out from kept, the repository's
// kept-longer events (in any order), with mode the mode in force now. nil
// when it isn't shown: after Watch only ended, also when it decided nothing
// that can be compared with what happened.
func buildWouldHave(kept []events.Event, mode string, now time.Time, days int) *wouldHaveView {
	kept = append([]events.Event(nil), kept...)
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].At.After(kept[j].At) })
	watching := mode == settings.ModeWatch
	var watchFrom, left time.Time // when Watch only began; when it ended
	for _, e := range kept {      // newest first
		if e.Kind != events.ModeChanged {
			continue
		}
		f := strings.Fields(e.Detail) // "before after"
		if len(f) != 2 {
			continue
		}
		if watching && f[1] == settings.ModeWatch && watchFrom.IsZero() {
			watchFrom = e.At
		}
		if !watching && f[0] == settings.ModeWatch && left.IsZero() {
			left = e.At
		}
	}
	if !watching && (left.IsZero() || now.Sub(left) > wouldHaveAfter) {
		return nil
	}
	if days <= 0 {
		days = 7
	}
	from := now.Add(-time.Duration(days) * 24 * time.Hour)
	v := &wouldHaveView{Days: days, Watching: watching}

	// What happened to each pull request, oldest first.
	merged := map[int]time.Time{}
	mergedBy := map[int]string{}
	closed := map[int]time.Time{}
	broke := map[int]bool{}
	var oldest time.Time
	for _, e := range kept {
		oldest = e.At
		switch e.Kind {
		case events.PRMerged:
			merged[e.PR] = e.At
			mergedBy[e.PR] = mergedByOf(e.Detail)
		case events.PRClosed:
			closed[e.PR] = e.At
		case events.MainRed:
			if e.PR > 0 {
				broke[e.PR] = true
			}
		}
	}
	// As many events as Mergepace keeps, and none from before the period:
	// some of it may have been dropped.
	v.Partial = len(kept) >= events.KeepLongerPerRepo && oldest.After(from)

	holds := lastHolds(kept, merged)

	// The decisions, oldest first, each pull request's merge or hold once:
	// a merge the first time it was recorded (the time saved counts from
	// then), a hold the last time before it merged (lastHolds).
	type key struct {
		kind string
		pr   int
	}
	seen := map[key]bool{}
	var first time.Time
	var rows []wouldRow
	for i := len(kept) - 1; i >= 0; i-- {
		e := kept[i]
		if e.Kind != events.WouldHave || e.At.Before(from) {
			continue
		}
		if first.IsZero() {
			first = e.At
		}
		if strings.HasPrefix(e.Detail, allowedPrefix) {
			continue // only ends a hold
		}
		row := wouldRow{At: e.At, Text: "Would have " + e.Detail}
		switch {
		case strings.HasPrefix(e.Detail, mergedPrefix) && e.PR > 0:
			if seen[key{"merge", e.PR}] {
				continue
			}
			seen[key{"merge", e.PR}] = true
			v.Merges++
			switch at, ok := merged[e.PR]; {
			case ok && !at.Before(e.At):
				v.Matched++
				v.Saved += at.Sub(e.At).Hours()
				row.Then, row.Match = mergedWords(mergedBy[e.PR])+" at "+whenText(at), true
			case ok:
				// Merged before Mergepace first said it would merge it:
				// nothing to compare, so it isn't counted in "were
				// merged too".
				row.Then, row.Match = mergedWords(mergedBy[e.PR])+" before this was recorded, so it isn't counted in \"were merged too\"", true
			case !closed[e.PR].IsZero():
				row.Then, row.Miss = "it was closed without merging", true
			default:
				row.Then = "not merged yet"
			}
		case strings.HasPrefix(e.Detail, heldPrefix) && e.PR > 0:
			if h, ok := holds[e.PR]; !ok || seen[key{"hold", e.PR}] || !h.At.Equal(e.At) || h.Detail != e.Detail {
				continue
			}
			seen[key{"hold", e.PR}] = true
			switch at, ok := merged[e.PR]; {
			case ok && !left.IsZero() && at.After(left):
				row.Then = "it merged after Watch only ended"
			case ok && broke[e.PR]:
				row.Then, row.Miss = mergedWords(mergedBy[e.PR])+" anyway and main broke", true
			case ok:
				row.Then, row.Miss = mergedWords(mergedBy[e.PR])+" anyway", true
			case !closed[e.PR].IsZero():
				row.Then, row.Match = "it was closed without merging", true
			default:
				row.Then = "not merged yet"
			}
		}
		rows = append(rows, row)
	}
	if !watching && v.Merges == 0 && !slices.ContainsFunc(rows, func(r wouldRow) bool { return r.Match || r.Miss }) {
		return nil // Watch only is over and there is nothing to compare
	}
	if watching {
		start := watchFrom
		if start.IsZero() {
			start = first // Watch only saved before mode changes were recorded, or long ago
		}
		v.Ready = !start.IsZero() && now.Sub(start) >= wouldHaveReady
	}
	// Newest first, at most wouldHaveRows.
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.After(rows[j].At) })
	if len(rows) > wouldHaveRows {
		v.More = len(rows) - wouldHaveRows
		rows = rows[:wouldHaveRows]
	}
	v.Rows = rows
	return v
}

// lastHolds is, for each pull request, the hold in force when it merged, or
// the last one while it is open. A hold ends when a later decision would
// have merged or allowed the pull request; what is decided after the merge
// doesn't count. kept is newest first.
func lastHolds(kept []events.Event, merged map[int]time.Time) map[int]events.Event {
	out := map[int]events.Event{}
	done := map[int]bool{}
	for _, e := range kept {
		if e.Kind != events.WouldHave || e.PR <= 0 || done[e.PR] {
			continue
		}
		if at, ok := merged[e.PR]; ok && e.At.After(at) {
			continue
		}
		switch {
		case strings.HasPrefix(e.Detail, heldPrefix):
			out[e.PR], done[e.PR] = e, true
		case strings.HasPrefix(e.Detail, mergedPrefix), strings.HasPrefix(e.Detail, allowedPrefix):
			done[e.PR] = true
		}
	}
	return out
}

// Who merged a pull request, as its pr_merged event's Detail ends:
// "merged_by:person" or "merged_by:agent" (webhook.go). Older events, and
// those recorded while the repository's lists couldn't be read, have no
// mark.
const (
	mergedByPerson = "person"
	mergedByAgent  = "agent"
	mergedByPrefix = "merged_by:"
)

// mergedByMark is the mark for a pull request opened by author (who:
// "agent" or "person", as the event marks it) and merged by account: an
// agent's when account is the agent's own (an agent pull request merged by
// the account that opened it), one listed in agents.authors, or an app's
// ("[bot]"); a person's otherwise.
func mergedByMark(who, author, account string, authors []string) string {
	by := mergedByPerson
	switch {
	case who == "agent" && strings.EqualFold(account, author),
		agentAccount(account, "", authors),
		strings.HasSuffix(strings.ToLower(account), "[bot]"):
		by = mergedByAgent
	}
	return mergedByPrefix + by
}

// mergedByOf reads the mark from a pr_merged Detail, "" when it has none.
func mergedByOf(detail string) string {
	f := strings.Fields(detail)
	if len(f) == 0 {
		return ""
	}
	by, ok := strings.CutPrefix(f[len(f)-1], mergedByPrefix)
	if !ok || (by != mergedByPerson && by != mergedByAgent) {
		return ""
	}
	return by
}

// mergedWords says who merged a pull request: "a person merged it", "an
// agent merged it", or "it was merged" when that isn't known.
func mergedWords(by string) string {
	switch by {
	case mergedByPerson:
		return "a person merged it"
	case mergedByAgent:
		return "an agent merged it"
	}
	return "it was merged"
}

// waitsForTests reports whether ans only waits for its tests, which are
// running or haven't started yet: not decided for or against it.
func waitsForTests(ans mergeAnswer) bool {
	return ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI &&
		(ans.CI == github.ChecksPending || ans.CI == github.ChecksNone)
}

// watchOnly makes d, the check for ans, the neutral one Watch only posts
// (mode.go), and records for the Report whether Mergepace would hold ans.
// held: changes asked on the head hold it though the rules allow it. why is
// what the Report says holds it, "" for the check's own words. The answer is the title d had, "" when the repository isn't in Watch only or
// its mode can't be read, which leave d as it is.
func watchOnly(s *Server, d *checkDraft, ans mergeAnswer, held bool, why string) string {
	if m, known := s.modeOf(ans.Repo); !known || m != settings.ModeWatch {
		return ""
	}
	title := d.Message.Title()
	if why == "" {
		why = holdReason(d.Message)
	}
	allowed := ans.Allowed && ans.brake == ""
	checkmsg.Watch(&d.Check, allowed)
	switch {
	case !allowed:
		s.wouldHold(ans, why)
	case !held && !ans.byAgent && ans.PR > 0 && !ans.Draft:
		// An agent's is recorded as "Would have merged" (modeHold).
		s.noteWouldHave(ans.Repo, fmt.Sprintf("allow:%d:%s", ans.PR, ans.Head),
			events.Event{PR: ans.PR, Detail: fmt.Sprintf("%s%d", allowedPrefix, ans.PR)})
	}
	return title
}

// How a would_have event's Detail starts, by what was decided about its
// pull request. allowed ends a hold: people may merge it.
const (
	mergedPrefix  = "merged #"
	heldPrefix    = "held #"
	allowedPrefix = "allowed #"
)

// holdReason is why a check holds a pull request, as a part of a sentence: the
// first sentence of m's Why ("the rule “Risky files” needs a person's
// approval"), or its title.
func holdReason(m message.Message) string {
	why, _, _ := strings.Cut(strings.TrimSpace(m.Why), ". ")
	if why == "" {
		why = m.Title()
	}
	return why
}

// wouldHold records "Would have held #N: <why>" for ans, a pull request
// whose check would hold it once Mergepace is turned on (watchOnly), so
// the Report can show whether it was merged anyway. Waiting for tests that
// still run is no hold (#916). Another reason on the same head is recorded
// too: the Report shows the last one.
func (s *Server) wouldHold(ans mergeAnswer, why string) {
	if ans.PR <= 0 || ans.Draft || (ans.Allowed && ans.brake == "") || waitsForTests(ans) {
		return
	}
	why = strings.TrimSuffix(lowerFirst(capText(strings.TrimSpace(why), 200)), ".")
	s.noteWouldHave(ans.Repo, fmt.Sprintf("hold:%d:%s:%s", ans.PR, ans.Head, why),
		events.Event{PR: ans.PR, Detail: fmt.Sprintf("%s%d: %s", heldPrefix, ans.PR, why)})
}
