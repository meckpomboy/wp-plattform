package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/config"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/sites"
	"github.com/meckpomboy/wp-plattform/internal/store"
	"github.com/pquerna/otp/totp"
)

const (
	origin   = "https://panel.example.com"
	password = "correct horse battery"
)

type env struct {
	t       *testing.T
	handler http.Handler
	svc     *auth.Service
	queue   *jobs.Queue
	secret  string
	now     time.Time
	cookie  *http.Cookie
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, err := crypto.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, svc: auth.New(st, box), now: time.Unix(1_800_000_000, 0)}
	e.svc.Now = func() time.Time { return e.now }
	e.svc.Sleep = func(context.Context, time.Duration) {}
	key, err := e.svc.CreateUser(context.Background(), "admin", password)
	if err != nil {
		t.Fatal(err)
	}
	e.secret = key.Secret()
	e.queue = jobs.New(st)
	e.queue.Register(MaintenanceJob, "Panel-Wartung", func(context.Context, *jobs.Run) error { return nil })
	library := &packages.Library{DB: st.DB, Dir: t.TempDir(), Exists: func(context.Context, string, string) (bool, error) { return true, nil },
		Search: func(context.Context, string, string) ([]packages.Hit, error) {
			return []packages.Hit{{Slug: "contact-form-7", Name: "<script>x</script>", Installs: 5}}, nil
		}}
	manager := sites.New(st, box, e.queue, sites.Options{Docker: docker.Fake{}, Restic: backup.Fake{}, Library: library, DataDir: t.TempDir(),
		Banned: func(context.Context, string) ([]string, error) { return []string{"203.0.113.7"}, nil }})
	app, err := New(config.Config{Origin: origin}, e.svc, e.queue, manager)
	if err != nil {
		t.Fatal(err)
	}
	e.handler = app.Handler()
	return e
}

func (e *env) do(method, path, from string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if from != "" {
		r.Header.Set("Origin", from)
	}
	if e.cookie != nil {
		r.AddCookie(e.cookie)
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		e.cookie = c
	}
	return w
}

func (e *env) expect(w *httptest.ResponseRecorder, status int, location string) {
	e.t.Helper()
	if w.Code != status || w.Header().Get("Location") != location {
		e.t.Fatalf("got %d %q, want %d %q", w.Code, w.Header().Get("Location"), status, location)
	}
}

func (e *env) code() string {
	c, err := totp.GenerateCode(e.secret, e.now)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([0-9a-f]{64})"`)

func (e *env) csrf(path string) string {
	m := csrfRe.FindStringSubmatch(e.do("GET", path, "", nil).Body.String())
	if m == nil {
		e.t.Fatalf("no csrf token on %s", path)
	}
	return m[1]
}

func (e *env) passwordStep() {
	e.expect(e.do("POST", "/login", origin, url.Values{"username": {"admin"}, "password": {password}}), 303, "/login/2fa")
}

func TestLoginFlow(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("GET", "/", "", nil), 303, "/login")
	e.expect(e.do("GET", "/unknown", "", nil), 303, "/login")

	e.passwordStep()
	if c := e.cookie; c.Name != "__Host-wpp" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("bad cookie: %+v", c)
	}
	pending := e.cookie
	e.expect(e.do("GET", "/", "", nil), 303, "/login/2fa") // password alone gives no access

	token := e.csrf("/login/2fa")
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"code": {e.code()}}), 403, "")
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {token}, "code": {e.code()}}), 303, "/")
	if e.cookie.Value == pending.Value {
		t.Fatal("session id was not renewed")
	}
	w := e.do("GET", "/", "", nil)
	e.expect(w, 200, "")
	if !strings.HasPrefix(w.Header().Get("Content-Security-Policy"), "default-src 'self'; frame-ancestors 'none'") {
		t.Fatal("missing CSP")
	}

	e.expect(e.do("POST", "/logout", origin, nil), 403, "")
	full := e.cookie
	e.expect(e.do("POST", "/logout", origin, url.Values{"csrf": {e.csrf("/")}}), 303, "/login")
	e.cookie = full
	e.expect(e.do("GET", "/", "", nil), 303, "/login")
}

func TestPostNeedsExactOrigin(t *testing.T) {
	e := newEnv(t)
	form := url.Values{"username": {"admin"}, "password": {password}}
	for _, from := range []string{"", "null", "https://evil.example.com", origin + ".evil.com"} {
		e.expect(e.do("POST", "/login", from, form), 403, "")
	}
}

