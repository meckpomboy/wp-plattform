package sites

// FAQ bot: a must-use plugin that answers prepared questions in the browser.
// The panel only installs or removes the files; the owner of the site edits the
// questions in wp-admin. The questions are WordPress data and stay when the bot
// is switched off.

import (
	"context"
	"embed"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

//go:embed faqbot/wpp-faq-bot.php faqbot/faq-bot.js faqbot/faq-bot.css
var faqFiles embed.FS

const (
	muPlugins   = "/var/www/html/wp-content/mu-plugins"
	faqDir      = muPlugins + "/wpp-faq-bot"
	faqLoader   = muPlugins + "/wpp-faq-bot.php"
	faqFileMode = "faqbot/"
)

// FAQBotVersion is shown in the panel; keep it equal to WPPFAQ_VERSION in the plugin.
const FAQBotVersion = "1.1.0"

// faqTargets maps the embedded files to their place in the container.
var faqTargets = [][2]string{
	{"wpp-faq-bot.php", faqLoader},
	{"faq-bot.js", faqDir + "/faq-bot.js"},
	{"faq-bot.css", faqDir + "/faq-bot.css"},
}

// SetFAQBot installs (or updates) and removes the plugin files.
func (s *Service) SetFAQBot(ctx context.Context, id int64, on bool) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if on {
		if err := s.run(ctx, "exec", "-u", "www-data", site.container(), "mkdir", "-p", faqDir); err != nil {
			return err
		}
		for _, f := range faqTargets {
			body, err := faqFiles.ReadFile(faqFileMode + f[0])
			if err != nil {
				return err
			}
			if _, err := s.Docker.Run(ctx, docker.Cmd{
				Args:  []string{"exec", "-i", "-u", "www-data", site.container(), "tee", f[1]},
				Stdin: string(body),
			}); err != nil {
				return err
			}
		}
	} else if err := s.run(ctx, "exec", "-u", "www-data", site.container(), "rm", "-rf", faqDir, faqLoader); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET faqbot = ? WHERE id = ?", on, id)
	return err
}
