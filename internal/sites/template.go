package sites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
)

// Locales and Timezones are the choices of the template form.
var (
	Locales   = []string{"de_DE", "de_AT", "de_CH", "en_US"}
	Timezones = []string{"Europe/Berlin", "Europe/Vienna", "Europe/Zurich", "UTC"}

	permalinkRe = regexp.MustCompile(`^(/|(/(%(year|monthnum|day|post_id|postname|category|author)%|[a-z0-9-]+))+/?)$`)
)

// Template describes how a new site is set up.
type Template struct {
	ID                         int64
	Name                       string
	Locale, Timezone           string
	Permalink                  string
	RemoveSamples, WooCommerce bool
	NoFileEdit, SystemCron     bool
	Commands                   string // one WP-CLI command per line, without "wp"
	Packages                   []TemplatePackage
}

// TemplatePackage is one package of a template, in installation order.
type TemplatePackage struct {
	packages.Package
	Activate bool
	Position int
}

const templateColumns = "id, name, locale, timezone, permalink, remove_samples, woocommerce, no_file_edit, system_cron, extra_wpcli"

// Templates returns all templates without their packages.
func (s *Service) Templates(ctx context.Context) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+templateColumns+" FROM templates ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Template
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	return all, rows.Err()
}

func scanTemplate(row interface{ Scan(...any) error }) (Template, error) {
	var t Template
	err := row.Scan(&t.ID, &t.Name, &t.Locale, &t.Timezone, &t.Permalink, &t.RemoveSamples, &t.WooCommerce,
		&t.NoFileEdit, &t.SystemCron, &t.Commands)
	return t, err
}

// Template returns one template with its packages.
func (s *Service) Template(ctx context.Context, id int64) (Template, error) {
	t, err := scanTemplate(s.db.QueryRowContext(ctx, "SELECT "+templateColumns+" FROM templates WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT p.id, p.kind, p.source, p.slug, p.name, tp.activate, tp.position FROM template_packages tp
		 JOIN packages p ON p.id = tp.package_id WHERE tp.template_id = ? ORDER BY tp.position, p.slug`, id)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var p TemplatePackage
		if err := rows.Scan(&p.ID, &p.Kind, &p.Source, &p.Slug, &p.Name, &p.Activate, &p.Position); err != nil {
			return t, err
		}
		t.Packages = append(t.Packages, p)
	}
	return t, rows.Err()
}

// DeleteTemplate removes a template. Sites made from it keep working: the
// template only matters while a site is being created.
func (s *Service) DeleteTemplate(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_packages WHERE template_id = ?", id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM templates WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrNotFound)
	}
	return tx.Commit()
}

// SaveTemplate validates and stores a template; id 0 creates a new one.
func (s *Service) SaveTemplate(ctx context.Context, t Template) (int64, error) {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > 60 || strings.ContainsFunc(t.Name, unicode.IsControl) {
		return 0, InputError("Der Name braucht 1 bis 60 Zeichen.")
	}
	if !slices.Contains(Locales, t.Locale) || !slices.Contains(Timezones, t.Timezone) {
		return 0, InputError("Unbekannte Sprache oder Zeitzone.")
	}
	if len(t.Permalink) > 100 || !permalinkRe.MatchString(t.Permalink) {
		return 0, InputError("Permalinks zum Beispiel als /%postname%/ angeben.")
	}
	if _, err := parseCommands(t.Commands); err != nil {
		return 0, err
	}
	activeThemes := 0
	for _, p := range t.Packages {
		var kind string
		if err := s.db.QueryRowContext(ctx, "SELECT kind FROM packages WHERE id = ?", p.ID).Scan(&kind); err != nil {
			return 0, InputError("Ein Paket gibt es nicht mehr.")
		}
		if kind == packages.Theme && p.Activate {
			activeThemes++
		}
	}
	if activeThemes > 1 {
		return 0, InputError("Höchstens ein Theme kann aktiv sein.")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	args := []any{t.Name, t.Locale, t.Timezone, t.Permalink, t.RemoveSamples, t.WooCommerce, t.NoFileEdit, t.SystemCron, t.Commands}
	var other int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM templates WHERE name = ? AND id != ?", t.Name, t.ID).Scan(&other); err != nil {
		return 0, err
	}
	if other > 0 {
		return 0, InputError("Eine Vorlage mit diesem Namen gibt es schon.")
	}
	if t.ID == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO templates (name, locale, timezone, permalink, remove_samples, woocommerce,
			no_file_edit, system_cron, extra_wpcli) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		if err != nil {
			return 0, err
		}
		if t.ID, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE templates SET name = ?, locale = ?, timezone = ?, permalink = ?,
		remove_samples = ?, woocommerce = ?, no_file_edit = ?, system_cron = ?, extra_wpcli = ? WHERE id = ?`,
		append(args, t.ID)...); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_packages WHERE template_id = ?", t.ID); err != nil {
		return 0, err
	}
	for _, p := range t.Packages {
		if _, err := tx.ExecContext(ctx, "INSERT INTO template_packages (template_id, package_id, activate, position) VALUES (?, ?, ?, ?)",
			t.ID, p.ID, p.Activate, p.Position); err != nil {
			return 0, err
		}
	}
	return t.ID, tx.Commit()
}

