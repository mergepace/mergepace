package web

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// Who a check actually asks (docs/design/recovery/README.md, "Who works it
// out" and "Cost"; the orgs design's "Monthly merge cap and plans"):
//   - with nothing setting recovery.helper, the hosted model on a server
//     that has one, rules only on any other (recoveryDefault);
//   - the hosted model while the organization's plan has checks left this
//     month, then the organization's own model key, counted against that
//     key's own monthly number, then rules only;
//   - an own key chosen as the helper, while its month lasts, then rules
//     only (never the hosted model in its place).
//
// The same order decides what Rules shows as the helper in use
// (recoveryHelperInUse), so the page says who gets a case.

// recoveryPick is one helper a check may ask, in order: its helper and
// connection, its asker (nil: rules only, asks nobody), and the monthly
// number its checks are counted under.
type recoveryPick struct {
	helper, conn string
	asker        RecoveryAsker
	countKey     string
	perMonth     int
}

// rulesPick is rules only: always last.
var rulesPick = recoveryPick{helper: string(recovery.HelperRules)}

// recoveryDefault is cfg with the default helper filled in when no level
// and no file set recovery.helper: the hosted model on a server that has
// one, rules only otherwise (config.Config.RecoveryHelper reads "" as
// rules).
func (s *Server) recoveryDefault(cfg config.Config) config.Config {
	if strings.TrimSpace(cfg.Recovery.Helper) == "" && s.Recovery.Hosted != nil {
		cfg.Recovery.Helper = string(recovery.HelperHosted)
	}
	return cfg
}

// recoveryPicks is who a check for repo may ask with helper and conn in
// force (not the agent: it is started, not asked), in order, ending with
// rules only. why says why the hosted model was left out, when it was.
func (s *Server) recoveryPicks(ctx context.Context, repo, helper, conn string, cfg config.Config) (picks []recoveryPick, why string) {
	switch helper {
	case string(recovery.HelperHosted):
		if h := s.Recovery.Hosted; h != nil {
			// The plan's number, or the host's (an organization may set
			// fewer); none: the hosted model isn't asked.
			n, w := s.hostedChecksAMonth(ctx, repo, min(cfg.RecoveryChecksAMonth(), s.hostChecks()))
			if n > 0 {
				picks = append(picks, recoveryPick{helper: helper, asker: h, countKey: "hosted:" + strings.ToLower(ownerOf(repo)), perMonth: n})
			} else {
				why = w
			}
		}
		if s.Recovery.Models != nil {
			org, keys, _ := s.repoModelKeys(ctx, repo)
			for _, k := range keys {
				picks = append(picks, recoveryPick{helper: string(recovery.HelperModel), conn: k.ID, asker: s.Recovery.Models, countKey: recoveryCountKey(countModel, org, k.ID), perMonth: cfg.RecoveryChecksAMonth()})
			}
		}
	case string(recovery.HelperModel):
		if s.Recovery.Models != nil {
			// Only a key of the repository's own organization: another
			// organization's ID, or one that is gone, is never asked nor
			// counted (its checks are its own organization's).
			org, _, found := s.repoModelKey(ctx, repo, conn)
			switch found {
			case keyFound:
				picks = append(picks, recoveryPick{helper: helper, conn: conn, asker: s.Recovery.Models, countKey: recoveryCountKey(countModel, org, conn), perMonth: cfg.RecoveryChecksAMonth()})
			case keyOwnerUnknown:
				why = errOwnKeyOwnerUnknown.Error()
			default:
				why = errOwnKeyGone.Error()
			}
		}
	}
	return append(picks, rulesPick), why
}

// recoveryAskPicks asks the first of picks with checks left this month
// about c, and checks the answer. It returns the pick used (rules only
// when none was asked), the raw answer and the checked one; anything that
// fails is ask_person. A count that can't be read stops at rules only
// (fail closed: nobody else's checks are spent on it).
func (s *Server) recoveryAskPicks(ctx context.Context, db RecoveryStore, repo string, picks []recoveryPick, why string, c recovery.Case) (recoveryPick, string, recovery.Checked) {
	ctx, cancel := context.WithTimeout(ctx, recoveryAskTimeout)
	defer cancel()
	p, raw, refused := s.askPicks(ctx, db, repo, picks, why, recovery.Instructions, c.Render())
	if raw == "" {
		return p, "", recovery.Checked{Action: recovery.AskPerson, Sure: recovery.SureLow, Refused: refused}
	}
	return p, raw, recovery.Check(c, raw)
}

