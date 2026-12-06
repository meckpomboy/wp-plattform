package sites

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

// Everything WP-CLI returns comes from the site and is therefore untrusted.

const wpTimeout = 45 * time.Second

var (
	extensionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	roleRe      = regexp.MustCompile(`^[a-z0-9_-]{1,60}$`)
)

// Extension is an installed plugin or theme.
type Extension struct {
	Name          string    `json:"name"`
	Status        string    `json:"status"`
	Update        looseText `json:"update"`
	Version       string    `json:"version"`
	UpdateVersion string    `json:"update_version"`
}

// looseText accepts any JSON value: for must-use plugins WP-CLI writes false
// where it otherwise writes a text.
type looseText string

func (t *looseText) UnmarshalJSON(data []byte) error {
	var s string
	if json.Unmarshal(data, &s) == nil {
		*t = looseText(s)
	}
	return nil
}

// HasUpdate reports whether a newer version is offered.
func (e Extension) HasUpdate() bool { return e.Update == "available" }

// Software is what is installed on a site.
type Software struct {
	Core       string
	CoreUpdate string // empty if up to date
	MinorAuto  bool
	Plugins    []Extension
	Themes     []Extension
}

// cliMemory lifts the 128 MB PHP limit of the image, which WooCommerce and a few
// more plugins exceed on the command line. The container limit still applies.
const cliMemory = "--exec=ini_set('memory_limit','512M');"

// wp runs WP-CLI in the site container as www-data.
func (s *Service) wp(ctx context.Context, site Site, stdin string, args ...string) (string, error) {
	return s.Docker.Run(ctx, docker.Cmd{
		Args:    append(append([]string{"exec", "-i", "-u", "www-data", site.container(), "wp"}, args...), cliMemory),
		Stdin:   stdin,
		Timeout: 10 * time.Minute,
	})
}

// wpJSON decodes the JSON list of a WP-CLI command.
func (s *Service) wpJSON(ctx context.Context, site Site, v any, args ...string) error {
	out, err := s.wp(ctx, site, "", append(args, "--format=json")...)
	if err != nil {
		return err
	}
	return decodeList(out, v)
}

// decodeList finds the first JSON list in the output. Plugins and PHP notices
// may print text before or after it, even on the same line.
func decodeList(out string, v any) error {
	for i := 0; i < len(out); i++ {
		if out[i] != '[' {
			continue
		}
		var raw json.RawMessage
		if json.NewDecoder(strings.NewReader(out[i:])).Decode(&raw) == nil && json.Unmarshal(raw, v) == nil {
			return nil
		}
	}
	return fmt.Errorf("WP-CLI lieferte keine lesbare Antwort: %q", tail(out))
}

// extensions lists plugins or themes without loading them: a plugin that breaks
// WP-CLI must not hide the list that is needed to deal with it.
func (s *Service) extensions(ctx context.Context, site Site, kind string) ([]Extension, error) {
	var all []Extension
	err := s.wpJSON(ctx, site, &all, kind, "list", "--fields=name,status,update,version,update_version", "--skip-plugins", "--skip-themes")
	// Drop-ins, must-use entries and odd names cannot be managed.
	return slices.DeleteFunc(all, func(e Extension) bool {
		return !extensionRe.MatchString(e.Name) || e.Status == "dropin" || e.Status == "must-use"
	}), err
}

// Software reads versions and available updates of a site.
func (s *Service) Software(ctx context.Context, site Site) (Software, error) {
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	var sw Software
	out, err := s.wp(ctx, site, "", "core", "version", "--skip-plugins", "--skip-themes")
	if err != nil {
		return sw, err
	}
	sw.Core = strings.TrimSpace(out)
	var core []struct {
		Version string `json:"version"`
	}
	// Without an update WP-CLI prints a success message instead of a list.
	if err := s.wpJSON(ctx, site, &core, "core", "check-update", "--skip-plugins", "--skip-themes"); err == nil && len(core) > 0 {
		sw.CoreUpdate = core[0].Version
	}
	if sw.Plugins, err = s.extensions(ctx, site, "plugin"); err != nil {
		return sw, err
	}
	if sw.Themes, err = s.extensions(ctx, site, "theme"); err != nil {
		return sw, err
	}
	// Without the constant WordPress installs minor releases automatically.
	value, err := s.wp(ctx, site, "", "config", "get", "WP_AUTO_UPDATE_CORE", "--skip-plugins", "--skip-themes")
	value = strings.TrimSpace(value)
	sw.MinorAuto = err != nil || value != "" && value != "false"
	return sw, nil
}

func (s *Service) idle(ctx context.Context, id int64) (Site, error) {
	site, err := s.Get(ctx, id)
	if err != nil {
		return site, err
	}
	busy, err := s.Busy(ctx, site)
	if err != nil {
		return site, err
	}
	if busy || site.Status != Active {
		return site, ErrBusy
	}
	return site, nil
}

// Toggle activates or deactivates right away; action is a fixed command pair.
func (s *Service) Toggle(ctx context.Context, id int64, kind, action, name string) error {
	allowed := kind == "plugin" && (action == "activate" || action == "deactivate") || kind == "theme" && action == "activate"
	if !allowed || !extensionRe.MatchString(name) {
		return InputError("Unbekannte Aktion.")
	}
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	_, err = s.wp(ctx, site, "", kind, action, name)
	return err
}

