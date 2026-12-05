// Package mariadb manages site databases through "docker exec" in the MariaDB container.
package mariadb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

// Container is the name of the MariaDB container.
const Container = "mariadb"

var (
	nameRe     = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
	passwordRe = regexp.MustCompile(`^[0-9a-f]{32,128}$`)
)

// Client talks to MariaDB as root. PasswordFile holds the root password;
// it is empty in development mode.
type Client struct {
	Docker       docker.Runner
	PasswordFile string
}

// query sends SQL over stdin, so neither passwords nor statements appear in process arguments.
func (c Client) query(ctx context.Context, sql string) (string, error) {
	var root []byte
	if c.PasswordFile != "" {
		var err error
		if root, err = os.ReadFile(c.PasswordFile); err != nil {
			return "", fmt.Errorf("read MariaDB root password: %w", err)
		}
	}
	return c.Docker.Run(ctx, docker.Cmd{
		Args:  []string{"exec", "-i", "-e", "MYSQL_PWD", Container, "mariadb", "--batch", "--skip-column-names", "-uroot"},
		Env:   []string{"MYSQL_PWD=" + strings.TrimRight(string(root), "\r\n")},
		Stdin: sql,
	})
}

func check(names ...string) error {
	for _, n := range names {
		if !nameRe.MatchString(n) {
			return errors.New("invalid database or user name")
		}
	}
	return nil
}

// pattern escapes the wildcards of a database name inside GRANT.
func pattern(db string) string { return strings.ReplaceAll(db, "_", `\_`) }

// Exists reports whether the database or the user is already there.
func (c Client) Exists(ctx context.Context, db, user string) (bool, error) {
	if err := check(db, user); err != nil {
		return false, err
	}
	out, err := c.query(ctx, fmt.Sprintf(
		"SELECT (SELECT count(*) FROM information_schema.schemata WHERE schema_name='%s') + (SELECT count(*) FROM mysql.user WHERE user='%s');\n",
		db, user))
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "0", nil
}

// Create makes the database and a user that may only access it.
func (c Client) Create(ctx context.Context, db, user, password string) error {
	if err := check(db, user); err != nil {
		return err
	}
	if !passwordRe.MatchString(password) {
		return errors.New("invalid database password")
	}
	_, err := c.query(ctx, fmt.Sprintf(
		"CREATE DATABASE `%s` CHARACTER SET utf8mb4;\n"+
			"CREATE USER '%s'@'%%' IDENTIFIED BY '%s' WITH MAX_USER_CONNECTIONS 30;\n"+
			"GRANT ALL PRIVILEGES ON `%s`.* TO '%s'@'%%';\n",
		db, user, password, pattern(db), user))
	if err != nil {
		// The client may quote the statement, which contains the password.
		return errors.New(strings.ReplaceAll(err.Error(), password, "***"))
	}
	return nil
}

// Drop removes database and user; missing ones are fine.
func (c Client) Drop(ctx context.Context, db, user string) error {
	if err := check(db, user); err != nil {
		return err
	}
	_, err := c.query(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;\nDROP USER IF EXISTS '%s'@'%%';\n", db, user))
	return err
}
