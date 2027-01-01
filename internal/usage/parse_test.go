package usage

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
)

func TestClaudeCollector(t *testing.T) {
	c := NewClaudeCollector()
	if _, ok := c.Report(true); ok {
		t.Fatal("a report before the result")
	}
	out := `{"type":"result","subtype":"success","is_error":false,"num_turns":7,"session_id":"sess-1","total_cost_usd":0.1234,` +
		`"usage":{"input_tokens":100,"output_tokens":50,"cache_read_input_tokens":2000,"cache_creation_input_tokens":300},` +
		`"modelUsage":{"claude-big":{"inputTokens":90,"outputTokens":40,"cacheReadInputTokens":2000,"cacheCreationInputTokens":300},"bad model!":{"inputTokens":1}}}`
	// Written in pieces, without a final newline.
	c.Write([]byte("some text\n" + out[:40]))
	c.Write([]byte(out[40:]))
	r, ok := c.Report(true)
	if !ok || *r.Tokens.Read != 100 || *r.Tokens.Written != 50 || *r.Tokens.CacheRead != 2000 || *r.Tokens.CacheWrite != 300 {
		t.Fatalf("tokens: %+v %v", r.Tokens, ok)
	}
	if *r.Steps != 7 || r.Run != "sess-1" || r.Source != "claude-p" || *r.Cost.Micros != 123400 || !r.Cost.Estimate || r.Cost.Currency != "USD" {
		t.Fatalf("report: %+v", r)
	}
	if len(r.Models) != 1 || r.Models[0].Model != "claude-big" || *r.Models[0].Read != 90 {
		t.Fatalf("models: %+v", r.Models)
	}
	if err := ClaudeSpec.Check(); err != nil {
		t.Fatal(err)
	}
}

func TestCodexCollector(t *testing.T) {
	c := NewCodexCollector()
	if _, ok := c.Report(true); ok {
		t.Fatal("a report of an empty stream")
	}
	stream := strings.Join([]string{
		`{"type":"thread.started","thread_id":"th-1"}`,
		`not json`,
		`{"type":"turn.completed","usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":100}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"hi"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":500,"cached_input_tokens":600,"output_tokens":50,"reasoning_output_tokens":20}}`,
		`{"type":"turn.failed","error":{"message":"x"}}`,
	}, "\n") + "\n"
	c.Write([]byte(stream))
	r, ok := c.Report(true)
	// Cached is part of input (and never more than it): read 200 + 0.
	// Reasoning is part of output: written 100 + 30, reasoning 20.
	if !ok || *r.Tokens.Read != 200 || *r.Tokens.CacheRead != 1300 || *r.Tokens.Written != 130 || *r.Tokens.Reasoning != 20 {
		t.Fatalf("tokens: %+v %v", r.Tokens, ok)
	}
	if *r.Steps != 2 || r.Run != "th-1" || r.End != "error" || r.Source != "codex-exec" {
		t.Fatalf("report: %+v", r)
	}
	if err := CodexSpec.Check(); err != nil {
		t.Fatal(err)
	}
}

// The events are as OpenCode 1.19 prints them.
func TestOpenCodeCollector(t *testing.T) {
	t.Parallel()
	c := NewOpenCodeCollector()
	if _, ok := c.Report(true); ok {
		t.Fatal("a report of an empty stream")
	}
	c.Write([]byte(strings.Join([]string{
		`{"type":"step_start","sessionID":"ses_1","part":{"type":"step-start"}}`,
		`not json`,
		`{"type":"step_finish","sessionID":"ses_1","part":{"reason":"tool-calls","type":"step-finish","tokens":{"total":120,"input":70,"output":15,"reasoning":5,"cache":{"write":7,"read":30}},"cost":0.00009}}`,
		`{"type":"text","sessionID":"ses_1","part":{"type":"text","text":"done"}}`,
		`{"type":"step_finish","sessionID":"ses_1","part":{"reason":"stop","type":"step-finish","tokens":{"total":120,"input":70,"output":15,"reasoning":5,"cache":{"write":0,"read":30}}}}`,
		`{"type":"error","sessionID":"ses_1","error":{"name":"APIError"}}`,
	}, "\n")))
	r, ok := c.Report(true)
	if !ok || *r.Tokens.Read != 140 || *r.Tokens.Written != 30 || *r.Tokens.Reasoning != 10 || *r.Tokens.CacheRead != 60 || *r.Tokens.CacheWrite != 7 {
		t.Fatalf("tokens: %+v %v", r.Tokens, ok)
	}
	if *r.Steps != 2 || r.Run != "ses_1" || r.End != "error" || r.Source != "opencode-run" {
		t.Fatalf("report: %+v", r)
	}
	if err := OpenCodeSpec.Check(); err != nil {
		t.Fatal(err)
	}
}

