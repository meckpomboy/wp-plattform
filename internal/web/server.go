// Package web serves the panel UI. Every route requires a full session unless listed in public.
package web

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/adminer"
	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/config"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/sites"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const maxBody = 64 << 10 // the upload route has its own limit

// NavItem is one entry of the main navigation.
type NavItem struct {
	Path, Title string
	Icon        string // symbol id in the layout sprite
	Separator   bool
	Tab         bool // also in the bottom bar on phones
}

var nav = []NavItem{
	{Path: "/", Title: "Übersicht", Icon: "home", Tab: true},
	{Path: "/sites", Title: "Sites", Icon: "sites", Tab: true},
	{Path: "/updates", Title: "Updates", Icon: "update", Tab: true},
	{Path: "/jobs", Title: "Aufgaben", Icon: "jobs"},
	{Path: "/vorlagen", Title: "Vorlagen", Icon: "tpl", Separator: true},
	{Path: "/pakete", Title: "Paket-Bibliothek", Icon: "box"},
	{Path: "/ssl", Title: "SSL-Zertifikate", Icon: "lock"},
	{Path: "/backups", Title: "Backups", Icon: "backup"},
	{Path: "/sicherheit", Title: "Sicherheit", Icon: "shield", Tab: true},
	{Path: "/einstellungen/benutzer", Title: "Benutzer", Icon: "users"},
	{Path: "/einstellungen", Title: "Einstellungen", Icon: "gear"},
}

type page struct {
	Title, Path, User, CSRF, Error string
	Section                        string
	Nav                            []NavItem
	Jobs                           []jobView
	Job                            *jobView

	Sites       []sites.Site
	Site        *sites.Site
	Form        sites.Input
	PHPVersions []string
	Busy        bool
	HasPassword bool
	Password    string

	Backups        []sites.Backup
	Backup         *sites.Backup
	BackupsEnabled bool

	Software *sites.Software
	Users    []sites.User
	Roles    []sites.Role

	Packages           []packages.Package
	Templates          []sites.Template
	Template           *sites.Template
	Choices            []choice
	Locales, Timezones []string

	Updates     []sites.UpdateRow
	Items       []sites.Item
	Package     *packages.Package
	Versions    []packages.Version
	Hits        []packages.Hit
	Query, Kind string
	Searched    bool

	Certs []sites.DomainCert

	Vulns     []sites.Vulnerability
	Hardening []sites.Hardening
	Jails     []jail
	HasAPIKey bool

	Preferences sites.Preferences
	Admins      []auth.User
	Admin       *auth.User
	AdminDomain, BackupTarget, Message,
	TOTPSecret, TOTPURL string

	Database       sites.Database
	AdminerEnabled bool
	Notices        []string

	Overview  *sites.Overview
	Filters   []siteFilter
	Badges    map[string]int // counters in the navigation, by path
	CertUntil time.Time

	Staging, Live *sites.Site
	JobID         int64
	BasicUser     string // Basic-Auth user shown once
}

type ctxKey struct{}

// Server holds the handlers.
type Server struct {
	adminer *adminer.Service // nil if not set up
	setups  totpSetups
	cfg     config.Config
	auth    *auth.Service
	jobs    *jobs.Queue
	sites   *sites.Service
	pages   map[string]*template.Template
}

// UseAdminer enables the database viewer.
func (s *Server) UseAdminer(a *adminer.Service) { s.adminer = a }

