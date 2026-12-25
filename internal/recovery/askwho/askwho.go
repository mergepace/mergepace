// Package askwho decides who recovery asks about stuck work, and asks
// them: the hosted model, an organization's own model key, or nobody
// (rules only). The helper's other uses (approver summaries, task files,
// the token report) ask through it too, so all share one monthly count.
//
// It reads nothing by itself: what it needs from the server that runs it
// is Host, kept small on purpose.
//
// Who a check actually asks (docs/design/recovery/README.md, "Who works it
// out" and "Cost"; the orgs design's "Monthly merge cap and plans"):
//   - with nothing setting recovery.helper, the hosted model on a server
//     that has one, rules only on any other (Chooser.Default);
//   - the hosted model while the organization's plan has checks left this
//     month, then the organization's own model key, counted against that
//     key's own monthly number, then rules only;
//   - an own key chosen as the helper, while its month lasts, then rules
//     only (never the hosted model in its place).
//
// The same order decides what Rules shows as the helper in use
// (Chooser.InUse), so the page says who gets a case.
package askwho

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// Asker asks a model helper one question: the hosted service's
// model (connection "") or an organization's model connection. It returns
// the raw answer; errors are plain words with no secret in them.
type Asker interface {
	Ask(ctx context.Context, repo, connection, system, user string) (string, error)
	// Name is what people see the helper called ("the hosted model").
	Name(connection string) string
}

// Counter counts a connection's checks this month: false when its month's
// checks are used up.
type Counter interface {
	CountModelCheck(ctx context.Context, conn string, perMonth int, now time.Time) (bool, error)
}

// Host is what choosing and asking needs from the server.
type Host interface {
	// RepoOrg is repo's organization's level key (store.OrgKey), or ""
	// when it isn't known (fail closed).
	RepoOrg(ctx context.Context, repo string) string
	// ModelKeys are the model connections saved at that organization; none
	// when they can't be read (fail closed).
	ModelKeys(ctx context.Context, host, ownerID string) []store.Connection
	// HostedChecks is how many checks a month repo's organization may make
	// with the hosted model, def without a plan; why says so when it is 0.
	HostedChecks(ctx context.Context, repo string, def int) (n int, why string)
	// ToldUsedUp tells the admins, once a month, that the checks are used
	// up: the hosted model's, or their own key's.
	ToldUsedUp(ctx context.Context, repo string, hosted bool)
	// CanOpenKeys: the database and the sealing key are both there.
	CanOpenKeys() bool
	// OpenSecrets opens a connection's sealed values, for one call.
	OpenSecrets(ctx context.Context, c store.Connection) (map[string]string, error)
	// HideSecrets is msg with every one of those values hidden.
	HideSecrets(msg string, secrets map[string]string) string
}

// Chooser picks who to ask and asks them.
type Chooser struct {
	Host   Host
	Hosted Asker // the hosted service's model, a hosted server only
	Models Asker // organizations' own model connections
	Now    func() time.Time
	Log    *slog.Logger
	// Refused remembers refusals already logged (nil: every one is logged).
	Refused *Refusals
}

// AskTimeout bounds a helper's answer about stuck work. It is shorter than
// the check it is part of (recoveryTimeout in internal/web), so a helper
// that never answers leaves time to decide, tell and close the check.
const AskTimeout = 25 * time.Second

// Pick is one helper a check may ask, in order: its helper and
// connection, its asker (nil: rules only, asks nobody), and the monthly
// number its checks are counted under.
type Pick struct {
	Helper, Conn string
	Asker        Asker
	CountKey     string
	PerMonth     int
}

// Rules is rules only: always last.
var Rules = Pick{Helper: string(recovery.HelperRules)}

// Default is cfg with the default helper filled in when no level
// and no file set recovery.helper: the hosted model on a server that has
// one, rules only otherwise (config.Config.RecoveryHelper reads "" as
// rules).
func (c Chooser) Default(cfg config.Config) config.Config {
	if strings.TrimSpace(cfg.Recovery.Helper) == "" && c.Hosted != nil {
		cfg.Recovery.Helper = string(recovery.HelperHosted)
	}
	return cfg
}

