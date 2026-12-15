package kvm

import (
	"bytes"
	"encoding/binary"
	"os"
	"sync"
	"syscall"
)

const (
	kvmGetStatsFD   = 0xce
	statsHeaderSize = 24
	statsDescSize   = 16 // struct kvm_stats_desc before the variable-length name
	maxStatsBlock   = 64 << 10
)

// VCPUStats holds cumulative counters from one KVM vCPU. A nil counter is
// unavailable on this kernel. Exits includes exits handled entirely in KVM.
type VCPUStats struct {
	Exits, IOExits, MMIOExits                     *uint64
	IRQExits, IRQInjections, HaltExits            *uint64
	HaltPollSuccessNS, HaltPollFailNS, HaltWaitNS *uint64
	HaltAttemptedPoll, HaltSuccessfulPoll         *uint64
	PFTaken, PFFixed, TLBFlush                    *uint64
}

// VMStats holds instantaneous KVM mapping counts, in pages of each size.
// Counts can decrease. A nil field means the kernel lacks that measurement.
type VMStats struct {
	Pages4K, Pages2M, Pages1G *uint64
}

// VCPUStatsReader owns a KVM_GET_STATS_FD descriptor, independent of the
// vCPU file descriptor. The caller must Close it to release the VM reference.
type VCPUStatsReader struct{ statsReader }

// VMStatsReader owns a VM-level KVM_GET_STATS_FD descriptor. The caller
// must Close it to release the VM reference.
type VMStatsReader struct{ statsReader }

type statsReader struct {
	mu      sync.Mutex
	file    *os.File
	base    int64
	offsets map[string]int
	data    []byte
}

// OpenVCPUStats discovers the immutable layout once. Older kernels may not
// support this ioctl or may expose only a subset of the counters.
func OpenVCPUStats(vcpuFD uintptr) (*VCPUStatsReader, error) {
	r := &VCPUStatsReader{}
	if err := r.open(vcpuFD, supportedVCPUStat); err != nil {
		return nil, err
	}

	return r, nil
}

// OpenVMStats discovers the page gauges supported by this VM. It returns
// ENOTSUP if none of the known page sizes are present.
func OpenVMStats(vmFD uintptr) (*VMStatsReader, error) {
	r := &VMStatsReader{}
	if err := r.open(vmFD, supportedVMStat); err != nil {
		return nil, err
	}

	return r, nil
}

type statsFilter func(name string, flags uint32, exponent int16, size uint16) bool

func (r *statsReader) open(objectFD uintptr, supported statsFilter) error {
	fd, err := Ioctl(objectFD, IIO(kvmGetStatsFD), 0)
	if err != nil {
		return err
	}
	file := os.NewFile(fd, "kvm-stats")
	if err := r.discover(file, supported); err != nil {
		_ = file.Close()

		return err
	}

	return nil
}

func (r *statsReader) discover(file *os.File, supported statsFilter) error {
	var header [statsHeaderSize]byte
	if _, err := file.ReadAt(header[:], 0); err != nil {
		return err
	}
	order := binary.NativeEndian
	nameSize := int64(order.Uint32(header[4:]))
	count := int64(order.Uint32(header[8:]))
	stride := statsDescSize + nameSize
	if order.Uint32(header[:]) != 0 || nameSize == 0 || count == 0 || count > maxStatsBlock/stride {
		return syscall.EINVAL
	}
	id := int64(order.Uint32(header[12:]))
	desc := int64(order.Uint32(header[16:]))
	base := int64(order.Uint32(header[20:]))
	descriptors := make([]byte, count*stride)
	if _, err := file.ReadAt(descriptors, desc); err != nil {
		return err
	}

	offsets := make(map[string]int)
	var length int64
	for len(descriptors) > 0 {
		d := descriptors[:stride]
		descriptors = descriptors[stride:]
		end := bytes.IndexByte(d[statsDescSize:], 0)
		if end <= 0 {
			return syscall.EINVAL
		}
		name := string(d[statsDescSize : statsDescSize+end])
		if !supported(name, order.Uint32(d), int16(order.Uint16(d[4:])), order.Uint16(d[6:])) {
			continue
		}
		offset := int64(order.Uint32(d[8:]))
		if _, duplicate := offsets[name]; duplicate || offset%8 != 0 || offset > maxStatsBlock-8 {
			return syscall.EINVAL
		}
		offsets[name] = int(offset)
		length = max(length, offset+8)
	}
	if length == 0 {
		return syscall.ENOTSUP
	}

	// All blocks are aligned and disjoint, but KVM allows gaps and any
	// ordering after the header. Check just the data prefix we will read.
	blocks := [...]struct{ start, size int64 }{{id, nameSize}, {desc, count * stride}, {base, length}}
	for i, b := range blocks {
		if b.start < statsHeaderSize || b.start%8 != 0 {
			return syscall.EINVAL
		}
		for _, other := range blocks[:i] {
			if b.start < other.start+other.size && other.start < b.start+b.size {
				return syscall.EINVAL
			}
		}
	}

	r.file, r.base, r.offsets, r.data = file, base, offsets, make([]byte, length)

	return nil
}

