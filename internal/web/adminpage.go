package web

import (
	"context"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
)

// The server admin page, /admin, lives in internal/web/admin (#6369): it
// takes adminDeps instead of the Server, and this file is the one place
// that gives it what it needs. The template stays embedded here
// (renderAdmin). Only whoever runs the server opens it (serverAdmin, in
// admin.go); everyone else gets 404.

// OrgListStore lists the organizations using this server; store.DB is
// the PostgreSQL one.
//
// It is spelled out here, not an alias of admin.ListStore, because
// cmd/mergepace's storeparts test reads the methods of each part web looks
// for on Launch.Store from this package's own interface declarations.
type OrgListStore interface {
	AgentsByOrg(ctx context.Context, orgs []string, now time.Time) (map[string]int, error)
	OrgsPage(ctx context.Context, after string, limit int) ([]store.OrgRow, bool, error)
	NewOrgsOn(ctx context.Context, now time.Time) (int, error)
}

var _ admin.ListStore = OrgListStore(nil)

// orgListStore is the database that lists organizations, or nil without
// one.
func (s *Server) orgListStore() OrgListStore {
	if s.Launch.Store != nil {
		if o, ok := s.Launch.Store.(OrgListStore); ok {
			return o
		}
	}
	return nil
}

// registerAdmin adds /admin and /admin/remove.
func (s *Server) registerAdmin(mux *http.ServeMux) {
	admin.Register(mux, admin.Deps{
		IsAdmin: s.serverAdmin,
		Login:   func(r *http.Request) string { l, _ := s.userID(r); return l },
		Now:     func() time.Time { return s.Now() },
		Log:     s.Log,
		List:    func() admin.ListStore { return s.orgListStore() },
		Deletes: func() admin.DeleteStore {
			if d := s.orgDeleteStore(); d != nil {
				return d
			}
			return nil
		},
		Use: func() admin.UseReader {
			if u := s.orgUseReader(); u != nil {
				return u
			}
			return nil
		},
		Owners: func() admin.OwnerReader {
			if o := s.repoOwners(); o != nil {
				return o
			}
			return nil
		},
		Caps: func() orglimits.Limits { return s.orgCaps() },
		Off: func() []admin.Off {
			var out []admin.Off
			for _, f := range s.featuresOff() {
				out = append(out, admin.Off{Name: f.Name, Why: f.Why})
			}
			return out
		},
		Host: func() string {
			if s.GitHub == nil {
				return ""
			}
			return s.GitHub.Host()
		},
		KickDeletes: s.kickOrgDeletes,
		IsHX:        isHX,
		Render:      s.renderAdmin,
		Wrap:        s.ui,
	})
}

func (s *Server) renderAdmin(w http.ResponseWriter, r *http.Request, v *admin.View) {
	w.Header().Set("Cache-Control", "no-store")
	d := s.page(r, pageData{Title: "Workspaces on this server", AdminPage: v})
	if s.renderHX(w, r, "admin", "adminblock", d) {
		return
	}
	s.render(w, "admin", "layout.html", d)
}