// Picks is who a check for repo may ask with helper and conn in
// force (not the agent: it is started, not asked), in order, ending with
// rules only. why says why the hosted model was left out, when it was.
func (c Chooser) Picks(ctx context.Context, repo, helper, conn string, cfg config.Config) (picks []Pick, why string) {
	switch helper {
	case string(recovery.HelperHosted):
		if h := c.Hosted; h != nil {
			// The plan's number, or the host's (an organization may set
			// fewer); none: the hosted model isn't asked.
			n, w := c.Host.HostedChecks(ctx, repo, min(cfg.RecoveryChecksAMonth(), ChecksAMonth(c.Hosted)))
			if n > 0 {
				picks = append(picks, Pick{Helper: helper, Asker: h, CountKey: "hosted:" + ownerOf(repo), PerMonth: n})
			} else {
				why = w
			}
		}
		if c.Models != nil {
			org, keys, _ := c.repoModelKeys(ctx, repo)
			for _, k := range keys {
				picks = append(picks, Pick{Helper: string(recovery.HelperModel), Conn: k.ID, Asker: c.Models, CountKey: CountKey(CountModel, org, k.ID), PerMonth: cfg.RecoveryChecksAMonth()})
			}
		}
	case string(recovery.HelperModel):
		if c.Models != nil {
			// Only a key of the repository's own organization: another
			// organization's ID, or one that is gone, is never asked nor
			// counted (its checks are its own organization's).
			org, _, found := c.repoModelKey(ctx, repo, conn)
			switch found {
			case keyFound:
				picks = append(picks, Pick{Helper: helper, Conn: conn, Asker: c.Models, CountKey: CountKey(CountModel, org, conn), PerMonth: cfg.RecoveryChecksAMonth()})
			case keyOwnerUnknown:
				why = errOwnKeyOwnerUnknown.Error()
			default:
				why = errOwnKeyGone.Error()
			}
		}
	}
	return append(picks, Rules), why
}

// AskCase asks the first of picks with checks left this month
// about cs, and checks the answer. It returns the pick used (rules only
// when none was asked), the raw answer and the checked one; anything that
// fails is ask_person. A count that can't be read stops at rules only
// (fail closed: nobody else's checks are spent on it).
func (c Chooser) AskCase(ctx context.Context, db Counter, repo string, picks []Pick, why string, cs recovery.Case) (Pick, string, recovery.Checked) {
	ctx, cancel := context.WithTimeout(ctx, AskTimeout)
	defer cancel()
	p, raw, refused := c.Ask(ctx, db, repo, picks, why, recovery.Instructions, cs.Render())
	if raw == "" {
		return p, "", recovery.Checked{Action: recovery.AskPerson, Sure: recovery.SureLow, Refused: refused}
	}
	return p, raw, recovery.Check(cs, raw)
}

// Ask asks the first of picks with checks left this month one
// question (system text and user text) and returns the pick used (rules
// only when none was asked) and its raw answer. With no answer, refused
// says why in words ("" when no helper was offered). It is every helper
// use's way to ask, so each counts against the same monthly checks.
func (c Chooser) Ask(ctx context.Context, db Counter, repo string, picks []Pick, why, system, user string) (pick Pick, raw, refused string) {
	refused = why
	for _, p := range picks {
		if p.Asker == nil {
			return p, "", refused
		}
		ok := false
		if p.PerMonth > 0 {
			var err error
			if ok, err = db.CountModelCheck(ctx, p.CountKey, p.PerMonth, c.Now()); err != nil {
				return Rules, "", "Mergepace couldn't count this month's checks"
			}
		}
		if !ok {
			refused = "the month's checks are used up"
			if p.PerMonth > 0 {
				c.Host.ToldUsedUp(ctx, repo, p.Conn == "") // the admins, once for the month
			}
			continue
		}
		raw, err := p.Asker.Ask(ctx, repo, p.Conn, system, user)
		if err != nil {
			c.logAskFailed(repo, p, err)
			return p, "", "the helper didn't answer"
		}
		c.Refused.clear(repo + "\x00" + p.Helper + "\x00" + p.Conn)
		return p, raw, ""
	}
	return Rules, "", refused
}

