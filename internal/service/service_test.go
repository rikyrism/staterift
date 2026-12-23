package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/drift"
	"github.com/rikyrism/staterift/internal/notify"
	"github.com/rikyrism/staterift/internal/runner"
	"github.com/rikyrism/staterift/internal/store"
)

type fakeChecker struct {
	mu      sync.Mutex
	results []runner.Result
	block   chan struct{}
}

func (f *fakeChecker) Check(_ context.Context, _ config.Stack) runner.Result {
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.results[0]
	if len(f.results) > 1 {
		f.results = f.results[1:]
	}
	return r
}

type fakeNotifier struct {
	mu     sync.Mutex
	events []notify.Event
	fail   int
}

func (f *fakeNotifier) Notify(_ context.Context, e notify.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail > 0 {
		f.fail--
		return errors.New("down")
	}
	f.events = append(f.events, e)
	return nil
}

func (f *fakeNotifier) kinds() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, e := range f.events {
		out = append(out, e.Kind)
	}
	return out
}

type fakeAttributor struct{}

func (fakeAttributor) Attribute(_ context.Context, f drift.Finding, _ time.Time) (*attribution.Attribution, error) {
	if f.Address == "aws_s3_bucket.a" {
		return &attribution.Attribution{Actor: "alice", Origin: "console"}, nil
	}
	return nil, errors.New("throttled")
}

func drifted(addrs ...string) runner.Result {
	r := runner.Result{Status: runner.StatusDrifted}
	for _, a := range addrs {
		r.Findings = append(r.Findings, drift.Finding{Address: a, Type: "aws_s3_bucket", Kind: drift.Modified})
	}
	return r
}

func newService(t *testing.T, c *fakeChecker, n *fakeNotifier) (*Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "sr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := &config.Config{
		Stacks:      []config.Stack{{Name: "prod", Tool: "tofu", Source: config.Source{Local: "/x"}}},
		Server:      config.Server{MaxConcurrent: 1, BaseURL: "https://sr.example.com"},
		Attribution: config.Attribution{AWS: config.AWS{Lookback: time.Hour}},
	}
	return New(cfg, st, c, map[string]attribution.Attributor{"prod": fakeAttributor{}}, n, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

func TestNotifyOnlyOnChange(t *testing.T) {
	c := &fakeChecker{results: []runner.Result{
		drifted("aws_s3_bucket.a"),
		drifted("aws_s3_bucket.a"),
		{Status: runner.StatusError, Error: "boom"},
		drifted("aws_s3_bucket.a", "aws_s3_bucket.b"),
		{Status: runner.StatusClean},
		{Status: runner.StatusClean},
	}}
	n := &fakeNotifier{}
	svc, st := newService(t, c, n)
	ctx := context.Background()

	var last int64
	for range 6 {
		id, err := svc.Trigger(ctx, "prod", "manual")
		if err != nil {
			t.Fatal(err)
		}
		svc.Wait()
		last = id
	}
	want := []string{notify.Detected, notify.Changed, notify.Resolved}
	got := n.kinds()
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
	if n.events[0].URL != "https://sr.example.com/runs/1" {
		t.Errorf("url = %q", n.events[0].URL)
	}

	r, _ := st.Run(ctx, last)
	if r.Status != "clean" {
		t.Fatalf("last run = %+v", r)
	}
	fs, _ := st.Findings(ctx, 4)
	if len(fs) != 2 || fs[0].Attribution == nil || fs[0].Attribution.Actor != "alice" || fs[1].Attribution != nil {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestTriggerBusyAndUnknown(t *testing.T) {
	c := &fakeChecker{results: []runner.Result{{Status: runner.StatusClean}}, block: make(chan struct{})}
	svc, _ := newService(t, c, &fakeNotifier{})
	ctx := context.Background()

	if _, err := svc.Trigger(ctx, "prod", "manual"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Trigger(ctx, "prod", "manual"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second trigger err = %v", err)
	}
	if !svc.Busy("prod") {
		t.Error("expected busy")
	}
	if _, err := svc.Trigger(ctx, "nope", "manual"); !errors.Is(err, ErrUnknownStack) {
		t.Fatalf("unknown err = %v", err)
	}
	close(c.block)
	svc.Wait()
	if svc.Busy("prod") {
		t.Error("expected idle")
	}
}

func runTimes(t *testing.T, svc *Service, n int) {
	t.Helper()
	for range n {
		if _, err := svc.Trigger(context.Background(), "prod", "manual"); err != nil {
			t.Fatal(err)
		}
		svc.Wait()
	}
}

func TestNotifyRetriesAndSeesNewChanges(t *testing.T) {
	more := drifted("aws_s3_bucket.a")
	more.Findings[0].Changes = []drift.Change{{Path: "acl", Before: "private", After: "public-read"}}
	c := &fakeChecker{results: []runner.Result{drifted("aws_s3_bucket.a"), drifted("aws_s3_bucket.a"), more}}
	n := &fakeNotifier{fail: 1}
	svc, _ := newService(t, c, n)
	runTimes(t, svc, 3)
	if got := n.kinds(); len(got) != 2 || got[0] != notify.Detected || got[1] != notify.Changed {
		t.Fatalf("events = %v", got)
	}
}

type onceAttributor struct{ calls int }

func (o *onceAttributor) Attribute(context.Context, drift.Finding, time.Time) (*attribution.Attribution, error) {
	o.calls++
	if o.calls == 1 {
		return &attribution.Attribution{Actor: "alice"}, nil
	}
	return nil, nil
}

func TestDeletedIsAttributedAndRemembered(t *testing.T) {
	gone := drifted("aws_s3_bucket.a")
	gone.Findings[0].Kind = drift.Deleted
	svc, st := newService(t, &fakeChecker{results: []runner.Result{gone}}, &fakeNotifier{})
	svc.attributors["prod"] = &onceAttributor{}
	runTimes(t, svc, 3)
	fs, err := st.Findings(context.Background(), 3)
	if err != nil || len(fs) != 1 || fs[0].Attribution == nil || fs[0].Attribution.Actor != "alice" {
		t.Fatalf("findings = %+v err %v", fs, err)
	}
}
