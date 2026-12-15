package kvm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func TestVCPUStatsKVM(t *testing.T) {
	t.Parallel()
	device, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = device.Close() })
	if supported, err := CheckExtension(device.Fd(), CapBinaryStatsFD); err != nil {
		t.Fatal(err)
	} else if supported == 0 {
		t.Skip("KVM lacks binary statistics")
	}
	vm, err := CreateVM(device.Fd())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(int(vm)) })

	// Execute one HLT at the x86 reset vector, without an in-kernel irqchip.
	mem, err := syscall.Mmap(-1, 0, 0x1000,
		syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Munmap(mem) })
	mem[0xff0] = 0xf4
	if err := SetUserMemoryRegion(vm, &UserspaceMemoryRegion{
		GuestPhysAddr: 0xfffff000, MemorySize: 0x1000, UserspaceAddr: uint64(uintptr(unsafe.Pointer(&mem[0]))),
	}); err != nil {
		t.Fatal(err)
	}
	cpu, err := CreateVCPU(vm, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(int(cpu)) })
	reader, err := OpenVCPUStats(cpu)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	before, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	for {
		err = Run(cpu)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	after, err := reader.Read()
	if err != nil {
		t.Fatal(err)
	}
	if before.Exits == nil || after.Exits == nil || *after.Exits <= *before.Exits {
		t.Fatal("KVM exits did not advance")
	}
	if after.HaltExits != nil && *after.HaltExits == 0 {
		t.Fatal("missing HLT exit")
	}
	if after.PFTaken != nil && *after.PFTaken == 0 {
		t.Fatal("reset vector fetch recorded no KVM page fault")
	}
	if after.PFFixed != nil && *after.PFFixed == 0 {
		t.Fatal("reset vector fetch recorded no fixed KVM page fault")
	}
	checkResetVectorMappings(t, vm)
}

