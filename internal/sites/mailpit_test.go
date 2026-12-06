package sites

import (
	"context"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

func TestMailpit(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	ctx := context.Background()
	if err := s.SetMailpit(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if site, _ := s.Get(ctx, 1); !site.Mailpit {
		t.Fatal("flag not set")
	}
	if !strings.Contains(r.args(), "network connect --alias mailpit net-shop-example-com mailpit") {
		t.Fatal("not connected:\n" + r.args())
	}
	if err := s.SetMailpit(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if site, _ := s.Get(ctx, 1); site.Mailpit || !strings.Contains(r.args(), "network disconnect -f net-shop-example-com mailpit") {
		t.Fatal("not disconnected")
	}
}
