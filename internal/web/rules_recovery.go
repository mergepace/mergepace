package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// "When work gets stuck" on Rules (docs/design/recovery/README.md, "Modes";
// #141): one question (Tell me, Fix what's safe then tell me, Off) with the
// helper and three numbers folded under it as Change on their own rows.
// They are level settings (levels.RecoveryMode and the rest), so they are
// saved, locked, undone and asked "Looser:" first by the same code as every
// other row on the organization's and a project's Rules tab. Nothing here
// reads another service: the helper's choices come from saved connections.

// recoveryRuleSettings are the rows of the group, in order: the question,
// then the advanced ones.
var recoveryRuleSettings = []levels.Setting{
	levels.RecoveryMode, levels.RecoveryHelper, levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks,
}

// recoveryNumberSetting reports whether s is one of the three numbers.
func recoveryNumberSetting(s levels.Setting) bool {
	switch s {
	case levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks:
		return true
	}
	return false
}

// recoveryLooserText is the question the design shows before Fix is
// chosen, word for word.
const recoveryLooserText = "Looser: Mergepace may hand out tasks again, pause a connection, update a branch, run checks again, end a dead claim and start one extra fixer without asking you."

// recoveryModeChoices are the mode's choices in the design's order.
var recoveryModeChoices = []choice{
	{string(recovery.ModeTell), "Tell me"},
	{string(recovery.ModeFix), "Fix what's safe, then tell me"},
	{string(recovery.ModeOff), "Off"},
}

// recoveryModeTexts say what each mode does under its title.
var recoveryModeTexts = map[string]string{
	string(recovery.ModeTell): "Mergepace says what is stuck, why, and the one button. It does nothing for you.",
	string(recovery.ModeFix):  "Mergepace does one safe thing, then tells you what it did and whether it helped.",
	string(recovery.ModeOff):  "Rules only, as before: no extra checks.",
}

// recoveryModeTitle is a mode's title; an unknown value reads as Tell me,
// as config.Config.RecoveryMode reads it.
func recoveryModeTitle(v any) string {
	m, _ := v.(string)
	for _, ch := range recoveryModeChoices {
		if ch.Value == m {
			return ch.Title
		}
	}
	return recoveryModeChoices[0].Title
}

