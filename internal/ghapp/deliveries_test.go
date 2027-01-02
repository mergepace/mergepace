package ghapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHookDeliveriesReadsOnePage(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/app/hook/deliveries" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("asked for %s", r.URL)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			t.Errorf("not called as the app: %q", r.Header.Get("Authorization"))
		}
		// More than a page's worth, and a next page: only one page is read.
		w.Header().Set("Link", `<`+"http://"+r.Host+`/app/hook/deliveries?cursor=x>; rel="next"`)
		var list []Delivery
		for i := 0; i < 150; i++ {
			list = append(list, Delivery{ID: int64(i), StatusCode: 202, Status: "OK"})
		}
		json.NewEncoder(w).Encode(list)
	}))
	defer srv.Close()
	a := New(7, testKey, srv.URL)
	list, err := a.HookDeliveries(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != MaxDeliveries || calls.Load() != 1 {
		t.Fatalf("%d deliveries in %d calls, want %d in 1", len(list), calls.Load(), MaxDeliveries)
	}
}

func TestHookDeliveriesError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	if _, err := New(7, testKey, srv.URL).HookDeliveries(context.Background()); err == nil {
		t.Fatal("no error for a 403")
	}
}

func TestHookHealth(t *testing.T) {
	now := time.Date(2026, 11, 1, 15, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
	list := []Delivery{ // newest first, as GitHub lists them
		{GUID: "a", DeliveredAt: at(-1), StatusCode: 202, RepoID: 1},
		{GUID: "b", DeliveredAt: at(-2), StatusCode: 0, Status: "timed out", RepoID: 1},                 // failed today
		{GUID: "c", DeliveredAt: at(-3), StatusCode: 202, RepoID: 1, Redelivery: true},                  // c redelivered fine
		{GUID: "c", DeliveredAt: at(-4), StatusCode: 503, RepoID: 1},                                    // so this one doesn't count
		{GUID: "d", DeliveredAt: at(-5), StatusCode: 500, RepoID: 1},                                    // failed today
		{GUID: "d", DeliveredAt: at(-5).Add(time.Minute), StatusCode: 502, RepoID: 1, Redelivery: true}, // same delivery: counted once
		{GUID: "e", DeliveredAt: at(-6), StatusCode: 404, RepoID: 2},                                    // another repository
		{GUID: "f", DeliveredAt: at(-20), StatusCode: 500, RepoID: 1},                                   // yesterday
		{GUID: "g", DeliveredAt: at(-30), StatusCode: 200, RepoID: 1},
	}
	last, failed := HookHealth(list, 1, now)
	if !last.Equal(at(-1)) || failed != 2 {
		t.Fatalf("repo 1: last %v, failed %d; want %v, 2", last, failed, at(-1))
	}
	last, failed = HookHealth(list, 2, now)
	if !last.IsZero() || failed != 1 {
		t.Fatalf("repo 2: last %v, failed %d; want none accepted, 1 failed", last, failed)
	}
	last, failed = HookHealth(list, 0, now)
	if !last.Equal(at(-1)) || failed != 3 {
		t.Fatalf("all: last %v, failed %d; want 3", last, failed)
	}
	if last, failed = HookHealth(nil, 1, now); !last.IsZero() || failed != 0 {
		t.Fatalf("empty: %v %d", last, failed)
	}
}

func TestHookIsReadOnceAMinute(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 11, 1, 15, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `[{"guid":"a","delivered_at":%q,"status_code":500,"repository_id":9}]`, now.Add(-time.Minute).Format(time.RFC3339))
	}))
	defer srv.Close()
	clock := now
	h := &Hook{App: New(7, testKey, srv.URL), Now: func() time.Time { return clock }}
	for i := 0; i < 3; i++ {
		_, failed, err := h.Health(context.Background(), 9, now)
		if err != nil || failed != 1 {
			t.Fatalf("Health: %d %v", failed, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls within a minute, want 1", calls.Load())
	}
	clock = clock.Add(HookTTL)
	h.Health(context.Background(), 9, now)
	if calls.Load() != 2 {
		t.Fatalf("%d calls after a minute, want 2", calls.Load())
	}
}

func TestNewest(t *testing.T) {
	t.Parallel()

	if _, ok := Newest(nil); ok {
		t.Fatal("an empty list has no newest delivery")
	}
	at := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	got, _ := Newest([]Delivery{{ID: 1, DeliveredAt: at}, {ID: 2, DeliveredAt: at.Add(time.Hour)}, {ID: 3, DeliveredAt: at.Add(-time.Hour)}})
	if got.ID != 2 {
		t.Errorf("newest is %d, want 2", got.ID)
	}
}
