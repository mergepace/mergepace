package web

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// handOutErr is a refusal of handOutTask: what the person reads, and the
// HTTP status the page answers with.
type handOutErr struct {
	msg  string
	code int
}

// handOutTask hands task ref of repo out again for login (accountID its
// code host ID), once the caller checked they may: the task set aside for
// its review rounds starts them over (saved with who did it), the one set
// aside for its claims given back is handed out again, or both. A task that
// isn't set aside is refused, and so is anything that can't be read or
// saved (fail closed). The page's "Hand it out again" and the connector's
// hand_out_again share it (#6458). A task whose error came back after its
// second fix (route.ErrorAgainWaits) is set aside the same way, and the
// same press starts it, once: the next agent may take it.
func (s *Server) handOutTask(ctx context.Context, repo, ref, login string, accountID int64) *handOutErr {
	if e, done := startErrorAgain(ctx, s.ownList(), s.Log, s.Launch.kick, repo, ref, login); done {
		return e
	}
	if s.TaskRounds == nil && !s.keepsGiveBacks() && s.ownList() == nil {
		return &handOutErr{handOutNoDatabase, http.StatusServiceUnavailable}
	}
	// Set aside for its review rounds, for its claims given back (#5114),
	// or both: each is read, and one that can't be read refuses (fail
	// closed).
	var st map[string]store.TaskRoundState
	var err error
	rounds := false
	if s.TaskRounds != nil {
		var lim route.TaskLimits
		lim, err = s.TaskLimits(ctx, repo)
		if err == nil {
			st, err = s.TaskRounds.TaskRounds(ctx, repo, []string{ref})
		}
		if err != nil {
			s.Log.Warn("hand a task out again: read its review rounds", "repo", repo, "task", ref, "err", err)
			return &handOutErr{"Couldn't read " + ref + "'s review rounds just now, so nothing changed. Try again in a minute.", http.StatusServiceUnavailable}
		}
		rounds = st[ref].Rounds >= max(lim.ReviewRounds, 1)
	}
	givenBack := false
	if s.keepsGiveBacks() {
		givenBack, err = s.Router.GivenBack(ctx, repo, ref)
	}
	if err != nil {
		s.Log.Warn("hand a task out again: read its claims given back", "repo", repo, "task", ref, "err", err)
		return &handOutErr{"Couldn't read " + ref + "'s claims given back just now, so nothing changed. Try again in a minute.", http.StatusServiceUnavailable}
	}
	if !rounds && !givenBack {
		return &handOutErr{"That task isn't set aside any more. Reload Today to see what still waits.", http.StatusConflict}
	}
	if rounds {
		if err := s.TaskRounds.ResetTaskRounds(ctx, repo, ref, login, s.Now()); err != nil {
			s.Log.Warn("hand a task out again: save", "repo", repo, "task", ref, "err", err)
			return &handOutErr{"Couldn't save it, so " + ref + " stays set aside. Try again in a minute.", http.StatusServiceUnavailable}
		}
	}
	if givenBack {
		if err := s.Router.HandOutAgain(ctx, repo, ref); err != nil {
			s.Log.Warn("hand a task out again: save its claims given back", "repo", repo, "task", ref, "err", err)
			return &handOutErr{"Couldn't save it, so " + ref + " stays set aside. Try again in a minute.", http.StatusServiceUnavailable}
		}
	}
	s.Log.Info("task handed out again", "repo", repo, "task", ref, "by", login)
	if rounds {
		s.dropSplit(ctx, repo, ref, login, accountID)
		if st[ref].Labelled {
			s.unlabelSetAside(ctx, repo, ref)
		}
	}
	s.Launch.kick(repo)
	return nil
}

// startErrorAgain starts repo's own task ref for login when it waits for a
// person after its error came back past a second fix. done says the press
// is answered: started (e nil), or refused because it couldn't be saved.
func startErrorAgain(ctx context.Context, own *route.Builtin, log *slog.Logger, kick func(repo string), repo, ref, login string) (e *handOutErr, done bool) {
	if own == nil || !own.Owns(ref) {
		return nil, false
	}
	started, err := own.Start(ctx, repo, ref, login)
	if err != nil {
		log.Warn("hand a task out again: start a task whose error came back", "repo", repo, "task", ref, "err", err)
		return &handOutErr{"Couldn't save it, so " + ref + " stays set aside. Try again in a minute.", http.StatusServiceUnavailable}, true
	}
	if !started {
		return nil, false
	}
	log.Info("task handed out again", "repo", repo, "task", ref, "by", login)
	kick(repo)
	return nil, true
}

// mcpHandOutAgain is the connector's hand_out_again (#6458): from a
// person's own session signed in with write access to the repository
// (asked fresh), it does what "Hand it out again" on Today does. Runs
// Mergepace started (an agent name ending in a start ID) and access keys
// are refused: setting a task aside waits for a person, and only a
// person's own session lifts it (a key's tools don't list it).
func (s *Server) mcpHandOutAgain(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct{ Repo, Agent, Task string }
	if err := decode(args, &a); err != nil {
		return nil, err
	}
	if _, _, ok := launcher.StartIDFromAgent(strings.TrimSpace(a.Agent)); ok {
		return nil, &mcp.UserError{Msg: "hand_out_again is for a person's own session: runs Mergepace started can't hand a set-aside task out again. Comment on the task why it should go out again, and stop."}
	}
	u := mcpUser(ctx)
	if u == nil || u.ID == 0 {
		return nil, &mcp.UserError{Msg: signInAgain}
	}
	ref := strings.TrimSpace(a.Task)
	if ref == "" || len(ref) > 200 {
		return nil, &mcp.UserError{Msg: `Say which task to hand out again: task, its reference such as "#12".`}
	}
	repo, err := s.pickRepo(ctx, a.Repo, a.Agent, true) // write access, asked fresh
	if err != nil {
		return nil, err
	}
	if e := s.handOutTask(ctx, repo, ref, u.Login, u.ID); e != nil {
		return nil, &mcp.UserError{Msg: e.msg}
	}
	return map[string]any{"repo": repo, "task": ref, "status": "handed_out",
		"text": "Handed " + ref + " out again in " + repo + ": its review rounds and claims given back start over, and the next builder can take it."}, nil
}
