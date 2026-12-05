// Package docker is a thin wrapper around the docker CLI.
package docker

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	maxOutput      = 1 << 20
	defaultTimeout = 2 * time.Minute
)

// Cmd is one call of the docker CLI. Secrets belong in Env or Stdin, never in Args.
type Cmd struct {
	Args  []string
	Env   []string // added to the environment of the docker CLI
	Stdin string

	Input   io.Reader     // replaces Stdin for large data
	Output  io.Writer     // receives standard output without the size limit
	Timeout time.Duration // default 2 minutes

	WithStderr bool // return standard error too, for "docker logs"
}

// Runner executes docker commands. Tests and development mode use a fake.
type Runner interface {
	Run(ctx context.Context, c Cmd) (string, error)
}

// CLI runs the real docker binary.
type CLI struct{}

// Run returns standard output. The error carries a shortened standard error.
func (CLI) Run(ctx context.Context, c Cmd) (string, error) {
	timeout := c.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", c.Args...)
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin = strings.NewReader(c.Stdin)
	if c.Input != nil {
		cmd.Stdin = c.Input
	}
	cmd.WaitDelay = 5 * time.Second
	var stdout, stderr limited
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.Output != nil {
		cmd.Stdout = c.Output
	}
	if c.WithStderr {
		cmd.Stderr = cmd.Stdout // the same writer, so exec serializes the writes
	}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.buf.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		// Only the subcommand is named, arguments may contain user data.
		return stdout.buf.String(), fmt.Errorf("docker %s: %w: %s", c.Args[0], err, msg)
	}
	return stdout.buf.String(), nil
}

// limited keeps the first maxOutput bytes and silently drops the rest.
// The buffer is not embedded, so io.Copy cannot bypass Write through ReadFrom.
type limited struct{ buf bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if free := maxOutput - l.buf.Len(); free > 0 {
		l.buf.Write(p[:min(free, len(p))])
	}
	return len(p), nil
}

// Fake accepts every command and does nothing; used in development mode.
type Fake struct{}

// Run answers like a server on which nothing exists yet.
func (Fake) Run(_ context.Context, c Cmd) (string, error) {
	if len(c.Args) > 1 && c.Args[0] == "volume" && c.Args[1] == "inspect" {
		return "/var/lib/docker/volumes/" + c.Args[len(c.Args)-1] + "/_data\n", nil
	}
	if len(c.Args) > 0 && c.Args[len(c.Args)-1] == "--format=json" || strings.Contains(strings.Join(c.Args, " "), " list --fields=") {
		return "[]\n", nil
	}
	if strings.HasPrefix(c.Stdin, "SELECT") {
		return "0\n", nil
	}
	return "", nil
}