// New creates the server.
func New(cfg config.Config, a *auth.Service, q *jobs.Queue, st *sites.Service) (*Server, error) {
	s := &Server{cfg: cfg, auth: a, jobs: q, sites: st, pages: map[string]*template.Template{}}
	for _, name := range []string{"login", "otp", "dashboard", "placeholder", "error", "jobs", "job", "sites", "sitenew", "site", "password", "backups", "restore", "software", "users", "library", "templates", "template", "updates", "updateconfirm", "package", "ssl", "stagingpassword", "security", "database", "settings", "admins", "admin"} {
		t, err := template.ParseFS(templateFS, "templates/layout.html", "templates/jobtable.html", "templates/sitetable.html", "templates/backuptable.html", "templates/sitetabs.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		s.pages[name] = t
	}
	return s, nil
}

// Handler returns the router wrapped in the security middleware.
func (s *Server) Handler() http.Handler {
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		panic(err) // the embedded directory always exists
	}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", noListing(http.FileServerFS(static))))
	mux.HandleFunc("GET /login", s.loginForm)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("GET /login/2fa", s.otpForm)
	mux.HandleFunc("POST /login/2fa", s.otp)
	mux.HandleFunc("POST /logout", s.logout)
	mux.HandleFunc("GET /{$}", s.dashboard)
	mux.HandleFunc("GET /jobs", s.jobList)
	mux.HandleFunc("GET /jobs/{id}", s.jobDetail)
	mux.HandleFunc("GET /jobs/{id}/log", s.jobLog)
	mux.HandleFunc("POST /jobs/maintenance", s.startMaintenance)
	mux.HandleFunc("POST /jobs/{id}/password", s.jobPassword)
	mux.HandleFunc("GET /sites", s.siteList)
	mux.HandleFunc("GET /sites/new", s.siteForm)
	mux.HandleFunc("POST /sites", s.siteCreate)
	mux.HandleFunc("GET /sites/{id}", s.siteDetail)
	mux.HandleFunc("POST /sites/{id}/delete", s.siteDelete)
	mux.HandleFunc("POST /sites/{id}/cert", s.siteCert)
	mux.HandleFunc("POST /sites/{id}/redis", s.siteRedis)
	mux.HandleFunc("POST /sites/{id}/mailpit", s.siteMailpit)
	mux.HandleFunc("POST /sites/{id}/faqbot", s.siteFAQBot)
	mux.HandleFunc("GET /sites/{id}/software", s.software)
	mux.HandleFunc("POST /sites/{id}/software", s.softwareAction)
	mux.HandleFunc("GET /sites/{id}/users", s.users)
	mux.HandleFunc("POST /sites/{id}/users", s.userAction)
	mux.HandleFunc("GET /pakete", s.library)
	mux.HandleFunc("POST /pakete", s.libraryAdd)
	mux.HandleFunc("POST "+uploadPath, s.libraryUpload)
	mux.HandleFunc("GET /pakete/suche", s.search)
	mux.HandleFunc("GET /pakete/{id}", s.packageDetail)
	mux.HandleFunc("POST /pakete/{id}/install", s.packageInstall)
	mux.HandleFunc("POST /pakete/{id}/delete", s.libraryDelete)
	mux.HandleFunc("GET /updates", s.updates)
	mux.HandleFunc("POST /updates", s.confirmUpdates)
	mux.HandleFunc("POST /updates/check", s.checkUpdates)
	mux.HandleFunc("POST /updates/start", s.startUpdates)
	mux.HandleFunc("POST /sites/{id}/staging", s.stagingClone)
	mux.HandleFunc("POST /sites/{id}/staging/password", s.stagingPassword)
	mux.HandleFunc("POST /sites/{id}/staging/push", s.stagingPush)
	mux.HandleFunc("POST /sites/{id}/copy", s.siteCopy)
	mux.HandleFunc("GET /sicherheit", s.security)
	mux.HandleFunc("POST /sicherheit/pruefen", s.securityCheck)
	mux.HandleFunc("POST /sicherheit/schluessel", s.securityKey)
	mux.HandleFunc("POST /sicherheit/haerten/{id}", s.securityHarden)
	mux.HandleFunc("GET /sites/{id}/database", s.database)
	mux.HandleFunc("POST /sites/{id}/database/adminer", s.databaseAdminer)
	mux.HandleFunc("POST /sites/{id}/database/dump", s.databaseDump)
	mux.HandleFunc("GET /einstellungen", s.settings)
	mux.HandleFunc("POST /einstellungen", s.settingsSave)
	mux.HandleFunc("POST /einstellungen/passwort", s.settingsPassword)
	mux.HandleFunc("POST /einstellungen/2fa", s.settingsTOTPStart)
	mux.HandleFunc("POST /einstellungen/2fa/bestaetigen", s.settingsTOTPConfirm)
	mux.HandleFunc("GET /einstellungen/benutzer", s.admins)
	mux.HandleFunc("POST /einstellungen/benutzer", s.adminCreate)
	mux.HandleFunc("GET /einstellungen/benutzer/{id}", s.admin)
	mux.HandleFunc("POST /einstellungen/benutzer/{id}/passwort", s.adminPassword)
	mux.HandleFunc("POST /einstellungen/benutzer/{id}/2fa", s.adminTOTP)
	mux.HandleFunc("POST /einstellungen/benutzer/{id}/loeschen", s.adminDelete)
	mux.HandleFunc("GET /ssl", s.ssl)
	mux.HandleFunc("POST /ssl/check", s.sslCheck)
	mux.HandleFunc("POST /ssl/{id}/request", s.sslRequest)
	mux.HandleFunc("POST /ssl/{id}/upload", s.sslUpload)
	mux.HandleFunc("POST /ssl/{id}/remove", s.sslRemove)
	mux.HandleFunc("GET /vorlagen", s.templateList)
	mux.HandleFunc("GET /vorlagen/{id}", s.templateForm)
	mux.HandleFunc("POST /vorlagen/{id}", s.templateSave)
	mux.HandleFunc("POST /vorlagen/{id}/delete", s.templateDelete)
	mux.HandleFunc("GET /backups", s.backupList)
	mux.HandleFunc("POST /backups", s.backupAll)
	mux.HandleFunc("POST /sites/{id}/backup", s.siteBackup)
	mux.HandleFunc("GET /sites/{id}/restore/{backup}", s.restoreForm)
	mux.HandleFunc("POST /sites/{id}/restore/{backup}", s.restore)
	for _, item := range nav[1:] {
		if slices.Contains([]string{"/jobs", "/sites", "/backups", "/pakete", "/vorlagen", "/updates", "/ssl", "/sicherheit", "/einstellungen", "/einstellungen/benutzer"}, item.Path) {
			continue
		}
		mux.HandleFunc("GET "+item.Path, func(w http.ResponseWriter, r *http.Request) {
			s.render(w, r, http.StatusOK, "placeholder", page{Title: item.Title})
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	})
	return s.headers(s.protect(mux))
}

func noListing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// The button "open in Adminer" is a form that ends on Adminer's origin.
		formTargets := "'self'"
		if s.adminer != nil {
			formTargets += " " + s.adminer.Origin
		}
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action "+formTargets)
		h.Set("X-Content-Type-Options", "nosniff")
		// not "no-referrer": that would turn the Origin header of form posts into "null"
		h.Set("Referrer-Policy", "same-origin")
		if !s.cfg.Dev {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// protect is the single gate: Origin on every POST, session and CSRF token on every non-public route.
func (s *Server) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		safe := r.Method == http.MethodGet || r.Method == http.MethodHead
		if !safe {
			if r.Header.Get("Origin") != s.cfg.Origin {
				http.Error(w, "Anfrage abgelehnt (Origin).", http.StatusForbidden)
				return
			}
			if r.URL.Path != uploadPath {
				r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			}
		}
		path := r.URL.Path
		if path == "/login" || (safe && strings.HasPrefix(path, "/static/")) {
			next.ServeHTTP(w, r)
			return
		}

		sess, err := s.session(r)
		if errors.Is(err, auth.ErrNoSession) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		otpStep := path == "/login/2fa"
		if !sess.MFADone && !otpStep {
			http.Redirect(w, r, "/login/2fa", http.StatusSeeOther)
			return
		}
		if sess.MFADone && otpStep {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if !safe && path == uploadPath {
			r.Body = http.MaxBytesReader(w, r.Body, packages.MaxUpload+maxBody)
			deadline := time.Now().Add(15 * time.Minute)
			rc := http.NewResponseController(w)
			_ = rc.SetReadDeadline(deadline)
			_ = rc.SetWriteDeadline(deadline)
		}
		if !safe && subtle.ConstantTimeCompare([]byte(r.PostFormValue("csrf")), []byte(sess.CSRF)) != 1 {
			http.Error(w, "Anfrage abgelehnt (CSRF). Bitte die Seite neu laden.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess)))
	})
}

func (s *Server) cookieName() string {
	if s.cfg.Dev {
		return "wpp"
	}
	return "__Host-wpp"
}

func (s *Server) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: !s.cfg.Dev, SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) session(r *http.Request) (auth.Session, error) {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return auth.Session{}, auth.ErrNoSession
	}
	return s.auth.Session(r.Context(), c.Value)
}

