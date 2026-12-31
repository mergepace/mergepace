// Package skillgroup groups the skills waiting for an admin that were added
// in one save, so Needs you asks about them once, and keeps a group. It has
// no pages and no Server: the caller gives it the reviews, the saved
// references and the store.
package skillgroup

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Group splits open reviews into what Needs you shows as one item each:
// skills added in one save (the same person, the same moment) are one group
// of 2 or more; a skill that is asked on its own (alone says so: it brings
// scripts, or its files weren't read), a changed or updated one and a lone
// one are a group of 1. The order is the reviews' own.
func Group(rs []store.SkillReview, alone func(store.SkillReview) bool) [][]store.SkillReview {
	var out [][]store.SkillReview
	at := map[int]int{} // index in out of a group, by its first review's place in rs
	for i, r := range rs {
		if r.Change != store.SkillAdded || alone(r) {
			out = append(out, []store.SkillReview{r})
			continue
		}
		j := slices.IndexFunc(rs[:i], func(x store.SkillReview) bool {
			return x.Change == store.SkillAdded && !alone(x) && x.By == r.By && x.Made.Equal(r.Made)
		})
		if k, ok := at[j]; j >= 0 && ok {
			out[k] = append(out[k], r)
			continue
		}
		at[i] = len(out)
		out = append(out, []store.SkillReview{r})
	}
	return out
}

// Of is the group of 2 or more, from Group, that holds review id; nil when
// the review isn't in one (a skill with scripts never is).
func Of(rs []store.SkillReview, alone func(store.SkillReview) bool, id int64) []store.SkillReview {
	for _, g := range Group(rs, alone) {
		if len(g) > 1 && slices.ContainsFunc(g, func(x store.SkillReview) bool { return x.ID == id }) {
			return g
		}
	}
	return nil
}

// AllAlone says every skill is asked on its own: the answer when the saved
// files can't be read (fail closed).
func AllAlone(store.SkillReview) bool { return true }

// ReferenceReader reads a level's saved references (*store.DB).
type ReferenceReader interface {
	References(ctx context.Context, level, repo string) ([]store.StoredReference, error)
}

// Alone reads the level's saved references and returns whether a skill is
// asked on its own: it brings scripts (scripts lists a saved text's script
// files), or its files weren't read yet. A skill with no saved reference is.
// With an error the caller gets AllAlone as well.
func Alone(ctx context.Context, refs ReferenceReader, level, at string, scripts func(text string) []string) (func(store.SkillReview) bool, error) {
	if refs == nil {
		return AllAlone, nil
	}
	saved, err := refs.References(ctx, level, at)
	if err != nil {
		return AllAlone, err
	}
	alone := map[string]bool{}
	for _, st := range saved {
		alone[st.Reference.Key()] = st.Pin == "" || len(scripts(st.PinnedText)) > 0 || (st.HeldPin != "" && len(scripts(st.HeldText)) > 0)
	}
	return func(r store.SkillReview) bool {
		a, ok := alone[r.RefKey]
		return a || !ok
	}, nil
}

// Title is a group's sentence: "4 skills added for builders by octo".
// rolesText says who a review is for in words.
func Title(g []store.SkillReview, rolesText func([]string) string) string {
	roles := rolesText(g[0].Roles)
	for _, r := range g[1:] {
		if rolesText(r.Roles) != roles {
			roles = "several roles"
		}
	}
	out := strconv.Itoa(len(g)) + " skills added for " + roles
	if by := strings.TrimSpace(g[0].By); by != "" {
		out += " by " + by
	}
	return out
}

// Decider closes a review (*store.DB).
type Decider interface {
	DecideSkillReview(ctx context.Context, level, at string, id int64, decision string, by store.Who, levelRef levels.Ref, now time.Time) (store.SkillReview, bool, error)
}

// Keep keeps every review of the group g at the level (level, at), by who,
// and returns the ones it closed. A group never holds a skill with scripts
// (Group), so none is kept here.
func Keep(ctx context.Context, db Decider, g []store.SkillReview, level, at string, who store.Who, ref levels.Ref, now time.Time) ([]store.SkillReview, error) {
	var kept []store.SkillReview
	for _, rv := range g {
		_, done, err := db.DecideSkillReview(ctx, level, at, rv.ID, store.SkillKept, who, ref, now)
		if err != nil {
			return kept, err
		}
		if done {
			kept = append(kept, rv)
		}
	}
	return kept, nil
}
