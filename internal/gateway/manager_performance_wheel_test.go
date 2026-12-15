package gateway

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
)

func TestProcessPerformanceWheelLatency(t *testing.T) {
	t.Parallel()
	p := &processPerformance{}
	now := time.Now()
	sample := performanceTestSample()
	if !p.decode(performanceTestJSON(t, sample), now) {
		t.Fatal("legacy worker rejected")
	}
	data, err := json.Marshal(p.snapshot(now))
	if err != nil || bytes.Contains(data, []byte("wheelLatency")) {
		t.Fatalf("legacy worker exposed wheel telemetry: %s (%v)", data, err)
	}

	sample.Sequence, sample.ElapsedSeconds = 2, 6
	metric := telemetry.WheelLatencyStats{Samples: 4, P50Ms: new(11.25), P95Ms: new(22.5), Merged: 3, Timeouts: 1}
	sample.WheelLatency = &telemetry.WheelLatencySnapshot{Changed: metric, Substantial: metric}
	now = now.Add(5 * time.Second)
	if !p.decode(performanceTestJSON(t, sample), now) {
		t.Fatal("wheel summary rejected")
	}
	got := p.snapshot(now).WheelLatency
	if !reflect.DeepEqual(got, sample.WheelLatency) {
		t.Fatalf("wheel summary = %+v, want %+v", got, sample.WheelLatency)
	}
	*got.Changed.P50Ms, *got.Substantial.P95Ms, got.Substantial.Merged = 0, 0, 0
	if !reflect.DeepEqual(p.snapshot(now).WheelLatency, sample.WheelLatency) {
		t.Fatal("caller mutated cached wheel summary")
	}

	sample.Sequence, sample.ElapsedSeconds = 3, 11
	now = now.Add(5 * time.Second)
	for _, change := range []func(*telemetry.WheelLatencyStats){
		func(s *telemetry.WheelLatencyStats) { s.Samples-- },
		func(s *telemetry.WheelLatencyStats) { s.Merged-- },
		func(s *telemetry.WheelLatencyStats) { s.Timeouts-- },
		func(s *telemetry.WheelLatencyStats) { s.P95Ms = nil },
	} {
		for _, stats := range []*telemetry.WheelLatencyStats{&sample.WheelLatency.Changed, &sample.WheelLatency.Substantial} {
			change(stats)
			if p.decode(performanceTestJSON(t, sample), now) {
				t.Fatalf("accepted wheel rollback or malformed summary: %+v", stats)
			}
			*stats = metric
		}
	}
	sample.WheelLatency = nil
	if p.decode(performanceTestJSON(t, sample), now) {
		t.Fatal("wheel support disappeared within a worker generation")
	}

	metric.Samples++
	metric.P50Ms, metric.P95Ms = new(8.0), new(15.0)
	sample.WheelLatency = &telemetry.WheelLatencySnapshot{Changed: metric, Substantial: metric}
	sample.Connections, sample.Encoder, sample.ACKNanos = 0, "", 0
	if !p.decode(performanceTestJSON(t, sample), now) {
		t.Fatal("falling wheel percentiles rejected")
	}
	if got := p.snapshot(now.Add(time.Minute)); got.State != "stale" ||
		!reflect.DeepEqual(got.WheelLatency, sample.WheelLatency) {
		t.Fatalf("stale or idle sample lost wheel history: %+v", got)
	}
}
