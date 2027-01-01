package usage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// example is the report from the design (docs/design/usage/README.md,
// "The report"), with its placeholders filled in.
const example = `{
  "repo": "owner/name",
  "report_id": "0b9c4e1a",
  "start_id": "s-7f3c",
  "agent": "builder-a",
  "run": "a1f3",
  "role": "builder",
  "task": "#12", "pr": 41,
  "kind": "final",
  "started_at": "2026-11-01T10:00:00Z", "ended_at": "2026-11-01T11:30:00Z",
  "end": "done",
  "tokens": {"read": 21000, "written": 9000, "cache_read": 1800000, "cache_write": 140000, "reasoning": 0},
  "models": [{"model": "claude-opus-5", "read": 21000, "written": 9000, "cache_read": 1800000, "cache_write": 140000}],
  "cost": {"micros": 4120000, "currency": "USD", "estimate": true},
  "plan": [{"window": "five_hour", "used_percent": 23.5, "resets_at": "2026-11-01T14:20:00Z"}],
  "steps": 84,
  "review": {"findings": {"high": 0, "medium": 2, "low": 1}},
  "source": "claude-code-hook"
}`

func n(v int64) *int64 { return &v }

func TestExampleParsesAndValidates(t *testing.T) {
	r, err := Parse([]byte(example), now)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p := r.Validate(now); len(p) != 0 {
		t.Fatalf("Validate: %q", p)
	}
	if r.Repo != "owner/name" || r.ReportID != "0b9c4e1a" || r.StartID != "s-7f3c" || r.PR != 41 || r.Kind != "final" {
		t.Errorf("top-level fields not read: %+v", r)
	}
	if *r.Tokens.Read != 21000 || *r.Tokens.CacheRead != 1800000 || *r.Tokens.Reasoning != 0 {
		t.Errorf("tokens not read: %+v", r.Tokens)
	}
	if len(r.Models) != 1 || r.Models[0].Model != "claude-opus-5" || *r.Models[0].CacheWrite != 140000 || r.Models[0].Reasoning != nil {
		t.Errorf("models not read: %+v", r.Models)
	}
	if r.Cost == nil || *r.Cost.Micros != 4120000 || r.Cost.Currency != "USD" || !r.Cost.Estimate {
		t.Errorf("cost not read: %+v", r.Cost)
	}
	if len(r.Plan) != 1 || *r.Plan[0].UsedPercent != 23.5 || r.Plan[0].ResetsAt != "2026-11-01T14:20:00Z" {
		t.Errorf("plan not read (or clamped when it shouldn't be): %+v", r.Plan)
	}
	if *r.Steps != 84 || r.Review.Findings.Medium != 2 || r.Source != "claude-code-hook" {
		t.Errorf("steps, review or source not read: %+v", r)
	}
}

func TestMinimalReport(t *testing.T) {
	r, err := Parse([]byte(`{"repo":"acme/app","report_id":"r1","tokens":{"written":0}}`), now)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if p := r.Validate(now); len(p) != 0 {
		t.Fatalf("a report with repo, report_id and one count (even 0) should pass: %q", p)
	}
}

// TestJSONFieldNames checks the Go type writes exactly the design's names.
func TestJSONFieldNames(t *testing.T) {
	r, err := Parse([]byte(example), now)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(example), &want); err != nil {
		t.Fatal(err)
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	// Findings always write all three severities; the example has all three.
	if !bytes.Equal(g, w) {
		t.Errorf("round trip changed the report:\n got %s\nwant %s", g, w)
	}
}