// Page counts are instantaneous scalar values, unlike the vCPU counters.
func supportedVMStat(name string, flags uint32, exponent int16, size uint16) bool {
	const statsTypeInstant = 1

	return flags == statsTypeInstant && exponent == 0 && size == 1 &&
		(name == "pages_4k" || name == "pages_2m" || name == "pages_1g")
}

// Accept cumulative scalars only, with the expected unit and base-10 scale.
func supportedVCPUStat(name string, flags uint32, exponent int16, size uint16) bool {
	if size != 1 {
		return false
	}
	switch name {
	case "exits", "io_exits", "mmio_exits", "irq_exits", "irq_injections",
		"halt_exits", "halt_attempted_poll", "halt_successful_poll", "pf_taken", "pf_fixed", "tlb_flush":
		return flags == 0 && exponent == 0
	case "halt_poll_success_ns", "halt_poll_fail_ns", "halt_wait_ns":
		const unitSeconds = 2 << 4

		return flags == unitSeconds && exponent == -9
	}

	return false
}

// Hold mu across the positional read and all value lookups. Returned values
// remain independent of the reusable buffer across subsequent reads and Close.
func (r *statsReader) read() error {
	if r.file == nil {
		return os.ErrClosed
	}
	_, err := r.file.ReadAt(r.data, r.base)

	return err
}

func (r *statsReader) value(name string) *uint64 {
	offset, ok := r.offsets[name]
	if !ok {
		return nil
	}

	return new(binary.NativeEndian.Uint64(r.data[offset:]))
}

// Read samples the VM's current mapping counts in one positional read.
func (r *VMStatsReader) Read() (VMStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.read(); err != nil {
		return VMStats{}, err
	}

	return VMStats{
		Pages4K: r.value("pages_4k"), Pages2M: r.value("pages_2m"), Pages1G: r.value("pages_1g"),
	}, nil
}

// Read samples the vCPU's cumulative counters in one positional read.
func (r *VCPUStatsReader) Read() (VCPUStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.read(); err != nil {
		return VCPUStats{}, err
	}
	value := r.value

	return VCPUStats{
		Exits: value("exits"), IOExits: value("io_exits"), MMIOExits: value("mmio_exits"),
		IRQExits: value("irq_exits"), IRQInjections: value("irq_injections"), HaltExits: value("halt_exits"),
		HaltPollSuccessNS: value("halt_poll_success_ns"), HaltPollFailNS: value("halt_poll_fail_ns"),
		HaltWaitNS: value("halt_wait_ns"), HaltAttemptedPoll: value("halt_attempted_poll"),
		HaltSuccessfulPoll: value("halt_successful_poll"),
		PFTaken:            value("pf_taken"), PFFixed: value("pf_fixed"), TLBFlush: value("tlb_flush"),
	}, nil
}

// Close waits for in-flight reads and releases the statistics descriptor.
func (r *statsReader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil

	return err
}
