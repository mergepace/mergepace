// Package tierread reads a connection's size (its tier) from the model in
// its runs' usage reports, and says when a lighter connection would save
// tokens (docs/design/simple, "Agents and tokens", points 1 and 2; #21).
//
// A connection nobody gave a size to is read, not asked: the model of its
// newest usage report, mapped to a tier by the agent adapters' presets
// (agent.TierOfModel), is saved for it, and the dispatcher and the pages
// use that saved size. Until a report arrives, and for a model no adapter
// knows, it counts as standard. A size a person picked is never changed,
// and nothing here ever makes a strong task run on a connection read as
// lighter: the dispatcher's "upward only" rule decides from these sizes.
//
// Every decision is a count or a comparison of saved facts; no model is
// asked and no other service is read.
package tierread

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

// Tier names, weakest first (launcher.Launcher.Tier's values).
const (
	Light    = "light"
	Standard = "standard"
	Strong   = "strong"
)

// FromModels is the size one report's models say: the tier of the model
// with the most tokens (the run's own model; a helper model it called
// counts less), "" when no adapter knows that model. ok is false when the
// report names no model, so it says nothing and the saved size stays.
// tierOf maps a model to a tier (agent.TierOfModel).
func FromModels(models []usage.ModelTokens, tierOf func(model string) string) (tier, model string, ok bool) {
	var best int64 = -1
	for _, m := range models {
		if m.Model == "" {
			continue
		}
		n := Total(m.Tokens)
		if n > best || (n == best && m.Model < model) {
			best, model = n, m.Model
		}
	}
	if model == "" {
		return "", "", false
	}
	tier = tierOf(model)
	if !valid(tier) {
		tier = ""
	}
	return tier, model, true
}

// Total is every token count in t added up; a count not known adds 0.
func Total(t usage.Tokens) int64 {
	var n int64
	for _, p := range []*int64{t.Read, t.Written, t.CacheRead, t.CacheWrite, t.Reasoning} {
		if p != nil && *p > 0 {
			n += *p
		}
	}
	return n
}

// Saver keeps the size read for the launcher a start went through
// (*store.DB has it).
type Saver interface {
	// NoteTierRead saves tier and model for the launcher of repo's start
	// startID, read from a report received at at, unless a newer report's
	// is already saved. It reports whether it saved.
	NoteTierRead(ctx context.Context, repo, startID, tier, model string, at time.Time) (bool, error)
}

// Note saves the size a new usage report says for the connection of its
// start: nothing for a report with no start or no model. It saves only;
// whether the size is used is Apply's.
func Note(ctx context.Context, s Saver, r usage.Report, at time.Time, tierOf func(string) string) error {
	if s == nil || r.StartID == "" {
		return nil
	}
	tier, model, ok := FromModels(r.Models, tierOf)
	if !ok {
		return nil
	}
	_, err := s.NoteTierRead(ctx, r.Repo, r.StartID, tier, model, at)
	return err
}

// Reader reads the saved sizes of launchers by their IDs (*store.DB has
// it): only those nobody picked a size for, so a picked size is never
// answered over. A launcher with no size read isn't in the map, and one
// read as a model no adapter knows is there as "".
type Reader interface {
	TiersRead(ctx context.Context, ids []string) (map[string]string, error)
}

// unpicked reports whether l's tier may be one nobody picked: "" or
// standard (what the store saves when none was given). A light or strong
// tier is always a person's pick.
func unpicked(l launcher.Launcher) bool { return l.Tier == "" || l.Tier == Standard }

// Apply is ls with each launcher in read given the size read for it, as
// long as its own tier may be unpicked (a light or strong one stays as it
// is). One read as a model no adapter knows, and one not in read, keeps its
// tier: standard when it has none (launcher.TierOf). ls itself isn't
// changed. read comes from Reader, which leaves out the launchers whose
// size a person picked.
func Apply(ls []launcher.Launcher, read map[string]string) []launcher.Launcher {
	if len(read) == 0 {
		return ls
	}
	out := slices.Clone(ls)
	for i := range out {
		if !unpicked(out[i]) {
			continue
		}
		if t := read[out[i].ID]; valid(t) {
			out[i].Tier = t
		}
	}
	return out
}

