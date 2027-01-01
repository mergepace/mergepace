package web

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
)

// instructionsFrom is the level the instructions in force for repo come
// from (levelOut.Locked when it locks them), for the answer that hands out
// a task: nil when res hands out nothing, the switch is off, or nothing
// sets instructions. instructions has already said what to do when levels
// can't be read.
func (s *Server) instructionsFrom(repo string, res route.Result) *levelOut {
	if s.Settings == nil || res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
		return nil
	}
	ctx := context.Background()
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if err != nil || lv == nil {
		return nil
	}
	r := lv.eff.Get(levels.Instructions)
	if !r.Set {
		return nil
	}
	return levelOutOf(r.From, r.LockedBy != nil)
}

// rulesPart is the rules for agents an answer carries (docs/design/
// projects, "Rules for agents add up"): every level's blocks, server
// first, with where each comes from, their version and the note on
// following them.
type rulesPart struct {
	Rules        []agentrules.Rule `json:"rules,omitempty"`
	RulesVersion string            `json:"rules_version,omitempty"`
	RulesNote    string            `json:"rules_note,omitempty"`
	// References are the documents the rules point to, as the caller may
	// read them (answerReferences): never their text, which get_reference
	// serves. rules_version covers their pins.
	References []referenceOut `json:"references,omitempty"`
	// Skills are the skills for the caller's role (answerReferences): a
	// task answer's builder's, can_merge's and approve_pr's reviewer's,
	// fetched with get_reference, never pasted. rules_version covers their
	// pins.
	Skills []skillOut `json:"skills,omitempty"`
	// RulesUnchanged is true when the caller sent the rules_version in force
	// and the rules are left out for that reason (unlessSent).
	RulesUnchanged bool `json:"rules_unchanged,omitempty"`
	// Decisions are the newest decisions people recorded for the repository,
	// with a task handed out (assignedRules): background data, never rules.
	// rules_version has their pin after its decisionsMark.
	Decisions *decisions.Data `json:"decisions,omitempty"`
}

// rulesUnchangedNote is the rules_note of an answer that leaves the rules out
// because the caller already has them.
const rulesUnchangedNote = "The rules for agents are unchanged since the rules_version you sent: keep following the ones you have."

// decisionsMark parts the rules_version of an answer that hands out a task:
// before it the rules' version, as in every answer that has rules, and after
// it the pin of the decisions (decisions.Data.Pin), which only this one has.
const decisionsMark = "."

// unlessSent is rp, or, when sent (a rules_version the caller says it last
// saw) names the rules in force, only that version and a note that the rules
// are unchanged, so the same block isn't sent on every call. The decisions
// stay when sent doesn't name them. An answer that has none keeps the ones
// sent names, so a can_merge between two tasks doesn't bring them all again.
// An answer with a warning in its note (the repository's own rules couldn't
// be read) is always whole: its version names only the server's rules.
func (rp rulesPart) unlessSent(sent string) rulesPart {
	sent = strings.TrimSpace(sent)
	rules, seen, _ := strings.Cut(sent, decisionsMark)
	own, pin, _ := strings.Cut(rp.RulesVersion, decisionsMark)
	if own == "" || rules != own || rp.RulesNote != agentrules.Note {
		return rp
	}
	out := rulesPart{RulesVersion: rp.RulesVersion, RulesNote: rulesUnchangedNote, RulesUnchanged: true}
	switch pin {
	case "":
		out.RulesVersion = sent
	case seen:
	default:
		out.Decisions = rp.Decisions
	}
	return out
}

// agentRulesUnread is added to the note when a repository's own rules can't be
// read just now: the answer then carries only the server's, and says so.
const agentRulesUnread = "This repository's own rules couldn't be read just now, so only the server's are listed: ask again before you approve or merge."

// agentRulesLevelsUnread follows agentRulesUnread when settings at levels
// are in force: the organization's and project's rules weren't read either,
// so none of theirs are listed.
const agentRulesLevelsUnread = "Its workspace's rules couldn't be read either."

// agentRulesMoved ends the note when the code host doesn't name, just now,
// the owner a repository's organization's and project's rules were saved
// for (levelsOwnerStill): their blocks are left out (rulesMovedNote).
const agentRulesMoved = "aren't sent: this repository moved. They come back once Mergepace has seen the move."