// recoveryHelperWords is the helper's value in words: "Rules only", "The
// hosted model", "Your own model key" or "Your own agent". A value that
// can't be read counts as rules only.
func recoveryHelperWords(v any) string {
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

// modelKeyEndOption is the connection option that keeps the last four
// characters of a key, for "Key ending …abcd". Never more than four.
const modelKeyEndOption = "key_end"

// modelKeyEnding is how a saved model key is shown: only its last four
// characters.
func modelKeyEnding(conn store.Connection) string {
	if e := conn.Options[modelKeyEndOption]; e != "" {
		return "Key ending …" + e
	}
	return "Key saved"
}

// orgModelKeys are the organization's model connections, saved, for the
// helper's choices. A project's call reads its organization's. Without a
// database, or when they can't be read, none (the question then offers
// rules only: fail closed).
func (s *Server) orgModelKeys(ctx context.Context, c *levelCall) []store.Connection {
	db := s.connectionStore()
	if db == nil || c.orgHost == "" || c.orgOwnerID == "" {
		return nil
	}
	all, err := db.LevelConnections(ctx, string(levels.Org), store.OrgKey(c.orgHost, c.orgOwnerID))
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

// recoveryHelperChoices are "Who works it out" choices for the call's
// level: Rules only always, the hosted model only where the server has one
// and the plan has checks, and each model key the organization saved where
// the server can ask one (Recovery.Models). cur
// is the value in force.
func (s *Server) recoveryHelperChoices(ctx context.Context, c *levelCall, cur string) []levelChoice {
	owner := c.target.Owner
	var out []levelChoice
	add := func(value, title, text string) {
		out = append(out, levelChoice{Value: value, Title: title, Text: text, On: value == cur})
	}
	add(string(recovery.HelperRules), "Rules only", "No model: the message is Mergepace's own words for what is stuck.")
	if s.Recovery.Hosted != nil {
		host := 0
		if h, ok := s.Recovery.Hosted.(interface{ ChecksAMonth() int }); ok {
			host = h.ChecksAMonth()
		}
		if n, _ := s.hostedChecksAMonth(ctx, owner+"/-", host); n > 0 {
			add(string(recovery.HelperHosted), "The hosted model", fmt.Sprintf("Up to %d checks a month on your plan.", n))
		}
	}
	if s.Recovery.Models == nil {
		return out // this server can't ask a model key: none is offered
	}
	for _, conn := range s.orgModelKeys(ctx, c) {
		add(levels.HelperValue(string(recovery.HelperModel), conn.ID), "Your own model key: "+conn.Options["model"], modelKeyEnding(conn)+".")
	}
	return out
}

// modelKeyPage is where an organization adds a model key.
func modelKeyPage(owner string) string { return "/o/" + owner + "/model-key" }

// recoveryNumberUnit is a number's words.
func recoveryNumberUnit(s levels.Setting) func(int) string {
	switch s {
	case levels.RecoveryAfter:
		return func(n int) string {
			if n%60 == 0 {
				return plural(n/60, "hour", "hours")
			}
			return strconv.Itoa(n) + " minutes"
		}
	case levels.RecoveryActions:
		return func(n int) string { return strconv.Itoa(n) + " a day" }
	}
	return func(n int) string { return strconv.Itoa(n) + " a month" }
}

// recoveryNumber is a recovery number's range and default, for
// howMuchNumberOf.
func recoveryNumber(s levels.Setting) (howMuchNumber, bool) {
	switch s {
	case levels.RecoveryAfter:
		return howMuchNumber{min: config.MinRecoveryAfter, max: config.MaxRecoveryAfter, def: config.DefaultRecoveryAfter, unit: recoveryNumberUnit(s)}, true
	case levels.RecoveryActions:
		return howMuchNumber{min: recovery.MinActionsADay, max: recovery.MaxActionsADay, def: recovery.DefaultActionsADay, unit: recoveryNumberUnit(s)}, true
	case levels.RecoveryChecks:
		return howMuchNumber{min: 1, max: config.MaxRecoveryChecksAMonth, def: config.DefaultRecoveryChecksAMonth, unit: recoveryNumberUnit(s)}, true
	}
	return howMuchNumber{}, false
}

// recoveryRowTitle is a row's title and hint.
func recoveryRowTitle(s levels.Setting) (title, hint string, ok bool) {
	switch s {
	case levels.RecoveryMode:
		return "When work gets stuck", "What Mergepace does when work stops moving and rules alone didn't help.", true
	case levels.RecoveryHelper:
		return "Who works it out", "Advanced. Only Mergepace's own facts go to a model, never titles, comments or code.", true
	case levels.RecoveryAfter:
		return "Recover after", "Advanced. How long something stays stuck before Mergepace looks into it.", true
	case levels.RecoveryActions:
		return "Most actions a day", "Advanced. For each repository.", true
	case levels.RecoveryChecks:
		return "Most checks a month", "Advanced. For each model key. When it is reached, rules only are used.", true
	}
	return "", "", false
}

// recoveryRowChoices fills the question's own choices; the helper's need
// the connections (recoveryHelperChoices, filled where a context exists).
func recoveryRowChoices(row *levelRow, d levels.Def, value any) {
	if d.Setting != levels.RecoveryMode {
		return
	}
	cur, _ := value.(string)
	if cur == "" || !config.KnownRecoveryMode(cur) {
		cur = string(recovery.ModeTell)
	}
	for _, ch := range recoveryModeChoices {
		row.Choices = append(row.Choices, levelChoice{Value: ch.Value, Title: ch.Title, Text: recoveryModeTexts[ch.Value], On: ch.Value == cur})
	}
}

// recoveryValueFrom reads the value a post sets for a recovery setting,
// or says what is wrong with it. A helper not on the page's choices (a
// model key of another organization, a connection that was removed) is
// refused: only a connection the organization saved counts.
func (s *Server) recoveryValueFrom(ctx context.Context, c *levelCall, d levels.Def, raw string) (any, string) {
	raw = strings.TrimSpace(raw)
	switch d.Setting {
	case levels.RecoveryMode:
		if !config.KnownRecoveryMode(raw) {
			return nil, levelPickText
		}
		return raw, ""
	case levels.RecoveryHelper:
		for _, ch := range s.recoveryHelperChoices(ctx, c, "") {
			if ch.Value == raw {
				return raw, ""
			}
		}
		return nil, "Nothing was saved: that choice isn't available here any more. Pick one of the choices."
	}
	return nil, levelPickText
}
