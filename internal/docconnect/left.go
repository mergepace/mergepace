package docconnect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// When the person who signed in leaves (#1366; docs/design/docsources,
// "Google Docs: a button first"; decided, owner, 2026-12-25): a connection
// made by signing in reads with that person's own account at the service,
// so it stops once they have no role left in the workspace, however they
// lost it. Their saved sign-in is deleted, agents keep the text read
// before (marked with the day it was read, as for a refused sign-in), and
// the workspace's admins are told once, for the connection, to connect it
// again. A person whose role only changed keeps it, and a connection made
// with a key is never stopped by this. In a workspace that gives a company
// group a role (#1639; decided on #1397, owner, 2026-12-31), a group
// counts when it is among the groups the person's newest company sign-in
// carried (or, while the company keeps its people in sync, the company's
// own answer); with nothing kept for them it can't be told, and the
// connection stays.
//
// It goes by who signed in, by their code host account ID, never by a
// login (which can be renamed and taken) nor by who added the connection.
// Leaver.Check runs before each read (Reader) and on the events that say
// someone lost access (Leaver.Account): no timer of its own.

// SignedBy is what a sign-in's secret records as who saved it (its
// store.SecretSet's By): the person's login, and the account at the
// service it reads with. AccountOf reads it back.
func SignedBy(login, account string) string { return login + " as " + account }

// AccountOf is the account a SignedBy line names, and who connected it; ok
// is false for any other line (a key's, which names only a login).
func AccountOf(by string) (login, account string, ok bool) {
	i := strings.LastIndex(by, " as ")
	if i < 0 {
		return "", "", false
	}
	return by[:i], by[i+len(" as "):], true
}

// Signer is the person who signed in for a connection: their code host
// account ID, and their login when they did.
type Signer struct {
	ID    int64
	Login string
}

// SignerOf is who signed in for c, a connection to spec's source, while it
// holds that sign-in: the ID saved with it (store.SecretSet's ByID). A
// sign-in saved before the ID was is matched only where that is certain:
// signed in under the login that added the connection, whose ID was saved
// then. ok is false for anything else (a key, no secret, a sign-in nobody
// can be told for), which this never stops.
func SignerOf(spec integration.Spec, c store.Connection) (Signer, bool) {
	if spec.SignIn == nil || c.SealedSecret == nil {
		return Signer{}, false
	}
	set, ok := c.SecretsSet[spec.SignIn.Secret]
	if !ok {
		return Signer{}, false
	}
	login, _, ok := AccountOf(set.By)
	if !ok || strings.TrimSpace(login) == "" {
		return Signer{}, false
	}
	id := set.ByID
	if id <= 0 && c.AddedByID > 0 && strings.EqualFold(strings.TrimSpace(c.AddedBy), strings.TrimSpace(login)) &&
		!strings.EqualFold(c.AddedBy, store.DeletedAccount) {
		id = c.AddedByID
	}
	if id <= 0 {
		return Signer{}, false
	}
	return Signer{ID: id, Login: login}, true
}

// GrantStore says what a workspace's grants give a code host account
// (*store.DB is one): an account grant, and what its roles for company
// groups say of that person (#1639).
type GrantStore interface {
	CodeHostGrants(ctx context.Context, key, host string, userID int64) (account bool, groups store.GroupRole, err error)
}

var _ GrantStore = (*store.DB)(nil)

// LeftStore stops a connection whose signer left (*store.DB is one).
type LeftStore interface {
	MarkSignerLeft(ctx context.Context, id string, before []byte, login string, at time.Time) (bool, error)
}

var _ LeftStore = (*store.DB)(nil)

// Leaver stops the connections whose signer has no role left in their
// workspace.
type Leaver struct {
	// Host is the code host the signers' account IDs are of: the one
	// people sign in to Mergepace with.
	Host   string
	Grants GrantStore
	// Owner says whether s owns the code account org (its login; workspace
	// its level ID, store.OrgKey) on the code host now: fresh asks the
	// code host again. An error is "can't tell".
	Owner func(ctx context.Context, workspace, org string, s Signer, fresh bool) (bool, error)
	Store LeftStore
	Now   func() time.Time // nil: time.Now
	// Log, when set, says why a connection stays when whether its signer
	// is in a company group with a role can't be told. It never names a
	// group.
	Log *slog.Logger
}

// errCantTell is StillIn's answer when no role source can say.
var errCantTell = errors.New("docconnect: a role can't be read here")

// StillIn is whether s (an account on l.Host) has a role in workspace
// (its level ID, the key of its code account org): the code account is
// theirs, or the workspace gave them a role (an account grant, any role),
// or a group with a role there is among their company groups (#1639), or
// they own it on the code host. When a role can't be read, the answer is
// its error: never no. When the workspace gives groups roles and nothing
// kept says whether s is in one, the answer is yes: "can't tell" never
// stops a connection.
func (l *Leaver) StillIn(ctx context.Context, workspace, org string, s Signer, fresh bool) (bool, error) {
	in, _, err := l.stillIn(ctx, workspace, org, s, fresh)
	return in, err
}

