package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func (s *Server) backupList(w http.ResponseWriter, r *http.Request) {
	list, err := s.sites.Backups(r.Context(), 0)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, err := s.sites.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	prefs, err := s.sites.Preferences(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "backups", page{Title: "Backups", Backups: list, Sites: all, Preferences: prefs,
		BackupsEnabled: s.sites.BackupsEnabled()})
}

func (s *Server) backupAll(w http.ResponseWriter, r *http.Request) {
	job, err := s.sites.BackupAll(r.Context())
	switch {
	case errors.Is(err, sites.ErrBusy), errors.Is(err, sites.ErrNoBackups):
		http.Redirect(w, r, "/backups", http.StatusSeeOther)
	case err != nil:
		s.fail(w, r, err)
	default:
		redirectJob(w, r, job)
	}
}

func (s *Server) siteBackup(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.site(w, r); ok {
		s.queued(w, r, site)(s.sites.BackupNow(r.Context(), site.ID))
	}
}

// backup loads site and backup from the path and writes the error response itself.
func (s *Server) backup(w http.ResponseWriter, r *http.Request) (sites.Site, sites.Backup, bool) {
	site, ok := s.site(w, r)
	if !ok {
		return site, sites.Backup{}, false
	}
	id, err := strconv.ParseInt(r.PathValue("backup"), 10, 64)
	var b sites.Backup
	if err == nil {
		b, err = s.sites.Backup(r.Context(), site.ID, id)
	} else {
		err = sites.ErrNotFound
	}
	switch {
	case errors.Is(err, sites.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	default:
		return site, b, true
	}
	return site, b, false
}

func (s *Server) restoreForm(w http.ResponseWriter, r *http.Request) {
	if site, b, ok := s.backup(w, r); ok {
		s.render(w, r, http.StatusOK, "restore", page{Title: "Wiederherstellen", Site: &site, Backup: &b})
	}
}

// restore needs the typed domain and a fresh TOTP code.
func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	site, b, ok := s.backup(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(r.PostFormValue("domain")) != site.Domain {
		s.render(w, r, http.StatusUnprocessableEntity, "restore",
			page{Title: "Wiederherstellen", Site: &site, Backup: &b, Error: "Die eingetippte Domain stimmt nicht."})
		return
	}
	if s.confirmed(w, r, site, "site.restore") {
		s.queued(w, r, site)(s.sites.Restore(r.Context(), site.ID, b.ID))
	}
}
