package gateway

import (
	"reflect"
	"testing"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
)

func TestMemoryPerformanceMappings(t *testing.T) {
	t.Parallel()
	previous := telemetry.Snapshot{}
	check := func(m *telemetry.PageMappings, want *VMMemoryPerformance) {
		t.Helper()
		current := telemetry.Snapshot{VCPUStats: &telemetry.VCPUSnapshot{Mappings: m}}
		got := memoryPerformance(previous, current, nil)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("mapping stats = %+v want %+v", got, want)
		}
	}
	check(nil, nil)
	zero := new(uint64(0))
	check(&telemetry.PageMappings{Pages4K: zero, Pages1G: zero},
		&VMMemoryPerformance{Pages4K: zero, Pages1G: zero})
	check(&telemetry.PageMappings{Pages4K: zero, Pages2M: zero, Pages1G: zero},
		&VMMemoryPerformance{Pages4K: zero, Pages2M: zero, Pages1G: zero, MappedBytes: zero})
	// 1 GiB of small pages, 1 GiB of 2 MiB pages and two 1 GiB mappings.
	small, medium, large := uint64(1<<18), uint64(512), uint64(2)
	check(&telemetry.PageMappings{Pages4K: &small, Pages2M: &medium, Pages1G: &large},
		&VMMemoryPerformance{
			Pages4K: &small, Pages2M: &medium, Pages1G: &large,
			MappedBytes: new(uint64(4 << 30)), HugePagePercent: new(75.0),
		})
}

func TestMemoryPerformanceIntervals(t *testing.T) {
	t.Parallel()
	p := &processPerformance{}
	now := time.Now()
	s := performanceTestSample()
	if s.MinorFaults != nil || s.MajorFaults != nil {
		t.Fatal("expected legacy sample")
	}
	check := func(want *VMMemoryPerformance) VMPerformance {
		t.Helper()
		if !p.decode(performanceTestJSON(t, s), now) {
			t.Fatalf("rejected sample %d", s.Sequence)
		}
		got := p.snapshot(now)
		if !reflect.DeepEqual(got.MemoryStats, want) {
			t.Fatalf("memory stats for sample %d = %+v want %+v", s.Sequence, got.MemoryStats, want)
		}
		s.Sequence++
		s.ElapsedSeconds += 5
		now = now.Add(5 * time.Second)

		return got
	}
	check(nil)
	value := func(n uint64) *uint64 { return &n }
	cpu := func(taken, fixed, tlb uint64) telemetry.VCPUCounters {
		return telemetry.VCPUCounters{PFTaken: &taken, PFFixed: &fixed, TLBFlush: &tlb}
	}
	s.MinorFaults, s.MajorFaults = value(100), value(12)
	s.VCPUStats = &telemetry.VCPUSnapshot{
		Generation: 1, CPUs: []telemetry.VCPUCounters{cpu(10, 8, 7), cpu(20, 18, 4)},
		Mappings: &telemetry.PageMappings{Pages4K: value(111)},
	}
	first := check(&VMMemoryPerformance{Pages4K: value(111)})
	*first.MemoryStats.Pages4K = 0
	if *p.snapshot(now).MemoryStats.Pages4K != 111 {
		t.Fatal("caller mutated the worker gauges")
	}
	s.MinorFaults = value(105)
	s.VCPUStats.Mappings.Pages4K = value(101) // Gauges may fall.
	s.VCPUStats.CPUs = []telemetry.VCPUCounters{cpu(15, 10, 7), cpu(30, 26, 6)}
	next := check(&VMMemoryPerformance{
		Pages4K: value(101), MinorFaultsPerSecond: new(1.0), MajorFaultsPerSecond: new(0.0),
		KVMFaultsPerSecond: new(3.0), KVMFixedFaultsPerSecond: new(2.0), TLBFlushesPerSecond: new(0.4),
	})
	if *next.VCPUStats[0].KVMFaultsPerSecond != 1 || *next.VCPUStats[1].KVMFixedFaultsPerSecond != 1.6 ||
		*next.VCPUStats[0].TLBFlushesPerSecond != 0 {
		t.Fatal("incorrect per-vCPU rates")
	}
	// Independent missing counters and rollbacks must not yield partial totals.
	s.MinorFaults = value(0)
	s.VCPUStats.Mappings = nil
	s.VCPUStats.CPUs[0].PFTaken = nil
	s.VCPUStats.CPUs[1].PFFixed = value(2)
	check(&VMMemoryPerformance{MajorFaultsPerSecond: new(0.0), TLBFlushesPerSecond: new(0.0)})
	s.VCPUStats.Generation++
	s.VCPUStats.CPUs = []telemetry.VCPUCounters{cpu(105, 50, 45), cpu(106, 45, 43)}
	s.MinorFaults, s.MajorFaults = value(45), value(14)
	check(&VMMemoryPerformance{MinorFaultsPerSecond: new(9.0), MajorFaultsPerSecond: new(0.4)})
}
