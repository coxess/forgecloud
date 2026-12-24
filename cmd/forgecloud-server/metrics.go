package main

import (
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/coxess/forgecloud/internal/shared/version"
)

// serverMetrics are served on the internal metrics listener. No label holds an
// identifier.
type serverMetrics struct {
	registry *prometheus.Registry
	requests *prometheus.HistogramVec
}

func newMetrics(agents func() int, pool func() *pgxpool.Stat) *serverMetrics {
	m := &serverMetrics{
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "forgecloud_http_request_duration_seconds",
			Help:    "Duration of HTTP requests by route.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "route", "code"}),
	}
	build := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "forgecloud_build_info", Help: "The running version, always 1.",
		ConstLabels: prometheus.Labels{"version": version.Version},
	})
	build.Set(1)
	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		build,
		m.requests,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "forgecloud_agents_connected", Help: "Agents with an open stream.",
		}, func() float64 { return float64(agents()) }),
	)
	if pool != nil {
		gauge := func(state string, value func(*pgxpool.Stat) int32) prometheus.Collector {
			return prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name: "forgecloud_db_connections", Help: "Database pool connections by state.",
				ConstLabels: prometheus.Labels{"state": state},
			}, func() float64 { return float64(value(pool())) })
		}
		m.registry.MustRegister(
			gauge("acquired", (*pgxpool.Stat).AcquiredConns),
			gauge("idle", (*pgxpool.Stat).IdleConns),
			gauge("constructing", (*pgxpool.Stat).ConstructingConns),
			prometheus.NewGaugeFunc(prometheus.GaugeOpts{
				Name: "forgecloud_db_connections_max", Help: "Size limit of the database pool.",
			}, func() float64 { return float64(pool().MaxConns()) }),
			prometheus.NewCounterFunc(prometheus.CounterOpts{
				Name: "forgecloud_db_acquire_waits_total", Help: "Acquires that waited because the pool was empty.",
			}, func() float64 { return float64(pool().EmptyAcquireCount()) }),
		)
	}
	return m
}

func (m *serverMetrics) observe(method, route string, status int, duration time.Duration) {
	m.requests.WithLabelValues(method, route, strconv.Itoa(status)).Observe(duration.Seconds())
}

func (m *serverMetrics) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{}))
	return mux
}
