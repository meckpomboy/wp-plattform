package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

const totpSetupLife = 10 * time.Minute

type totpSetup struct {
	secret, url string
	expires     time.Time
}

// totpSetups holds new secrets until they are confirmed, by session, in memory only.
type totpSetups struct {
	mu sync.Mutex
	m  map[string]totpSetup
}

func (t *totpSetups) get(session string) (totpSetup, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[session]
	return v, ok && time.Now().Before(v.expires)
}

// set stores a setup; the zero value removes it.
func (t *totpSetups) set(session string, v totpSetup) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if v.secret == "" {
		delete(t.m, session)
		return
	}
	if t.m == nil || len(t.m) > 100 {
		t.m = map[string]totpSetup{}
	}
	t.m[session] = v
}

func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, status int, p page) {
	prefs, err := s.sites.Preferences(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p.Title, p.Preferences = "Einstellungen", prefs
	p.AdminDomain = s.sites.Caddy.AdminDomain
	// Only the kind of the target: the address holds the user and host of the storage.
	if kind, _, ok := strings.Cut(s.cfg.ResticRepo, ":"); ok {
		p.BackupTarget = kind
	}
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	if setup, ok := s.setups.get(sess.IDHash); ok {
		p.TOTPSecret, p.TOTPURL = setup.secret, setup.url
	}
	// A section of the address bar would otherwise be the POST route.
	r.URL.Path = "/einstellungen"
	s.render(w, r, status, "settings", p)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	var p page
	switch r.URL.Query().Get("ok") {
	case "settings":
		p.Message = "Einstellungen gespeichert."
	case "password":
		p.Message = "Passwort geändert. Andere Anmeldungen wurden beendet."
	case "totp":
		p.Message = "Die neue 2FA ist aktiv. Den alten Eintrag in der App kannst du löschen."
	}
	s.renderSettings(w, r, http.StatusOK, p)
}

// accountError turns an error of the account actions into a message.
func (s *Server) accountError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrBlocked):
		s.renderSettings(w, r, http.StatusTooManyRequests, page{Error: "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen."})
	case errors.Is(err, auth.ErrInvalid):
		s.renderSettings(w, r, http.StatusUnauthorized, page{Error: "Passwort oder Bestätigungscode ist falsch."})
	case errors.Is(err, auth.ErrPasswordRule):
		s.renderSettings(w, r, http.StatusUnprocessableEntity,
			page{Error: "Das neue Passwort braucht " + strconv.Itoa(auth.MinPasswordLen) + " bis 72 Zeichen."})
	default:
		s.fail(w, r, err)
	}
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	problem, status, err := s.totp(r, "settings.save", "panel")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if problem != "" {
		s.renderSettings(w, r, status, page{Error: problem})
		return
	}
	number := func(name string) int {
		n, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue(name)))
		if err != nil {
			return -1
		}
		return n
	}
	p := sites.Preferences{ACMEEmail: strings.TrimSpace(r.PostFormValue("acme_email")),
		ACMEStaging: r.PostFormValue("acme_ca") == "staging", BackupHour: -1,
		KeepDaily: number("keep_daily"), KeepWeekly: number("keep_weekly"), KeepMonthly: number("keep_monthly"),
		MemLimit: number("mem")}
	if at, err := time.Parse("15:04", r.PostFormValue("backup_time")); err == nil {
		p.BackupHour, p.BackupMinute = at.Hour(), at.Minute()
	}
	err = s.sites.SavePreferences(r.Context(), p)
	var invalid sites.InputError
	switch {
	case errors.As(err, &invalid):
		s.renderSettings(w, r, http.StatusUnprocessableEntity, page{Error: invalid.Error()})
	case err != nil:
		s.fail(w, r, err)
	default:
		http.Redirect(w, r, "/einstellungen?ok=settings", http.StatusSeeOther)
	}
}

func (s *Server) settingsPassword(w http.ResponseWriter, r *http.Request) {
	next := r.PostFormValue("new")
	if next != r.PostFormValue("repeat") {
		s.renderSettings(w, r, http.StatusUnprocessableEntity, page{Error: "Die neuen Passwörter stimmen nicht überein."})
		return
	}
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	err := s.auth.ChangePassword(r.Context(), clientIP(r), sess, r.PostFormValue("current"), next,
		strings.TrimSpace(r.PostFormValue("code")))
	if err != nil {
		s.accountError(w, r, err)
		return
	}
	http.Redirect(w, r, "/einstellungen?ok=password", http.StatusSeeOther)
}

// settingsTOTPStart shows a new secret; the old one stays valid until confirmed.
func (s *Server) settingsTOTPStart(w http.ResponseWriter, r *http.Request) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	key, err := s.auth.NewTOTP(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")))
	if err != nil {
		s.accountError(w, r, err)
		return
	}
	s.setups.set(sess.IDHash, totpSetup{secret: key.Secret(), url: key.URL(), expires: time.Now().Add(totpSetupLife)})
	s.renderSettings(w, r, http.StatusOK, page{})
}

func (s *Server) settingsTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	setup, ok := s.setups.get(sess.IDHash)
	if !ok {
		s.renderSettings(w, r, http.StatusConflict, page{Error: "Die Einrichtung ist abgelaufen. Bitte neu beginnen."})
		return
	}
	if err := s.auth.SetTOTP(r.Context(), sess, setup.secret, strings.TrimSpace(r.PostFormValue("code"))); err != nil {
		s.accountError(w, r, err)
		return
	}
	s.setups.set(sess.IDHash, totpSetup{})
	http.Redirect(w, r, "/einstellungen?ok=totp", http.StatusSeeOther)
}
