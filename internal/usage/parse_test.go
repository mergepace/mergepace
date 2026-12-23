package usage

import (
	"strings"
	"testing"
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
