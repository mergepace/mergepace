package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/store"
)

// recovery_answer: a recovery start's one answer (docs/design/recovery/
// README.md, "Your own agent"; #139). Only a recovery start key may call
// it, for its own start; the answer is kept as text on the open check that
// start works out, once, and the recovery runner checks it against the
// case (recovery.Check) and decides. Nothing here reads the answer as more
// than a JSON object.

// recoveryAnswerMax is the most of an answer taken.
const recoveryAnswerMax = 4000

// RecoveryAnswers keeps an agent helper's answer (store.DB).
type RecoveryAnswers interface {
	AnswerRecoveryCheck(ctx context.Context, repo, startID, raw string, now time.Time) error
}

const (
	msgRecoveryOnly     = "Only a recovery run Mergepace started can answer, with its own start key."
	msgRecoveryNotAsked = "Mergepace isn't waiting for an answer from this start: it already has one, or the check ended. Stop now."
	msgRecoveryShape    = `The answer must be one JSON object: {"cause": "...", "action": "...", "target": "...", "sure": "high, medium or low"}.`
	msgRecoveryKeyTool  = "This is a recovery run's start key: it can only read its start (start_info) and answer once (recovery_answer)."
)

// recoveryKeyAllows answers 403 for a request a recovery start key may not
// make: through the API, only start_info (GET /api/v1/starts/{start_id});
// on /mcp the tools are listed by AllowsTool. Other keys pass.
func recoveryKeyAllows(w http.ResponseWriter, r *http.Request, c agenttoken.Claims) bool {
	if !c.Recovery() {
		return true
	}
	if r.URL.Path == "/mcp" || (r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/starts/")) {
		return true
	}
	writeErr(w, http.StatusForbidden, msgRecoveryKeyTool)
	return false
}

// recoveryAnswerTool is recovery_answer's definition. The connector lists
// it (a person's call is refused: only a recovery start key answers);
// mcpKeyTools gives it to recovery keys only, and AllowsTool keeps every
// other tool from them.
func (s *Server) recoveryAnswerTool() mcp.Tool {
	return mcp.Tool{
		Name: "recovery_answer", Title: "Answer why work is stuck",
		Description: "For a recovery run Mergepace started: answer once, for your own start, with one JSON object: " +
			"cause (plain words, at most 2 sentences), action (one of the case's safe actions, or ask_person), target (the one the case lists with that action) and sure (high, medium or low). " +
			"Mergepace checks it against the case and decides. A second answer is refused.",
		InputSchema: obj(map[string]any{
			"start_id": map[string]any{"type": "string", "maxLength": 34, "description": "Your start ID. Optional: your start key's own."},
			"key":      map[string]any{"type": "string", "maxLength": 4000, "description": "The recovery_key start_info gave you, when you work through a person's connector session. Leave it out when you signed in with your start key."},
			"answer": obj(map[string]any{
				"cause":  map[string]any{"type": "string", "maxLength": 600},
				"action": map[string]any{"type": "string", "maxLength": 40},
				"target": map[string]any{"type": "string", "maxLength": 80},
				"sure":   map[string]any{"type": "string", "enum": []string{"high", "medium", "low"}},
			}, "action"),
		}, "answer"),
		Annotations: map[string]any{"destructiveHint": false},
		Call:        s.mcpRecoveryAnswer,
	}
}

func (s *Server) mcpRecoveryAnswer(ctx context.Context, args json.RawMessage) (any, error) {
	if len(args) > recoveryAnswerMax+recoveryKeyArgMax {
		return nil, &mcp.UserError{Msg: msgRecoveryShape}
	}
	var a struct {
		StartID string          `json:"start_id"`
		Key     string          `json:"key"`
		Answer  json.RawMessage `json:"answer"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, &mcp.UserError{Msg: msgRecoveryShape}
	}
	if len(a.Answer) > recoveryAnswerMax {
		return nil, &mcp.UserError{Msg: msgRecoveryShape}
	}
	c, ok := s.recoveryAnswerClaims(ctx, a.Key)
	if !ok {
		return nil, &mcp.UserError{Msg: msgRecoveryOnly}
	}
	if id := strings.TrimSpace(a.StartID); id != "" && id != c.Start {
		return nil, &mcp.UserError{Msg: msgRecoveryOnly}
	}
	var obj map[string]any
	if err := json.Unmarshal(a.Answer, &obj); err != nil || obj == nil {
		return nil, &mcp.UserError{Msg: msgRecoveryShape}
	}
	if act, _ := obj["action"].(string); strings.TrimSpace(act) == "" {
		return nil, &mcp.UserError{Msg: msgRecoveryShape}
	}
	db, ok := s.Recovery.Store.(RecoveryAnswers)
	if !ok {
		return nil, &mcp.UserError{Msg: msgRecoveryNotAsked}
	}
	raw, _ := json.Marshal(obj) // only the object, re-encoded
	err := db.AnswerRecoveryCheck(ctx, c.Repo, c.Start, string(raw), s.Now())
	switch {
	case errors.Is(err, store.ErrRecoveryAnswered):
		return nil, &mcp.UserError{Msg: msgRecoveryNotAsked}
	case err != nil:
		s.Log.Warn("recovery: save an agent's answer", "repo", c.Repo, "start", c.Start, "err", err)
		return nil, &mcp.UserError{Msg: "Mergepace couldn't save the answer. Try again in a minute."}
	}
	s.Log.Info("recovery: answer saved", "repo", c.Repo, "start", c.Start)
	// The next dispatcher run on the repository acts on it now, rather
	// than at its next timed run.
	s.Launch.kick(c.Repo)
	return map[string]any{"status": "saved", "next": "Stop now."}, nil
}

// recoveryKeyArgMax is the longest key argument read.
const recoveryKeyArgMax = 4000

// recoveryAnswerClaims is the recovery start key an answer is made with:
// the key the call signed in with, or, for a person's connector session
// (#171: its run keeps that person's rights for every other tool), the
// recovery_key start_info gave it, sent as key. A key sent with a call
// that signed in with a key must be that same start's. Anything else is
// refused: a person's own session can't answer without the key.
func (s *Server) recoveryAnswerClaims(ctx context.Context, key string) (agenttoken.Claims, bool) {
	signed, isKey := ctx.Value(keyClaimsKey{}).(agenttoken.Claims)
	key = strings.TrimSpace(key)
	if key == "" {
		return signed, isKey && signed.Recovery()
	}
	if len(key) > recoveryKeyArgMax || s.Tokens == nil || s.Issued == nil || (!isKey && mcpUser(ctx) == nil) {
		return agenttoken.Claims{}, false
	}
	c, err := s.Issued.CheckContext(ctx, s.Tokens, key, s.Now())
	if err != nil || !c.Recovery() {
		return agenttoken.Claims{}, false
	}
	if isKey && (!signed.Recovery() || signed.Start != c.Start || !strings.EqualFold(signed.Repo, c.Repo)) {
		return agenttoken.Claims{}, false
	}
	return c, true
}
