package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Claude runs Claude Code headless: `claude -p --output-format json`.
type Claude struct{}

func init() { Register(Claude{}) }

// Name is "claude".
func (Claude) Name() string { return "claude" }

// Spec describes the adapter.
func (Claude) Spec() integration.Spec {
	return integration.Spec{Name: "claude", Title: "Claude Code", Area: integration.AreaAgent, Docs: "docs/agents/claude.md", SkillsFolder: ".claude/skills", CanLimitSkills: true}
}

// SkillsOnlyArgs are the options that keep Claude Code from loading skills
// of the person's account (their user settings): only the checkout's own
// settings and skills are read (`--setting-sources project`).
func (Claude) SkillsOnlyArgs() []string { return []string{"--setting-sources", "project"} }

// Command is `claude -p --output-format json --strict-mcp-config <extra>
// -- <task>`. --strict-mcp-config uses only the MCP servers --mcp-config
// names (none unless the person's own arguments add some), so a run never
// loads the servers in the account's or the folder's settings, such as a
// Mergepace connector that acts as the person (#6587): the run talks to
// Mergepace through the mergepace command, with its own start key. It is
// in the command, not the defaults, so --agent-args can't drop it.
func (Claude) Command(extra []string, task string) []string {
	return withTask([]string{"claude", "-p", "--output-format", "json", "--strict-mcp-config"}, extra, task)
}

// Resume adds --continue, which goes on with the newest session of the folder
// (with -p, one started by -p counts too). The other options are given
// again: Claude Code doesn't restore them.
func (Claude) Resume(argv []string) []string {
	return slices.Insert(slices.Clone(argv), 2, "--continue")
}

// Env turns off the account's claude.ai connectors (which Claude Code
// loads by default when signed in with a claude.ai account), for the same
// reason as --strict-mcp-config in Command (#6587).
func (Claude) Env() map[string]string {
	return map[string]string{"ENABLE_CLAUDEAI_MCP_SERVERS": "false"}
}

// Defaults accept edits in the agent's folder and allow only the file tools
// and the shell (which runs the tests, git and mergepace), without asking.
// No Mergepace connector tool: a connector signs in as the person, with
// their write access, so a run talks to Mergepace with its own start key
// through the mergepace command (#6510).
func (Claude) Defaults() []string {
	return []string{"--permission-mode", "acceptEdits", "--allowedTools", strings.Join(claudeTools, ",")}
}

// SetByDefaults finds the permission and tool options (Claude Code adds up
// repeated --allowedTools lists, so a narrower saved list would be widened),
// and --settings, whose file can hold permissions the defaults would add to
// or replace.
func (Claude) SetByDefaults(args []string) []string {
	return optionsNamed(args, "--permission-mode", "--allowedTools", "--allowed-tools", "--dangerously-skip-permissions", "--settings")
}

// claudeTools are the tools the defaults allow without asking.
var claudeTools = []string{"Read", "Edit", "Write", "Glob", "Grep", "Bash"}

// claudeNarrowModes are the permission modes that allow no more than
// acceptEdits: the others (bypassPermissions, and any Mergepace doesn't
// know) count as looser.
var claudeNarrowModes = []string{"acceptEdits", "default", "plan", "dontAsk"}

// claudeOptions are the options Looser knows.
var claudeOptions = map[string]looserOpt{
	"--permission-mode": {1, func(v []string) string {
		if len(v) == 1 && slices.Contains(claudeNarrowModes, v[0]) {
			return ""
		}
		return fmt.Sprintf("the permission mode is %s instead of acceptEdits", strings.Join(v, " "))
	}},
	"--allowedTools":                       {-1, claudeMoreTools},
	"--allowed-tools":                      {-1, claudeMoreTools},
	"--disallowedTools":                    {-1, nil},
	"--disallowed-tools":                   {-1, nil},
	"--dangerously-skip-permissions":       {0, always("every permission check is skipped")},
	"--allow-dangerously-skip-permissions": {0, always("every permission check may be skipped")},
	"--add-dir": {-1, func(v []string) string {
		return "it may also edit files in " + strings.Join(v, ", ")
	}},
	"--settings": {1, func(v []string) string {
		return fmt.Sprintf("a settings file (%s), whose permissions Mergepace can't compare", strings.Join(v, " "))
	}},
	"--mcp-config": {-1, func(v []string) string {
		return fmt.Sprintf("MCP servers (%s): tools Mergepace can't compare", strings.Join(v, " "))
	}},
	"--strict-mcp-config":    {0, nil},
	"--model":                {1, nil},
	"--fallback-model":       {1, nil},
	"--max-turns":            {1, nil},
	"--append-system-prompt": {1, nil},
	"--verbose":              {0, nil},
}

