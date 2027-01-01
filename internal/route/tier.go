package route

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Task tiers (#82), weakest first. The dispatcher starts a task on a
// launcher of its tier or a stronger one, never a weaker one.
const (
	TierLight    = "light"
	TierStandard = "standard"
	TierStrong   = "strong"
)

// The labels that set a task's tier by hand, when a repository doesn't name
// its own (config Tasks.StrongLabel and LightLabel, #485).
const (
	StrongLabel = "agent-strong"
	LightLabel  = "agent-light"
)

// TaskTier is how strong an agent a task needs:
//   - strong when it carries the strong label (agent-strong unless the
//     repository names another), or any of its paths is
//     or holds one of risky (the risky-files list in force): a directory
//     or glob holds a risky path anchored below it (internal/** holds
//     internal/web/**); floating patterns like **/auth/** count only when
//     the path itself matches;
//   - light when it carries the light label (agent-light by default), or every path is
//     documentation (docs/ or a .md file);
//   - standard otherwise, and always when it has no paths.
//
// The strong label wins over the light one, and a risky path over the light
// label: a label never makes risky work go to a weaker agent. An empty
// strong or light name means the default.
//
// For many tasks of one repository, make newTiers once.
func TaskTier(labels, paths, risky []string, strong, light string) string {
	return newTiers(risky, strong, light).of(labels, paths)
}

// tiers works out TaskTier for the tasks of one repository: its risky-files
// list is read once, not again for every path of every task.
type tiers struct {
	strong, light string
	risky         []riskyPattern
	// sized are the kinds of work that ask builders for at least a size
	// (withKinds), in the list's order.
	sized []reviewkinds.Kind
}

// riskyPattern is one entry of the risky-files list, ready to compare.
type riskyPattern struct {
	text string        // lower case, without a leading "/"
	glob match.Matcher // a folder's name is everything in it (match.Covers)
	// anchored: its first folder has no wildcard (internal/web/**), so a
	// glob is compared with it as leases compare them.
	anchored bool
}

func newTiers(risky []string, strong, light string) tiers {
	t := tiers{strong: strings.TrimSpace(strong), light: strings.TrimSpace(light), risky: make([]riskyPattern, 0, len(risky))}
	if t.strong == "" {
		t.strong = StrongLabel
	}
	if t.light == "" {
		t.light = LightLabel
	}
	for _, pat := range risky {
		if pat = match.Clean(strings.ToLower(pat)); pat == "" {
			continue
		}
		first, _, _ := strings.Cut(pat, "/")
		t.risky = append(t.risky, riskyPattern{text: pat, glob: match.CompileFolder(pat), anchored: !strings.ContainsAny(first, "*?[")})
	}
	return t
}

// withKinds is t with the kinds of work in force (docs/design/kinds/
// builders.md, "Which agent"): a kind on for builders that asks for a size
// raises the tier of each task its files or labels call to that size, and
// never lowers one. Kinds off for builders, or asking no size, change
// nothing.
func (t tiers) withKinds(ks []reviewkinds.Kind) tiers {
	t.sized = sizedKinds(ks)
	return t
}

// sizedKinds are the kinds of ks on for builders that ask for a size.
func sizedKinds(ks []reviewkinds.Kind) []reviewkinds.Kind {
	var out []reviewkinds.Kind
	for _, k := range ks {
		if b := k.Builders; b != nil && b.On && strings.TrimSpace(b.Text) != "" &&
			(b.Size == reviewkinds.SizeStandard || b.Size == reviewkinds.SizeStrong) {
			out = append(out, k)
		}
	}
	return out
}

// kindsKey says what of ks sets the tiers (the sized kinds' names, sizes,
// files and labels), so a cached task list is read again once it changes.
func kindsKey(ks []reviewkinds.Kind) string {
	var b strings.Builder
	for _, k := range sizedKinds(ks) {
		b.WriteString(k.Name + "\x02" + k.Builders.Size + "\x02" + strings.Join(k.Files, "\x03") + "\x02" + strings.Join(k.Labels, "\x03") + "\x01")
	}
	return b.String()
}

// of is TaskTier for one task, raised by the sized kinds that call it.
func (t tiers) of(labels, paths []string) string {
	tier := t.base(labels, paths)
	for _, k := range t.sized {
		if tierRank(k.Builders.Size) <= tierRank(tier) {
			continue // never lowers, and nothing to raise
		}
		// The same call as the kinds a builder is told (reviewkinds.ForTask):
		// files and labels only.
		if len(reviewkinds.ForTask([]reviewkinds.Kind{k}, reviewkinds.Task{Paths: paths, Labels: labels})) > 0 {
			tier = k.Builders.Size
		}
	}
	return tier
}

// base is TaskTier for one task, before the kinds of work.
func (t tiers) base(labels, paths []string) string {
	strong, light := t.strong, t.light
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), strong) {
			return TierStrong
		}
	}
	for _, p := range paths {
		if t.riskyPath(p) {
			return TierStrong
		}
	}
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), light) {
			return TierLight
		}
	}
	if len(paths) == 0 {
		return TierStandard
	}
	for _, p := range paths {
		if !docsPath(p) {
			return TierStandard
		}
	}
	return TierLight
}

