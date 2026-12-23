package offsite

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandler(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, to string
		hx       bool
		code     int
		want     int
		left     bool
	}{
		{"a press to another site", "https://host.example/login/oauth/authorize?state=x", true, 303, 200, true},
		{"a link to another site", "//host.example/x", true, 302, 200, true},
		{"without script", "https://host.example/login/oauth/authorize", false, 303, 303, false},
		{"within this site", "/account?done=1", true, 303, 303, false},
		{"this site by its whole address", "http://app.example/account", true, 303, 303, false},
		{"a repeated form", "https://host.example/x", true, 308, 308, false},
		{"no redirect", "", true, 422, 422, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.to == "" {
					w.WriteHeader(c.code)
					return
				}
				http.Redirect(w, r, c.to, c.code)
			}))
			r := httptest.NewRequest("GET", "http://app.example/account/link", nil)
			if c.hx {
				r.Header.Set("HX-Request", "true")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Errorf("code %d, want %d", w.Code, c.want)
			}
			if got := w.Header().Get("HX-Redirect"); (got != "") != c.left || (c.left && (got != c.to || w.Body.Len() > 0 || w.Header().Get("Location") != "")) {
				t.Errorf("HX-Redirect %q, Location %q, body %q; went away: want %v", got, w.Header().Get("Location"), w.Body, c.left)
			}
		})
	}
}
