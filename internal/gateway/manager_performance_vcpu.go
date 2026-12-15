package gateway

import "github.com/define42/DevBox-Gateway-kvm/internal/telemetry"

// VCPUPerformance describes one virtual CPU during the worker's sample interval.
// CPU time includes guest execution and host work on the vCPU thread. KVM can
// handle many exits without returning to userspace. Missing rates are null.
type VCPUPerformance struct {
	ID                        int      `json:"id"`
	CPUPercent                *float64 `json:"cpuPercent"`
	ExitsPerSecond            *float64 `json:"exitsPerSecond"`
	UserspaceReturnsPerSecond *float64 `json:"userspaceReturnsPerSecond"`
	IOExitsPerSecond          *float64 `json:"ioExitsPerSecond"`
	MMIOExitsPerSecond        *float64 `json:"mmioExitsPerSecond"`
	IRQExitsPerSecond         *float64 `json:"irqExitsPerSecond"`
	IRQInjectionsPerSecond    *float64 `json:"irqInjectionsPerSecond"`
	HaltExitsPerSecond        *float64 `json:"haltExitsPerSecond"`
	HaltPollMsPerSecond       *float64 `json:"haltPollMsPerSecond"`
	HaltPollFailMsPerSecond   *float64 `json:"haltPollFailMsPerSecond"`
	HaltWaitMsPerSecond       *float64 `json:"haltWaitMsPerSecond"`
	HaltPollSuccessPercent    *float64 `json:"haltPollSuccessPercent"`
	KVMFaultsPerSecond        *float64 `json:"kvmFaultsPerSecond"`
	KVMFixedFaultsPerSecond   *float64 `json:"kvmFixedFaultsPerSecond"`
	TLBFlushesPerSecond       *float64 `json:"tlbFlushesPerSecond"`
}

func vcpuPerformance(previous, current telemetry.Snapshot) []VCPUPerformance {
	before, now := previous.VCPUStats, current.VCPUStats
	if now == nil {
		return nil
	}
	// A firmware reset can replace the entire KVM instance without replacing
	// the VM worker. Even increasing counters need a fresh baseline then.
	elapsed := current.ElapsedSeconds - previous.ElapsedSeconds
	comparable := previous.Sequence != 0 && elapsed > 0 && before != nil &&
		now.Generation == before.Generation && len(now.CPUs) == len(before.CPUs)
	result := make([]VCPUPerformance, len(now.CPUs))
	for id, cpu := range now.CPUs {
		if comparable {
			result[id] = vcpuInterval(before.CPUs[id], cpu, elapsed)
		}
		result[id].ID = id
	}

	return result
}

// Counters may be unavailable independently, including after a transient read
// error. Neither an absent sample nor a rollback is a zero baseline.
func counterDelta(before, now *uint64) (uint64, bool) {
	if before == nil || now == nil || *now < *before {
		return 0, false
	}

	return *now - *before, true
}

func counterRate(old, current *uint64, elapsed float64) *float64 {
	if delta, ok := counterDelta(old, current); ok && elapsed > 0 {
		return new(float64(delta) / elapsed)
	}

	return nil
}

func vcpuInterval(before, now telemetry.VCPUCounters, elapsed float64) VCPUPerformance {
	rate := func(old, current *uint64) *float64 { return counterRate(old, current, elapsed) }
	result := VCPUPerformance{
		KVMFaultsPerSecond:        rate(before.PFTaken, now.PFTaken),
		KVMFixedFaultsPerSecond:   rate(before.PFFixed, now.PFFixed),
		TLBFlushesPerSecond:       rate(before.TLBFlush, now.TLBFlush),
		ExitsPerSecond:            rate(before.Exits, now.Exits),
		UserspaceReturnsPerSecond: rate(before.UserspaceReturns, now.UserspaceReturns),
		IOExitsPerSecond:          rate(before.IOExits, now.IOExits),
		MMIOExitsPerSecond:        rate(before.MMIOExits, now.MMIOExits),
		IRQExitsPerSecond:         rate(before.IRQExits, now.IRQExits),
		IRQInjectionsPerSecond:    rate(before.IRQInjections, now.IRQInjections),
		HaltExitsPerSecond:        rate(before.HaltExits, now.HaltExits),
	}
	if ns, ok := counterDelta(before.CPUTimeNS, now.CPUTimeNS); ok {
		// A single vCPU thread can use at most one core. Its clock and the
		// heartbeat timestamp are sampled at slightly different instants.
		result.CPUPercent = new(min(100.0, float64(ns)/(elapsed*1e7)))
	}
	if ns, ok := counterDelta(before.HaltWaitNS, now.HaltWaitNS); ok {
		result.HaltWaitMsPerSecond = new(float64(ns) / (elapsed * 1e6))
	}
	if fail, ok := counterDelta(before.HaltPollFailNS, now.HaltPollFailNS); ok {
		result.HaltPollFailMsPerSecond = new(float64(fail) / (elapsed * 1e6))
		if success, known := counterDelta(before.HaltPollSuccessNS, now.HaltPollSuccessNS); known {
			result.HaltPollMsPerSecond = new((float64(fail) + float64(success)) / (elapsed * 1e6))
		}
	}
	attempts, attempted := counterDelta(before.HaltAttemptedPoll, now.HaltAttemptedPoll)
	successes, successful := counterDelta(before.HaltSuccessfulPoll, now.HaltSuccessfulPoll)
	if attempted && successful && attempts > 0 && successes <= attempts {
		result.HaltPollSuccessPercent = new(100 * float64(successes) / float64(attempts))
	}

	return result
}