// A snapshot taken while a line is half-written doesn't lose it.
func TestSnapshotKeepsAHalfWrittenLine(t *testing.T) {
	c := NewCodexCollector()
	line := `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":1}}` + "\n"
	c.Write([]byte(line[:30]))
	if _, ok := c.Report(false); ok {
		t.Fatal("a report from half a line")
	}
	c.Write([]byte(line[30:]))
	if r, ok := c.Report(true); !ok || *r.Tokens.Read != 10 {
		t.Fatalf("the line was lost: %+v %v", r, ok)
	}
}

// #1624: each reader says a run stopped because its provider refused for
// credits or an allowance (end plan_limit, with the provider and, when the
// words say it, the reset time), also when no step ended first. A slow-down
// the agent waits out stays "error". The output is as each agent prints it
// (Claude Code's errors reference; Codex and OpenCode as their users
// recorded it; Antigravity's result).
func TestCollectorsSeeARefusalForCredits(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	fixed := readClock{now: func() time.Time { return at }, loc: time.UTC}
	claude := func() Collector { c := NewClaudeCollector(); c.clock = fixed; return c }
	codex := func() Collector { c := NewCodexCollector(); c.clock = fixed; return c }
	openCode := func() Collector { c := NewOpenCodeCollector(); c.clock = fixed; return c }
	agy := func() Collector { c := NewAntigravityCollector(); c.clock = fixed; return c }
	const zero = `"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}`
	for name, c := range map[string]struct {
		col                   func() Collector
		out                   string
		end, provider, resets string
		read                  int64
	}{
		"claude: API credits": {claude, `{"type":"result","subtype":"success","is_error":true,"num_turns":1,"session_id":"s","result":"Credit balance is too low",` + zero + `}`,
			EndPlanLimit, "anthropic", "", 0},
		"claude: plan limit with its reset": {claude, `{"type":"result","subtype":"success","is_error":true,"num_turns":1,"session_id":"s","result":"Claude AI usage limit reached|1798795200"}`,
			EndPlanLimit, "anthropic", "2027-01-01T09:20:00Z", 0},
		"claude: weekly limit": {claude, `{"type":"result","is_error":true,"result":"You've hit your weekly limit · resets Jan 3 at 9am",` + zero + `}`,
			EndPlanLimit, "anthropic", "", 0},
		"claude: a slow-down": {claude, `{"type":"result","is_error":true,"result":"Request rejected (429) · Server is temporarily limiting requests",` + zero + `}`,
			"error", "", "", 0},
		"claude: words in a run that went well": {claude, `{"type":"result","is_error":false,"result":"Fixed: the credit balance is too low message",` + zero + `}`,
			"", "", "", 0},
		"codex: usage limit with a time": {codex, `{"type":"thread.started","thread_id":"th"}` + "\n" +
			`{"type":"error","message":"You've hit your usage limit. Upgrade to Pro to continue using Codex, or try again at Jan 3rd, 2027 12:35 AM."}` + "\n" +
			`{"type":"turn.failed","error":{"message":"You've hit your usage limit."}}`,
			EndPlanLimit, "openai", "2027-01-03T00:35:00Z", 0},
		"codex: usage limit in a while": {codex, `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":1}}` + "\n" +
			`{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again in 2 days 3 hours 5 minutes."}}`,
			EndPlanLimit, "openai", "2027-01-03T11:05:00Z", 10},
		"codex: API quota": {codex, `{"type":"error","message":"stream error: insufficient_quota: You exceeded your current quota, please check your plan and billing details."}`,
			EndPlanLimit, "openai", "", 0},
		"codex: a slow-down": {codex, `{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":0,"output_tokens":1}}` + "\n" +
			`{"type":"error","message":"Rate limit reached for gpt-x in organization org-1 on tokens per min. Please try again in 20s."}` + "\n" +
			`{"type":"turn.failed","error":{"message":"exceeded retry limit, last status: 429 Too Many Requests"}}`,
			"error", "", "", 10},
		"opencode: payment required, its provider named": {openCode, `{"type":"error","sessionID":"ses_1","error":{"name":"APIError","data":{"message":"Insufficient credits","statusCode":402,"isRetryable":false,"providerID":"openrouter"}}}`,
			EndPlanLimit, "openrouter", "", 0},
		"opencode: the words name the provider": {openCode, `{"type":"step_finish","sessionID":"ses_1","part":{"tokens":{"input":7,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}}` + "\n" +
			`{"type":"error","sessionID":"ses_1","error":{"name":"APIError","data":{"message":"Your credit balance is too low to access the Anthropic API.","statusCode":400}}}`,
			EndPlanLimit, "anthropic", "", 7},
		"opencode: a provider name that isn't one": {openCode, `{"type":"error","error":{"name":"APIError","data":{"message":"Insufficient Balance","statusCode":402,"providerID":"Bad Name!"}}}`,
			EndPlanLimit, "", "", 0},
		"opencode: a slow-down": {openCode, `{"type":"step_finish","sessionID":"ses_1","part":{"tokens":{"input":7,"output":1,"reasoning":0,"cache":{"read":0,"write":0}}}}` + "\n" +
			`{"type":"error","error":{"name":"APIError","data":{"message":"You exceeded your current quota: requests per minute","statusCode":429,"providerID":"google"}}}`,
			"error", "", "", 7},
		"antigravity: out of credits": {agy, `{"event":"result","result":{"conversation_id":"c-1","status":"ERROR","num_turns":0,"error":"Out of credits for this account"}}`,
			EndPlanLimit, "google", "", 0},
		"antigravity: a bare quota": {agy, `{"event":"result","result":{"conversation_id":"c-1","status":"ERROR","num_turns":1,"error":"quota","usage":{"input_tokens":3,"output_tokens":0,"total_tokens":3}}}`,
			"error", "", "", 3},
	} {
		col := c.col()
		io.WriteString(col, c.out)
		r, ok := col.Report(true)
		if !ok {
			t.Errorf("%s: no report", name)
			continue
		}
		if r.End != c.end || r.Provider != c.provider || r.ResetsAt != c.resets || r.Tokens.Read == nil || *r.Tokens.Read != c.read {
			t.Errorf("%s: end %q, provider %q, resets %q, tokens %+v", name, r.End, r.Provider, r.ResetsAt, r.Tokens)
		}
		r.Repo, r.ReportID, r.Kind = "acme/app", "r-1", "final"
		if p := r.Validate(at); len(p) != 0 {
			t.Errorf("%s: the report would be refused: %q", name, p)
		}
	}
}

