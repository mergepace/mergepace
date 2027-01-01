package usage

// Codex's `codex exec --json` output: JSON Lines; each `turn.completed`
// event carries that turn's usage. `cached_input_tokens` is part of
// `input_tokens`, so fresh input (read) is input − cached; likewise
// `reasoning_output_tokens` is part of `output_tokens`, so written is
// output − reasoning and reasoning is kept apart.

import (
	"encoding/json"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// CodexSpec describes this reader on the integrations base.
var CodexSpec = integration.Spec{Name: "codex-exec", Title: "Codex (codex exec --json)", Area: integration.AreaUsage, Docs: "docs/usage.md"}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	// Message (error) and Error.Message (turn.failed) are why the run
	// failed: read only for codexCredits, never kept.
	Message string `json:"message"`
	Error   struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens           int64  `json:"input_tokens"`
		CachedInputTokens     int64  `json:"cached_input_tokens"`
		OutputTokens          int64  `json:"output_tokens"`
		ReasoningOutputTokens *int64 `json:"reasoning_output_tokens"`
	} `json:"usage"`
}

// codexCredits are Codex's words for a refusal for credits or an
// allowance used up, in lower case ("You've hit your usage limit. … try
// again at <time>", and the API's insufficient_quota). "Rate limit
// reached" and "exceeded retry limit" are a slow-down, and aren't here.
var codexCredits = []creditPhrase{
	{"you've hit your usage limit", "openai"},
	{"you\u2019ve hit your usage limit", "openai"},
	{"insufficient_quota", "openai"},
	{"you exceeded your current quota", "openai"},
	{"out of credits", "openai"},
}

// CodexCollector sums `turn.completed` usage from `codex exec --json`.
type CodexCollector struct {
	mu                             sync.Mutex
	l                              *lines
	turns                          int64
	read, written, cache, thinking int64
	thinkingKnown, failed          bool
	thread                         string
	stop                           *creditStop
	clock                          readClock
}

// NewCodexCollector returns an empty collector.
func NewCodexCollector() *CodexCollector {
	c := &CodexCollector{}
	c.l = &lines{each: c.line}
	return c
}

func (c *CodexCollector) line(b []byte) {
	var e codexEvent
	if json.Unmarshal(b, &e) != nil {
		return // not ours: skipped
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Type {
	case "thread.started":
		c.thread = e.ThreadID
	case "turn.failed", "error":
		c.failed = true
		at, loc := c.clock.at()
		if st, ok := findCreditStop(e.Message+"\n"+e.Error.Message, codexCredits, at, loc); ok {
			c.stop = c.stop.then(&st)
		}
	case "turn.completed":
		if e.Usage == nil {
			return
		}
		c.turns++
		cached := min(nonNeg(e.Usage.CachedInputTokens), nonNeg(e.Usage.InputTokens))
		c.read += nonNeg(e.Usage.InputTokens) - cached
		c.cache += cached
		// output_tokens includes the reasoning tokens: written is the
		// rest, so nothing is counted twice.
		out := nonNeg(e.Usage.OutputTokens)
		if e.Usage.ReasoningOutputTokens != nil {
			r := min(nonNeg(*e.Usage.ReasoningOutputTokens), out)
			c.thinking += r
			c.thinkingKnown = true
			out -= r
		}
		c.written += out
	}
}

func (c *CodexCollector) Write(p []byte) (int, error) { return c.l.Write(p) }

// Report is the sums so far, or ok false before any turn completed.
func (c *CodexCollector) Report(final bool) (Report, bool) {
	if final {
		c.l.flush()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turns == 0 && c.stop == nil {
		return Report{}, false
	}
	r := Report{Source: CodexSpec.Name, Run: c.thread, Steps: ptr(c.turns),
		Tokens: Tokens{Read: ptr(c.read), Written: ptr(c.written), CacheRead: ptr(c.cache)}}
	if c.turns == 0 {
		r.Tokens = refusedTokens()
	}
	if c.thinkingKnown {
		r.Tokens.Reasoning = ptr(c.thinking)
	}
	if c.failed {
		r.End = "error"
	}
	return withCreditStop(r, c.stop), true
}
