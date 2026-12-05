package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/sites"
)

// stagingProblem answers a failed staging action on the page of the live site.
func (s *Server) stagingProblem(w http.ResponseWriter, r *http.Request, site sites.Site, err error) {
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderSite(w, r, http.StatusUnprocessableEntity, site, invalid.Error())
	default:
		message, status := problemText(r, err)
		s.renderSite(w, r, status, site, message)
	}
}

// showStagingPassword shows the password of the protected domain once.
func (s *Server) showStagingPassword(w http.ResponseWriter, r *http.Request, site sites.Site, domain, password string, job int64) {
	site.Domain = domain
	s.render(w, r, http.StatusOK, "stagingpassword", page{Title: "Zugang zu Staging", Site: &site, Password: password,
		JobID: job, BasicUser: sites.StagingUser})
}

// stagingClone copies live to staging. Overwriting an existing copy needs a tick.
func (s *Server) stagingClone(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	existing, err := s.sites.Staging(r.Context(), site.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if existing != nil && r.PostFormValue("overwrite") == "" {
		s.renderSite(w, r, http.StatusUnprocessableEntity, site, "Bitte bestätigen, dass Staging überschrieben wird.")
		return
	}
	job, password, err := s.sites.Clone(r.Context(), site.ID)
	switch {
	case err != nil:
		s.stagingProblem(w, r, site, err)
	case password != "":
		s.showStagingPassword(w, r, site, "staging."+site.Domain, password, job)
	default:
		redirectJob(w, r, job)
	}
}

func (s *Server) stagingPassword(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	domain, password, err := s.sites.ResetStagingPassword(r.Context(), site.ID)
	if err != nil {
		s.stagingProblem(w, r, site, err)
		return
	}
	s.showStagingPassword(w, r, site, domain, password, 0)
}

// stagingPush needs the typed domain and a fresh TOTP code.
func (s *Server) stagingPush(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(r.PostFormValue("domain")) != site.Domain {
		s.renderSite(w, r, http.StatusUnprocessableEntity, site, "Die eingetippte Domain stimmt nicht.")
		return
	}
	if !s.confirmed(w, r, site, "staging.push") {
		return
	}
	mode := r.PostFormValue("mode")
	if mode != "files" && mode != "all" {
		s.renderSite(w, r, http.StatusUnprocessableEntity, site, "Bitte wählen, was live geschaltet wird.")
		return
	}
	job, err := s.sites.Push(r.Context(), site.ID, mode == "files")
	if err != nil {
		s.stagingProblem(w, r, site, err)
		return
	}
	redirectJob(w, r, job)
}

// siteCopy creates a protected test copy on another domain.
func (s *Server) siteCopy(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	job, domain, password, err := s.sites.Copy(r.Context(), site.ID, r.PostFormValue("domain"))
	if err != nil {
		s.stagingProblem(w, r, site, err)
		return
	}
	s.showStagingPassword(w, r, site, domain, password, job)
}