func TestTOTPStepWorksOnlyOnce(t *testing.T) {
	e := newEnv(t)
	code := e.code()
	for i, want := range []int{303, 401} {
		e.cookie = nil
		e.passwordStep()
		w := e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {code}})
		if w.Code != want {
			t.Fatalf("use %d: got %d, want %d", i+1, w.Code, want)
		}
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t)
	bad := url.Values{"username": {"admin"}, "password": {"wrong"}}
	for range 5 {
		e.expect(e.do("POST", "/login", origin, bad), 401, "")
	}
	good := url.Values{"username": {"admin"}, "password": {password}}
	e.expect(e.do("POST", "/login", origin, good), 429, "")
	e.now = e.now.Add(14 * time.Minute)
	e.expect(e.do("POST", "/login", origin, good), 429, "")
	e.now = e.now.Add(2 * time.Minute)
	e.expect(e.do("POST", "/login", origin, good), 303, "/login/2fa")
}

func TestSessionExpiry(t *testing.T) {
	for name, step := range map[string]time.Duration{"idle": 61 * time.Minute, "absolute": 50 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.passwordStep()
			e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
			start := e.now
			for e.now.Sub(start) < 12*time.Hour {
				e.now = e.now.Add(step)
				if e.do("GET", "/", "", nil).Code == 303 {
					if name == "absolute" && e.now.Sub(start) < 12*time.Hour {
						t.Fatalf("expired too early: %v", e.now.Sub(start))
					}
					return
				}
			}
			t.Fatal("session did not expire")
		})
	}
}

