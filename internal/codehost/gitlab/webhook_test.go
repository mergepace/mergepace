package gitlab

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

func TestCheckWebhook(t *testing.T) {
	t.Parallel()
	secret := []byte("hook-secret-41c2")
	with := func(vals ...string) http.Header {
		h := http.Header{}
		for _, v := range vals {
			h.Add(TokenHeader, v)
		}
		return h
	}
	if err := CheckWebhook(with("hook-secret-41c2"), secret); err != nil {
		t.Fatalf("the right token refused: %v", err)
	}
	// Header names are matched as net/http does, whatever their case.
	h := http.Header{}
	h.Set("x-gitlab-token", "hook-secret-41c2")
	if err := CheckWebhook(h, secret); err != nil {
		t.Fatalf("the right token in lower case refused: %v", err)
	}
	for name, c := range map[string]struct {
		h      http.Header
		secret []byte
	}{
		"wrong":          {with("hook-secret-41c3"), secret},
		"missing":        {http.Header{}, secret},
		"empty":          {with(""), secret},
		"repeated":       {with("hook-secret-41c2", "hook-secret-41c2"), secret},
		"right, wrong":   {with("hook-secret-41c2", "other"), secret},
		"never set":      {with(""), nil},
		"never set sent": {with("hook-secret-41c2"), nil},
	} {
		err := CheckWebhook(c.h, c.secret)
		if !errors.Is(err, ErrBadToken) {
			t.Errorf("%s: %v; want ErrBadToken", name, err)
			continue
		}
		if strings.Contains(err.Error(), "hook-secret") {
			t.Errorf("%s: the error holds a token: %q", name, err)
		}
	}
}

func TestEventRepo(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"object_kind":"push","project_id":7,"project":{"id":7}}`: "7",
		`{"object_kind":"pipeline","project":{"id":8}}`:            "8",
		`{"object_kind":"push","project_id":9}`:                    "9",
		`{"project":{"id":"7/../8"}}`:                              "",
		`{"project":{"id":-1}}`:                                    "",
		`{}`:                                                       "",
		`not json`:                                                 "",
	} {
		if got := EventRepo([]byte(body)); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

func TestWhatAnEventIsAbout(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]codehost.Event{
		`{"object_kind":"merge_request","object_attributes":{"iid":7}}`:                                               {Change: 7},
		`{"object_kind":"note","object_attributes":{"iid":1},"merge_request":{"iid":8}}`:                              {Change: 8},
		`{"object_kind":"note","object_attributes":{"id":1}}`:                                                         {},
		`{"object_kind":"pipeline","object_attributes":{"iid":40,"sha":"` + headSHA + `"}}`:                           {SHA: headSHA},
		`{"object_kind":"pipeline","object_attributes":{"iid":40,"sha":"` + headSHA + `"},"merge_request":{"iid":9}}`: {Change: 9, SHA: headSHA},
		`{"object_kind":"pipeline","object_attributes":{"sha":"../x"}}`:                                               {},
		`{"object_kind":"push","project_id":7}`:                                                                       {},
		`{"object_kind":"merge_request","object_attributes":{"iid":-7}}`:                                              {},
		`not json`: {},
	} {
		if got := EventAbout([]byte(body)); got != want {
			t.Errorf("%s: %+v, want %+v", body, got, want)
		}
	}
}

func TestWhatHappenedToAMergeRequest(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 25, 18, 25, 18, 0, time.UTC)
	base := codehost.Step{At: at, Title: "Greet", Body: "Fixes mp-1", Head: "mp-1", Base: "main", HeadSHA: headSHA, DefaultBranch: "main"}
	for name, c := range map[string]struct {
		more string
		want func(s *codehost.Step)
	}{
		"opened":                        {`"action":"open"`, func(s *codehost.Step) { s.What = codehost.StepOpened }},
		"reopened":                      {`"action":"reopen"`, func(s *codehost.Step) { s.What = codehost.StepReopened }},
		"commits pushed":                {`"action":"update","oldrev":"` + manySHA + `"`, func(s *codehost.Step) { s.What = codehost.StepPushed }},
		"its text changed":              {`"action":"update"`, nil},
		"approved":                      {`"action":"approved"`, nil},
		"closed":                        {`"action":"close"`, func(s *codehost.Step) { s.What = codehost.StepClosed }},
		"merged":                        {`"action":"merge","merge_commit_sha":"` + manySHA + `"`, func(s *codehost.Step) { s.What, s.MergeCommit = codehost.StepMerged, manySHA }},
		"merged by fast-forward":        {`"action":"merge","merge_commit_sha":null`, func(s *codehost.Step) { s.What, s.MergeCommit = codehost.StepMerged, headSHA }},
		"from a fork":                   {`"action":"open","source_project_id":9`, func(s *codehost.Step) { s.What, s.FromFork = codehost.StepOpened, true }},
		"from a fork that's gone":       {`"action":"open","source_project_id":null`, func(s *codehost.Step) { s.What, s.FromFork = codehost.StepOpened, true }},
		"the other way to write a time": {`"action":"open","updated_at":"2026-12-25T18:25:18.000Z"`, func(s *codehost.Step) { s.What = codehost.StepOpened }},
		"a time it can't read":          {`"action":"close","updated_at":"today"`, func(s *codehost.Step) { s.What, s.At = codehost.StepClosed, time.Time{} }},
	} {
		attrs := map[string]any{"iid": 7, "title": "Greet", "description": "Fixes mp-1", "source_branch": "mp-1", "target_branch": "main",
			"source_project_id": 5, "target_project_id": 5, "updated_at": "2026-12-25 18:25:18 UTC", "last_commit": map[string]any{"id": headSHA}}
		if err := json.Unmarshal([]byte("{"+c.more+"}"), &attrs); err != nil {
			t.Fatal(err)
		}
		if attrs["source_project_id"] == nil {
			delete(attrs, "source_project_id")
		}
		body, err := json.Marshal(map[string]any{"object_kind": "merge_request", "project": map[string]any{"id": 5, "default_branch": "main"}, "object_attributes": attrs})
		if err != nil {
			t.Fatal(err)
		}
		got := EventAbout(body)
		if got.Change != 7 || (got.Step == nil) != (c.want == nil) {
			t.Errorf("%s: %+v", name, got)
			continue
		}
		if c.want == nil {
			continue
		}
		want := base
		c.want(&want)
		if *got.Step != want {
			t.Errorf("%s: %+v, want %+v", name, *got.Step, want)
		}
	}
}
