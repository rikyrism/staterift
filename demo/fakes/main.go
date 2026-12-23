package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type recorded struct {
	Resource  string `json:"resource"`
	EventName string `json:"event_name"`
	Source    string `json:"event_source"`
	Actor     string `json:"actor"`
	UserAgent string `json:"user_agent"`
	SourceIP  string `json:"source_ip"`
	Time      time.Time
}

type state struct {
	mu       sync.Mutex
	events   []recorded
	webhooks []json.RawMessage
}

func main() {
	s := &state{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{$}", s.lookupEvents)
	mux.HandleFunc("POST /record", s.record)
	mux.HandleFunc("POST /webhook", s.webhook)
	mux.HandleFunc("GET /webhook", s.listWebhooks)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	addr := os.Getenv("FAKES_ADDR")
	if addr == "" {
		addr = ":4566"
	}
	log.Printf("fakes listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}

func (s *state) record(w http.ResponseWriter, r *http.Request) {
	var e recorded
	if err := json.NewDecoder(r.Body).Decode(&e); err != nil || e.Resource == "" {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	e.Time = time.Now().UTC()
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
}

func (s *state) lookupEvents(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.Header.Get("X-Amz-Target"), ".LookupEvents") {
		http.Error(w, "unsupported", http.StatusBadRequest)
		return
	}
	var in struct {
		LookupAttributes []struct {
			AttributeKey   string
			AttributeValue string
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var resource string
	for _, a := range in.LookupAttributes {
		if a.AttributeKey == "ResourceName" {
			resource = a.AttributeValue
		}
	}
	s.mu.Lock()
	matches := slices.Clone(s.events)
	s.mu.Unlock()
	slices.Reverse(matches)
	out := []map[string]any{}
	for _, e := range matches {
		if e.Resource != resource {
			continue
		}
		raw, _ := json.Marshal(map[string]any{
			"eventName":       e.EventName,
			"userAgent":       e.UserAgent,
			"sourceIPAddress": e.SourceIP,
			"readOnly":        false,
			"userIdentity":    map[string]any{"arn": e.Actor},
		})
		out = append(out, map[string]any{
			"EventName":       e.EventName,
			"EventSource":     e.Source,
			"EventTime":       float64(e.Time.UnixMilli()) / 1000,
			"CloudTrailEvent": string(raw),
		})
	}
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	_ = json.NewEncoder(w).Encode(map[string]any{"Events": out})
}

func (s *state) webhook(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.webhooks = append(s.webhooks, body)
	s.mu.Unlock()
}

func (s *state) listWebhooks(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	list := s.webhooks
	if list == nil {
		list = []json.RawMessage{}
	}
	_ = json.NewEncoder(w).Encode(list)
}
