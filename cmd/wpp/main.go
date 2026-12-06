// Command wpp is the WP-Plattform panel.
package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/adminer"
	"github.com/meckpomboy/wp-plattform/internal/auth"
	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/caddy"
	"github.com/meckpomboy/wp-plattform/internal/config"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/security"
	"github.com/meckpomboy/wp-plattform/internal/sites"
	"github.com/meckpomboy/wp-plattform/internal/store"
	"github.com/meckpomboy/wp-plattform/internal/web"
	"golang.org/x/term"
)

var version = "dev" // set with -ldflags "-X main.version=..."

const usage = "usage: wpp serve | wpp user add <name> | wpp restore [--sites] | wpp migrate | wpp version"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wpp:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "version":
		fmt.Println(version)
		return nil
	case len(args) == 1 && args[0] == "restore":
		return restorePanel(false)
	case len(args) == 2 && args[0] == "restore" && args[1] == "--sites":
		return restorePanel(true)
	case len(args) == 1 && (args[0] == "serve" || args[0] == "migrate"),
		len(args) == 3 && args[0] == "user" && args[1] == "add":
	default:
		return errors.New(usage)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	st, box, err := open(cfg)
	if err != nil {
		return err
	}
	defer st.Close()

	switch args[0] {
	case "serve":
		return serve(cfg, st, box)
	case "user":
		return addUser(auth.New(st, box), args[2])
	default:
		fmt.Println("database is up to date")
		return nil
	}
}

// open loads database and master key. Only a fresh development setup gets a new key.
func open(cfg config.Config) (*store.Store, *crypto.Box, error) {
	_, err := os.Stat(cfg.DBPath())
	fresh := errors.Is(err, fs.ErrNotExist)
	if cfg.Dev && fresh {
		if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
			return nil, nil, err
		}
		if err := crypto.CreateKey(cfg.KeyFile); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, nil, err
		} else if err == nil {
			log.Printf("development setup: created %s", cfg.KeyFile)
		}
	}
	box, err := crypto.LoadKey(cfg.KeyFile) // before the database, so a failed start leaves nothing behind
	if err != nil {
		return nil, nil, err
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	if err := st.CheckKey(box); err != nil {
		st.Close()
		return nil, nil, err
	}
	return st, box, nil
}

// newQueue registers all job kinds and the daily plan.
func newQueue(st *store.Store, a *auth.Service) (*jobs.Queue, []jobs.Daily) {
	q := jobs.New(st)
	q.Register(web.MaintenanceJob, "Panel-Wartung", func(ctx context.Context, r *jobs.Run) error {
		return r.Step(ctx, "Abgelaufene Sitzungen und alte Anmeldeversuche entfernen", time.Minute, a.Prune)
	})
	return q, []jobs.Daily{{Kind: web.MaintenanceJob, Hour: 2, Minute: 30}}
}

// siteOptions wires the real server tools, or fakes in development mode.
func siteOptions(cfg config.Config) sites.Options {
	o := sites.Options{
		Docker:       docker.CLI{},
		PasswordFile: cfg.DBPassFile,
		Caddy:        caddy.Settings{AdminDomain: cfg.AdminDomain, ACMEEmail: cfg.ACMEEmail, ACMEStaging: cfg.ACMEStaging},
		CheckDNS:     sites.CheckDNS,
		CheckCert:    sites.CheckCert,
		CheckSite:    sites.CheckSite,
		ReadCert:     sites.ReadCert,
		Feed:         security.Download,
		Banned:       security.Banned,
		DataDir:      cfg.DataDir,
		EnvFile:      cfg.EnvFile,
	}
	if cfg.ResticRepo != "" {
		o.Restic = backup.CLI{Repository: cfg.ResticRepo, PasswordFile: cfg.ResticPassFile, CacheDir: "/var/cache/wpp-restic"}
	}
	if cfg.Dev {
		o.Docker = docker.Fake{}
		o.CheckDNS = func(context.Context, string, []string) error { return nil }
		o.CheckCert = func(context.Context, string, bool) error { return nil }
		o.Banned = func(context.Context, string) ([]string, error) { return nil, nil }
		o.Feed = func(context.Context, string, string) error { return errors.New("im Entwicklungsmodus kein Feed") }
		o.ReadCert = func(context.Context, string) (*x509.Certificate, error) {
			return nil, errors.New("im Entwicklungsmodus nicht lesbar")
		}
		o.CheckSite = func(context.Context, string, int) error { return nil }
		o.Restic = backup.Fake{}
	}
	return o
}

// reconcile retries until Caddy is reachable, for example right after a reboot.
func reconcile(ctx context.Context, s *sites.Service) {
	for {
		err := s.Reconcile(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Printf("reconcile: %v", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
	}
}

func serve(cfg config.Config, st *store.Store, box *crypto.Box) error {
	a := auth.New(st, box)
	queue, plan := newQueue(st, a)
	options := siteOptions(cfg)
	options.Library = &packages.Library{DB: st.DB, Dir: filepath.Join(cfg.DataDir, "packages"), Exists: packages.ExistsAtWPOrg,
		Search: packages.SearchWPOrg}
	manager := sites.New(st, box, queue, options)
	plan = append(plan, jobs.Daily{Kind: sites.CheckUpdatesJob, Hour: 4},
		jobs.Daily{Kind: sites.SecurityJob, Hour: 5},
		jobs.Daily{Kind: sites.CheckCertsJob, Hour: 6})
	if manager.BackupsEnabled() {
		plan = append(plan, jobs.Daily{Kind: sites.BackupAllJob, At: func(ctx context.Context) (int, int, error) {
			p, err := manager.Preferences(ctx)
			return p.BackupHour, p.BackupMinute, err
		}})
	}
	app, err := web.New(cfg, a, queue, manager)
	if err != nil {
		return err
	}
	var db *adminer.Service
	if cfg.AdminDomain != "" && !cfg.Dev {
		db = adminer.New(options.Docker, "https://db."+cfg.AdminDomain, a.Alive)
		app.UseAdminer(db)
	}
	srv := &http.Server{
		Addr:              config.Listen,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    32 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := queue.Recover(ctx); err != nil {
		return err
	}
	// Cancel and wait for the background work before the database is closed.
	background, cancelBackground := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancelBackground()
	done := make(chan error, 2)
	go func() { done <- srv.ListenAndServe() }()
	wg.Go(func() { queue.Work(background) })
	wg.Go(func() { queue.Schedule(background, plan) })
	wg.Go(func() { reconcile(background, manager) })
	wg.Go(func() { manager.RunCron(background) })
	if db != nil {
		proxy := &http.Server{Addr: adminer.Listen, Handler: db, ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10}
		go func() { done <- proxy.ListenAndServe() }()
		defer proxy.Close()
		wg.Go(func() { db.Watch(background) })
	}
	log.Printf("listening on http://%s (origin %s)", config.Listen, cfg.Origin)

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

// addUser reads the password without echo, or as one line from a pipe. Never from arguments.
func addUser(a *auth.Service, name string) error {
	password, err := readPassword()
	if err != nil {
		return err
	}
	key, err := a.CreateUser(context.Background(), name, password)
	if err != nil {
		return err
	}
	fmt.Printf("User %q created.\nAdd this to your authenticator app now, it is shown only once:\n\n%s\n\nManual entry key: %s\n",
		name, key.URL(), key.Secret())
	return nil
}

func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	read := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(b), err
	}
	first, err := read(fmt.Sprintf("Password (at least %d characters): ", auth.MinPasswordLen))
	if err != nil {
		return "", err
	}
	second, err := read("Repeat password: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("passwords do not match")
	}
	return first, nil
}
