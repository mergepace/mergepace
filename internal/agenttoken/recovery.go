package agenttoken

import (
	"errors"
	"strings"
	"time"
)

// Recovery start keys (docs/design/recovery/README.md, "Your own agent";
// #139). When an organization picks its own agent to work out why work is
// stuck, Mergepace starts it in the recovery role. Its start key allows
// only start_info (to read the case) and recovery_answer (to answer once):
// it can't claim, push, review, approve, merge or report anything, so the
// agent can do no more than a model key could.

// RoleRecovery is a recovery start's role. It is never a worker's or a CI
// job's role (ValidRole leaves it out): only MakeRecoveryStart makes it.
const RoleRecovery = "recovery"

// RecoveryParentPrefix starts the Parent of a recovery start key:
// "recovery:" plus the ID of the connection that runs it.
const RecoveryParentPrefix = "recovery:"

// RecoveryLifetime is the longest a recovery start key lasts: an answer
// later than this is no use, and the check tells a person instead.
const RecoveryLifetime = 30 * time.Minute

// RecoveryTools are the only tools (and API calls) a recovery start key
// may use.
var RecoveryTools = []string{"start_info", "recovery_answer"}

// ErrRecoveryStart is returned by MakeRecoveryStart for a key that can't
// be made as asked.
var ErrRecoveryStart = errors.New("a recovery start key needs the repository's code host and ID, the connection and the start ID")

// MakeRecoveryStart returns the start key for recovery start startID that
// connection connID runs on repository r. It has no maker (Mergepace
// starts it, nobody pasted a key) and ends after RecoveryLifetime.
func (s *Signer) MakeRecoveryStart(r Repo, connID, startID string, now time.Time) (string, Claims, error) {
	if r.Name == "" || r.Host == "" || r.ID == "" || !validRepoID(r.Host, r.ID) ||
		connID == "" || len(connID) > 100 || strings.ContainsAny(connID, " \t\r\n") ||
		startID == "" || len(startID) > 40 {
		return "", Claims{}, ErrRecoveryStart
	}
	c, err := newClaims(r.Name, "", 0, now, now.Add(RecoveryLifetime))
	if err != nil {
		return "", Claims{}, err
	}
	c.Kind, c.Role, c.Parent, c.Start = KindStart, RoleRecovery, RecoveryParentPrefix+connID, startID
	c.Host, c.RepoID = r.Host, r.ID
	return s.seal(c)
}

// Recovery reports whether c is a recovery start key.
func (c Claims) Recovery() bool {
	return c.Kind == KindStart && c.Role == RoleRecovery && strings.HasPrefix(c.Parent, RecoveryParentPrefix)
}

// AllowsTool reports whether c may use tool (or its API call). Every key
// may, except a recovery start key, which may use RecoveryTools only. A
// key that names the recovery role or parent without being a recovery
// start key is malformed and never passes Check.
func (c Claims) AllowsTool(tool string) bool {
	if c.Role != RoleRecovery && !strings.HasPrefix(c.Parent, RecoveryParentPrefix) {
		return true
	}
	if !c.Recovery() {
		return false // fail closed
	}
	for _, t := range RecoveryTools {
		if t == tool {
			return true
		}
	}
	return false
}

// validStartRole is a start key's role check: a worker or CI role, or the
// recovery role on a recovery parent (and only there).
func validStartRole(c Claims) bool {
	if strings.HasPrefix(c.Parent, RecoveryParentPrefix) || c.Role == RoleRecovery {
		return c.Role == RoleRecovery && strings.HasPrefix(c.Parent, RecoveryParentPrefix) && c.By == "" && c.ID == 0
	}
	return ValidRole(c.Role)
}
