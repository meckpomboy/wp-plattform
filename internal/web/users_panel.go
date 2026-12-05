package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/pquerna/otp"

	"github.com/meckpomboy/wp-plattform/internal/auth"
)

func (s *Server) renderAdmins(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	if name == "admins" {
		list, err := s.auth.Users(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		p.Admins, p.Title = list, "Panel-Benutzer"
	}
	r.URL.Path = "/einstellungen/benutzer" // keeps the navigation on "Einstellungen"
	s.render(w, r, status, name, p)
}

func (s *Server) admins(w http.ResponseWriter, r *http.Request) {
	var p page
	switch r.URL.Query().Get("ok") {
	case "password":
		p.Message = "Passwort geändert, der Benutzer wurde abgemeldet."
	case "delete":
		p.Message = "Benutzer gelöscht."
	}
	s.renderAdmins(w, r, http.StatusOK, "admins", p)
}

// adminByPath loads the user of the route; the own account is edited in the settings.
func (s *Server) adminByPath(w http.ResponseWriter, r *http.Request) (auth.User, auth.Session, bool) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	u, err := s.auth.User(r.Context(), id)
	switch {
	case errors.Is(err, auth.ErrNoUser):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	case u.ID == sess.UserID:
		http.Redirect(w, r, "/einstellungen", http.StatusSeeOther)
	default:
		return u, sess, true
	}
	return u, sess, false
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	if u, _, ok := s.adminByPath(w, r); ok {
		s.renderAdmins(w, r, http.StatusOK, "admin", page{Title: u.Username, Admin: &u})
	}
}

// adminError shows the message on the list or on the page of one user.
func (s *Server) adminError(w http.ResponseWriter, r *http.Request, u *auth.User, err error) {
	name, p := "admins", page{}
	if u != nil {
		name, p = "admin", page{Title: u.Username, Admin: u}
	}
	status := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, auth.ErrBlocked):
		status, p.Error = http.StatusTooManyRequests, "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen."
	case errors.Is(err, auth.ErrInvalid):
		status, p.Error = http.StatusUnauthorized, "Der Bestätigungscode ist falsch oder wurde schon benutzt."
	case errors.Is(err, auth.ErrPasswordRule):
		p.Error = "Das Passwort braucht " + strconv.Itoa(auth.MinPasswordLen) + " bis 72 Zeichen."
	case errors.Is(err, auth.ErrUsernameRule):
		p.Error = "Benutzername: 1 bis 32 Zeichen aus a-z, 0-9, Punkt, Unterstrich und Bindestrich."
	case errors.Is(err, auth.ErrNameTaken):
		p.Error = "Diesen Benutzernamen gibt es schon."
	default:
		s.fail(w, r, err)
		return
	}
	s.renderAdmins(w, r, status, name, p)
}

// showKey displays a new TOTP secret once; it is not stored anywhere else.
func (s *Server) showKey(w http.ResponseWriter, r *http.Request, name string, key *otp.Key) {
	s.renderAdmins(w, r, http.StatusOK, "admins", page{
		Message:    "2FA-Schlüssel für " + name + " – er wird nur jetzt angezeigt.",
		TOTPSecret: key.Secret(), TOTPURL: key.URL()})
}

func (s *Server) adminCreate(w http.ResponseWriter, r *http.Request) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	name := strings.TrimSpace(r.PostFormValue("username"))
	key, err := s.auth.AddUser(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")),
		name, r.PostFormValue("password"))
	if err != nil {
		s.adminError(w, r, nil, err)
		return
	}
	s.showKey(w, r, name, key)
}

func (s *Server) adminPassword(w http.ResponseWriter, r *http.Request) {
	u, sess, ok := s.adminByPath(w, r)
	if !ok {
		return
	}
	err := s.auth.ResetPassword(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")),
		u.ID, r.PostFormValue("password"))
	if err != nil {
		s.adminError(w, r, &u, err)
		return
	}
	http.Redirect(w, r, "/einstellungen/benutzer?ok=password", http.StatusSeeOther)
}

func (s *Server) adminTOTP(w http.ResponseWriter, r *http.Request) {
	u, sess, ok := s.adminByPath(w, r)
	if !ok {
		return
	}
	key, err := s.auth.ResetTOTP(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")), u.ID)
	if err != nil {
		s.adminError(w, r, &u, err)
		return
	}
	s.showKey(w, r, u.Username, key)
}

func (s *Server) adminDelete(w http.ResponseWriter, r *http.Request) {
	u, sess, ok := s.adminByPath(w, r)
	if !ok {
		return
	}
	if err := s.auth.DeleteUser(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")), u.ID); err != nil {
		s.adminError(w, r, &u, err)
		return
	}
	http.Redirect(w, r, "/einstellungen/benutzer?ok=delete", http.StatusSeeOther)
}
