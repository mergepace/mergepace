package usage

// OpenCode's `opencode run --format json` output: JSON Lines; each
// `step_finish` event carries that step's tokens. Its counts don't overlap:
// input is without the cached tokens, output without the reasoning ones.

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// OpenCodeSpec describes this reader on the integrations base.
var OpenCodeSpec = integration.Spec{Name: "opencode-run", Title: "OpenCode (opencode run --format json)", Area: integration.AreaUsage, Docs: "docs/usage.md"}

type openCodeEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	// Error is why the run failed: read only for a refusal for credits
	// (openCodeStop), never kept.
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message    string `json:"message"`
			StatusCode int    `json:"statusCode"`
			ProviderID string `json:"providerID"`
		} `json:"data"`
	} `json:"error"`
	Part struct {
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

// openCodeCredits are the words of OpenCode's providers for a refusal for
// credits, in lower case, with the provider when only one says them. A rate
// limit ("exceeded your current quota" from a provider counting requests a
// minute, a 429) is a slow-down OpenCode waits out, and isn't here.
var openCodeCredits = []creditPhrase{
	{"credit balance is too low", "anthropic"},
	{"insufficient_quota", "openai"},
	{"insufficient credits", ""},
	{"insufficient balance", ""},
	{"requires more credits", ""},
}

// openCodeStop is the refusal for credits an error event says (nil: none):
// an answer 402 (payment required), or one of openCodeCredits. Its
// provider is the one OpenCode names (providerID, from openCodeProviders),
// else the one the words name.
func (c *OpenCodeCollector) openCodeStop(e openCodeEvent) *creditStop {
	if e.Error == nil {
		return nil
	}
	d := e.Error.Data
	at, loc := c.clock.at()
	s, ok := findCreditStop(d.Message, openCodeCredits, at, loc)
	if !ok && d.StatusCode != 402 {
		return nil
	}
	if p := strings.ToLower(d.ProviderID); slices.Contains(openCodeProviders, p) {
		s.provider = p
	}
	return &s
}

// openCodeProviders are the provider IDs of OpenCode's own list that name
// an account. Only one of these counts as the provider: anything else
// OpenCode says there (a custom provider, or text that isn't a name) is
// never kept, and the stop then names none, so only this worker's
// connection waits.
var openCodeProviders = []string{"anthropic", "openai", "google", "google-vertex", "amazon-bedrock", "azure",
	"openrouter", "groq", "mistral", "xai", "deepseek", "github-copilot", "opencode", "togetherai", "fireworks-ai", "cerebras"}

// OpenCodeCollector sums `step_finish` tokens from `opencode run`.
type OpenCodeCollector struct {
	mu                                         sync.Mutex
	l                                          *lines
	steps                                      int64
	read, written, reason, cacheRead, cacheNew int64
	failed                                     bool
	session                                    string
	stop                                       *creditStop
	clock                                      readClock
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
		c.stop = c.stop.then(c.openCodeStop(e))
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
	if c.steps == 0 && c.stop == nil {
		return Report{}, false
	}
	r := Report{Source: OpenCodeSpec.Name, Run: c.session, Steps: ptr(c.steps), Tokens: Tokens{Read: ptr(c.read), Written: ptr(c.written),
		Reasoning: ptr(c.reason), CacheRead: ptr(c.cacheRead), CacheWrite: ptr(c.cacheNew)}}
	if c.steps == 0 {
		r.Tokens = refusedTokens()
	}
	if c.failed {
		r.End = "error"
	}
	return withCreditStop(r, c.stop), true
}
