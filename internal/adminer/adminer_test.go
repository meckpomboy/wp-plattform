package adminer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

const origin = "https://db.panel.example"

func TestProxy(t *testing.T) {
	var seen []string
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		seen = append(seen, r.Method+" "+r.URL.String()+" "+r.Header.Get("Cookie")+" "+r.Header.Get("X-Evil"))
		if r.PostFormValue("auth[password]") == "pw" {
			http.SetCookie(w, &http.Cookie{Name: "adminer_sid", Value: "abc", Path: "/"})
			w.Header().Set("Location", "?server=mariadb&username=u_a&db=wp_a")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.Write([]byte("tables"))
	}))
	defer fake.Close()

	alive, now := true, time.Now()
	s := New(docker.Fake{}, origin, func(context.Context, string) bool { return alive })
	s.Upstream = strings.TrimPrefix(fake.URL, "http://")
	s.Now = func() time.Time { return now }

	do := func(method, target, body string, header map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		for k, v := range header {
			r.Header.Set(k, v)
		}
		for _, c := range cookies {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	expect := func(w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
		}
	}

	expect(do("GET", origin+"/", "", nil), 403)
	expect(do("GET", "https://panel.example/", "", nil), 404)
	login := Login{Domain: "a.example", User: "u_a", Password: "pw", Database: "wp_a"}
	link, err := s.Open(context.Background(), login, "panel-session")
	if err != nil {
		t.Fatal(err)
	}
	w := do("GET", link, "", nil)
	expect(w, 303)
	if w.Header().Get("Location") != "/?server=mariadb&username=u_a&db=wp_a" || strings.Contains(w.Header().Get("Set-Cookie"), "pw") {
		t.Fatal(w.Header())
	}
	cookies := w.Result().Cookies()
	expect(do("GET", link, "", nil), 403) // a ticket works once

	w = do("GET", origin+"/?server=mariadb&username=u_a&db=wp_a", "", map[string]string{"X-Evil": "1"}, cookies...)
	expect(w, 200)
	if last := seen[len(seen)-1]; strings.Contains(last, cookieName) || strings.HasSuffix(last, "1") {
		t.Fatal("proxy cookie or foreign header reached adminer: ", last)
	}
	for _, query := range []string{"server=evil.example", "username=root", "sqlite=", "pgsql=x"} {
		expect(do("GET", origin+"/?"+query, "", nil, cookies...), 403)
	}

	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": origin}
	expect(do("POST", origin+"/", url.Values{"query": {"select 1"}}.Encode(), form, cookies...), 200)
	for _, body := range []string{"auth%5Busername%5D=root", "+auth%5Bserver%5D=x", "%zz=1"} {
		expect(do("POST", origin+"/", body, form, cookies...), 403)
	}
	multi := "--b\r\nContent-Disposition: form-data; name=\"auth[username]\"\r\n\r\nroot\r\n--b--\r\n"
	expect(do("POST", origin+"/", multi, map[string]string{"Content-Type": "multipart/form-data; boundary=b", "Origin": origin}, cookies...), 403)
	expect(do("POST", origin+"/", "x=1", map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://panel.example"}, cookies...), 403)

	alive = false // logged out of the panel
	expect(do("GET", origin+"/", "", nil, cookies...), 403)
	alive = true
	now = now.Add(idleLife + time.Minute)
	expect(do("GET", origin+"/", "", nil, cookies...), 403)
	if !s.expire() {
		t.Fatal("sessions not expired")
	}
	late, _ := s.Open(context.Background(), login, "panel-session")
	now = now.Add(ticketLife + time.Second)
	expect(do("GET", late, "", nil), 403)
}