// AskInForce asks the helper repo has in force (cfg) one question, for a use
// that shows nothing when no model answers: raw is "" then, and by is who
// answered.
func (c Chooser) AskInForce(ctx context.Context, db Counter, repo string, cfg config.Config, system, user string) (by, raw string) {
	helper, conn := c.Default(cfg).RecoveryHelper()
	picks, why := c.Picks(ctx, repo, helper, conn, cfg)
	picks = picks[:len(picks)-1] // not rules only: they have no words for it
	if len(picks) == 0 {
		return "", ""
	}
	pick, raw, _ := c.Ask(ctx, db, repo, picks, why, system, user)
	if raw == "" {
		return "", ""
	}
	return PickName(pick), raw
}

// RulesName is what people see the rules called.
const RulesName = "Mergepace's rules"

// PickName is what people see p called.
func PickName(p Pick) string {
	if p.Asker == nil {
		return RulesName
	}
	return p.Asker.Name(p.Conn)
}

// repoModelKeys are the model keys of repo's organization (Host.RepoOrg) and
// that organization's level key; none, and known false, when the
// organization isn't known yet.
func (c Chooser) repoModelKeys(ctx context.Context, repo string) (org string, keys []store.Connection, known bool) {
	org = c.Host.RepoOrg(ctx, repo)
	if org == "" {
		return "", nil, false
	}
	host, ownerID, _ := strings.Cut(org, ":")
	return org, c.Host.ModelKeys(ctx, host, ownerID), true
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
func (c Chooser) repoModelKey(ctx context.Context, repo, conn string) (org string, key store.Connection, found keyFind) {
	org, keys, known := c.repoModelKeys(ctx, repo)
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

// What a helper connection's checks are counted under (CountKey):
// a model key's, or an agent connection's.
const (
	CountModel = "model"
	CountAgent = "agent"
)

// CountKey is what a connection of kind (CountModel, CountAgent)
// has its checks counted under: the connection within its organization,
// so no other organization's repositories can spend them, and kept apart
// by kind, so a model key and an agent connection never share a count.
func CountKey(kind, org, conn string) string { return kind + ":" + org + ":" + conn }

// InUse is "Who works it out" as Rules shows it in the normal view: the
// helper a check of owner's repositories would ask with the value v in
// force, as Picks orders them (the month's count aside, which changes on
// its own). orgKeys are that organization's saved model keys, read only
// when they matter.
func (c Chooser) InUse(ctx context.Context, owner string, orgKeys func() []store.Connection, v any) string {
	val, _ := v.(string)
	h, _ := levels.SplitHelper(val)
	switch h {
	case string(recovery.HelperHosted):
		if c.Hosted != nil {
			if n, _ := c.Host.HostedChecks(ctx, owner+"/-", ChecksAMonth(c.Hosted)); n > 0 {
				return HelperWords(val)
			}
		}
		if c.Models != nil && len(orgKeys()) > 0 {
			return HelperWords(string(recovery.HelperModel) + ":-")
		}
		return HelperWords(string(recovery.HelperRules))
	case string(recovery.HelperModel):
		// Only a key the organization still has saved is asked.
		_, conn := levels.SplitHelper(val)
		if c.Models == nil || !slices.ContainsFunc(orgKeys(), func(k store.Connection) bool { return k.ID == conn }) {
			return HelperWords(string(recovery.HelperRules))
		}
	}
	return HelperWords(val)
}

// HelperWords is the helper's value in words: "Rules only", "The
// hosted model", "Your own model key" or "Your own agent". A value that
// can't be read counts as rules only.
func HelperWords(v any) string {
	s, _ := v.(string)
	h, _ := levels.SplitHelper(s)
	switch h {
	case string(recovery.HelperHosted):
		return "The hosted model"
	case string(recovery.HelperModel):
		return "Your own model key"
	case string(recovery.HelperAgent):
		return "Your own agent"
	}
	return "Rules only"
}

// Asker is the asker for helper, or nil when it isn't offered here
// (rules, the organization's own agent, which is started instead, or a
// helper this server has no asker for).
func (c Chooser) Asker(helper string) Asker {
	switch helper {
	case string(recovery.HelperHosted):
		return c.Hosted
	case string(recovery.HelperModel):
		return c.Models
	}
	return nil
}

// ownerOf is the organization's login in repo ("acme/app"), in lower case.
func ownerOf(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}
