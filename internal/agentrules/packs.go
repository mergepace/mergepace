package agentrules

import (
	"slices"

	"github.com/mergepace/mergepace/internal/principles"
)

// Starter packs (docs/design/projects, "Principles: rules that are
// checked", "Starter packs"): a set of principles added to a level in one
// click, each editable after. The packs are fixed here, so every server
// offers the same ones; adding one is no special case for the callers.

// The pack IDs, as the Rules page and Setup name them.
const (
	PackSecurity = "security"
	PackSmall    = "small"
	PackTests    = "tests"
	PackDocs     = "docs"
	PackClean    = "clean"
)

// SecretPattern is what the "No secrets in the code" rule looks for in added
// lines. It is the one copy: the rule and scripts/check.sh's secret-looking
// text check (internal/agentrules/secretscan) both use it.
const SecretPattern = `(?i)(secret|token|passw(or)?d|api[_-]?key)["']?\s*[:=]\s*["'][^"'\s]{12,}["']|-----BEGIN [A-Z ]*PRIVATE KEY-----|\bAKIA[0-9A-Z]{16}\b|\bghp_[0-9A-Za-z]{36}\b`

// SetupPacks are the packs Setup's merge step offers, ticked: Security
// basics + Tests with code.
var SetupPacks = []string{PackSecurity, PackTests}

// PackLine is one principle of a pack.
type PackLine struct {
	// Block is the block it adds: a principle (a plain block, advice, when
	// the line only points to a merge rule).
	Block Block
	// Says is what it checks and what happens, in plain words.
	Says string
	// OffUntilPicked: added switched off (Advise) until a person gives the text to
	// look for on Rules; Says tells how.
	OffUntilPicked bool
	// RiskyFilesRule: it points to the merge rule for risky files, which
	// adding the pack turns on when it is off (a stricter change).
	RiskyFilesRule bool
}

// Pack is a starter pack.
type Pack struct {
	ID, Title string
	// Asks is what it asks of agents, in one plain sentence.
	Asks  string
	Lines []PackLine
}

// Packs are the starter packs, in the order they are shown. Each call
// returns copies a caller may change.
func Packs() []Pack {
	rule := func(title, text string, c principles.Check, when string, applies ...string) Block {
		return Block{Title: title, Text: text, Principle: Principle{CheckedBy: ByRule, Check: &c, WhenFails: when, AppliesTo: applies}}
	}
	reviewer := func(title, text string) Block {
		return Block{Title: title, Text: text, Principle: Principle{CheckedBy: ByReviewer, WhenFails: Warn}}
	}
	return []Pack{
		{PackSecurity, "Security basics", "Keep passwords and keys out of the code. Changes to risky files wait for a reviewer agent on a strong AI model.", []PackLine{
			{Block: rule("No secrets in the code",
				"Never add a password, token or key to the code. Read secrets from the environment.",
				principles.Check{Kind: principles.AddsPattern, Pattern: SecretPattern, Regexp: true},
				BlockMerge),
				Says: "A change that adds a password or a key can't merge."},
			{Block: Block{Title: "Risky files need the strong reviewer",
				Text: "Changes to risky files (secrets, migrations, CI, sign-in, the rules for agents) are not merged until the strong reviewer approves. This is the merge rule for risky files."},
				Says:           "A change to risky files waits for a reviewer agent on a strong AI model. With none connected, a person has to approve it.",
				RiskyFilesRule: true},
			{Block: Block{Title: "Outside calls in one place",
				Text:      "Calls to other services go through one folder. Don't add new network calls anywhere else.",
				Principle: Principle{CheckedBy: ByReviewer, WhenFails: Advise}},
				Says:           "Agents are asked to call other services from one place. Nothing checks it yet.",
				OffUntilPicked: true},
		}},
		{PackSmall, "Small pull requests", "Change at most 400 lines in 20 files at once, and only the files the task names.", []PackLine{
			{Block: rule("Few lines changed", "Keep a pull request to 400 changed lines or fewer. Split bigger work.",
				principles.Check{Kind: principles.MaxLines, Max: 400}, Warn),
				Says: "A change of more than 400 lines gets a warning."},
			{Block: rule("Few files changed", "Keep a pull request to 20 changed files or fewer. Split bigger work.",
				principles.Check{Kind: principles.MaxFiles, Max: 20}, Warn),
				Says: "A change to more than 20 files gets a warning."},
			{Block: rule("Stay inside the task's files", "Change only the files the task names. Ask for more files first.",
				principles.Check{Kind: principles.OutsidePaths}, Warn),
				Says: "A change outside the files the task names gets a warning."},
		}},
		{PackTests, "Tests with code", "Add a test with every change to code.", []PackLine{
			{Block: rule("Tests come with code", "Every change to code comes with a test that fails without the change.",
				principles.Check{Kind: principles.CodeWithoutTests}, SendBack),
				Says: "Code changed without a test goes back to the agent."},
		}},
		{PackDocs, "Docs in step", "Change the docs together with what they describe.", []PackLine{
			{Block: reviewer("Docs change with code", "When a change alters what someone sees, sets up, calls or runs, the docs that describe it change in the same pull request."),
				Says: "The reviewer warns when a change leaves its docs behind."},
			{Block: reviewer("No doc left wrong", "The reviewer checks that no document is left wrong by the change."),
				Says: "The reviewer warns when a doc is wrong after a change."},
		}},
		{PackClean, "Clean code", "Use clear names, copy nothing, leave no dead code, and write errors that say what to do next.", []PackLine{
			{Block: reviewer("Clean code", "No dead code, clear names, no copied blocks, and errors say what to do next."),
				Says: "The reviewer warns about dead code, unclear names, copied code and errors that don't help."},
		}},
	}
}

// PackByID is the pack with that id.
func PackByID(id string) (Pack, bool) {
	i := slices.IndexFunc(Packs(), func(p Pack) bool { return p.ID == id })
	if i < 0 {
		return Pack{}, false
	}
	return Packs()[i], true
}

// AddPacks appends the lines of the packs to blocks, skipping a line whose
// title is already there (adding a pack twice adds nothing twice), and
// returns the new blocks (a copy), how many lines it added, and an error
// in the usual words when the level's blocks then don't fit its limits
// (Check). The blocks it returns are not numbered: saving numbers them.
func AddPacks(where string, blocks []Block, packs []Pack) ([]Block, int, error) {
	out := slices.Clone(blocks)
	added := 0
	for _, p := range packs {
		for _, l := range p.Lines {
			if slices.ContainsFunc(out, func(b Block) bool { return b.Title == l.Block.Title }) {
				continue
			}
			b := l.Block
			b.Check = cloneCheck(b.Check)
			b.AppliesTo = slices.Clone(b.AppliesTo)
			out = append(out, b)
			added++
		}
	}
	if err := Check(where, out); err != nil {
		return blocks, 0, err
	}
	return out, added, nil
}

func cloneCheck(c *principles.Check) *principles.Check {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Paths = slices.Clone(c.Paths)
	cp.Pairs = slices.Clone(c.Pairs)
	return &cp
}
