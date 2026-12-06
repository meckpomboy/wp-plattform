package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

const uploadPath = "/pakete/upload"

// totp checks a fresh code and returns a message and status if it is not accepted.
func (s *Server) totp(r *http.Request, action, target string) (string, int, error) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	err := s.auth.Confirm(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")), action, target)
	switch {
	case errors.Is(err, auth.ErrBlocked):
		return "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen.", http.StatusTooManyRequests, nil
	case errors.Is(err, auth.ErrInvalid):
		return "Der Bestätigungscode ist falsch oder wurde schon benutzt.", http.StatusUnauthorized, nil
	}
	return "", 0, err
}

func (s *Server) renderLibrary(w http.ResponseWriter, r *http.Request, status int, problem string) {
	list, err := s.sites.Library.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, status, "library", page{Title: "Paket-Bibliothek", Packages: list, Error: problem})
}

func (s *Server) library(w http.ResponseWriter, r *http.Request) {
	s.renderLibrary(w, r, http.StatusOK, "")
}

// libraryResult answers an action on the library.
func (s *Server) libraryResult(w http.ResponseWriter, r *http.Request, err error) {
	var invalid packages.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderLibrary(w, r, http.StatusUnprocessableEntity, invalid.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/pakete", http.StatusSeeOther)
	}
}

func (s *Server) libraryAdd(w http.ResponseWriter, r *http.Request) {
	s.libraryResult(w, r, s.sites.Library.AddWPOrg(r.Context(), r.PostFormValue("kind"), strings.TrimSpace(r.PostFormValue("slug"))))
}

// libraryUpload needs a fresh TOTP code: uploaded code runs on the sites.
func (s *Server) libraryUpload(w http.ResponseWriter, r *http.Request) {
	file, header, err := r.FormFile("zip")
	if err != nil {
		s.renderLibrary(w, r, http.StatusUnprocessableEntity, "Bitte eine ZIP-Datei bis 100 MB wählen.")
		return
	}
	defer file.Close()
	problem, status, err := s.totp(r, "package.upload", "zip")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderLibrary(w, r, status, problem)
		return
	}
	_, err = s.sites.Library.Upload(r.Context(), file, header.Size)
	s.libraryResult(w, r, err)
}

// libraryDelete needs a fresh TOTP code: it can destroy uploaded ZIP files.
func (s *Server) libraryDelete(w http.ResponseWriter, r *http.Request) {
	p, ok := s.packageItem(w, r)
	if !ok {
		return
	}
	problem, status, err := s.totp(r, "package.delete", p.Slug)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderPackage(w, r, status, p, problem)
		return
	}
	var invalid packages.InputError
	switch err := s.sites.Library.Delete(r.Context(), p.ID); {
	case errors.As(err, &invalid):
		s.renderPackage(w, r, http.StatusUnprocessableEntity, p, invalid.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/pakete", http.StatusSeeOther)
	}
}

func (s *Server) templateList(w http.ResponseWriter, r *http.Request) {
	list, err := s.sites.Templates(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "templates", page{Title: "Vorlagen", Templates: list})
}

// choice is one library package in the template form.
type choice struct {
	packages.Package
	Included, Activate bool
	Position           int
}

func (s *Server) renderTemplate(w http.ResponseWriter, r *http.Request, status int, t sites.Template, problem string) {
	all, err := s.sites.Library.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	choices := make([]choice, 0, len(all))
	for _, p := range all {
		c := choice{Package: p, Activate: true, Position: 10}
		if i := slices.IndexFunc(t.Packages, func(tp sites.TemplatePackage) bool { return tp.ID == p.ID }); i >= 0 {
			c.Included, c.Activate, c.Position = true, t.Packages[i].Activate, t.Packages[i].Position
		}
		choices = append(choices, c)
	}
	s.render(w, r, status, "template", page{Title: "Vorlage", Template: &t, Choices: choices, Error: problem,
		Locales: sites.Locales, Timezones: sites.Timezones})
}

// template loads the template named in the path; "new" gives the defaults.
func (s *Server) template(w http.ResponseWriter, r *http.Request) (sites.Template, bool) {
	if r.PathValue("id") == "new" {
		return sites.Template{Locale: "de_DE", Timezone: "Europe/Berlin", Permalink: "/%postname%/",
			RemoveSamples: true, NoFileEdit: true, SystemCron: true}, true
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var t sites.Template
	if err == nil {
		t, err = s.sites.Template(r.Context(), id)
	} else {
		err = sites.ErrNotFound
	}
	switch {
	case errors.Is(err, sites.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	default:
		return t, true
	}
	return t, false
}

func (s *Server) templateForm(w http.ResponseWriter, r *http.Request) {
	if t, ok := s.template(w, r); ok {
		s.renderTemplate(w, r, http.StatusOK, t, "")
	}
}

// templateDelete needs a fresh TOTP code like every change of a template.
func (s *Server) templateDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.template(w, r)
	if !ok {
		return
	}
	if t.ID == 0 { // "new" is no template
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
		return
	}
	problem, status, err := s.totp(r, "template.delete", t.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderTemplate(w, r, status, t, problem)
		return
	}
	if err := s.sites.DeleteTemplate(r.Context(), t.ID); err != nil && !errors.Is(err, sites.ErrNotFound) {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/vorlagen", http.StatusSeeOther)
}

// templateSave needs a fresh TOTP code: templates may contain WP-CLI commands.
func (s *Server) templateSave(w http.ResponseWriter, r *http.Request) {
	old, ok := s.template(w, r)
	if !ok {
		return
	}
	on := func(name string) bool { return r.PostFormValue(name) != "" }
	t := sites.Template{
		ID: old.ID, Name: r.PostFormValue("name"), Locale: r.PostFormValue("locale"), Timezone: r.PostFormValue("timezone"),
		Permalink: strings.TrimSpace(r.PostFormValue("permalink")), RemoveSamples: on("samples"), WooCommerce: on("woocommerce"),
		NoFileEdit: on("nofileedit"), SystemCron: on("cron"), Commands: strings.ReplaceAll(r.PostFormValue("commands"), "\r\n", "\n"),
	}
	for _, value := range r.PostForm["package"] {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			continue
		}
		position, _ := strconv.Atoi(r.PostFormValue("position" + value))
		p := sites.TemplatePackage{Activate: on("activate" + value), Position: position}
		p.ID = id
		t.Packages = append(t.Packages, p)
	}
	problem, status, err := s.totp(r, "template.save", t.Name)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderTemplate(w, r, status, t, problem)
		return
	}
	_, err = s.sites.SaveTemplate(r.Context(), t)
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderTemplate(w, r, http.StatusUnprocessableEntity, t, invalid.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/vorlagen", http.StatusSeeOther)
	}
}
