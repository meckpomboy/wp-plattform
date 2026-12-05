// Package adminer starts Adminer on demand and guards it with a proxy on its
// own origin.
package adminer

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/mariadb"
)

// Addresses and names of the Adminer container and the proxy in front of it.
const (
	Image     = "adminer:5.5.1"
	Container = "wpp-adminer"
	network   = "net-adminer"
	upstream  = "127.0.0.1:8091"
	// Listen is where the proxy waits for Caddy.
	Listen = "127.0.0.1:8092"
)

const (
	cookieName = "__Host-wpp-db"
	enterPath  = "/_wpp/enter"
	ticketLife = 30 * time.Second
	idleLife   = 30 * time.Minute
	maxBody    = 64 << 20
)

// Login is the database account of exactly one site.
type Login struct {
	Domain, User, Password, Database string
}

type ticket struct {
	login        Login
	panelSession string
	expires      time.Time
}

type session struct {
	login        Login
	panelSession string
	used         time.Time
}

// Service owns the tickets and sessions. They live in memory only.
type Service struct {
	Docker docker.Runner
	Origin string // https://db.<admin-domain>
	// Alive reports whether the panel session that created a ticket still exists.
	Alive    func(ctx context.Context, panelSession string) bool
	Upstream string // test hook, empty means the container
	Now      func() time.Time

	mu       sync.Mutex
	tickets  map[string]ticket
	sessions map[string]*session
}

// New creates the service.
func New(r docker.Runner, origin string, alive func(context.Context, string) bool) *Service {
	return &Service{Docker: r, Origin: origin, Alive: alive, Now: time.Now,
		tickets: map[string]ticket{}, sessions: map[string]*session{}}
}

func (s *Service) address() string {
	if s.Upstream != "" {
		return s.Upstream
	}
	return upstream
}

func (s *Service) run(ctx context.Context, args ...string) (string, error) {
	return s.Docker.Run(ctx, docker.Cmd{Args: args, Timeout: 5 * time.Minute})
}

// start makes sure the container runs in its own network together with MariaDB.
func (s *Service) start(ctx context.Context) error {
	out, err := s.run(ctx, "ps", "--filter", "name=^"+Container+"$", "--format", "{{.Names}}")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) == Container {
		return nil
	}
	exists := func(err error) bool { return err != nil && strings.Contains(err.Error(), "already exists") }
	if _, err := s.run(ctx, "network", "create", network); err != nil && !exists(err) {
		return err
	}
	if _, err := s.run(ctx, "network", "connect", "--alias", "mariadb", network, mariadb.Container); err != nil && !exists(err) {
		return err
	}
	// A leftover stopped container would block the name.
	_, _ = s.run(ctx, "rm", "-f", Container)
	_, err = s.run(ctx, "run", "-d",
		"--name", Container, "--network", network,
		"-p", upstream+":8080",
		"--memory", "256m", "--cpus", "1", "--pids-limit", "100",
		"--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--security-opt", "no-new-privileges", "--cap-drop", "ALL",
		Image)
	return err
}

// Open starts Adminer and returns the one-time URL for the browser.
func (s *Service) Open(ctx context.Context, login Login, panelSession string) (string, error) {
	if err := s.start(ctx); err != nil {
		return "", fmt.Errorf("start adminer: %w", err)
	}
	token := rand.Text()
	s.mu.Lock()
	s.tickets[token] = ticket{login: login, panelSession: panelSession, expires: s.Now().Add(ticketLife)}
	s.mu.Unlock()
	return s.Origin + enterPath + "?ticket=" + token, nil
}

// Watch removes the container once nobody used it for half an hour.
func (s *Service) Watch(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	// Left over from an earlier run of the panel: its sessions are gone.
	_, _ = s.run(ctx, "rm", "-f", Container)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if s.expire() {
			if _, err := s.run(ctx, "rm", "-f", Container); err != nil && !strings.Contains(err.Error(), "No such") {
				log.Printf("adminer: %v", err)
			}
		}
	}
}

// expire drops old entries and reports whether nothing is left.
func (s *Service) expire() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.Now()
	for k, t := range s.tickets {
		if now.After(t.expires) {
			delete(s.tickets, k)
		}
	}
	for k, v := range s.sessions {
		if now.Sub(v.used) > idleLife {
			delete(s.sessions, k)
		}
	}
	return len(s.tickets) == 0 && len(s.sessions) == 0
}

