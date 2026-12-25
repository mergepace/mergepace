package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A press (POST) goes on after its connection ends and is cut off after
// pressLimit; a read (GET) stops with its connection (#968).
func TestFinishPress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method      string
		wantStopped bool
	}{
		{http.MethodPost, false},
		{http.MethodGet, true},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			saved := 0
			var stopped, hasDeadline bool
			h := finishPress(func(w http.ResponseWriter, r *http.Request) {
				// The person has left before the work starts.
				stopped = r.Context().Err() != nil
				_, hasDeadline = r.Context().Deadline()
				if !stopped {
					saved++
				}
			})
			ctx, leave := context.WithCancel(context.Background())
			leave()
			req := httptest.NewRequest(tc.method, "/x", nil).WithContext(ctx)
			h(httptest.NewRecorder(), req)
			if stopped != tc.wantStopped {
				t.Fatalf("%s: stopped = %v, want %v", tc.method, stopped, tc.wantStopped)
			}
			if tc.method == http.MethodPost && (saved != 1 || !hasDeadline) {
				t.Fatalf("POST: saved %d times, deadline %v; want once, with a deadline", saved, hasDeadline)
			}
		})
	}
}
