package prompttest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// CaseReport is one case's result over its runs.
type CaseReport struct {
	Name    string   `json:"name"`
	Title   string   `json:"title"`
	Runs    int      `json:"runs"`
	Passed  int      `json:"passed"`
	Failed  string   `json:"failed,omitempty"` // what failed, in one line (the first failure)
	Seconds float64  `json:"seconds"`          // all its runs together
	Tokens  *int64   `json:"tokens,omitempty"` // nil when the agent's output has none
	Costs   []Cost   `json:"costs,omitempty"`  // all its runs together, one per currency; none when no run gave a cost
	Fails   []string `json:"fails,omitempty"`
}

// Report is the whole session's.
type Report struct {
	Agent       string       `json:"agent"`
	Model       string       `json:"model,omitempty"` // "" when not known
	TextVersion string       `json:"role_text_version"`
	Texts       string       `json:"texts,omitempty"` // the --texts folder, when used
	Costs       []Cost       `json:"costs,omitempty"` // all runs of all cases together, one per currency
	Runs        int          `json:"runs"`            // all runs of all cases
	Cases       []CaseReport `json:"cases"`
}

// RunAll runs each case cfg.Runs times, one run after another.
func RunAll(ctx context.Context, cfg Config, agentName string, cases []Case) (Report, error) {
	rep := Report{Agent: agentName}
	var versions []string
	for _, c := range cases {
		w := c.World()
		_, v, err := RoleText(w.Role, w.Repo, cfg.Texts)
		if err != nil {
			return rep, err
		}
		versions = append(versions, w.Role+" "+v)
	}
	rep.TextVersion = strings.Join(unique(versions), ", ")
	all := costSum{}
	for _, c := range cases {
		cr := CaseReport{Name: c.Name, Title: c.Title, Runs: cfg.Runs}
		var took time.Duration
		var tokens int64
		var hasTokens bool
		sum := costSum{}
		for i := 0; i < cfg.Runs; i++ {
			if err := ctx.Err(); err != nil {
				return rep, err
			}
			r := RunCase(ctx, cfg, c, i)
			took += r.Duration
			rep.Runs++
			sum.add(r.Cost)
			if r.HasUsage {
				hasTokens, tokens = true, tokens+r.Tokens
			}
			if r.Model != "" {
				rep.Model = r.Model
			}
			if r.Passed {
				cr.Passed++
				continue
			}
			cr.Fails = append(cr.Fails, r.Failed)
			if cr.Failed == "" {
				cr.Failed = r.Failed
			}
		}
		cr.Seconds = took.Seconds()
		cr.Costs = sum.list()
		all.merge(cr.Costs)
		if hasTokens {
			cr.Tokens = &tokens
		}
		rep.Cases = append(rep.Cases, cr)
	}
	rep.Costs = all.list()
	return rep, nil
}

func unique(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// WriteText prints the report for a person.
func (r Report) WriteText(w io.Writer) {
	model := r.Model
	if model == "" {
		model = "model not known"
	}
	fmt.Fprintf(w, "Agent: %s (%s). Role text: %s", r.Agent, model, r.TextVersion)
	if r.Texts != "" {
		fmt.Fprintf(w, " (from %s)", r.Texts)
	}
	fmt.Fprintln(w, ".")
	for _, c := range r.Cases {
		tokens := "tokens not in its output"
		if c.Tokens != nil {
			tokens = fmt.Sprintf("%d tokens", *c.Tokens)
		}
		fmt.Fprintf(w, "\n%s: passed %d of %d runs, %.0f seconds, %s, %s\n", c.Title, c.Passed, c.Runs, c.Seconds, tokens, costText(c.Costs, c.Runs))
		if c.Failed != "" {
			fmt.Fprintf(w, "  Failed: %s\n", c.Failed)
		}
	}
	fmt.Fprintf(w, "\nAll runs: %s.\n", costText(r.Costs, r.Runs))
}

// WriteJSON prints the same as one JSON line.
func (r Report) WriteJSON(w io.Writer) error { return json.NewEncoder(w).Encode(r) }
