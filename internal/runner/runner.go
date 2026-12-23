package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/drift"
)

const (
	StatusClean   = "clean"
	StatusDrifted = "drifted"
	StatusError   = "error"

	tailBytes = 4096
	killDelay = 10 * time.Second
)

type Result struct {
	Status   string
	Findings []drift.Finding
	Error    string
}

type Runner struct {
	TempDir     string
	PluginCache string
	Timeout     time.Duration
}

func (r *Runner) Check(ctx context.Context, s config.Stack) Result {
	env := r.env(s)
	res := r.check(ctx, s, env)
	res.Error = redact(res.Error, env)
	return res
}

func (r *Runner) check(ctx context.Context, s config.Stack, env []string) Result {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	tmp, err := os.MkdirTemp(r.TempDir, "staterift-"+s.Name+"-")
	if err != nil {
		return failed(err.Error())
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	dir, err := r.source(ctx, s, tmp)
	if err != nil {
		return failed(err.Error())
	}
	if s.Tool == "terragrunt" {
		env = append(env, "TG_DOWNLOAD_DIR="+filepath.Join(tmp, "tgcache"))
	} else {
		env = append(env, "TF_DATA_DIR="+filepath.Join(tmp, "tfdata"))
	}
	planFile := filepath.Join(tmp, "drift.tfplan")

	initArgs := []string{"init", "-input=false", "-no-color"}
	if _, err := os.Stat(filepath.Join(dir, ".terraform.lock.hcl")); err == nil {
		initArgs = append(initArgs, "-lockfile=readonly")
	}
	if _, err := run(ctx, dir, env, s.Tool, initArgs...); err != nil {
		return failed("init: " + err.Error())
	}
	args := append([]string{"plan", "-refresh-only", "-lock=false", "-input=false", "-no-color", "-detailed-exitcode", "-out=" + planFile}, s.Args...)
	_, err = run(ctx, dir, env, s.Tool, args...)
	var exitErr *cmdError
	switch {
	case err == nil:
		return Result{Status: StatusClean}
	case errors.As(err, &exitErr) && exitErr.code == 2:
	default:
		return failed("plan: " + err.Error())
	}
	out, err := run(ctx, dir, env, s.Tool, "show", "-json", "-no-color", planFile)
	if err != nil {
		return failed("show: " + err.Error())
	}
	findings, err := drift.Parse(out)
	if err != nil {
		return failed(err.Error())
	}
	if len(findings) == 0 {
		return Result{Status: StatusClean}
	}
	return Result{Status: StatusDrifted, Findings: findings}
}

func (r *Runner) source(ctx context.Context, s config.Stack, tmp string) (string, error) {
	if s.Source.Local != "" {
		info, err := os.Stat(s.Source.Local)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("source %s is not a directory", s.Source.Local)
		}
		return s.Source.Local, nil
	}
	g := s.Source.Git
	repo := filepath.Join(tmp, "src")
	if _, err := run(ctx, tmp, append(os.Environ(), "GIT_TERMINAL_PROMPT=0"), "git", "clone", "--quiet", "--depth", "1", "--branch", g.Ref, g.URL, repo); err != nil {
		return "", fmt.Errorf("git clone: %w", err)
	}
	dir := filepath.Join(repo, filepath.Clean("/"+g.Path))
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("path %q not found in repository", g.Path)
	}
	return dir, nil
}

func (r *Runner) env(s config.Stack) []string {
	env := append(os.Environ(), "TF_IN_AUTOMATION=1", "TF_INPUT=0", "TG_NON_INTERACTIVE=true", "TG_NO_COLOR=true")
	if r.PluginCache != "" {
		env = append(env, "TF_PLUGIN_CACHE_DIR="+r.PluginCache)
	}
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	return env
}

type cmdError struct {
	code int
	tail string
}

func (e *cmdError) Error() string {
	return fmt.Sprintf("exit %d: %s", e.code, e.tail)
}

func run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	isolate(cmd)
	cmd.WaitDelay = killDelay
	err := cmd.Run()
	if ctx.Err() != nil {
		killGroup(cmd)
	}
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s %s: %w", name, args[0], ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil, &cmdError{code: exitErr.ExitCode(), tail: tail(stderr.String())}
	}
	return nil, err
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > tailBytes {
		s = "..." + s[len(s)-tailBytes:]
	}
	return s
}

func failed(msg string) Result {
	return Result{Status: StatusError, Error: msg}
}
