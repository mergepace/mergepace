package settings

import (
	"fmt"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// A usage preset is one answer to "How much can agents use?" (launch
// design, #708): it sets the most agents at once (max_agents), the agent
// starts a day (daily_starts) and the reviewers at once (review.parallel)
// in one step. Tiers and a usage budget per window wait for the usage
// settings (#338, #339): no such setting exists to set yet.
const (
	UsageSmall  = "small"
	UsageMedium = "medium"
	UsageLarge  = "large"
	// UsageCustom is no preset: the three values are set one by one.
	UsageCustom = "custom"
)

// UsagePreset is the values one preset sets.
type UsagePreset struct {
	Key, Name, Hint                   string
	MaxAgents, DailyStarts, Reviewers int
}

// UsagePresets are the presets, from the smallest. Normal is today's
// defaults, so nothing changes for a repository that never changed them.
var UsagePresets = []UsagePreset{
	{Key: UsageSmall, Name: "Low", Hint: "For a small plan or one key with a spending limit.", MaxAgents: 2, DailyStarts: 10, Reviewers: 1},
	{Key: UsageMedium, Name: "Normal", Hint: "For a team on a standard plan.", MaxAgents: 8, DailyStarts: 24, Reviewers: DefaultReviewParallel},
	{Key: UsageLarge, Name: "High", Hint: "For a large plan.", MaxAgents: 20, DailyStarts: 200, Reviewers: 3},
}

// UsageByKey is the preset with key, or false for "custom" and anything
// unknown.
func UsageByKey(key string) (UsagePreset, bool) {
	for _, p := range UsagePresets {
		if p.Key == key {
			return p, true
		}
	}
	return UsagePreset{}, false
}

// UsageOf is the preset the settings in force match: cfg's most agents and
// starts a day with reviewers at once. A repository that matches none is
// Custom.
func UsageOf(cfg config.Config, reviewers int) string {
	for _, p := range UsagePresets {
		if cfg.Pace.MaxAgents == p.MaxAgents && cfg.Pace.DailyStarts == p.DailyStarts && reviewers == p.Reviewers {
			return p.Key
		}
	}
	return UsageCustom
}

// Choose puts p over st: only the three settings it lists change. The
// fewest agents is brought down to the most when p's most is below it,
// because the saved settings must stay valid.
func (p UsagePreset) Choose(st *Settings) {
	st.MaxAgents, st.DailyStarts, st.ReviewParallel = p.MaxAgents, p.DailyStarts, p.Reviewers
	if st.MinAgents > st.MaxAgents {
		st.MinAgents = st.MaxAgents
	}
}

// UsageLooser is the "Looser:" lines for going from the settings in force
// was (with wasReviewers reviewers at once) to now (nowReviewers): more
// starts a day, more agents at once or more reviewers at once. Nil when
// nothing gets looser.
func UsageLooser(was config.Config, wasReviewers int, now config.Config, nowReviewers int) []string {
	out := PaceLooser(was, now)
	if nowReviewers > wasReviewers {
		out = append(out, fmt.Sprintf("Looser: up to %d reviewers at once, instead of %d.", nowReviewers, wasReviewers))
	}
	return out
}

// UsageLine is what a size (or the settings in force) allows, in one unit:
// "2 at once · 1 reviewer · 10 agent starts a day".
func UsageLine(maxAgents, reviewers, starts int) string {
	rev := fmt.Sprintf("%d reviewers", reviewers)
	if reviewers == 1 {
		rev = "1 reviewer"
	}
	return fmt.Sprintf("%d at once · %s · %d agent starts a day", maxAgents, rev, starts)
}

// The rows under the sizes (Agents › How much agents may do): the field
// each one posts as.
const (
	UsageFewest    = "fewest"
	UsageMost      = "most"
	UsageReviewers = "reviewers"
	UsageStarts    = "starts"
)

// UsageRow is one number a person can set under the sizes, with the range
// the server allows.
type UsageRow struct {
	Key, Name string
	Min, Max  int
}

// UsageRows are the rows, in the order the page shows them.
var UsageRows = []UsageRow{
	{UsageFewest, "Fewest agents at once", 1, MaxAgents},
	{UsageMost, "Most agents at once", 1, MaxAgents},
	{UsageReviewers, "Reviewers at once", MinReviewParallel, MaxReviewParallel},
	{UsageStarts, "Agent starts a day", 1, MaxDailyStarts},
}

// UsageRowByKey is the row with key.
func UsageRowByKey(key string) (UsageRow, bool) {
	for _, r := range UsageRows {
		if r.Key == key {
			return r, true
		}
	}
	return UsageRow{}, false
}

// MostInForce is the Most agents at once a higher level (a project or
// organization) holds, and its name for the refusal ("project X"). The zero
// value means none: only the repository's own Most counts.
type MostInForce struct {
	Most int
	From string
}

// SetUsage puts n in the row key of st. A value outside the row's range is
// refused with what to do next. Lowering Most lowers Fewest with it (it can
// never be above Most); raising Fewest above Most is refused, because
// raising Most is a looser change to make on purpose.
func SetUsage(st *Settings, key string, n int, inForce MostInForce) error {
	row, ok := UsageRowByKey(key)
	if !ok {
		return fmt.Errorf("Nothing was saved: pick one of the numbers on the page.")
	}
	if n < row.Min || n > row.Max {
		return fmt.Errorf("Nothing was saved: %s must be from %d to %d. Pick a number in that range.", row.Name, row.Min, row.Max)
	}
	switch key {
	case UsageFewest:
		most, from := st.MaxAgents, ""
		if inForce.Most > 0 && inForce.Most <= most {
			most = inForce.Most
			from = " from " + inForce.From
			if inForce.From == "" {
				from = ""
			}
		}
		if n > most {
			if from != "" {
				return fmt.Errorf("Nothing was saved: Fewest agents at once can't be above Most (%d%s). Pick %d or less.", most, from, most)
			}
			return fmt.Errorf("Nothing was saved: Fewest agents at once can't be above Most (%d). Raise Most first, or pick %d or less.", most, most)
		}
		st.MinAgents = n
	case UsageMost:
		st.MaxAgents = n
		if st.MinAgents > n {
			st.MinAgents = n
		}
	case UsageReviewers:
		st.ReviewParallel = n
	case UsageStarts:
		st.DailyStarts = n
	}
	return nil
}

// NewRepoUsage is the preset a repository starts on when the code host's
// app is installed on it from now on (#1448): new repositories start on
// Low; those installed before keep their values.
const NewRepoUsage = UsageSmall

// StartOpt changes what StartNew saves beside the preset.
type StartOpt func(st *Settings, base config.Config)

// WithCarryOver also turns "An approval counts after main is merged in"
// (merge.approval_carries_over) on, as its own setting beside the preset
// (#1319). The caller checks that no level above locks it off or allows
// only stricter.
func WithCarryOver() StartOpt {
	return func(st *Settings, base config.Config) {
		m := base.Merge
		if st.Merge != nil {
			m = *st.Merge
		}
		on := true
		m.ApprovalCarriesOver = &on
		st.Merge = &m
	}
}

// StartNew saves the NewRepoUsage preset as repo's settings (recorded as
// changed by by, at at) when it has no saved settings of its own yet
// (Store.UpdateNew), and says whether it did. A repository with saved
// settings keeps them, so a redelivered installation changes nothing. The
// preset never gets looser: where it would be looser than the defaults in
// force (a server whose own defaults are smaller), nothing is saved. The
// one thing that does get looser, on purpose and only here, is what opts
// add: a new repository's approval carrying over (WithCarryOver, #1319).
func (s *Store) StartNew(repo, by string, at time.Time, opts ...StartOpt) (bool, error) {
	p, ok := UsageByKey(NewRepoUsage)
	if !ok {
		return false, nil
	}
	_, done, err := s.UpdateNew(repo, func(st *Settings) {
		was, wasRev := st.Apply(s.Base), st.Reviewers()
		next := *st
		p.Choose(&next)
		if len(UsageLooser(was, wasRev, next.Apply(s.Base), next.Reviewers())) > 0 {
			return
		}
		for _, o := range opts {
			o(&next, s.Base)
		}
		next.UpdatedBy, next.UpdatedAt = by, at.UTC()
		*st = next
	})
	return done, err
}
