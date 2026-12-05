package web

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/sites"
)

// manageable loads an active, idle site for a tab that talks to WordPress.
func (s *Server) manageable(w http.ResponseWriter, r *http.Request) (sites.Site, bool) {
	site, ok := s.site(w, r)
	if !ok {
		return site, false
	}
	busy, err := s.sites.Busy(r.Context(), site)
	if err != nil {
		s.fail(w, r, err)
		return site, false
	}
	if busy || site.Status != sites.Active {
		s.renderSite(w, r, http.StatusConflict, site, "Das geht erst, wenn die Site läuft und keine Aufgabe offen ist.")
		return site, false
	}
	return site, true
}

// problemText turns an error of an action into a message for the page.
func problemText(r *http.Request, err error) (string, int) {
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		return invalid.Error(), http.StatusUnprocessableEntity
	case errors.Is(err, sites.ErrBusy):
		return "Für diese Site läuft bereits eine Aufgabe.", http.StatusConflict
	case errors.Is(err, sites.ErrNoBackups):
		return "Ohne Backup-Ziel sind Updates und Löschen gesperrt.", http.StatusConflict
	default:
		log.Printf("%s %q: %v", r.Method, r.URL.Path, err)
		return "WordPress hat nicht geantwortet oder die Aktion abgelehnt. Details stehen im Server-Protokoll.", http.StatusBadGateway
	}
}

func (s *Server) renderSoftware(w http.ResponseWriter, r *http.Request, status int, site sites.Site, problem string) {
	sw, err := s.sites.Software(r.Context(), site)
	if err != nil {
		message, code := problemText(r, err)
		if problem == "" {
			problem, status = message, code
		}
	}
	s.render(w, r, status, "software", page{Title: site.Domain, Site: &site, Software: &sw, Error: problem,
		BackupsEnabled: s.sites.BackupsEnabled()})
}

func (s *Server) software(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.manageable(w, r); ok {
		s.renderSoftware(w, r, http.StatusOK, site, "")
	}
}

func (s *Server) softwareAction(w http.ResponseWriter, r *http.Request) {
	site, ok := s.manageable(w, r)
	if !ok {
		return
	}
	action, name := r.PostFormValue("action"), r.PostFormValue("name")
	var err error
	switch action {
	case "plugin-activate", "plugin-deactivate", "theme-activate":
		kind, verb, _ := strings.Cut(action, "-")
		err = s.sites.Toggle(r.Context(), site.ID, kind, verb, name)
	case "auto-on", "auto-off":
		err = s.sites.SetMinorUpdates(r.Context(), site.ID, action == "auto-on")
	default:
		var job int64
		if job, err = s.sites.Update(r.Context(), site.ID, action, name); err == nil {
			redirectJob(w, r, job)
			return
		}
	}
	if err != nil {
		message, status := problemText(r, err)
		s.renderSoftware(w, r, status, site, message)
		return
	}
	http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
}

func (s *Server) renderUsers(w http.ResponseWriter, r *http.Request, status int, site sites.Site, problem string) {
	users, roles, err := s.sites.Users(r.Context(), site)
	if err != nil {
		message, code := problemText(r, err)
		if problem == "" {
			problem, status = message, code
		}
	}
	s.render(w, r, status, "users", page{Title: site.Domain, Site: &site, Users: users, Roles: roles, Error: problem})
}

func (s *Server) users(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.manageable(w, r); ok {
		s.renderUsers(w, r, http.StatusOK, site, "")
	}
}

// userAction needs a fresh TOTP code. A new password is shown in this response only.
func (s *Server) userAction(w http.ResponseWriter, r *http.Request) {
	site, ok := s.manageable(w, r)
	if !ok {
		return
	}
	change := sites.UserChange{
		Action:   r.PostFormValue("action"),
		ID:       r.PostFormValue("id"),
		Login:    strings.TrimSpace(r.PostFormValue("login")),
		Email:    strings.TrimSpace(r.PostFormValue("email")),
		Role:     r.PostFormValue("role"),
		Reassign: r.PostFormValue("reassign"),
	}
	switch change.Action {
	case "create", "role", "password", "delete":
	default:
		s.renderUsers(w, r, http.StatusUnprocessableEntity, site, "Unbekannte Aktion.")
		return
	}
	if !s.confirmed(w, r, site, "wpuser."+change.Action) {
		return
	}
	password, err := s.sites.ChangeUser(r.Context(), site.ID, change)
	switch {
	case err != nil:
		message, status := problemText(r, err)
		s.renderUsers(w, r, status, site, message)
	case password != "":
		s.render(w, r, http.StatusOK, "password", page{Title: "Passwort", Password: password})
	default:
		http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
	}
}
