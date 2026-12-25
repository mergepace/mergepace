package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/web"
)

// aloneThere is otherHost where only ana can write.
type aloneThere struct{ otherHost }

func (aloneThere) Writers(context.Context, string) ([]string, error) { return []string{"ana"}, nil }

// The whole server decides whether a change of a connected repository may
// merge, from the repository's own host: GitHub here knows no repository.
func TestAMergeDecisionOnAnotherHost(t *testing.T) {
	t.Parallel()
	const repo = "gitlab.com:acme/web"
	p := hostServer(t, freshDB(t))
	fake := codehosttest.NewFake("77", "79")
	fake.AddRepo("70", "acme/web")
	head := func(c string) string { return strings.Repeat(c, 40) }
	for n, sha := range map[int]string{5: head("b"), 6: head("c")} {
		fake.Put("70", codehost.Change{Number: n, HeadSHA: sha, Head: "feat", Base: "main", State: codehost.ChangeOpen, AuthorLogin: "ana", AuthorID: "77"},
			codehost.Files{Paths: []string{"main.go"}})
	}
	fake.AddRun("70", codehost.Run{SHA: head("b"), Status: codehost.RunFinished, Result: codehost.RunPassed})
	fake.AddRun("70", codehost.Run{SHA: head("c"), Status: codehost.RunFinished, Result: codehost.RunFailed})
	repos := p.App.MoreSignIns.Repos
	repos.Hosts["gitlab.com"] = aloneThere{otherHost{fake, repos.Token("gitlab.com")}}
	connectAcme(t, p)
	p.App.UseLevels(func(context.Context) bool { return true }, func() web.LevelsStore { return p.Persister.conn.Load() })
	signedIn(t, p, 1, "ana", "79", "ana's") // can write there
	signedIn(t, p, 77, "cleo", "", "")      // has the number here of someone who can write there

	call := func(path, key string, body map[string]any) (int, map[string]any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://mergepace.example"+path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		p.Handler.ServeHTTP(w, r)
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	keyOf := func(login string, id int64) string {
		key, c, err := p.App.Tokens.MakeFor(agenttoken.Repo{Name: repo, Host: "gitlab.com", ID: "70"}, login, id, false, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := p.App.Issued.Add(c, time.Now()); err != nil {
			t.Fatal(err)
		}
		return key
	}
	ana := keyOf("ana", 1)
	cleo := keyOf("cleo", 77)
	ask := func(name string, pr, wantCode int, want string) map[string]any {
		t.Helper()
		code, ans := call("/api/v1/can-merge", ana, map[string]any{"repo": repo, "pr": pr})
		if text := fmt.Sprint(ans["needs"], ans["error"]); code != wantCode || !strings.Contains(text, want) {
			t.Errorf("%s: %d %s; want %d, %q", name, code, text, wantCode, want)
		}
		return ans
	}
	approve := func(who, key, sha string, want int) {
		t.Helper()
		if code, ans := call("/api/v1/approve", key, map[string]any{"repo": repo, "pr": 5, "agent": "reviewer-1", "head": sha}); code != want {
			t.Errorf("%s approves: %d %v, want %d", who, code, ans["error"], want)
		}
	}

	if ans := ask("its tests pass", 5, http.StatusOK, "Waiting for a review of this commit"); ans["allowed"] != false || ans["ci"] != "passing" || ans["head"] != head("b") {
		t.Errorf("before a review: %v", ans)
	}
	ask("its tests fail", 6, http.StatusOK, "Its tests fail")
	ask("one that isn't there", 99, http.StatusNotFound, "No pull request with that number")
	approve("someone with no access there", cleo, head("b"), http.StatusForbidden)
	approve("a reviewer of an older commit", ana, head("a"), http.StatusConflict)
	approve("a reviewer", ana, head("b"), http.StatusOK)
	ans := ask("reviewed", 5, http.StatusOK, "")
	if with := fmt.Sprint(ans["merge_with"]); ans["allowed"] != true || !strings.Contains(with, head("b")) || strings.Contains(with, "gh ") {
		t.Errorf("after a review: %v", ans)
	}

	repos.Hosts["gitlab.com"] = down{aloneThere{otherHost{fake, repos.Token("gitlab.com")}}}
	ask("the host is down", 5, http.StatusBadGateway, "from its code host")
}

// down is a host that answers nothing about a change.
type down struct{ aloneThere }

func (down) ChangeDetail(context.Context, string, int) (codehost.ChangeDetail, error) {
	return codehost.ChangeDetail{}, errors.New("away")
}
