package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/store"
)

// Recovery by the organization's own agent (docs/design/recovery/README.md,
// "Your own agent"; #171). A recovery start is a start in the recovery
// role through the connection the repository picked; whichever way its
// run signs in (a waiting worker, a CI job's identity token, a person's
// connector session) it gets a recovery start key, which allows only
// start_info and recovery_answer. start_info links the start to its check
// and gives the recovery text and the case: nothing else.

// RecoveryLinks links a recovery start to its check and reads the case
// (store.DB).
type RecoveryLinks interface {
	LinkRecoveryStart(ctx context.Context, repo string, id int64, startID string) (store.RecoveryCheck, error)
}

// errRecoveryKey: the recovery start's key couldn't be made (the
// repository's code host and ID aren't known, or no keys are kept).
var errRecoveryKey = errors.New("the recovery start's key couldn't be made")

// errRecoveryCheckEnded answers start_info for a recovery start whose
// check is no longer waiting for it: no case is given.
var errRecoveryCheckEnded = &startInfoErr{http.StatusGone, "This recovery check has ended, or another run works it out: Mergepace isn't waiting for an answer from this start. Stop."}

// recoveryStartKey makes the start key of recovery start st, registered
// as made: never a worker's or a CI job's own role key. r names the
// repository; a code host or ID it leaves out is read from st's
// connection, then from the code host. With neither, no key (fail
// closed).
func (s *Server) recoveryStartKey(ctx context.Context, r agenttoken.Repo, st launcher.Start) (string, agenttoken.Claims, error) {
	if st.Role != launcher.RoleRecovery || s.Tokens == nil || s.Issued == nil {
		return "", agenttoken.Claims{}, errRecoveryKey
	}
	r.Name = st.Repo
	if r.Host == "" || r.ID == "" {
		if l, ok := s.recoveryLauncher(ctx, st.Repo, st.LauncherID); ok && l.Host != "" && l.RepoID != "" {
			r.Host, r.ID = l.Host, l.RepoID
		} else {
			r.Host, r.ID = s.CurrentRepoID(ctx, st.Repo)
		}
	}
	tok, c, err := s.Tokens.MakeRecoveryStart(r, st.LauncherID, st.ID, s.Now())
	if err == nil {
		err = s.Issued.Add(c, s.Now())
	}
	if err != nil {
		return "", agenttoken.Claims{}, err
	}
	return tok, c, nil
}

// recoveryWorkerRepo is the repository st is on as worker key w names it.
func recoveryWorkerRepo(w agenttoken.Claims, repo string) agenttoken.Repo {
	r := agenttoken.Repo{Name: repo}
	for i, name := range w.Repos {
		if strings.EqualFold(name, repo) && i < len(w.RepoIDs) {
			r.Host, r.ID = w.Host, w.RepoIDs[i]
		}
	}
	return r
}

// recoveryStartInfo is start_info's answer for recovery start st, which
// its caller holds now (bound): the start is linked to its check, and the
// answer is the recovery text and the case. No decisions, data, logs or
// review text. Through the connector (login set) the answer also gives
// the recovery key, once: only it can answer.
func (s *Server) recoveryStartInfo(ctx context.Context, st launcher.Start, ans startInfoAnswer, login string) (startInfoAnswer, error) {
	id, ok := dispatch.RecoveryCheckOf(st.Task)
	links, has := s.Recovery.Store.(RecoveryLinks)
	if !ok || !has {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	c, err := links.LinkRecoveryStart(ctx, st.Repo, id, st.ID)
	if errors.Is(err, store.ErrRecoveryNotOpen) {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	if err != nil {
		s.Log.Warn("start_info: linking a recovery start", "repo", st.Repo, "start", st.ID, "err", err)
		return startInfoAnswer{}, errStartsOff
	}
	if !c.Answered.IsZero() {
		return startInfoAnswer{}, errRecoveryCheckEnded
	}
	text := prompts.Recovery(st.Repo)
	sum := sha256.Sum256([]byte(text))
	ans.RoleText, ans.RoleTextVersion = text, hex.EncodeToString(sum[:6])
	ans.Why = startWhy{Rule: string(dispatch.RuleRecovery)}
	ans.RecoveryCase = c.Case
	if login != "" {
		key, err := s.recoveryConnectorKey(ctx, st)
		if errors.Is(err, errRecoveryKeyGiven) {
			return ans, nil // asked again: given once only
		}
		if err != nil {
			s.Log.Warn("start_info: a recovery start's run gets no recovery key", "repo", st.Repo, "start", st.ID, "err", err)
			return startInfoAnswer{}, &startInfoErr{http.StatusServiceUnavailable, "Mergepace couldn't make this run's recovery key, so it can't answer. Stop; a person is told."}
		}
		ans.RecoveryKey = key
	}
	return ans, nil
}

// recoveryKeyOnceID is the record that keeps start st to one recovery key
// given through the connector.
func recoveryKeyOnceID(st launcher.Start) string {
	return "recovery-key:" + strings.ToLower(st.Repo) + "/" + st.ID
}

// errRecoveryKeyGiven: the start's recovery key was given already.
var errRecoveryKeyGiven = errors.New("its recovery key was given already")

// recoveryConnectorKey is the recovery key of start st for the run that
// took it through a person's connector session, once per start on every
// server copy (the one-key-per-start record CI sign-in uses). The run
// keeps that person's own rights for every other tool; only the answer is
// bound to this key.
func (s *Server) recoveryConnectorKey(ctx context.Context, st launcher.Start) (string, error) {
	_, once := s.ciDeps()
	if once == nil {
		return "", errRecoveryKey
	}
	now := s.Now()
	ok, err := once.UseCIToken(ctx, recoveryKeyOnceID(st), st.Repo, st.ID, now.Add(agenttoken.RecoveryLifetime), now)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errRecoveryKeyGiven
	}
	tok, _, err := s.recoveryStartKey(ctx, agenttoken.Repo{}, st)
	return tok, err
}