// Read is Apply with the sizes r has for ls. When they can't be read, ls
// is answered as it is: each launcher with no size picked counts as
// standard, which never lets a strong task run on a lighter one (fail
// closed).
func Read(ctx context.Context, r Reader, ls []launcher.Launcher) ([]launcher.Launcher, error) {
	if r == nil {
		return ls, nil
	}
	var ids []string
	for _, l := range ls {
		if unpicked(l) {
			ids = append(ids, l.ID)
		}
	}
	if len(ids) == 0 {
		return ls, nil
	}
	read, err := r.TiersRead(ctx, ids)
	if err != nil {
		return ls, err
	}
	return Apply(ls, read), nil
}

// valid reports whether t is a tier.
func valid(t string) bool { return t == Light || t == Standard || t == Strong }

// rank is t's place, weakest first; anything else counts as standard.
func rank(t string) int {
	switch t {
	case Light:
		return 0
	case Strong:
		return 2
	}
	return 1
}

// Week is a repository's builder runs of the last week, by the tier of
// their work (launcher.Start.WorkTier, "" counted as standard), read from
// saved starts and usage reports.
type Week struct {
	// Starts is how many builder starts each tier had.
	Starts map[string]int
	// Reported is how many of them sent a final usage report, and Tokens
	// those reports' tokens added up (Total).
	Reported map[string]int
	Tokens   map[string]int64
	// FirstReport is when the repository's oldest usage report still kept
	// was received; zero when there is none.
	FirstReport time.Time
}

// WeekLong is how long usage must have been reported before a suggestion
// is made, and how far back Week counts.
const WeekLong = 7 * 24 * time.Hour

// DismissFor is how long "Dismiss" hides the suggestion.
const DismissFor = 30 * 24 * time.Hour

// Suggestion is the one line Team › Your agents may show: about Tokens
// tokens a week would be saved if the week's light tasks ran on a light
// connection.
type Suggestion struct {
	Tokens int64
}

// Line is the suggestion in the page's words.
func (s Suggestion) Line() string {
	return "Small tasks could run on a lighter model: about " + usage.Short(s.Tokens) + " tokens a week"
}

// Suggest is the suggestion for a repository whose builder connections
// have the sizes builders (launcher.TierOf, after Apply), at now, or ok
// false when there is none to make:
//   - before a week of usage reports (w.FirstReport within WeekLong);
//   - while it is dismissed (dismissedUntil after now);
//   - when a builder connection is already light, or there is none;
//   - when light tasks were fewer than a quarter of the week's builder
//     starts;
//   - when the week has no reported run of light work or of the weakest
//     connection's size, or the light ones used as many tokens or more.
//
// The number is the measured difference per run between work of the
// weakest builder connection's size and light work, times the week's
// light starts (the design's "measured difference between light and the
// connection's own size per task, times last week's light starts").
func Suggest(w Week, builders []string, dismissedUntil, now time.Time) (Suggestion, bool) {
	if w.FirstReport.IsZero() || now.Sub(w.FirstReport) < WeekLong || now.Before(dismissedUntil) || len(builders) == 0 {
		return Suggestion{}, false
	}
	weakest := slices.MinFunc(builders, func(a, b string) int { return cmp.Compare(rank(a), rank(b)) })
	if rank(weakest) == rank(Light) {
		return Suggestion{}, false
	}
	conn := Standard
	if rank(weakest) == rank(Strong) {
		conn = Strong
	}
	total := 0
	for _, n := range w.Starts {
		total += n
	}
	light := w.Starts[Light]
	if total == 0 || light*4 < total {
		return Suggestion{}, false
	}
	if w.Reported[Light] == 0 || w.Reported[conn] == 0 {
		return Suggestion{}, false
	}
	perLight := w.Tokens[Light] / int64(w.Reported[Light])
	perConn := w.Tokens[conn] / int64(w.Reported[conn])
	if perConn <= perLight {
		return Suggestion{}, false
	}
	return Suggestion{Tokens: (perConn - perLight) * int64(light)}, true
}
