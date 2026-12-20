package server

import (
	"context"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/johnbuluba/stonksnitch/internal/engine"
)

// Metrics holds stonksnitch's Prometheus metrics. It receives the engine's
// hooks and the broker clients' observations; the gauges that describe the
// current state of each connection are set from the engine's statuses at
// scrape time, so that they are right after a restart too.
//
// Label values are connection names, kinds, classes and the like only:
// never account ids, symbols or raw request paths.
// overviewEvery is how often the reconciliation gauge is refreshed.
const overviewEvery = time.Minute

type Metrics struct {
	dataMu          sync.Mutex
	dataAt          time.Time
	normaliseErrors *prometheus.GaugeVec
	unknownRows     *prometheus.GaugeVec
	reconciliation  *prometheus.GaugeVec
	buildInfo       *prometheus.GaugeVec
	configured      *prometheus.GaugeVec
	lastSuccess     *prometheus.GaugeVec
	lastRun         *prometheus.GaugeVec
	lastRunOK       *prometheus.GaugeVec
	failing         *prometheus.GaugeVec
	consecutive     *prometheus.GaugeVec
	running         *prometheus.GaugeVec
	rawDocuments    *prometheus.GaugeVec
	rawBytes        *prometheus.GaugeVec
	keyExpiry       *prometheus.GaugeVec
	runsTotal       *prometheus.CounterVec
	syncDuration    *prometheus.HistogramVec
	rawNewTotal     *prometheus.CounterVec
	brokerRequests  *prometheus.CounterVec
	brokerDuration  *prometheus.HistogramVec
	brokerRetries   *prometheus.CounterVec
	schedulerTick   prometheus.Gauge
	httpRequests    *prometheus.CounterVec
	sinkUsable      *prometheus.GaugeVec
	sinkRuns        *prometheus.CounterVec
	sinkLastOK      *prometheus.GaugeVec
	sinkLastSuccess *prometheus.GaugeVec
	databaseUp      prometheus.Gauge
	interval        *prometheus.GaugeVec
	stateGauges     []*prometheus.GaugeVec
}

