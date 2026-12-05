// Package backup is a thin wrapper around the restic CLI.
package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var idRe = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// Runner executes restic with the given arguments and returns standard output.
type Runner interface {
	Run(ctx context.Context, args ...string) (string, error)
}

// CLI runs the real restic binary. The password is read by restic from PasswordFile.
type CLI struct {
	Repository   string
	PasswordFile string
	CacheDir     string
}

// Run executes one restic command. The caller sets the deadline.
func (c CLI) Run(ctx context.Context, args ...string) (string, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Hour)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "restic", append([]string{"--cache-dir", c.CacheDir}, args...)...)
	cmd.Env = append(os.Environ(), "RESTIC_REPOSITORY="+c.Repository, "RESTIC_PASSWORD_FILE="+c.PasswordFile)
	cmd.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		return stdout.String(), fmt.Errorf("restic %s: %w: %s", args[0], err, msg)
	}
	return stdout.String(), nil
}

// Fake pretends that every command works; used in development mode.
type Fake struct{}

// Run returns a made up result for backup and snapshots.
func (Fake) Run(_ context.Context, args ...string) (string, error) {
	switch args[0] {
	case "backup":
		return `{"message_type":"summary","snapshot_id":"0000000000000000","total_bytes_processed":1048576}`, nil
	case "snapshots":
		return "[]", nil
	}
	return "", nil
}

// Result describes a new snapshot.
type Result struct {
	ID    string `json:"snapshot_id"`
	Bytes int64  `json:"total_bytes_processed"`
}

// Create backs up the paths with the tags.
func Create(ctx context.Context, r Runner, tags []string, paths ...string) (Result, error) {
	// unlock only removes stale locks, for example after a reboot during a backup
	if _, err := r.Run(ctx, "unlock"); err != nil {
		return Result{}, err
	}
	args := []string{"backup", "--json", "--quiet", "--tag", strings.Join(tags, ",")}
	out, err := r.Run(ctx, append(append(args, "--"), paths...)...)
	if err != nil {
		return Result{}, err
	}
	for line := range strings.Lines(out) {
		var msg struct {
			Type string `json:"message_type"`
			Result
		}
		if json.Unmarshal([]byte(line), &msg) == nil && msg.Type == "summary" && idRe.MatchString(msg.ID) {
			return msg.Result, nil
		}
	}
	return Result{}, errors.New("restic did not report a snapshot")
}

// Snapshot is one entry of the repository.
type Snapshot struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Tags  []string  `json:"tags"`
	Paths []string  `json:"paths"`
}

// List returns all snapshots, or only the one with the given id.
func List(ctx context.Context, r Runner, id ...string) ([]Snapshot, error) {
	args := []string{"snapshots", "--json"}
	for _, i := range id {
		if !idRe.MatchString(i) {
			return nil, errors.New("invalid snapshot id")
		}
		args = append(args, i)
	}
	out, err := r.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	var all []Snapshot
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, fmt.Errorf("read restic snapshots: %w", err)
	}
	return all, nil
}

// Restore writes the snapshot below target.
func Restore(ctx context.Context, r Runner, id, target string) error {
	if !idRe.MatchString(id) {
		return errors.New("invalid snapshot id")
	}
	_, err := r.Run(ctx, "restore", id, "--target", target)
	return err
}

// Retain applies the retention rules and frees unused data: daily snapshots are
// kept for the given days, weeks and months, all other kinds 30 days.
func Retain(ctx context.Context, r Runner, days, weeks, months int) error {
	for _, args := range [][]string{
		{"forget", "--tag", "kind:daily", "--group-by", "host,tags", "--keep-daily", strconv.Itoa(days), "--keep-weekly", strconv.Itoa(weeks), "--keep-monthly", strconv.Itoa(months)},
		{"forget", "--tag", "kind:manual", "--tag", "kind:pre-restore", "--tag", "kind:pre-update", "--tag", "kind:pre-push",
			"--tag", "kind:final", "--group-by", "host,tags", "--keep-within", "30d"},
		{"prune"},
	} {
		if _, err := r.Run(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

// Forget removes single snapshots.
func Forget(ctx context.Context, r Runner, ids []string) error {
	for _, id := range ids {
		if !idRe.MatchString(id) {
			return errors.New("invalid snapshot id")
		}
	}
	_, err := r.Run(ctx, append([]string{"forget"}, ids...)...)
	return err
}
