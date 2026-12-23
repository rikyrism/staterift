package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/drift"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRunRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := open(t)

	id, err := s.CreateRun(ctx, "prod", "manual")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Run(ctx, id)
	if err != nil || r.Status != StatusRunning || r.FinishedAt != nil {
		t.Fatalf("run = %+v err %v", r, err)
	}

	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	findings := []Finding{{
		Finding: drift.Finding{Address: "aws_s3_bucket.logs", Type: "aws_s3_bucket", Kind: drift.Modified,
			Changes: []drift.Change{{Path: "tags.owner", Before: drift.Absent, After: "bob"}}, IDs: map[string]string{"id": "logs"}},
		Attribution: &attribution.Attribution{Actor: "arn:aws:iam::1:user/bob", Event: "PutBucketTagging", Origin: "console", Time: at},
	}, {
		Finding: drift.Finding{Address: "aws_instance.web", Type: "aws_instance", Kind: drift.Deleted},
	}}
	if err := s.FinishRun(ctx, id, "drifted", "", findings); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Run(ctx, id)
	if r.Status != "drifted" || r.Findings != 2 || r.FinishedAt == nil {
		t.Fatalf("finished run = %+v", r)
	}
	got, err := s.Findings(ctx, id)
	if err != nil || len(got) != 2 {
		t.Fatalf("findings = %+v err %v", got, err)
	}
	b := got[1]
	if b.Address != "aws_s3_bucket.logs" || b.Changes[0].After != "bob" || b.IDs["id"] != "logs" || b.Attribution == nil || !b.Attribution.Time.Equal(at) {
		t.Fatalf("bucket = %+v", b)
	}
	if got[0].Attribution != nil {
		t.Error("deleted finding should have no attribution")
	}

	if _, err := s.Run(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing run err = %v", err)
	}
}

func TestLastAndPrune(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	for _, status := range []string{"clean", "drifted", "error"} {
		id, _ := s.CreateRun(ctx, "prod", "schedule")
		if err := s.FinishRun(ctx, id, status, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	running, _ := s.CreateRun(ctx, "prod", "manual")

	last, err := s.LastFinished(ctx, "prod")
	if err != nil || last.Status != "error" {
		t.Fatalf("last = %+v err %v", last, err)
	}
	clean, _ := s.LastWithStatus(ctx, "prod", "clean")
	if clean == nil || clean.ID != 1 {
		t.Fatalf("clean = %+v", clean)
	}
	if none, _ := s.LastFinished(ctx, "other"); none != nil {
		t.Fatal("expected nil")
	}

	if err := s.InterruptRunning(ctx); err != nil {
		t.Fatal(err)
	}
	r, _ := s.Run(ctx, running)
	if r.Status != StatusError || r.Error != "interrupted" {
		t.Fatalf("interrupted = %+v", r)
	}

	if err := s.Prune(ctx, 2); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.Runs(ctx, "prod", 10)
	if len(runs) != 2 || runs[0].ID != running {
		t.Fatalf("runs after prune = %+v", runs)
	}
}
