package web

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// editChecked is what the settings and merge rules forms show, and what
// "Looser:" compares a save with: settingsChecked, except that settings
// saved before repository IDs were kept (settings.ErrNoRepoID, returned
// with them) are the ones saved under the name. Those are what a save
// changes (Settings.Update counts them as the repository's own) and it
// records the ID, so the form never shows the defaults while a save
// silently replaces stricter saved settings. They decide nothing until
// then: everything else still stops on settingsStop.
//
// Once this copy reads levels, the settings levels hold are the
// repository's own values at its level (levels.Overlay), the workspace's or
// the server's where it sets none, which is what a save starts from
// (saveHeld); own is also true when the
// level sets any.
func (s *Server) editChecked(ctx context.Context, repo string) (st settings.Settings, own bool, err error) {
	st, own, err = s.editSaved(ctx, repo)
	if editStop(err) || !s.levelsOn(ctx) {
		return st, own, err
	}
	chain, cerr := formChain(ctx, s, repo)
	if cerr != nil {
		return settings.Settings{}, false, cerr
	}
	var lvl levels.Level
	if chain.Repo != nil {
		lvl = chain.Repo.Level
	}
	server, _ := s.serverLevel()
	followed, _ := levels.Followed(chain.Chain(), server) // none while the levels above can't be used: nothing is saved then
	return levels.Overlay(st, levels.Over(lvl, followed), s.Settings.Base), own || setsOwn(lvl), err
}

// formChain is repo's levels as stored, for a form.
func formChain(ctx context.Context, s *Server, repo string) (store.StoredChain, error) {
	db := s.levelsStore()
	if db == nil {
		return store.StoredChain{}, route.ErrSettingsUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, pageWait(heldSaveWait))
	defer cancel()
	r, err := s.levelsRepo(ctx, repo, s.readRepoID(ctx, repo))
	var chain store.StoredChain
	if err == nil {
		chain, err = db.ReadChain(ctx, r)
	}
	if err != nil {
		s.Log.Warn("levels: couldn't read the repository's own settings for a form", "repo", repo, "err", err)
		return store.StoredChain{}, route.ErrSettingsUnavailable
	}
	return chain, nil
}

// afterReset is the settings in force for repo once the reset takes its own
// values away (resetHeld): the server's, with the workspace's over them.
// The reset's "Looser:" lines compare with it.
func afterReset(ctx context.Context, s *Server, repo string) (config.Config, error) {
	base := s.Settings.Base
	if !s.levelsOn(ctx) {
		return base, nil
	}
	chain, err := formChain(ctx, s, repo)
	if err != nil {
		return config.Config{}, err
	}
	server, _ := s.serverLevel()
	followed, err := levels.Followed(chain.Chain(), server)
	if err != nil {
		return config.Config{}, &levelsUnusableError{err: err}
	}
	if len(followed) == 0 {
		return base, nil
	}
	return levels.Overlay(settings.From(repo, base), levels.Over(levels.Level{}, followed), base).Apply(base), nil
}

// editSaved is editChecked on the saved row alone.
func (s *Server) editSaved(ctx context.Context, repo string) (st settings.Settings, own bool, err error) {
	st, own, err = s.settingsChecked(ctx, repo)
	if errors.Is(err, settings.ErrNoRepoID) {
		if saved, ok := s.Settings.Get(repo); ok && saved.RepoID == "" {
			return saved, true, err
		}
		// Filled in meanwhile: read again.
		st, own, err = s.settingsChecked(ctx, repo)
		if errors.Is(err, settings.ErrNoRepoID) {
			return settings.Settings{}, false, settings.ErrRepoIDUnknown
		}
	}
	return st, own, err
}

// editStop reports whether err from editChecked stops a form's save: as
// settingsStop, except for settings saved before IDs were kept, which a
// save fills in.
func editStop(err error) bool {
	return settingsStop(err) && !errors.Is(err, settings.ErrNoRepoID)
}

// settingsStop reports whether err from settingsChecked stops work: the
// repository's ID isn't known (yet), so neither its saved settings nor the
// defaults may be used. ErrReplaced doesn't stop: the defaults are used.
func settingsStop(err error) bool {
	return err != nil && !errors.Is(err, settings.ErrReplaced)
}

// settingsUnknown says whether err is a refusal because the settings in
// force can't be told just now (the repository's ID can't be read, or its
// saved settings don't record it yet): its text says why and what to do.
func settingsUnknown(err error) bool {
	return errors.Is(err, settings.ErrRepoIDUnknown) || errors.Is(err, settings.ErrNoRepoID)
}