// riskyPath reports whether a task path (a file, a directory or a glob)
// is, or may hold, a file the presets treat as risky. It fails closed
// (#1637, #1661): the whole repository ("/", "."), and a glob with no fixed
// leading folder (**, **/*.*, [.]github/**, .mergepace.y*), count as risky,
// and so does a glob that could overlap an anchored risky pattern (glob
// against glob, as leases compare them).
func (t tiers) riskyPath(p string) bool {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "" {
		return false
	}
	// Anchored at the root: /internal/** is internal/**, and / or . alone
	// is the whole repository.
	p = strings.TrimLeft(strings.TrimPrefix(p, "./"), "/")
	if p == "" || p == "." {
		return true
	}
	wild := strings.ContainsAny(p, "*?[")
	if wild && len(lease.FixedPrefix(p)) == 0 {
		return true
	}
	dir := strings.TrimSuffix(strings.TrimSuffix(p, "**"), "/")
	last := dir[strings.LastIndex(dir, "/")+1:]
	// A directory or a glob inside a risky directory (migrations/, auth/)
	// is risky. Any directory may hold a .sql file, so that pattern counts
	// only for files.
	isDir := dir != p || !strings.Contains(last, ".")
	inside := dir + "/x"
	for i := range t.risky {
		pat := &t.risky[i]
		// A directory or glob that holds an anchored risky path:
		// internal/** holds internal/web/** (a repository rule). Floating
		// patterns such as **/auth/** could match below any directory, so
		// they count only when the path itself matches.
		if isDir && dir != "" && len(pat.text) > len(dir) && pat.text[len(dir)] == '/' && strings.HasPrefix(pat.text, dir) {
			return true
		}
		if pat.glob.Match(p) || (dir != p && pat.glob.Match(dir)) {
			return true
		}
		if isDir && pat.glob.Match(inside) {
			return true
		}
		// A glob against an anchored risky pattern: internal/w*/** could
		// hold internal/web/**, deploy/* could hold deploy/prod/**.
		if wild && pat.anchored && lease.Overlap(p, pat.text) {
			return true
		}
	}
	return false
}

// docsPath reports whether a task path is documentation only.
func docsPath(p string) bool {
	p = strings.TrimLeft(strings.ToLower(strings.TrimPrefix(strings.TrimSpace(p), "./")), "/")
	return strings.HasPrefix(p, "docs/") || p == "docs" || (strings.HasSuffix(p, ".md") && !strings.ContainsAny(p, "*?["))
}

// tierRank is a tier's place, weakest first; empty or unknown is standard.
func tierRank(t string) int {
	switch t {
	case TierLight:
		return 0
	case TierStrong:
		return 2
	}
	return 1
}

// tierAbove reports whether a task of tier needs a stronger agent than
// one of max. An empty max is no limit.
func tierAbove(tier, max string) bool {
	return max != "" && tierRank(tier) > tierRank(max)
}

// preferTier puts, inside each group of tasks of one priority (sameGroup),
// the tasks of the agent's own tier first, then lower tiers, then the rest
// (those above it are skipped anyway), keeping the order otherwise. It never
// crosses priorities, so an urgent task still goes first. An empty max (an
// agent Mergepace didn't start) leaves tasks as they were. The list given is
// not changed.
func preferTier(tasks []Task, max string) []Task {
	if max == "" || len(tasks) < 2 {
		return tasks
	}
	key := func(t Task) int {
		if tierAbove(t.Tier, max) {
			return 1 << 8
		}
		return tierRank(max) - tierRank(t.Tier)
	}
	return eachGroup(tasks, func(group []Task) []Task {
		group = slices.Clone(group)
		slices.SortStableFunc(group, func(a, b Task) int { return cmp.Compare(key(a), key(b)) })
		return group
	})
}

// kindsFor is the kinds of work in force for repo (Kinds), or none. When
// they can't be read it gives the kinds last read for repo, so a short
// failure never lowers a tier a kind raised; with none read before, the
// error (fail closed: nothing the kinds decide is worked out without them).
func (r *Router) kindsFor(ctx context.Context, repo string) ([]reviewkinds.Kind, error) {
	if r.Kinds == nil {
		return nil, nil
	}
	ks, err := r.Kinds(ctx, repo)
	key := strings.ToLower(repo)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if last, ok := r.lastKinds[key]; ok {
			return last, nil
		}
		return nil, fmt.Errorf("route: the kinds of work for %s couldn't be read: %w", repo, err)
	}
	if r.lastKinds == nil {
		r.lastKinds = map[string][]reviewkinds.Kind{}
	}
	r.lastKinds[key] = ks
	return ks, nil
}