// splitCommand splits a line into arguments. Only quotes are understood: there
// is no shell, so no variables, pipes or redirects.
func splitCommand(line string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote rune
	started := false
	for _, c := range line {
		switch {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(c)
		case c == '"' || c == '\'':
			quote, started = c, true
		case c == ' ' || c == '\t':
			if started {
				args, started = append(args, word.String()), false
				word.Reset()
			}
		default:
			word.WriteRune(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, InputError("Ein Anführungszeichen fehlt: " + line)
	}
	if started {
		args = append(args, word.String())
	}
	return args, nil
}

// parseCommands splits the extra commands of a template and rejects options that
// leave the site. This prevents mistakes; the boundary is the container.
func parseCommands(text string) ([][]string, error) {
	if len(text) > 8<<10 {
		return nil, InputError("Die zusätzlichen Befehle sind zu lang.")
	}
	var all [][]string
	for line := range strings.Lines(text) {
		args, err := splitCommand(strings.TrimRight(line, "\r\n"))
		if err != nil {
			return nil, err
		}
		if len(args) == 0 {
			continue
		}
		if args[0] == "wp" || strings.HasPrefix(args[0], "-") {
			return nil, InputError("Befehle ohne führendes „wp“ schreiben, zum Beispiel: rewrite flush")
		}
		for _, a := range args {
			name, _, _ := strings.Cut(a, "=")
			if slices.Contains([]string{"--allow-root", "--ssh", "--http", "--path", "--require", "--exec"}, name) ||
				strings.ContainsFunc(a, unicode.IsControl) {
				return nil, InputError("Nicht erlaubt: " + name)
			}
		}
		all = append(all, args)
	}
	return all, nil
}

// applyTemplate sets up a freshly installed site. Any error rolls the site back.
func (s *Service) applyTemplate(ctx context.Context, r *jobs.Run, site Site) error {
	if site.TemplateID == 0 {
		return nil
	}
	t, err := s.Template(ctx, site.TemplateID)
	if err != nil {
		return err
	}
	commands, err := parseCommands(t.Commands)
	if err != nil {
		return err
	}
	wp := func(args ...string) error {
		_, err := s.wp(ctx, site, "", args...)
		if err != nil {
			return fmt.Errorf("wp %s %s: %w", args[0], args[min(1, len(args)-1)], err)
		}
		return nil
	}
	optional := func(args ...string) {
		if err := wp(args...); err != nil {
			log.Printf("site %s: %v", site.Slug, err)
		}
	}
	if t.Locale != "en_US" {
		if err := wp("language", "core", "install", t.Locale, "--activate"); err != nil {
			return err
		}
	}
	if err := wp("option", "update", "timezone_string", t.Timezone); err != nil {
		return err
	}
	if err := wp("rewrite", "structure", t.Permalink); err != nil {
		return err
	}
	if t.RemoveSamples {
		// Sample content and bundled plugins differ between releases.
		optional("post", "delete", "1", "2", "3", "--force")
		optional("plugin", "delete", "akismet", "hello")
	}
	wanted := t.Packages
	if t.WooCommerce && !slices.ContainsFunc(wanted, func(p TemplatePackage) bool {
		return p.Kind == packages.Plugin && p.Slug == "woocommerce"
	}) {
		// First, because other packages often depend on it.
		woo := TemplatePackage{Activate: true}
		woo.Kind, woo.Source, woo.Slug = packages.Plugin, packages.WPOrg, "woocommerce"
		wanted = append([]TemplatePackage{woo}, wanted...)
	}
	for _, p := range wanted {
		output, err := s.installPackage(ctx, site, p.Package, p.Activate)
		if err != nil {
			return fmt.Errorf("Paket %s: %w. WP-CLI meldete: %s", p.Slug, err, tail(output))
		}
		if err := s.verifyPackage(ctx, site, p); err != nil {
			return fmt.Errorf("%w. WP-CLI meldete: %s", err, tail(output))
		}
		r.Note("Paket installiert: " + p.Slug)
	}
	if t.Locale != "en_US" {
		optional("language", "plugin", "install", "--all", t.Locale)
		optional("language", "theme", "install", "--all", t.Locale)
	}
	if t.NoFileEdit {
		if err := wp("config", "set", "DISALLOW_FILE_EDIT", "true", "--raw"); err != nil {
			return err
		}
	}
	if t.SystemCron {
		if err := wp("config", "set", "DISABLE_WP_CRON", "true", "--raw"); err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, "UPDATE sites SET system_cron = 1 WHERE id = ?", site.ID); err != nil {
			return err
		}
	}
	for _, args := range commands {
		one, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, err := s.wp(one, site, "", args...)
		cancel()
		if err != nil {
			return fmt.Errorf("wp %s: %w", strings.Join(args, " "), err)
		}
	}
	for _, p := range wanted {
		if err := s.verifyPackage(ctx, site, p); err != nil {
			return fmt.Errorf("nach Anwenden der Vorlage: %w", err)
		}
	}
	return nil
}

// verifyPackage asks WordPress whether the package is there: "wp ... install
// --activate" can report success although the activation failed.
func (s *Service) verifyPackage(ctx context.Context, site Site, p TemplatePackage) error {
	installed, err := s.extensions(ctx, site, p.Kind, "--skip-plugins", "--skip-themes")
	if err != nil {
		return err
	}
	i := slices.IndexFunc(installed, func(e Extension) bool { return e.Name == p.Slug })
	switch {
	case i < 0:
		return fmt.Errorf("%s wurde nicht installiert", p.Slug)
	case p.Activate && installed[i].Status != "active" && installed[i].Status != "parent":
		return fmt.Errorf("%s ist installiert, lässt sich aber nicht aktivieren", p.Slug)
	}
	return nil
}

// tail keeps the end of a command output for an error message.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 600 {
		s = strings.ToValidUTF8(s[len(s)-600:], "")
	}
	return s
}

