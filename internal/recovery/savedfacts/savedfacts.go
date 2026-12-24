// Package savedfacts makes recovery's facts (recovery.Facts) from what
// Mergepace already saved or read: the dispatcher's facts and holds, the
// watchdog's findings, the starts, the launchers and Stuck now's items.
//
// Like package recovery it is pure: nothing here reads a database, a code
// host or a clock, so the same inputs always give the same facts, and no
// outside text gets in.
package savedfacts

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// FastEnd is how soon after its start an agent's end counts as "ended at
// once" (the worker uses the same time).
const FastEnd = 2 * time.Minute

// From is the facts from what the dispatcher's run read
// and the watchdog found: Mergepace's own, nothing from outside text.
func From(f dispatch.RepoFacts, findings []watchdog.Finding, now time.Time) recovery.Facts {
	out := recovery.Facts{Now: now, Target: f.PaceTarget, Working: f.ActiveAgents, StartBudget: f.DailyStarts}
	if f.MainRed {
		out.MainRed = true
		out.Items = append(out.Items, recovery.Item{Kind: "main_red", Ref: "main"})
	}
	for _, x := range findings {
		ref := ""
		if x.PR > 0 {
			ref = fmt.Sprintf("PR #%d", x.PR)
		}
		out.Findings = append(out.Findings, recovery.Finding{Invariant: string(x.Invariant), Ref: ref, Since: x.Since, Tried: x.NeedsYou != ""})
	}
	return out
}

// AddStuck adds the Stuck panel's items to facts as recovery
// items, most urgent first, so each becomes due at its since + Recover
// after (#256). Only the kind, the ref and since are kept: Why and Fix
// are for people (they can quote titles, tests and names), and a ref only
// when it has a number's shape (recovery.CleanRef: a test's name or the
// repository's is dropped). An item with no since-time isn't added, and
// main_red never is: From adds its own from the dispatcher's
// MainRed, so the case says one thing about main.
func AddStuck(facts *recovery.Facts, items []stuck.Item) {
	for _, it := range items {
		if it.Since.IsZero() || it.Kind == stuck.MainRed {
			continue
		}
		facts.Items = append(facts.Items, recovery.Item{Kind: it.Kind, Ref: recovery.CleanRef(it.Ref), Since: it.Since})
	}
}

// callInGrace is how long after its start an agent may take to call
// in before it counts as never called in.
const callInGrace = 10 * time.Minute

// Pull is one open pull request at its head.
type Pull struct {
	PR   int
	Head string
}

// Inputs is what the dispatcher's run already read, for the facts
// the safe actions need: nothing here is a new read of the code host.
type Inputs struct {
	Held      []dispatch.HeldReason
	Findings  []watchdog.Finding
	Starts    []launcher.Start // newest first
	Launchers []launcher.Launcher
	Pulls     []Pull
	Now       time.Time
}

// Refs are the targets Targets named, for the actions to
// check and run: each pull request's head, and each connection's launcher.
type Refs struct {
	Heads map[string]string // "PR #12" -> head
	Conns map[string]string // "connection 2" -> launcher ID
}

// startEnd is how st ended at now, from what the start saved.
func startEnd(st launcher.Start, now time.Time) recovery.End {
	switch {
	case st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited:
		return recovery.EndRefused
	case !st.Ended.IsZero():
		if st.Ended.Sub(st.At) < FastEnd {
			// A run that called in by itself, was granted no claim and
			// stopped found no task: that is a working connection. A worker's
			// start (Offer set) is called in by the worker, so its agent may
			// still have died at once: that stays fast.
			if !st.CalledIn.IsZero() && !st.ClaimGranted && st.Offer == "" {
				return recovery.EndDone
			}
			return recovery.EndFast
		}
		if st.CalledIn.IsZero() {
			return recovery.EndNoCallIn // ran, ended, never called in
		}
		return recovery.EndDone
	case st.CalledIn.IsZero() && now.Sub(st.At) > callInGrace:
		return recovery.EndNoCallIn
	}
	return recovery.EndRunning
}

