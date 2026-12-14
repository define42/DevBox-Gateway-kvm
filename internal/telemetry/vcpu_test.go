package telemetry

import (
	"math"
	"testing"

	"github.com/define42/DevBox-Gateway-kvm/internal/ebda"
)

func TestVCPUSnapshotValidation(t *testing.T) {
	t.Parallel()
	for _, stats := range []*VCPUSnapshot{
		{CPUs: []VCPUCounters{{}}},
		{Generation: 1},
		{Generation: 1, CPUs: make([]VCPUCounters, ebda.MaxVCPUs+1)},
		{Generation: 1, CPUs: []VCPUCounters{{}, {HaltWaitNS: new(uint64(math.MaxUint64))}}},
	} {
		s := New().Snapshot()
		s.VCPUStats = stats
		if s.Validate() == nil {
			t.Fatalf("accepted invalid vCPU telemetry: %+v", stats)
		}
	}
}

func TestVCPUSamplerLifetime(t *testing.T) {
	t.Parallel()
	c := New()
	if c.Snapshot().VCPUStats != nil {
		t.Fatal("collector without a machine reported vCPUs")
	}
	read := func() []VCPUCounters {
		return []VCPUCounters{{Exits: new(uint64(0))}, {CPUTimeNS: new(uint64(500))}}
	}
	detach := c.TrackVCPUs(read)
	first := c.Snapshot()
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
	secondDetach := c.TrackVCPUs(read)
	detach()
	second := c.Snapshot().VCPUStats
	if second == nil || second.Generation == first.VCPUStats.Generation ||
		len(second.CPUs) != 2 || second.CPUs[0].Exits == nil || *second.CPUs[0].Exits != 0 ||
		second.CPUs[1].Exits != nil {
		t.Fatalf("replacement lost generation or missing/zero distinction: %+v", second)
	}
	secondDetach()
	if c.Snapshot().VCPUStats != nil {
		t.Fatal("retained detached source")
	}
}

func TestVCPUDetachJoinsSnapshot(t *testing.T) {
	t.Parallel()
	c := New()
	started, release, detached := make(chan struct{}), make(chan struct{}), make(chan struct{})
	detach := c.TrackVCPUs(func() []VCPUCounters {
		close(started)
		<-release

		return []VCPUCounters{{}}
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Snapshot()
	}()
	<-started
	if c.vcpus.mu.TryLock() {
		c.vcpus.mu.Unlock()
		close(release)
		t.Fatal("sampling callback does not protect its descriptors")
	}
	go func() {
		defer close(detached)
		detach()
	}()
	// Network/display activity must proceed independently of slow reads.
	c.Connect().Close()
	close(release)
	<-done
	<-detached
	if c.Snapshot().VCPUStats != nil {
		t.Fatal("detached sampler still active")
	}
}
