package cli

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// runFunc runs a program and returns its stdout.
type runFunc func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && stderr.Len() > 0 {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

// paneRunner runs a shell command in a new pane named label ("" leaves it
// unnamed).
type paneRunner func(ctx context.Context, command, label string) error

// paneRunnerFor returns a function that runs a shell command in a new kitty
// OS window when kitty's remote control is listening, else nil.
func paneRunnerFor(getenv func(string) string, lookPath func(string) (string, error), cwd string, run runFunc) paneRunner {
	if to := getenv("KITTY_LISTEN_ON"); to != "" {
		if bin, err := lookPath("kitten"); err == nil {
			return kittyPaneRunner(bin, to, getenv, cwd, run)
		}
	}
	return nil
}

// kittyPaneRunner opens a new kitty OS window through the remote control
// socket at to. kitty would start it with its own
// environment, so --copy-env passes this process's (PATH and host tokens)
// instead. The shell is a plain -c one: an interactive shell's startup files
// can leave background jobs (powerlevel10k's gitstatus watcher) that keep the
// window open for seconds after the command exits.
func kittyPaneRunner(bin, to string, getenv func(string) string, cwd string, run runFunc) paneRunner {
	shell := getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
	}
	return func(ctx context.Context, command, label string) error {
		args := []string{"@", "--to", to, "launch", "--type", "os-window", "--copy-env"}
		if cwd != "" {
			args = append(args, "--cwd", cwd)
		}
		if label != "" {
			args = append(args, "--os-window-title", label)
		}
		args = append(args, shell, "-c", command)
		if _, err := run(ctx, bin, args...); err != nil {
			return fmt.Errorf("kitten @ launch: %w", err)
		}
		return nil
	}
}
