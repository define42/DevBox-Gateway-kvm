package gateway

import "github.com/define42/DevBox-Gateway-kvm/internal/telemetry"

// VMMemoryPerformance reports KVM mappings and fault activity. Guest RAM
// capacity, resident worker bytes and KVM mapped bytes are distinct measures.
type VMMemoryPerformance struct {
	Pages4K                 *uint64  `json:"pages4K"`
	Pages2M                 *uint64  `json:"pages2M"`
	Pages1G                 *uint64  `json:"pages1G"`
	MappedBytes             *uint64  `json:"mappedBytes"`
	HugePagePercent         *float64 `json:"hugePagePercent"`
	MinorFaultsPerSecond    *float64 `json:"minorFaultsPerSecond"`
	MajorFaultsPerSecond    *float64 `json:"majorFaultsPerSecond"`
	KVMFaultsPerSecond      *float64 `json:"kvmFaultsPerSecond"`
	KVMFixedFaultsPerSecond *float64 `json:"kvmFixedFaultsPerSecond"`
	TLBFlushesPerSecond     *float64 `json:"tlbFlushesPerSecond"`
}

func memoryPerformance(previous, current telemetry.Snapshot, cpus []VCPUPerformance) *VMMemoryPerformance {
	var result VMMemoryPerformance
	if current.VCPUStats != nil && current.VCPUStats.Mappings != nil {
		result.setMappings(current.VCPUStats.Mappings)
	}
	// Worker fault counters survive guest resets. Rates from vCPU threads
	// already respect generation changes and individual counter rollbacks.
	if previous.Sequence != 0 {
		elapsed := current.ElapsedSeconds - previous.ElapsedSeconds
		result.MinorFaultsPerSecond = counterRate(previous.MinorFaults, current.MinorFaults, elapsed)
		result.MajorFaultsPerSecond = counterRate(previous.MajorFaults, current.MajorFaults, elapsed)
	}
	if len(cpus) > 0 {
		result.KVMFaultsPerSecond = sumCPURates(cpus,
			func(c *VCPUPerformance) *float64 { return c.KVMFaultsPerSecond })
		result.KVMFixedFaultsPerSecond = sumCPURates(cpus,
			func(c *VCPUPerformance) *float64 { return c.KVMFixedFaultsPerSecond })
		result.TLBFlushesPerSecond = sumCPURates(cpus,
			func(c *VCPUPerformance) *float64 { return c.TLBFlushesPerSecond })
	}
	if result == (VMMemoryPerformance{}) && current.MinorFaults == nil && current.MajorFaults == nil {
		return nil
	}

	return &result
}

// A missing vCPU sample cannot be counted as zero in the VM total.
func sumCPURates(cpus []VCPUPerformance, field func(*VCPUPerformance) *float64) *float64 {
	var total float64
	for i := range cpus {
		value := field(&cpus[i])
		if value == nil {
			return nil
		}
		total += *value
	}

	return &total
}

func (m *VMMemoryPerformance) setMappings(p *telemetry.PageMappings) {
	// Copy gauges so callers cannot mutate the worker's stored snapshot.
	if p.Pages4K != nil {
		m.Pages4K = new(*p.Pages4K)
	}
	if p.Pages2M != nil {
		m.Pages2M = new(*p.Pages2M)
	}
	if p.Pages1G != nil {
		m.Pages1G = new(*p.Pages1G)
	}
	if p.Pages4K == nil || p.Pages2M == nil || p.Pages1G == nil {
		return
	}
	// Snapshot validation bounds all three counts before these shifts.
	huge := (*p.Pages2M << 21) + (*p.Pages1G << 30)
	total := (*p.Pages4K << 12) + huge
	m.MappedBytes = &total
	if total > 0 {
		m.HugePagePercent = new(100 * float64(huge) / float64(total))
	}
}
