package agent

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/usage"
)

// Codex runs Codex headless: `codex exec --json`. exec never asks for
// approval.
type Codex struct{}

func init() { Register(Codex{}) }

// Name is "codex".
func (Codex) Name() string { return "codex" }

// Spec describes the adapter.
func (Codex) Spec() integration.Spec {
	return integration.Spec{Name: "codex", Title: "Codex", Area: integration.AreaAgent, Docs: "docs/agents/codex.md"}
}

// codexAnyFolder lets `codex exec` start in a folder that isn't a git
// repository, as the worker's own empty folder for each start is: without
// it Codex ends at once. It switches off that one check and nothing else:
// the sandbox, its folder and its network stay as the other options say,
// and the folder isn't saved as trusted.
const codexAnyFolder = "--skip-git-repo-check"

// Command is `codex exec --json --skip-git-repo-check <extra> -- <task>`.
// Codex refuses an option given twice, so it isn't added to extra that has
// it.
func (Codex) Command(extra []string, task string) []string {
	argv := []string{"codex", "exec", "--json"}
	if len(optionsNamed(extra, codexAnyFolder)) == 0 {
		argv = append(argv, codexAnyFolder)
	}
	return withTask(argv, extra, task)
}

// KeepsTopGit is true: the sandbox keeps the .git of the folder Codex
// starts in read-only, so it can't make a branch there.
func (Codex) KeepsTopGit() bool { return true }

// codexEffort is the older spelling of how hard Codex reasons, which newer
// versions warn about; codexNewEffort is the option that replaced it.
const (
	codexEffort    = "model_reasoning_effort"
	codexNewEffort = "--effort"
)

// Help is `codex exec --help`, which lists --effort in the versions that
// have it.
func (Codex) Help() []string { return []string{"codex", "exec", "--help"} }

// ForHelp gives the reasoning setting as --effort where help lists it.
// Older versions refuse that option, so they keep the -c spelling.
func (Codex) ForHelp(help string, args []string) []string {
	if !slices.Contains(strings.Fields(help), codexNewEffort) {
		return args
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if (args[i] == "-c" || args[i] == "--config") && i+1 < len(args) {
			if level, ok := strings.CutPrefix(args[i+1], codexEffort+"="); ok {
				out = append(out, codexNewEffort, strings.Trim(level, `"'`))
				i++
				continue
			}
		}
		out = append(out, args[i])
	}
	return out
}

// codexEvent is the part of one line of `codex exec --json` that holds
// words: a message, or why the run or a turn failed.
type codexEvent struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Item    struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Said reads Codex's messages and errors.
func (Codex) Said(line []byte) string {
	var e codexEvent
	if json.Unmarshal(line, &e) != nil {
		return ""
	}
	switch {
	case e.Type == "item.completed" && e.Item.Type == "agent_message":
		return e.Item.Text
	case e.Type == "turn.failed":
		return e.Error.Message
	case e.Type == "error":
		return e.Message
	}
	return ""
}

// Defaults let the agent write only in its folder, with the network on (it
// pushes and calls Mergepace; limiting the network is the container's job).
func (Codex) Defaults() []string {
	return []string{"--sandbox", "workspace-write", "-c", "sandbox_workspace_write.network_access=true"}
}

// SetByDefaults finds the sandbox options, a profile (-p/--profile, which
// can set sandbox_mode), and -c/--config keys of the sandbox settings.
func (Codex) SetByDefaults(args []string) []string {
	out := optionsNamed(args, "--sandbox", "-s", "--full-auto", "--dangerously-bypass-approvals-and-sandbox", "-p", "--profile")
	return append(out, configKeys(args, "sandbox")...)
}

// codexSandbox says what a sandbox mode allows beyond workspace-write.
func codexSandbox(v []string) string {
	switch strings.Join(v, " ") {
	case "read-only", "workspace-write":
		return ""
	case "danger-full-access":
		return "no sandbox: the agent may change anything this user can"
	}
	return fmt.Sprintf("the sandbox %s, which Mergepace can't compare", strings.Join(v, " "))
}

// codexSafeKeys are -c settings that allow nothing more than the defaults.
var codexSafeKeys = []string{"model", codexEffort, "model_reasoning_summary", "model_verbosity",
	"sandbox_workspace_write.network_access"}

