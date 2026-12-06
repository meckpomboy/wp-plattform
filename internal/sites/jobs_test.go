package sites

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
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
	broken string // package that "installs" without being there afterwards
	calls  []docker.Cmd
}

func (r *recorder) Run(ctx context.Context, c docker.Cmd) (string, error) {
	r.calls = append(r.calls, c)
	if r.failOn != "" && strings.Contains(strings.Join(c.Args, " "), r.failOn) {
		// a tool that echoes its input must not leak it into the job log
		return "", errors.New("boom " + c.Stdin)
	}
	if i := slices.Index(c.Args, "wp"); i >= 0 && len(c.Args) > i+2 && c.Args[i+2] == "list" && (c.Args[i+1] == "plugin" || c.Args[i+1] == "theme") {
		var list []string
		for _, call := range r.calls {
			j := slices.Index(call.Args, "wp")
			if j >= 0 && len(call.Args) > j+3 && call.Args[j+1] == c.Args[i+1] && call.Args[j+2] == "install" && call.Args[j+3] != r.broken {
				list = append(list, `{"name":"`+call.Args[j+3]+`","status":"active"}`)
			}
		}
		return "[" + strings.Join(list, ",") + "]", nil
	}
	if strings.HasSuffix(strings.Join(c.Args, " "), "redis-cli ping") {
		return "PONG\n", nil
	}
	if strings.Contains(strings.Join(c.Args, " "), " option get blog_public") {
		return "1\n", nil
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
		CheckCert: func(context.Context, string, bool) error { return nil },
		CheckSite: func(context.Context, string, int) error { return nil },
		DataDir:   t.TempDir(),
		ReadCert: func(context.Context, string) (*x509.Certificate, error) {
			return &x509.Certificate{NotAfter: time.Now().Add(90 * 24 * time.Hour)}, nil
		},
		Restic:  restic,
		Library: &packages.Library{DB: st.DB, Dir: t.TempDir()},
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
	for _, want := range []string{"wp language core install de_DE --activate", "wp plugin install wp-mail-smtp --force --skip-plugins --skip-themes",
		"wp plugin install woocommerce --force --skip-plugins --skip-themes", "wp plugin activate woocommerce", "wp config set DISABLE_WP_CRON true --raw"} {
		if !strings.Contains(r.args(), want) {
			t.Errorf("missing %q", want)
		}
	}
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
}

func TestActivationIsRetried(t *testing.T) {
	r := &recorder{broken: "woocommerce"}
	runCreate(t, r)
	if n := strings.Count(r.args(), "wp plugin activate woocommerce"); n != activateAttempts {
		t.Fatalf("%d activation attempts", n)
	}
}

func TestMissingPackageFailsTheSite(t *testing.T) {
	_, job := runCreate(t, &recorder{broken: "woocommerce"})
	if job.Status != jobs.Failed || !strings.Contains(job.Log, "woocommerce wurde nicht installiert") {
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

func TestStagingCloneAndPush(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	ctx := context.Background()
	live, err := s.List(ctx)
	if err != nil || len(live) != 1 {
		t.Fatal(live, err)
	}
	id, password, err := s.Clone(ctx, live[0].ID)
	if err != nil || password == "" {
		t.Fatal(password, err)
	}
	if done := wait(t, s.queue, id); done.Status != jobs.Done {
		t.Fatal(done.Log)
	}
	staging, err := s.Staging(ctx, live[0].ID)
	if err != nil || staging == nil || staging.Status != Active || strings.Contains(staging.AuthHash, password) {
		t.Fatal(staging, err)
	}
	args := r.args()
	for _, want := range []string{"config shuffle-salts", "option update blog_public 0",
		"search-replace //" + live[0].Domain + " //staging." + live[0].Domain} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q", want)
		}
	}
	if _, _, err := s.Clone(ctx, staging.ID); err == nil {
		t.Fatal("cloned a staging copy")
	}

	r.calls = nil
	if id, err = s.Push(ctx, live[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if done := wait(t, s.queue, id); done.Status != jobs.Done {
		t.Fatal(done.Log)
	}
	if !strings.Contains(r.args(), "--exclude=/wp-config.php --exclude=/"+stagingPluginPath) {
		t.Fatal("push does not protect wp-config.php")
	}

	r.calls = nil
	if id, err = s.Push(ctx, live[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if done := wait(t, s.queue, id); done.Status != jobs.Done {
		t.Fatal(done.Log)
	}
	args = r.args()
	if strings.Contains(args, "search-replace") || strings.Contains(args, "DROP DATABASE") ||
		!strings.Contains(args, "--delete /src/wp-content/plugins /dst/wp-content/") ||
		strings.Contains(args, "--delete /src/wp-content/uploads") {
		t.Fatal("push of files touched too much", args)
	}

	id, domain, secret, err := s.Copy(ctx, live[0].ID, "test.other.example")
	if err != nil || domain != "test.other.example" || secret == "" {
		t.Fatal(domain, err)
	}
	if done := wait(t, s.queue, id); done.Status != jobs.Done {
		t.Fatal(done.Log)
	}
	all, _ := s.List(ctx)
	var copied Site
	for _, site := range all {
		if site.Domain == domain {
			copied = site
		}
	}
	if copied.Status != Active || copied.AuthHash == "" || copied.Parent != 0 {
		t.Fatalf("copy not protected: %+v", copied)
	}
	if _, _, _, err := s.Copy(ctx, live[0].ID, live[0].Domain); err == nil {
		t.Fatal("copied onto a used domain")
	}
	if id, err = s.Delete(ctx, copied.ID, false); err != nil {
		t.Fatal(err)
	}
	wait(t, s.queue, id)

	if id, err = s.Delete(ctx, live[0].ID, false); err != nil {
		t.Fatal(err)
	}
	if done := wait(t, s.queue, id); done.Status != jobs.Done {
		t.Fatal(done.Log)
	}
	if left, _ := s.List(ctx); len(left) != 0 {
		t.Fatal("staging not deleted", left)
	}
}