// instructions is what an agent given res's task is told to do, and how
// often to renew its claim: from the claim it was given (each repository
// sets its claim length).
func (s *Server) instructions(repo string, res route.Result) string {
	if s.Settings == nil || res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
		return ""
	}
	ctx := context.Background()
	rid := s.readRepoID(ctx, repo)
	st, _, err := s.settingsAt(repo, rid)
	if settingsStop(err) {
		// The ID couldn't be read since the task was handed out
		// (handoutRefusal passed): no settings may be used.
		return err.Error() + " Give the claim back (release_claim) and ask for a task again later."
	}
	// The instructions and the claim length in force at levels, once the
	// switch is on: none may be used while they can't be read.
	lv, lerr := s.readLevels(ctx, repo, rid)
	if lerr != nil {
		return lerr.Error() + " Give the claim back (release_claim) and ask for a task again later."
	}
	if lv != nil {
		st.Instructions, _ = lv.eff.Get(levels.Instructions).Value.(string)
		if m, ok := lv.eff.Get(levels.ClaimMinutes).Value.(int); ok {
			st.ClaimMinutes = m
		}
	}
	var note string
	if err != nil { // replaced: the defaults, for the router's claim too
		note = replacedNote(err)
	}
	renew := finishText(s, repo, st, *res.Task) + quietRenewText(claimMinutes(*res.Lease, st.ClaimMinutes), s.quietMinutes(repo))
	branch, typ := s.taskBranch(ctx, repo, res, s.namingAt(ctx, repo, rid))
	var text string
	if res.Own != nil {
		text = st.InstructionsForOwnPullBranch(res.Task.Ref, res.Own.Number, res.Own.Branch, branch, typ)
	} else {
		text = st.InstructionsForBranch(res.Task.Ref, branch, typ)
	}
	if st.Instructions == "" && len(res.Lease.Paths) == 0 && len(res.Task.Paths) == 0 {
		text = noFilesText(text)
	}
	return note + text + " " + renew
}

// noFilesSentence is said in place of "touching only the files you were
// given" to a task that was given none.
const noFilesSentence = "The task names no files: change only what it needs, and list them in the pull request."

// noFilesText is the default instructions text for a task with no files:
// the clause that sends the agent to files it was never given is replaced
// by noFilesSentence. A repository's own instructions don't pass through
// here.
func noFilesText(text string) string {
	return strings.ReplaceAll(text, ", touching only the files you were given.", ". "+noFilesSentence)
}

// finishText asks for the words that end task t when its pull request
// merges (route.ClosingRefs), where the default text has none: a task on a
// list that isn't an issue ("LIN-482", "mp-7f3c1a"). Its branch says whose
// pull request it is, but only these words mark it done where it came from.
// "" for work an agent named itself (on no list), and when the repository
// has its own text.
func finishText(s *Server, repo string, st settings.Settings, t route.Task) string {
	if st.Instructions != "" || settings.IsIssue(t.Ref) || strings.Contains(t.Ref, ":") {
		return ""
	}
	if t.SourceName == "" { // claimed by its name: the answer has only that
		if s.Router == nil {
			return ""
		}
		if _, listed := s.Router.TaskPaths(repo, t.Ref); !listed {
			return ""
		}
	}
	return "Write \"Fixes " + t.Ref + "\" in the pull request's description: when it merges, Mergepace marks the task done. "
}

// suggestedBranch is the branch an agent given res's task is told to use
// and its type (settings.Naming.Suggest, with the repository's own
// branch_name and branch_types); the task's own pull request's
// branch, unchanged, when it has one. "" when res hands out no task.
func suggestedBranch(res route.Result, n settings.Naming) (branch, typ string) {
	if res.Status != route.Assigned || res.Task == nil || res.Lease == nil {
		return "", ""
	}
	t := res.Task
	branch, typ = n.Suggest(t.Ref, t.Title, t.Paths, t.Labels(), t.Tier)
	if res.Own != nil && res.Own.Branch != "" {
		branch = res.Own.Branch
	}
	return branch, typ
}

// maxBranchTries is the most numbered branches (<branch>-2 on) taskBranch
// passes over before it suggests the last one anyway.
const maxBranchTries = 20

