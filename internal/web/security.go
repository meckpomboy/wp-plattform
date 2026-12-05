package web

import (
	"errors"
	"net/http"
	"slices"

	"github.com/meckpomboy/wp-plattform/internal/security"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

type jail struct {
	Name   string
	IPs    []string
	Failed bool
}

func (s *Server) renderSecurity(w http.ResponseWriter, r *http.Request, status int, problem string) {
	ctx := r.Context()
	vulns, err := s.sites.Vulnerabilities(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	state, err := s.sites.HardeningState(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	hasKey, err := s.sites.HasAPIKey(ctx)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var jails []jail
	for _, name := range security.Jails {
		ips, err := s.sites.Banned(ctx, name)
		jails = append(jails, jail{Name: name, IPs: ips, Failed: err != nil})
	}
	var notices []string
	for _, v := range vulns {
		if v.Notice != "" && !slices.Contains(notices, v.Notice) {
			notices = append(notices, v.Notice)
		}
	}
	s.render(w, r, status, "security", page{Title: "Sicherheit", Vulns: vulns, Hardening: state, Jails: jails,
		HasAPIKey: hasKey, Notices: notices, Error: problem})
}

func (s *Server) security(w http.ResponseWriter, r *http.Request) {
	s.renderSecurity(w, r, http.StatusOK, "")
}

func (s *Server) securityCheck(w http.ResponseWriter, r *http.Request) {
	job, err := s.sites.CheckSecurity(r.Context())
	switch {
	case errors.Is(err, sites.ErrBusy):
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	case err != nil:
		s.fail(w, r, err)
	default:
		redirectJob(w, r, job)
	}
}

// securityKey stores or removes the API key.
func (s *Server) securityKey(w http.ResponseWriter, r *http.Request) {
	key := r.PostFormValue("key")
	if r.PostFormValue("remove") == "" && key == "" {
		s.renderSecurity(w, r, http.StatusUnprocessableEntity, "Bitte den Schlüssel eintragen.")
		return
	}
	if r.PostFormValue("remove") != "" {
		key = ""
	}
	err := s.sites.SetAPIKey(r.Context(), key)
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderSecurity(w, r, http.StatusUnprocessableEntity, invalid.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/sicherheit", http.StatusSeeOther)
	}
}

// securityHarden switches the hardening of one site on.
func (s *Server) securityHarden(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	if err := s.sites.Harden(r.Context(), site.ID); err != nil {
		message, status := problemText(r, err)
		s.renderSecurity(w, r, status, message)
		return
	}
	http.Redirect(w, r, "/sicherheit", http.StatusSeeOther)
}
