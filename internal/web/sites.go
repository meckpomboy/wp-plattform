package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func (s *Server) siteList(w http.ResponseWriter, r *http.Request) {
	list, err := s.sites.List(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	list, filters := filterSites(list, r.URL.Query().Get("filter"))
	s.render(w, r, http.StatusOK, "sites", page{Title: "Sites", Sites: list, Filters: filters})
}

func (s *Server) siteForm(w http.ResponseWriter, r *http.Request) {
	prefs, err := s.sites.Preferences(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.renderSiteForm(w, r, http.StatusOK, sites.Input{MemLimit: prefs.MemLimit, PHPVersion: sites.PHPVersions[0], WWW: true}, "")
}

func (s *Server) renderSiteForm(w http.ResponseWriter, r *http.Request, status int, in sites.Input, problem string) {
	templates, err := s.sites.Templates(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, status, "sitenew", page{Title: "Neue Site", Form: in, Error: problem, PHPVersions: sites.PHPVersions,
		Templates: templates})
}

func (s *Server) siteCreate(w http.ResponseWriter, r *http.Request) {
	mem, _ := strconv.Atoi(r.PostFormValue("mem"))
	template, _ := strconv.ParseInt(r.PostFormValue("template"), 10, 64)
	in := sites.Input{
		TemplateID: template,
		Domain:     r.PostFormValue("domain"),
		WWW:        r.PostFormValue("www") != "",
		Title:      r.PostFormValue("title"),
		AdminUser:  strings.TrimSpace(r.PostFormValue("admin_user")),
		AdminEmail: strings.TrimSpace(r.PostFormValue("admin_email")),
		MemLimit:   mem,
		PHPVersion: r.PostFormValue("php"),
	}
	job, err := s.sites.Create(r.Context(), in)
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderSiteForm(w, r, http.StatusUnprocessableEntity, in, invalid.Error())
	case err != nil:
		s.fail(w, r, err)
	default:
		redirectJob(w, r, job)
	}
}

func redirectJob(w http.ResponseWriter, r *http.Request, job int64) {
	http.Redirect(w, r, "/jobs/"+strconv.FormatInt(job, 10), http.StatusSeeOther)
}

// site loads the site named in the path and writes the error response itself.
func (s *Server) site(w http.ResponseWriter, r *http.Request) (sites.Site, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var site sites.Site
	if err == nil {
		site, err = s.sites.Get(r.Context(), id)
	} else {
		err = sites.ErrNotFound
	}
	switch {
	case errors.Is(err, sites.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	default:
		return site, true
	}
	return sites.Site{}, false
}

func (s *Server) renderSite(w http.ResponseWriter, r *http.Request, status int, site sites.Site, problem string) {
	busy, err := s.sites.Busy(r.Context(), site)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	backups, err := s.sites.Backups(r.Context(), site.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	staging, err := s.sites.Staging(r.Context(), site.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var live *sites.Site
	if site.Parent != 0 {
		parent, err := s.sites.Get(r.Context(), site.Parent)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		live = &parent
	}
	s.render(w, r, status, "site", page{Title: site.Domain, Site: &site, Busy: busy, Error: problem, Staging: staging, Live: live,
		Backups: backups, BackupsEnabled: s.sites.BackupsEnabled(),
		CertUntil: s.sites.CertUntil(r.Context(), site.Domain)})
}

func (s *Server) siteDetail(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.site(w, r); ok {
		s.renderSite(w, r, http.StatusOK, site, "")
	}
}

// siteDelete needs the typed domain and a fresh TOTP code.
func (s *Server) siteDelete(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(r.PostFormValue("domain")) != site.Domain {
		s.renderSite(w, r, http.StatusUnprocessableEntity, site, "Die eingetippte Domain stimmt nicht.")
		return
	}
	if s.confirmed(w, r, site, "site.delete") {
		s.queued(w, r, site)(s.sites.Delete(r.Context(), site.ID, r.PostFormValue("backup") != ""))
	}
}

// confirmed checks the TOTP code of a sensitive action and answers if it is wrong.
func (s *Server) confirmed(w http.ResponseWriter, r *http.Request, site sites.Site, action string) bool {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	err := s.auth.Confirm(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")), action, site.Domain)
	switch {
	case errors.Is(err, auth.ErrBlocked):
		s.renderSite(w, r, http.StatusTooManyRequests, site, "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen.")
	case errors.Is(err, auth.ErrInvalid):
		s.renderSite(w, r, http.StatusUnauthorized, site, "Der Bestätigungscode ist falsch oder wurde schon benutzt.")
	case err != nil:
		s.fail(w, r, err)
	default:
		return true
	}
	return false
}

func (s *Server) siteCert(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.site(w, r); ok {
		s.queued(w, r, site)(s.sites.RetryCert(r.Context(), site.ID))
	}
}

// siteRedis switches the Redis object cache of a site on or off.
func (s *Server) siteRedis(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	var err error
	if r.PostFormValue("on") == "1" {
		err = s.sites.EnableRedis(r.Context(), site.ID)
	} else {
		err = s.sites.DisableRedis(r.Context(), site.ID)
	}
	if err != nil {
		message, status := problemText(r, err)
		s.renderSite(w, r, status, site, message)
		return
	}
	http.Redirect(w, r, "/sites/"+strconv.FormatInt(site.ID, 10), http.StatusSeeOther)
}

// siteMailpit connects or disconnects the shared mail catcher.
func (s *Server) siteMailpit(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	if err := s.sites.SetMailpit(r.Context(), site.ID, r.PostFormValue("on") == "1"); err != nil {
		message, status := problemText(r, err)
		s.renderSite(w, r, status, site, message)
		return
	}
	http.Redirect(w, r, "/sites/"+strconv.FormatInt(site.ID, 10), http.StatusSeeOther)
}

// siteFAQBot installs or removes the FAQ bot plugin.
func (s *Server) siteFAQBot(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	if err := s.sites.SetFAQBot(r.Context(), site.ID, r.PostFormValue("on") == "1"); err != nil {
		message, status := problemText(r, err)
		s.renderSite(w, r, status, site, message)
		return
	}
	http.Redirect(w, r, "/sites/"+strconv.FormatInt(site.ID, 10), http.StatusSeeOther)
}

// queued answers a request that put a job for the site into the queue.
func (s *Server) queued(w http.ResponseWriter, r *http.Request, site sites.Site) func(int64, error) {
	return func(job int64, err error) {
		switch {
		case errors.Is(err, sites.ErrBusy):
			s.renderSite(w, r, http.StatusConflict, site, "Für diese Site läuft bereits eine Aufgabe.")
		case err != nil:
			s.fail(w, r, err)
		default:
			redirectJob(w, r, job)
		}
	}
}

// jobPassword shows the generated WordPress password exactly once.
func (s *Server) jobPassword(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, "password", page{Title: "Admin-Passwort", Password: s.sites.TakePassword(j.ID)})
}
