package gateway

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
)

func TestVCPUPerformanceRates(t *testing.T) {
	t.Parallel()
	p := &processPerformance{}
	now := time.Now()
	sample := performanceTestSample()
	sample.Connections, sample.Encoder, sample.ACKNanos = 0, "", 0
	base := uint64(42)
	idle := telemetry.VCPUCounters{CPUTimeNS: &base, Exits: &base, HaltAttemptedPoll: &base, HaltSuccessfulPoll: &base}
	sample.VCPUStats = &telemetry.VCPUSnapshot{
		Generation: 1,
		CPUs: []telemetry.VCPUCounters{
			{
				CPUTimeNS: &base, UserspaceReturns: &base, Exits: &base, IOExits: &base,
				MMIOExits: &base, IRQExits: &base, IRQInjections: &base, HaltExits: &base,
				HaltPollSuccessNS: &base, HaltPollFailNS: &base, HaltWaitNS: &base,
				HaltAttemptedPoll: &base, HaltSuccessfulPoll: &base,
			},
			idle,
		},
	}
	if !p.decode(performanceTestJSON(t, sample), now) {
		t.Fatal("baseline rejected")
	}
	if got := p.snapshot(now).VCPUStats; !reflect.DeepEqual(got, []VCPUPerformance{{ID: 0}, {ID: 1}}) {
		t.Fatalf("first observation should only identify CPUs: %+v", got)
	}
	// Delayed delivery and dropped packets must use worker elapsed time.
	sample.Sequence, sample.ElapsedSeconds = 4, 11
	sample.VCPUStats.CPUs[0] = telemetry.VCPUCounters{
		CPUTimeNS: new(base + 7_500_000_000), UserspaceReturns: new(base + 5),
		Exits: new(base + 6000), IOExits: new(base + 1), MMIOExits: new(base + 4),
		IRQExits: new(base + 1000), IRQInjections: new(base + 2000), HaltExits: new(base + 800),
		HaltPollSuccessNS: new(base + 15_000_000), HaltPollFailNS: new(base + 20_000_000),
		HaltWaitNS: new(base + 2_500_000_000), HaltAttemptedPoll: new(base + 400), HaltSuccessfulPoll: new(base + 100),
	}
	if !p.decode(performanceTestJSON(t, sample), now.Add(20*time.Second)) {
		t.Fatal("second sample rejected")
	}
	want := []VCPUPerformance{
		{
			ID: 0, CPUPercent: new(75.0), UserspaceReturnsPerSecond: new(0.5),
			ExitsPerSecond: new(600.0), IOExitsPerSecond: new(0.1), MMIOExitsPerSecond: new(0.4),
			IRQExitsPerSecond: new(100.0), IRQInjectionsPerSecond: new(200.0), HaltExitsPerSecond: new(80.0),
			HaltPollMsPerSecond: new(3.5), HaltPollFailMsPerSecond: new(2.0),
			HaltWaitMsPerSecond: new(250.0), HaltPollSuccessPercent: new(25.0),
		},
		{ID: 1, CPUPercent: new(0.0), ExitsPerSecond: new(0.0)},
	}
	got := p.snapshot(now.Add(20 * time.Second))
	if !reflect.DeepEqual(got.VCPUStats, want) {
		t.Fatalf("vCPU rates = %+v, want %+v", got.VCPUStats, want)
	}
	*got.VCPUStats[0].CPUPercent, got.VCPUStats[1].ID = 0, 42
	stale := p.snapshot(now.Add(40 * time.Second))
	if stale.State != "stale" || !reflect.DeepEqual(stale.VCPUStats, want) {
		t.Fatal("stale snapshot lost rates or shared caller-owned fields")
	}
}

func TestVCPUPerformanceBaselines(t *testing.T) {
	t.Parallel()
	sample := performanceTestSample()
	p := &processPerformance{}
	now := time.Now()
	check := func(stats *telemetry.VCPUSnapshot, want []VCPUPerformance) {
		t.Helper()
		sample.VCPUStats = stats
		if !p.decode(performanceTestJSON(t, sample), now) {
			t.Fatalf("sample %d rejected", sample.Sequence)
		}
		got := p.snapshot(now)
		if got.State != "live" || got.FramesSent != sample.FramesSent || !reflect.DeepEqual(got.VCPUStats, want) {
			t.Fatalf("sample %d lost metrics or produced invalid rates: %+v", sample.Sequence, got)
		}
		sample.Sequence++
		sample.ElapsedSeconds += 5
		sample.FramesSent += 10
		now = now.Add(5 * time.Second)
	}
	check(nil, nil) // Older worker.
	base := uint64(100)
	stats := &telemetry.VCPUSnapshot{Generation: 1, CPUs: []telemetry.VCPUCounters{{Exits: &base}}}
	check(stats, []VCPUPerformance{{}})
	stats.Generation++
	stats.CPUs[0] = telemetry.VCPUCounters{
		Exits: new(base + 20), HaltPollSuccessNS: &base, HaltPollFailNS: &base,
		HaltAttemptedPoll: &base, HaltSuccessfulPoll: &base, CPUTimeNS: &base,
	}
	check(stats, []VCPUPerformance{{}}) // Increasing counter across a firmware reset.
	stats.CPUs[0] = telemetry.VCPUCounters{
		Exits: &base, HaltPollFailNS: new(base + 10_000_000), // Rollback and missing counter.
		HaltAttemptedPoll: new(base + 1), HaltSuccessfulPoll: new(base + 2), // Inconsistent poll counts.
		CPUTimeNS: new(base + 5_000_000_001),
	}
	check(stats, []VCPUPerformance{{HaltPollFailMsPerSecond: new(2.0), CPUPercent: new(100.0)}})
	stats.CPUs[0] = telemetry.VCPUCounters{Exits: new(base + 10), HaltPollSuccessNS: &base}
	check(stats, []VCPUPerformance{{ExitsPerSecond: new(2.0)}})
	stats.CPUs = append(stats.CPUs, telemetry.VCPUCounters{})
	check(stats, []VCPUPerformance{{ID: 0}, {ID: 1}})
	check(nil, nil) // Optional sampler detached.
}

func TestManagerPerformanceVCPUCount(t *testing.T) {
	t.Parallel()
	record := VM{ID: strings.Repeat("a", 26), Owner: "alice", State: "running"}
	v := newManagedVM(record)
	v.run = &managedProcess{done: make(chan struct{}), performance: &processPerformance{}}
	v.publish()
	m := &Manager{
		ctx: t.Context(), vms: map[string]*managedVM{record.ID: v},
		config: ManagerConfig{CPUs: 2},
	}
	sample := performanceTestSample()
	sample.VCPUStats = &telemetry.VCPUSnapshot{Generation: 1, CPUs: make([]telemetry.VCPUCounters, 3)}
	if !v.run.performance.decode(performanceTestJSON(t, sample), time.Now()) {
		t.Fatal("sample rejected")
	}
	got, err := m.Performance(t.Context(), record.Owner, record.ID)
	if err != nil || got.VCPUs != 2 || got.VCPUStats != nil || got.FramesSent != sample.FramesSent {
		t.Fatalf("misreported vCPU count or lost unrelated data: %+v, %v", got, err)
	}
}