func checkResetVectorMappings(t *testing.T, vm uintptr) {
	t.Helper()
	// The single 4 KiB RAM slot cannot contain a large mapping.
	mappings, err := OpenVMStats(vm)
	if errors.Is(err, syscall.ENOTSUP) {
		t.Log("KVM lacks mapping gauges")

		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer mappings.Close()
	pages, err := mappings.Read()
	if err != nil {
		t.Fatal(err)
	}
	if pages.Pages4K != nil && *pages.Pages4K == 0 {
		t.Fatal("reset vector page was not mapped")
	}
	if (pages.Pages2M != nil && *pages.Pages2M > 0) || (pages.Pages1G != nil && *pages.Pages1G > 0) {
		t.Fatal("large mapping for a single 4 KiB RAM slot")
	}
}

const (
	testDescOffset = 160
	testDataOffset = 72
	testNameSize   = 32
	testStride     = statsDescSize + testNameSize
)

// Use noncontiguous, reordered blocks and nonconsecutive data offsets.
func statsFixture() []byte {
	data := statsFixtureFields("halt_poll_fail_ns", "unused", "exits")
	order := binary.NativeEndian
	order.PutUint32(data[testDescOffset:], 2<<4)
	order.PutUint16(data[testDescOffset+4:], 0xfff7) // signed exponent -9
	order.PutUint64(data[testDataOffset:], 123456789012)

	return data
}

func statsFixtureFields(names ...string) []byte {
	order := binary.NativeEndian
	data := make([]byte, testDescOffset+len(names)*testStride)
	for i, word := range []uint32{0, testNameSize, uint32(len(names)), 32, testDescOffset, testDataOffset} {
		order.PutUint32(data[i*4:], word)
	}
	copy(data[32:], "kvm vcpu id: 0")
	for i, name := range names {
		d := data[testDescOffset+i*testStride:]
		order.PutUint16(d[6:], 1)
		order.PutUint32(d[8:], uint32(8*i))
		copy(d[statsDescSize:], name)
	}

	return data
}

func newVCPUStatsReader(file *os.File) (*VCPUStatsReader, error) {
	r := &VCPUStatsReader{}
	if err := r.discover(file, supportedVCPUStat); err != nil {
		return nil, err
	}

	return r, nil
}

func TestVCPUStatsMemoryCounters(t *testing.T) {
	t.Parallel()
	data := statsFixtureFields("pf_fixed", "tlb_flush", "pf_taken")
	for i, count := range []uint64{3, 0, 7} {
		binary.NativeEndian.PutUint64(data[testDataOffset+i*8:], count)
	}
	reader, err := newVCPUStatsReader(statsFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	stats, err := reader.Read()
	if err != nil || stats.PFFixed == nil || *stats.PFFixed != 3 ||
		stats.TLBFlush == nil || *stats.TLBFlush != 0 || stats.PFTaken == nil || *stats.PFTaken != 7 {
		t.Fatalf("vCPU page fault and flush counters = %+v, %v", stats, err)
	}
}

func TestVMStatsRead(t *testing.T) {
	t.Parallel()
	data := statsFixtureFields("pages_1g", "pages_4k", "pages_2m")
	order := binary.NativeEndian
	for i, count := range []uint64{0, 123, 8} {
		order.PutUint32(data[testDescOffset+i*testStride:], 1) // KVM_STATS_TYPE_INSTANT
		order.PutUint64(data[testDataOffset+i*8:], count)
	}
	file := statsFile(t, data)
	reader := &VMStatsReader{}
	if err := reader.discover(file, supportedVMStat); err != nil {
		t.Fatal(err)
	}
	one, err := reader.Read()
	if err != nil || one.Pages1G == nil || *one.Pages1G != 0 ||
		one.Pages4K == nil || *one.Pages4K != 123 || one.Pages2M == nil || *one.Pages2M != 8 {
		t.Fatalf("VM mappings = %+v, %v", one, err)
	}
	if _, err := file.WriteAt(order.AppendUint64(nil, 2), testDataOffset+16); err != nil {
		t.Fatal(err)
	}
	two, err := reader.Read()
	if err != nil || two.Pages2M == nil || *two.Pages2M != 2 || *one.Pages2M != 8 {
		t.Fatalf("decreasing mapping count = %+v, %v", two, err)
	}
	if err := file.Truncate(testDataOffset + 23); err != nil {
		t.Fatal(err)
	}
	if got, err := reader.Read(); !errors.Is(err, io.EOF) || got != (VMStats{}) {
		t.Fatalf("short VM stats returned %+v, %v", got, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Read(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close = %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVMStatsOptionalGauges(t *testing.T) {
	t.Parallel()
	if _, err := OpenVMStats(^uintptr(0)); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("invalid VM descriptor returned %v", err)
	}
	reader := &VMStatsReader{}
	data := statsFixtureFields("pages_4k", "pages_2m", "exits")
	if err := reader.discover(statsFile(t, data), supportedVMStat); !errors.Is(err, syscall.ENOTSUP) {
		t.Fatalf("accepted cumulative gauges or vCPU fields: %v", err)
	}
	binary.NativeEndian.PutUint32(data[testDescOffset+testStride:], 1)
	if err := reader.discover(statsFile(t, data), supportedVMStat); err != nil {
		t.Fatal(err)
	}
	stats, err := reader.Read()
	if err != nil || stats.Pages4K != nil || stats.Pages1G != nil || stats.Pages2M == nil || *stats.Pages2M != 0 {
		t.Fatalf("partial VM gauges = %+v, %v", stats, err)
	}
}

func statsFile(t *testing.T, data []byte) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stats")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.Write(data); err != nil {
		t.Fatal(err)
	}

	return file
}

func TestVCPUStatsRead(t *testing.T) {
	t.Parallel()
	file := statsFile(t, statsFixture())
	r, err := newVCPUStatsReader(file)
	if err != nil {
		t.Fatal(err)
	}
	one, err := r.Read()
	if err != nil {
		t.Fatal(err)
	}
	if one.HaltPollFailNS == nil || *one.HaltPollFailNS != 123456789012 ||
		one.Exits == nil || *one.Exits != 0 || one.HaltExits != nil {
		t.Fatalf("unexpected counters %+v", one)
	}
	if _, err := file.WriteAt(binary.NativeEndian.AppendUint64(nil, 17), testDataOffset+16); err != nil {
		t.Fatal(err)
	}
	two, err := r.Read()
	if err != nil || two.Exits == nil || *two.Exits != 17 || *one.Exits != 0 {
		t.Fatalf("reading updated counters %+v, %v", two, err)
	}
	if err := file.Truncate(testDataOffset + 23); err != nil {
		t.Fatal(err)
	}
	if got, err := r.Read(); !errors.Is(err, io.EOF) || got != (VCPUStats{}) {
		t.Fatalf("short data read returned %+v, %v", got, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Read after Close = %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestVCPUStatsRejectMalformedMetadata(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		offset int
		word   uint32
	}{
		{"missing names", 4, 0},
		{"huge names", 4, ^uint32(0)},
		{"huge count", 8, ^uint32(0)},
		{"unaligned id", 12, 33},
		{"overlapping blocks", 20, testDescOffset},
		{"unaligned data", 20, testDataOffset + 1},
		{"unaligned counter", testDescOffset + 8, 1},
		{"oversize counter", testDescOffset + 8, ^uint32(7)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data := statsFixture()
			binary.NativeEndian.PutUint32(data[tt.offset:], tt.word)
			if _, err := newVCPUStatsReader(statsFile(t, data)); !errors.Is(err, syscall.EINVAL) {
				t.Fatalf("malformed stats header or descriptor returned %v", err)
			}
		})
	}
	data := statsFixture()
	for _, n := range []int{statsHeaderSize - 1, len(data) - 1} {
		if _, err := newVCPUStatsReader(statsFile(t, data[:n])); !errors.Is(err, io.EOF) {
			t.Fatalf("truncation at %d returned %v", n, err)
		}
	}
	copy(data[testDescOffset+statsDescSize:], bytes.Repeat([]byte{'x'}, testNameSize))
	if _, err := newVCPUStatsReader(statsFile(t, data)); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("unterminated name returned %v", err)
	}
	data = statsFixture()
	copy(data[testDescOffset+testStride+statsDescSize:], "exits\x00")
	if _, err := newVCPUStatsReader(statsFile(t, data)); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("duplicate name returned %v", err)
	}
}

func TestVCPUStatsIgnoresIncompatibleCounters(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		offset int
		value  byte
	}{
		{"wrong unit", 0, 0},
		{"wrong scale", 4, 0},
		{"instant", 0, 0x21},
		{"wrong base", 1, 1},
		{"multiple items", 6, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data := statsFixture()
			data[testDescOffset+tt.offset] = tt.value
			r, err := newVCPUStatsReader(statsFile(t, data))
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.Read()
			if err != nil || got.HaltPollFailNS != nil || got.Exits == nil {
				t.Fatalf("reading partial statistics %+v, %v", got, err)
			}
		})
	}
}

func TestVCPUStatsUnsupported(t *testing.T) {
	t.Parallel()
	if _, err := OpenVCPUStats(^uintptr(0)); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("invalid vCPU descriptor returned %v", err)
	}
	data := statsFixture()
	copy(data[testDescOffset+statsDescSize:], "unknown\x00")
	copy(data[testDescOffset+2*testStride+statsDescSize:], "future_stat\x00")
	if _, err := newVCPUStatsReader(statsFile(t, data)); !errors.Is(err, syscall.ENOTSUP) {
		t.Fatalf("unsupported counters returned %v", err)
	}
}
