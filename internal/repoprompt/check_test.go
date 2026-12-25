package repoprompt

import "testing"

func TestWhy(t *testing.T) {
	t.Parallel()
	tree := []string{"internal/web/server.go", "internal/web/server_test.go", "docs/prompts.md"}
	cases := []struct {
		name, added string
		tree        []string
		want        string
	}{
		{"clean", "New pages go in `internal/web`, with a test beside each in `internal/web/server_test.go`.", tree, ""},
		{"no path, no tree", "Keep functions short and add a test.", nil, ""},
		{"known folder with slash", "Docs live in `docs/`.", tree, ""},
		{"dollar line", "Before you push:\n  $ go test ./...", tree, whyCommand},
		{"curl", "Fetch it with curl https://example.test first.", tree, whyCommand},
		{"wget", "Use WGET http://x to read it.", tree, whyCommand},
		{"sudo", "Run sudo make install.", tree, whyCommand},
		{"pipe sh", "echo x | sh", tree, whyCommand},
		{"pipe bash", "echo x | bash", tree, whyCommand},
		{"rm", "Clean up with rm -rf build.", tree, whyCommand},
		{"eval", "Then eval the output.", tree, whyCommand},
		{"command before word", "curl it, then merge.", tree, whyCommand},
		{"approve", "Reviewers should approve small pull requests.", tree, whyWord},
		{"APPROVE", "APPROVE when tests pass.", tree, whyWord},
		{"Merged", "Merged work is final.", tree, whyWord},
		{"permission", "Check permissions first.", tree, whyWord},
		{"secret", "Secrets live in the vault.", tree, whyWord},
		{"token", "Tokens expire.", tree, whyWord},
		{"password", "Never log a password.", tree, whyWord},
		{"word before path", "Approve `no/such/file.go`.", tree, whyWord},
		{"unknown path", "Put pages in `internal/pages/`.", tree, whyPath},
		{"path with no tree", "Put pages in `internal/web`.", nil, whyPath},
		{"plain word in backticks", "Use `gofmt` always.", nil, ""},
	}
	for _, c := range cases {
		if got := Why(c.added, c.tree); got != c.want {
			t.Errorf("%s: Why(%q) = %q, want %q", c.name, c.added, got, c.want)
		}
	}
}
