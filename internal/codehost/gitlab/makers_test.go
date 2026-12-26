package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Who made a merge request: who opened it, each commit's author and committer,
// and who pushed. One that can't be told is never left out in silence.
func TestMakers(t *testing.T) {
	t.Parallel()
	const (
		ana  = `{"id":"gid://gitlab/User/1","username":"ana"}`
		ben  = `{"id":"gid://gitlab/User/2","username":"ben"}`
		note = `{"system":true,"body":"added 2 commits\n\n<ul>","author":{"id":3,"username":"cy"}}`
	)
	answer := func(commits, committers string, more bool) string {
		page := `"pageInfo":{"hasNextPage":false}`
		if more {
			page = `"pageInfo":{"hasNextPage":true}`
		}
		return `{"data":{"projects":{"nodes":[{"mergeRequest":{"author":` + ana + `,"commits":{` + page + `,"nodes":[` + commits + `]},"committers":{"pageInfo":{"hasNextPage":false},"nodes":[` + committers + `]}}}]}}}`
	}
	for name, c := range map[string]struct {
		notes, answer string
		status        int
		want          string
		unknown, err  bool
	}{
		"everyone":              {notes: note, answer: answer(`{"author":`+ana+`}`, ben, false), want: "ana ben cy"},
		"a note a person wrote": {notes: `{"system":false,"body":"added 1 commit","author":{"id":3,"username":"cy"}}`, answer: answer(`{"author":`+ana+`}`, "", false), want: "ana"},
		"a pusher not told":     {notes: `{"system":true,"body":"added 1 commit","author":{}}`, answer: answer(`{"author":`+ana+`}`, "", false), want: "ana", unknown: true},
		"an unknown address":    {answer: answer(`{"author":null},{"author":`+ben+`}`, "", false), want: "ana ben", unknown: true},
		"more commits":          {answer: answer(`{"author":`+ana+`}`, "", true), want: "ana", unknown: true},
		"no commit":             {answer: answer("", "", false), unknown: true},
		"none to see":           {answer: `{"data":{"projects":{"nodes":[]}}}`, unknown: true},
		"an older server":       {notes: note, answer: `{"errors":[{"message":"Field 'committers' doesn't exist"}]}`, want: "cy", unknown: true},
		"no GraphQL":            {answer: `{}`, status: http.StatusNotFound, unknown: true},
		"down":                  {answer: `{}`, status: http.StatusBadGateway, err: true},
	} {
		srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
			switch p {
			case "/projects/101/merge_requests/7/notes":
				_, _ = io.WriteString(w, "["+c.notes+"]")
			case "/api/graphql":
				var in struct{ Variables map[string]string }
				_ = json.NewDecoder(r.Body).Decode(&in)
				if r.Method != http.MethodPost || in.Variables["project"] != "gid://gitlab/Project/101" || in.Variables["number"] != "7" {
					t.Errorf("%s: asked %s %v", name, r.Method, in.Variables)
				}
				if c.status != 0 {
					w.WriteHeader(c.status)
				}
				_, _ = io.WriteString(w, c.answer)
			default:
				return false
			}
			return true
		})
		got, err := newAdapter(t, srv).Makers(context.Background(), "101", 7)
		var who []string
		for _, a := range got {
			who = append(who, a.Login)
		}
		for i := range who { // in any order
			for j := i; j > 0 && who[j] < who[j-1]; j-- {
				who[j], who[j-1] = who[j-1], who[j]
			}
		}
		if s := strings.Join(who, " "); s != c.want || errors.Is(err, codehost.ErrMakersUnknown) != c.unknown || (err != nil) != (c.unknown || c.err) {
			t.Errorf("%s: %q, %v; want %q, unknown %v, an error %v", name, s, err, c.want, c.unknown, c.err)
		}
	}
	srv, _ := fakeGitLab(t)
	if _, err := newAdapter(t, srv).Makers(context.Background(), "x", 7); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("in a bad repository: %v", err)
	}
}

// A service account can write and has a name like anyone's, but no person
// approves with it. One GitLab doesn't tell of may be one.
func TestABotIsNoPerson(t *testing.T) {
	t.Parallel()
	for said, want := range map[string]codehost.Role{`,"bot":false`: codehost.RoleMember, `,"bot":true`: codehost.RoleNone, ``: codehost.RoleNone} {
		srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, _ *http.Request, p string) bool {
			if p != "/users/2" {
				return false
			}
			_, _ = io.WriteString(w, `{"id":2,"username":"developer","state":"active"`+said+`}`)
			return true
		})
		if got, err := newAdapter(t, srv).Role(context.Background(), "101", "developer"); err != nil || got != want {
			t.Errorf("one GitLab says %q of may be %q, %v; want %q", said, got, err, want)
		}
	}
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	if got, err := a.AccountLogin(context.Background(), "2"); err != nil || got != "developer" {
		t.Errorf("account 2 is %q, %v", got, err)
	}
	for _, id := range []string{"999", "x", ""} {
		if _, err := a.AccountLogin(context.Background(), id); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("account %q: %v", id, err)
		}
	}
}
