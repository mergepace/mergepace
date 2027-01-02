package prompts

import (
	"embed"
	"text/template"
)

// kindFilesFS holds the kind-files run's text, apart from the role texts.
//
//go:embed kindfiles.txt shared.txt
var kindFilesFS embed.FS

var (
	setup     = template.Must(template.ParseFS(files, "setup.txt", "shared.txt"))
	kindFiles = template.Must(template.ParseFS(kindFilesFS, "kindfiles.txt", "shared.txt"))
)

// KindFilesRule is the rule of the start an admin's "Ask one of your agents
// which files" makes when adding a kind of work (#1521): an improver start
// that proposes the kind's files.
const KindFilesRule = "kind_files"

// KindFiles is the task text for a kind-files run of repo: an improver start
// whose rule is KindFilesRule. It proposes which files a kind of work reads
// and changes nothing itself.
func KindFiles(repo string) string { return render(kindFiles, "kindfiles.txt", data{Repo: repo}) }

// DesignRule is the rule of the planner start a person's press of "Write a
// design first" makes (#1975): its text is the planner's design step, and
// only a start with this rule gets it (Scope).
const DesignRule = "design"

// SetupRule is the rule of the start a person's press of the button on
// Setup makes: an improver start that suggests settings.
const SetupRule = "setup"

// Setup is the task text for the setup run of repo ("owner/name"): an
// improver start whose rule is SetupRule. It proposes settings and a first
// draft of the agent rules, and changes nothing itself.
func Setup(repo string) string { return render(setup, "setup.txt", data{Repo: repo}) }

// Improving is the text for an improver start with this rule: the setup
// run's for SetupRule, the kind-files run's for KindFilesRule, the usual
// improver's for any other.
func Improving(repo, rule string) string {
	switch rule {
	case SetupRule:
		return Setup(repo)
	case KindFilesRule:
		return KindFiles(repo)
	}
	return Improver(repo)
}
