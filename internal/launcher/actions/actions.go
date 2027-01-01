// Package actions makes the "Mergepace launcher" workflow file for GitHub
// Actions (#259): the file a person adds to their repository so the start
// event launcher (internal/launcher/startevent, kind code_host_event) can
// run an agent in their CI. Mergepace never writes the file itself; it
// offers it, filled in, on the code host's new-file page (UI design,
// "Files on GitHub").
//
// The job signs in to Mergepace with its CI identity token (`permissions:
// id-token: write`, `mergepace work --once`, POST /api/v1/ci-login), so the
// file needs two secrets: the agent's own API key and AGENT_GITHUB_TOKEN, a
// GitHub token that pushes the agent's branches and opens its pull requests
// (pushes made with the job's own token start no CI, so the agent's pull
// requests would show no test results). The job's own token can only read.
//
// It runs on workflow_dispatch only: CI sign-in gives a key only to the run
// Mergepace started, so a scheduled or relayed run could never sign in
// (owner's answer on #259, 2026-11-10). The three inputs Mergepace sends
// (role, start_id, reason) reach the steps only through env:, and so does
// every value the caller gives (the agent command, its install line, the
// model, the task sizes, Mergepace's address): nothing is pasted into a run: script.
//
// The package names no agent vendor: the agent is a registered agent
// adapter (internal/agent), whose install line the file uses, or any
// command; the caller names the agent's key secret.
//
// Design: docs/design/launch/README.md ("Start event for CI", "CI jobs sign
// in to Mergepace without a key"); docs/launchers/github-actions.md.
package actions

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/agent"
)

// Names the Agents screen and the docs show.
const (
	// WorkflowName is the workflow's name on the Actions tab.
	WorkflowName = "Mergepace launcher"
	// FileName is the first file's name in .github/workflows/: the name
	// its launcher is added with. A repository's later files are
	// FileNameN's (#1623).
	FileName = "mergepace-launcher.yml"
	// GitHubTokenSecret is the secret with the GitHub token the agent
	// pushes and opens pull requests with.
	GitHubTokenSecret = "AGENT_GITHUB_TOKEN"
	// FallbackSecret is the repository key for CI without identity
	// tokens (docs only: this file signs in with the identity token).
	FallbackSecret = "MERGEPACE_TOKEN"
	// Version is the mergepace version the file installs unless told
	// otherwise (docs/ci.md pins the same).
	Version = "v0.1.0"
	// GoVersion is the Go the job installs mergepace with.
	GoVersion = "1.27"
	// DefaultMaxMinutes is how long an agent run may take: mergepace work
	// --max-minutes. The job's own time limit is a little longer
	// (jobMargin), so work stops the agent and gives its task back first.
	DefaultMaxMinutes = 170
	// MaxMaxMinutes is the most --max-minutes may be: GitHub-hosted jobs
	// stop after 6 hours.
	MaxMaxMinutes = 350
	jobMargin     = 10
)

// Options are what one launcher's file needs.
type Options struct {
	// Server is Mergepace's https:// address (MERGEPACE_URL): the identity
	// token's audience.
	Server string
	// Agent is a registered agent adapter's name (agent.Names), or a
	// command that gets the task on stdin (mergepace work --agent).
	Agent string
	// KeySecret names the secret, and the variable the agent reads, that
	// holds the agent's own API key (the agent's docs name it).
	KeySecret string
	// Install is the command that installs the agent on the runner.
	// Empty: the adapter's own install line (agent.Setup.Install); a
	// command agent without one must already be on the runner.
	Install string
	// Version is the mergepace version installed (default Version).
	Version string
	// MaxMinutes is --max-minutes (default DefaultMaxMinutes).
	MaxMinutes int
	// Model is the model the agent runs, for an agent adapter that runs
	// any provider's models (agent.AnyModel): passed with the adapter's
	// own option. "" keeps the agent's own default; refused for any other
	// agent.
	Model string
	// Tiers are the task sizes the job serves (mergepace work --tiers),
	// known ones only; none: every size.
	Tiers []string
	// File is the file's name, one of FileNameN's; "" is FileName. The
	// workflow's name on the Actions tab follows its number, so two files
	// can be told apart there.
	File string
}

// MaxFiles is the most launcher files Mergepace names in one repository.
const MaxFiles = 50

// FileNameN is the name of a repository's n-th launcher file:
// mergepace-launcher.yml for the first, mergepace-launcher-2.yml for the
// second, and so on. Mergepace picks it, so nobody is asked for one.
func FileNameN(n int) string {
	if n <= 1 {
		return FileName
	}
	return fmt.Sprintf("mergepace-launcher-%d.yml", n)
}

