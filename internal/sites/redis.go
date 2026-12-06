package sites

// Object cache: one Redis container per site, reachable as "redis" in the
// network of the site only. It holds nothing worth a backup.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

// redisImage is pulled by install.sh; containers start with --pull never.
const redisImage = "redis:7.4-alpine"

func (s Site) redisContainer() string { return "redis-" + s.Slug }

// startRedis replaces the Redis container of a site. No password: the container
// has no published port and is alone in the network of the site.
func (s *Service) startRedis(ctx context.Context, site Site) error {
	_ = s.run(ctx, "rm", "-f", site.redisContainer())
	if err := s.run(ctx, "run", "-d", "--pull", "never",
		"--name", site.redisContainer(),
		"--network", site.network(), "--network-alias", "redis",
		"--user", "redis", "--read-only", "--tmpfs", "/data:rw,size=16m",
		"--memory", "96m", "--cpus", "0.5", "--pids-limit", "100",
		"--restart", "unless-stopped",
		"--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--security-opt", "no-new-privileges", "--cap-drop", "ALL",
		redisImage,
		"redis-server", "--save", "", "--appendonly", "no",
		"--maxmemory", "64mb", "--maxmemory-policy", "allkeys-lru"); err != nil {
		return err
	}
	var err error
	for attempt := 0; attempt < 15; attempt++ {
		var out string
		if out, err = s.Docker.Run(ctx, docker.Cmd{Args: []string{"exec", site.redisContainer(), "redis-cli", "ping"}}); err == nil && strings.TrimSpace(out) == "PONG" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("Redis antwortet nicht: %w", err)
}

// EnableRedis starts the container, installs the plugin Redis Object Cache and
// switches the cache on.
func (s *Service) EnableRedis(ctx context.Context, id int64) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	if site.AuthHash != "" {
		return InputError("Testkopien nutzen keinen Objektcache.")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := s.setupRedis(ctx, site); err != nil {
		_ = s.run(context.WithoutCancel(ctx), "rm", "-f", site.redisContainer())
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET redis = 1 WHERE id = ?", id)
	return err
}

func (s *Service) setupRedis(ctx context.Context, site Site) error {
	if err := s.startRedis(ctx, site); err != nil {
		return err
	}
	// Installing needs no plugin code, see installPackage.
	if _, err := s.wp(ctx, site, "", "plugin", "install", "redis-cache", "--force", "--skip-plugins", "--skip-themes"); err != nil {
		return fmt.Errorf("Plugin Redis Object Cache: %w", err)
	}
	if _, err := s.wp(ctx, site, "", "plugin", "activate", "redis-cache", "--skip-themes"); err != nil {
		return fmt.Errorf("Plugin Redis Object Cache: %w", err)
	}
	for _, kv := range [][2]string{{"WP_REDIS_HOST", "redis"}, {"WP_REDIS_PREFIX", site.Slug + ":"}} {
		if err := s.quietWP(ctx, site, "config", "set", kv[0], kv[1]); err != nil {
			return err
		}
	}
	if _, err := s.wp(ctx, site, "", "redis", "enable"); err != nil {
		return fmt.Errorf("wp redis enable: %w", err)
	}
	return nil
}

// DisableRedis removes the drop-in and the container. The plugin stays installed.
func (s *Service) DisableRedis(ctx context.Context, id int64) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	// Best effort: the site must get rid of the cache even if WP-CLI fails.
	_, _ = s.wp(ctx, site, "", "redis", "disable")
	for _, name := range []string{"WP_REDIS_HOST", "WP_REDIS_PREFIX"} {
		_ = s.quietWP(ctx, site, "config", "delete", name)
	}
	if err := s.run(ctx, "rm", "-f", site.redisContainer()); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such") {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET redis = 0 WHERE id = ?", id)
	return err
}
