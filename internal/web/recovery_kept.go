package web

// A person check keeps the earlier cause (#284). When only a person can
// clear what is newly stuck, the rules tell, and the earlier told line
// stays while all it was about is still stuck (recovery.PersonTold). So
// that the Needs-you item keeps it too, that check saves the earlier
// check's answer again, with who gave it and, when the earlier check
// acted, what Mergepace did then and when that check opened (for Undo),
// all in its Result: its own helper stays the rules, and nothing is
// counted. An action already done keeps its pick for the Why (#297), and
// is never offered again: what was done (Did) stops its button.

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// recoveryEarlier is a helper's cause a person check keeps: the earlier
// check's answer as it was saved, who gave it (in plain words), and what
// Mergepace did then ("" for nothing) in the check opened at.
type recoveryEarlier struct {
	answer, action, target, sure string
	name                         string
	did                          string
	at                           time.Time
}

// recoveryKeptBy starts the Result of a person check that kept an earlier
// cause; then come the helper's name, and, when the earlier check acted,
// a line with what Mergepace did and a line with when that check opened.
const recoveryKeptBy = "the earlier cause kept, suggested by "

// recoveryKeptCause is last's cause to keep on a person check: its own
// when a helper gave it, or the one it kept itself; zero for none. An
// action last ran is kept as done, with the helper's own pick: Did stops
// its button (recoveryButton, recoveryNeedForViewer), so the Why still
// says what was picked (#297).
func (s *Server) recoveryKeptCause(ctx context.Context, repo string, last store.RecoveryCheck) recoveryEarlier {
	if last.Answer == "" {
		return recoveryEarlier{}
	}
	k := recoveryEarlier{answer: last.Answer, action: last.Action, target: last.Target, sure: last.Sure}
	if earlier, ok := recoveryKeptOf(last); ok {
		k.name = earlier.name
	} else if last.Helper != string(recovery.HelperRules) && last.Helper != "" {
		k.name = s.recoveryHelperName(ctx, repo, last.Helper, last.Connection)
	}
	if k.name == "" {
		return recoveryEarlier{}
	}
	if d := recoveryDidOf(last); d.did != "" {
		k.did, k.at = d.did, d.at
	}
	return k
}

// save puts k on a person check's end: its answer, and its name and what
// was done in Result. It stays an act while what was done is told.
func (k recoveryEarlier) save(end *store.RecoveryEnd) {
	end.Answer, end.Action, end.Target, end.Sure = k.answer, k.action, k.target, k.sure
	end.Result = recoveryKeptBy + oneLine(k.name)
	if k.did != "" {
		end.Decision = "act"
		end.Result += "\n" + oneLine(k.did) + "\n" + k.at.UTC().Format(time.RFC3339Nano)
	}
}

// oneLine is s with its line breaks made spaces.
func oneLine(s string) string { return strings.ReplaceAll(s, "\n", " ") }

// recoveryKeptOf reads a person check's kept cause back from c: its name,
// and what was done and when; ok false when c kept none.
func recoveryKeptOf(c store.RecoveryCheck) (k recoveryEarlier, ok bool) {
	rest, ok := strings.CutPrefix(c.Result, recoveryKeptBy)
	if !ok || c.Helper != string(recovery.HelperRules) {
		return recoveryEarlier{}, false
	}
	parts := strings.SplitN(rest, "\n", 3)
	k.name = parts[0]
	if len(parts) == 3 {
		if at, err := time.Parse(time.RFC3339Nano, parts[2]); err == nil {
			k.did, k.at = parts[1], at
		}
	}
	return k, k.name != ""
}

// recoveryDidOf is what Mergepace did for c, and when the check that did
// it opened: c's own act, or the one it kept; zero when nothing was done.
func recoveryDidOf(c store.RecoveryCheck) recoveryEarlier {
	if c.Decision != "act" {
		return recoveryEarlier{}
	}
	if k, ok := recoveryKeptOf(c); ok {
		return recoveryEarlier{did: k.did, at: k.at}
	}
	return recoveryEarlier{did: c.Result, at: c.Opened}
}
