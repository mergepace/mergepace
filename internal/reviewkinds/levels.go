package reviewkinds

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/match"
)

// Kinds as a setting at levels (docs/design/kinds/README.md, "What a kind
// is" and "Data"): one list at every level that adds up. A lower level can
// add a kind or make one stricter, never take one away.

// key is how two kinds are known to be the same: by name, case and spaces
// ignored.
func key(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// Add is the kinds in force from the lists set at each level, top first:
// every kind once, in the order it first appears. A kind a lower level
// lists again under the same name can only make it stricter (Stricter):
// what a level above set always stays. The lists are not changed.
func Add(lists ...[]Kind) []Kind {
	var out []Kind
	at := map[string]int{}
	for _, l := range lists {
		for _, k := range l {
			k = clone(k)
			k.Name = strings.TrimSpace(k.Name)
			if i, ok := at[key(k.Name)]; ok {
				out[i] = Stricter(out[i], k)
				continue
			}
			at[key(k.Name)] = len(out)
			out = append(out, k)
		}
	}
	return out
}

// Stricter is k, a kind set above, with what below, the same kind set at a
// lower level, adds: its files and labels added, needed when either is
// needed, reviewing when either reviews, strong when either is strong, and
// told to builders when either tells them. The texts stay k's: below's is
// used only where k has none, so a lower level never softens what a level
// above wrote.
func Stricter(k, below Kind) Kind {
	k = clone(k)
	k.Files = addExact(k.Files, below.Files)
	k.Labels = addFolded(k.Labels, below.Labels)
	if k.NoReview && !below.NoReview {
		// below adds a review to a kind that only told builders: its text
		// and size are the review's.
		k.NoReview, k.Advice = false, below.Advice
		k.Text, k.Size = below.Text, below.Size
	} else if !below.NoReview {
		k.Advice = k.Advice && below.Advice
		if strings.TrimSpace(k.Text) == "" {
			k.Text = below.Text
		}
		k.Size = strongerSize(k.Size, below.Size)
	}
	k.Builders = strongerBuilders(k.Builders, below.Builders)
	return k
}

func strongerSize(a, b string) string {
	if a == SizeStrong || b == SizeStrong {
		return SizeStrong
	}
	if a == "" {
		return b
	}
	return a
}

func strongerBuilders(a, b *Builders) *Builders {
	switch {
	case b == nil:
		return a
	case a == nil:
		c := *b
		return &c
	}
	c := *a
	c.On = a.On || b.On
	c.OnSince = onSince(a, b)
	if strings.TrimSpace(a.Text) == "" {
		c.Text = b.Text
	}
	if b.Size != "" {
		c.Size = strongerSize(c.Size, b.Size)
	}
	if c.Connection == "" {
		c.Connection = b.Connection
	}
	return &c
}

// onSince is when a kind set at two levels was on for builders in the
// repository: since the first level that turned it on. Unknown (zero) when
// a level that has it on doesn't know when, since the time can't be told.
func onSince(a, b *Builders) time.Time {
	var out time.Time
	for _, x := range []*Builders{a, b} {
		if !x.On {
			continue
		}
		if x.OnSince.IsZero() {
			return time.Time{}
		}
		if out.IsZero() || x.OnSince.Before(out) {
			out = x.OnSince
		}
	}
	return out
}

// clone is k with its own lists, so changing the copy never changes a
// level's saved value.
func clone(k Kind) Kind {
	k.Files, k.Labels = slices.Clone(k.Files), slices.Clone(k.Labels)
	if k.Builders != nil {
		b := *k.Builders
		k.Builders = &b
	}
	return k
}

func addExact(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func addFolded(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(strings.TrimSpace(o), strings.TrimSpace(s)) }) {
			out = append(out, s)
		}
	}
	return out
}

// Strictest is ks as saved, made the strictest it can be read as, for a
// saved list that fails its checks (a value that can't be read counts as
// the strictest): every kind kept, each that reviews needed, a size
// Mergepace doesn't know strong, a kind with no name named by its place.
// Nothing is dropped, so the kinds saved last stay needed.
func Strictest(ks []Kind) []Kind {
	out := make([]Kind, 0, len(ks))
	for i, k := range ks {
		k = clone(k)
		k.Name = strings.TrimSpace(k.Name)
		if k.Name == "" {
			k.Name = fmt.Sprintf("Kind %d", i+1)
		}
		if !k.NoReview {
			k.Advice = false
			if k.Size != SizeStandard {
				k.Size = SizeStrong
			}
		}
		out = append(out, k)
	}
	return out
}

// Usable reports whether ks can be used as saved: each kind has a name and
// a size Mergepace knows. Strictest makes any list usable; a kind named
// twice is added up (Add), and a save is checked with ValidateList.
func Usable(ks []Kind) bool {
	for _, k := range ks {
		if key(k.Name) == "" {
			return false
		}
		if !k.NoReview && k.Size != SizeStandard && k.Size != SizeStrong {
			return false
		}
	}
	return true
}

// Looser is the "Looser:" lines of a change of the kinds in force from was
// to now (docs/design/kinds/README.md, "What a person sees"): a kind that
// reviewed turned off, made advice only, no longer reviewing, made smaller,
// or with files or labels taken away. What builders are told is never
// looser: nothing waits for it. Kinds are matched by name. nil when
// nothing gets looser.
func Looser(was, now []Kind) []string {
	in := map[string]Kind{}
	for _, k := range Add(now) {
		in[key(k.Name)] = k
	}
	var out []string
	for _, w := range Add(was) {
		if w.NoReview {
			continue // it told builders only: nothing waited for it
		}
		n, ok := in[key(w.Name)]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("Looser: the %s reviewer is turned off, so nothing reviews its files any more.", w.Name))
			continue
		case n.NoReview:
			out = append(out, fmt.Sprintf("Looser: the %s reviewer no longer reviews: it only tells builders.", w.Name))
			continue
		case w.Needed() && !n.Needed():
			out = append(out, fmt.Sprintf("Looser: the %s reviewer's approval is advice only, so pull requests no longer wait for it.", w.Name))
		}
		if w.Size == SizeStrong && n.Size != SizeStrong {
			out = append(out, fmt.Sprintf("Looser: the %s reviewer no longer needs a strong agent.", w.Name))
		}
		if n.Every() {
			continue // it reads every pull request: no file or label is taken away
		}
		gone := slices.DeleteFunc(missing(w.Files, n.Files, false), func(f string) bool { return match.AnyHolds(n.Files, f) })
		if w.Every() {
			out = append(out, fmt.Sprintf("Looser: the %s reviewer no longer reads every pull request, only those that change its files.", w.Name))
		} else if len(gone) > 0 {
			out = append(out, fmt.Sprintf("Looser: the %s reviewer no longer reads %s.", w.Name, quoted(gone)))
		}
		if gone := missing(w.Labels, n.Labels, true); len(gone) > 0 {
			out = append(out, fmt.Sprintf("Looser: the %s reviewer is no longer called by the label %s.", w.Name, quoted(gone)))
		}
	}
	return out
}

// missing is every entry of was that now doesn't have.
func missing(was, now []string, fold bool) []string {
	var out []string
	for _, w := range was {
		if !slices.ContainsFunc(now, func(n string) bool {
			if fold {
				return strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(w))
			}
			return n == w
		}) {
			out = append(out, w)
		}
	}
	return out
}

func quoted(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}
