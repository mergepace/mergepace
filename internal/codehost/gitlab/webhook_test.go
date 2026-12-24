package gitlab

import (
	"errors"
	"net/http"
	"strings"
	"testing"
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