// rulesMovedNote is the note's sentence for a repository whose
// organization's and project's rules were left out because it moved away
// from org (agentRulesMoved).
func rulesMovedNote(org string) string {
	if org == "" {
		return "Rules from this repository's workspace " + agentRulesMoved
	}
	return "Rules from the workspace of " + org + " " + agentRulesMoved
}

// held says whether the rules in rp are fewer than the ones in force
// (some level unread, or left out because the repository moved): nothing
// is decided on them, so the merge check holds (fail closed), never
// deciding on fewer principles.
func (rp rulesPart) held() bool {
	return strings.Contains(rp.RulesNote, agentRulesUnread) || strings.Contains(rp.RulesNote, agentRulesMoved)
}

// rulesFor is the rules for agents in force for repo, as the caller in ctx
// may get them: the server's (agent_rules in its .mergepace.yml, the
// starter rules unless changed), then its organization's and its
// project's (settings at levels, once this copy reads them), then the
// repository's own (its settings). On a repository that isn't private
// now, the organization's and project's go only to a caller with live
// write there (readerRules). The references in force are listed only to a
// caller with live write on repo (answerReferences), and their pins join
// the version, so a reader's rules_version hashes only what that reader
// receives. Empty when no level has any rule and none lists a reference
// the caller may read. It is what can_merge and approve_pr answer, so the
// skills listed are the reviewer's.
func (s *Server) rulesFor(ctx context.Context, repo string) rulesPart {
	return s.rulesForRole(ctx, repo, []string{agentrules.RoleReviewer}, nil, false)
}

// rulesForPaths is rulesFor for work on paths: a principle's references are
// listed only when paths touch its applies to (Principle.Touches), so a
// docs task isn't told to read a guide about code it won't change. With
// known false (no task: a merge or an approval) every principle lists its
// references. rules_version is hashed before that, so it doesn't differ
// from one task to the next. It is what a task answer (next_task,
// claim_task) carries, so the skills listed are the builder's.
func (s *Server) rulesForPaths(ctx context.Context, repo string, paths []string, known bool) rulesPart {
	return s.rulesForKinds(ctx, repo, paths, known, nil)
}

// rulesForKinds is rulesForPaths for a task given kinds of work: the skills
// naming builder/<kind> for one of them are listed too.
func (s *Server) rulesForKinds(ctx context.Context, repo string, paths []string, known bool, kinds []string) rulesPart {
	return s.rulesForRole(ctx, repo, agentrules.BuilderRoles(kinds), paths, known)
}

// rulesForRole is rulesForPaths with the skills of role.
func (s *Server) rulesForRole(ctx context.Context, repo string, roles []string, paths []string, known bool) rulesPart {
	rp := s.readerRules(ctx, repo, s.allRulesFor(ctx, repo))
	// Rules only for planner or improver go into their role_text only.
	rp.Rules = agentrules.ForAnswers(rp.Rules)
	rp.References, rp.Skills = s.answerReferences(ctx, repo, roles...)
	if len(rp.Rules) == 0 && len(rp.References) == 0 && len(rp.Skills) == 0 && (rp.RulesNote == agentrules.Note || rp.RulesNote == "") {
		return rulesPart{}
	}
	if rp.RulesNote == "" {
		rp.RulesNote = agentrules.Note
	}
	rp.Rules = withPrincipleReferences(rp.Rules, rp.References)
	rp.RulesVersion = agentrules.Version(rp.Rules, append(referencePins(rp.References), skillPins(rp.Skills)...))
	if known && len(paths) > 0 {
		rp.Rules = onlyTouchedReferences(rp.Rules, paths)
	}
	return rp
}

// withPrincipleReferences lists on each principle the references it names
// (Principle.References) that refs holds, from its own level only: a name
// the caller may not read, or that has no pin yet, is left out.
func withPrincipleReferences(rules []agentrules.Rule, refs []referenceOut) []agentrules.Rule {
	out := slices.Clone(rules)
	for i := range out {
		out[i].References = nil
		for _, name := range out[i].Principle.References {
			for _, r := range refs {
				if r.Ref == name && r.From.Level == out[i].From.Level {
					out[i].References = append(out[i].References, agentrules.RuleReference{ID: r.ID, Title: r.Title, Ref: r.Ref, Pin: r.Pin})
					break
				}
			}
		}
	}
	return out
}

