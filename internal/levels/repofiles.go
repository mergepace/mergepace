package levels

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/repofiles"
)

// The repo_files setting is a map from a kind (internal/repofiles) to
// required, recommended or off. The nearest level wins for each kind
// (Def.layer), and a "stricter" lock lets lower levels only move a kind
// towards required (Def.combine).

// repoFileRank is a value's place in the strict order: higher is stricter.
// Anything that isn't one of the three counts as required.
func repoFileRank(v string) int {
	return len(config.RepoFilesLevels) - 1 - slices.Index(config.RepoFilesLevels, config.CleanRepoFile(v))
}

// repoFilesOK: every value is one of the three. An entry for a kind
// Mergepace doesn't know can only be required, so it never loosens anything.
func repoFilesOK(v any) bool {
	for k, x := range v.(map[string]string) {
		if !config.KnownRepoFile(x) || x != strings.ToLower(strings.TrimSpace(x)) {
			return false
		}
		if !config.KnownRepoFileKind(k) && x != config.RepoFileRequired {
			return false
		}
	}
	return true
}

// repoFilesWhy is the plain reason a value is refused on save.
func repoFilesWhy(v any) error {
	m := v.(map[string]string)
	if err := config.RepoFilesError(m); err != nil {
		return fmt.Errorf("%s. Pick required, recommended or off for each kind.", err.Error())
	}
	return nil
}

// repoFilesFix is v with what can't be read made required: an unknown kind
// or value counts as the strictest.
func repoFilesFix(v any) any {
	out := map[string]string{}
	for k, x := range v.(map[string]string) {
		if config.KnownRepoFileKind(k) && config.KnownRepoFile(x) {
			out[k] = config.CleanRepoFile(x)
		} else {
			out[k] = config.RepoFileRequired
		}
	}
	return out
}

// repoFilesLayer puts v over above, kind by kind.
func repoFilesLayer(above, v any) any {
	out := map[string]string{}
	if a, ok := above.(map[string]string); ok {
		maps.Copy(out, a)
	}
	maps.Copy(out, v.(map[string]string))
	return out
}

// repoFilesCombine is, for each kind, the stricter of the floor's and v's.
func repoFilesCombine(floor, v any) any {
	f, m := floor.(map[string]string), v.(map[string]string)
	out := maps.Clone(m)
	for k, x := range f {
		if y, ok := out[k]; !ok || repoFileRank(x) > repoFileRank(y) {
			out[k] = x
		}
	}
	return out
}

// repoFileLabel is a kind as people read it: its file name (CONTRIBUTING.md),
// else its name.
func repoFileLabel(kind string) string {
	for _, k := range repofiles.Default().Kinds() {
		if k.Name == kind && k.File != "" {
			return k.File
		}
	}
	return kind
}

// repoFilesLines adds the lines for a change of repo_files, kind by kind: a
// "Looser:" line for each kind that moves back in the strict order (off,
// recommended, required), and a plain line for each that gets stricter. A
// side that isn't set counts as the default, recommended (off for a kind
// that is off by default).
func repoFilesLines(c *change, d Def, b, a Resolved) {
	was, now := repoFilesIn(b), repoFilesIn(a)
	kinds := make([]string, 0, len(was)+len(now))
	for k := range was {
		kinds = append(kinds, k)
	}
	for k := range now {
		if _, ok := was[k]; !ok {
			kinds = append(kinds, k)
		}
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		w, n := repoFileValue(was, k), repoFileValue(now, k)
		switch {
		case w == n:
		case repoFileRank(n) < repoFileRank(w):
			c.looserLine(fmt.Sprintf("Looser: %s was %s, now %s.", repoFileLabel(k), w, n))
		default:
			c.other = append(c.other, fmt.Sprintf("%s: was %s, now %s (from %s).", repoFileLabel(k), w, n, from(a.From)))
		}
	}
}

// repoFilesIn is the map in force; empty when none is set.
func repoFilesIn(r Resolved) map[string]string {
	m, _ := r.Value.(map[string]string)
	return m
}

// repoFileValue is a kind's value in m, recommended (the default) when m
// doesn't have it.
func repoFileValue(m map[string]string, kind string) string {
	if v, ok := m[kind]; ok {
		return config.CleanRepoFile(v)
	}
	for _, k := range repofiles.Default().Kinds() {
		if k.Name == kind && k.DefaultOff {
			return config.RepoFileOff
		}
	}
	return config.RepoFileRecommended
}
