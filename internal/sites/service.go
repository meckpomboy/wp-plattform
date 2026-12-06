// Package sites creates and deletes WordPress sites.
package sites

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/caddy"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/mariadb"
	"github.com/meckpomboy/wp-plattform/internal/packages"
	"github.com/meckpomboy/wp-plattform/internal/store"
)

// Job kinds.
const (
	CreateJob = "site-create"
	DeleteJob = "site-delete"
	CertJob   = "site-cert"
)

// ErrBusy is returned while a job for the site is still waiting or running.
var ErrBusy = errors.New("site has a pending job")

// Options are the external dependencies of the service.
type Options struct {
	Docker       docker.Runner
	PasswordFile string // MariaDB root password
	Caddy        caddy.Settings
	CheckDNS     func(ctx context.Context, adminDomain string, domains []string) error
	CheckCert    func(ctx context.Context, domain string, staging bool) error
	CheckSite    func(ctx context.Context, domain string, port int) error
	ReadCert     func(ctx context.Context, domain string) (*x509.Certificate, error)
	Restic       backup.Runner // nil without a backup target
	DataDir      string        // dumps and temporary restores
	EnvFile      string        // saved with the panel backup
	Library      *packages.Library
	Feed         func(ctx context.Context, key, file string) error // downloads the vulnerability feed
	Banned       func(ctx context.Context, jail string) ([]string, error)
}

// Service manages the sites.
type Service struct {
	Options
	db    *sql.DB
	box   *crypto.Box
	queue *jobs.Queue
	maria mariadb.Client

	caddyMu sync.Mutex
	mu      sync.Mutex
	// WordPress admin passwords exist only here: by site until installed, by job until shown.
	pending map[int64]string
	ready   map[int64]string
}

// New creates the service and registers its job kinds.
func New(s *store.Store, box *crypto.Box, q *jobs.Queue, o Options) *Service {
	svc := &Service{Options: o, db: s.DB, box: box, queue: q,
		maria:   mariadb.Client{Docker: o.Docker, PasswordFile: o.PasswordFile},
		pending: map[int64]string{}, ready: map[int64]string{},
	}
	q.Register(CreateJob, "Site anlegen", svc.forSite(svc.create))
	q.Register(DeleteJob, "Site löschen", svc.forSite(svc.remove))
	q.Register(CertJob, "Zertifikat prüfen", svc.forSite(func(ctx context.Context, r *jobs.Run, site Site, _ params) error {
		return svc.certificate(ctx, r, site)
	}))
	q.Register(BackupJob, "Backup", svc.forSite(svc.backupSite))
	q.Register(RestoreJob, "Wiederherstellen", svc.forSite(svc.restore))
	q.Register(UpdateJob, "Plugins, Themes, Kern", svc.forSite(svc.update))
	q.Register(CheckUpdatesJob, "Updates prüfen", svc.checkUpdates)
	q.Register(CheckCertsJob, "Zertifikate lesen", svc.checkCerts)
	q.Register(CloneJob, "Live → Staging klonen", svc.forSite(svc.clone))
	q.Register(PushJob, "Staging → Live schalten", svc.forSite(svc.push))
	q.Register(CopyJob, "Testkopie anlegen", svc.forSite(svc.copy))
	q.Register(SecurityJob, "Sicherheit prüfen", svc.checkSecurity)
	q.Register(BackupAllJob, "Backup aller Sites", svc.backupAll)
	q.Register(RebuildJob, "Server wiederherstellen", svc.rebuild)
	return svc
}

type params struct {
	Site   int64  `json:"site"`
	Domain string `json:"domain"`
	Backup int64  `json:"backup,omitempty"`
	Final  bool   `json:"final,omitempty"` // back up before deleting
	Action string `json:"action,omitempty"`
	Name   string `json:"name,omitempty"`

	Items    []string `json:"items,omitempty"` // "kind|slug" of a batch update
	Package  int64    `json:"package,omitempty"`
	Activate bool     `json:"activate,omitempty"`
	Source   int64    `json:"source,omitempty"` // site a test copy is made from
}

// List returns all sites ordered by domain.
func (s *Service) List(ctx context.Context) ([]Site, error) { return query(ctx, s.db, "") }

// Get returns one site.
func (s *Service) Get(ctx context.Context, id int64) (Site, error) {
	all, err := query(ctx, s.db, "WHERE id = ?", id)
	if err != nil {
		return Site{}, err
	}
	if len(all) == 0 {
		return Site{}, ErrNotFound
	}
	return all[0], nil
}

// Create validates the input, stores the site and queues its installation.
// It returns the job id.
func (s *Service) Create(ctx context.Context, in Input) (int64, error) {
	if err := in.validate(); err != nil {
		return 0, err
	}
	if in.TemplateID != 0 {
		if _, err := s.Template(ctx, in.TemplateID); errors.Is(err, ErrNotFound) {
			return 0, InputError("Unbekannte Vorlage.")
		} else if err != nil {
			return 0, err
		}
	}
	site, err := insert(ctx, s.db, s.Caddy.AdminDomain, in, time.Now())
	if err != nil {
		return 0, err
	}
	sealed := s.box.Seal([]byte(randomHex(24)), crypto.AAD("sites", "db_pass_enc", site.ID))
	if _, err := s.db.ExecContext(ctx, "UPDATE sites SET db_pass_enc = ? WHERE id = ?", sealed, site.ID); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.pending[site.ID] = rand.Text()
	s.mu.Unlock()
	return s.enqueue(ctx, CreateJob, site, params{})
}

// Delete queues the removal of a site, optionally after a last backup.
func (s *Service) Delete(ctx context.Context, id int64, finalBackup bool) (int64, error) {
	if finalBackup && !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	return s.queueFor(ctx, DeleteJob, params{Site: id, Final: finalBackup})
}

// RetryCert queues another certificate check.
func (s *Service) RetryCert(ctx context.Context, id int64) (int64, error) {
	return s.queueFor(ctx, CertJob, params{Site: id})
}

// Busy reports whether a job for the site is waiting or running.
func (s *Service) Busy(ctx context.Context, site Site) (bool, error) {
	job, err := s.queue.Get(ctx, site.JobID)
	if errors.Is(err, jobs.ErrNotFound) {
		return false, nil
	}
	return job.Status == jobs.Queued || job.Status == jobs.Running, err
}

func (s *Service) queueFor(ctx context.Context, kind string, p params) (int64, error) {
	site, err := s.Get(ctx, p.Site)
	if err != nil {
		return 0, err
	}
	busy, err := s.Busy(ctx, site)
	if err != nil {
		return 0, err
	}
	if busy {
		return 0, ErrBusy
	}
	return s.enqueue(ctx, kind, site, p)
}

func (s *Service) enqueue(ctx context.Context, kind string, site Site, p params) (int64, error) {
	p.Site, p.Domain = site.ID, site.Domain
	job, err := s.queue.Enqueue(ctx, kind, p)
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET job_id = ? WHERE id = ?", job, site.ID)
	return job, err
}

// HasPassword reports whether the admin password of a job can still be shown.
func (s *Service) HasPassword(job int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready[job] != ""
}

// TakePassword returns the admin password once and forgets it.
func (s *Service) TakePassword(job int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.ready[job]
	delete(s.ready, job)
	return p
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