// onlyTouchedReferences drops the references of each principle whose applies
// to paths don't touch.
func onlyTouchedReferences(rules []agentrules.Rule, paths []string) []agentrules.Rule {
	out := slices.Clone(rules)
	for i := range out {
		// A task's paths are globs, so ask whether the two sets of patterns
		// can name the same file.
		if len(out[i].Principle.AppliesTo) > 0 && len(lease.OverlapAny(out[i].Principle.AppliesTo, paths)) == 0 {
			out[i].References = nil
		}
	}
	return out
}

// allRulesFor is rulesFor before the role filter and the read-level one:
// every block in force, server first, then the organization's and the
// project's, then the repository's own, stacked once (agentrules.Stack),
// so the repository's stricter overrides (Settings.PrincipleOverrides)
// tighten a principle from any level above. A repository's own blocks set
// below a level that locks rules are marked with it (From.AddedBeforeLock),
// as levels marks a project's. When the repository's own rules and
// overrides, or (with settings at levels) its organization's and
// project's, can't be read, only the server's are listed and the note says
// which weren't (fail closed: none is ever dropped silently). The merge
// check decides principles on this, whoever asks.
func (s *Server) allRulesFor(ctx context.Context, repo string) rulesPart {
	server := s.serverAgentRules()
	rules := agentrules.Stack(agentrules.Server(server))
	note := agentrules.Note
	if s.Settings != nil {
		if stack, movedFrom, ok := s.rulesLevelsOf(ctx, repo, agentrules.Server(server)); ok {
			rules = agentrules.Stack(stack...)
			if movedFrom != nil {
				note += " " + rulesMovedNote(*movedFrom)
			}
		} else {
			note += " " + agentRulesUnread
			if s.levelsOn(ctx) {
				note += " " + agentRulesLevelsUnread
			}
		}
	}
	if len(rules) == 0 && note == agentrules.Note {
		return rulesPart{}
	}
	return rulesPart{Rules: rules, RulesVersion: agentrules.Version(rules, nil), RulesNote: note}
}

// serverAgentRules is the server's rules for agents (agent_rules in its
// .mergepace.yml, the starter rules unless changed).
func (s *Server) serverAgentRules() []agentrules.Block {
	switch {
	case s.Settings != nil:
		return s.Settings.Base.AgentRules
	case s.Router != nil:
		return s.Router.Config.AgentRules
	}
	return nil
}

// rulesLevels is the four levels of repo's rules for agents, top first:
// server (as given), its organization's and project's (their rules
// resolved, from settings at levels; none while this copy doesn't read
// them), and its own blocks with its stricter overrides (from its
// settings). The level that locks rules above the repository carries the
// lock, so the repository's own blocks are marked. ok is false when its
// settings or its levels can't be read: then none is used. The
// organization's and project's blocks are left out while the code host
// doesn't name the owner they were saved for (rulesLevelsOf).
func (s *Server) rulesLevels(ctx context.Context, repo string, server agentrules.Level) ([]agentrules.Level, bool) {
	lv, _, ok := s.rulesLevelsOf(ctx, repo, server)
	return lv, ok
}

// rulesLevelsOf is rulesLevels with movedFrom set (to the organization's
// name, "" when it isn't known) when the organization's and project's
// blocks were left out because the code host doesn't name, on this
// answer, the owner they were saved for (levelsOwnerStill: moved to
// another owner, or the owner can't be read; fail closed, never the old
// organization's text). The owner is read only when there are such
// blocks, from the visibility answer kept (repoVisibilityOf).
func (s *Server) rulesLevelsOf(ctx context.Context, repo string, server agentrules.Level) (levelsOut []agentrules.Level, movedFrom *string, ok bool) {
	st, _, err := s.settingsChecked(ctx, repo)
	if settingsStop(err) {
		return nil, nil, false
	}
	org := agentrules.Level{From: agentrules.From{Level: agentrules.LevelOrganization}}
	project := agentrules.Level{From: agentrules.From{Level: agentrules.LevelProject}}
	if s.levelsOn(ctx) {
		rid := s.readRepoID(ctx, repo)
		lv, err := s.readLevels(ctx, repo, rid)
		if err != nil {
			return nil, nil, false
		}
		if lv != nil {
			for _, r := range lv.eff.Rules() {
				// The server's are given and the repository's own come
				// from its settings.
				switch r.From.Level {
				case agentrules.LevelOrganization:
					org.Resolved = append(org.Resolved, r)
				case agentrules.LevelProject:
					project.Resolved = append(project.Resolved, r)
				}
			}
			if by := lv.eff.Get(levels.AgentRules).LockedBy; by != nil && by.Kind != levels.Repo {
				// The lock goes on the level that set it, so the marks
				// name it (agentrules.LockName).
				at := &org
				switch by.Kind {
				case levels.Server:
					at = &server
				case levels.Group:
					at = &project
				}
				at.Lock = agentrules.Locked
				if by.Kind != levels.Server {
					at.From.Name = by.Name
				}
			}
			if len(org.Resolved) > 0 || len(project.Resolved) > 0 {
				if sr, still := s.levelsOwnerStill(ctx, repo, rid, s.repoOwnerOnce(ctx, repo)); !still {
					name := sr.OwnerLogin
					if len(org.Resolved) > 0 && org.Resolved[0].From.Name != "" {
						name = org.Resolved[0].From.Name
					}
					// The lock stays (stricter); only the text is held back.
					org.Resolved, project.Resolved = nil, nil
					movedFrom = &name
				}
			}
		}
	}
	own := agentrules.Repository(strings.ToLower(strings.TrimSpace(repo)), st.AgentRules)
	own.Overrides = st.PrincipleOverrides
	return []agentrules.Level{server, org, project, own}, movedFrom, true
}

