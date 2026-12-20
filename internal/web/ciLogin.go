package web

// POST /api/v1/ci-login: a CI job trades its identity token for a start key
// for the one start that started it (#564). Design: docs/design/launch,
// "CI jobs sign in to Mergepace without a key". The code host adapter
// checks the token offline and says, in neutral words, which repository,
// owner and run it is for and whether Mergepace started that run; this file
// checks that against the start record and makes the key. The role comes
// from the start record, never from the request.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
)

// CIJobs checks CI identity tokens: a code host adapter
// (github.IDTokens for GitHub Actions).
type CIJobs interface {
	// Check verifies an identity token offline and says what it is for.
	Check(ctx context.Context, token string) (agenttoken.CIJob, error)
	// Repo reads a repository (owner/name) as its code host shows it now.
	Repo(ctx context.Context, name string) (agenttoken.CIRepo, error)
}

// CILoginStore finds the start a CI run belongs to and keeps the
// one-exchange rule (store.DB).
type CILoginStore interface {
	StartsByRun(ctx context.Context, kind, runID string) ([]store.CIStart, error)
	UseCIToken(ctx context.Context, tokenID, repo, startID string, keepUntil, now time.Time) (bool, error)
}

// Limits of CI sign-in.
const (
	// ciLoginsPerHour is how many CI sign-ins one repository may make an
	// hour (each start gets one key; this bounds tries).
	ciLoginsPerHour = 120
	// ciLoginRepos bounds the repositories counted for the hourly limit.
	ciLoginRepos = 10000
	// ciStartWindow is how long after its start a run can still get its
	// key (a job may wait in the CI's queue).
	ciStartWindow = 24 * time.Hour
)

// ciLimit counts CI sign-ins per repository (by its code host ID).
type ciLimit struct {
	once sync.Once
	mu   sync.Mutex
	sent *listcache.LRU[string, []time.Time]
}

// ciLimitOwner is the organization of a ciLimit key (host|owner ID|
// repository ID): a full cache drops the biggest organization's oldest
// counts, never another organization's.
func ciLimitOwner(key string) string {
	parts := strings.Split(key, "|")
	if len(parts) == 3 {
		return parts[0] + "|" + parts[1]
	}
	return key
}

