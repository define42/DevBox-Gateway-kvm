package machine

import (
	"sync/atomic"

	"github.com/define42/DevBox-Gateway-kvm/internal/telemetry"
	"github.com/define42/DevBox-Gateway-kvm/kvm"
	"golang.org/x/sys/unix"
)

type vcpuMonitor struct {
	reader  *kvm.VCPUStatsReader
	returns atomic.Uint64
}

// EnableVCPUTelemetry attaches the worker's collector during setup, before
// running any CPU. A missing KVM counter or unsupported ioctl must never
// prevent boot. Host thread time and KVM_RUN returns are independent of KVM
// binary stats. A standalone VM without a collector opens no extra fds.
func (m *Machine) EnableVCPUTelemetry(c *telemetry.Collector) {
	if c == nil || m.detachVCPUs != nil {
		return
	}
	m.vcpuStats = make([]vcpuMonitor, len(m.vcpuFds))
	if available, err := kvm.CheckExtension(m.kvmFd, kvm.CapBinaryStatsFD); err == nil && available != 0 {
		for cpu, fd := range m.vcpuFds {
			m.vcpuStats[cpu].reader, _ = kvm.OpenVCPUStats(fd)
		}
	}
	m.detachVCPUs = c.TrackVCPUs(m.sampleVCPUs)
}

func (m *Machine) closeVCPUStats() {
	if m.detachVCPUs == nil {
		return
	}
	m.detachVCPUs()
	for i := range m.vcpuStats {
		if reader := m.vcpuStats[i].reader; reader != nil {
			_ = reader.Close()
		}
	}
}

func (m *Machine) sampleVCPUs() []telemetry.VCPUCounters {
	rows := make([]telemetry.VCPUCounters, len(m.vcpuStats))
	for i := range m.vcpuStats {
		v := &m.vcpuStats[i]
		var stats kvm.VCPUStats
		if v.reader != nil {
			// A failed read yields a gap. Never reuse the previous sample
			// or replace missing counters with zero.
			stats, _ = v.reader.Read()
		}
		rows[i] = telemetry.VCPUCounters{
			CPUTimeNS: m.vcpuTime(i), UserspaceReturns: new(v.returns.Load()),
			Exits: stats.Exits, IOExits: stats.IOExits, MMIOExits: stats.MMIOExits,
			IRQExits: stats.IRQExits, IRQInjections: stats.IRQInjections, HaltExits: stats.HaltExits,
			HaltPollSuccessNS: stats.HaltPollSuccessNS, HaltPollFailNS: stats.HaltPollFailNS,
			HaltWaitNS: stats.HaltWaitNS, HaltAttemptedPoll: stats.HaltAttemptedPoll,
			HaltSuccessfulPoll: stats.HaltSuccessfulPoll,
		}
	}

	return rows
}

// vcpuTime reads the locked Linux thread's CPU clock from the exporter. Keep
// its registration stable until clock_gettime returns. A stopped vCPU's thread
// can be reused by Go. No access to /proc/self/task is needed in the sandbox.
func (m *Machine) vcpuTime(cpu int) *uint64 {
	m.runMu.Lock()
	defer m.runMu.Unlock()
	tid, active := m.threads[cpu]
	if !active {
		return nil
	}

	// Linux make_thread_cpuclock(tid, CPUCLOCK_SCHED), include/linux/posix-timers.h.
	const perThread = 4
	const cpuClockSched = 2
	clockID := ^int32(tid)<<3 | perThread | cpuClockSched
	var ts unix.Timespec
	if err := unix.ClockGettime(clockID, &ts); err != nil {
		return nil
	}

	return new(uint64(ts.Nano()))
}