// NewMetrics creates the metrics and registers them.
func NewMetrics(reg prometheus.Registerer, version string) *Metrics {
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "stonksnitch_" + name, Help: help}, labels)
	}
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "stonksnitch_" + name, Help: help}, labels)
	}
	m := &Metrics{
		buildInfo:    gauge("build_info", "Always 1; the version is in the label.", "version"),
		configured:   gauge("connection_configured", "1 when the connection can be synced, 0 when it is not configured or invalid.", "connection", "kind"),
		lastSuccess:  gauge("sync_last_success_timestamp_seconds", "Start of the last successful sync.", "connection"),
		lastRun:      gauge("sync_last_run_timestamp_seconds", "Start of the last sync.", "connection"),
		lastRunOK:    gauge("sync_last_run_ok", "1 when the last sync succeeded, 0 when it failed.", "connection"),
		failing:      gauge("sync_failing", "1 while the last sync failed, labelled with why: auth, rate_limited, unavailable, bad_response, config or internal.", "connection", "class"),
		consecutive:  gauge("sync_consecutive_failures", "Failed syncs since the last successful one.", "connection"),
		running:      gauge("sync_running", "1 while a sync is in progress.", "connection"),
		rawDocuments: gauge("raw_documents", "Stored raw documents.", "connection"),
		rawBytes:     gauge("raw_bytes", "Size of the stored raw documents.", "connection"),
		keyExpiry:    gauge("connection_key_expiry_timestamp_seconds", "When the broker key expires, from the setting key_expires_on.", "connection"),
		interval:     gauge("sync_interval_seconds", "How often the connection is synced, from its interval.", "connection"),
		runsTotal:    counter("sync_runs_total", "Finished syncs; result is ok or the failure class.", "connection", "result"),
		syncDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "stonksnitch_sync_duration_seconds", Help: "How long a sync took.",
			Buckets: []float64{1, 2, 5, 10, 30, 60, 120, 300, 600},
		}, []string{"connection"}),
		rawNewTotal:    counter("raw_documents_new_total", "Raw documents stored for the first time.", "connection"),
		brokerRequests: counter("broker_requests_total", "Requests sent to brokers, every attempt counted; status is the HTTP code or error.", "kind", "method", "status"),
		brokerDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "stonksnitch_broker_request_duration_seconds", Help: "How long a broker took to answer.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"kind"}),
		brokerRetries: counter("broker_retries_total", "Broker requests retried; reason is 429, 5xx or network.", "kind", "reason"),
		schedulerTick: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "stonksnitch_scheduler_last_tick_timestamp_seconds", Help: "Last time the scheduler looked for due connections.",
		}),
		httpRequests:    counter("http_requests_total", "Requests to stonksnitch's own HTTP server, by route pattern.", "route", "status"),
		sinkUsable:      gauge("sink_usable", "1 when the sink can run, 0 when its configuration is incomplete or wrong.", "sink", "kind"),
		sinkRuns:        counter("sink_runs_total", "Finished runs of a sink; result is ok or failed.", "sink", "result"),
		sinkLastOK:      gauge("sink_last_run_ok", "1 when the sink's last run succeeded, 0 when it failed.", "sink"),
		sinkLastSuccess: gauge("sink_last_success_timestamp_seconds", "When the sink last ran without an error.", "sink"),
	}
	m.normaliseErrors = gauge("normalise_errors", "Stored broker answers that could not be turned into records.", "connection")
	m.unknownRows = gauge("unknown_rows", "Rows kept as OTHER because their type is not known.", "connection")
	m.reconciliation = gauge("reconciliation_difference_ratio", "What was read (positions plus cash) minus the broker's own account total, as a fraction of that total; the largest of the connection's accounts.", "connection")
	reg.MustRegister(m.normaliseErrors, m.unknownRows, m.reconciliation)
	m.databaseUp = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "stonksnitch_database_up", Help: "1 when the database answered at the last scrape, 0 when not; the other gauges keep their last values then.",
	})
	reg.MustRegister(m.databaseUp)
	m.stateGauges = []*prometheus.GaugeVec{m.configured, m.lastSuccess, m.lastRun, m.lastRunOK, m.failing,
		m.consecutive, m.running, m.rawDocuments, m.rawBytes, m.keyExpiry, m.interval}
	reg.MustRegister(m.buildInfo, m.runsTotal, m.syncDuration, m.rawNewTotal, m.brokerRequests,
		m.brokerDuration, m.brokerRetries, m.schedulerTick, m.httpRequests, m.sinkUsable, m.sinkRuns, m.sinkLastOK, m.sinkLastSuccess)
	for _, g := range m.stateGauges {
		reg.MustRegister(g)
	}
	m.buildInfo.WithLabelValues(version).Set(1)
	return m
}

// Hooks returns the callbacks for the engine.
func (m *Metrics) Hooks() engine.Hooks {
	return engine.Hooks{
		RunFinished: func(conn, _ string, ok bool, class string, d time.Duration, docsNew int) {
			result := "ok"
			if !ok {
				result = class
			}
			m.runsTotal.WithLabelValues(conn, result).Inc()
			m.syncDuration.WithLabelValues(conn).Observe(d.Seconds())
			m.rawNewTotal.WithLabelValues(conn).Add(float64(docsNew))
		},
		Tick: func(now time.Time) { m.schedulerTick.Set(float64(now.Unix())) },
	}
}

// SinkConfigured records whether a sink can run.
func (m *Metrics) SinkConfigured(name, kind string, usable bool) {
	v := 0.0
	if usable {
		v = 1
	}
	m.sinkUsable.WithLabelValues(name, kind).Set(v)
}

// SinkFinished records a run of a sink.
func (m *Metrics) SinkFinished(name, _ string, ok bool, _ time.Duration) {
	result, v := "failed", 0.0
	if ok {
		result, v = "ok", 1
		m.sinkLastSuccess.WithLabelValues(name).SetToCurrentTime()
	}
	m.sinkRuns.WithLabelValues(name, result).Inc()
	m.sinkLastOK.WithLabelValues(name).Set(v)
}

