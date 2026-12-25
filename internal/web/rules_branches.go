package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// ---- Rules › More: Branch names (#3394) ------------------------------------
//
// Part 3 of #326: the pattern (agents.branch_name) and the types
// (agents.branch_types) of the branch Mergepace suggests for each task, set
// next to "Which pull requests come from agents" and saved the same way: at
// once, with the Saved line and Undo, and "Use the server's value". A name is
// only a suggestion for agents, so nothing here is looser or stricter.

// The actions of the Branch names row, sent to the agents' address.
const (
	branchSave   = "branch_save"
	branchServer = "branch_server"
)

// branchMaxForm bounds the Branch names form.
const branchMaxForm = 16 << 10

// branchView is the "Branch names" row.
type branchView struct {
	Repo string
	// Pattern and Types are the repository's own pattern and types, as the
	// fields show them (Types one "label or title prefix: type" per line),
	// or as sent when a save was refused.
	Pattern, Types string
	// ServerPattern and ServerTypes are the server's, shown as the fields'
	// placeholders.
	ServerPattern, ServerTypes string
	// Own: the repository has a pattern or types of its own.
	Own     bool
	CanEdit bool
	Note    string
	// Version is the version of the own values shown, sent with every
	// save: a save from a page that is out of date saves nothing.
	Version string
	// PatternError and TypesError are the fields' problems; Problem is why
	// a save saved nothing otherwise; Stale says the values changed since
	// the page was shown.
	PatternError, TypesError, Problem string
	Stale                             bool
	// Unchanged: the last save changed nothing.
	Unchanged bool
	// Example is a branch name built from a real open task, with the
	// values shown; ExampleFor says which task ("for #3331") and is empty
	// for a made-up one.
	Example, ExampleFor string
}

// Open says the "More" fold around Branch names starts open: a value of the
// repository's own is set, or a save left a problem or a note to read.
func (v *branchView) Open() bool {
	return v.Own || v.PatternError != "" || v.TypesError != "" || v.Problem != "" || v.Stale || v.Unchanged
}

// branchVersion is the version of the own pattern and types.
func branchVersion(pattern string, types map[string]string) string {
	sum := sha256.Sum256([]byte(pattern + "\x00" + branchTypesText(types)))
	return hex.EncodeToString(sum[:12])
}

// branchTypesText is types one "label or title prefix: type" per line, in
// alphabetical order.
func branchTypesText(types map[string]string) string {
	keys := make([]string, 0, len(types))
	for k := range types {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+": "+types[k])
	}
	return strings.Join(lines, "\n")
}

// parseBranchTypes reads the types field: one "label or title prefix: type"
// per line, the type after the last colon (so "Polish:: chore" is the title
// prefix "Polish:"). Blank lines are skipped. A line that isn't in that form
// is a problem, said in words.
func parseBranchTypes(text string) (map[string]string, string) {
	var out map[string]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		i := strings.LastIndexByte(line, ':')
		if i < 0 {
			return nil, fmt.Sprintf("%q needs a type after a colon, like enhancement: feat. Add one, or take the line off.", line)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
	}
	return out, ""
}

// branchSentence turns a config error ("the pattern must ...") into a
// sentence that starts "Nothing was saved."
func branchSentence(err error) string {
	msg := err.Error()
	if r := []rune(msg); len(r) > 0 {
		msg = strings.ToUpper(string(r[:1])) + string(r[1:])
	}
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return "Nothing was saved. " + msg
}

// mergedBranchTypes is the server's types with the repository's own on top
// (settings.Settings.Config does the same).
func mergedBranchTypes(base, own map[string]string) map[string]string {
	out := maps.Clone(base)
	if out == nil && len(own) > 0 {
		out = map[string]string{}
	}
	maps.Copy(out, own)
	return out
}

// branchViewFor is the row for the Rules form sf, as saved.
func (s *Server) branchViewFor(r *http.Request, repo string, sf *settingsForm, canEdit bool, note string) *branchView {
	base := s.Settings.Base
	v := &branchView{Repo: repo, Pattern: sf.Settings.AgentBranchName, Types: branchTypesText(sf.Settings.AgentBranchTypes),
		ServerPattern: config.BranchNameOrDefault(base.Agents.BranchName), ServerTypes: branchTypesText(base.Agents.BranchTypes),
		CanEdit: canEdit, Note: note,
		Version: branchVersion(sf.Settings.AgentBranchName, sf.Settings.AgentBranchTypes)}
	v.Own = v.Pattern != "" || len(sf.Settings.AgentBranchTypes) > 0
	if r != nil && r.Method == http.MethodGet && r.URL.Query().Get("saved") == savedAgents {
		v.Unchanged = r.URL.Query().Get("unchanged") == "1"
	}
	s.branchExample(r, repo, v, base)
	return v
}

