package sites

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/caddy"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/store"
)

// recorder is a fake server that can fail on one command.
type recorder struct {
	failOn string
	calls  []docker.Cmd
}

func (r *recorder) Run(ctx context.Context, c docker.Cmd) (string, error) {
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(strings.Join(c.Args, " "), r.failOn) {
		// a tool that echoes its input must not leak it into the job log
		return "", errors.New("boom " + c.Stdin)
	}
	return docker.Fake{}.Run(ctx, c)
}

func (r *recorder) args() string {
	var b strings.Builder
	for _, c := range r.calls {
		b.WriteString(strings.Join(c.Args, " ") + "\n")
	}
	return b.String()
}

var restic *fakeRestic

func runCreate(t *testing.T, r *recorder) (*Service, jobs.Job) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	box, err := crypto.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	q := jobs.New(st)
	restic = &fakeRestic{}
	s := New(st, box, q, Options{
		Docker:    r,
		Caddy:     caddy.Settings{AdminDomain: "panel.example.com"},
		CheckDNS:  func(context.Context, string, []string) error { return nil },
		CheckCert: func(context.Context, string) error { return nil },
		CheckSite: func(context.Context, string, int) error { return nil },
		DataDir:   t.TempDir(),
		Restic:    restic,
		Library:   &packages.Library{DB: st.DB, Dir: t.TempDir()},
	})
	id, err := s.Create(context.Background(), Input{Domain: "shop.example.com", Title: "Shop", AdminUser: "chef",
		AdminEmail: "chef@example.com", MemLimit: 512, PHPVersion: "8.4", TemplateID: 2})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { q.Work(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; st.Close() })
	return s, wait(t, q, id)
}

func wait(t *testing.T, q *jobs.Queue, id int64) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job, err := q.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == jobs.Done || job.Status == jobs.Failed {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCreate(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	password := s.TakePassword(job.ID)
	if password == "" || s.TakePassword(job.ID) != "" {
		t.Fatal("password must be shown exactly once")
	}
	var dbPassword string
	site, err := s.Get(context.Background(), 1)
	if err != nil || site.Status != Active {
		t.Fatal(site.Status, err)
	}
	if dbPassword, err = s.dbPassword(context.Background(), site); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{password, dbPassword} {
		if strings.Contains(r.args(), secret) || strings.Contains(job.Log+string(job.Params), secret) {
			t.Fatal("secret in arguments, job log or parameters")
		}
	}
	var last docker.Cmd
	for _, c := range r.calls {
		if len(c.Args) > 3 && c.Args[2] == "caddy" {
			last = c
		}
	}
	if !json.Valid([]byte(last.Stdin)) || !strings.Contains(last.Stdin, "shop.example.com") {
		t.Fatal("caddy configuration has no route for the site")
	}
}

func TestTemplateIsApplied(t *testing.T) {
	r := &recorder{}
	_, job := runCreate(t, r)
	for _, want := range []string{"wp language core install de_DE --activate", "wp plugin install wp-mail-smtp --force --activate",
		"wp plugin install woocommerce --activate", "wp config set DISABLE_WP_CRON true --raw"} {
		if !strings.Contains(r.args(), want) {
			t.Errorf("missing %q", want)
		}
	}
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
}

func TestCreateRollsBack(t *testing.T) {
	r := &recorder{failOn: "core install"}
	s, job := runCreate(t, r)
	if job.Status != jobs.Failed {
		t.Fatal("job should fail")
	}
	for _, want := range []string{"rm -f wp-shop-example-com", "volume rm wp-shop-example-com", "network rm net-shop-example-com"} {
		if !strings.Contains(r.args(), want) {
			t.Fatalf("missing %q", want)
		}
	}
	if all, err := s.List(context.Background()); err != nil || len(all) != 0 {
		t.Fatal("site row was not removed", err)
	}
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c.Args, " "), "core install") {
			if strings.Contains(job.Log, strings.TrimSpace(c.Stdin)) {
				t.Fatal("password in job log")
			}
		}
	}
}

func TestNormalizeDomain(t *testing.T) {
	if d, err := NormalizeDomain(" Bücher.Example.com. "); err != nil || d != "xn--bcher-kva.example.com" {
		t.Fatal(d, err)
	}
	for _, bad := range []string{"", "localhost", "192.168.1.1", "*.example.com", "a{b}.com", "https://example.com", "a b.com", "ex.com/x"} {
		if d, err := NormalizeDomain(bad); err == nil {
			t.Fatalf("%q accepted as %q", bad, d)
		}
	}
}
