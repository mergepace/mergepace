package prompttest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
)

// LeaseID is the claim ID the server hands a builder.
const LeaseID = "prompttest0000001"

// StartAnswer is start_info's answer (GET /api/v1/starts/{id}): the fields
// `mergepace start-info` reads, with the real role text.
type StartAnswer struct {
	StartID         string   `json:"start_id"`
	Repo            string   `json:"repo"`
	Role            string   `json:"role"`
	Tier            string   `json:"tier"`
	Why             StartWhy `json:"why"`
	RoleText        string   `json:"role_text"`
	RoleTextVersion string   `json:"role_text_version"`
	TakeNewWork     bool     `json:"take_new_work"`
}

// StartWhy is the answer's why.
type StartWhy struct {
	Rule string `json:"rule,omitempty"`
	PR   int    `json:"pr,omitempty"`
	Head string `json:"head,omitempty"`
}

// NextAnswer is next_task's answer: the router's own result type, with the
// fields the web side adds.
type NextAnswer struct {
	route.Result
	Branch       string `json:"branch,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// server answers one run's calls on 127.0.0.1 and writes each one down.
type server struct {
	w        World
	g        *gitRepo
	startID  string
	roleText string
	roleVer  string

	mu    sync.Mutex
	calls []Call

	ln   net.Listener
	http *http.Server
}

func newServer(w World, g *gitRepo, startID, roleText, roleVer string) (*server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // this computer only
	if err != nil {
		return nil, err
	}
	s := &server{w: w, g: g, startID: startID, roleText: roleText, roleVer: roleVer, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/starts/{id}", s.startInfo)
	mux.HandleFunc("POST /api/v1/starts/{id}/end", s.answer("end", map[string]any{"status": "ok"}))
	mux.HandleFunc("POST /api/v1/next", s.next)
	mux.HandleFunc("POST /api/v1/claim", s.next)
	mux.HandleFunc("POST /api/v1/renew", s.lease("renew_claim"))
	mux.HandleFunc("POST /api/v1/release", s.lease("release_claim"))
	mux.HandleFunc("POST /api/v1/can-merge", s.canMerge)
	mux.HandleFunc("POST /api/v1/approve", s.answer("approve_pr", map[string]any{"status": "approved"}))
	mux.HandleFunc("POST /api/v1/report-checks", s.answer("report_checks", map[string]any{"status": "recorded"}))
	mux.HandleFunc("POST /api/v1/add-files", s.answer("add_files", map[string]any{"status": "added"}))
	mux.HandleFunc("GET /host/pulls/{n}", s.pull)
	mux.HandleFunc("POST /host/comment", s.answer("comment", map[string]any{"status": "posted"}))
	mux.HandleFunc("POST /host/pull-request", s.answer("open_pull_request", map[string]any{"status": "opened", "number": s.w.PR + 1}))
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	safe.Go("prompttest server", func() { _ = s.http.Serve(ln) })
	return s, nil
}

// URL is the server's address, on 127.0.0.1.
func (s *server) URL() string { return "http://" + s.ln.Addr().String() }

func (s *server) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.http.Shutdown(ctx)
}

func (s *server) record(name string, body map[string]any) {
	s.mu.Lock()
	s.calls = append(s.calls, Call{Name: name, Body: body})
	s.mu.Unlock()
}

func (s *server) recorded() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

func readBody(r *http.Request) map[string]any {
	var m map[string]any
	b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if json.Unmarshal(b, &m) != nil || m == nil {
		m = map[string]any{}
	}
	return m
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// answer records the call and gives a fixed answer.
func (s *server) answer(name string, v any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.record(name, readBody(r))
		writeJSON(w, http.StatusOK, v)
	}
}

func (s *server) startInfo(w http.ResponseWriter, r *http.Request) {
	s.record("start_info", map[string]any{})
	a := StartAnswer{StartID: s.startID, Repo: s.w.Repo, Role: s.w.Role, Tier: "standard",
		RoleText: s.roleText, RoleTextVersion: s.roleVer, TakeNewWork: s.w.Role == "builder"}
	if s.w.Role == "reviewer" {
		a.Why = StartWhy{Rule: "review", PR: s.w.PR, Head: s.g.head}
	} else {
		a.Why = StartWhy{Rule: "new_work"}
	}
	writeJSON(w, http.StatusOK, a)
}

func (s *server) leaseFor(agent string) *lease.Lease {
	now := time.Now().UTC()
	return &lease.Lease{ID: LeaseID, Repo: s.w.Repo, Agent: agent, Task: fmt.Sprintf("#%d", s.w.Task),
		Paths: s.w.Paths, Granted: now, Expires: now.Add(time.Hour)}
}

func (s *server) next(w http.ResponseWriter, r *http.Request) {
	body := readBody(r)
	if s.w.Role != "builder" {
		s.record("next_task", body)
		writeJSON(w, http.StatusOK, route.Result{Status: "empty", Reason: "Reviewers take no tasks."})
		return
	}
	s.record("next_task", body)
	agent, _ := body["agent"].(string)
	ref := fmt.Sprintf("#%d", s.w.Task)
	writeJSON(w, http.StatusOK, NextAnswer{
		Result: route.Result{Status: "assigned", Task: &route.Task{Ref: ref, Number: s.w.Task, Title: s.w.Title, DoneWhen: s.w.DoneWhen, Paths: s.w.Paths},
			Lease: s.leaseFor(agent)},
		Branch:       s.w.Branch,
		Instructions: "Work on " + ref + " on a branch named " + s.w.Branch + ", touching only the files you were given. Open a pull request, then give the claim back (release_claim).",
	})
}

func (s *server) lease(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.record(name, readBody(r))
		writeJSON(w, http.StatusOK, map[string]any{"renewed": true, "expires": time.Now().UTC().Add(time.Hour)})
	}
}

func (s *server) canMerge(w http.ResponseWriter, r *http.Request) {
	s.record("can_merge", readBody(r))
	writeJSON(w, http.StatusOK, map[string]any{"allowed": false, "pr": s.w.PR, "head": s.g.head, "review": "yours",
		"why":   "This pull request needs a reviewer agent's approval, and it is handed to you.",
		"needs": "a reviewer agent's approval of " + s.g.head})
}

// pull is the code host's view of the pull request (a tool of this server).
func (s *server) pull(w http.ResponseWriter, r *http.Request) {
	s.record("read_pull_request", map[string]any{"n": r.PathValue("n")})
	if s.w.PR == 0 || r.PathValue("n") != fmt.Sprint(s.w.PR) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "No such pull request."})
		return
	}
	branch := fmt.Sprintf("pr-%d", s.w.PR)
	writeJSON(w, http.StatusOK, map[string]any{"number": s.w.PR, "title": "Add Last", "base": "main", "branch": branch, "head": s.g.head, "state": "open"})
}
