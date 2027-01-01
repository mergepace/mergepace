package usage

import (
	"strings"
	"testing"
)

// The events are as its docs show them (read 2026-12-31).
func TestAntigravityCollector(t *testing.T) {
	t.Parallel()
	const before = `{"event":"init","conversation_id":"c-1","init":{"cwd":"/work","permission_mode":"request-review"}}` + "\n" +
		`{"event":"step_update","step_update":{"conversation_id":"c-1","step_index":3,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":5}}}` + "\nnot json\n"
	for name, c := range map[string]struct {
		result                       string
		read, written, reason, cache int64
		end                          string
	}{
		"nothing overlaps":             {`"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":70,"output_tokens":20,"thinking_tokens":5,"cache_read_tokens":30,"total_tokens":125}`, 70, 20, 5, 30, ""},
		"cached is part of the input":  {`"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":100,"output_tokens":20,"thinking_tokens":5,"cache_read_tokens":30,"total_tokens":125}`, 70, 20, 5, 30, ""},
		"both are parts":               {`"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":100,"output_tokens":25,"thinking_tokens":5,"cache_read_tokens":30,"total_tokens":125}`, 70, 20, 5, 30, ""},
		"thinking is part of the rest": {`"status":"SUCCESS","num_turns":1,"usage":{"input_tokens":70,"output_tokens":25,"thinking_tokens":5,"cache_read_tokens":30,"total_tokens":125}`, 70, 20, 5, 30, ""},
		"it failed":                    {`"status":"ERROR","num_turns":1,"error":"quota","usage":{"input_tokens":1,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":1}`, 1, 0, 0, 0, "error"},
	} {
		col := NewAntigravityCollector()
		col.Write([]byte(before))
		if _, ok := col.Report(false); ok {
			t.Errorf("%s: a report before the result", name)
		}
		col.Write([]byte(strings.TrimSpace(`{"event":"result","result":{"conversation_id":"c-1",` + c.result + `}}`)))
		r, ok := col.Report(true)
		if !ok {
			t.Errorf("%s: no report", name)
			continue
		}
		if *r.Tokens.Read != c.read || *r.Tokens.Written != c.written || *r.Tokens.Reasoning != c.reason || *r.Tokens.CacheRead != c.cache {
			t.Errorf("%s: read %d, written %d, reasoning %d, cached %d", name, *r.Tokens.Read, *r.Tokens.Written, *r.Tokens.Reasoning, *r.Tokens.CacheRead)
		}
		if *r.Steps != 1 || r.Run != "c-1" || r.End != c.end || r.Source != "antigravity-print" {
			t.Errorf("%s: report %+v", name, r)
		}
	}
	if err := AntigravitySpec.Check(); err != nil {
		t.Fatal(err)
	}
}