// #1624: nothing of the provider's words is kept, so a key in them never
// reaches a report.
func TestARefusalForCreditsKeepsNoKey(t *testing.T) {
	t.Parallel()
	const key = "sk-prov-0123456789abcdefSECRET"
	for name, c := range map[string]struct {
		col Collector
		out string
	}{
		"claude":      {NewClaudeCollector(), `{"type":"result","is_error":true,"result":"Credit balance is too low for key ` + key + `|1798795200"}`},
		"codex":       {NewCodexCollector(), `{"type":"error","message":"insufficient_quota for ` + key + `"}`},
		"opencode":    {NewOpenCodeCollector(), `{"type":"error","error":{"name":"APIError","data":{"message":"Insufficient credits for ` + key + `","statusCode":402,"providerID":"` + key + `"}}}`},
		"antigravity": {NewAntigravityCollector(), `{"event":"result","result":{"status":"ERROR","error":"Out of credits: ` + key + `"}}`},
	} {
		io.WriteString(c.col, c.out+"\n")
		for _, final := range []bool{false, true} {
			r, ok := c.col.Report(final)
			b, _ := json.Marshal(r)
			if !ok || r.End != EndPlanLimit || strings.Contains(strings.ToLower(string(b)), strings.ToLower(key)) {
				t.Errorf("%s: %v %s", name, ok, b)
			}
		}
	}
}

// A reset time the words give that isn't ahead says none.
func TestResetsInIgnoresThePast(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)
	for _, low := range []string{"usage limit reached|1700000000", "try again at jan 1st, 2026 1:00 am", "try again in 0 minutes", "no time here"} {
		if got := resetsIn(low, at, time.UTC); !got.IsZero() {
			t.Errorf("%q: %v", low, got)
		}
	}
}
