package usage

// Antigravity's `agy -p --output-format stream-json` output: JSON Lines.
// Its last event, `result`, has the run's status and its tokens in all.

import (
	"encoding/json"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// AntigravitySpec describes this reader on the integrations base.
var AntigravitySpec = integration.Spec{Name: "antigravity-print", Title: "Google Antigravity (agy -p --output-format stream-json)", Area: integration.AreaUsage, Docs: "docs/usage.md"}

type antigravityResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	NumTurns       *int64 `json:"num_turns"`
	// Error is why the run failed: read only for antigravityCredits, never
	// kept.
	Error json.RawMessage `json:"error"`
	Usage *struct {
		Input     int64 `json:"input_tokens"`
		Output    int64 `json:"output_tokens"`
		Thinking  int64 `json:"thinking_tokens"`
		CacheRead int64 `json:"cache_read_tokens"`
		Total     int64 `json:"total_tokens"`
	} `json:"usage"`
}

// antigravityCredits are Antigravity's words for credits or an allowance
// used up, in lower case. A bare "quota" or "resource exhausted" may be a
// slow-down (requests a minute), and isn't here.
var antigravityCredits = []creditPhrase{
	{"out of credits", "google"},
	{"insufficient credits", "google"},
	{"usage limit reached", "google"},
	{"daily limit", "google"},
}

// AntigravityCollector reads the `result` event of `agy -p`. The last one
// counts: its numbers are the whole run's.
type AntigravityCollector struct {
	mu    sync.Mutex
	l     *lines
	last  *antigravityResult
	stop  *creditStop
	clock readClock
}

// NewAntigravityCollector returns an empty collector.
func NewAntigravityCollector() *AntigravityCollector {
	c := &AntigravityCollector{}
	c.l = &lines{each: func(line []byte) {
		var e struct {
			Event  string             `json:"event"`
			Result *antigravityResult `json:"result"`
		}
		if json.Unmarshal(line, &e) != nil || e.Event != "result" || e.Result == nil {
			return // not ours: skipped
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.last, c.stop = e.Result, nil
		if e.Result.Status != "SUCCESS" && len(e.Result.Error) > 0 {
			at, loc := c.clock.at()
			if st, ok := findCreditStop(string(e.Result.Error), antigravityCredits, at, loc); ok {
				c.stop = &st
			}
		}
		e.Result.Error = nil
	}}
	return c
}

func (c *AntigravityCollector) Write(p []byte) (int, error) { return c.l.Write(p) }

// Report is the run's usage, or ok false before the result came. Its docs
// don't say whether the cached tokens are a part of the input, or the
// thinking ones of the output, so the total decides: what it doesn't add up
// on its own is a part, and is counted once.
func (c *AntigravityCollector) Report(final bool) (Report, bool) {
	if final {
		c.l.flush()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil || (c.last.Usage == nil && c.stop == nil) {
		return Report{}, false
	}
	if c.last.Usage == nil {
		r := Report{Source: AntigravitySpec.Name, Run: c.last.ConversationID, Steps: c.last.NumTurns, Tokens: refusedTokens(), End: "error"}
		return withCreditStop(r, c.stop), true
	}
	u := c.last.Usage
	in, out, think, cached := nonNeg(u.Input), nonNeg(u.Output), nonNeg(u.Thinking), nonNeg(u.CacheRead)
	switch nonNeg(u.Total) {
	case in + out + think + cached: // nothing overlaps
	case in + out + cached:
		out -= min(think, out)
	case in + out:
		in, out = in-min(cached, in), out-min(think, out)
	default:
		in -= min(cached, in)
	}
	r := Report{Source: AntigravitySpec.Name, Run: c.last.ConversationID, Steps: c.last.NumTurns,
		Tokens: Tokens{Read: ptr(in), Written: ptr(out), Reasoning: ptr(think), CacheRead: ptr(cached)}}
	if c.last.Status != "SUCCESS" {
		r.End = "error"
	}
	return withCreditStop(r, c.stop), true
}
