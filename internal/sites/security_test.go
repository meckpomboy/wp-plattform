package sites

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

func TestSecurityCheck(t *testing.T) {
	s, job := runCreate(t, &recorder{})
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	ctx := context.Background()
	const key = "secret-wordfence-key-123456"
	s.Feed = func(_ context.Context, got, file string) error {
		if got != key {
			t.Error("wrong key")
		}
		return os.WriteFile(file, []byte(`{"a":{"title":"XSS","software":[{"type":"plugin","slug":"shop",
			"affected_versions":{"x":{"from_version":"*","to_version":"2.0","to_inclusive":true}}}]}}`), 0o600)
	}
	if err := s.SetAPIKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	var stored []byte
	if err := s.db.QueryRow("SELECT value FROM settings WHERE key = 'wordfence_key'").Scan(&stored); err != nil || strings.Contains(string(stored), key) {
		t.Fatal("key not encrypted", err)
	}
	if _, err := s.db.Exec("INSERT INTO inventory (site_id, kind, slug, version, new_version, checked_at) VALUES (1, 'plugin', 'shop', '1.5', '2.1', 0)"); err != nil {
		t.Fatal(err)
	}
	id, err := s.CheckSecurity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := wait(t, s.queue, id)
	if done.Status != jobs.Done || strings.Contains(done.Log, key) {
		t.Fatal(done.Log)
	}
	found, err := s.Vulnerabilities(ctx)
	if err != nil || len(found) != 1 || found[0].Title != "XSS" || !found[0].Update {
		t.Fatal(found, err)
	}
	// After an update the finding disappears with the old version.
	s.db.Exec("UPDATE inventory SET version = '2.1' WHERE slug = 'shop'")
	if found, _ = s.Vulnerabilities(ctx); len(found) != 0 {
		t.Fatal("stale finding", found)
	}
	if err := s.Harden(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if site, err := s.Get(ctx, 1); err != nil || !site.SystemCron {
		t.Fatal("system cron not set", err)
	}
	if state, err := s.HardeningState(ctx); err != nil || len(state) != 1 {
		t.Fatal(state, err)
	}
}
