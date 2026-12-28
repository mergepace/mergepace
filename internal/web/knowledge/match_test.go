package knowledge

import (
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/principles"
)

// Match offers a check only for a rule that asks for what the check does. A
// rule that says no, has an exception or only has the check's word in it gets
// none, so nothing sends a change back that the rule wanted (#1568).
func TestMatch(t *testing.T) {
	t.Parallel()
	const (
		tests   = principles.CodeWithoutTests
		secrets = principles.AddsPattern
		lines   = principles.MaxLines
		files   = principles.MaxFiles
		task    = principles.OutsidePaths
	)
	for want, rules := range map[principles.Kind][]string{
		tests: {
			"Every change to code comes with a test.", "Every change needs a test", "Code changes must come with tests",
			"Always add tests", "Always add tests.", "Write unit tests for new code", "New code must be tested", "Tests are required",
			"every  change\nneeds a TEST", "All pull requests should include tests", "Be kind. Every change needs a test.", "A fix has a test that fails first",
		},
		secrets: {
			"No API keys in the repository", "Never commit a secret", "Never commit a secret.", "Don't commit passwords", "Don’t hardcode credentials",
			"Do not put tokens in the code", "Keep secrets out of the code", "Secrets must never be committed", "No secrets", "Passwords don't belong in git",
		},
		lines: {
			"At most 250 lines in one change", "Keep pull requests small", "Pull requests stay small.", "Small pull requests",
			"Keep every change under 300 lines", "No change has more than 300 lines", "Pull requests must not exceed 400 lines",
		},
		files: {"Change at most 10 files and 300 lines", "Never touch more than 1,000 files", "At most 20 files in one pull request", "Don't open pull requests with more than 30 files"},
		task: {
			"Change only files of the task", "Only change the files listed in the task", "Never touch files outside the task",
			"Stay within the task's files", "Don't change anything outside your task",
		},
		"": {
			// The opposite of the tests check, in each usual way.
			"Don't write tests for generated files.", "Don’t write tests for generated files", "Do not add tests", "Never add tests for prototypes",
			"No tests for scripts", "Changes without tests are fine", "Skip tests for docs", "Avoid adding tests",
			"Every change needs a test unless it is generated", "Every change needs a test, except in docs", "Tests are optional for scripts",
			"Small fixes don't need a test", "Tests are not required",
			// Only the word, or only a part of the changes.
			"Test accounts live in src/accounts", "Only change files in src when the test task asks for it", "Every change needs a test account",
			"Run the tests before you push", "The latest version wins", "Add tests in the tests folder", "Every change to the billing code needs a test",
			"Always add tests when you fix a bug", "Name tests after what they check",
			// Secrets.
			"Rotate the access tokens every month", "Passwords have at least 12 characters", "Never log passwords", "Never push tokens to other services", "Don't write passwords to the logs", "Never store passwords in plain text",
			"Never commit secrets, except the test ones", "It's fine to commit secrets in tests", "Ask before you use the API key", "Count tokens before each call",
			// Lines, files and small changes.
			"Files larger than 300 lines are fine", "Files stay under 300 lines", "Functions have at most 40 lines", "Pull requests with more than 300 lines are fine",
			"Pull requests under 100 lines skip review", "Changes over 500 lines need two reviews", "Read at most 5 files before you start",
			"Commit messages have at most 3 lines", "The first 10 lines say what the file does",
			"Small changes don't need a review", "Small pull requests merge first", "Don't make small changes", "A small change is fine",
			// The task's files.
			"Change files outside the task when you need to", "Files of the task are listed in its Paths line", "It's okay to touch files outside the task",
			"Keep the docs up to date", "Use clear names", "",
		},
	} {
		for _, words := range rules {
			o, ok := Match(words)
			switch {
			case want == "" && ok:
				t.Errorf("%q got the check %+v", words, o.Check)
			case want != "" && (!ok || o.Check.Kind != want || o.Fails == "" || o.Fails == agentrules.Advise):
				t.Errorf("%q: got %v %+v, want %s", words, ok, o.Check, want)
			}
		}
	}
}

// The limit in the words is the check's.
func TestMatchNumber(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]int{
		"Never touch more than 1,000 files":        1000,
		"At most 250 changed lines in one change":  250,
		"Every pull request has 40 files at most":  40,
		"Pull requests must not exceed 400 lines.": 400,
		"Change at most 10 files and 300 lines":    10,
	} {
		if o, ok := Match(words); !ok || o.Check.Max != want {
			t.Errorf("%q: %v %+v, want %d", words, ok, o.Check, want)
		}
	}
}
