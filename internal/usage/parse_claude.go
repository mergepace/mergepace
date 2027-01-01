package usage

// Claude Code's `claude -p --output-format json` result: one JSON object
// at the end of the run with the session's usage, a per-model breakdown,
// the number of turns and `total_cost_usd` (Claude Code's own estimate).

import (
	"encoding/json"
	"math"
	"sort"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// ClaudeSpec describes this reader on the integrations base.
var ClaudeSpec = integration.Spec{Name: "claude-p", Title: "Claude Code (claude -p --output-format json)", Area: integration.AreaUsage, Docs: "docs/usage.md"}

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

type claudeModel struct {
	InputTokens              int64 `json:"inputTokens"`
	OutputTokens             int64 `json:"outputTokens"`
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens"`
}

type claudeResult struct {
	Type         string                 `json:"type"`
	IsError      bool                   `json:"is_error"`
	NumTurns     *int64                 `json:"num_turns"`
	SessionID    string                 `json:"session_id"`
	TotalCostUSD *float64               `json:"total_cost_usd"`
	Usage        *claudeUsage           `json:"usage"`
	ModelUsage   map[string]claudeModel `json:"modelUsage"`
	// Result is the run's last words: read only for claudeCredits, never
	// kept.
	Result string `json:"result"`
}

// claudeCredits are Claude Code's words for a refusal for credits or an
// allowance used up (its errors reference, "Usage limits"), in lower case.
// "Server is temporarily limiting requests" and "Request rejected (429)"
// are a slow-down it waits out, and aren't here.
var claudeCredits = []creditPhrase{
	{"credit balance is too low", "anthropic"},
	{"usage limit reached", "anthropic"}, // "Claude AI usage limit reached|<Unix time>"
	{"you've hit your", "anthropic"},     // session, weekly, model, spend and usage limits, a shared budget
	{"you’ve hit your", "anthropic"},
	{"out of usage credits", "anthropic"},
	{"usage credits ran out", "anthropic"},
	{"usage is paused for your organization", "anthropic"},
	{"spend limit reached", "anthropic"},
	{"exceeds your group's budget", "anthropic"},
}

// ClaudeCollector reads `claude -p --output-format json` output: the last
// result object seen counts.
type ClaudeCollector struct {
	mu    sync.Mutex
	l     *lines
	last  *claudeResult
	stop  *creditStop
	clock readClock
}

// NewClaudeCollector returns an empty collector.
func NewClaudeCollector() *ClaudeCollector {
	c := &ClaudeCollector{}
	c.l = &lines{each: func(line []byte) {
		var r claudeResult
		if json.Unmarshal(line, &r) != nil || r.Type != "result" {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.stop = nil // the last result counts
		if r.IsError {
			at, loc := c.clock.at()
			if s, ok := findCreditStop(r.Result, claudeCredits, at, loc); ok {
				c.stop = &s
			}
		}
		r.Result = ""
		if r.Usage == nil && c.stop != nil {
			r.Usage = &claudeUsage{} // refused before any step: it used none
		}
		if r.Usage != nil {
			c.last = &r
		}
	}}
	return c
}

func (c *ClaudeCollector) Write(p []byte) (int, error) { return c.l.Write(p) }

// Report is the result's usage, or ok false before the result came.
func (c *ClaudeCollector) Report(final bool) (Report, bool) {
	if final {
		c.l.flush()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.last
	if r == nil {
		return Report{}, false
	}
	out := Report{Source: ClaudeSpec.Name, Run: r.SessionID, Steps: r.NumTurns}
	out.Tokens = Tokens{Read: ptr(nonNeg(r.Usage.InputTokens)), Written: ptr(nonNeg(r.Usage.OutputTokens)),
		CacheRead: ptr(nonNeg(r.Usage.CacheReadInputTokens)), CacheWrite: ptr(nonNeg(r.Usage.CacheCreationInputTokens))}
	names := make([]string, 0, len(r.ModelUsage))
	for m := range r.ModelUsage {
		names = append(names, m)
	}
	sort.Strings(names)
	for _, m := range names {
		if len(out.Models) == 8 || !validModel(m) {
			continue
		}
		u := r.ModelUsage[m]
		out.Models = append(out.Models, ModelTokens{Model: m, Tokens: Tokens{Read: ptr(nonNeg(u.InputTokens)), Written: ptr(nonNeg(u.OutputTokens)),
			CacheRead: ptr(nonNeg(u.CacheReadInputTokens)), CacheWrite: ptr(nonNeg(u.CacheCreationInputTokens))}})
	}
	if r.TotalCostUSD != nil && *r.TotalCostUSD >= 0 && !math.IsInf(*r.TotalCostUSD, 0) {
		out.Cost = &Cost{Micros: ptr(int64(math.Round(*r.TotalCostUSD * 1e6))), Currency: "USD", Estimate: true}
	}
	if r.IsError {
		out.End = "error"
	}
	return withCreditStop(out, c.stop), true
}