// clientIP trusts only the last X-Forwarded-For entry, and only from the local reverse proxy.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
			parts := strings.Split(values[len(values)-1], ",")
			if fwd := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); fwd != nil {
				return fwd.String()
			}
		}
	}
	return host
}

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "login", page{Title: "Anmelden"})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	token, err := s.auth.Password(r.Context(), clientIP(r), r.PostFormValue("username"), r.PostFormValue("password"))
	if err != nil {
		s.loginError(w, r, "login", err)
		return
	}
	s.setCookie(w, token, int(auth.SessionMaxAge.Seconds()))
	http.Redirect(w, r, "/login/2fa", http.StatusSeeOther)
}

func (s *Server) otpForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "otp", page{Title: "Bestätigungscode"})
}

func (s *Server) otp(w http.ResponseWriter, r *http.Request) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	token, err := s.auth.SecondFactor(r.Context(), clientIP(r), sess, strings.TrimSpace(r.PostFormValue("code")))
	if err != nil {
		s.loginError(w, r, "otp", err)
		return
	}
	s.setCookie(w, token, int(auth.SessionMaxAge.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) loginError(w http.ResponseWriter, r *http.Request, name string, err error) {
	p := page{Title: "Anmelden"}
	status := http.StatusUnauthorized
	switch {
	case errors.Is(err, auth.ErrBlocked):
		status = http.StatusTooManyRequests
		p.Error = "Zu viele Fehlversuche. Bitte in 15 Minuten erneut versuchen."
	case errors.Is(err, auth.ErrInvalid):
		p.Error = "Anmeldung fehlgeschlagen. Die Eingabe ist falsch."
	default:
		s.fail(w, r, err)
		return
	}
	s.render(w, r, status, name, p)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	sess, _ := r.Context().Value(ctxKey{}).(auth.Session)
	if err := s.auth.Logout(r.Context(), sess); err != nil {
		s.fail(w, r, err)
		return
	}
	s.setCookie(w, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("%s %q: %v", r.Method, r.URL.Path, err)
	s.render(w, r, http.StatusInternalServerError, "error", page{Title: "Etwas ist schiefgelaufen"})
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name string, p page) {
	if sess, ok := r.Context().Value(ctxKey{}).(auth.Session); ok {
		p.CSRF = sess.CSRF
		if sess.MFADone {
			p.User, p.Nav, p.Path, p.Section = sess.Username, nav, r.URL.Path, r.URL.Path
			p.Badges = s.badges(r.Context())
			for _, section := range []string{"/jobs", "/sites", "/vorlagen", "/pakete", "/updates", "/ssl", "/sicherheit", "/einstellungen"} {
				if strings.HasPrefix(p.Path, section+"/") {
					p.Section = section
				}
			}
			if p.Path == "/einstellungen/benutzer" || strings.HasPrefix(p.Path, "/einstellungen/benutzer/") {
				p.Section = "/einstellungen/benutzer"
			}
		}
	}
	var buf bytes.Buffer
	if err := s.pages[name].ExecuteTemplate(&buf, "layout", p); err != nil {
		log.Printf("render %s: %v", name, err)
		http.Error(w, "Interner Fehler", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
