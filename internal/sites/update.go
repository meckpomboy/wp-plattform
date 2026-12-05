package sites

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

// UpdateJob changes installed software after a backup.
const UpdateJob = "site-update"

// PreUpdate is the backup kind made before such a change.
const PreUpdate = "pre-update"

// Update queues "core", "plugin", "theme", "plugin-delete" or "theme-delete".
// For updates an empty name means all.
func (s *Service) Update(ctx context.Context, id int64, action, name string) (int64, error) {
	valid := slices.Contains([]string{"core", "plugin", "theme", "plugin-delete", "theme-delete"}, action)
	needsName := strings.HasSuffix(action, "-delete")
	if !valid || needsName && name == "" || name != "" && !extensionRe.MatchString(name) {
		return 0, InputError("Unbekannte Aktion.")
	}
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	if _, err := s.idle(ctx, id); err != nil {
		return 0, err
	}
	return s.queueFor(ctx, UpdateJob, params{Site: id, Action: action, Name: name})
}

func (s *Service) update(ctx context.Context, r *jobs.Run, site Site, p params) error {
	b, err := s.backupStep(ctx, r, site, PreUpdate)
	if err != nil {
		return err // no change without a backup
	}
	kind, remove := strings.CutSuffix(p.Action, "-delete")
	title := "Aktualisieren: " + p.Name
	var commands [][]string
	var steps func(context.Context) error
	switch {
	case p.Action == "batch":
		own, err := s.ownPackages(ctx)
		if err != nil {
			return err
		}
		title = "Aktualisieren: " + strings.ReplaceAll(strings.Join(p.Items, ", "), "|", " ")
		steps = func(ctx context.Context) error {
			for _, key := range p.Items {
				if err := s.updateItem(ctx, site, key, own); err != nil {
					return fmt.Errorf("%s: %w", key, err)
				}
			}
			return nil
		}
	case p.Action == "install":
		pkg, err := s.Package(ctx, p.Package)
		if err != nil {
			return err
		}
		title = "Installieren: " + pkg.Slug
		steps = func(ctx context.Context) error {
			if _, err := s.installPackage(ctx, site, pkg, p.Activate); err != nil {
				return err
			}
			wanted := TemplatePackage{Activate: p.Activate}
			wanted.Package = pkg
			return s.verifyPackage(ctx, site, wanted)
		}
	case remove:
		title = "Löschen: " + p.Name
		commands = [][]string{{kind, "delete", p.Name}}
	case kind == "core":
		title = "WordPress aktualisieren"
		commands = [][]string{{"core", "update"}, {"core", "update-db"}}
	case p.Name == "":
		title = "Alle Updates: " + kind
		commands = [][]string{{kind, "update", "--all"}}
	default:
		commands = [][]string{{kind, "update", p.Name}}
	}
	err = r.Step(ctx, title, 15*time.Minute, func(ctx context.Context) error {
		if steps != nil {
			return steps(ctx)
		}
		for _, args := range commands {
			if _, err := s.wp(ctx, site, "", args...); err != nil {
				return err
			}
		}
		return nil
	})
	// Check even after a failed command: it may have left the site half updated.
	check := r.Step(ctx, "Startseite und Anmeldung prüfen", time.Minute, func(ctx context.Context) error {
		return s.CheckSite(ctx, site.Domain, site.Port)
	})
	warning := int64(0)
	if check != nil {
		warning = b.ID
		r.Note("Die Site antwortet nach der Änderung nicht richtig. Auf der Seite der Site lässt sich der Stand vor dem Update wiederherstellen.")
	}
	_, dbErr := s.db.ExecContext(context.WithoutCancel(ctx), "UPDATE sites SET update_backup = ? WHERE id = ?", warning, site.ID)
	// Keep the page "Updates" current; a failure here is not an error of the update.
	if fresh := s.refresh(context.WithoutCancel(ctx), site); fresh != nil {
		r.Note("Der Stand der Site konnte nicht neu gelesen werden.")
	}
	if err := errors.Join(err, check, dbErr); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}