func TestParseRefusals(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string // all must appear in the error
	}{
		{"unknown fields are all named", `{"repo":"a/b","report_id":"r","tokens":{"read":1,"input":2},"colour":"red","models":[{"model":"m","read":1,"extra":true}]}`,
			[]string{`"colour"`, `"tokens.input"`, `"models[0].extra"`, "Remove them"}},
		{"keys must match exactly", `{"REPO":"a/b","report_id":"r","tokens":{"read":1}}`, []string{`"REPO"`}},
		{"not JSON", `{"repo":`, []string{"isn't valid JSON"}},
		{"not an object", `[1,2]`, []string{"one JSON object"}},
		{"two objects", `{"repo":"a/b"} {"repo":"c/d"}`, []string{"isn't valid JSON"}},
		{"count not a whole number", `{"repo":"a/b","report_id":"r","tokens":{"read":1.5}}`, []string{`"tokens.read"`, "whole number"}},
		{"count over int64", `{"repo":"a/b","report_id":"r","tokens":{"read":99999999999999999999}}`, []string{"whole number"}},
		{"model count not a number", `{"repo":"a/b","report_id":"r","tokens":{"read":1},"models":[{"model":"m","read":"x"}]}`, []string{`"models[0].read"`, "whole number"}},
		{"second model's count not a number", `{"repo":"a/b","report_id":"r","tokens":{"read":1},"models":[{"model":"m","read":1},{"model":"n","written":true}]}`, []string{`"models[1].written"`, "whole number"}},
		{"nested object field", `{"repo":"a/b","report_id":"r","tokens":{"read":1},"review":{"findings":{"high":"2"}}}`, []string{`"review.findings.high"`}},
		{"repo not text", `{"repo":5,"report_id":"r","tokens":{"read":1}}`, []string{`"repo"`, "text"}},
		{"too large", `{"repo":"a/b","report_id":"r","run":"` + strings.Repeat("x", MaxReportBytes) + `","tokens":{"read":1}}`, []string{"bytes"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.in), now)
			if err == nil {
				t.Fatal("Parse accepted it")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q doesn't contain %q", err, w)
				}
			}
		})
	}
}

func valid() Report {
	return Report{Repo: "acme/app", ReportID: "r1", Tokens: Tokens{Read: n(10)}}
}