// claudeMoreTools says which tools a tool list allows beyond the defaults'
// (a narrower command rule such as Bash(git:*) is within Bash). A path rule
// on a file tool, such as Edit(//etc/**), may reach files outside the
// agent's folder, which Mergepace can't compare, so it counts as looser
// (fail closed).
func claudeMoreTools(v []string) string {
	var more, paths []string
	for _, list := range v {
		for _, tool := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
			name, spec, hasSpec := strings.Cut(tool, "(")
			switch {
			case !slices.Contains(claudeTools, name):
				more = append(more, tool)
			case hasSpec && name != "Bash" && strings.TrimSuffix(spec, ")") != "":
				paths = append(paths, tool)
			}
		}
	}
	var out []string
	if len(more) > 0 {
		out = append(out, "tools also allowed without asking: "+strings.Join(more, ", "))
	}
	if len(paths) > 0 {
		out = append(out, "path rules Mergepace can't compare with the defaults (they may reach files outside the agent's folder): "+strings.Join(paths, ", "))
	}
	return strings.Join(out, "; ")
}

// Looser compares args with the defaults (see Adapter). Arguments that
// replace the defaults and leave out the permission mode or the tool list
// leave them to Claude Code's own settings files, which Mergepace can't
// read, so that counts as looser too (fail closed). Skipping every
// permission check is already listed, so nothing is added for it.
func (Claude) Looser(args []string) []string {
	out := looserArgs(args, claudeOptions)
	if len(optionsNamed(args, "--dangerously-skip-permissions")) > 0 {
		return out
	}
	if len(optionsNamed(args, "--permission-mode")) == 0 {
		out = append(out, "no permission mode: the one in Claude Code's own settings applies, which Mergepace can't compare")
	}
	if len(optionsNamed(args, "--allowedTools", "--allowed-tools")) == 0 {
		out = append(out, "no tool list: the tools Claude Code's own settings allow apply, which Mergepace can't compare")
	}
	return out
}

// SetByTier finds --model.
func (Claude) SetByTier(args []string) []string { return optionsNamed(args, "--model") }

// claudeTiers are Claude Code's stable model aliases, by tier.
var claudeTiers = map[string]string{"light": "haiku", "standard": "sonnet", "strong": "opus"}

// Tier uses Claude Code's stable model aliases.
func (Claude) Tier(tier string) []string {
	m := claudeTiers[tier]
	if m == "" {
		return nil
	}
	return []string{"--model", m}
}

// ModelTier reads the tier from a model's name by the same aliases the
// presets use: a name with "haiku" in it is light, "sonnet" standard,
// "opus" strong. Any other name is "" (not known).
func (Claude) ModelTier(model string) string { return aliasTier(model, claudeTiers) }

// Setup: Claude Code's own package; running `claude` once in a terminal
// asks the person to sign in. `claude auth status` prints JSON with
// loggedIn; it isn't confirmed that it fails when signed out, so its
// loggedIn is read too (claudeSignedIn).
func (Claude) Setup() Setup {
	return Setup{Check: []string{"claude", "--version"}, Install: "npm install -g @anthropic-ai/claude-code", SignIn: "claude",
		SignedIn: []string{"claude", "auth", "status"}, SignedInSays: claudeSignedIn, KeyEnv: "ANTHROPIC_API_KEY"}
}

// claudeSignedIn reads `claude auth status`: signed in unless it prints a
// JSON object whose loggedIn isn't true. Output that isn't JSON (a version
// that prints plain text) leaves the answer to the command's exit code.
// A loggedIn that is there but isn't true (false, or anything else) counts
// as signed out.
func claudeSignedIn(out string) bool {
	var st map[string]json.RawMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &st); err != nil {
		return true
	}
	v, ok := st["loggedIn"]
	return !ok || string(v) == "true"
}

// Collector reads the JSON result `claude -p` prints.
func (Claude) Collector() usage.Collector { return usage.NewClaudeCollector() }