// ServeHTTP is the proxy. Nothing reaches Adminer without a session.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	// not "no-referrer": that would turn the Origin header of form posts into "null"
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Robots-Tag", "noindex")
	if "https://"+r.Host != s.Origin {
		http.NotFound(w, r)
		return
	}
	deadline := time.Now().Add(15 * time.Minute)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)

	if r.URL.Path == enterPath && r.Method == http.MethodGet {
		s.enter(w, r)
		return
	}
	sess := s.session(r)
	if sess == nil {
		http.Error(w, "Bitte Adminer aus dem Panel öffnen.", http.StatusForbidden)
		return
	}
	safe := r.Method == http.MethodGet || r.Method == http.MethodHead
	if !safe && (r.Method != http.MethodPost || r.Header.Get("Origin") != s.Origin) {
		http.Error(w, "Anfrage abgelehnt.", http.StatusForbidden)
		return
	}
	if !allowedQuery(r.URL.Query(), sess.login) {
		http.Error(w, "Diese Sitzung gilt nur für die Datenbank von "+sess.login.Domain+".", http.StatusForbidden)
		return
	}
	var body io.Reader
	if !safe {
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			http.Error(w, "Die Datei ist zu groß.", http.StatusRequestEntityTooLarge)
			return
		}
		if hasLoginFields(r.Header.Get("Content-Type"), data) {
			http.Error(w, "Eine Anmeldung ist nur aus dem Panel möglich.", http.StatusForbidden)
			return
		}
		body = strings.NewReader(string(data))
	}
	res, err := s.forward(r.Context(), r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header, r.Cookies(), body)
	if err != nil {
		http.Error(w, "Adminer ist nicht erreichbar. Bitte aus dem Panel neu öffnen.", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	for name, values := range res.Header {
		if name == "Connection" || name == "Keep-Alive" || name == "Transfer-Encoding" || name == "Referrer-Policy" {
			continue
		}
		for _, v := range values {
			h.Add(name, v)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

// forward sends a request built from an allowlist of headers to Adminer.
func (s *Service) forward(ctx context.Context, method, path, query string, header http.Header, cookies []*http.Cookie, body io.Reader) (*http.Response, error) {
	target := "http://" + s.address() + path
	if query != "" {
		target += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Accept", "Accept-Language", "Accept-Encoding", "Content-Type", "User-Agent"} {
		if v := header.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	for _, c := range cookies {
		if c.Name != cookieName {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	return http.DefaultTransport.RoundTrip(req) // redirects go to the browser
}

// enter trades the ticket for a cookie and logs the browser into Adminer, so the
// database password never reaches it.
func (s *Service) enter(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("ticket")
	s.mu.Lock()
	t, ok := s.tickets[key]
	delete(s.tickets, key)
	s.mu.Unlock()
	if !ok || s.Now().After(t.expires) || !s.Alive(r.Context(), t.panelSession) {
		http.Error(w, "Der Zugang ist abgelaufen. Bitte aus dem Panel neu öffnen.", http.StatusForbidden)
		return
	}
	location, cookies, err := s.login(r.Context(), t.login)
	if err != nil {
		log.Printf("adminer login for %s: %v", t.login.Domain, err)
		http.Error(w, "Die Anmeldung an der Datenbank ist fehlgeschlagen.", http.StatusBadGateway)
		return
	}
	token := rand.Text()
	s.mu.Lock()
	s.sessions[token] = &session{login: t.login, panelSession: t.panelSession, used: s.Now()}
	s.mu.Unlock()
	for _, c := range cookies {
		c.Secure, c.HttpOnly, c.SameSite, c.Domain = true, true, http.SameSiteStrictMode, ""
		http.SetCookie(w, c)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// login submits Adminer's login form on behalf of the browser. The container
// may just have started, so connecting is retried.
func (s *Service) login(ctx context.Context, l Login) (string, []*http.Cookie, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	form := url.Values{"auth[driver]": {"server"}, "auth[server]": {mariadb.Container}, "auth[username]": {l.User},
		"auth[password]": {l.Password}, "auth[db]": {l.Database}}.Encode()
	header := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
	for {
		res, err := s.forward(ctx, http.MethodPost, "/", "", header, nil, strings.NewReader(form))
		if err == nil {
			res.Body.Close()
			location := res.Header.Get("Location")
			// Only a relative redirect with the query of this account is a success.
			if i := strings.Index(location, "?"); res.StatusCode == http.StatusFound && i >= 0 {
				if q, err := url.ParseQuery(location[i+1:]); err == nil && q.Get("username") == l.User && allowedQuery(q, l) {
					return "/" + location[i:], res.Cookies(), nil
				}
			}
			return "", nil, fmt.Errorf("unexpected answer %d", res.StatusCode)
		}
		select {
		case <-ctx.Done():
			return "", nil, errors.New("adminer does not answer")
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Service) session(r *http.Request) *session {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	sess := s.sessions[c.Value]
	if sess != nil && s.Now().Sub(sess.used) > idleLife {
		sess = nil
	}
	s.mu.Unlock()
	if sess == nil || !s.Alive(r.Context(), sess.panelSession) {
		return nil
	}
	s.mu.Lock()
	sess.used = s.Now()
	s.mu.Unlock()
	return sess
}

// allowedQuery keeps a session on its own server and account. Other drivers
// would let Adminer open other kinds of connections.
func allowedQuery(q url.Values, l Login) bool {
	for name, values := range q {
		switch strings.TrimSpace(name) {
		case "server":
			for _, v := range values {
				if v != mariadb.Container {
					return false
				}
			}
		case "username":
			for _, v := range values {
				if v != l.User {
					return false
				}
			}
		case "sqlite", "sqlite2", "pgsql", "oracle", "mssql", "mongo", "elastic", "clickhouse", "firebird", "simpledb", "imap", "igdb":
			return false
		}
	}
	return true
}
