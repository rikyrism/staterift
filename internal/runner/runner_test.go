package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/drift"
)

const stackTF = `
terraform {
  required_providers {
    local = { source = "hashicorp/local" }
  }
}
resource "local_file" "a" {
  filename = "${path.module}/a.txt"
  content  = "hello"
}
resource "terraform_data" "b" {
  input = "x"
}
`

func needTofu(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tofu"); err != nil {
		t.Skip("tofu not installed")
	}
}

func cache(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(os.TempDir(), "staterift-test-plugins")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func applied(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(stackTF), 0o644); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "TF_PLUGIN_CACHE_DIR="+cache(t))
	for _, args := range [][]string{{"init", "-input=false"}, {"apply", "-auto-approve", "-input=false"}} {
		cmd := exec.Command("tofu", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tofu %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestCheckCleanAndDeleted(t *testing.T) {
	needTofu(t)
	dir := applied(t)
	r := &Runner{PluginCache: cache(t)}
	stack := config.Stack{Name: "local", Tool: "tofu", Source: config.Source{Local: dir}}

	res := r.Check(context.Background(), stack)
	if res.Status != StatusClean {
		t.Fatalf("first check = %+v", res)
	}

	if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
		t.Fatal(err)
	}
	res = r.Check(context.Background(), stack)
	if res.Status != StatusDrifted || len(res.Findings) != 1 {
		t.Fatalf("second check = %+v", res)
	}
	f := res.Findings[0]
	if f.Address != "local_file.a" || f.Kind != drift.Deleted {
		t.Fatalf("finding = %+v", f)
	}
	if _, err := os.Stat(filepath.Join(dir, "terraform.tfstate.backup")); err == nil {
		t.Error("refresh-only check must not write state")
	}
}

func TestCheckReadOnlySource(t *testing.T) {
	needTofu(t)
	dir := applied(t)
	if err := os.RemoveAll(filepath.Join(dir, ".terraform")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	r := &Runner{PluginCache: cache(t)}
	res := r.Check(context.Background(), config.Stack{Name: "ro", Tool: "tofu", Source: config.Source{Local: dir}})
	if res.Status != StatusClean {
		t.Fatalf("read-only source = %+v", res)
	}
}

func TestCheckGitSource(t *testing.T) {
	needTofu(t)
	dir := applied(t)
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q", "-b", "main")
	sub := filepath.Join(repo, "envs", "dev")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join(dir, "terraform.tfstate"))
	if err != nil {
		t.Fatal(err)
	}
	state = []byte(strings.ReplaceAll(string(state), "./a.txt", filepath.Join(dir, "a.txt")))
	if err := os.WriteFile(filepath.Join(sub, "terraform.tfstate"), state, 0o644); err != nil {
		t.Fatal(err)
	}
	tf := strings.ReplaceAll(stackTF, `"${path.module}/a.txt"`, `"`+filepath.Join(dir, "a.txt")+`"`)
	if err := os.WriteFile(filepath.Join(sub, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "init")

	r := &Runner{PluginCache: cache(t)}
	stack := config.Stack{Name: "git", Tool: "tofu", Source: config.Source{Git: &config.Git{URL: "file://" + repo, Ref: "main", Path: "envs/dev"}}}
	if res := r.Check(context.Background(), stack); res.Status != StatusClean {
		t.Fatalf("git check = %+v", res)
	}

	stack.Source.Git.Path = "missing"
	if res := r.Check(context.Background(), stack); res.Status != StatusError || !strings.Contains(res.Error, "not found") {
		t.Fatalf("missing path = %+v", res)
	}
}

func TestCheckErrors(t *testing.T) {
	r := &Runner{}
	res := r.Check(context.Background(), config.Stack{Name: "x", Tool: "no-such-tool", Source: config.Source{Local: t.TempDir()}})
	if res.Status != StatusError || !strings.Contains(res.Error, "init") {
		t.Fatalf("missing binary = %+v", res)
	}
	res = r.Check(context.Background(), config.Stack{Name: "x", Tool: "tofu", Source: config.Source{Local: "/nonexistent"}})
	if res.Status != StatusError {
		t.Fatalf("missing dir = %+v", res)
	}
	res = r.Check(context.Background(), config.Stack{Name: "x", Tool: "tofu", Source: config.Source{Git: &config.Git{URL: "https://user:s3cr3t@127.0.0.1:1/x.git", Ref: "main"}}})
	if res.Status != StatusError || strings.Contains(res.Error, "s3cr3t") {
		t.Fatalf("git error leaks or not error: %+v", res)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestTimeoutKillsChildren(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 60 &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	r := &Runner{Timeout: 200 * time.Millisecond}
	start := time.Now()
	res := r.Check(context.Background(), config.Stack{Name: "hang", Tool: "tofu", Source: config.Source{Local: t.TempDir()}})
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("check took %s", took)
	}
	if res.Status != StatusError || !strings.Contains(res.Error, "deadline") {
		t.Fatalf("result = %+v", res)
	}
}

func TestErrorsAreRedacted(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"var.pw is $TF_VAR_pw, source git::https://oauth2:TOKEN123@example.com/x.git\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tofu"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	res := (&Runner{}).Check(context.Background(), config.Stack{Name: "x", Tool: "tofu", Source: config.Source{Local: t.TempDir()}, Env: map[string]string{"TF_VAR_pw": "SECRETPW"}})
	if res.Status != StatusError || strings.Contains(res.Error, "SECRETPW") || strings.Contains(res.Error, "TOKEN123") || !strings.Contains(res.Error, "example.com") {
		t.Fatalf("error = %q", res.Error)
	}
}

func TestTerragruntDependency(t *testing.T) {
	if _, err := exec.LookPath("terragrunt"); err != nil {
		t.Skip("terragrunt not installed")
	}
	needTofu(t)
	root := t.TempDir()
	write := func(name, body string) {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	remote := func(name string) string {
		return `remote_state {
  backend  = "local"
  config   = { path = "` + filepath.Join(root, name+".tfstate") + `" }
  generate = { path = "backend.tf", if_exists = "overwrite" }
}
`
	}
	write("a/terragrunt.hcl", remote("a"))
	write("a/main.tf", "resource \"terraform_data\" \"a\" {\n  input = \"x\"\n}\noutput \"v\" {\n  value = \"x\"\n}\n")
	write("b/terragrunt.hcl", remote("b")+"dependency \"a\" {\n  config_path = \"../a\"\n}\ninputs = { v = dependency.a.outputs.v }\n")
	write("b/main.tf", "variable \"v\" {}\nresource \"terraform_data\" \"b\" {\n  input = var.v\n}\n")
	for _, m := range []string{"a", "b"} {
		cmd := exec.Command("terragrunt", "apply", "-auto-approve", "--non-interactive")
		cmd.Dir = filepath.Join(root, m)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("apply %s: %v\n%s", m, err, out)
		}
	}
	res := (&Runner{}).Check(context.Background(), config.Stack{Name: "b", Tool: "terragrunt", Source: config.Source{Local: filepath.Join(root, "b")}})
	if res.Status != StatusClean {
		t.Fatalf("result = %+v", res)
	}
}
