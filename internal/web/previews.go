package web

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/reviewkinds"
)

// Previews for Try the app (#1523; docs/design/kinds/tryit.md, "How it gets
// a running app"): a deploy of a pull request's exact commit, reported by
// the code host's deploy events (notePreviewEvent) or by the signed webhook
// any deploy tool can call (deploy.Hook), saved with its commit. The
// dispatcher's Try the app start waits while one is being made; its run gets
// a ready one's address with its start. Mergepace never opens the address.

// previewStore is where previews are kept: the deploy facts' store when it
// keeps them too (the database), else nil.
func previewStore(s *Server) deploy.PreviewStore {
	st, _ := s.Deploys.(deploy.PreviewStore)
	return st
}

// previewLister reads several commits' previews in one read.
type previewLister interface {
	Previews(ctx context.Context, repo string, commits []string) (map[string]deploy.Preview, error)
}

// notePreviewEvent saves what a code host's deployment status delivery says
// about a commit's preview, and wakes repo's dispatcher when it changed, so
// a Try the app run that waits for it starts on the event, not on a timer.
func notePreviewEvent(ctx context.Context, s *Server, event, repo string, body []byte) {
	st := previewStore(s)
	if event != "deployment_status" || repo == "" || st == nil {
		return
	}
	r, ok := github.PreviewOfStatus(body)
	if !ok {
		return
	}
	changed, err := deploy.Note(ctx, st, repo, github.PreviewSource, r, s.Now())
	if err != nil {
		s.Log.Warn("previews: couldn't save a deployment's preview", "repo", repo, "err", err)
		return
	}
	if changed {
		s.Launch.kickIfLaunchers(repo)
	}
}

// fillPreviews sets f.Previews: the saved preview of each waiting head, one
// read, only while Try the app is in force. A read that fails leaves them
// out: the run starts, and starts the app itself, as with no preview.
func fillPreviews(ctx context.Context, s *Server, f *dispatch.RepoFacts) {
	l, ok := previewStore(s).(previewLister)
	if !ok || !slices.ContainsFunc(f.Kinds, func(k reviewkinds.Kind) bool { return reviewkinds.IsTryIt(k.Name) }) {
		return
	}
	heads := map[int]string{}
	var commits []string
	for _, w := range slices.Concat(f.WaitingReview, f.WaitingKinds) {
		if _, seen := heads[w.PR]; !seen && w.Head != "" {
			heads[w.PR] = w.Head
			commits = append(commits, w.Head)
		}
	}
	if len(commits) == 0 {
		return
	}
	saved, err := l.Previews(ctx, f.Repo, commits)
	if err != nil {
		s.Log.Warn("previews: couldn't read the saved previews", "repo", f.Repo, "err", err)
		return
	}
	for pr, head := range heads {
		if p, ok := saved[strings.ToLower(head)]; ok {
			if f.Previews == nil {
				f.Previews = map[int]deploy.Preview{}
			}
			f.Previews[pr] = p
		}
	}
}

// startPreview is the address of the ready preview of st's exact commit,
// for a Try the app run only: "" for any other start, with none saved, or
// when it can't be read (the run then starts the app itself).
func startPreview(ctx context.Context, s *Server, st launcher.Start) string {
	store := previewStore(s)
	if store == nil || st.Role != launcher.RoleReviewer || !reviewkinds.IsTryIt(st.Kind) || st.Head == "" {
		return ""
	}
	p, found, err := store.Preview(ctx, st.Repo, st.Head)
	if err != nil {
		s.Log.Warn("start_info: couldn't read the commit's preview", "repo", st.Repo, "start", st.ID, "err", err)
		return ""
	}
	if !found {
		return ""
	}
	return p.Ready(st.Head)
}

// repoSecret opens repo's connection to integration name and its secret
// key: the connection's ID, the secret, and found false when there is no
// connection, or it has no such secret (revoked).
func repoSecret(ctx context.Context, s *Server, repo, name, key string) (id, secret string, found bool, err error) {
	ref, ok := s.repoRef(ctx, repo)
	db := s.connectionStore()
	if !ok || db == nil {
		return "", "", false, nil
	}
	conn, found, err := db.LevelConnection(ctx, string(levels.Repo), repoLevelID(ref.Name, ref.Host, ref.ID), name)
	if err != nil || !found || conn.SealedSecret == nil {
		return "", "", false, err
	}
	secrets, err := openSecrets(ctx, s.Launch.Sealer, conn)
	if err != nil {
		return "", "", false, err
	}
	return conn.ID, secrets[key], secrets[key] != "", nil
}

// previewHookDeps is what the signed preview webhook needs from s: the
// repository's connection to it, the preview store, and the webhooks' limit
// of bad signatures per address.
func previewHookDeps(s *Server) deploy.HookDeps {
	return deploy.HookDeps{
		Secret: func(ctx context.Context, repo string) (string, bool, error) {
			if s.Launch.Sealer == nil {
				return "", false, nil
			}
			_, secret, found, err := repoSecret(ctx, s, repo, deploy.WebhookName, deploy.WebhookSecret)
			return secret, found, err
		},
		Store: func() deploy.PreviewStore { return previewStore(s) },
		Blocked: func(r *http.Request) bool {
			blocked, _ := s.limits().hookFails.blocked(s.clientAddr(r), s.now())
			return blocked
		},
		Failed: func(r *http.Request) bool {
			ok, _ := s.limits().hookFails.allow(s.clientAddr(r), s.now())
			return ok
		},
		Saved:     s.Launch.kickIfLaunchers,
		ValidRepo: validRepo,
		Now:       func() time.Time { return s.now() },
		Log:       func() *slog.Logger { return s.Log },
		WriteErr:  writeErr,
		WriteJSON: writeJSON,
	}
}
