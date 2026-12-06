package sites

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/store"
)

func TestNewestSnapshot(t *testing.T) {
	at := func(id string, hour int, tags ...string) backup.Snapshot {
		return backup.Snapshot{ID: id, Time: time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC), Tags: tags}
	}
	all := []backup.Snapshot{
		at("a", 1, "site:shop", "kind:daily"),
		at("b", 3, "site:shop", "kind:manual"),
		at("c", 5, "site:shop", "kind:pre-restore"),
		at("d", 7, "site:other", "kind:daily"),
	}
	if got := newest(all, "shop"); got != "b" {
		t.Fatal(got)
	}
	if got := newest(all, "none"); got != "" {
		t.Fatal(got)
	}
}

// panelRestic serves one panel snapshot on top of the site backups.
type panelRestic struct {
	*fakeRestic
	database []byte
}

func (p panelRestic) Run(ctx context.Context, args ...string) (string, error) {
	switch {
	case args[0] == "snapshots" && len(args) == 2:
		return `[{"id":"bbbbbbbbbbbbbbbb","time":"2026-01-02T03:00:00Z","tags":["panel"],"paths":["/d/panel.db"]},` +
			`{"id":"aaaaaaaaaaaaaaa1","time":"2026-01-02T03:00:00Z","tags":["site:shop-example-com","kind:daily"]}]`, nil
	case args[0] == "restore" && args[1] == "bbbbbbbbbbbbbbbb":
		if err := os.MkdirAll(filepath.Join(args[3], "d"), 0o700); err != nil {
			return "", err
		}
		return "", os.WriteFile(filepath.Join(args[3], "d", "panel.db"), p.database, 0o600)
	}
	return p.fakeRestic.Run(ctx, args...)
}

func TestRebuild(t *testing.T) {
	ctx := context.Background()
	old, created := runCreate(t, &recorder{})
	if created.Status != jobs.Done {
		t.Fatal(created.Log)
	}
	copyFile := filepath.Join(t.TempDir(), "copy.db")
	if _, err := old.db.ExecContext(ctx, "VACUUM INTO ?", copyFile); err != nil {
		t.Fatal(err)
	}
	database, err := os.ReadFile(copyFile)
	if err != nil {
		t.Fatal(err)
	}
	remote := panelRestic{&fakeRestic{}, database}
	snap, err := LatestPanelSnapshot(ctx, remote)
	if err != nil {
		t.Fatal(err)
	}

	wrong, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	dir := t.TempDir()
	box, _ := crypto.New(make([]byte, 32))
	st, err := store.Open(copyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CheckKey(box); err != nil { // the fixture database has no key check yet
		t.Fatal(err)
	}
	if _, err := st.DB.Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if remote.database, err = os.ReadFile(copyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := RecoverPanel(ctx, remote, wrong, dir, snap); err == nil {
		t.Fatal("wrong key accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "panel.db")); err == nil {
		t.Fatal("database written despite the wrong key")
	}
	result, err := RecoverPanel(ctx, remote, box, dir, snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Sites) != 1 || result.Sites[0] != "shop.example.com" {
		t.Fatal(result)
	}
	if _, err := RecoverPanel(ctx, remote, box, dir, snap); !errors.Is(err, ErrNotEmpty) {
		t.Fatal("second restore:", err)
	}

	st, err = store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	q := jobs.New(st)
	server := &recorder{}
	s := New(st, box, q, Options{Docker: server, Caddy: old.Caddy, Restic: remote, DataDir: dir,
		CheckSite: func(context.Context, string, int) error { return nil }})
	if n, err := s.QueueRebuild(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	var job int64
	if err := st.DB.QueryRow("SELECT max(id) FROM jobs").Scan(&job); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { q.Work(run); close(done) }()
	t.Cleanup(func() { cancel(); <-done; st.Close() })
	if finished := wait(t, q, job); finished.Status != jobs.Done {
		t.Fatal(finished.Log)
	}
	all, err := s.List(ctx)
	if err != nil || len(all) != 1 || all[0].Status != Active {
		t.Fatal(all, err)
	}
	for _, want := range []string{"volume create wp-shop-example-com", "run -d", "rsync"} {
		if !strings.Contains(server.args(), want) {
			t.Error("missing:", want)
		}
	}
	if n, err := s.QueueRebuild(ctx); err != nil || n != 0 {
		t.Fatal("list not cleared:", n, err)
	}
}
