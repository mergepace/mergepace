package ghapp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInstallRequestsReadsEveryPage(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/app/installation-requests" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("asked for %s", r.URL)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			t.Errorf("not called as the app: %q", r.Header.Get("Authorization"))
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n := 100
		if page == 2 {
			n = 3
		}
		list := make([]InstallRequest, n)
		for i := range list {
			list[i].ID = int64(page*1000 + i)
		}
		json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	list, err := New(7, testKey, srv.URL).InstallRequests(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 103 || calls.Load() != 2 {
		t.Fatalf("%d requests in %d calls, want 103 in 2", len(list), calls.Load())
	}
}

func TestInstallRequestsError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	if _, err := New(7, testKey, srv.URL).InstallRequests(context.Background()); err == nil {
		t.Fatal("no error for a 401")
	}
}

func TestRequestedByNamesOnlyTheirOwnNewest(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	req := func(account string, by int64, ago time.Duration) InstallRequest {
		var r InstallRequest
		r.Account.Login, r.Requester.ID, r.CreatedAt = account, by, at.Add(-ago)
		return r
	}
	list := []InstallRequest{
		req("older", 5, 2*time.Hour),
		req("someone-elses", 9, 0),
		req("newest", 5, time.Hour),
	}
	if got, ok := RequestedBy(list, 5); !ok || got != "newest" {
		t.Fatalf("RequestedBy(5) = %q, %v; want newest", got, ok)
	}
	if got, ok := RequestedBy(list, 7); ok || got != "" {
		t.Fatalf("RequestedBy(7) = %q, %v; want none: another person's request is never named", got, ok)
	}
	if _, ok := RequestedBy(list, 0); ok {
		t.Fatal("RequestedBy(0) found a request: an unknown person has none")
	}
}