// installPackage installs a library package. An own ZIP is streamed into the
// container, so the file stays readable for root only on the host.
func (s *Service) installPackage(ctx context.Context, site Site, p packages.Package, activate bool) (string, error) {
	source := p.Slug
	if p.Source == packages.Zip {
		file, err := s.Library.Latest(ctx, p.ID)
		if err != nil {
			return "", err
		}
		f, err := packages.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		source = "/tmp/wpp-" + p.Slug + ".zip"
		if _, err := s.Docker.Run(ctx, docker.Cmd{
			Args:  []string{"exec", "-i", "-u", "www-data", site.container(), "tee", source},
			Input: f, Output: io.Discard, Timeout: 5 * time.Minute,
		}); err != nil {
			return "", err
		}
		defer s.run(context.WithoutCancel(ctx), "exec", "-u", "www-data", site.container(), "rm", "-f", source)
	}
	// Installing needs no plugin code. With it loaded, a plugin can end WP-CLI
	// without output and without an error code, and nothing gets installed.
	output, err := s.wp(ctx, site, "", p.Kind, "install", source, "--force", "--skip-plugins", "--skip-themes")
	if err != nil || !activate {
		return output, err
	}
	// Activation needs the other plugins (dependencies). The first load after
	// activating another plugin may end early, so try again.
	wanted := TemplatePackage{Package: p, Activate: true}
	for attempt := 1; ; attempt++ {
		out, err := s.wp(ctx, site, "", p.Kind, "activate", p.Slug)
		output += out
		if err == nil {
			err = s.verifyPackage(ctx, site, wanted)
		}
		if err == nil || attempt == activateAttempts {
			return output, err
		}
	}
}

const activateAttempts = 3

// RunCron runs due WordPress events every five minutes, one site after another.
// Sites with a pending job are skipped.
func (s *Service) RunCron(ctx context.Context) {
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		all, err := s.List(ctx)
		if err != nil {
			log.Printf("cron: %v", err)
			continue
		}
		for _, site := range all {
			if !site.SystemCron || site.Status != Active {
				continue
			}
			if busy, err := s.Busy(ctx, site); err != nil || busy {
				continue
			}
			one, cancel := context.WithTimeout(ctx, 4*time.Minute)
			_, err := s.wp(one, site, "", "cron", "event", "run", "--due-now")
			cancel()
			if err != nil && ctx.Err() == nil {
				log.Printf("cron %s: %v", site.Slug, err)
			}
		}
	}
}

// TemplatesUsing names the templates that contain the package.
func (s *Service) TemplatesUsing(ctx context.Context, packageID int64) ([]Template, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+templateColumns+
		" FROM templates WHERE id IN (SELECT template_id FROM template_packages WHERE package_id = ?) ORDER BY name", packageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Template
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	return all, rows.Err()
}
