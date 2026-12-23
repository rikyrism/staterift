package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rikyrism/staterift/internal/app"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/runner"
	"github.com/rikyrism/staterift/internal/service"
	"github.com/rikyrism/staterift/internal/store"
	"github.com/rikyrism/staterift/internal/web"
)

var version = "dev"

const usage = `staterift detects drift in Terraform and OpenTofu stacks.

Usage:
  staterift serve   [--config file]
  staterift check   [--config file] [--stack name,...] [--format text|json|markdown] [--no-attribution]
  staterift version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var code int
	switch os.Args[1] {
	case "serve":
		code = serve(ctx, os.Args[2:])
	case "check":
		code = check(ctx, os.Args[2:], os.Stdout)
	case "version", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
		code = 1
	}
	os.Exit(code)
}

func defaultConfig() string {
	if v := os.Getenv("STATERIFT_CONFIG"); v != "" {
		return v
	}
	return "/etc/staterift/staterift.yaml"
}

func serve(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("config", defaultConfig(), "config file")
	_ = fs.Parse(args)

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg, err := config.Load(*path)
	if err != nil {
		log.Error("config", "err", err)
		return 1
	}
	if err := run(ctx, cfg, log); err != nil {
		log.Error("serve", "err", err)
		return 1
	}
	return 0
}

func run(ctx context.Context, cfg *config.Config, log *slog.Logger) error {
	cacheDir := filepath.Join(cfg.Server.DataDir, "plugin-cache")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.Server.DataDir, "staterift.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()

	attr, err := app.Attributors(ctx, cfg)
	if err != nil {
		return err
	}
	svc := service.New(cfg, st, &runner.Runner{PluginCache: cacheDir}, attr, app.Notifier(cfg), log)
	if err := svc.Start(ctx); err != nil {
		return err
	}
	h, err := web.New(svc, st, log)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Server.Addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("staterift started", "version", version, "addr", cfg.Server.Addr, "stacks", len(cfg.Stacks))

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	done := make(chan struct{})
	go func() { svc.Wait(); close(done) }()
	select {
	case <-done:
	case <-shutdown.Done():
		log.Warn("checks still running at shutdown")
	}
	return nil
}

type report struct {
	Stack    string          `json:"stack"`
	Status   string          `json:"status"`
	Error    string          `json:"error,omitempty"`
	Findings []store.Finding `json:"findings"`
}

func check(ctx context.Context, args []string, out io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	path := fs.String("config", defaultConfig(), "config file")
	only := fs.String("stack", "", "comma separated stack names (default all)")
	format := fs.String("format", "text", "text, json or markdown")
	noAttr := fs.Bool("no-attribution", false, "skip audit log lookups")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if !slices.Contains([]string{"text", "json", "markdown"}, *format) {
		fmt.Fprintf(os.Stderr, "unknown format %q\n", *format)
		return 1
	}

	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	stacks := cfg.Stacks
	if *only != "" {
		stacks = nil
		for _, n := range strings.Split(*only, ",") {
			s := cfg.Stack(strings.TrimSpace(n))
			if s == nil {
				fmt.Fprintf(os.Stderr, "unknown stack %q\n", n)
				return 1
			}
			stacks = append(stacks, *s)
		}
	}
	if *noAttr {
		cfg.Attribution.AWS.Enabled = false
	}
	attributors, err := app.Attributors(ctx, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	cache := filepath.Join(os.TempDir(), "staterift-plugin-cache")
	_ = os.MkdirAll(cache, 0o755)
	r := &runner.Runner{PluginCache: cache}
	since := time.Now().Add(-cfg.Attribution.AWS.Lookback)

	var reports []report
	exit := 0
	for _, s := range stacks {
		fmt.Fprintf(os.Stderr, "checking %s...\n", s.Name)
		res := r.Check(ctx, s)
		rep := report{Stack: s.Name, Status: res.Status, Error: res.Error, Findings: []store.Finding{}}
		for _, f := range res.Findings {
			sf := store.Finding{Finding: f}
			if attributor := attributors[s.Name]; attributor != nil {
				a, err := attributor.Attribute(ctx, f, since)
				if err != nil {
					fmt.Fprintf(os.Stderr, "attribution %s: %v\n", f.Address, err)
				}
				sf.Attribution = a
			}
			rep.Findings = append(rep.Findings, sf)
		}
		reports = append(reports, rep)
		switch {
		case res.Status == runner.StatusError:
			exit = 1
		case res.Status == runner.StatusDrifted && exit == 0:
			exit = 2
		}
	}
	if err := write(out, *format, reports); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return exit
}

func write(out io.Writer, format string, reports []report) error {
	switch format {
	case "json":
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(reports)
	case "markdown":
		writeMarkdown(out, reports)
	case "text":
		writeText(out, reports)
	}
	return nil
}

func writeText(out io.Writer, reports []report) {
	for _, r := range reports {
		fmt.Fprintf(out, "%s: %s", r.Stack, r.Status)
		if r.Status == runner.StatusDrifted {
			fmt.Fprintf(out, " (%d resources)", len(r.Findings))
		}
		fmt.Fprintln(out)
		if r.Error != "" {
			fmt.Fprintf(out, "  error: %s\n", r.Error)
		}
		for _, f := range r.Findings {
			fmt.Fprintf(out, "  %s %s", f.Kind, f.Address)
			if a := f.Attribution; a != nil {
				fmt.Fprintf(out, " by %s via %s (%s at %s)", a.Actor, a.Origin, a.Event, a.Time.UTC().Format(time.RFC3339))
			}
			fmt.Fprintln(out)
			for _, c := range f.Changes {
				fmt.Fprintf(out, "      %s: %s -> %s\n", c.Path, c.Before, c.After)
			}
		}
	}
}

func writeMarkdown(out io.Writer, reports []report) {
	fmt.Fprintln(out, "## Drift report")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "| Stack | Status | Drifted |")
	fmt.Fprintln(out, "|---|---|---|")
	for _, r := range reports {
		fmt.Fprintf(out, "| %s | %s | %d |\n", r.Stack, r.Status, len(r.Findings))
	}
	for _, r := range reports {
		if len(r.Findings) == 0 && r.Error == "" {
			continue
		}
		fmt.Fprintf(out, "\n### %s\n\n", r.Stack)
		if r.Error != "" {
			fmt.Fprintf(out, "```\n%s\n```\n", r.Error)
		}
		for _, f := range r.Findings {
			fmt.Fprintf(out, "- `%s` **%s**", f.Address, f.Kind)
			if a := f.Attribution; a != nil {
				fmt.Fprintf(out, " by `%s` via %s (`%s`)", a.Actor, a.Origin, a.Event)
			}
			fmt.Fprintln(out)
			for _, c := range f.Changes {
				fmt.Fprintf(out, "  - `%s`: `%s` → `%s`\n", c.Path, c.Before, c.After)
			}
		}
	}
}
