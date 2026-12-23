package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckCommand(t *testing.T) {
	if _, err := exec.LookPath("tofu"); err != nil {
		t.Skip("tofu not installed")
	}
	dir := t.TempDir()
	stack := filepath.Join(dir, "stack")
	if err := os.MkdirAll(stack, 0o755); err != nil {
		t.Fatal(err)
	}
	tf := `
terraform {
  required_providers {
    local = { source = "hashicorp/local" }
  }
}
resource "local_file" "a" {
  filename = "${path.module}/a.txt"
  content  = "hello"
}
`
	if err := os.WriteFile(filepath.Join(stack, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(os.TempDir(), "staterift-test-plugins")
	_ = os.MkdirAll(cache, 0o755)
	for _, args := range [][]string{{"init", "-input=false"}, {"apply", "-auto-approve", "-input=false"}} {
		cmd := exec.Command("tofu", args...)
		cmd.Dir = stack
		cmd.Env = append(os.Environ(), "TF_PLUGIN_CACHE_DIR="+cache)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	cfg := filepath.Join(dir, "staterift.yaml")
	body := "stacks:\n  - name: local\n    source:\n      local: " + stack + "\n"
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if code := check(context.Background(), []string{"--config", cfg}, &out); code != 0 || !strings.Contains(out.String(), "local: clean") {
		t.Fatalf("clean: code %d out %s", code, out.String())
	}

	if err := os.Remove(filepath.Join(stack, "a.txt")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := check(context.Background(), []string{"--config", cfg, "--format", "json"}, &out); code != 2 {
		t.Fatalf("drift exit code = %d: %s", code, out.String())
	}
	var reports []report
	if err := json.Unmarshal(out.Bytes(), &reports); err != nil || reports[0].Findings[0].Address != "local_file.a" {
		t.Fatalf("json report: %v %s", err, out.String())
	}

	out.Reset()
	_ = check(context.Background(), []string{"--config", cfg, "--format", "markdown"}, &out)
	if !strings.Contains(out.String(), "| local | drifted | 1 |") {
		t.Fatalf("markdown: %s", out.String())
	}
}

func TestCheckUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"--bogus"}, {"--format", "xml"}, {"--config", "/nonexistent"}} {
		if code := check(context.Background(), args, &bytes.Buffer{}); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
	}
}
