package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/rikyrism/staterift/internal/store"
)

const (
	Detected = "drift_detected"
	Changed  = "drift_changed"
	Resolved = "drift_resolved"

	maxListed = 10
)

type Event struct {
	Kind     string          `json:"kind"`
	Stack    string          `json:"stack"`
	RunID    int64           `json:"run_id"`
	URL      string          `json:"url,omitempty"`
	Findings []store.Finding `json:"findings"`
}

type Notifier interface {
	Notify(ctx context.Context, e Event) error
}

type Multi []Notifier

func (m Multi) Notify(ctx context.Context, e Event) error {
	var errs []error
	for _, n := range m {
		errs = append(errs, n.Notify(ctx, e))
	}
	return errors.Join(errs...)
}

type Webhook struct {
	URL    string
	Client *http.Client
}

func (w *Webhook) Notify(ctx context.Context, e Event) error {
	return post(ctx, w.Client, w.URL, e)
}

type Slack struct {
	URL    string
	Client *http.Client
}

func (s *Slack) Notify(ctx context.Context, e Event) error {
	return post(ctx, s.Client, s.URL, map[string]string{"text": SlackText(e)})
}

func SlackText(e Event) string {
	var b strings.Builder
	switch e.Kind {
	case Resolved:
		fmt.Fprintf(&b, ":white_check_mark: Drift resolved in *%s*", e.Stack)
	case Changed:
		fmt.Fprintf(&b, ":warning: Drift changed in *%s*: %d resources", e.Stack, len(e.Findings))
	default:
		fmt.Fprintf(&b, ":rotating_light: Drift detected in *%s*: %d resources", e.Stack, len(e.Findings))
	}
	if e.URL != "" {
		fmt.Fprintf(&b, " (<%s|run %d>)", e.URL, e.RunID)
	}
	for i, f := range e.Findings {
		if i == maxListed {
			fmt.Fprintf(&b, "\n…and %d more", len(e.Findings)-maxListed)
			break
		}
		fmt.Fprintf(&b, "\n• `%s` %s", f.Address, f.Kind)
		if a := f.Attribution; a != nil {
			fmt.Fprintf(&b, " by %s via %s", a.Actor, a.Origin)
		}
		if len(f.Changes) > 0 {
			paths := make([]string, 0, 3)
			for j, c := range f.Changes {
				if j == 3 {
					paths = append(paths, "…")
					break
				}
				paths = append(paths, c.Path)
			}
			fmt.Fprintf(&b, ": %s", strings.Join(paths, ", "))
		}
	}
	return b.String()
}

func post(ctx context.Context, client *http.Client, url string, body any) error {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return errors.New("notify: invalid URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "staterift")
	resp, err := client.Do(req)
	if err != nil {
		var ue *neturl.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("notify %s: %w", req.URL.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("notify %s: status %d", req.URL.Host, resp.StatusCode)
	}
	return nil
}