// kindToken is a launcher's kind as a plain lower-case token, or "".
func kindToken(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" || len(k) > 40 {
		return ""
	}
	for i, r := range k {
		if !(r >= 'a' && r <= 'z' || (i > 0 && (r >= '0' && r <= '9' || r == '_'))) {
			return ""
		}
	}
	return k
}

// Targets adds the targets saved facts name to facts: the tasks
// set aside (from the dispatcher's holds), the failing heads with no fixer
// coming and the approved pull requests not merged (from the findings), the
// connections (numbered 1.. in launcher ID order, by number and kind only),
// the pull requests whose other-app check is pending (pending says which)
// and the heads that still have a fixer try left. The holds are also added
// as facts, by reason code.
func Targets(facts *recovery.Facts, in Inputs, pending func(pr int) bool) Refs {
	refs := Refs{Heads: map[string]string{}, Conns: map[string]string{}}
	setCond := func(ref, v string) {
		if facts.Conds == nil {
			facts.Conds = map[string]string{}
		}
		facts.Conds[ref] = v
	}
	for _, h := range in.Held {
		task := strings.TrimSpace(h.Task)
		switch {
		case task != "":
			facts.Holds = append(facts.Holds, recovery.Hold{Ref: task, Reason: string(h.Code)})
		case h.PR > 0:
			facts.Holds = append(facts.Holds, recovery.Hold{Ref: "PR #" + strconv.Itoa(h.PR), Reason: string(h.Code)})
		}
		if task != "" && (h.Code == dispatch.HeldReviewRounds || h.Code == dispatch.HeldNeedsPerson) {
			facts.SetAside = append(facts.SetAside, task)
		}
	}
	for _, x := range in.Findings {
		if x.PR <= 0 || x.NeedsYou == "" {
			continue // only where the rules' own self-heal was tried
		}
		ref := "PR #" + strconv.Itoa(x.PR)
		if x.Invariant == watchdog.FailingNoFixer && x.Head != "" {
			facts.Behind = append(facts.Behind, ref)
			refs.Heads[ref] = x.Head
			setCond(ref, x.Head)
			if fixerLeft(in.Starts, x.PR, x.Head) {
				if facts.FixerLeft == nil {
					facts.FixerLeft = map[string]bool{}
				}
				facts.FixerLeft[ref] = true
			}
		}
	}
	if pending != nil {
		for _, p := range in.Pulls {
			if p.PR > 0 && p.Head != "" && pending(p.PR) {
				ref := "PR #" + strconv.Itoa(p.PR)
				facts.RunAgainOn = append(facts.RunAgainOn, ref)
				refs.Heads[ref] = p.Head
				setCond(ref, p.Head)
			}
		}
	}
	ls := slices.Clone(in.Launchers)
	slices.SortFunc(ls, func(a, b launcher.Launcher) int { return strings.Compare(a.ID, b.ID) })
	for i, l := range ls {
		num := i + 1
		var ends []recovery.End
		for _, st := range in.Starts {
			if st.LauncherID == l.ID {
				ends = append(ends, startEnd(st, in.Now))
			}
		}
		facts.Connections = append(facts.Connections, recovery.Connection{Num: num, Kind: kindToken(l.Kind), Paused: l.Paused, LastEnds: ends})
		refs.Conns["connection "+strconv.Itoa(num)] = l.ID
		setCond("connection "+strconv.Itoa(num), l.ID) // the try follows the launcher, not its number
	}
	return refs
}

// fixerLeft: head of pr has fewer than dispatch.MaxFixTriesPerHead
// claimed ci_failing builder starts in starts.
func fixerLeft(starts []launcher.Start, pr int, head string) bool {
	n := 0
	for _, st := range starts {
		if st.Role == launcher.RoleBuilder && st.Rule == string(dispatch.RuleCIFailing) && st.PR == pr && st.Head == head && st.ClaimGranted {
			n++
		}
	}
	return n < dispatch.MaxFixTriesPerHead
}