// SetMinorUpdates switches automatic minor releases of WordPress.
func (s *Service) SetMinorUpdates(ctx context.Context, id int64, on bool) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	args := []string{"config", "set", "WP_AUTO_UPDATE_CORE", "false", "--raw"}
	if on {
		args = []string{"config", "set", "WP_AUTO_UPDATE_CORE", "minor"}
	}
	_, err = s.wp(ctx, site, "", append(args, "--skip-plugins", "--skip-themes")...)
	return err
}

// User is a WordPress account. The panel does not store them.
type User struct {
	ID    json.Number `json:"ID"`
	Login string      `json:"user_login"`
	Email string      `json:"user_email"`
	Roles string      `json:"roles"`
}

// IsAdmin reports whether the user has the administrator role.
func (u User) IsAdmin() bool { return slices.Contains(strings.Split(u.Roles, ","), "administrator") }

// Role is a role known to the site.
type Role struct {
	Name string `json:"name"`
	Slug string `json:"role"`
}

// Users lists accounts and roles of a site.
func (s *Service) Users(ctx context.Context, site Site) ([]User, []Role, error) {
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	var users []User
	if err := s.wpJSON(ctx, site, &users, "user", "list", "--fields=ID,user_login,user_email,roles", "--skip-plugins", "--skip-themes"); err != nil {
		return nil, nil, err
	}
	var roles []Role
	if err := s.wpJSON(ctx, site, &roles, "role", "list", "--fields=name,role", "--skip-plugins", "--skip-themes"); err != nil {
		return nil, nil, err
	}
	roles = slices.DeleteFunc(roles, func(r Role) bool { return !roleRe.MatchString(r.Slug) })
	return users, roles, nil
}

// UserChange is one action on a WordPress account.
type UserChange struct {
	Action   string // create, role, password, delete
	ID       string
	Login    string // create
	Email    string // create
	Role     string // create, role
	Reassign string // delete: who gets the content
}

// CheckUser validates a change against the current accounts before anything happens.
func CheckUser(c UserChange, users []User, roles []Role) error {
	known := func(id string) (User, bool) {
		i := slices.IndexFunc(users, func(u User) bool { return u.ID.String() == id })
		if i < 0 {
			return User{}, false
		}
		return users[i], true
	}
	roleOK := slices.ContainsFunc(roles, func(r Role) bool { return r.Slug == c.Role })
	admins := 0
	for _, u := range users {
		if u.IsAdmin() {
			admins++
		}
	}
	if c.Action == "create" {
		if !userRe.MatchString(c.Login) {
			return InputError("Login: 1 bis 60 Zeichen aus Buchstaben, Ziffern, Punkt, Binde- und Unterstrich.")
		}
		a, err := mail.ParseAddress(c.Email)
		if err != nil || a.Address != c.Email || strings.HasPrefix(c.Email, "-") || len(c.Email) > 100 {
			return InputError("Bitte eine gültige E-Mail-Adresse eingeben.")
		}
		if !roleOK {
			return InputError("Unbekannte Rolle.")
		}
		return nil
	}
	user, ok := known(c.ID)
	if _, err := strconv.ParseUint(c.ID, 10, 63); err != nil || !ok {
		return InputError("Diesen Benutzer gibt es nicht mehr.")
	}
	lastAdmin := user.IsAdmin() && admins == 1
	switch c.Action {
	case "password":
	case "role":
		if !roleOK {
			return InputError("Unbekannte Rolle.")
		}
		if lastAdmin && c.Role != "administrator" {
			return InputError("Der letzte Administrator kann nicht herabgestuft werden.")
		}
	case "delete":
		if lastAdmin {
			return InputError("Der letzte Administrator kann nicht gelöscht werden.")
		}
		if _, ok := known(c.Reassign); !ok || c.Reassign == c.ID {
			return InputError("Bitte wählen, wer die Inhalte übernimmt.")
		}
	default:
		return InputError("Unbekannte Aktion.")
	}
	return nil
}

// ChangeUser runs a checked change. It returns the new password, if one was set.
// It runs in the request, so no password ever reaches a job or its log.
func (s *Service) ChangeUser(ctx context.Context, id int64, c UserChange) (string, error) {
	site, err := s.idle(ctx, id)
	if err != nil {
		return "", err
	}
	users, roles, err := s.Users(ctx, site)
	if err != nil {
		return "", err
	}
	if err := CheckUser(c, users, roles); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	password, stdin := "", ""
	var args []string
	switch c.Action {
	case "create":
		password = rand.Text()
		args = []string{"user", "create", c.Login, c.Email, "--role=" + c.Role, "--prompt=user_pass"}
	case "password":
		password = rand.Text()
		args = []string{"user", "update", c.ID, "--skip-email", "--prompt=user_pass"}
	case "role":
		args = []string{"user", "set-role", c.ID, c.Role}
	case "delete":
		args = []string{"user", "delete", c.ID, "--reassign=" + c.Reassign, "--yes"}
	}
	if password != "" {
		stdin = password + "\n"
	}
	if _, err := s.wp(ctx, site, stdin, args...); err != nil {
		if password != "" {
			err = errors.New(strings.ReplaceAll(err.Error(), password, "***"))
		}
		return "", fmt.Errorf("WordPress hat die Änderung abgelehnt: %w", err)
	}
	return password, nil
}
