package docconnect

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/store"
)

// MaxAddedAtOnce is the most repositories one save adds to "may serve":
// each new one is checked with the code host.
const MaxAddedAtOnce = 50

// Refusal is why CheckMayServe refused, in plain words. Later is a refusal
// that trying again may fix (the code host didn't answer).
type Refusal struct {
	Msg   string
	Later bool
}

func (r *Refusal) Error() string { return r.Msg }

// CheckMayServe checks the repositories picked for a connection of the
// workspace whose code account is owner: each named owner/name, of that
// account, none twice, at most store.MaxMayServe. Each one not in kept
// (already saved, checked when it was added) is asked of public now: a
// public one, or one public can't answer for, is refused (fail closed). It
// answers the list cleaned, in the order given.
func CheckMayServe(ctx context.Context, given, kept []string, owner string, public func(ctx context.Context, repo string) (bool, error)) ([]string, *Refusal) {
	if len(given) > store.MaxMayServe {
		return nil, &Refusal{Msg: fmt.Sprintf("A connection serves at most %d repositories. Pick fewer.", store.MaxMayServe)}
	}
	var out, added []string
	seen := map[string]bool{}
	for _, raw := range given {
		repo := strings.TrimSpace(raw)
		o, name, ok := strings.Cut(repo, "/")
		if !ok || name == "" || strings.Contains(name, "/") || len(repo) > 200 ||
			strings.ContainsFunc(repo, func(c rune) bool { return c <= ' ' || c == 0x7f }) {
			return nil, &Refusal{Msg: fmt.Sprintf("Name each repository as owner/name, like %s/app.", owner)}
		}
		if !strings.EqualFold(o, owner) {
			return nil, &Refusal{Msg: fmt.Sprintf("%s isn't in this workspace's %s: a connection made here serves only its repositories.", repo, owner)}
		}
		if seen[strings.ToLower(repo)] {
			continue
		}
		seen[strings.ToLower(repo)] = true
		out = append(out, repo)
		if !slices.ContainsFunc(kept, func(k string) bool { return strings.EqualFold(k, repo) }) {
			added = append(added, repo)
		}
	}
	if len(added) > MaxAddedAtOnce {
		return nil, &Refusal{Msg: fmt.Sprintf("Add at most %d repositories at a time: Mergepace checks each one. Save these %d, then add the rest.", MaxAddedAtOnce, MaxAddedAtOnce)}
	}
	if len(added) > 0 && public == nil {
		return nil, &Refusal{Msg: "Mergepace can't check on this server whether a repository is public, and never serves a public one, so it can't add any. Whoever runs the server can turn the check on."}
	}
	for _, repo := range added {
		pub, err := public(ctx, repo)
		switch {
		case err != nil:
			return nil, &Refusal{Msg: fmt.Sprintf("Couldn't check with the code host whether %s is public. Try again in a minute.", repo), Later: true}
		case pub:
			return nil, &Refusal{Msg: fmt.Sprintf("%s is public, and a connection never serves a public repository: what it reads would be shown to everyone. Leave it out.", repo)}
		}
	}
	return out, nil
}

// Serving finds the connections that serve a repository (*store.DB).
type Serving interface {
	ServingConnections(ctx context.Context, level, integ, repo string) ([]store.Connection, error)
}

var _ Serving = (*store.DB)(nil)

// OfferedForRepo says whether src counts as connected for repo, for the
// list of documents its Rules offer: a workspace connection to it serves
// repo and has its secret. A source that reads with no connection always
// is; one that can't be checked isn't (fail closed). It reads only the
// database.
func OfferedForRepo(ctx context.Context, st Serving, src sources.DocSource, repo string) bool {
	if _, through := sources.ThroughOf(src); !through {
		return sources.Readable(src)
	}
	if st == nil || repo == "" {
		return false
	}
	conns, err := st.ServingConnections(ctx, Level, src.Name(), repo)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(conns, func(c store.Connection) bool { return c.SealedSecret != nil })
}

// OfferedForWorkspace is OfferedForRepo for the workspace's own Rules: the
// workspace (its level ID) has a connection to src with its secret.
func OfferedForWorkspace(ctx context.Context, st Store, src sources.DocSource, workspace string) bool {
	if _, through := sources.ThroughOf(src); !through {
		return sources.Readable(src)
	}
	if st == nil || workspace == "" {
		return false
	}
	c, found, err := st.LevelConnection(ctx, Level, workspace, src.Name())
	return err == nil && found && c.SealedSecret != nil
}
