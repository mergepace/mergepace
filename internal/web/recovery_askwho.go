package web

import (
	"context"
	"strconv"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/helperuse"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery/askwho"
	"github.com/mergepace/mergepace/internal/store"
)

// askwhoHost is the server as package askwho needs it (askwho.Host).
type askwhoHost struct{ s *Server }

func (h askwhoHost) RepoOrg(ctx context.Context, repo string) string { return h.s.repoOrg(ctx, repo) }

func (h askwhoHost) ModelKeys(ctx context.Context, host, ownerID string) []store.Connection {
	return h.s.modelKeysAt(ctx, host, ownerID)
}

func (h askwhoHost) HostedChecks(ctx context.Context, repo string, def int) (int, string) {
	return h.s.hostedChecksAMonth(ctx, repo, def)
}

func (h askwhoHost) ToldUsedUp(ctx context.Context, repo string, hosted bool) {
	h.s.recoveryToldUsedUp(ctx, repo, hosted)
}

func (h askwhoHost) CanOpenKeys() bool {
	return h.s.connectionStore() != nil && h.s.Launch.Sealer != nil
}

func (h askwhoHost) OpenSecrets(ctx context.Context, c store.Connection) (map[string]string, error) {
	return openSecrets(ctx, h.s.Launch.Sealer, c)
}

func (h askwhoHost) HideSecrets(msg string, secrets map[string]string) string {
	return hideSecrets(msg, secrets)
}

// asking is who recovery and the helper's other uses may ask on s.
func (s *Server) asking() askwho.Chooser {
	return askwho.Chooser{Host: askwhoHost{s}, Hosted: s.Recovery.Hosted, Models: s.Recovery.Models, Now: s.Now, Log: s.Log, Refused: s.Recovery.Refused}
}

// OwnModelKeys is the asker for organizations' own model keys on s.
func (s *Server) OwnModelKeys() *askwho.OwnKeys { return &askwho.OwnKeys{Host: askwhoHost{s}} }

// recoveryHelperInUse is "Who works it out" as Rules shows it for the
// call's organization with the value v in force (askwho.Chooser.InUse).
func (s *Server) recoveryHelperInUse(ctx context.Context, c *levelCall, v any) string {
	return s.asking().InUse(ctx, c.target.Owner, func() []store.Connection { return s.orgModelKeys(ctx, c) }, v)
}

// modelKeysAt are the model connections saved at the organization
// store.OrgKey(host, ownerID), by provider. None without a database or
// when they can't be read (fail closed: rules only).
func (s *Server) modelKeysAt(ctx context.Context, host, ownerID string) []store.Connection {
	db := s.connectionStore()
	if db == nil || host == "" || ownerID == "" {
		return nil
	}
	all, err := db.LevelConnections(ctx, string(levels.Org), store.OrgKey(host, ownerID))
	if err != nil {
		return nil
	}
	var out []store.Connection
	for _, conn := range all {
		if _, ok := modelAdapter(conn.Integration); ok {
			out = append(out, conn)
		}
	}
	return out
}

// repoOrg is repo's organization's level key (store.OrgKey): the owner
// kept in memory for its levels, which never waits on the code host (when
// none is kept, one background read is started for next time,
// refreshOwner), else the owner ID recorded from the code host's
// deliveries (one database read). "" when neither names exactly one
// owner (fail closed).
func (s *Server) repoOrg(ctx context.Context, repo string) string {
	org, _ := s.repoOrgRepo(ctx, repo)
	return org
}

// repoOrgRepo is repoOrg with the repository as that same read has it:
// from the owner kept in memory, its code host, owner and ID; from the
// deliveries, its code host, owner ID and owner login only (no ID).
func (s *Server) repoOrgRepo(ctx context.Context, repo string) (org string, sr store.Repository) {
	kctx := keptIDsOnly(ctx)
	if sr, err := s.levelsRepo(kctx, repo, s.readRepoID(kctx, repo)); err == nil && sr.Host != "" && sr.OwnerID != "" {
		return store.OrgKey(sr.Host, sr.OwnerID), sr
	}
	ow := s.repoOwners()
	if ow == nil || s.GitHub == nil || s.GitHub.Host() == "" {
		return "", store.Repository{}
	}
	got, err := ow.OwnerIDOf(ctx, ownerOf(repo))
	if err != nil {
		return "", store.Repository{}
	}
	id, ok := got.Owner()
	if !ok || id <= 0 {
		return "", store.Repository{}
	}
	sr = store.Repository{Host: s.GitHub.Host(), OwnerID: strconv.FormatInt(id, 10), OwnerLogin: ownerOf(repo), Name: repo}
	return store.OrgKey(sr.Host, sr.OwnerID), sr
}

// HelperOn reports whether cfg, a repository's settings in force, has s's
// helper on for use u.
func HelperOn(s *Server, cfg config.Config, u helperuse.Use) bool {
	return s.Recovery.Store != nil && s.asking().Default(cfg).HelperUse(u)
}

// errorNotesAsker asks s's helper about an app's error, as its other uses
// ask (askwho.Chooser): from the same checks a month.
type errorNotesAsker struct {
	s   *Server
	cfg func(repo string) (config.Config, bool)
}

// ErrorNotesAsker is the helper for the notes on error tasks. cfg gives a
// repository's settings in force; ok false asks nobody.
func ErrorNotesAsker(s *Server, cfg func(repo string) (config.Config, bool)) apperrors.Asker {
	return errorNotesAsker{s, cfg}
}

func (a errorNotesAsker) AskErrorNotes(ctx context.Context, repo, system, user string) (by, raw string) {
	cfg, ok := a.cfg(repo)
	if !ok || a.s.Recovery.Store == nil {
		return "", ""
	}
	return a.s.asking().AskInForce(ctx, a.s.Recovery.Store, repo, cfg, system, user)
}
