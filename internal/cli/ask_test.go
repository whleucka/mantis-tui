package cli

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestPaneRunnerFor(t *testing.T) {
	env := map[string]string{"KITTY_LISTEN_ON": "unix:/run/k", "SHELL": "/bin/zsh"}
	getenv := func(k string) string { return env[k] }
	kitten := func(name string) (string, error) {
		if name == "kitten" {
			return "/usr/bin/kitten", nil
		}
		return "", errors.New("not found")
	}
	var calls []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, "|"))
		return []byte("12"), nil
	}

	if paneRunnerFor(getenv, func(string) (string, error) { return "", errors.New("no") }, "/w", run) != nil {
		t.Error("without kitten there is no pane runner")
	}
	if paneRunnerFor(func(k string) string { return map[string]string{"KITTY_PID": "3"}[k] }, kitten, "/w", run) != nil {
		t.Error("without kitty listening on a socket there is no pane runner")
	}

	runIn := paneRunnerFor(getenv, kitten, "/w", run)
	if err := runIn(context.Background(), "claude 'hi #5'", "Issue 0000005"); err != nil {
		t.Fatal(err)
	}
	if err := runIn(context.Background(), "claude", ""); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"/usr/bin/kitten @|--to|unix:/run/k|launch|--type|os-window|--copy-env|--cwd|/w|--os-window-title|Issue 0000005|/bin/zsh|-c|claude 'hi #5'",
		"/usr/bin/kitten @|--to|unix:/run/k|launch|--type|os-window|--copy-env|--cwd|/w|/bin/zsh|-c|claude",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}

	calls = nil
	delete(env, "SHELL")
	_ = paneRunnerFor(getenv, kitten, "", run)(context.Background(), "x", "")
	if want := "/usr/bin/kitten @|--to|unix:/run/k|launch|--type|os-window|--copy-env|/bin/sh|-c|x"; len(calls) != 1 || calls[0] != want {
		t.Errorf("calls = %q, want %q", calls, want)
	}
}

func TestPaneRunnerReportsKittyFailures(t *testing.T) {
	getenv := func(k string) string { return map[string]string{"KITTY_LISTEN_ON": "unix:/run/k"}[k] }
	found := func(string) (string, error) { return "kitten", nil }
	run := func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("exit status 1") }
	err := paneRunnerFor(getenv, found, "", run)(context.Background(), "x", "")
	if err == nil || err.Error() != "kitten @ launch: exit status 1" {
		t.Errorf("err = %v", err)
	}
}

func TestIssueCommandFor(t *testing.T) {
	cmd := issueCommandFor("/opt/my tools/mantis-tui", "")
	if got, want := cmd("it's", 42), `exec '/opt/my tools/mantis-tui' --host 'it'\''s' --issue 42`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	got := issueCommandFor("/bin/mantis-tui", "cfg.toml")("alpha", 7)
	if want := "--config '" + filepath.Join(dir, "cfg.toml") + "' --host 'alpha' --issue 7"; !strings.HasSuffix(got, want) {
		t.Errorf("a relative --config should be passed on absolute:\n%s", got)
	}
}

func TestIssueFlagNeedsAHost(t *testing.T) {
	isolateEnv(t)
	t.Setenv("MANTIS_TEST_A", "tok")
	t.Setenv("MANTIS_TEST_B", "tok")
	path := writeTestConfig(t, `
[[hosts]]
name = "a"
url  = "https://a.example.com"
env  = "MANTIS_TEST_A"

[[hosts]]
name = "b"
url  = "https://b.example.com"
env  = "MANTIS_TEST_B"
`)
	_, _, err := runCLI(t, "--config", path, "--issue", "3")
	if err == nil || !strings.Contains(err.Error(), "--issue needs a host") {
		t.Fatalf("err = %v", err)
	}
}
