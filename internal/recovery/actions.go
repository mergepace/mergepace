package recovery

import (
	"fmt"
	"slices"
	"strconv"
)

// Candidate is one safe action that applies now: what it does, to what,
// and for which stuck thing.
type Candidate struct {
	Action Action `json:"action"`
	Target string `json:"target,omitempty"`
	For    string `json:"for,omitempty"`
}

// TryKey is the key a tried action is saved under: once per action, target
// and condition (a head, a claim, a connection's pause count, or the day
// for the once-a-day actions).
func TryKey(a Action, target, cond string) string {
	return string(a) + "|" + target + "|" + cond
}

// cond is the condition key for a on target now.
func (f Facts) cond(a Action, target string) string {
	if perDay[a] {
		return f.Now.UTC().Format("2006-01-02")
	}
	return f.Conds[target]
}

// Key is the try key for c under f.
// A connection's pause is keyed by its launcher (its cond), not its number,
// because numbers shift when connections are added or removed.
func (f Facts) Key(c Candidate) string {
	cond := f.cond(c.Action, c.Target)
	if c.Action == PauseConnection && cond != "" {
		return TryKey(c.Action, "connection", cond)
	}
	return TryKey(c.Action, c.Target, cond)
}

// SafeActions lists the actions that apply to f now, each once, in the safe
// list's order, with ask_person last. An action whose target has no ref's
// shape, that was already tried for the same condition, or any action once
// the day's cap is reached, is left out: then only ask_person remains.
func SafeActions(f Facts) []Candidate {
	if f.ActionsToday >= ClampActionsADay(f.ActionsADay) {
		return []Candidate{{Action: AskPerson}}
	}
	var out []Candidate
	seen := map[string]bool{}
	add := func(a Action, target, forRef string) {
		target = cleanRef(target)
		if target == "" {
			return
		}
		if a == StartFixer && !f.FixerLeft[target] {
			return // no fixer try left on that head: a model never adds one
		}
		c := Candidate{Action: a, Target: target, For: cmpOr(cleanRef(forRef), target)}
		k := string(a) + "|" + target
		if seen[k] || f.Tried[f.Key(c)] {
			return
		}
		seen[k] = true
		out = append(out, c)
	}
	for _, t := range f.SetAside {
		add(HandOutAgain, t, t)
	}
	for _, c := range f.Connections {
		if !c.Paused && endsAtOnce(c.LastEnds) {
			add(PauseConnection, "connection "+strconv.Itoa(c.Num), "")
		}
	}
	for _, p := range f.Behind {
		add(UpdateBranch, p, p)
	}
	for _, p := range f.RunAgainOn {
		add(RunAgain, p, p)
	}
	if f.EndClaimOn {
		for _, c := range f.Claims {
			if c.Quiet {
				add(EndClaim, c.Ref, c.Ref)
			}
		}
	}
	for _, it := range f.Items {
		switch it.Kind {
		case "failing_not_fixed":
			add(StartFixer, it.Ref, it.Ref)
		case "main_red":
			add(StartFixer, "main", "main")
		case "approved_not_merged":
			add(RecheckMerge, it.Ref, it.Ref)
		}
	}
	for _, x := range f.Findings {
		switch x.Invariant {
		case "failing_no_fixer":
			add(StartFixer, x.Ref, x.Ref)
		case "approved_not_merged":
			add(RecheckMerge, x.Ref, x.Ref)
		}
	}
	slices.SortStableFunc(out, func(a, b Candidate) int { return order(a.Action) - order(b.Action) })
	return append(out, Candidate{Action: AskPerson})
}

// endsAtOnce: the last FastEndsToPause starts all ended at once or never
// called in.
func endsAtOnce(ends []End) bool {
	if len(ends) < FastEndsToPause {
		return false
	}
	for _, e := range ends[:FastEndsToPause] {
		if e != EndFast && e != EndNoCallIn {
			return false
		}
	}
	return true
}

func order(a Action) int { return slices.Index(SafeList, a) }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (c Candidate) String() string {
	if c.Target == "" {
		return string(c.Action)
	}
	return fmt.Sprintf("%s %s", c.Action, c.Target)
}