// askPicks asks the first of picks with checks left this month one
// question (system text and user text) and returns the pick used (rules
// only when none was asked) and its raw answer. With no answer, refused
// says why in words ("" when no helper was offered). It is every helper
// use's way to ask, so each counts against the same monthly checks.
func (s *Server) askPicks(ctx context.Context, db RecoveryStore, repo string, picks []recoveryPick, why, system, user string) (pick recoveryPick, raw, refused string) {
	refused = why
	for _, p := range picks {
		if p.asker == nil {
			return p, "", refused
		}
		ok := false
		if p.perMonth > 0 {
			var err error
			if ok, err = db.CountModelCheck(ctx, p.countKey, p.perMonth, s.Now()); err != nil {
				return rulesPick, "", "Mergepace couldn't count this month's checks"
			}
		}
		if !ok {
			refused = "the month's checks are used up"
			if p.perMonth > 0 {
				s.recoveryToldUsedUp(ctx, repo, p.conn == "") // the admins, once for the month
			}
			continue
		}
		raw, err := p.asker.Ask(ctx, repo, p.conn, system, user)
		if err != nil {
			s.Log.Info("recovery: the helper didn't answer; telling with the rules' words", "repo", repo, "err", err)
			return p, "", "the helper didn't answer"
		}
		return p, raw, ""
	}
	return rulesPick, "", refused
}

// recoveryPickName is what people see p called.
func recoveryPickName(p recoveryPick) string {
	if p.asker == nil {
		return recoveryRulesName
	}
	return p.asker.Name(p.conn)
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

// repoModelKeys are the model keys of repo's organization (repoOrg) and
// that organization's level key; none, and known false, when the
// organization isn't known yet.
func (s *Server) repoModelKeys(ctx context.Context, repo string) (org string, keys []store.Connection, known bool) {
	org = s.repoOrg(ctx, repo)
	if org == "" {
		return "", nil, false
	}
	host, ownerID, _ := strings.Cut(org, ":")
	return org, s.modelKeysAt(ctx, host, ownerID), true
}

// keyFind is what repoModelKey found.
type keyFind int

const (
	keyGone         keyFind = iota // not among the organization's model keys (removed, or another's)
	keyFound                       // the organization's own model key
	keyOwnerUnknown                // the repository's organization isn't known yet
)

// repoModelKey is conn among repo's organization's model keys, with the
// organization's level key.
func (s *Server) repoModelKey(ctx context.Context, repo, conn string) (org string, c store.Connection, found keyFind) {
	org, keys, known := s.repoModelKeys(ctx, repo)
	if !known {
		return "", store.Connection{}, keyOwnerUnknown
	}
	for _, k := range keys {
		if k.ID == conn {
			return org, k, keyFound
		}
	}
	return org, store.Connection{}, keyGone
}

// What a helper connection's checks are counted under (recoveryCountKey):
// a model key's, or an agent connection's.
const (
	countModel = "model"
	countAgent = "agent"
)

// recoveryCountKey is what a connection of kind (countModel, countAgent)
// has its checks counted under: the connection within its organization,
// so no other organization's repositories can spend them, and kept apart
// by kind, so a model key and an agent connection never share a count.
func recoveryCountKey(kind, org, conn string) string { return kind + ":" + org + ":" + conn }

// recoveryHelperInUse is "Who works it out" as Rules shows it in the
// normal view: the helper a check of the call's organization would ask
// with the value v in force, as recoveryPicks orders them (the month's
// count aside, which changes on its own).
func (s *Server) recoveryHelperInUse(ctx context.Context, c *levelCall, v any) string {
	val, _ := v.(string)
	h, _ := levels.SplitHelper(val)
	switch h {
	case string(recovery.HelperHosted):
		if s.Recovery.Hosted != nil {
			if n, _ := s.hostedChecksAMonth(ctx, c.target.Owner+"/-", s.hostChecks()); n > 0 {
				return recoveryHelperWords(val)
			}
		}
		if s.Recovery.Models != nil && len(s.orgModelKeys(ctx, c)) > 0 {
			return recoveryHelperWords(string(recovery.HelperModel) + ":-")
		}
		return recoveryHelperWords(string(recovery.HelperRules))
	case string(recovery.HelperModel):
		// Only a key the organization still has saved is asked.
		_, conn := levels.SplitHelper(val)
		if s.Recovery.Models == nil || !slices.ContainsFunc(s.orgModelKeys(ctx, c), func(k store.Connection) bool { return k.ID == conn }) {
			return recoveryHelperWords(string(recovery.HelperRules))
		}
	}
	return recoveryHelperWords(val)
}

// recoveryAsker is the asker for helper, or nil when it isn't offered here
// (rules, the organization's own agent, which is started instead, or a
// helper this server has no asker for).
func (s *Server) recoveryAsker(helper string) RecoveryAsker {
	switch helper {
	case string(recovery.HelperHosted):
		return s.Recovery.Hosted
	case string(recovery.HelperModel):
		return s.Recovery.Models
	}
	return nil
}