// FileNumber is the number of a launcher file FileNameN names (1 for
// FileName); ok is false for any other name.
func FileNumber(name string) (n int, ok bool) {
	if name == FileName {
		return 1, true
	}
	rest, found := strings.CutPrefix(name, "mergepace-launcher-")
	if !found {
		return 0, false
	}
	digits, found := strings.CutSuffix(rest, ".yml")
	if !found || digits == "" || len(digits) > 2 || digits[0] == '0' {
		return 0, false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	fmt.Sscan(digits, &n)
	if n < 2 || n > MaxFiles {
		return 0, false
	}
	return n, true
}

// workflowName is the name on the Actions tab of the file named file:
// WorkflowName, with the file's number after the first.
func workflowName(file string) (string, error) {
	if file == "" {
		file = FileName
	}
	n, ok := FileNumber(file)
	if !ok {
		return "", fmt.Errorf("The workflow file's name must be %s, or %s and so on.", FileName, FileNameN(2))
	}
	if n == 1 {
		return WorkflowName, nil
	}
	return fmt.Sprintf("%s %d", WorkflowName, n), nil
}

var (
	secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,99}$`)
	versionRe  = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	// modelRe is a model's name: letters, digits and . _ : @ / + -, with
	// no space, quote, $ or brace, so it can't become a second argument
	// or a GitHub expression.
	modelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/+-]{0,199}$`)
)

