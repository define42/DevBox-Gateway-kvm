package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

var (
	ErrDiskBudget      = errors.New("aggregate virtual disk budget exceeded")
	ErrStorageCapacity = errors.New("insufficient storage for managed disks and host headroom")
	errStorageCheck    = errors.New("cannot check host storage")
)

// Serialize snapshots and reservations, never the clone, upload or worker.
// The VM inventory is the reservation ledger. Imports are single-flight.
type storageAdmission struct {
	mu          sync.Mutex
	probe       func(string) (storageSpace, error)
	importBytes int64  // File limits still outstanding, plus staging overhead.
	importLimit int64  // Maximum size of each staging file.
	importFile  string // Only this file can grow during the current phase.
	importSpace storageSpace
}

type storageSpace struct {
	total, available int64
	fs               unix.Fsid
	btrfs            bool
	pool             [16]byte
}

func readStorageSpace(path string) (storageSpace, error) {
	fd, err := unix.Open(path, unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return storageSpace{}, fmt.Errorf("%w: %w", errStorageCheck, err)
	}
	defer unix.Close(fd)
	var stat unix.Statfs_t
	if err := unix.Fstatfs(fd, &stat); err != nil {
		return storageSpace{}, fmt.Errorf("%w: %w", errStorageCheck, err)
	}
	space, err := filesystemSpace(stat)
	if err == nil && space.btrfs {
		space.pool = btrfsPool(fd)
	}

	return space, err
}

// Linux folds the subvolume ID into statfs.f_fsid. BTRFS_IOC_FS_INFO
// (_IOR(0x94, 31, 1024) in linux/btrfs.h) returns the whole filesystem UUID.
func btrfsPool(fd int) [16]byte {
	const fsInfo = 0x8400941f
	var info [1024]byte
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), fsInfo, uintptr(unsafe.Pointer(&info)))
	if errno != 0 {
		return [16]byte{}
	}

	return [16]byte(info[16:32])
}

func (s storageSpace) sharesPool(other storageSpace) bool {
	if s.btrfs && other.btrfs {
		// Treat an unavailable UUID as shared to avoid promising the space twice.
		return s.pool == [16]byte{} || other.pool == [16]byte{} || s.pool == other.pool
	}

	return s.fs == other.fs
}

func filesystemSpace(stat unix.Statfs_t) (storageSpace, error) {
	unit := stat.Frsize
	if unit == 0 {
		unit = stat.Bsize
	}
	if unit <= 0 || stat.Blocks == 0 || stat.Bavail > stat.Blocks || stat.Blocks > uint64(math.MaxInt64/unit) {
		return storageSpace{}, errStorageCheck
	}
	// The bounds above cover both products. Bavail excludes privileged blocks.
	space := storageSpace{
		total: int64(stat.Blocks) * unit, available: int64(stat.Bavail) * unit, fs: stat.Fsid,
		btrfs: stat.Type == unix.BTRFS_SUPER_MAGIC,
	}
	if stat.Files != 0 && stat.Ffree == 0 {
		space.available = 0
	}

	return space, nil
}

func (s storageSpace) usable(floor int64) int64 {
	if floor == 0 {
		floor = min(s.total/20, 10<<30)
	}

	return max(0, s.available-floor)
}

const (
	// Leave room for QCOW2 tables and cluster alignment even with small
	// clusters. These are planning allowances, not enforced block quotas.
	diskMetadataBytes = 8 << 20
	// Firmware variables, seed, directory entries and publication metadata.
	creationMetadataBytes = 4 << 20
	// Image metadata and the final cluster written before a normalization check.
	importMetadataBytes = 4 << 20
)

// Linux reports allocation in 512-byte units. Sparse holes consume no blocks,
// while even a partial write can consume a whole filesystem block.
func allocatedBytes(stat *unix.Stat_t) int64 {
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Size < 0 ||
		stat.Blocks < 0 || stat.Blocks > math.MaxInt64/512 {
		return 0
	}

	return stat.Blocks * 512
}

// A failed stat (including concurrent deletion) or a legacy VM earns no
// credit. Never treat holes or potentially reflinked template blocks as free
// capacity. Sample the allocations before reading filesystem availability.
func (m *Manager) remainingGrowth(vm VM) int64 {
	if vm.CloneSizeBytes <= 0 || vm.State == "creating" {
		return vm.DiskSizeBytes
	}
	var stat unix.Stat_t
	path := filepath.Join(m.directory(vm.ID), "disk.img")
	if err := unix.Lstat(path, &stat); err != nil {
		return vm.DiskSizeBytes
	}
	// VM disks can be preallocated beyond EOF. Keep that growth reserved.
	allocated := max(0, min(stat.Size, allocatedBytes(&stat))-vm.CloneSizeBytes)

	return max(0, vm.DiskSizeBytes-allocated)
}

