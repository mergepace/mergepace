package usage

// OpenCode's `opencode run --format json` output: JSON Lines; each
// `step_finish` event carries that step's tokens. Its counts don't overlap:
// input is without the cached tokens, output without the reasoning ones.

import (
	"encoding/json"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// OpenCodeSpec describes this reader on the integrations base.
var OpenCodeSpec = integration.Spec{Name: "opencode-run", Title: "OpenCode (opencode run --format json)", Area: integration.AreaUsage, Docs: "docs/usage.md"}

type openCodeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Part      struct {
		Tokens *struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"part"`
}

// OpenCodeCollector sums `step_finish` tokens from `opencode run`.
type OpenCodeCollector struct {
	mu                                         sync.Mutex
	l                                          *lines
	steps                                      int64
	read, written, reason, cacheRead, cacheNew int64
	failed                                     bool
	session                                    string
}

// NewOpenCodeCollector returns an empty collector.
func NewOpenCodeCollector() *OpenCodeCollector {
	c := &OpenCodeCollector{}
	c.l = &lines{each: c.line}
	return c
}

func (c *OpenCodeCollector) line(b []byte) {
	var e openCodeEvent
	if json.Unmarshal(b, &e) != nil {
		return // not ours: skipped
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch e.Type {
	case "error":
		c.failed = true
	case "step_finish":
		t := e.Part.Tokens
		if t == nil {
			return
		}
		c.steps++
		c.session = e.SessionID
		c.read += nonNeg(t.Input)
		c.written += nonNeg(t.Output)
		c.reason += nonNeg(t.Reasoning)
		c.cacheRead += nonNeg(t.Cache.Read)
		c.cacheNew += nonNeg(t.Cache.Write)
	}
}

func (c *OpenCodeCollector) Write(p []byte) (int, error) { return c.l.Write(p) }

// Report is the sums so far, or ok false before any step finished.
func (c *OpenCodeCollector) Report(final bool) (Report, bool) {
	if final {
		c.l.flush()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.steps == 0 {
		return Report{}, false
	}
	r := Report{Source: OpenCodeSpec.Name, Run: c.session, Steps: ptr(c.steps), Tokens: Tokens{Read: ptr(c.read), Written: ptr(c.written),
		Reasoning: ptr(c.reason), CacheRead: ptr(c.cacheRead), CacheWrite: ptr(c.cacheNew)}}
	if c.failed {
		r.End = "error"
	}
	return r, true
}
