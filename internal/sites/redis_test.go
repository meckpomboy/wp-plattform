package sites

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

func TestRedis(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	ctx := context.Background()
	if err := s.EnableRedis(ctx, 1); err != nil {
		t.Fatal(err)
	}
	site, err := s.Get(ctx, 1)
	if err != nil || !site.Redis {
		t.Fatal("redis flag not set", err)
	}
	calls := r.args()
	for _, want := range []string{
		"run -d --pull never --name redis-shop-example-com --network net-shop-example-com --network-alias redis",
		"--cap-drop ALL " + redisImage,
		"plugin install redis-cache",
		"config set WP_REDIS_HOST redis",
		"redis enable",
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("missing %q in\n%s", want, calls)
		}
	}
	for _, c := range r.calls {
		if strings.Contains(strings.Join(c.Args, " "), "--name redis-") && (slices.Contains(c.Args, "-p") || slices.Contains(c.Args, "--publish")) {
			t.Fatal("redis must not publish a port")
		}
	}
	if err := s.DisableRedis(ctx, 1); err != nil {
		t.Fatal(err)
	}
	site, _ = s.Get(ctx, 1)
	if site.Redis || !strings.Contains(r.args(), "rm -f redis-shop-example-com") {
		t.Fatal("redis not removed")
	}
}

func TestRedisRollback(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	r.failOn = "redis enable"
	if err := s.EnableRedis(context.Background(), 1); err == nil {
		t.Fatal("expected an error")
	}
	site, _ := s.Get(context.Background(), 1)
	if site.Redis || !strings.Contains(r.args(), "rm -f redis-shop-example-com") {
		t.Fatal("failed enable must remove the container and leave the flag off")
	}
}
