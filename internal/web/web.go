package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/rikyrism/staterift/internal/config"
	"github.com/rikyrism/staterift/internal/metrics"
	"github.com/rikyrism/staterift/internal/service"
	"github.com/rikyrism/staterift/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

type Service interface {
	Config() *config.Config
	Trigger(ctx context.Context, stack, trigger string) (int64, error)
	Busy(stack string) bool
}

type Handler struct {
	svc   Service
	store *store.Store
	log   *slog.Logger
	pages map[string]*template.Template
}

type StackView struct {
	Name     string     `json:"name"`
	Tool     string     `json:"tool"`
	Schedule string     `json:"schedule,omitempty"`
	Source   string     `json:"source"`
	Running  bool       `json:"running"`
	LastRun  *store.Run `json:"last_run,omitempty"`
}

func New(svc Service, st *store.Store, log *slog.Logger) (http.Handler, error) {
	h := &Handler{svc: svc, store: st, log: log, pages: map[string]*template.Template{}}
	funcs := template.FuncMap{"ago": ago, "fmtTime": fmtTime, "duration": duration}
	for _, p := range []string{"index", "stack", "run"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+p+".html")
		if err != nil {
			return nil, err
		}
		h.pages[p] = t
	}
	static, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.healthz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{}))

	app := http.NewServeMux()
	app.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	app.HandleFunc("GET /{$}", h.index)
	app.HandleFunc("GET /stacks/{name}", h.stack)
	app.HandleFunc("POST /stacks/{name}/run", h.runForm)
	app.HandleFunc("GET /runs/{id}", h.run)
	app.HandleFunc("GET /api/v1/stacks", h.apiStacks)
	app.HandleFunc("GET /api/v1/stacks/{name}/runs", h.apiRuns)
	app.HandleFunc("POST /api/v1/stacks/{name}/run", h.apiTrigger)
	app.HandleFunc("GET /api/v1/runs/{id}", h.apiRun)

	auth := svc.Config().Server.BasicAuth
	mux.Handle("/", sameOrigin(basicAuth(auth, app)))
	return securityHeaders(mux), nil
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	if err := h.store.Ping(r.Context()); err != nil {
		http.Error(w, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

func (h *Handler) stacks(ctx context.Context) ([]StackView, error) {
	cfg := h.svc.Config()
	out := make([]StackView, 0, len(cfg.Stacks))
	for _, s := range cfg.Stacks {
		last, err := h.store.LastFinished(ctx, s.Name)
		if err != nil {
			return nil, err
		}
		out = append(out, StackView{Name: s.Name, Tool: s.Tool, Schedule: s.Schedule, Source: source(s), Running: h.svc.Busy(s.Name), LastRun: last})
	}
	return out, nil
}

func (h *Handler) index(w http.ResponseWriter, r *http.Request) {
	views, err := h.stacks(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	h.render(w, "index", map[string]any{"Stacks": views})
}

func (h *Handler) stack(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	s := h.svc.Config().Stack(name)
	if s == nil {
		http.NotFound(w, r)
		return
	}
	runs, err := h.store.Runs(r.Context(), name, 50)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.render(w, "stack", map[string]any{
		"Stack":   StackView{Name: s.Name, Tool: s.Tool, Schedule: s.Schedule, Source: source(*s), Running: h.svc.Busy(name)},
		"Runs":    runs,
		"Message": r.URL.Query().Get("msg"),
	})
}

func (h *Handler) runForm(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	_, err := h.svc.Trigger(r.Context(), name, "manual")
	msg := "Check started."
	switch {
	case errors.Is(err, service.ErrUnknownStack):
		http.NotFound(w, r)
		return
	case errors.Is(err, service.ErrBusy):
		msg = "A check is already running."
	case err != nil:
		h.fail(w, err)
		return
	}
	http.Redirect(w, r, "/stacks/"+url.PathEscape(name)+"?msg="+url.QueryEscape(msg), http.StatusSeeOther)
}

func (h *Handler) run(w http.ResponseWriter, r *http.Request) {
	run, findings, ok := h.loadRun(w, r)
	if !ok {
		return
	}
	h.render(w, "run", map[string]any{"Run": run, "Findings": findings})
}

func (h *Handler) apiStacks(w http.ResponseWriter, r *http.Request) {
	views, err := h.stacks(r.Context())
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stacks": views})
}

func (h *Handler) apiRuns(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if h.svc.Config().Stack(name) == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown stack"})
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	runs, err := h.store.Runs(r.Context(), name, limit)
	if err != nil {
		h.fail(w, err)
		return
	}
	if runs == nil {
		runs = []store.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (h *Handler) apiTrigger(w http.ResponseWriter, r *http.Request) {
	id, err := h.svc.Trigger(r.Context(), r.PathValue("name"), "api")
	switch {
	case errors.Is(err, service.ErrUnknownStack):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	case errors.Is(err, service.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case err != nil:
		h.fail(w, err)
	default:
		writeJSON(w, http.StatusAccepted, map[string]any{"run_id": id})
	}
}

func (h *Handler) apiRun(w http.ResponseWriter, r *http.Request) {
	run, findings, ok := h.loadRun(w, r)
	if !ok {
		return
	}
	if findings == nil {
		findings = []store.Finding{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "findings": findings})
}

func (h *Handler) loadRun(w http.ResponseWriter, r *http.Request) (*store.Run, []store.Finding, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return nil, nil, false
	}
	run, err := h.store.Run(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return nil, nil, false
	}
	if err != nil {
		h.fail(w, err)
		return nil, nil, false
	}
	findings, err := h.store.Findings(r.Context(), id)
	if err != nil {
		h.fail(w, err)
		return nil, nil, false
	}
	return run, findings, true
}

func (h *Handler) render(w http.ResponseWriter, page string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := h.pages[page].Execute(w, data); err != nil {
		h.log.Error("render", "page", page, "err", err)
	}
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	h.log.Error("request", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func source(s config.Stack) string {
	if s.Source.Git != nil {
		u := displayURL(s.Source.Git.URL)
		return u + "//" + s.Source.Git.Path + "@" + s.Source.Git.Ref
	}
	return s.Source.Local
}

func displayURL(raw string) string {
	raw, _, _ = strings.Cut(raw, "?")
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return raw
	}
	if i := strings.LastIndex(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	return scheme + "://" + rest
}

func basicAuth(a config.BasicAuth, next http.Handler) http.Handler {
	if a.User == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(u), []byte(a.User)) != 1 || subtle.ConstantTimeCompare([]byte(p), []byte(a.Password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="staterift"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" {
				u, err := url.Parse(o)
				if err != nil || u.Host != r.Host {
					http.Error(w, "cross-origin request rejected", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m ago"
	case d < 48*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h ago"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d ago"
}

func fmtTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

func duration(start time.Time, end *time.Time) string {
	return end.Sub(start).Round(time.Second).String()
}
