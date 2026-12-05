package sites

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

// fakeRestic keeps one snapshot per backup call and writes a dump on restore.
type fakeRestic struct {
	calls  []string
	failOn string // snapshot id whose restore fails
	count  int
}

func (f *fakeRestic) Run(ctx context.Context, args ...string) (string, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	switch args[0] {
	case "backup":
		f.count++
		return `{"message_type":"summary","snapshot_id":"` + id(f.count) + `","total_bytes_processed":5}`, nil
	case "snapshots":
		return `[{"id":"` + args[len(args)-1] + `","tags":["site:shop-example-com","kind:daily"],` +
			`"paths":["/v/wp-shop-example-com/_data","/d/shop-example-com.sql"]}]`, nil
	case "restore":
		if args[1] == f.failOn {
			return "", os.ErrPermission
		}
		if err := os.MkdirAll(filepath.Join(args[3], "d"), 0o700); err != nil {
			return "", err
		}
		return "", os.WriteFile(filepath.Join(args[3], "d", "shop-example-com.sql"), []byte("-- dump"), 0o600)
	}
	return backup.Fake{}.Run(ctx, args...)
}

func id(n int) string { return strings.Repeat("a", 15) + string(rune('0'+n)) }

func TestRestore(t *testing.T) {
	for name, failOn := range map[string]string{"works": "", "falls back": id(1)} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{}
			s, created := runCreate(t, r) // includes the first backup
			if created.Status != jobs.Done {
				t.Fatal(created.Log)
			}
			restic.failOn = failOn
			backups, err := s.Backups(context.Background(), 1)
			if err != nil || len(backups) != 1 {
				t.Fatal(len(backups), err)
			}
			jobID, err := s.Restore(context.Background(), 1, backups[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			job := wait(t, s.queue, jobID)
			calls := strings.Join(restic.calls, "\n")
			if failOn == "" {
				if job.Status != jobs.Done || !strings.Contains(r.args(), "--sandbox") {
					t.Fatal(job.Log)
				}
				return
			}
			// the safety snapshot is the second backup and must be applied again
			if job.Status != jobs.Failed || !strings.Contains(calls, "restore "+id(2)) {
				t.Fatal(job.Log)
			}
		})
	}
}

func TestDeleteStopsWithoutFinalBackup(t *testing.T) {
	r := &recorder{}
	s, _ := runCreate(t, r)
	r.failOn = "mariadb-dump"
	jobID, err := s.Delete(context.Background(), 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if job := wait(t, s.queue, jobID); job.Status != jobs.Failed {
		t.Fatal(job.Log)
	}
	if site, err := s.Get(context.Background(), 1); err != nil || site.Status != Active {
		t.Fatal("site must stay untouched", err)
	}
}
