package machine

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
	"github.com/define42/DevBox-Gateway-kvm/kvm"
)

func TestVCPUTelemetryWithoutKernelStats(t *testing.T) {
	t.Parallel()
	m := &Machine{kvmFd: ^uintptr(0), vcpuFds: []uintptr{0, 0}}
	m.EnableVCPUTelemetry(nil)
	if m.vcpuStats != nil {
		t.Fatal("enabled without a collector")
	}
	c := telemetry.New()
	m.EnableVCPUTelemetry(c)
	defer m.closeVCPUStats()
	m.vcpuStats[1].returns.Add(3)
	s := c.Snapshot()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.VCPUStats == nil || s.VCPUStats.Mappings != nil || len(s.VCPUStats.CPUs) != 2 {
		t.Fatal("expected a row for each CPU")
	}
	for i, v := range s.VCPUStats.CPUs {
		if v.Exits != nil || v.CPUTimeNS != nil || v.UserspaceReturns == nil || *v.UserspaceReturns != uint64(3*i) {
			t.Fatalf("unexpected CPU %d without KVM stats or running thread: %+v", i, v)
		}
	}
}

func TestVCPUTelemetryWhileRunning(t *testing.T) {
	t.Parallel()
	m := newEventFDMachine(t)
	c := telemetry.New()
	m.EnableVCPUTelemetry(c)
	reader := m.vcpuStats[0].reader
	if supported, err := kvm.CheckExtension(m.kvmFd, kvm.CapBinaryStatsFD); err == nil && supported != 0 && reader == nil {
		t.Fatal("KVM advertised binary stats but opening them failed")
	}
	// Repeated guest writes to an emulated port exercise both kernel exit
	// counters and the independent userspace return count.
	copy(m.mem[0x100000:], []byte{0xe6, 0xed, 0xeb, 0xfc})
	m.initIOPortHandlers()
	if err := m.SetupRegs(0x100000, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := kvm.SetMPState(m.vcpuFds[0], &kvm.MPState{State: kvm.MPStateRunnable}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.RunInfiniteLoop(0) }()
	deadline := time.Now().Add(3 * time.Second)
	var baseline *uint64
	for {
		select {
		case err := <-done:
			t.Fatalf("vCPU stopped unexpectedly: %v", err)
		default:
		}
		time.Sleep(time.Millisecond)
		s := c.Snapshot().VCPUStats.CPUs[0]
		if s.CPUTimeNS != nil && baseline == nil {
			baseline = s.CPUTimeNS
		}
		if s.CPUTimeNS != nil && *s.CPUTimeNS > *baseline && *s.UserspaceReturns > 0 &&
			(reader == nil || (s.Exits != nil && *s.Exits > 0 && s.IOExits != nil && *s.IOExits > 0)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("vCPU counters did not advance: %+v", s)
		}
	}
	if m.vmStats != nil {
		if sample := c.Snapshot(); sample.VCPUStats.Mappings == nil || sample.Validate() != nil {
			t.Fatal("VM mapping gauges missing or invalid while vCPU running")
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrMachineStopped) {
		t.Fatalf("unexpected vCPU result: %v", err)
	}
	if c.Snapshot().VCPUStats != nil {
		t.Fatal("retained dead vCPU sampler")
	}
	if m.vmStats != nil {
		if _, err := m.vmStats.Read(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("VM statistics descriptor not released: %v", err)
		}
	}
	if reader != nil {
		if _, err := reader.Read(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("KVM statistics descriptor not released: %v", err)
		}
	}
}