func TestJobPages(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("GET", "/jobs/1/log", "", nil), 303, "/login")
	e.expect(e.do("POST", "/jobs/maintenance", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/jobs/maintenance", origin, nil), 403, "")
	form := url.Values{"csrf": {e.csrf("/jobs")}}
	e.expect(e.do("POST", "/jobs/maintenance", origin, form), 303, "/jobs/1")
	e.expect(e.do("POST", "/jobs/maintenance", origin, form), 303, "/jobs") // no duplicate
	if body := e.do("GET", "/jobs/1", "", nil).Body.String(); !strings.Contains(body, "Wartet") {
		t.Fatal("queued state missing")
	}
	w := e.do("GET", "/jobs/1/log", "", nil)
	e.expect(w, 200, "")
	if w.Header().Get("X-Job-Status") != jobs.Queued {
		t.Fatal("status header missing")
	}
	for _, path := range []string{"/jobs/99", "/jobs/abc", "/jobs/99/log"} {
		e.expect(e.do("GET", path, "", nil), 404, "")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Add("X-Forwarded-For", "198.51.100.1, 203.0.113.7")
	if got := clientIP(r); got != "203.0.113.7" {
		t.Fatalf("behind proxy: %s", got)
	}
	r.RemoteAddr = "192.0.2.9:1234"
	if got := clientIP(r); got != "192.0.2.9" {
		t.Fatalf("direct client must not set its ip: %s", got)
	}
}

func TestSiteCreateAndDeleteNeedConfirmation(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("POST", "/sites", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	token := e.csrf("/sites/new")
	form := url.Values{"domain": {"Shop.Example.com."}, "title": {"Shop"}, "admin_user": {"chef"},
		"admin_email": {"chef@example.com"}, "mem": {"512"}, "php": {"8.4"}}
	e.expect(e.do("POST", "/sites", origin, form), 403, "")
	form.Set("csrf", token)
	e.expect(e.do("POST", "/sites", origin, form), 303, "/jobs/1")
	e.expect(e.do("POST", "/sites", origin, form), 422, "") // domain is taken

	del := url.Values{"csrf": {token}, "domain": {"other.example.com"}, "code": {"000000"}}
	e.expect(e.do("POST", "/sites/1/delete", origin, del), 422, "")
	del.Set("domain", "shop.example.com")
	e.expect(e.do("POST", "/sites/1/delete", origin, del), 401, "")
	e.now = e.now.Add(time.Minute) // the login used the current TOTP step
	del.Set("code", e.code())
	e.expect(e.do("POST", "/sites/1/delete", origin, del), 409, "") // creation is still queued
}

func TestBackupPages(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("POST", "/backups", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/backups", origin, nil), 403, "")
	e.expect(e.do("POST", "/backups", origin, url.Values{"csrf": {e.csrf("/backups")}}), 303, "/jobs/1")
	e.expect(e.do("GET", "/sites/1/restore/1", "", nil), 404, "")
}

func TestWordPressUserNeedsTOTP(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("POST", "/sites/1/users", origin, nil), 303, "/login")
	e.expect(e.do("GET", "/sites/1/software", "", nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/sites/1/users", origin, nil), 403, "")
}

func TestLibraryAndTemplates(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("POST", "/pakete/upload", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/pakete/upload", origin, nil), 403, "")
	token := e.csrf("/pakete")
	e.expect(e.do("POST", "/pakete", origin, url.Values{"csrf": {token}, "kind": {"plugin"}, "slug": {"contact-form-7"}}), 303, "/pakete")
	e.expect(e.do("GET", "/vorlagen", "", nil), 200, "")
	e.expect(e.do("GET", "/vorlagen/1", "", nil), 200, "")
	e.expect(e.do("GET", "/vorlagen/new", "", nil), 200, "")
	e.expect(e.do("GET", "/vorlagen/99", "", nil), 404, "")

	form := url.Values{"csrf": {token}, "name": {"Eigene"}, "locale": {"de_DE"}, "timezone": {"Europe/Berlin"},
		"permalink": {"/%postname%/"}, "package": {"2"}, "position2": {"1"}, "commands": {"rewrite flush"}}
	e.now = e.now.Add(time.Minute)
	form.Set("code", e.code())
	e.expect(e.do("POST", "/vorlagen/new", origin, form), 303, "/vorlagen")
	e.now = e.now.Add(time.Minute)
	form.Set("code", e.code())
	form.Set("name", "Andere")
	form.Set("commands", "eval 1 --require=/tmp/x.php")
	e.expect(e.do("POST", "/vorlagen/new", origin, form), 422, "")

	e.now = e.now.Add(time.Minute)
	e.expect(e.do("POST", "/vorlagen/1/delete", origin, url.Values{"csrf": {token}, "code": {"000000"}}), 401, "")
	e.expect(e.do("GET", "/vorlagen/4", "", nil), 200, "")
	e.now = e.now.Add(time.Minute)
	e.expect(e.do("POST", "/vorlagen/new/delete", origin, url.Values{"csrf": {token}, "code": {e.code()}}), 404, "")
	e.now = e.now.Add(time.Minute)
	e.expect(e.do("POST", "/vorlagen/4/delete", origin, url.Values{"csrf": {token}, "code": {e.code()}}), 303, "/vorlagen")
	e.expect(e.do("GET", "/vorlagen/4", "", nil), 404, "")
	e.expect(e.do("POST", "/vorlagen/4/delete", origin, url.Values{"csrf": {token}}), 404, "")
}

func TestLibraryDelete(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("POST", "/pakete/1/delete", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/pakete/1/delete", origin, nil), 403, "")
	token := e.csrf("/pakete")
	e.expect(e.do("POST", "/pakete", origin, url.Values{"csrf": {token}, "kind": {"plugin"}, "slug": {"contact-form-7"}}), 303, "/pakete")
	e.now = e.now.Add(time.Minute)
	e.expect(e.do("POST", "/pakete/2/delete", origin, url.Values{"csrf": {token}, "code": {"000000"}}), 401, "")
	e.now = e.now.Add(time.Minute)
	w := e.do("POST", "/pakete/1/delete", origin, url.Values{"csrf": {token}, "code": {e.code()}})
	e.expect(w, 422, "")
	if !strings.Contains(w.Body.String(), "steckt noch in den Vorlagen") {
		t.Fatal("templates not named")
	}
	e.now = e.now.Add(time.Minute)
	e.expect(e.do("POST", "/pakete/2/delete", origin, url.Values{"csrf": {token}, "code": {e.code()}}), 303, "/pakete")
	e.expect(e.do("GET", "/pakete/2", "", nil), 404, "")
	e.expect(e.do("POST", "/pakete/99/delete", origin, url.Values{"csrf": {token}}), 404, "")
}

func TestSearchAndUpdates(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("GET", "/pakete/suche?q=form", "", nil), 303, "/login")
	e.expect(e.do("POST", "/updates/start", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	body := e.do("GET", "/pakete/suche?q=form&typ=plugin", "", nil).Body.String()
	if !strings.Contains(body, "contact-form-7") || strings.Contains(body, "<script>x") {
		t.Fatal("search result missing or not escaped")
	}
	e.expect(e.do("GET", "/pakete/1", "", nil), 200, "")
	e.expect(e.do("GET", "/pakete/99", "", nil), 404, "")
	e.expect(e.do("GET", "/updates", "", nil), 200, "")
	e.expect(e.do("POST", "/updates/start", origin, nil), 403, "")
	token := e.csrf("/updates")
	e.expect(e.do("POST", "/updates/start", origin, url.Values{"csrf": {token}, "item": {"plugin|invented"}}), 422, "")
	e.expect(e.do("POST", "/updates/check", origin, url.Values{"csrf": {token}}), 303, "/jobs/1")
}

func TestSSLPage(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("GET", "/ssl", "", nil), 303, "/login")
	e.expect(e.do("POST", "/ssl/1/upload", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("GET", "/ssl", "", nil), 200, "")
	e.expect(e.do("POST", "/ssl/check", origin, nil), 403, "")
	token := url.Values{"csrf": {e.csrf("/ssl")}}
	e.expect(e.do("POST", "/ssl/99/request", origin, token), 404, "")
	e.expect(e.do("POST", "/ssl/check", origin, token), 303, "/jobs/1")
}

func TestStagingRoutesAreProtected(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/sites/1/staging", "/sites/1/staging/password", "/sites/1/staging/push", "/sites/1/copy"} {
		e.expect(e.do("POST", path, origin, nil), 303, "/login")
	}
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/sites/1/staging/push", origin, nil), 403, "")
	e.expect(e.do("POST", "/sites/99/staging", origin, url.Values{"csrf": {e.csrf("/sites")}}), 404, "")
}

func TestSecurityPage(t *testing.T) {
	e := newEnv(t)
	e.expect(e.do("GET", "/sicherheit", "", nil), 303, "/login")
	e.expect(e.do("POST", "/sicherheit/schluessel", origin, nil), 303, "/login")
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/sicherheit/schluessel", origin, nil), 403, "")
	e.expect(e.do("POST", "/sicherheit/haerten/1", origin, nil), 403, "")
	token := e.csrf("/sicherheit")
	const key = "secret-wordfence-key-123456"
	e.expect(e.do("POST", "/sicherheit/schluessel", origin, url.Values{"csrf": {token}, "key": {"a b"}}), 422, "")
	e.expect(e.do("POST", "/sicherheit/schluessel", origin, url.Values{"csrf": {token}, "key": {key}}), 303, "/sicherheit")
	body := e.do("GET", "/sicherheit", "", nil).Body.String()
	if strings.Contains(body, key) || !strings.Contains(body, "203.0.113.7") || !strings.Contains(body, "Ein Schlüssel ist hinterlegt") {
		t.Fatal("page shows the key or misses data")
	}
}

func TestDatabaseRoutes(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/sites/1/database/adminer", "/sites/1/database/dump"} {
		e.expect(e.do("POST", path, origin, nil), 303, "/login")
	}
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("POST", "/sites/1/database/dump", origin, nil), 403, "")
	e.expect(e.do("GET", "/sites/99/database", "", nil), 404, "")
}

func TestSettings(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/einstellungen", "/einstellungen/passwort", "/einstellungen/2fa", "/einstellungen/2fa/bestaetigen"} {
		e.expect(e.do("POST", path, origin, nil), 303, "/login")
	}
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	e.expect(e.do("GET", "/einstellungen", "", nil), 200, "")
	for _, path := range []string{"/einstellungen", "/einstellungen/passwort", "/einstellungen/2fa", "/einstellungen/2fa/bestaetigen"} {
		e.expect(e.do("POST", path, origin, nil), 403, "")
	}
	csrf := e.csrf("/einstellungen")
	e.expect(e.do("POST", "/einstellungen", origin, url.Values{"csrf": {csrf}, "code": {"000000"}}), 401, "")
	e.expect(e.do("POST", "/einstellungen/2fa/bestaetigen", origin, url.Values{"csrf": {csrf}, "code": {"000000"}}), 409, "")
}

func TestAdminRoutes(t *testing.T) {
	e := newEnv(t)
	posts := []string{"/einstellungen/benutzer", "/einstellungen/benutzer/1/passwort", "/einstellungen/benutzer/1/2fa", "/einstellungen/benutzer/1/loeschen"}
	for _, path := range posts {
		e.expect(e.do("POST", path, origin, nil), 303, "/login")
	}
	e.passwordStep()
	e.expect(e.do("POST", "/login/2fa", origin, url.Values{"csrf": {e.csrf("/login/2fa")}, "code": {e.code()}}), 303, "/")
	w := e.do("GET", "/einstellungen/benutzer", "", nil)
	e.expect(w, 200, "")
	if !strings.Contains(w.Body.String(), `href="/einstellungen/benutzer" title="Benutzer" aria-current="page"`) {
		t.Fatal("navigation entry not marked as current")
	}
	e.expect(e.do("GET", "/einstellungen/benutzer/1", "", nil), 303, "/einstellungen")
	e.expect(e.do("GET", "/einstellungen/benutzer/99", "", nil), 404, "")
	for _, path := range posts {
		e.expect(e.do("POST", path, origin, nil), 403, "")
	}
}