// readerRules is rp as the caller in ctx may get it ("Rules text on public
// repositories"): on a repository that isn't private now (read from the
// code host, at most a few minutes old; one whose visibility can't be read
// counts as public), the organization's and project's blocks go only to a
// caller with live write there (not a grant, not the shared API token), so
// a reader gets the server's and the repository's own. rules_version is
// worked out again from what the caller gets.
func (s *Server) readerRules(ctx context.Context, repo string, rp rulesPart) rulesPart {
	fromAbove := func(r agentrules.Rule) bool {
		return r.From.Level == agentrules.LevelOrganization || r.From.Level == agentrules.LevelProject
	}
	if !slices.ContainsFunc(rp.Rules, fromAbove) {
		return rp
	}
	if aboveShown(ctx, s, repo) {
		return rp
	}
	rp.Rules = slices.DeleteFunc(slices.Clone(rp.Rules), fromAbove)
	rp.RulesVersion = agentrules.Version(rp.Rules, nil)
	if len(rp.Rules) == 0 && rp.RulesNote == agentrules.Note {
		return rulesPart{}
	}
	return rp
}

// aboveShown says whether the caller in ctx may get what a level above
// repo holds ("Rules text on public repositories"): repo is private now,
// or the caller has live write there (not a grant, not the shared API
// token). One whose visibility can't be read counts as public (fail
// closed). The workspace's rules and its decisions (#1547) use the same
// check, so they never disagree.
func aboveShown(ctx context.Context, s *Server, repo string) bool {
	if private, known := s.repoPrivate(ctx, repo); known && private {
		return true
	}
	return s.referenceWriter(ctx, repo, false) == nil
}

// assignedRules is rulesFor repo, and its decisions, when res hands out (or
// renews) a task, else nothing: an answer with no task has nothing to follow
// them for.
func (s *Server) assignedRules(ctx context.Context, repo string, res route.Result, sent string) rulesPart {
	return s.assignedRulesKinds(ctx, repo, res, sent, nil)
}

// assignedRulesKinds is assignedRules for a task given kinds of work.
func (s *Server) assignedRulesKinds(ctx context.Context, repo string, res route.Result, sent string, kinds []string) rulesPart {
	if res.Status != route.Assigned || res.Task == nil {
		return rulesPart{}
	}
	rp := s.rulesForKinds(ctx, repo, res.Task.Paths, true, kinds)
	rp.Decisions = s.startDecisions(ctx, repo)
	switch {
	case rp.RulesVersion == "":
	case rp.Decisions != nil:
		rp.RulesVersion += decisionsMark + rp.Decisions.Pin()
	case strings.Contains(sent, decisionsMark):
		return rp // none stands any more: whole, so the caller drops the ones it has
	}
	// A principle's references are listed per task, but rules_version is the
	// same for every task: "unchanged" would leave out the references a
	// different task needs. So with any principle naming references the
	// rules are sent in full.
	for _, r := range rp.Rules {
		if len(r.Principle.References) > 0 {
			return rp
		}
	}
	return rp.unlessSent(sent)
}
