package web

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/drift"
	"github.com/rikyrism/staterift/internal/service"
	"github.com/rikyrism/staterift/internal/store"
)

type fakeSvc struct {
	cfg  *config.Config
	busy bool
	st   *store.Store
}

func (f *fakeSvc) Config() *config.Config { return f.cfg }
func (f *fakeSvc) Busy(string) bool       { return f.busy }
func (f *fakeSvc) Trigger(ctx context.Context, stack, trigger string) (int64, error) {
	if f.cfg.Stack(stack) == nil {
		return 0, service.ErrUnknownStack
	}
	if f.busy {
		return 0, service.ErrBusy
	}
	return f.st.CreateRun(ctx, stack, trigger)
}

func setup(t *testing.T, auth config.BasicAuth) (*httptest.Server, *fakeSvc) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	id, _ := st.CreateRun(ctx, "prod", "schedule")
	_ = st.FinishRun(ctx, id, "drifted", "", []store.Finding{{
		Finding: drift.Finding{Address: "aws_s3_bucket.logs", Type: "aws_s3_bucket", Kind: drift.Modified,
			Changes: []drift.Change{{Path: "tags.owner", Before: drift.Absent, After: "<b>bob</b>"}}},
		Attribution: &attribution.Attribution{Actor: "arn:aws:iam::1:user/bob", Origin: "console", Event: "PutBucketTagging"},
	}})
	svc := &fakeSvc{st: st, cfg: &config.Config{
		Stacks: []config.Stack{{Name: "prod", Tool: "tofu", Source: config.Source{Git: &config.Git{URL: "https://user:tok@github.com/acme/infra.git", Ref: "main", Path: "envs/prod"}}}},
		Server: config.Server{BasicAuth: auth},
	}}
	h, err := New(svc, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, svc
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPagesAndAPI(t *testing.T) {
	srv, _ := setup(t, config.BasicAuth{})

	code, body := get(t, srv.URL+"/")
	if code != 200 || !strings.Contains(body, "prod") || !strings.Contains(body, "drifted") {
		t.Fatalf("index %d: %s", code, body)
	}
	if strings.Contains(body, "tok@") {
		t.Fatal("credentials leaked in source")
	}
	code, body = get(t, srv.URL+"/runs/1")
	if code != 200 || !strings.Contains(body, "arn:aws:iam::1:user/bob") || !strings.Contains(body, "&lt;b&gt;bob&lt;/b&gt;") {
		t.Fatalf("run page %d: %s", code, body)
	}
	if code, _ = get(t, srv.URL+"/stacks/prod"); code != 200 {
		t.Fatalf("stack page %d", code)
	}
	if code, _ = get(t, srv.URL+"/runs/99"); code != 404 {
		t.Fatalf("missing run %d", code)
	}

	code, body = get(t, srv.URL+"/api/v1/stacks")
	var stacks struct {
		Stacks []StackView `json:"stacks"`
	}
	if err := json.Unmarshal([]byte(body), &stacks); err != nil || code != 200 || stacks.Stacks[0].LastRun.Findings != 1 {
		t.Fatalf("api stacks %d: %s", code, body)
	}
	code, body = get(t, srv.URL+"/api/v1/runs/1")
	if code != 200 || !strings.Contains(body, `"actor":"arn:aws:iam::1:user/bob"`) {
		t.Fatalf("api run %d: %s", code, body)
	}
	if code, _ = get(t, srv.URL+"/healthz"); code != 200 {
		t.Fatal("healthz")
	}
	if code, body = get(t, srv.URL+"/metrics"); code != 200 || !strings.Contains(body, "go_goroutines") {
		t.Fatal("metrics")
	}
}

func TestTrigger(t *testing.T) {
	srv, svc := setup(t, config.BasicAuth{})
	resp, err := http.Post(srv.URL+"/api/v1/stacks/prod/run", "", nil)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("trigger: %v %v", resp.StatusCode, err)
	}
	resp, _ = http.Post(srv.URL+"/api/v1/stacks/nope/run", "", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown: %d", resp.StatusCode)
	}
	svc.busy = true
	resp, _ = http.Post(srv.URL+"/api/v1/stacks/prod/run", "", nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("busy: %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/stacks/prod/run", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross origin: %d", resp.StatusCode)
	}
}

func TestBasicAuth(t *testing.T) {
	srv, _ := setup(t, config.BasicAuth{User: "admin", Password: "pw"})
	if code, _ := get(t, srv.URL+"/"); code != http.StatusUnauthorized {
		t.Fatalf("no auth: %d", code)
	}
	if code, _ := get(t, srv.URL+"/healthz"); code != 200 {
		t.Fatalf("healthz must stay open: %d", code)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/stacks", nil)
	req.SetBasicAuth("admin", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("with auth: %v", resp.StatusCode)
	}
}

func TestDisplayURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://x:tok@github.com/a/b.git":     "https://github.com/a/b.git",
		"https://x:pa%zz@github.com/a/b.git":   "https://github.com/a/b.git",
		"https://x:p/w@github.com/a/b.git":     "https://github.com/a/b.git",
		"https://github.com/a/b.git?token=abc": "https://github.com/a/b.git",
		"git@github.com:a/b.git":               "git@github.com:a/b.git",
	} {
		if got := displayURL(in); got != want {
			t.Errorf("displayURL(%q) = %q", in, got)
		}
	}
}