// codexConfig says what one -c key=value allows beyond the defaults.
func codexConfig(v []string) string {
	key, value, _ := strings.Cut(strings.Join(v, " "), "=")
	switch {
	case slices.Contains(codexSafeKeys, key):
		return ""
	case key == "sandbox_mode":
		return codexSandbox([]string{strings.Trim(value, `"'`)})
	case key == "sandbox_workspace_write.writable_roots":
		return "it may also write in " + value
	}
	return fmt.Sprintf("the setting %s, which Mergepace can't compare with the defaults", key)
}

// codexOptions are the options Looser knows.
var codexOptions = map[string]looserOpt{
	"--sandbox":   {1, codexSandbox},
	"-s":          {1, codexSandbox},
	"-c":          {1, codexConfig},
	"--config":    {1, codexConfig},
	"--full-auto": {0, nil},
	"--dangerously-bypass-approvals-and-sandbox": {0, always("no sandbox and no approvals")},
	"--yolo":       {0, always("no sandbox and no approvals")},
	"-p":           {1, codexProfile},
	"--profile":    {1, codexProfile},
	"--add-dir":    {-1, func(v []string) string { return "it may also write in " + strings.Join(v, ", ") }},
	"-C":           {1, codexCd},
	"--cd":         {1, codexCd},
	"-m":           {1, nil},
	"--model":      {1, nil},
	codexAnyFolder: {0, nil},
	codexNewEffort: {1, nil},
	"--color":      {1, nil},
}

func codexProfile(v []string) string {
	return fmt.Sprintf("the profile %s, whose sandbox settings Mergepace can't compare", strings.Join(v, " "))
}

func codexCd(v []string) string {
	return fmt.Sprintf("it works in %s instead of its own folder", strings.Join(v, " "))
}

// Looser compares args with the defaults (see Adapter). -ckey=value is
// read as -c key=value.
func (Codex) Looser(args []string) []string {
	norm := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") && len(a) > 2 && a[2] != '=' {
			norm = append(norm, "-c", a[2:])
			continue
		}
		norm = append(norm, a)
	}
	out := looserArgs(norm, codexOptions)
	// Arguments that replace the defaults and set no sandbox leave it to
	// Codex's config.toml, which Mergepace can't read: that counts as
	// looser (fail closed). Options that skip the sandbox are already
	// listed.
	if len(optionsNamed(norm, codexSandboxOptions...)) == 0 && len(configKeys(norm, "sandbox_mode")) == 0 {
		out = append(out, "no sandbox option: the sandbox in Codex's config.toml applies, which Mergepace can't compare")
	}
	return out
}

// codexSandboxOptions are the options that set the sandbox, or skip it.
var codexSandboxOptions = []string{"--sandbox", "-s", "--full-auto", "--dangerously-bypass-approvals-and-sandbox", "--yolo"}

// SetByTier finds -c/--config model_reasoning_effort and --effort.
func (Codex) SetByTier(args []string) []string {
	return append(configKeys(args, codexEffort), optionsNamed(args, codexNewEffort)...)
}

// configKeys returns the -c/--config settings in args whose key starts with
// prefix, as key=value, in every spelling: -c k=v, --config k=v,
// --config=k=v, -ck=v and -c=k=v.
func configKeys(args []string, prefix string) []string {
	var out []string
	for i, a := range args {
		kv, ok := "", false
		switch {
		case (a == "-c" || a == "--config") && i+1 < len(args):
			kv, ok = args[i+1], true
		case strings.HasPrefix(a, "--config="):
			kv, ok = strings.TrimPrefix(a, "--config="), true
		case strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") && len(a) > 2:
			kv, ok = strings.TrimPrefix(strings.TrimPrefix(a, "-c"), "="), true
		}
		if ok && strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return out
}

// Tier: Codex has no stable model alias, so every tier keeps the person's
// default model and sets how hard it reasons (ForHelp gives it the spelling
// the installed version takes).
func (Codex) Tier(tier string) []string {
	e := map[string]string{"light": "low", "standard": "medium", "strong": "high"}[tier]
	if e == "" {
		return nil
	}
	return []string{"-c", codexEffort + "=" + e}
}

// Setup: Codex's own package and sign-in.
func (Codex) Setup() Setup {
	return Setup{Check: []string{"codex", "--version"}, Install: "npm install -g @openai/codex", SignIn: "codex login",
		SignedIn: []string{"codex", "login", "status"}, KeyEnv: "CODEX_API_KEY"}
}

// Collector reads the event stream `codex exec --json` prints.
func (Codex) Collector() usage.Collector { return usage.NewCodexCollector() }