func TestValidateRefusals(t *testing.T) {
	models := func(k int) []ModelTokens {
		m := make([]ModelTokens, k)
		for i := range m {
			m[i] = ModelTokens{Model: fmt.Sprintf("model-%d", i), Tokens: Tokens{Read: n(1)}}
		}
		return m
	}
	tests := []struct {
		name   string
		change func(*Report)
		want   string
	}{
		{"missing repo", func(r *Report) { r.Repo = "" }, `"repo" is missing`},
		{"repo not owner/name", func(r *Report) { r.Repo = "acme" }, `"repo" must be`},
		{"repo with dot-dot", func(r *Report) { r.Repo = "acme/.." }, `"repo" must be`},
		{"repo with three parts", func(r *Report) { r.Repo = "a/b/c" }, `"repo" must be`},
		{"missing report_id", func(r *Report) { r.ReportID = "" }, `"report_id" is missing`},
		{"bad report_id", func(r *Report) { r.ReportID = "has space" }, `"report_id" must be`},
		{"no token count", func(r *Report) { r.Tokens = Tokens{} }, "no token count"},
		{"bad role", func(r *Report) { r.Role = "merger" }, `"role" must be one of builder, reviewer, planner or other`},
		{"bad kind", func(r *Report) { r.Kind = "partial" }, `"kind" must be one of final or snapshot`},
		{"bad end", func(r *Report) { r.End = "crashed" }, `"end" must be one of`},
		{"count over 10^10", func(r *Report) { r.Tokens.CacheRead = n(MaxCount + 1) }, `"tokens.cache_read" must be a whole number from 0 to 10000000000`},
		{"negative count", func(r *Report) { r.Tokens.Written = n(-1) }, `"tokens.written" must be`},
		{"model count over 10^10", func(r *Report) { r.Models = []ModelTokens{{Model: "m", Tokens: Tokens{Read: n(MaxCount + 1)}}} }, `"models[0].read" must be`},
		{"a 9th model", func(r *Report) { r.Models = models(9) }, `"models" has 9 entries; at most 8`},
		{"bad model name", func(r *Report) { r.Models = []ModelTokens{{Model: "claude opus", Tokens: Tokens{Read: n(1)}}} }, `"models[0].model" must be`},
		{"model name too long", func(r *Report) { r.Models = []ModelTokens{{Model: strings.Repeat("m", 101)}} }, `"models[0].model" must be`},
		{"missing model name", func(r *Report) { r.Models = []ModelTokens{{Tokens: Tokens{Read: n(1)}}} }, `"models[0].model" is missing`},
		{"bad source", func(r *Report) { r.Source = "Claude-Code" }, `"source" must be`},
		{"source too long", func(r *Report) { r.Source = strings.Repeat("s", 41) }, `"source" must be`},
		{"5 plan windows", func(r *Report) { r.Plan = make([]PlanWindow, 5) }, `"plan" has 5 entries; at most 4`},
		{"bad window name", func(r *Report) { r.Plan = []PlanWindow{{Window: "Five Hour"}} }, `"plan[0].window" must be`},
		{"used_percent over 100", func(r *Report) { p := 101.0; r.Plan = []PlanWindow{{Window: "w", UsedPercent: &p}} }, `"plan[0].used_percent"`},
		{"resets_at not RFC 3339", func(r *Report) { r.Plan = []PlanWindow{{Window: "w", ResetsAt: "1730460000"}} }, `"plan[0].resets_at" must be an RFC 3339 time`},
		{"bad start_id", func(r *Report) { r.StartID = "start-1" }, `"start_id" must be`},
		{"bad agent", func(r *Report) { r.Agent = "builder a" }, `"agent" must be`},
		{"run with a line break", func(r *Report) { r.Run = "a\nb" }, `"run" must be`},
		{"bad task", func(r *Report) { r.Task = "fix the login" }, `"task" must be`},
		{"negative pr", func(r *Report) { r.PR = -1 }, `"pr" must be`},
		{"bad started_at", func(r *Report) { r.StartedAt = "yesterday" }, `"started_at" must be`},
		{"started_at in the future", func(r *Report) { r.StartedAt = "2026-11-01T12:05:01Z" }, `"started_at" is in the future. Send the time the run really started`},
		{"ended_at in the future", func(r *Report) { r.EndedAt = "2030-01-01T00:00:00Z" }, `"ended_at" is in the future. Send the time the run really ended`},
		{"ended before started", func(r *Report) { r.StartedAt, r.EndedAt = "2026-11-01T11:00:00Z", "2026-11-01T10:00:00Z" }, `"ended_at" is before`},
		{"cost without micros", func(r *Report) { r.Cost = &Cost{Currency: "USD"} }, `"cost.micros" is missing`},
		{"bad currency", func(r *Report) { r.Cost = &Cost{Micros: n(1), Currency: "usd"} }, `"cost.currency"`},
		{"steps over 10^10", func(r *Report) { r.Steps = n(MaxCount + 1) }, `"steps" must be`},
		{"negative findings", func(r *Report) { r.Review = &Review{Findings: &Findings{Low: -1}} }, `"review.findings.low" must be`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := valid()
			tc.change(&r)
			p := r.Validate(now)
			if len(p) == 0 {
				t.Fatal("Validate accepted it")
			}
			if !strings.Contains(strings.Join(p, "\n"), tc.want) {
				t.Errorf("problems %q don't contain %q", p, tc.want)
			}
		})
	}
}

func TestValidateAcceptsLimits(t *testing.T) {
	r := valid()
	r.Tokens = Tokens{Read: n(0), Written: n(MaxCount)}
	r.Models = make([]ModelTokens, MaxModels)
	for i := range r.Models {
		r.Models[i] = ModelTokens{Model: "org/model-4.5:latest@2026", Tokens: Tokens{Read: n(1)}}
	}
	r.Models[0].Model = strings.Repeat("m", 100)
	r.Plan = []PlanWindow{{Window: "five_hour"}, {Window: "seven_day"}, {Window: "a.b-c_d"}, {Window: strings.Repeat("w", 40)}}
	r.Source = strings.Repeat("s", 40)
	r.Role, r.Kind, r.End = "other", "final", "plan_limit"
	r.StartID, r.Agent, r.Task, r.PR = "s-7f3c", "octo-owner/builder-c", "fix-login", 7
	if p := r.Validate(now); len(p) != 0 {
		t.Errorf("Validate refused a report at the limits: %q", p)
	}
}

