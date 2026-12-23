package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

var (
	Registry = prometheus.NewRegistry()

	drifted = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "staterift_stack_drifted",
		Help: "1 if the last successful check of the stack found drift.",
	}, []string{"stack"})
	findings = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "staterift_stack_findings",
		Help: "Drifted resources found by the last successful check.",
	}, []string{"stack"})
	checks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "staterift_checks_total",
		Help: "Drift checks by result.",
	}, []string{"stack", "status"})
	duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "staterift_check_duration_seconds",
		Help:    "Duration of drift checks.",
		Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1200},
	}, []string{"stack"})
	lastCheck = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "staterift_last_check_timestamp_seconds",
		Help: "Unix time of the last finished check.",
	}, []string{"stack"})
	lastFailed = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "staterift_last_check_failed",
		Help: "1 if the most recent check of the stack failed.",
	}, []string{"stack"})
	notifyFailures = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "staterift_notify_failures_total",
		Help: "Notifications that failed to send.",
	})
)

func init() {
	Registry.MustRegister(drifted, findings, checks, duration, lastCheck, lastFailed, notifyFailures,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
}

func Observe(stack, status string, took time.Duration, found int) {
	checks.WithLabelValues(stack, status).Inc()
	duration.WithLabelValues(stack).Observe(took.Seconds())
	lastCheck.WithLabelValues(stack).SetToCurrentTime()
	setFailed(stack, status == "error")
	if status != "error" {
		setFindings(stack, found)
	}
}

func Init(stack string) {
	for _, status := range []string{"clean", "drifted", "error"} {
		checks.WithLabelValues(stack, status)
	}
}

func RestoreLast(stack string, at time.Time, failed bool) {
	lastCheck.WithLabelValues(stack).Set(float64(at.Unix()))
	setFailed(stack, failed)
}

func RestoreFindings(stack string, found int) { setFindings(stack, found) }

func setFailed(stack string, failed bool) {
	v := 0.0
	if failed {
		v = 1
	}
	lastFailed.WithLabelValues(stack).Set(v)
}

func setFindings(stack string, found int) {
	d := 0.0
	if found > 0 {
		d = 1
	}
	drifted.WithLabelValues(stack).Set(d)
	findings.WithLabelValues(stack).Set(float64(found))
}

func NotifyFailed() { notifyFailures.Inc() }
