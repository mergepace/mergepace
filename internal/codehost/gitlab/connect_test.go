package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

func jsonTo(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// connectFake answers the connect reads; handled says which paths.
func connectFake(t *testing.T) *Adapter {
	t.Helper()
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		switch p {
		case "/groups":
			if r.URL.Query().Get("min_access_level") == "50" {
				jsonTo(w, []any{map[string]any{"id": 11, "full_path": "top", "name": "Top", "parent_id": nil},
					map[string]any{"id": 25, "full_path": "less", "name": "Less", "parent_id": nil,
						"permissions": map[string]any{"group_access": map[string]any{"access_level": 40}}}})
				return true
			}
			if r.URL.Query().Get("min_access_level") != "40" {
				t.Errorf("groups read without min_access_level=40: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("page") == "2" {
				jsonTo(w, []any{map[string]any{"id": 31, "full_path": "other", "name": "Other", "parent_id": nil}})
				return true
			}
			w.Header().Set("Link", `<https://`+r.Host+`/api/v4/groups?min_access_level=40&per_page=100&page=2>; rel="next"`)
			jsonTo(w, []any{
				map[string]any{"id": 11, "full_path": "top", "name": "Top", "parent_id": nil},
				map[string]any{"id": 12, "full_path": "top/sub", "name": "Sub", "parent_id": 11},
				map[string]any{"id": 22, "full_path": "lone/team", "name": "Team", "parent_id": 21},
				map[string]any{"id": 23, "full_path": "lone/team2", "name": "Team 2", "parent_id": 21,
					"permissions": map[string]any{"group_access": map[string]any{"access_level": 30}}},
				map[string]any{"id": 24, "full_path": "lone/team3", "name": "Team 3", "parent_id": 21,
					"permissions": map[string]any{"group_access": map[string]any{"access_level": 45}}},
			})
		case "/groups/lone":
			jsonTo(w, map[string]any{"id": 21, "full_path": "lone", "name": "Lone", "parent_id": nil})
		case "/groups/top":
			jsonTo(w, map[string]any{"id": 11, "full_path": "top", "name": "Top", "parent_id": nil})
		case "/groups/12", "/groups/11":
			id, path := 12, "top/sub"
			var parent any = 11
			if p == "/groups/11" {
				id, path, parent = 11, "top", nil
			}
			jsonTo(w, map[string]any{"id": id, "full_path": path, "name": "g", "parent_id": parent})
		case "/groups/12/projects", "/groups/11/projects":
			if q := r.URL.Query(); q.Get("include_subgroups") != "true" || q.Get("with_shared") != "false" || q.Get("archived") != "false" || q.Get("per_page") == "" {
				t.Errorf("projects read with %s", r.URL.RawQuery)
			}
			jsonTo(w, []any{
				map[string]any{"id": 101, "path_with_namespace": "top/sub/app", "default_branch": "main", "visibility": "private",
					"web_url": "https://elsewhere.example/top/sub/app", "namespace": map[string]any{"id": 12}},
				map[string]any{"id": 102, "path_with_namespace": "top/old", "archived": true},
				map[string]any{"id": 103, "path_with_namespace": "top/lib", "default_branch": "dev", "visibility": "internal",
					"web_url": srvURL(r) + "/top/lib"},
			})
		case "/groups/13/projects":
			jsonTo(w, []any{map[string]any{"id": 0}})
		case "/groups/13":
			jsonTo(w, map[string]any{"id": 13, "full_path": "x", "name": "x"})
		case "/groups/14", "/groups/14/projects", "/groups/500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom ` + token + `"}`))
		case "/groups/15":
			_, _ = w.Write([]byte(`<html>` + token))
		default:
			return false
		}
		return true
	})
	return newAdapter(t, srv)
}

func TestConnectableGroupsListsMaintainerAndOwnerWithTheirTop(t *testing.T) {
	t.Parallel()
	got, err := connectFake(t).ConnectableGroups(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	want := []Group{
		{ID: "11", Path: "top", Name: "Top", TopID: "11", TopPath: "top"},
		{ID: "12", Path: "top/sub", Name: "Sub", ParentID: "11", TopID: "11", TopPath: "top"},
		{ID: "22", Path: "lone/team", Name: "Team", ParentID: "21", TopID: "21", TopPath: "lone"},
		{ID: "31", Path: "other", Name: "Other", TopID: "31", TopPath: "other"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("groups = %v, want %v (a Developer group and an unknown level are left out, the second page is read)", got, want)
	}
}

func TestOwnsGroup(t *testing.T) {
	t.Parallel()
	a, ctx := connectFake(t), context.Background()
	for id, want := range map[string]bool{"11": true, "12": false, "25": false, "": false} {
		if got, err := a.OwnsGroup(ctx, token, id); got != want || err != nil {
			t.Errorf("owns %q: %v, %v; want %v", id, got, err, want)
		}
	}
	if got, err := a.OwnsGroup(ctx, "other-token", "11"); got || err == nil {
		t.Errorf("a refused read: %v, %v; want an error", got, err)
	}
}

func TestGroupReposIncludeSubgroupsBelongToTopAndLeaveOutArchived(t *testing.T) {
	t.Parallel()
	a := connectFake(t)
	got, err := a.GroupRepos(context.Background(), token, "12")
	if err != nil {
		t.Fatal(err)
	}
	base := a.base
	want := []codehost.Repo{
		{ID: "101", OwnerID: "11", Path: "top/sub/app", DefaultBranch: "main", Visibility: codehost.Private, WebURL: base + "/top/sub/app"},
		{ID: "103", OwnerID: "11", Path: "top/lib", DefaultBranch: "dev", Visibility: codehost.Public, WebURL: base + "/top/lib"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("repos = %v, want %v", got, want)
	}
}

func TestConnectReadsFailClosedInPlainWordsWithoutTheToken(t *testing.T) {
	t.Parallel()
	a := connectFake(t)
	ctx := context.Background()
	cases := map[string]func() error{
		"empty token groups": func() error { _, err := a.ConnectableGroups(ctx, ""); return err },
		"empty token repos":  func() error { _, err := a.GroupRepos(ctx, "", "12"); return err },
		"refused token":      func() error { _, err := a.ConnectableGroups(ctx, "other-token"); return err },
		"refused repos":      func() error { _, err := a.GroupRepos(ctx, "other-token", "12"); return err },
		"not a group ID":     func() error { _, err := a.GroupRepos(ctx, token, "12/../x"); return err },
		"missing group":      func() error { _, err := a.GroupRepos(ctx, token, "999"); return err },
		"server error":       func() error { _, err := a.GroupRepos(ctx, token, "14"); return err },
		"not json":           func() error { _, err := a.GroupRepos(ctx, token, "15"); return err },
		"top group missing":  func() error { _, err := a.GroupRepos(ctx, token, "500"); return err },
		"project without id": func() error { _, err := a.GroupRepos(ctx, token, "13"); return err },
	}
	for name, f := range cases {
		err := f()
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if s := err.Error(); strings.Contains(s, token) || strings.Contains(s, "other-token") {
			t.Errorf("%s: error holds a token: %q", name, s)
		}
	}
	if _, err := a.GroupRepos(ctx, token, "999"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("missing group = %v, want ErrNotFound", err)
	}
}

func TestEmptyTokenSendsNothing(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv, _ := fakeGitLabWith(t, func(http.ResponseWriter, *http.Request, string) bool { hits.Add(1); return false })
	a := newAdapter(t, srv)
	_, _ = a.ConnectableGroups(context.Background(), "")
	_, _ = a.GroupRepos(context.Background(), "", "12")
	if hits.Load() != 0 {
		t.Fatalf("an empty token sent %d calls", hits.Load())
	}
}

func TestConnectListOverTheCapIsAnErrorNotAShorterList(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if p != "/groups" {
			return false
		}
		items := make([]any, 100)
		for i := range items {
			n := 1000 + i + 100*atoiQ(r.URL.Query().Get("page"))
			items[i] = map[string]any{"id": n, "full_path": fmt.Sprintf("g%d", n), "name": "g"}
		}
		w.Header().Set("Link", `<https://`+r.Host+`/api/v4/groups?min_access_level=40&per_page=100&page=`+fmt.Sprint(atoiQ(r.URL.Query().Get("page"))+1)+`>; rel="next"`)
		jsonTo(w, items)
		return true
	})
	a := newAdapter(t, srv)
	a.http.MaxItems = 250
	_, err := a.ConnectableGroups(context.Background(), token)
	if err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("over the cap: err = %v, want a too-many error", err)
	}
}

func atoiQ(s string) int {
	var n int
	_, _ = fmt.Sscan(s, &n)
	return n
}
