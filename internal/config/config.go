package config

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/robfig/cron/v3"
	"go.yaml.in/yaml/v3"
)

type Config struct {
	Stacks      []Stack     `yaml:"stacks"`
	Attribution Attribution `yaml:"attribution"`
	Notify      Notify      `yaml:"notify"`
	Server      Server      `yaml:"server"`
}

type Stack struct {
	Name     string            `yaml:"name"`
	Tool     string            `yaml:"tool"`
	Schedule string            `yaml:"schedule"`
	Source   Source            `yaml:"source"`
	Env      map[string]string `yaml:"env"`
	Args     []string          `yaml:"args"`
}

type Source struct {
	Local string `yaml:"local"`
	Git   *Git   `yaml:"git"`
}

type Git struct {
	URL  string `yaml:"url"`
	Ref  string `yaml:"ref"`
	Path string `yaml:"path"`
}

type Attribution struct {
	AWS AWS `yaml:"aws"`
}

type AWS struct {
	Enabled  bool          `yaml:"enabled"`
	Region   string        `yaml:"region"`
	Endpoint string        `yaml:"endpoint"`
	Lookback time.Duration `yaml:"lookback"`
}

type Notify struct {
	Slack   Slack   `yaml:"slack"`
	Webhook Webhook `yaml:"webhook"`
}

type Slack struct {
	WebhookURL string `yaml:"webhookURL"`
}

type Webhook struct {
	URL string `yaml:"url"`
}

type Server struct {
	Addr          string    `yaml:"addr"`
	BaseURL       string    `yaml:"baseURL"`
	DataDir       string    `yaml:"dataDir"`
	MaxConcurrent int       `yaml:"maxConcurrent"`
	BasicAuth     BasicAuth `yaml:"basicAuth"`
}

type BasicAuth struct {
	User     string `yaml:"user"`
	Password string `yaml:"password"`
}

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	tools  = map[string]bool{"tofu": true, "terraform": true, "terragrunt": true}
)

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader([]byte(os.ExpandEnv(string(raw)))))
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", path, err)
	}
	return &cfg, nil
}

func (c *Config) Stack(name string) *Stack {
	for i := range c.Stacks {
		if c.Stacks[i].Name == name {
			return &c.Stacks[i]
		}
	}
	return nil
}

func (c *Config) defaults() {
	for i := range c.Stacks {
		s := &c.Stacks[i]
		if s.Tool == "" {
			s.Tool = "tofu"
		}
		if s.Source.Git != nil && s.Source.Git.Ref == "" {
			s.Source.Git.Ref = "main"
		}
	}
	if c.Attribution.AWS.Lookback == 0 {
		c.Attribution.AWS.Lookback = 168 * time.Hour
	}
	if c.Server.Addr == "" {
		c.Server.Addr = ":8080"
	}
	if c.Server.DataDir == "" {
		c.Server.DataDir = "/data"
	}
	if c.Server.MaxConcurrent <= 0 {
		c.Server.MaxConcurrent = 2
	}
}

func (c *Config) validate() error {
	seen := map[string]bool{}
	for _, s := range c.Stacks {
		if !nameRe.MatchString(s.Name) {
			return fmt.Errorf("stack name %q must match %s", s.Name, nameRe)
		}
		if seen[s.Name] {
			return fmt.Errorf("duplicate stack %q", s.Name)
		}
		seen[s.Name] = true
		if !tools[s.Tool] {
			return fmt.Errorf("stack %q: unknown tool %q", s.Name, s.Tool)
		}
		hasGit := s.Source.Git != nil && s.Source.Git.URL != ""
		if hasGit == (s.Source.Local != "") {
			return fmt.Errorf("stack %q: set exactly one of source.local or source.git.url", s.Name)
		}
		if s.Schedule != "" {
			if _, err := cron.ParseStandard(s.Schedule); err != nil {
				return fmt.Errorf("stack %q: schedule: %w", s.Name, err)
			}
		}
	}
	return nil
}
