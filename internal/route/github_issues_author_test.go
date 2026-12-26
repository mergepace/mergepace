package route

import (
	"context"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/github"
)

// A GitHub task carries the files its text links to at GitHub's own file
// addresses, from the text already read, and whether who wrote it can
// write (attachments design, step 1).
func TestGitHubIssuesFindAttachedFiles(t *testing.T) {
	t.Parallel()
	is := github.Issue{Number: 5, Title: "Login breaks", HTMLURL: "https://github.com/acme/app/issues/5", AuthorAssociation: "MEMBER",
		Body: "Paths: a/x.go\n![login.png](https://github.com/user-attachments/assets/1) and https://example.com/other.png"}
	is.User.Login = "mia"
	g := GitHubIssues{Src: &fake{issues: []github.Issue{is}}, Label: func(string) string { return "agent-ready" }}
	tasks, err := g.Tasks(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want #5", tasks)
	}
	want := []attachments.File{{Name: "login.png", Kind: attachments.Picture}}
	if got := tasks[0].Attached; !reflect.DeepEqual(got, want) {
		t.Errorf("Attached = %+v, want %+v", got, want)
	}
	if tasks[0].AttachedBy != attachments.Writer {
		t.Errorf("AttachedBy = %q, want writer", tasks[0].AttachedBy)
	}
}

// Who wrote the text: from the association GitHub sent, or the answer this
// read already had; never asked for it alone, and Unknown when nothing
// says (it counts as one who can't write).
func TestTrustCheckAuthorOf(t *testing.T) {
	t.Parallel()
	c := trustCheck{writer: map[string]bool{"wren": true, "rae": false}}
	issue := func(login, assoc string) github.Issue {
		var is github.Issue
		is.User.Login, is.AuthorAssociation = login, assoc
		return is
	}
	for _, tc := range []struct {
		login, assoc string
		want         attachments.Author
	}{
		{"mia", "OWNER", attachments.Writer},
		{"col", "collaborator", attachments.Writer},
		{"otto", "NONE", attachments.NotWriter},
		{"cora", "CONTRIBUTOR", attachments.NotWriter},
		{"Wren", "", attachments.Writer},
		{"rae", "SOMETHING_NEW", attachments.NotWriter},
		{"nobody", "", attachments.Unknown},
		{"", "", attachments.Unknown},
	} {
		if got := c.authorOf(issue(tc.login, tc.assoc)); got != tc.want {
			t.Errorf("%s (%q): %q, want %q", tc.login, tc.assoc, got, tc.want)
		}
	}
}
