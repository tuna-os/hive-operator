package controller

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	hivev1 "github.com/tuna-os/hive-operator/api/v1alpha1"
	"github.com/tuna-os/hive-operator/internal/metrics"
)

func TestPublishAgentMetricsKeepsOtherSpokes(t *testing.T) {
	metrics.AgentIdleSeconds.Reset()
	metrics.AgentPaused.Reset()
	t.Cleanup(func() { metrics.AgentIdleSeconds.Reset(); metrics.AgentPaused.Reset() })

	a := func(model, trig string) []hivev1.AgentState {
		return []hivev1.AgentState{{Name: "scanner", Backend: "b", Model: model, Paused: trig != "", PausedTrigger: trig}}
	}
	ages := map[string]int64{"scanner": 5}
	publishAgentMetrics("school", a("m1", ""), ages)
	publishAgentMetrics("reef", a("m1", "manual"), ages)
	if n := countSeries(metrics.AgentIdleSeconds); n != 2 {
		t.Fatalf("want 2 idle series after two spokes, got %d", n)
	}
	// Re-reconcile reef with a new model and trigger: stale tuples go, school stays.
	publishAgentMetrics("reef", a("m2", "startup"), ages)
	if n := countSeries(metrics.AgentIdleSeconds); n != 2 {
		t.Fatalf("want 2 idle series, got %d", n)
	}
	if n := countSeries(metrics.AgentPaused); n != 2 {
		t.Fatalf("want 2 paused series, got %d", n)
	}
	if v := gaugeValue(t, metrics.AgentIdleSeconds.WithLabelValues("school", "scanner", "b", "m1")); v != 5 {
		t.Fatalf("school idle lost: %v", v)
	}
	if countSeries(metrics.AgentIdleSeconds) != 2 {
		t.Fatal("WithLabelValues recreated a stale series")
	}
}

func countSeries(c prometheus.Collector) int {
	ch := make(chan prometheus.Metric, 64)
	c.Collect(ch)
	close(ch)
	n := 0
	for range ch {
		n++
	}
	return n
}

func gaugeValue(t *testing.T, g prometheus.Gauge) float64 {
	t.Helper()
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}