func TestResetsAtClamped(t *testing.T) {
	tests := []struct {
		window, resets, want string
	}{
		{"five_hour", "2026-11-01T16:00:00Z", "2026-11-01T16:00:00Z"},           // within 5 h: kept
		{"five_hour", "2026-11-01T18:00:00Z", "2026-11-01T17:00:00Z"},           // 6 h: clamped to 5 h
		{"five_hour", "2026-11-01T09:00:00-05:00", "2026-11-01T09:00:00-05:00"}, // offsets kept when within
		{"five_hour", "2026-11-01T15:00:00-05:00", "2026-11-01T17:00:00Z"},      // 8 h with an offset: clamped, in UTC
		{"seven_day", "2026-11-05T12:00:00Z", "2026-11-05T12:00:00Z"},           // within 7 days: kept
		{"seven_day", "2026-11-20T12:00:00Z", "2026-11-08T12:00:00Z"},           // 19 days: clamped to 7
		{"weekly_opus", "2027-01-01T00:00:00Z", "2026-11-08T12:00:00Z"},         // any other name: 7 days
		{"five_hour", "2026-11-01T11:00:00Z", "2026-11-01T11:00:00Z"},           // in the past: kept
	}
	for _, tc := range tests {
		t.Run(tc.window+" "+tc.resets, func(t *testing.T) {
			in := fmt.Sprintf(`{"repo":"a/b","report_id":"r","tokens":{"read":1},"plan":[{"window":%q,"resets_at":%q}]}`, tc.window, tc.resets)
			r, err := Parse([]byte(in), now)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Plan[0].ResetsAt; got != tc.want {
				t.Errorf("Parse: resets_at = %s, want %s", got, tc.want)
			}
			if p := r.Validate(now); len(p) != 0 {
				t.Errorf("a clamped time should not be refused: %q", p)
			}

			// A report built in code is clamped by Validate too.
			built := valid()
			built.Plan = []PlanWindow{{Window: tc.window, ResetsAt: tc.resets}}
			built.Validate(now)
			if got := built.Plan[0].ResetsAt; got != tc.want {
				t.Errorf("Validate: resets_at = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestUsage(t *testing.T) {
	r, err := Parse([]byte(example), now)
	if err != nil {
		t.Fatal(err)
	}
	r.Tokens.Reasoning = n(1000)
	w := DefaultWeights()
	if (w != Weights{Read: 1, CacheWrite: 1.25, CacheRead: 0.1, Written: 5, Reasoning: 5}) {
		t.Fatalf("DefaultWeights = %+v", w)
	}
	// 21000×1 + 140000×1.25 + 1800000×0.1 + 9000×5 + 1000×5
	want := 21000 + 175000 + 180000 + 45000 + 5000.0
	if got := Usage(r, w); math.Abs(got-want) > 1e-6 {
		t.Errorf("Usage with default weights = %v, want %v", got, want)
	}
	w.Reasoning = 0
	if got := Usage(r, w); math.Abs(got-(want-5000)) > 1e-6 {
		t.Errorf("Usage with reasoning 0 = %v, want %v", got, want-5000)
	}
	// Counts that aren't known add nothing.
	if got := Usage(Report{Tokens: Tokens{Written: n(2)}}, DefaultWeights()); got != 10 {
		t.Errorf("Usage with only written = %v, want 10", got)
	}
}

func TestFieldPath(t *testing.T) {
	for in, want := range map[string]string{
		"repo": "repo", "tokens.read": "tokens.read", "models.0.read": "models[0].read", "models.12.Tokens.read": "models[12].read",
		"models.Tokens.read": "models.read", "plan.3.window": "plan[3].window", "review.findings.high": "review.findings.high",
	} {
		if got := fieldPath(in); got != want {
			t.Errorf("fieldPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunHash(t *testing.T) {
	a := RunHash("session-a1f3")
	if a != RunHash("session-a1f3") {
		t.Error("RunHash is not stable")
	}
	if a == RunHash("session-a1f4") {
		t.Error("different runs hash the same")
	}
	if len(a) != 16 {
		t.Errorf("RunHash is %d bytes, want 16", len(a))
	}
	// First 16 bytes of SHA-256("abc").
	want := [16]byte{0xba, 0x78, 0x16, 0xbf, 0x8f, 0x01, 0xcf, 0xea, 0x41, 0x41, 0x40, 0xde, 0x5d, 0xae, 0x22, 0x23}
	if got := RunHash("abc"); got != want {
		t.Errorf("RunHash(abc) = %x, want %x", got, want)
	}
}

// A run stopped by the code host's limit reports end code_host_limit,
// optionally with resets_at (#719).
func TestCodeHostLimit(t *testing.T) {
	base := `{"repo": "acme/app", "report_id": "r1", "tokens": {"read": 1}, "kind": "final", "end": "code_host_limit"%s}`
	r, err := Parse([]byte(fmt.Sprintf(base, `, "resets_at": "2026-11-01T12:40:00Z"`)), now)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.Validate(now); len(p) != 0 {
		t.Fatalf("Validate: %q", p)
	}
	if until, ok := r.CodeHostLimitUntil(now); !ok || !until.Equal(now.Add(40*time.Minute)) {
		t.Fatalf("until %v, %v", until, ok)
	}

	// Without resets_at (or with one already past): an hour.
	r, _ = Parse([]byte(fmt.Sprintf(base, "")), now)
	if until, ok := r.CodeHostLimitUntil(now); !ok || !until.Equal(now.Add(CodeHostWait)) {
		t.Fatalf("no resets_at: until %v, %v", until, ok)
	}
	r, _ = Parse([]byte(fmt.Sprintf(base, `, "resets_at": "2026-11-01T11:00:00Z"`)), now)
	if until, _ := r.CodeHostLimitUntil(now); !until.Equal(now.Add(CodeHostWait)) {
		t.Fatalf("past resets_at: until %v", until)
	}

	// Far ahead: clamped to a day.
	r, _ = Parse([]byte(fmt.Sprintf(base, `, "resets_at": "2027-01-01T00:00:00Z"`)), now)
	if r.ResetsAt != "2026-11-02T12:00:00Z" {
		t.Fatalf("not clamped: %q", r.ResetsAt)
	}
	if until, _ := r.CodeHostLimitUntil(now); !until.Equal(now.Add(MaxCodeHostWait)) {
		t.Fatalf("clamped until %v", until)
	}

	// Any other end isn't a code host limit.
	r, _ = Parse([]byte(`{"repo": "acme/app", "report_id": "r1", "tokens": {"read": 1}, "kind": "final", "end": "plan_limit", "resets_at": "2026-11-01T12:40:00Z"}`), now)
	if _, ok := r.CodeHostLimitUntil(now); ok {
		t.Fatal("plan_limit counted as a code host limit")
	}
	r, _ = Parse([]byte(fmt.Sprintf(base, `, "resets_at": "soon"`)), now)
	if p := r.Validate(now); len(p) != 1 || !strings.Contains(p[0], "RFC 3339") {
		t.Fatalf("Validate bad time: %q", p)
	}
}

// "end" is for the final report (docs/usage.md): a snapshot or a report
// with no kind that carries one is refused with what to do instead (#1405,
// #1440), since only a final report ends a run.
func TestValidateEndOnlyOnFinal(t *testing.T) {
	for _, tc := range []struct {
		kind, end string
		ok        bool
	}{
		{"final", EndCodeHostLimit, true},
		{"final", "", true},
		{"", "", true},
		{"", EndCodeHostLimit, false},
		{"", "done", false},
		{"snapshot", "", true},
		{"snapshot", EndCodeHostLimit, false},
		{"snapshot", "done", false},
	} {
		r := valid()
		r.Kind, r.End = tc.kind, tc.end
		p := r.Validate(now)
		if tc.ok != (len(p) == 0) {
			t.Errorf("kind %q, end %q: problems %q, want ok %v", tc.kind, tc.end, p, tc.ok)
		}
		if !tc.ok && (len(p) != 1 || !strings.Contains(p[0], `"kind": "final"`)) {
			t.Errorf("kind %q, end %q: %q doesn't say to send it on the final report", tc.kind, tc.end, p)
		}
	}
}

func TestValidateAcceptsTimesWithinSlack(t *testing.T) {
	r := valid()
	r.StartedAt, r.EndedAt = "2026-11-01T12:04:00Z", "2026-11-01T12:05:00Z"
	if p := r.Validate(now); len(p) != 0 {
		t.Errorf("times within the slack refused: %q", p)
	}
}

// Every task name Mergepace hands out is a task a report may carry.
func TestTaskNamesMergepaceHandsOutAreAccepted(t *testing.T) {
	t.Parallel()
	for _, task := range []string{"", "#12", "mergepace:fix-main", "mergepace:docs-guide", "LIN-482", "mp-7f3c1a", "feat/6580-x"} {
		r := valid()
		r.Task = task
		if p := r.Validate(now); len(p) != 0 {
			t.Errorf("task %q refused: %q", task, p)
		}
	}
}

// A run out of its own plan's credits says when they come back with
// resets_at, kept to at most a week ahead; an end that isn't a limit can't
// (#1472).
func TestPlanLimitTakesResetsAt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ end, resets, kept, refused string }{
		{EndPlanLimit, "2026-11-01T15:45:00Z", "2026-11-01T15:45:00Z", ""},
		{EndPlanLimit, "2026-11-04T12:00:00Z", "2026-11-04T12:00:00Z", ""}, // over a day away: tried daily until then
		{EndPlanLimit, "2027-01-01T00:00:00Z", "2026-11-08T12:00:00Z", ""},
		{EndPlanLimit, "", "", ""},
		{EndPlanLimit, "soon", "soon", "RFC 3339"},
		{"done", "2026-11-01T15:45:00Z", "2026-11-01T15:45:00Z", `"resets_at" goes only with "end": "code_host_limit" or "plan_limit"`},
	} {
		r := Report{Repo: "acme/app", ReportID: "r1", Kind: "final", End: c.end, ResetsAt: c.resets}
		read := int64(1)
		r.Tokens.Read = &read
		problems := strings.Join(r.Validate(now), "; ")
		if r.ResetsAt != c.kept || (problems == "") != (c.refused == "") || !strings.Contains(problems, c.refused) {
			t.Errorf("%s %q: kept %q, problems %q; want %q, %q", c.end, c.resets, r.ResetsAt, problems, c.kept, c.refused)
		}
	}
}

// #1736: a final report with end plan_limit may name the provider whose
// account refused, as a short fixed-form name; any other end, and any other
// form, is refused, and the refusal never repeats what was sent.
func TestProviderOnlyWithPlanLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		end, provider string
		want          string // "" accepted, else part of the refusal
	}{
		{EndPlanLimit, "acme", ""},
		{EndPlanLimit, "acme-ai_2", ""},
		{EndPlanLimit, strings.Repeat("a", 40), ""},
		{EndPlanLimit, "", ""},
		{EndPlanLimit, strings.Repeat("a", 41), `"provider" must be`},
		{EndPlanLimit, "Acme", `"provider" must be`},
		{EndPlanLimit, "-acme", `"provider" must be`},
		{EndPlanLimit, "acme <b>", `"provider" must be`},
		{EndPlanLimit, "sk-ant-key.value", `"provider" must be`},
		{"done", "acme", `"provider" goes only with "end": "plan_limit"`},
		{EndCodeHostLimit, "acme", `"provider" goes only with "end": "plan_limit"`},
	} {
		raw := fmt.Sprintf(`{"repo": "acme/app", "report_id": "r1", "tokens": {"read": 1}, "kind": "final", "end": %q, "provider": %q}`, c.end, c.provider)
		r, err := Parse([]byte(raw), now)
		if err != nil {
			t.Fatalf("%q: %v", c.provider, err)
		}
		p := r.Validate(now)
		switch {
		case c.want == "" && len(p) != 0:
			t.Errorf("%s %q refused: %q", c.end, c.provider, p)
		case c.want != "" && (len(p) != 1 || !strings.Contains(p[0], c.want)):
			t.Errorf("%s %q: %q, want %q", c.end, c.provider, p, c.want)
		case c.want != "" && c.provider != "acme" && strings.Contains(p[0], c.provider):
			t.Errorf("the refusal repeats what was sent: %q", p[0])
		}
		if c.want == "" && r.Provider != c.provider {
			t.Errorf("provider %q read as %q", c.provider, r.Provider)
		}
	}
}