// allow counts one sign-in for key at now, unless it is over
// ciLoginsPerHour.
func (u *ciLimit) allow(key string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.once.Do(func() {
		u.sent = listcache.NewLRU[string, []time.Time](ciLoginRepos, ciLoginRepos, ciLimitOwner)
	})
	old, _ := u.sent.Get(key)
	keep := old[:0:0]
	for _, t := range old {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= ciLoginsPerHour {
		u.sent.Put(key, keep)
		return false
	}
	u.sent.Put(key, append(keep, now))
	return true
}

// ciDeps returns the identity token checker and the store, nil when CI
// sign-in is off. Without one set on the Server, the checker is the code
// host adapter's (defaultCIJobs) and the store is the launchers' database.
func (s *Server) ciDeps() (CIJobs, CILoginStore) {
	s.ciOnce.Do(func() {
		if s.CIJobs == nil {
			s.CIJobs = s.defaultCIJobs()
		}
		if s.CILogins == nil {
			if st, ok := s.Launch.Store.(CILoginStore); ok {
				s.CILogins = st
			}
		}
	})
	return s.CIJobs, s.CILogins
}

// apiCILogin answers POST /api/v1/ci-login: {"token": "<identity token>"}.
// It needs no Mergepace key: the identity token is the proof.
func (s *Server) apiCILogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	jobs, st := s.ciDeps()
	if s.Tokens == nil || jobs == nil || st == nil {
		writeErr(w, http.StatusServiceUnavailable, "CI sign-in is off on this server. Whoever runs it sets MERGEPACE_TOKEN_KEY, DATABASE_URL, MERGEPACE_PUBLIC_URL and the code host app (docs/hosting.md, \"CI sign-in\"); until then, use an access key saved as a CI secret.")
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		writeErr(w, http.StatusBadRequest, `Send "token": the job's identity token, asked for with this server's address as the audience.`)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	job, err := jobs.Check(ctx, req.Token)
	if err != nil {
		var ce *agenttoken.CIError
		switch {
		case errors.As(err, &ce) && ce.TryLater:
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Couldn't check the identity token: "+ce.Msg+".")
		case errors.As(err, &ce):
			writeErr(w, http.StatusUnauthorized, "Couldn't sign in: "+ce.Msg+".")
		default:
			s.Log.Warn("ci login: checking the identity token", "err", err)
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Couldn't check the identity token just now. Try again in a minute.")
		}
		return
	}
	now := s.Now()
	if !s.ciLimit.allow(job.Host+"|"+job.OwnerID+"|"+job.RepoID, now) {
		w.Header().Set("Retry-After", "600")
		writeErr(w, http.StatusTooManyRequests, "This repository made too many CI sign-ins this hour. Wait a few minutes.")
		return
	}
	notStarted := func() {
		writeErr(w, http.StatusForbidden, "This run wasn't started by Mergepace, so it gets no key. Only runs Mergepace starts sign in with their identity token; a run someone started by hand (or ran again) doesn't.")
	}
	if !job.ByMergepace || job.RunID == "" {
		notStarted()
		return
	}
	starts, err := st.StartsByRun(ctx, launcher.KindStartEvent, job.RunID)
	if err != nil {
		s.Log.Warn("ci login: reading starts", "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't read the start records. Try again in a minute.")
		return
	}
	if len(starts) != 1 || now.Sub(starts[0].At) > ciStartWindow || starts[0].At.After(now.Add(time.Minute)) {
		notStarted()
		return
	}
	start := starts[0]
	// The launcher's repository, by ID, when it is recorded.
	if start.RepoID != "" && (start.Host != job.Host || start.RepoID != job.RepoID) {
		writeErr(w, http.StatusForbidden, "This identity token is for another repository than the run Mergepace started.")
		return
	}
	repo, err := jobs.Repo(ctx, start.Repo)
	if err != nil {
		var ce *agenttoken.CIError
		if errors.As(err, &ce) && ce.NoRepo {
			writeErr(w, http.StatusForbidden, "Mergepace can't see "+start.Repo+" on its code host any more (removed, or its app isn't installed there), so it gives no key.")
			return
		}
		if !writeLimit(w, err) {
			s.Log.Warn("ci login: reading the repository", "repo", start.Repo, "err", err)
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Couldn't read "+start.Repo+" from the code host just now. Try again in a minute.")
		}
		return
	}
	// The repository and its owner by ID, never by name.
	if repo.Host != job.Host || repo.ID != job.RepoID || repo.OwnerID != job.OwnerID {
		writeErr(w, http.StatusForbidden, "This identity token is for another repository than the run Mergepace started.")
		return
	}
	// The workflow file the launcher starts, on the default branch.
	if job.Workflow == "" || job.Workflow != start.Workflow || job.Branch != repo.DefaultBranch {
		writeErr(w, http.StatusForbidden, "This job doesn't run the launcher's workflow file ("+start.Workflow+") from the default branch, so it gets no key.")
		return
	}
	// One exchange per token and one key per start, on every server copy.
	keep := job.Expires
	if end := start.At.Add(ciStartWindow); end.After(keep) {
		keep = end
	}
	ok, err := st.UseCIToken(ctx, job.TokenID, start.Repo, start.ID, keep, now)
	if err != nil {
		if errors.Is(err, store.ErrCITokenID) {
			writeErr(w, http.StatusUnauthorized, "This identity token has no usable ID.")
			return
		}
		s.Log.Warn("ci login: saving the exchange", "repo", start.Repo, "err", err)
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't save the sign-in. Try again in a minute.")
		return
	}
	if !ok {
		writeErr(w, http.StatusConflict, "This identity token was used already, or this start already has its key. Each start gets one key; ask Mergepace for work on the next start.")
		return
	}
	var tok string
	var sc agenttoken.Claims
	if launcher.Role(start.Role) == launcher.RoleRecovery {
		// A recovery start's key allows only start_info and
		// recovery_answer (#171).
		tok, sc, err = s.recoveryStartKey(ctx, agenttoken.Repo{Host: repo.Host, ID: repo.ID},
			launcher.Start{ID: start.ID, Repo: start.Repo, LauncherID: start.LauncherID, Role: launcher.RoleRecovery})
	} else {
		tok, sc, err = s.Tokens.MakeCIStart(agenttoken.Repo{Name: start.Repo, Host: repo.Host, ID: repo.ID}, start.LauncherID, start.ID, start.Role, start.Tier, now)
		if err == nil {
			err = s.Issued.Add(sc, now)
		}
	}
	if errors.Is(err, agenttoken.ErrTooManyStarts) {
		// The start is marked used already: final, so no Retry-After.
		writeErr(w, http.StatusTooManyRequests, "This launcher already has too many runs going on "+start.Repo+", so this start gets no key; the next start will once one of them ends.")
		return
	}
	if err != nil {
		s.Log.Error("ci login: making a start key", "repo", start.Repo, "err", err)
		writeErr(w, http.StatusServiceUnavailable, "Couldn't make a start key. This start can't get one now; the next start will.")
		return
	}
	// Why the start was made, as start_info's why.rule and why.pr say it,
	// from the same read (no second read of the start): a rule not written
	// like one is left out, a negative pull request is 0.
	rule := ""
	if ruleRe.MatchString(start.Rule) {
		rule = start.Rule
	}
	pr := max(start.PR, 0)
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "start_id": sc.Start, "repo": sc.Repo, "role": sc.Role, "tier": sc.Tier,
		"expires": time.Unix(sc.Expires, 0).UTC(), "rule": rule, "pr": pr})
}

// defaultCIJobs is the configured code host's identity token checker: the
// GitHub adapter, made from the GitHub client, the App (its bot account
// starts the runs) and the public URL (the audience). nil when one is
// missing. It moves to the adapters' registration with the integration
// options (#346).
func (s *Server) defaultCIJobs() CIJobs {
	if s.GitHub == nil || s.App == nil || strings.TrimSpace(s.PublicURL) == "" {
		return nil
	}
	is := github.Issuers(s.GitHub.BaseURL)
	if len(is) == 0 {
		return nil
	}
	return &github.IDTokens{Issuers: is, Audience: strings.TrimSpace(s.PublicURL), Host: s.GitHub.Host(),
		HTTP: &integration.Client{Name: "github", Title: "The identity token issuer"}, GitHub: s.GitHub,
		BotLogin: func(ctx context.Context) string {
			if slug := s.App.Slug(ctx); slug != "" {
				return slug + "[bot]"
			}
			return ""
		}}
}
