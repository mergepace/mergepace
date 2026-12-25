package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No reloads (#2985): a plain form that posts and reloads the whole page
// is listed here, file by file, with how many are left. A form with hx-post
// (or hx-boost, which htmx sends as an in-place page change) is fine. The
// numbers may only go down as pages move to htmx (#2971); a new plain form
// fails this test, so the form gets hx-post or a reason is written here.
var plainPostFormsLeft = map[string]int{
	"account.html":  2, // sign out of this browser, sign out everywhere
	"agents.html":   3, // the merge settings, the Agents' form and reviewers run as me
	"clilogin.html": 5, // the command line's sign-in steps, each a full page
	// Continue to the code host: it answers with a redirect to another site,
	// which htmx can't follow.
	"connectgroup.html": 1,
	"layout.html":       1, // Sign out in the header menu (boosted by its header)
	"levels.html":       7, // settings at levels: restore, use, undo and save
	"merge.html":        5, // Rules: mode, resume starts, follow and require
	"repo.html":         1, // only-known agents
	"stopusing.html":    1, // Remove on the admin page
}

var formTag = regexp.MustCompile(`(?i)<form\b[^>]*>`)

// plainPostForms returns the form tags in src that post without htmx
// (no hx-post, no hx-boost) and so reload the whole page.
func plainPostForms(src string) []string {
	var out []string
	for _, tag := range formTag.FindAllString(src, -1) {
		lower := strings.ToLower(tag)
		if strings.Contains(lower, `method="post"`) && !strings.Contains(lower, "hx-post") && !strings.Contains(lower, "hx-boost") {
			out = append(out, tag)
		}
	}
	return out
}

func TestPlainPostForms(t *testing.T) {
	t.Parallel()

	src := `<form method="post" action="/a">` +
		`<form hx-post="/b" method="post">` +
		`<form method="POST" action="/c" hx-boost="true">` +
		`<form method="get" action="/d">` +
		`<form class="row" method="post" action="{{if .X}}/e{{end}}" id="f">`
	got := plainPostForms(src)
	if len(got) != 2 || !strings.Contains(got[0], `action="/a"`) || !strings.Contains(got[1], `action="{{if .X}}/e{{end}}"`) {
		t.Fatalf("plain forms: got %q, want the forms to /a and /e only", got)
	}
}

// Every template's plain forms are within the list above (no page posts
// with a full reload, except the ones still to move).
func TestNoNewPlainPostForms(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates found: %v", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		forms := plainPostForms(string(b))
		if allowed := plainPostFormsLeft[name]; len(forms) > allowed {
			t.Errorf("%s has %d plain forms that post and reload the page, %d allowed; give each one hx-post and a swap target (see the No reloads tests in internal/web):\n%s",
				name, len(forms), allowed, strings.Join(forms, "\n"))
		}
	}
}
