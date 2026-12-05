package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func (s *Server) renderUpdates(w http.ResponseWriter, r *http.Request, status int, problem string) {
	rows, err := s.sites.Updates(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, status, "updates", page{Title: "Updates", Updates: rows, Error: problem,
		BackupsEnabled: s.sites.BackupsEnabled()})
}

func (s *Server) updates(w http.ResponseWriter, r *http.Request) {
	s.renderUpdates(w, r, http.StatusOK, "")
}

func (s *Server) checkUpdates(w http.ResponseWriter, r *http.Request) {
	job, err := s.sites.CheckUpdates(r.Context())
	switch {
	case errors.Is(err, sites.ErrBusy):
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	case err != nil:
		s.fail(w, r, err)
	default:
		redirectJob(w, r, job)
	}
}

// confirmUpdates lists versions and sites before anything happens.
func (s *Server) confirmUpdates(w http.ResponseWriter, r *http.Request) {
	rows, err := s.sites.Updates(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	selected := r.PostForm["item"]
	rows = slices.DeleteFunc(rows, func(u sites.UpdateRow) bool { return !slices.Contains(selected, u.Key()) })
	if len(rows) == 0 {
		s.renderUpdates(w, r, http.StatusUnprocessableEntity, "Bitte mindestens ein Update auswählen.")
		return
	}
	s.render(w, r, http.StatusOK, "updateconfirm", page{Title: "Updates einspielen", Updates: rows})
}

func (s *Server) startUpdates(w http.ResponseWriter, r *http.Request) {
	_, err := s.sites.StartUpdates(r.Context(), r.PostForm["item"])
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderUpdates(w, r, http.StatusUnprocessableEntity, invalid.Error())
	case errors.Is(err, sites.ErrBusy):
		s.renderUpdates(w, r, http.StatusConflict, "Für mindestens eine Site läuft schon eine Aufgabe; sie wurde übersprungen.")
	case errors.Is(err, sites.ErrNoBackups):
		s.renderUpdates(w, r, http.StatusConflict, "Ohne Backup-Ziel sind Updates gesperrt.")
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	}
}

// search shows wordpress.org results on the library page.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	term := strings.TrimSpace(r.URL.Query().Get("q"))
	kind := r.URL.Query().Get("typ")
	if kind != packages.Theme {
		kind = packages.Plugin
	}
	if term == "" || utf8.RuneCountInString(term) > 80 {
		s.library(w, r)
		return
	}
	hits, err := s.sites.Library.Search(r.Context(), kind, term)
	problem := ""
	if err != nil {
		problem = "wordpress.org ist gerade nicht erreichbar."
	}
	list, err := s.sites.Library.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "library", page{Title: "Paket-Bibliothek", Packages: list, Error: problem,
		Query: term, Kind: kind, Hits: hits, Searched: problem == ""})
}

// packageItem loads the package named in the path.
func (s *Server) packageItem(w http.ResponseWriter, r *http.Request) (packages.Package, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var p packages.Package
	if err == nil {
		p, err = s.sites.Package(r.Context(), id)
	} else {
		err = sites.ErrNotFound
	}
	switch {
	case errors.Is(err, sites.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	default:
		return p, true
	}
	return p, false
}

func (s *Server) renderPackage(w http.ResponseWriter, r *http.Request, status int, p packages.Package, problem string) {
	ctx := r.Context()
	versions, err := s.sites.Library.Versions(ctx, p.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	templates, err := s.sites.TemplatesUsing(ctx, p.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, err := s.sites.Items(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	all, err := s.sites.List(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items = slices.DeleteFunc(items, func(i sites.Item) bool { return i.Key() != p.Kind+"|"+p.Slug })
	all = slices.DeleteFunc(all, func(site sites.Site) bool { return site.Status != sites.Active })
	s.render(w, r, status, "package", page{Title: p.Name, Package: &p, Versions: versions, Templates: templates,
		Items: items, Sites: all, Error: problem})
}

func (s *Server) packageDetail(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.packageItem(w, r); ok {
		s.renderPackage(w, r, http.StatusOK, p, "")
	}
}

func (s *Server) packageInstall(w http.ResponseWriter, r *http.Request) {
	p, ok := s.packageItem(w, r)
	if !ok {
		return
	}
	site, _ := strconv.ParseInt(r.PostFormValue("site"), 10, 64)
	job, err := s.sites.Install(r.Context(), site, p.ID, r.PostFormValue("activate") != "")
	switch {
	case errors.Is(err, sites.ErrNotFound):
		s.renderPackage(w, r, http.StatusUnprocessableEntity, p, "Bitte eine Site wählen.")
	case err != nil:
		message, status := problemText(r, err)
		s.renderPackage(w, r, status, p, message)
	default:
		redirectJob(w, r, job)
	}
}
