package prompttest

import (
	"fmt"
	"sort"

	"github.com/mergepace/mergepace/internal/usage"
)

// Cost is the cost the agent's own output gave for some runs, in one
// currency, in millionths of it.
type Cost struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency"`
	Estimate bool   `json:"estimate,omitempty"` // the agent's own estimate, not money charged
	Runs     int    `json:"runs"`               // how many runs gave it
}

// costSum adds costs per currency: two currencies are never added together.
type costSum map[string]*Cost

// add counts one run's cost; a nil cost or one without a figure counts nothing.
func (s costSum) add(c *usage.Cost) {
	if c == nil || c.Micros == nil || *c.Micros < 0 {
		return
	}
	cur := s[c.Currency]
	if cur == nil {
		cur = &Cost{Currency: c.Currency}
		s[c.Currency] = cur
	}
	cur.Micros += *c.Micros
	cur.Runs++
	// One figure that isn't marked an estimate is enough to say so of none.
	if cur.Runs == 1 {
		cur.Estimate = c.Estimate
	} else {
		cur.Estimate = cur.Estimate && c.Estimate
	}
}

// merge adds another sum's figures.
func (s costSum) merge(costs []Cost) {
	for _, c := range costs {
		cur := s[c.Currency]
		if cur == nil {
			cp := c
			s[c.Currency] = &cp
			continue
		}
		cur.Micros += c.Micros
		cur.Runs += c.Runs
		cur.Estimate = cur.Estimate && c.Estimate
	}
}

// list is the sum as a list, in currency order; nil when no run had a cost.
func (s costSum) list() []Cost {
	var out []Cost
	for _, c := range s {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out
}

// costText says what the runs cost, for a person: "about US$0.84 (the agent's
// own estimate), from 2 of 3 runs". Never a 0 for a cost that isn't known.
func costText(costs []Cost, runs int) string {
	if len(costs) == 0 {
		return "cost not in its output"
	}
	s := ""
	for i, c := range costs {
		if i > 0 {
			s += " and "
		}
		s += costAmount(c)
		if c.Runs < runs || len(costs) > 1 {
			s += fmt.Sprintf(" from %d of %d runs", c.Runs, runs)
		}
	}
	return s
}

func costAmount(c Cost) string {
	sym := c.Currency + " "
	switch c.Currency {
	case "USD":
		sym = "US$"
	case "":
		sym = ""
	}
	amount := fmt.Sprintf("%s%.2f", sym, float64(c.Micros)/1e6)
	if c.Estimate {
		return "about " + amount + " (the agent's own estimate)"
	}
	return amount
}
