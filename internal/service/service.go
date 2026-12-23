package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/drift"
	"github.com/rikyrism/staterift/internal/metrics"
	"github.com/rikyrism/staterift/internal/notify"
	"github.com/rikyrism/staterift/internal/runner"
	"github.com/rikyrism/staterift/internal/store"
)

var (
	ErrBusy         = errors.New("a check is already running for this stack")
	ErrUnknownStack = errors.New("unknown stack")
)

const keepRuns = 200

type Checker interface {
	Check(ctx context.Context, s config.Stack) runner.Result
}

type Service struct {
	cfg        *config.Config
	store      *store.Store
	checker    Checker
	attributor attribution.Attributor
	notifier   notify.Notifier
	log        *slog.Logger

	base context.Context
	sem  chan struct{}
	wg   sync.WaitGroup
	mu   sync.Mutex
	busy map[string]bool
}

func New(cfg *config.Config, st *store.Store, c Checker, a attribution.Attributor, n notify.Notifier, log *slog.Logger) *Service {
	return &Service{
		cfg: cfg, store: st, checker: c, attributor: a, notifier: n, log: log,
		base: context.Background(),
		sem:  make(chan struct{}, cfg.Server.MaxConcurrent),
		busy: map[string]bool{},
	}
}

func (s *Service) Config() *config.Config { return s.cfg }

func (s *Service) Busy(stack string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy[stack]
}

func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) Start(ctx context.Context) error {
	s.base = ctx
	if err := s.store.InterruptRunning(ctx); err != nil {
		return err
	}
	c := cron.New()
	for _, st := range s.cfg.Stacks {
		if st.Schedule == "" {
			continue
		}
		name := st.Name
		if _, err := c.AddFunc(st.Schedule, func() {
			if _, err := s.Trigger(ctx, name, "schedule"); err != nil && !errors.Is(err, ErrBusy) {
				s.log.Error("scheduled check", "stack", name, "err", err)
			}
		}); err != nil {
			return err
		}
	}
	c.Start()
	go func() {
		<-ctx.Done()
		<-c.Stop().Done()
	}()
	return nil
}

func (s *Service) Trigger(ctx context.Context, name, trigger string) (int64, error) {
	stack := s.cfg.Stack(name)
	if stack == nil {
		return 0, ErrUnknownStack
	}
	s.mu.Lock()
	if s.busy[name] {
		s.mu.Unlock()
		return 0, ErrBusy
	}
	s.busy[name] = true
	s.mu.Unlock()

	id, err := s.store.CreateRun(ctx, name, trigger)
	if err != nil {
		s.release(name)
		return 0, err
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.release(name)
		s.execute(s.base, id, *stack)
	}()
	return id, nil
}

func (s *Service) release(name string) {
	s.mu.Lock()
	delete(s.busy, name)
	s.mu.Unlock()
}

func (s *Service) execute(ctx context.Context, id int64, stack config.Stack) {
	s.sem <- struct{}{}
	defer func() { <-s.sem }()

	log := s.log.With("stack", stack.Name, "run", id)
	log.Info("check started")
	start := time.Now()
	res := s.checker.Check(ctx, stack)
	findings := s.attribute(ctx, log, stack.Name, res.Findings)

	persist := context.WithoutCancel(ctx)
	if err := s.store.FinishRun(persist, id, res.Status, res.Error, findings); err != nil {
		log.Error("save run", "err", err)
		return
	}
	metrics.Observe(stack.Name, res.Status, time.Since(start), len(findings))
	log.Info("check finished", "status", res.Status, "findings", len(findings), "took", time.Since(start).Round(time.Millisecond))
	if res.Status == runner.StatusError {
		log.Warn("check failed", "err", res.Error)
		return
	}
	s.maybeNotify(persist, log, id, stack.Name, findings)
	if err := s.store.Prune(persist, keepRuns); err != nil {
		log.Warn("prune", "err", err)
	}
}

func (s *Service) attribute(ctx context.Context, log *slog.Logger, stack string, found []drift.Finding) []store.Finding {
	out := make([]store.Finding, 0, len(found))
	since := s.since(ctx, stack)
	for _, f := range found {
		sf := store.Finding{Finding: f}
		if s.attributor != nil && f.Kind == drift.Modified {
			a, err := s.attributor.Attribute(ctx, f, since)
			if err != nil {
				log.Warn("attribution", "address", f.Address, "err", err)
			}
			sf.Attribution = a
		}
		out = append(out, sf)
	}
	return out
}

func (s *Service) since(ctx context.Context, stack string) time.Time {
	floor := time.Now().Add(-s.cfg.Attribution.AWS.Lookback)
	clean, err := s.store.LastWithStatus(ctx, stack, runner.StatusClean)
	if err != nil || clean == nil || clean.FinishedAt == nil || clean.FinishedAt.Before(floor) {
		return floor
	}
	return clean.StartedAt
}

func (s *Service) maybeNotify(ctx context.Context, log *slog.Logger, id int64, stack string, findings []store.Finding) {
	if s.notifier == nil {
		return
	}
	prev, err := s.store.LastSettled(ctx, stack, id)
	if err != nil {
		log.Warn("load previous run", "err", err)
		return
	}
	var before []string
	if prev != nil && prev.Status == runner.StatusDrifted {
		fs, err := s.store.Findings(ctx, prev.ID)
		if err != nil {
			log.Warn("load previous findings", "err", err)
			return
		}
		before = addresses(fs)
	}
	now := addresses(findings)
	if slices.Equal(before, now) {
		return
	}
	kind := notify.Changed
	switch {
	case len(now) == 0:
		kind = notify.Resolved
	case len(before) == 0:
		kind = notify.Detected
	}
	e := notify.Event{Kind: kind, Stack: stack, RunID: id, Findings: findings}
	if base := strings.TrimRight(s.cfg.Server.BaseURL, "/"); base != "" {
		e.URL = fmt.Sprintf("%s/runs/%d", base, id)
	}
	if err := s.notifier.Notify(ctx, e); err != nil {
		metrics.NotifyFailed()
		log.Error("notify", "err", err)
	}
}

func addresses(fs []store.Finding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Address+"|"+f.Kind)
	}
	slices.Sort(out)
	return out
}