// branchExample fills in v's example: a name built from the first open
// task with the pattern and types the fields show now (the server's where a
// field is empty). With no open task, or no router, a made-up one.
func (s *Server) branchExample(r *http.Request, repo string, v *branchView, base config.Config) {
	pattern := v.Pattern
	if config.BranchNameError(pattern) != nil || pattern == "" {
		pattern = v.ServerPattern
	}
	types, _ := parseBranchTypes(v.Types)
	n := settings.Naming{Pattern: pattern, Types: mergedBranchTypes(base.Agents.BranchTypes, config.CleanBranchTypes(types))}
	task, title, tier, labels := "#123", "Bug: Login page shows an error", "standard", []string(nil)
	var paths []string
	// A page drawn from kept state never reads the code host (#5658): it shows
	// the made-up example rather than wait on the task list.
	if s.Router != nil && r != nil && afterSaveAnswer(r) {
		// A save's answer uses the tasks last read, never reading them
		// again before it answers (#846).
		for _, t := range s.Router.CachedTasks(repo) {
			if settings.IsIssue(t.Ref) {
				task, title, tier, paths, labels = t.Ref, t.Title, t.Tier, t.Paths, t.Labels()
				v.ExampleFor = "for " + task
				break
			}
		}
	} else if s.Router != nil && r != nil && !keptHost(r.Context()) {
		if q, err := s.Router.Queue(r.Context(), repo); err == nil {
			for _, t := range q.Tasks {
				if settings.IsIssue(t.Task.Ref) {
					task, title, tier, paths, labels = t.Task.Ref, t.Task.Title, t.Task.Tier, t.Task.Paths, t.Task.Labels()
					v.ExampleFor = "for " + task
					break
				}
			}
		}
	}
	v.Example, _ = n.Suggest(task, title, paths, labels, tier)
}

// saveBranchNames saves the Branch names row (action branch_save with
// branch_name and branch_types, or branch_server: both cleared). Admin
// access is checked again here, whatever the page showed. A pattern or type
// that can't be used saves nothing and says why under its field. The save
// is made only when the version sent (v) is still the one in force.
func (s *Server) saveBranchNames(w http.ResponseWriter, r *http.Request, repo, action string) {
	pattern, typesText := strings.TrimSpace(r.PostFormValue("branch_name")), r.PostFormValue("branch_types")
	show := func(code int, stale bool, edit func(v *branchView)) {
		sf := s.formFor(r, repo)
		v := s.agentsViewFor(r, repo, sf)
		if v != nil && v.Branch != nil {
			if action == branchSave && !stale {
				v.Branch.Pattern, v.Branch.Types = pattern, typesText
				s.branchExample(r, repo, v.Branch, s.Settings.Base)
			}
			edit(v.Branch)
		}
		sf.Agents = v
		mf := s.newMergeForm(r, repo)
		mf.Jump = agentsJump
		if code == http.StatusServiceUnavailable {
			w.Header().Set("Retry-After", "60")
		}
		w.WriteHeader(code)
		s.renderRules(w, r, repo, mf, sf)
	}
	problem := func(code int, msg string) { show(code, false, func(v *branchView) { v.Problem = msg }) }
	if ok, p := s.mayEdit(r.Context(), r, repo); !ok {
		if p != "" {
			problem(http.StatusServiceUnavailable, p)
			return
		}
		problem(http.StatusForbidden, "Nothing was saved: only the repository's admins can change branch names.")
		return
	}
	if !s.settingsReady() {
		problem(http.StatusServiceUnavailable, "Nothing was saved: saved settings are still loading. Try again in a minute.")
		return
	}
	if _, _, err := s.editChecked(r.Context(), repo); editStop(err) {
		problem(http.StatusServiceUnavailable, "Nothing was saved: "+err.Error())
		return
	}
	base := s.Settings.Base
	var types map[string]string
	if action == branchSave {
		var why string
		if types, why = parseBranchTypes(typesText); why != "" {
			show(http.StatusUnprocessableEntity, false, func(v *branchView) { v.TypesError = "Nothing was saved. " + why })
			return
		}
		var perr, terr string
		if err := config.BranchNameError(pattern); err != nil {
			perr = branchSentence(err)
		}
		if err := config.BranchTypesError(types); err != nil {
			terr = branchSentence(err)
		}
		if perr != "" || terr != "" {
			show(http.StatusUnprocessableEntity, false, func(v *branchView) { v.PatternError, v.TypesError = perr, terr })
			return
		}
		// Only what differs from the server is the repository's own, so a
		// later change on the server still reaches it.
		if pattern == config.BranchNameOrDefault(base.Agents.BranchName) {
			pattern = ""
		}
		for k, t := range types {
			if base.Agents.BranchTypes[k] == t {
				delete(types, k)
			}
		}
		if len(types) == 0 {
			types = nil
		}
	} else {
		pattern = ""
	}
	sent, by, at := r.PostFormValue("v"), s.user(r), s.Now().UTC()
	var changed []levels.Setting
	stale := false
	_, _, err := s.updateHeld(r.Context(), s.heldByOf(r), repo, func(st *settings.Settings) {
		changed, stale = nil, false
		if sent != branchVersion(st.AgentBranchName, st.AgentBranchTypes) {
			stale = true
			return
		}
		if st.AgentBranchName != pattern {
			changed = append(changed, levels.BranchName)
		}
		if !maps.Equal(st.AgentBranchTypes, types) {
			changed = append(changed, levels.BranchTypes)
		}
		if len(changed) == 0 {
			return
		}
		st.AgentBranchName, st.AgentBranchTypes = pattern, types
		st.UpdatedBy, st.UpdatedAt = by, at
	})
	switch {
	case err != nil:
		code, msg, held := heldRefused(err, saveErrCode(w, err))
		if !held {
			msg = "Nothing was saved: " + msg
		}
		problem(code, msg)
		return
	case stale:
		show(http.StatusConflict, true, func(v *branchView) { v.Stale = true })
		return
	}
	to := repoPath(repo) + "/rules?saved=" + savedAgents + "&open=" + agentsJump
	if len(changed) == 0 {
		http.Redirect(w, r, to+"&unchanged=1#branch-names", http.StatusSeeOther)
		return
	}
	names := make([]string, len(changed))
	for i, c := range changed {
		names[i] = string(c)
		s.Log.Info("settings saved", "repo", repo, "by", by, "setting", string(c))
	}
	s.afterSettings(repo)
	http.Redirect(w, r, to+"&changed="+strings.Join(names, ",")+"#saved-line", http.StatusSeeOther)
}
