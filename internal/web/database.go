package web

import (
	"io"
	"mime"
	"net/http"
	"os"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func (s *Server) renderDatabase(w http.ResponseWriter, r *http.Request, status int, site sites.Site, problem string) {
	info, err := s.sites.Database(r.Context(), site)
	if err != nil {
		info.Size = "unbekannt"
	}
	s.render(w, r, status, "database", page{Title: site.Domain, Site: &site, Database: info, Error: problem,
		AdminerEnabled: s.adminer != nil})
}

func (s *Server) database(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.manageable(w, r); ok {
		s.renderDatabase(w, r, http.StatusOK, site, "")
	}
}

// databaseAdminer starts Adminer and sends the browser to its own origin.
func (s *Server) databaseAdminer(w http.ResponseWriter, r *http.Request) {
	site, ok := s.manageable(w, r)
	if !ok {
		return
	}
	if s.adminer == nil {
		s.renderDatabase(w, r, http.StatusConflict, site, "Adminer ist nicht eingerichtet.")
		return
	}
	login, err := s.sites.DatabaseLogin(r.Context(), site)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// Pulling the image on the first start can take a while.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(5 * time.Minute))
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	link, err := s.adminer.Open(r.Context(), login, sess.IDHash)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, link, http.StatusSeeOther)
}

// databaseDump needs a fresh TOTP code: the file holds everything of the site.
func (s *Server) databaseDump(w http.ResponseWriter, r *http.Request) {
	site, ok := s.manageable(w, r)
	if !ok {
		return
	}
	problem, status, err := s.totp(r, "database.dump", site.Domain)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderDatabase(w, r, status, site, problem)
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	f, err := s.sites.DumpFile(r.Context(), site)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	name := site.Slug + "-" + time.Now().Format("2006-01-02") + ".sql"
	w.Header().Set("Content-Type", "application/sql")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	_, _ = io.Copy(w, f)
}