// BrokerRequest implements source.Observer.
func (m *Metrics) BrokerRequest(kind, method string, status int, d time.Duration) {
	label := "error"
	if status != 0 {
		label = strconv.Itoa(status)
	}
	m.brokerRequests.WithLabelValues(kind, method, label).Inc()
	m.brokerDuration.WithLabelValues(kind).Observe(d.Seconds())
}

// BrokerRetry implements source.Observer.
func (m *Metrics) BrokerRetry(kind, reason string) {
	m.brokerRetries.WithLabelValues(kind, reason).Inc()
}

func (m *Metrics) httpRequest(route string, status int) {
	m.httpRequests.WithLabelValues(route, strconv.Itoa(status)).Inc()
}

// setState replaces the per-connection gauges with the current statuses.
// rawBytes maps a connection to the size of its stored documents.
func (m *Metrics) setState(statuses []engine.Status, rawBytes map[string]int64) {
	for _, g := range m.stateGauges {
		g.Reset()
	}
	for _, st := range statuses {
		name := st.Name
		m.configured.WithLabelValues(name, st.Kind).Set(b2f(st.Problem == ""))
		m.running.WithLabelValues(name).Set(b2f(st.Running))
		m.rawDocuments.WithLabelValues(name).Set(float64(st.RawCount))
		m.rawBytes.WithLabelValues(name).Set(float64(rawBytes[name]))
		m.consecutive.WithLabelValues(name).Set(float64(st.ConsecutiveFailures))
		if st.LastOK != nil {
			m.lastSuccess.WithLabelValues(name).Set(float64(st.LastOK.Unix()))
		}
		if st.LastRun != nil {
			m.lastRun.WithLabelValues(name).Set(float64(st.LastRun.StartedAt.Unix()))
			if st.LastRun.OK != nil {
				m.lastRunOK.WithLabelValues(name).Set(b2f(*st.LastRun.OK))
			}
		}
		if st.ErrorClass != "" {
			m.failing.WithLabelValues(name, st.ErrorClass).Set(1)
		}
		if st.KeyExpiresOn != nil {
			m.keyExpiry.WithLabelValues(name).Set(float64(st.KeyExpiresOn.Unix()))
		}
		if st.Interval > 0 {
			m.interval.WithLabelValues(name).Set(st.Interval.Seconds())
		}
	}
}

// setData refreshes the gauges about the normalised data. No amount of
// money is ever exported: the reconciliation is a ratio.
func (m *Metrics) setData(ctx context.Context, data Data) {
	if stats, err := data.NormaliseStats(ctx); err == nil {
		m.normaliseErrors.Reset()
		m.unknownRows.Reset()
		for conn, st := range stats {
			m.normaliseErrors.WithLabelValues(conn).Set(float64(st.Errors))
			m.unknownRows.WithLabelValues(conn).Set(float64(st.Unknown))
		}
	}
	// The overview is a heavier query than a scrape deserves every few
	// seconds: its figures change with a sync, not by the second.
	m.dataMu.Lock()
	fresh := time.Since(m.dataAt) < overviewEvery
	if !fresh {
		m.dataAt = time.Now()
	}
	m.dataMu.Unlock()
	if fresh {
		return
	}
	if rows, err := data.Overview(ctx, nil); err == nil {
		// One figure per connection, the account that is furthest off:
		// an account number identifies a person and is never a label.
		worst := map[string]float64{}
		for _, r := range rows {
			if r.DifferenceRatio == nil {
				continue
			}
			ratio, err := strconv.ParseFloat(*r.DifferenceRatio, 64)
			if err != nil {
				continue
			}
			if current, seen := worst[r.Connection]; !seen || math.Abs(ratio) > math.Abs(current) {
				worst[r.Connection] = ratio
			}
		}
		m.reconciliation.Reset()
		for conn, ratio := range worst {
			m.reconciliation.WithLabelValues(conn).Set(ratio)
		}
	}
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// setDatabaseUp records whether the database answered.
func (m *Metrics) setDatabaseUp(up bool) { m.databaseUp.Set(b2f(up)) }