// taskBranch is suggestedBranch, passing over a branch a run left behind
// (#4220): one with a saved push from before res's claim was granted
// (BranchPushes) that no open pull request uses gets the next free
// <branch>-2, <branch>-3, … The task's own pull request's branch is kept
// as is. It never asks the git host: the pushes are saved from the push
// webhook and the open pull requests are the router's cached ones. A
// push that can't be read leaves the branch as suggestedBranch gives it.
func (s *Server) taskBranch(ctx context.Context, repo string, res route.Result, n settings.Naming) (branch, typ string) {
	branch, typ = suggestedBranch(res, n)
	if branch == "" || res.Own != nil || s.BranchPushes == nil {
		return branch, typ
	}
	pushes, err := s.BranchPushes.BranchPushes(ctx, repo, branch)
	if err != nil {
		s.Log.Warn("couldn't read the saved branch pushes; the branch is suggested as is", "repo", repo, "err", err)
		return branch, typ
	}
	if len(pushes) == 0 {
		return branch, typ
	}
	inUse := map[string]bool{}
	if s.Router != nil {
		pulls, _, _ := s.Router.CachedOpenPulls(repo)
		for _, p := range pulls {
			inUse[p.Branch] = true
		}
	}
	granted := res.Lease.Granted
	if granted.IsZero() {
		granted = s.now()
	}
	return freeBranch(branch, pushes, granted, inUse), typ
}

// freeBranch is branch, or the first of <branch>-2, <branch>-3, … (at
// most maxBranchTries) that has no push in pushes from before granted, or
// that an open pull request uses (inUse): a push since the claim was
// granted is the claimer's own.
func freeBranch(branch string, pushes map[string]time.Time, granted time.Time, inUse map[string]bool) string {
	b := branch
	for n := 2; n <= maxBranchTries+1; n++ {
		at, ok := pushes[b]
		if !ok || !at.Before(granted) || inUse[b] {
			return b
		}
		b = branch + "-" + strconv.Itoa(n)
	}
	return b
}

// claimMinutes is how long l lasts from its grant or last renewal, in
// whole minutes (the claim actually made, which is what the agent must
// renew); fallback when that can't be worked out.
func claimMinutes(l lease.Lease, fallback int) int {
	from := l.Granted
	if l.Renewed.After(from) {
		from = l.Renewed
	}
	if m := int(l.Expires.Sub(from).Round(time.Minute) / time.Minute); !from.IsZero() && m > 0 {
		return m
	}
	return fallback
}

// replacedNote is the line put before an answer made with the defaults
// because the repository was replaced (err is settings.ErrReplaced).
func replacedNote(err error) string {
	return err.Error() + " The default settings apply. "
}

// replacedFormNext follows replacedNote on the settings form of a
// replaced repository: what to do next.
const replacedFormNext = "Change them below and save to give this repository its own."

// handoutRefusal is why no task may be handed out in repo now: its ID
// isn't known (yet), so neither its saved settings nor the defaults may be
// used (fail closed). nil when work may go on (a replaced repository gets
// the defaults).
func (s *Server) handoutRefusal(ctx context.Context, repo string) error {
	if s.Settings == nil {
		return nil
	}
	if _, _, err := s.settingsChecked(ctx, repo); settingsStop(err) {
		return err
	}
	return nil
}

// quietRenewText is renewText for a repository that gives a claim back
// after quiet minutes without a call from its run (#62): when that is
// shorter than the claim, the agent is told to renew at least every half
// of it, so a working run keeps its claim.
func quietRenewText(minutes, quiet int) string {
	if quiet > 0 && quiet < minutes {
		return fmt.Sprintf("Your claim lasts %d minutes, but is given back after %d minutes without a call from you: renew it at least every %d minutes while you work.", minutes, quiet, max(quiet/2, 5))
	}
	return renewText(minutes)
}

// renewText tells an agent when to renew.
func renewText(minutes int) string {
	every := max(minutes/2, 5)
	return fmt.Sprintf("Your claim lasts %d minutes: renew it about every %d minutes while you work.", minutes, every)
}

// quietMinutes is how long a claim in repo may go without a call from its
// run before it is given back (config.Config.QuietAfter, as the router's
// sweep reads it, route.Router.ReleaseStalled), or 0 for the claim's full
// length, also when the settings can't be read: then the sweep gives
// nothing back either.
func (s *Server) quietMinutes(repo string) int {
	if s.Router == nil {
		return 0
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return 0
	}
	return int(cfg.QuietAfter() / time.Minute)
}

// setsOwn reports whether the repository's level holds anything of its own:
// a value, or a lock other than open. An entry that only carries the value
// the workspace set on the repository (Entry.Workspace) is not its own.
func setsOwn(l levels.Level) bool {
	for _, e := range l.Settings {
		if e.IsSet() || (e.Lock != "" && e.Lock != levels.Open) {
			return true
		}
	}
	return false
}
