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
	Generation uint64         `json:"generation"`
	CPUs       []VCPUCounters `json:"cpus"`
}

// VCPUCounters is the private worker wire format. Short keys bound a single
// packet even at 64 CPUs. An absent value means this source wasn't sampled.
// All counters are cumulative. Times use nanoseconds.
type VCPUCounters struct {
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
	if s.Generation == 0 || len(s.CPUs) < 1 || len(s.CPUs) > ebda.MaxVCPUs {
		return ErrSnapshot
	}
	for i := range s.CPUs {
		c := &s.CPUs[i]
		for _, v := range [...]*uint64{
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
	read       func() []VCPUCounters
}

// TrackVCPUs attaches the current machine's sampler. The returned function
// must be called before closing its descriptors. It waits for any ongoing
// sample and cannot detach a newer machine. read returns a fresh slice.
func (c *Collector) TrackVCPUs(read func() []VCPUCounters) func() {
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

	return &VCPUSnapshot{Generation: s.generation, CPUs: s.read()}
}
