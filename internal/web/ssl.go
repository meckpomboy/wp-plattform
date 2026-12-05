package web

import (
	"errors"
	"io"
	"net/http"

	"github.com/meckpomboy/wp-plattform/internal/certs"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

func (s *Server) renderSSL(w http.ResponseWriter, r *http.Request, status int, problem string) {
	list, err := s.sites.Certificates(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.render(w, r, status, "ssl", page{Title: "SSL", Certs: list, Error: problem})
}

func (s *Server) ssl(w http.ResponseWriter, r *http.Request) {
	s.renderSSL(w, r, http.StatusOK, "")
}

func (s *Server) sslCheck(w http.ResponseWriter, r *http.Request) {
	job, err := s.sites.CheckCerts(r.Context())
	switch {
	case errors.Is(err, sites.ErrBusy):
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
	case err != nil:
		s.fail(w, r, err)
	default:
		redirectJob(w, r, job)
	}
}

// sslResult answers an action on one site.
func (s *Server) sslResult(w http.ResponseWriter, r *http.Request, job int64, err error) {
	var invalid certs.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderSSL(w, r, http.StatusUnprocessableEntity, invalid.Error())
	case err != nil:
		message, status := problemText(r, err)
		s.renderSSL(w, r, status, message)
	default:
		redirectJob(w, r, job)
	}
}

func (s *Server) sslRequest(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.site(w, r); ok {
		job, err := s.sites.RetryCert(r.Context(), site.ID)
		s.sslResult(w, r, job, err)
	}
}

func (s *Server) sslRemove(w http.ResponseWriter, r *http.Request) {
	if site, ok := s.site(w, r); ok {
		job, err := s.sites.RemoveCert(r.Context(), site.ID)
		s.sslResult(w, r, job, err)
	}
}

// sslUpload takes certificate, key and optional chain; maxBody limits their size.
func (s *Server) sslUpload(w http.ResponseWriter, r *http.Request) {
	site, ok := s.site(w, r)
	if !ok {
		return
	}
	read := func(name string) []byte {
		f, _, err := r.FormFile(name)
		if err != nil {
			return nil
		}
		defer f.Close()
		data, _ := io.ReadAll(f)
		return data
	}
	job, err := s.sites.UploadCert(r.Context(), site.ID, read("cert"), read("key"), read("chain"))
	s.sslResult(w, r, job, err)
}
