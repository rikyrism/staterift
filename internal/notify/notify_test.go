package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rikyrism/staterift/internal/attribution"
	"github.com/rikyrism/staterift/internal/drift"
	"github.com/rikyrism/staterift/internal/store"
)

func sample(n int) Event {
	e := Event{Kind: Detected, Stack: "prod", RunID: 7, URL: "https://sr.example.com/runs/7"}
	for i := range n {
		e.Findings = append(e.Findings, store.Finding{
			Finding: drift.Finding{Address: fmt.Sprintf("aws_s3_bucket.b%d", i), Kind: drift.Modified,
				Changes: []drift.Change{{Path: "a"}, {Path: "b"}, {Path: "c"}, {Path: "d"}}},
			Attribution: &attribution.Attribution{Actor: "alice", Origin: "console"},
		})
	}
	return e
}

func TestSlackText(t *testing.T) {
	txt := SlackText(sample(12))
	for _, want := range []string{"Drift detected in *prod*: 12 resources", "<https://sr.example.com/runs/7|run 7>", "`aws_s3_bucket.b0` modified by alice via console: a, b, c, …", "…and 2 more"} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %q in:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "b10") {
		t.Error("should cap list")
	}
	if !strings.Contains(SlackText(Event{Kind: Resolved, Stack: "prod"}), "resolved") {
		t.Error("resolved text")
	}
}

func TestWebhookAndSlackPost(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = append(got, body)
		if strings.HasSuffix(r.URL.Path, "/fail") {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	m := Multi{&Webhook{URL: srv.URL + "/hook"}, &Slack{URL: srv.URL + "/slack"}}
	if err := m.Notify(context.Background(), sample(1)); err != nil {
		t.Fatal(err)
	}
	if got[0]["kind"] != Detected || got[0]["stack"] != "prod" || got[1]["text"] == nil {
		t.Fatalf("payloads = %v", got)
	}
	if err := (&Webhook{URL: srv.URL + "/fail"}).Notify(context.Background(), sample(1)); err == nil {
		t.Fatal("expected error on 500")
	}
}

func TestErrorHidesURL(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:1/services/SECRET", "http://bad host/SECRET"} {
		err := (&Slack{URL: u}).Notify(context.Background(), sample(1))
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("err = %v", err)
		}
	}
}
