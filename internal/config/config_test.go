package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "staterift.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadDefaultsAndEnv(t *testing.T) {
	t.Setenv("HOOK", "https://hooks.example.com/x")
	cfg, err := Load(write(t, `
stacks:
  - name: prod-network
    schedule: "0 */6 * * *"
    source:
      git:
        url: https://github.com/acme/infra.git
        path: envs/prod
notify:
  slack:
    webhookURL: ${HOOK}
`))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Stacks[0]
	if s.Tool != "tofu" {
		t.Errorf("tool = %q", s.Tool)
	}
	if s.Source.Git.Ref != "main" {
		t.Errorf("ref = %q", s.Source.Git.Ref)
	}
	if cfg.Notify.Slack.WebhookURL != "https://hooks.example.com/x" {
		t.Errorf("webhook = %q", cfg.Notify.Slack.WebhookURL)
	}
	if cfg.Server.MaxConcurrent != 2 || cfg.Server.Addr != ":8080" || cfg.Server.DataDir != "/data" {
		t.Errorf("server defaults = %+v", cfg.Server)
	}
	if cfg.Attribution.AWS.Lookback != 168*time.Hour {
		t.Errorf("lookback = %v", cfg.Attribution.AWS.Lookback)
	}
	if cfg.Stack("prod-network") == nil || cfg.Stack("nope") != nil {
		t.Error("stack lookup")
	}
}

func TestLoadInvalid(t *testing.T) {
	cases := map[string]string{
		"duplicate": `
stacks:
  - {name: a, source: {local: /x}}
  - {name: a, source: {local: /y}}`,
		"no source": `
stacks:
  - {name: a}`,
		"both sources": `
stacks:
  - {name: a, source: {local: /x, git: {url: https://x/y.git}}}`,
		"bad cron": `
stacks:
  - {name: a, schedule: "nope", source: {local: /x}}`,
		"bad tool": `
stacks:
  - {name: a, tool: pulumi, source: {local: /x}}`,
		"bad name": `
stacks:
  - {name: "Prod Net", source: {local: /x}}`,
		"unset variable": `
stacks:
  - {name: a, source: {local: "${STATERIFT_TEST_UNSET}"}}`,
		"password without user": `
server: {basicAuth: {password: x}}`,
		"empty password": `
server: {basicAuth: {user: admin, password: ""}}`,
		"bad git url": `
stacks:
  - {name: a, source: {git: {url: "https://x:p/w@github.com/a/b.git"}}}`,
		"unknown field": `
stacks:
  - {name: a, source: {local: /x}, foo: 1}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(write(t, body)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load("/nonexistent/staterift.yaml")
	if err == nil || !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("err = %v", err)
	}
}

func TestExpandKeepsSpecialCharacters(t *testing.T) {
	for _, pw := range []string{"hunter #2", "@x: 'y", "pa$$w0rd$x", "123456", "true"} {
		t.Setenv("PW", pw)
		cfg, err := Load(write(t, "server:\n  basicAuth:\n    user: a$$b\n    password: ${PW}\n"))
		if err != nil {
			t.Fatalf("%q: %v", pw, err)
		}
		if a := cfg.Server.BasicAuth; a.Password != pw || a.User != "a$$b" {
			t.Errorf("auth = %+v, want password %q", a, pw)
		}
	}
}
