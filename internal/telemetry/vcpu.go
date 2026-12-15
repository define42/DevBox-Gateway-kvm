package telemetry

import (
	"math"
	"sync"

	"github.com/define42/DevBox-Gateway-kvm/internal/ebda"
)

// VCPUSnapshot belongs to one machine lifetime. A firmware reset replaces the
// KVM vCPU descriptors while the worker and its other counters keep running.
// CPUs are ordered by KVM_CREATE_VCPU index. Thread IDs never leave the worker.
type VCPUSnapshot struct {
	Mappings   *PageMappings  `json:"mappings,omitempty"`
	Generation uint64         `json:"generation"`
	CPUs       []VCPUCounters `json:"cpus"`
}

// PageMappings counts current KVM mappings. Mapping counts can fall as well
// as rise, and missing page sizes must stay distinct from measured zeros.
type PageMappings struct {
	Pages4K *uint64 `json:"pages4K,omitempty"`
	Pages2M *uint64 `json:"pages2M,omitempty"`
	Pages1G *uint64 `json:"pages1G,omitempty"`
}

// Bound each count by the x86-64 physical address space so converting the
// three gauges to bytes and adding them cannot overflow.
func (m *PageMappings) valid() bool {
	const physicalBytes = 1 << 52

	return m == nil || ((m.Pages4K == nil || *m.Pages4K <= physicalBytes>>12) &&
		(m.Pages2M == nil || *m.Pages2M <= physicalBytes>>21) &&
		(m.Pages1G == nil || *m.Pages1G <= physicalBytes>>30))
}

// VCPUCounters is the private worker wire format. Short keys bound a single
// packet even at 64 CPUs. An absent value means this source wasn't sampled.
// All counters are cumulative. Times use nanoseconds.
type VCPUCounters struct {
	PFTaken            *uint64 `json:"pfTaken,omitempty"`
	PFFixed            *uint64 `json:"pfFixed,omitempty"`
	TLBFlush           *uint64 `json:"tlbFlush,omitempty"`
	CPUTimeNS          *uint64 `json:"cpuNs,omitempty"`
	UserspaceReturns   *uint64 `json:"returns,omitempty"`
	Exits              *uint64 `json:"exits,omitempty"`
	IOExits            *uint64 `json:"io,omitempty"`
	MMIOExits          *uint64 `json:"mmio,omitempty"`
	IRQExits           *uint64 `json:"irq,omitempty"`
	IRQInjections      *uint64 `json:"inject,omitempty"`
	HaltExits          *uint64 `json:"halt,omitempty"`
	HaltPollSuccessNS  *uint64 `json:"pollSuccessNs,omitempty"`
	HaltPollFailNS     *uint64 `json:"pollFailNs,omitempty"`
	HaltWaitNS         *uint64 `json:"waitNs,omitempty"`
	HaltAttemptedPoll  *uint64 `json:"attempts,omitempty"`
	HaltSuccessfulPoll *uint64 `json:"successes,omitempty"`
}

func (s *VCPUSnapshot) Validate() error {
	if s == nil {
		return nil
	}
	if !s.Mappings.valid() || s.Generation == 0 || len(s.CPUs) < 1 || len(s.CPUs) > ebda.MaxVCPUs {
		return ErrSnapshot
	}
	for i := range s.CPUs {
		c := &s.CPUs[i]
		for _, v := range [...]*uint64{
			c.PFTaken, c.PFFixed, c.TLBFlush,
			c.CPUTimeNS, c.UserspaceReturns, c.Exits, c.IOExits, c.MMIOExits,
			c.IRQExits, c.IRQInjections, c.HaltExits, c.HaltPollSuccessNS,
			c.HaltPollFailNS, c.HaltWaitNS, c.HaltAttemptedPoll, c.HaltSuccessfulPoll,
		} {
			if v != nil && *v > math.MaxInt64 {
				return ErrSnapshot
			}
		}
	}

	return nil
}

// The separate lock joins a sampling callback on detach without ever holding
// the collector's connection/ACK lock across KVM statistics reads.
type vcpuSource struct {
	mu         sync.Mutex
	generation uint64
	read       func() ([]VCPUCounters, *PageMappings)
}

// TrackVCPUs attaches the current machine's sampler. The returned function
// must be called before closing its descriptors. It waits for any ongoing
// sample and cannot detach a newer machine. The callback samples both
// per-vCPU counters and VM mappings under the same descriptor lifetime.
func (c *Collector) TrackVCPUs(read func() ([]VCPUCounters, *PageMappings)) func() {
	s := &c.vcpus
	s.mu.Lock()
	s.generation++
	generation := s.generation
	s.read = read
	s.mu.Unlock()

	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.generation == generation {
			s.read = nil
		}
	}
}

func (s *vcpuSource) snapshot() *VCPUSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.read == nil {
		return nil
	}

	cpus, mappings := s.read()

	return &VCPUSnapshot{Generation: s.generation, CPUs: cpus, Mappings: mappings}
}