// diskCommitments counts every owner and every state, including queued
// creations. The caller holds storage.mu so only completions and removals can
// race the snapshot. The inventory lock never spans filesystem operations.
func (m *Manager) diskCommitments(ctx context.Context, candidate *VM, enforceBudget bool) (int64, error) {
	m.mu.Lock()
	records := make([]VM, 0, len(m.vms)+1)
	for _, v := range m.vms {
		records = append(records, v.view.Load().record)
	}
	m.mu.Unlock()
	if candidate != nil {
		records = append(records, *candidate)
	}
	budget := m.config.DiskBudgetBytes
	remaining := int64(math.MaxInt64)
	for _, vm := range records {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		if vm.DiskSizeBytes <= 0 || vm.CloneSizeBytes < 0 {
			return 0, errStorageCheck
		}
		if enforceBudget && m.config.DiskBudgetBytes > 0 {
			if vm.DiskSizeBytes > budget {
				return 0, ErrDiskBudget
			}
			budget -= vm.DiskSizeBytes
		}
		remaining -= diskMetadataBytes + vm.DiskSizeBytes/32
		if remaining < 0 {
			return 0, ErrStorageCapacity
		}
		remaining -= m.remainingGrowth(vm)
		if remaining < 0 {
			return 0, ErrStorageCapacity
		}
		if vm.State == "creating" {
			// A full copy may be needed even when reflinks usually work.
			if remaining < creationMetadataBytes || remaining-creationMetadataBytes < vm.CloneSizeBytes {
				return 0, ErrStorageCapacity
			}
			remaining -= creationMetadataBytes + vm.CloneSizeBytes
		}
	}

	return math.MaxInt64 - remaining, nil
}

// checkVMStorage runs with storage.mu held until the new VM is in m.vms.
// A start rechecks the inventory without reserving the same disk twice.
func (m *Manager) checkVMStorage(ctx context.Context, candidate *VM) error {
	required, err := m.diskCommitments(ctx, candidate, true)
	if err != nil {
		return err
	}
	// Sample the growing file first so new writes cannot earn credit against
	// an older, higher free-space reading.
	outstanding := m.storage.remainingImport()
	space, err := m.storage.probe(filepath.Join(m.config.DataDir, "vms"))
	if err != nil {
		return err
	}
	available := space.usable(m.config.MinFreeBytes)
	if m.storage.importSpace.sharesPool(space) {
		available -= outstanding
	}
	if required > available {
		return ErrStorageCapacity
	}

	return ctx.Err()
}

func (m *Manager) checkReservedStorage(ctx context.Context) error {
	m.storage.mu.Lock()
	defer m.storage.mu.Unlock()

	return m.checkVMStorage(ctx, nil)
}

// An upload may need both the expanded input and the normalized output.
// Bound each by half the spare space so small imports still work on small
// volumes. Published images and abandoned staging already reduce Bavail.
func (m *Manager) reserveImport(ctx context.Context, upload string) (int64, error) {
	m.storage.mu.Lock()
	defer m.storage.mu.Unlock()
	vmSpace, err := m.storage.probe(filepath.Join(m.config.DataDir, "vms"))
	if err != nil {
		return 0, err
	}
	// Sample growth before free space, so newly allocated VM blocks cannot
	// earn credit against an older (higher) availability reading.
	required, growthErr := m.diskCommitments(ctx, nil, false)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	space, err := m.storage.probe(filepath.Join(m.config.DataDir, "images"))
	if err != nil {
		return 0, err
	}
	available := space.usable(m.config.MinFreeBytes)
	if vmSpace.sharesPool(space) {
		if growthErr != nil {
			return 0, growthErr
		}
		available -= required
	}
	if available <= importMetadataBytes+1 {
		return 0, ErrStorageCapacity
	}
	limit := min(m.config.MaxImageUploadBytes, (available-importMetadataBytes)/2)
	m.storage.importSpace = space
	m.storage.importFile = upload
	m.storage.importLimit = limit
	m.storage.importBytes = 2*limit + importMetadataBytes

	return limit, nil
}

// remainingImport runs under storage.mu. Only the active file in the private
// staging directory can offset its own limit. Keep the full allowance if the
// allocation cannot be verified.
func (s *storageAdmission) remainingImport() int64 {
	if s.importFile == "" {
		return s.importBytes
	}
	var file, dir unix.Stat_t
	if err := unix.Lstat(s.importFile, &file); err != nil || file.Nlink != 1 {
		return s.importBytes
	}
	if err := unix.Lstat(filepath.Dir(s.importFile), &dir); err != nil ||
		dir.Mode&unix.S_IFMT != unix.S_IFDIR || file.Dev != dir.Dev {
		return s.importBytes
	}

	return s.importBytes - min(s.importLimit, allocatedBytes(&file))
}

// A synced, closed file has no future writes. Its blocks are already reflected
// in Bavail, even when normalization renames the upload instead of copying it.
func (m *Manager) finishImportFile(next string) {
	m.storage.mu.Lock()
	m.storage.importBytes -= m.storage.importLimit
	m.storage.importFile = next
	m.storage.mu.Unlock()
}

func (m *Manager) releaseImport() {
	m.storage.mu.Lock()
	m.storage.importBytes = 0
	m.storage.importLimit = 0
	m.storage.importFile = ""
	m.storage.mu.Unlock()
}