// stillIn is StillIn, and unknown says the yes is only because whether s is
// in a group with a role can't be told.
func (l *Leaver) stillIn(ctx context.Context, workspace, org string, s Signer, fresh bool) (in, unknown bool, err error) {
	host, owner, ok := strings.Cut(workspace, ":")
	if !ok || host == "" || owner == "" || s.ID <= 0 || l.Grants == nil || l.Host == "" {
		return false, false, errCantTell
	}
	if host == l.Host && strconv.FormatInt(s.ID, 10) == owner {
		return true, false, nil // their own account
	}
	account, groups, err := l.Grants.CodeHostGrants(ctx, workspace, l.Host, s.ID)
	switch {
	case err != nil:
		return false, false, err
	case account, groups == store.InRoleGroup:
		return true, false, nil
	case l.Owner == nil:
		return false, false, errCantTell
	}
	yes, err := l.Owner(ctx, workspace, org, s, fresh)
	switch {
	case err != nil:
		return false, false, err
	case yes:
		return true, false, nil
	}
	unknown = groups == store.GroupsUnknown
	return unknown, unknown, nil
}

// Check stops c, a workspace connection to spec's source of the code
// account org, when the person who signed in for it has no role left in
// its workspace: their sign-in is deleted (only while it is still the
// one checked). left says it was stopped now. A connection that isn't a
// workspace's, or has no signer that can be told, is never stopped; an
// error (a role that can't be read) stops nothing.
func (l *Leaver) Check(ctx context.Context, spec integration.Spec, c store.Connection, org string, fresh bool) (left bool, err error) {
	s, ok := SignerOf(spec, c)
	if l == nil || !ok || c.Level != Level {
		return false, nil
	}
	in, unknown, err := l.stillIn(ctx, c.LevelID, org, s, fresh)
	if unknown && l.Log != nil {
		l.Log.Info("documents: a connection stays: the workspace gives company groups roles, and no groups are kept for the person who signed in for it (they haven't signed in with the company since), so whether they are still in the workspace can't be told",
			"connection", c.ID, "workspace", c.LevelID)
	}
	if err != nil && l.Log != nil {
		l.Log.Warn("documents: a connection stays: whether the person who signed in for it still has a role in the workspace can't be read now; checked again at the next read",
			"connection", c.ID, "workspace", c.LevelID, "err", err)
	}
	if err != nil || in {
		return false, err
	}
	if l.Store == nil {
		return false, errCantTell
	}
	return l.Store.MarkSignerLeft(ctx, c.ID, c.SealedSecret, s.Login, l.now().UTC())
}

func (l *Leaver) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Account checks, on an event that says account may have lost access to
// workspace (a role removed in Mergepace, a member removed on the code
// host), each of workspace's connections to the sources in all that
// account signed in for, asking the code host again: stopped is how many
// it stopped. It reads the database for the rest. An error leaves those
// not checked as they are: the check before each read tries again.
func (l *Leaver) Account(ctx context.Context, st Lister, all []sources.DocSource, workspace, org string, account int64) (stopped int, err error) {
	return l.Accounts(ctx, st, all, workspace, org, map[int64]bool{account: true})
}

// Accounts is Account for each account in accounts at once: workspace's
// connections are listed once.
func (l *Leaver) Accounts(ctx context.Context, st Lister, all []sources.DocSource, workspace, org string, accounts map[int64]bool) (stopped int, err error) {
	if l == nil || st == nil || workspace == "" || len(accounts) == 0 {
		return 0, nil
	}
	conns, err := st.LevelConnections(ctx, Level, workspace)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, c := range conns {
		src, ok := sourceNamed(all, c.Integration)
		if !ok {
			continue
		}
		if s, ok := SignerOf(src.Spec(), c); !ok || s.ID <= 0 || !accounts[s.ID] {
			continue
		}
		left, err := l.Check(ctx, src.Spec(), c, org, true)
		if err != nil {
			errs = append(errs, err)
		}
		if left {
			stopped++
		}
	}
	return stopped, errors.Join(errs...)
}

// sourceNamed is the source in all that reads through a connection and is
// named name.
func sourceNamed(all []sources.DocSource, name string) (sources.DocSource, bool) {
	for _, src := range all {
		if _, through := sources.ThroughOf(src); through && src.Name() == name {
			return src, true
		}
	}
	return nil, false
}

// LeftError is a read's reason when the person who signed in for title's
// connection left the workspace.
func LeftError(title string) error {
	return fmt.Errorf("The person who connected %s for this workspace has no role in it any more, so Mergepace stopped reading with their account. A workspace admin can connect it again under the workspace's Knowledge › Documents; until then agents get the text read before.", title)
}

// cantCheck is a read's reason when whether the signer is still in the
// workspace can't be told now: nothing new is read, and nothing deleted.
func cantCheck(title string) Read {
	return failed(fmt.Sprintf("Mergepace can't check just now whether the person who connected %s is still in this workspace, so it read nothing new. It tries again at the next read; agents get the text read before.", title))
}

// LeftLine is the Documents row's words for a connection whose signer
// (login) left on since.
func LeftLine(login, since string) string {
	return "Stopped " + since + ": " + login + ", who signed in for it, has no role in the workspace any more. Connect it again to read new text."
}