// Workflow returns the workflow file for o. The error says in plain words
// what to change.
func Workflow(o Options) ([]byte, error) {
	server, err := checkServer(o.Server)
	if err != nil {
		return nil, err
	}
	o.Agent = strings.TrimSpace(o.Agent)
	if o.Agent == "" || len(o.Agent) > 300 || !printable(o.Agent) {
		return nil, errors.New("Say which agent runs: an agent's name (claude, codex …) or a command of one line, at most 300 characters.")
	}
	if err := checkSecret(o.KeySecret); err != nil {
		return nil, err
	}
	install := strings.TrimSpace(o.Install)
	if install == "" {
		if a, ok := agent.For(o.Agent); ok {
			install = a.Setup().Install
		}
	}
	if len(install) > 500 || !printable(install) {
		return nil, errors.New("The agent's install command must be one line, at most 500 characters.")
	}
	version := o.Version
	if version == "" {
		version = Version
	}
	if !versionRe.MatchString(version) {
		return nil, fmt.Errorf("The mergepace version must be a release tag such as %s.", Version)
	}
	minutes := o.MaxMinutes
	if minutes == 0 {
		minutes = DefaultMaxMinutes
	}
	if minutes < 1 || minutes > MaxMaxMinutes {
		return nil, fmt.Errorf("The time limit must be from 1 to %d minutes.", MaxMaxMinutes)
	}

	args, err := modelArgs(o.Agent, strings.TrimSpace(o.Model))
	if err != nil {
		return nil, err
	}
	tiers, err := fileTiers(o.Tiers)
	if err != nil {
		return nil, err
	}
	title, err := workflowName(o.File)
	if err != nil {
		return nil, err
	}

	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	w("# %s: runs one agent when Mergepace starts it (docs/launchers/github-actions.md).", title)
	w("# Secrets: %s (the agent's own API key) and %s (a GitHub token that can push", o.KeySecret, GitHubTokenSecret)
	w("# branches and open pull requests). Mergepace never sees them.")
	w("name: %s", title)
	w("")
	w("on:")
	w("  workflow_dispatch:")
	w("    inputs:")
	w("      role:")
	w("        description: builder, reviewer or planner")
	w("        required: true")
	w("      start_id:")
	w("        description: Mergepace's start ID")
	w("        required: true")
	w("      reason:")
	w("        description: why Mergepace started this run")
	w("        required: false")
	w("")
	w("# The job's own token only reads; the agent pushes with %s.", GitHubTokenSecret)
	w("permissions:")
	w("  contents: read")
	w("  id-token: write # signs in to Mergepace with the job's identity token")
	w("")
	w("# One run per start: a start run again waits for the first to finish.")
	w("concurrency:")
	w("  group: mergepace-launcher-${{ inputs.start_id }}")
	w("  cancel-in-progress: false")
	w("")
	w("jobs:")
	w("  agent:")
	w("    runs-on: ubuntu-latest")
	w("    timeout-minutes: %d", minutes+jobMargin)
	w("    steps:")
	w("      - uses: actions/setup-go@v7")
	w("        with: { go-version: %s }", q(GoVersion))
	w("      - name: Install mergepace")
	w("        env:")
	w("          MERGEPACE_VERSION: %s", q(version))
	w(`        run: go install "github.com/mergepace/mergepace/cmd/mergepace@${MERGEPACE_VERSION}"`)
	if install != "" {
		w("      - name: Install the agent")
		w("        env:")
		w("          MERGEPACE_AGENT_INSTALL: %s", q(install))
		w(`        run: bash -c "$MERGEPACE_AGENT_INSTALL"`)
	}
	w("      - name: Let git push with %s", GitHubTokenSecret)
	w("        env:")
	w("          GH_TOKEN: ${{ secrets.%s }}", GitHubTokenSecret)
	w(`        run: gh auth setup-git --hostname "${GITHUB_SERVER_URL#https://}"`)
	w("      - name: Run the agent")
	w("        # Inputs and settings reach the script only as variables.")
	w("        env:")
	w("          MERGEPACE_URL: %s", q(server))
	w("          MERGEPACE_ROLE: ${{ inputs.role }}")
	w("          MERGEPACE_START_ID: ${{ inputs.start_id }}")
	w("          MERGEPACE_REASON: ${{ inputs.reason }}")
	w("          MERGEPACE_AGENT: %s", q(o.Agent))
	w("          MERGEPACE_CLONE: ${{ github.server_url }}/{repo}.git")
	w("          MERGEPACE_MAX_MINUTES: %s", q(fmt.Sprint(minutes)))
	w("          MERGEPACE_TIERS: %s", q(tiers))
	if args != "" {
		w("          MERGEPACE_MODEL_ARGS: %s", q(args))
	}
	w("          %s: ${{ secrets.%s }}", o.KeySecret, o.KeySecret)
	w("          GH_TOKEN: ${{ secrets.%s }}", GitHubTokenSecret)
	w("        run: |")
	w(`          mergepace work --once --role "$MERGEPACE_ROLE" --agent "$MERGEPACE_AGENT" \`)
	if args != "" {
		w(`            --args "$MERGEPACE_MODEL_ARGS" \`)
	}
	w(`            --tiers "$MERGEPACE_TIERS" --clone "$MERGEPACE_CLONE" --max-minutes "$MERGEPACE_MAX_MINUTES"`)
	return []byte(b.String()), nil
}

// modelArgs is the --args value that runs model with agentName's adapter
// (its model option, then =model): "" without a model. A model is only for
// an adapter that runs any provider's models, and only a plain name.
func modelArgs(agentName, model string) (string, error) {
	if model == "" {
		return "", nil
	}
	ad, _ := agent.For(agentName)
	m, ok := agent.AnyModelOf(ad)
	if !ok {
		return "", errors.New("Only an agent that runs any provider's models takes a model here: leave the model empty.")
	}
	if !modelRe.MatchString(model) {
		return "", errors.New("A model's name is letters, digits and . _ : @ / + -, with no spaces, at most 200 characters.")
	}
	return m.ModelOption() + "=" + model, nil
}

// fileTiers is --tiers for tiers: the known ones in the agents' order,
// each once; every tier when none is given.
func fileTiers(tiers []string) (string, error) {
	if len(tiers) == 0 {
		return strings.Join(agent.Tiers, ","), nil
	}
	var out []string
	for _, t := range tiers {
		if !slices.Contains(agent.Tiers, t) {
			return "", fmt.Errorf("Pick the task sizes from %s.", strings.Join(agent.Tiers, ", "))
		}
	}
	for _, t := range agent.Tiers {
		if slices.Contains(tiers, t) {
			out = append(out, t)
		}
	}
	return strings.Join(out, ","), nil
}

// checkServer is Mergepace's address as the file names it: https, no
// user:password@, query or fragment. A path (a server installed under
// https://host/prefix) is kept: the job sends MERGEPACE_URL whole as the
// identity token's audience (cmd/mergepace/cilogin.go), and the server
// compares it with its whole public URL, path included, ignoring only a
// trailing slash (github.IDTokens.Audience), so the origin alone would be
// refused.
func checkServer(s string) (string, error) {
	s = strings.TrimSpace(s)
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !printable(s) {
		return "", errors.New("Mergepace's address must be its https:// address, e.g. https://mergepace.example.com, with nothing after the path.")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// checkSecret checks the agent key secret's name: one GitHub accepts, and
// none the file already uses.
func checkSecret(name string) error {
	switch {
	case name == "":
		return errors.New("Name the secret with the agent's own API key, as the agent's docs name it (capital letters, digits and _).")
	case !secretName.MatchString(name):
		return fmt.Errorf("%q can't be a secret's name: use capital letters, digits and _, starting with a letter.", name)
	case strings.HasPrefix(name, "GITHUB_"):
		return fmt.Errorf("GitHub keeps names starting with GITHUB_ for itself: name the agent's key secret differently than %s.", name)
	case strings.HasPrefix(name, "MERGEPACE_") || name == GitHubTokenSecret || name == "GH_TOKEN":
		return fmt.Errorf("%s is already used for something else in this file: name the agent's key secret differently.", name)
	}
	return nil
}

// q quotes s as a YAML double-quoted string (JSON's quoting is valid YAML).
func q(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// printable reports whether s is one line with no control characters.
func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}
