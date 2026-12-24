package gateway

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// metrics are exposed at /backstage/metrics, behind the admin token. Labels only take
// values from the config (route, provider) or small fixed sets, so the
// number of series stays bounded. See learn/10-observability.md.
type metrics struct {
	reg      *prometheus.Registry
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	ttft     *prometheus.HistogramVec
	tokens   *prometheus.CounterVec
	cost     *prometheus.CounterVec
	attempts *prometheus.CounterVec
	inflight prometheus.Gauge
	rejected *prometheus.CounterVec
}

func newMetrics(s *Server) *metrics {
	m := &metrics{reg: prometheus.NewRegistry()}
	buckets := []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tinygw_requests_total",
		Help: "Requests by mode, route, provider and status code."}, []string{"mode", "route", "provider", "code"})
	m.duration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "tinygw_request_duration_seconds",
		Help: "Time from request start to the last byte sent.", Buckets: buckets}, []string{"mode", "route"})
	m.ttft = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "tinygw_time_to_first_token_seconds",
		Help: "Time from request start to the first streamed content.", Buckets: buckets}, []string{"route"})
	m.tokens = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tinygw_tokens_total",
		Help: "Tokens by route and direction (input, output, cached)."}, []string{"route", "direction"})
	m.cost = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tinygw_cost_usd_total",
		Help: "Estimated spend in USD by route."}, []string{"route"})
	m.attempts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tinygw_upstream_attempts_total",
		Help: "Upstream attempts by provider and outcome (ok or an error class)."}, []string{"provider", "outcome"})
	m.inflight = prometheus.NewGauge(prometheus.GaugeOpts{Name: "tinygw_inflight_requests", Help: "Requests in progress."})
	m.rejected = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tinygw_rejected_total",
		Help: "Requests refused before reaching a provider, by reason."}, []string{"reason"})
	m.reg.MustRegister(m.requests, m.duration, m.ttft, m.tokens, m.cost, m.attempts, m.inflight, m.rejected,
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "tinygw_usage_dropped_total",
			Help: "Request log rows dropped because the write queue was full."}, func() float64 { return float64(s.rec.Dropped()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "tinygw_log_dropped_total",
			Help: "Request log lines dropped because stdout was not keeping up."}, func() float64 { return float64(s.rec.LogDropped()) }),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "tinygw_body_dropped_total",
			Help: "Request bodies not stored because the write queue held too many body bytes."}, func() float64 { return float64(s.rec.BodyDropped()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "tinygw_usage_queue_length",
			Help: "Request log rows waiting to be written."}, func() float64 { return float64(s.rec.QueueLen()) }),
	)
	return m
}
