// Package mariadb manages site databases through "docker exec" in the MariaDB container.
package mariadb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	env, err := c.rootEnv()
	if err != nil {
		return "", err
	}
	return c.Docker.Run(ctx, docker.Cmd{
		Args:  []string{"exec", "-i", "-e", "MYSQL_PWD", Container, "mariadb", "--batch", "--skip-column-names", "-uroot"},
		Env:   env,
		Stdin: sql,
	})
}

// rootEnv hands the root password to "docker exec -e MYSQL_PWD" through the environment.
func (c Client) rootEnv() ([]string, error) {
	var root []byte
	if c.PasswordFile != "" {
		var err error
		if root, err = os.ReadFile(c.PasswordFile); err != nil {
			return nil, fmt.Errorf("read MariaDB root password: %w", err)
		}
	}
	return []string{"MYSQL_PWD=" + strings.TrimRight(string(root), "\r\n")}, nil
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

// Size returns the bytes used by tables and indexes.
func (c Client) Size(ctx context.Context, db string) (int64, error) {
	if err := check(db); err != nil {
		return 0, err
	}
	out, err := c.query(ctx, fmt.Sprintf(
		"SELECT coalesce(sum(data_length + index_length), 0) FROM information_schema.tables WHERE table_schema='%s';\n", db))
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(out), 10, 64)
}

// Dump writes a consistent SQL dump of the database.
func (c Client) Dump(ctx context.Context, db string, w io.Writer) error {
	if err := check(db); err != nil {
		return err
	}
	env, err := c.rootEnv()
	if err != nil {
		return err
	}
	_, err = c.Docker.Run(ctx, docker.Cmd{
		Args:   []string{"exec", "-e", "MYSQL_PWD", Container, "mariadb-dump", "--single-transaction", "--routines", "--triggers", "-uroot", db},
		Env:    env,
		Output: w, Timeout: 30 * time.Minute,
	})
	return err
}

// Empty recreates the database. The grants of the site user stay.
func (c Client) Empty(ctx context.Context, db string) error {
	if err := check(db); err != nil {
		return err
	}
	_, err := c.query(ctx, fmt.Sprintf("DROP DATABASE IF EXISTS `%s`;\nCREATE DATABASE `%s` CHARACTER SET utf8mb4;\n", db, db))
	return err
}

// Import loads a dump as the site user. --sandbox disables client commands in the dump.
func (c Client) Import(ctx context.Context, db, user, password string, dump io.Reader) error {
	if err := check(db, user); err != nil {
		return err
	}
	_, err := c.Docker.Run(ctx, docker.Cmd{
		Args:  []string{"exec", "-i", "-e", "MYSQL_PWD", Container, "mariadb", "--sandbox", "-u" + user, db},
		Env:   []string{"MYSQL_PWD=" + password},
		Input: dump, Timeout: time.Hour,
	})
	return err
}
