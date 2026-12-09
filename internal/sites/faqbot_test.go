package sites

import (
	"context"
	"strings"
	"testing"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

func TestFAQBot(t *testing.T) {
	r := &recorder{}
	s, job := runCreate(t, r)
	if job.Status != jobs.Done {
		t.Fatal(job.Log)
	}
	ctx := context.Background()
	if err := s.SetFAQBot(ctx, 1, true); err != nil {
		t.Fatal(err)
	}
	if site, _ := s.Get(ctx, 1); !site.FAQBot {
		t.Fatal("flag not set")
	}
	var written int
	for _, c := range r.calls {
		if len(c.Args) > 5 && c.Args[0] == "exec" && c.Args[len(c.Args)-2] == "tee" {
			written++
			if c.Stdin == "" {
				t.Fatal("empty file written to " + c.Args[len(c.Args)-1])
			}
		}
	}
	if written != 3 {
		t.Fatalf("wrote %d files, want 3\n%s", written, r.args())
	}
	if !strings.Contains(r.args(), "tee "+faqLoader) || !strings.Contains(r.args(), "tee "+faqDir+"/faq-bot.js") {
		t.Fatal("wrong targets:\n" + r.args())
	}
	if err := s.SetFAQBot(ctx, 1, false); err != nil {
		t.Fatal(err)
	}
	if site, _ := s.Get(ctx, 1); site.FAQBot || !strings.Contains(r.args(), "rm -rf "+faqDir+" "+faqLoader) {
		t.Fatal("not removed")
	}
}

func TestFAQBotFilesAreGuarded(t *testing.T) {
	php, err := faqFiles.ReadFile("faqbot/wpp-faq-bot.php")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(php), "defined('ABSPATH')") || !strings.Contains(string(php), "Version: "+FAQBotVersion) || !strings.Contains(string(php), "WPPFAQ_VERSION = '"+FAQBotVersion+"'") {
		t.Fatal("plugin header, guard or version out of line")
	}
}
