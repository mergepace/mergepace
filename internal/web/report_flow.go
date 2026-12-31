package web

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// reportFlow is the Flow strip (design: docs/design/stats/README.md, "The
// Flow strip"): the steps with their usual times, the slowest one marked
// with the top suggestion that reads it, and a line of totals. It is built
// only from the saved numbers the Report already holds (no read of the code
// host), and the template partial "flow-strip" draws it on any page that has
// one: the Report first, the Overviews later.
type reportFlow struct {
	Steps []reportFlowStep
	// Slowest is the line under the strip; SuggestionHref links to the
	// suggestion it quotes ("" when it quotes none).
	Slowest        string
	SuggestionHref string
	Totals         string
	// TimeHref is where each step links to: "Where the time went".
	TimeHref string
}

type reportFlowStep struct {
	Name, Usual, Detail string
	Slowest             bool
	Pill                uiPill // "Slowest" on the slowest step
}

// flowStripFor builds the strip for one repository from the period's
// answer and merged numbers; nil when it isn't shown (fewer than 5 ended
// agent pull requests: the "Not enough yet" line stands).
func flowStripFor(a statsAnswer, m mergedNumbers) *reportFlow {
	return flowStripFrom(reportFlowOf(a, m, flowNow{}))
}

// flowNow is what the strip reads of the present: ready tasks waiting, agents
// working and the repository's "Fewest" setting. The zero value (nothing
// known) leaves the strip's wording as it is for the period alone.
type flowNow struct{ Ready, Agents, Fewest int }

// flowSnapMax is how old the router's snapshot may be for the strip to use it.
const flowSnapMax = 10 * time.Minute

// flowNowFor reads flowNow from what Mergepace already holds (the router's
// snapshot and the settings): nothing is read from the code host. Anything
// not known leaves flowNow empty. A page never waits on the code host: with
// no snapshot read within flowSnapMax (the router's own limit is longer) the
// numbers are left out, and Status shows the last snapshot (route.ShowLast).
func flowNowFor(ctx context.Context, router *route.Router, repo string, now time.Time, usageNow func(context.Context, string) (config.Config, int, bool)) flowNow {
	if router == nil {
		return flowNow{}
	}
	if at := router.LastRead(repo); at.IsZero() || now.Sub(at) >= flowSnapMax {
		return flowNow{}
	}
	refs, _, known := router.CachedReadyTasks(repo)
	st, err := router.Status(route.ShowLast(ctx), repo)
	cfg, _, ok := usageNow(ctx, repo)
	if !known || err != nil || !ok {
		return flowNow{}
	}
	return flowNow{Ready: len(refs), Agents: st.Agents, Fewest: cfg.Pace.MinAgents}
}

// reportFlowOf is the strip's numbers: the Report's charts read them too (#196).
func reportFlowOf(a statsAnswer, m mergedNumbers, now flowNow) stats.FlowStrip {
	in := stats.FlowStripInput{
		EndedPulls: a.EndedPulls, Merged: m.N, MergeUsual: m.Usual, MergeSlow: m.Slow,
		Suggestions: a.suggested, ReadyWaiting: now.Ready, AgentsNow: now.Agents, FewestAgents: now.Fewest,
	}
	for _, p := range a.Parts {
		in.Parts = append(in.Parts, stats.FlowPart{Part: p.Part, Seconds: p.Seconds, Started: p.Started})
	}
	return stats.Flow(in)
}

// flowStripFrom draws the strip from its numbers; nil when it isn't shown.
func flowStripFrom(f stats.FlowStrip) *reportFlow {
	if len(f.Steps) == 0 {
		return nil
	}
	out := &reportFlow{Slowest: f.Slowest, Totals: f.Totals, TimeHref: "#time-fold"}
	if f.Suggestion != nil {
		out.SuggestionHref = "?open=" + weekrows.Suggestion + "#suggestion-" + f.Suggestion.ID
	}
	for _, s := range f.Steps {
		st := reportFlowStep{Name: s.Name, Usual: s.Usual, Detail: s.Detail, Slowest: s.Slowest}
		if s.Slowest {
			st.Pill = uiPill{Text: "Most time", Tone: toneAmber}
		}
		out.Steps = append(out.Steps, st)
	}
	return out
}
